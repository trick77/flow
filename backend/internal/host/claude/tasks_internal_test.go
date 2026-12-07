package claude

import (
	"bufio"
	"context"
	"encoding/json"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/trick77/flow/internal/adapterkit"
	"github.com/trick77/flow/internal/event"
)

const (
	backgroundFixture = "../../../../contract/fixtures/background/claude-bash.jsonl"
	workflowFixture   = "../../../../contract/fixtures/mapping/claude-schedules/workflow.jsonl"
)

// countRun is a run that forwards into a buffered channel: what forward sends the host.
func countRun(t *testing.T) (*run, chan event.EventDraft) {
	t.Helper()
	out := make(chan event.EventDraft, 256)
	return &run{ctx: context.Background(), out: out}, out
}

// counts are the session.background counts among the drafts sent so far, in order.
func counts(t *testing.T, out chan event.EventDraft) []int {
	t.Helper()
	var got []int
	for {
		select {
		case d := <-out:
			if d.Kind != event.KindSessionBackground {
				continue
			}
			var p event.SessionBackground
			if err := json.Unmarshal(d.Data, &p); err != nil {
				t.Fatal(err)
			}
			got = append(got, p.Count)
		default:
			return got
		}
	}
}

// pass is a passthrough draft of a raw Claude Code message, as the sidecar forwards it.
func pass(t *testing.T, raw map[string]any) event.EventDraft {
	t.Helper()
	b, err := json.Marshal(raw)
	if err != nil {
		t.Fatal(err)
	}
	return adapterkit.Draft(event.KindProviderPassthrough, event.ProviderPassthrough{Provider: event.ProviderClaude,
		Name: "system/" + raw["subtype"].(string), Raw: b})
}

// The recorded main-thread background Bash: one task runs from its task_started until it ended (here its
// task_updated failed, ahead of the notification), and the host hears each change once.
func TestBackgroundCount_bashFixture(t *testing.T) {
	t.Parallel()
	f, err := os.Open(backgroundFixture)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()
	r, out := countRun(t)
	var after []int // the count after each task message
	sc := bufio.NewScanner(f)
	sc.Buffer(nil, event.MaxLine)
	for sc.Scan() {
		var e event.Event
		if err := json.Unmarshal(sc.Bytes(), &e); err != nil {
			t.Fatal(err)
		}
		d := event.EventDraft{Kind: e.Kind, ParentTool: e.ParentTool, Data: e.Data}
		r.forward(d)
		if e.Kind == event.KindProviderPassthrough {
			after = append(after, r.tasks.count())
		}
	}
	if err := sc.Err(); err != nil {
		t.Fatal(err)
	}
	// background_tasks_changed, task_started, task_updated (failed), task_notification, background_tasks_changed.
	if want := []int{0, 1, 0, 0, 0}; !slices.Equal(after, want) {
		t.Errorf("counts after each task message %v, want %v", after, want)
	}
	if got, want := counts(t, out), []int{1, 0}; !slices.Equal(got, want) {
		t.Errorf("session.background %v, want %v", got, want)
	}
}

// The recorded Workflow: its task_started does not say backgrounded, a workflow always is; it counts until it
// completes.
func TestBackgroundCount_workflowFixture(t *testing.T) {
	t.Parallel()
	b, err := os.ReadFile(workflowFixture)
	if err != nil {
		t.Fatal(err)
	}
	r, out := countRun(t)
	started, ended := false, false
	for line := range strings.SplitSeq(string(b), "\n") {
		var rec struct {
			Msg json.RawMessage `json:"msg"`
		}
		if line == "" || json.Unmarshal([]byte(line), &rec) != nil || len(rec.Msg) == 0 {
			continue
		}
		var m map[string]any
		if err := json.Unmarshal(rec.Msg, &m); err != nil {
			t.Fatal(err)
		}
		sub, _ := m["subtype"].(string)
		if m["type"] != "system" || !strings.HasPrefix(sub, "task_") && sub != "background_tasks_changed" {
			continue
		}
		r.forward(pass(t, m))
		switch sub {
		case "task_started":
			started = true
			if n := r.tasks.count(); n != 1 {
				t.Errorf("count %d after the workflow's start, want 1", n)
			}
		case "task_notification":
			ended = true
		}
	}
	if !started || !ended {
		t.Fatalf("fixture without the workflow's start and end (%v, %v)", started, ended)
	}
	if got, want := counts(t, out), []int{1, 0}; !slices.Equal(got, want) {
		t.Errorf("session.background %v, want %v", got, want)
	}
}

// The rule the UI fold's taskRuns holds: background, not ambient, no end yet; a late run never reopens a task.
func TestBackgroundCount_rule(t *testing.T) {
	t.Parallel()
	started := func(id, run string, extra map[string]any) map[string]any {
		m := map[string]any{"type": "system", "subtype": "task_started", "task_id": id, "run_id": run}
		for k, v := range extra {
			m[k] = v
		}
		return m
	}
	updated := func(id, run string, patch map[string]any) map[string]any {
		return map[string]any{"type": "system", "subtype": "task_updated", "task_id": id, "run_id": run,
			"patch": patch}
	}
	notification := func(id, run, status string) map[string]any {
		return map[string]any{"type": "system", "subtype": "task_notification", "task_id": id, "run_id": run,
			"status": status}
	}
	for _, c := range []struct {
		name string
		msgs []map[string]any
		want int
	}{
		{"backgrounded", []map[string]any{started("a", "r1", map[string]any{"is_backgrounded": true})}, 1},
		{"not backgrounded", []map[string]any{started("a", "r1", map[string]any{"is_backgrounded": false})}, 0},
		{"no flag", []map[string]any{started("a", "r1", nil)}, 0},
		{"ambient", []map[string]any{started("a", "r1",
			map[string]any{"is_backgrounded": true, "ambient": true})}, 0},
		{"skip_transcript", []map[string]any{started("a", "r1",
			map[string]any{"is_backgrounded": true, "skip_transcript": true})}, 0},
		{"backgrounded later", []map[string]any{started("a", "r1", map[string]any{"is_backgrounded": false}),
			updated("a", "r1", map[string]any{"is_backgrounded": true})}, 1},
		{"patch ends it", []map[string]any{started("a", "r1", map[string]any{"is_backgrounded": true}),
			updated("a", "r1", map[string]any{"status": "killed"})}, 0},
		{"paused", []map[string]any{started("a", "r1", map[string]any{"is_backgrounded": true}),
			updated("a", "r1", map[string]any{"status": "paused"})}, 0},
		{"notification ends it", []map[string]any{started("a", "r1", map[string]any{"is_backgrounded": true}),
			notification("a", "r1", "completed")}, 0},
		{"stale run never reopens", []map[string]any{
			started("a", "r2", map[string]any{"is_backgrounded": true}), notification("a", "r2", "stopped"),
			updated("a", "r1", map[string]any{"status": "running"}),
			started("a", "r1", map[string]any{"is_backgrounded": true})}, 0},
		{"a new run runs again", []map[string]any{
			started("a", "r1", map[string]any{"is_backgrounded": true}), notification("a", "r1", "completed"),
			started("a", "r2", nil)}, 1},
		{"patch of an unknown task", []map[string]any{updated("a", "r1", map[string]any{"is_backgrounded": true})}, 0},
		{"two", []map[string]any{started("a", "r1", map[string]any{"is_backgrounded": true}),
			started("b", "r1", map[string]any{"task_type": workflowTask})}, 2},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			r, out := countRun(t)
			for _, m := range c.msgs {
				r.forward(pass(t, m))
			}
			if n := r.tasks.count(); n != c.want {
				t.Errorf("count %d, want %d", n, c.want)
			}
			got := counts(t, out)
			if len(got) > 0 {
				if last := got[len(got)-1]; last != c.want {
					t.Errorf("last session.background %d, want %d (all: %v)", last, c.want, got)
				}
			} else if c.want != 0 {
				t.Errorf("no session.background, want %d", c.want)
			}
			for i := 1; i < len(got); i++ {
				if got[i] == got[i-1] {
					t.Errorf("session.background repeats %d: %v", got[i], got)
				}
			}
		})
	}
}

// A sidecar that dies takes its tasks along: the count goes to 0 with it.
func TestBackgroundCount_sidecarDeath(t *testing.T) {
	t.Parallel()
	r, out := countRun(t)
	r.forward(pass(t, map[string]any{"type": "system", "subtype": "task_started", "task_id": "a", "run_id": "r1",
		"is_backgrounded": true}))
	r.tasks.unreported()
	r.syncBackground()
	if got, want := counts(t, out), []int{1, 0}; !slices.Equal(got, want) {
		t.Errorf("session.background %v, want %v", got, want)
	}
}
