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

const backgroundFixture = "../../../../contract/fixtures/background/claude-bash.jsonl"

// countRun is a run that forwards into a buffered channel: what forward sends the host.
func countRun(t *testing.T) (*run, chan event.EventDraft) {
	t.Helper()
	out := make(chan event.EventDraft, 256)
	return &run{ctx: context.Background(), out: out}, out
}

// drain takes the drafts sent so far.
func drain(out chan event.EventDraft) []event.EventDraft {
	var got []event.EventDraft
	for {
		select {
		case d := <-out:
			got = append(got, d)
		default:
			return got
		}
	}
}

// countsOf are the session.background counts among drafts, in order.
func countsOf(t *testing.T, drafts []event.EventDraft) []int {
	t.Helper()
	var got []int
	for _, d := range drafts {
		if d.Kind != event.KindSessionBackground {
			continue
		}
		var p event.SessionBackground
		if err := json.Unmarshal(d.Data, &p); err != nil {
			t.Fatal(err)
		}
		got = append(got, p.Count)
	}
	return got
}

// taskPassName is the name of a task message's pass-through, "" for any other draft.
func taskPassName(t *testing.T, d event.EventDraft) string {
	t.Helper()
	if d.Kind != event.KindProviderPassthrough {
		return ""
	}
	var p event.ProviderPassthrough
	if err := json.Unmarshal(d.Data, &p); err != nil {
		t.Fatal(err)
	}
	if strings.HasPrefix(p.Name, "system/task_") {
		return p.Name
	}
	return ""
}

// step forwards d and returns what it sent; a task message comes out as typed events or as its pass-through,
// never both.
func step(t *testing.T, r *run, out chan event.EventDraft, d event.EventDraft) []event.EventDraft {
	t.Helper()
	r.forward(d)
	got := drain(out)
	typed, passed := false, false
	for _, x := range got {
		typed = typed || x.Kind == event.KindTaskStarted || x.Kind == event.KindTaskUpdated || x.Kind == event.KindTaskEnded
		passed = passed || taskPassName(t, x) != ""
	}
	if typed && passed {
		t.Errorf("both typed task events and the pass-through for %s", d.Data)
	}
	return got
}

// taskEvent is a task.* draft read back.
type taskEvent struct {
	kind       event.EventKind
	parentTool string
	started    event.TaskStarted
	updated    event.TaskUpdated
	ended      event.TaskEnded
}

// taskEvents are the task.* drafts among drafts, in order.
func taskEvents(t *testing.T, drafts []event.EventDraft) []taskEvent {
	t.Helper()
	var out []taskEvent
	for _, d := range drafts {
		e := taskEvent{kind: d.Kind, parentTool: d.ParentTool}
		var err error
		switch d.Kind {
		case event.KindTaskStarted:
			err = json.Unmarshal(d.Data, &e.started)
		case event.KindTaskUpdated:
			err = json.Unmarshal(d.Data, &e.updated)
		case event.KindTaskEnded:
			err = json.Unmarshal(d.Data, &e.ended)
		default:
			continue
		}
		if err != nil {
			t.Fatal(err)
		}
		out = append(out, e)
	}
	return out
}

func kindsOf(es []taskEvent) []event.EventKind {
	var out []event.EventKind
	for _, e := range es {
		out = append(out, e.kind)
	}
	return out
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
// task_updated failed, ahead of the notification), and the host hears each change once. The notification after
// the patch's end adds its summary as a task.updated.
func TestBackgroundCount_bashFixture(t *testing.T) {
	t.Parallel()
	f, err := os.Open(backgroundFixture)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()
	r, out := countRun(t)
	var files []string
	r.output = func(id, file string) { files = append(files, id+" "+file) }
	var after []int // the count after each task message
	var all []event.EventDraft
	sc := bufio.NewScanner(f)
	sc.Buffer(nil, event.MaxLine)
	for sc.Scan() {
		var e event.Event
		if err := json.Unmarshal(sc.Bytes(), &e); err != nil {
			t.Fatal(err)
		}
		d := event.EventDraft{Kind: e.Kind, ParentTool: e.ParentTool, Data: e.Data}
		all = append(all, step(t, r, out, d)...)
		if e.Kind == event.KindProviderPassthrough {
			after = append(after, r.tasks.Count())
		}
	}
	if err := sc.Err(); err != nil {
		t.Fatal(err)
	}
	// background_tasks_changed, task_started, task_updated (failed), task_notification, background_tasks_changed.
	if want := []int{0, 1, 0, 0, 0}; !slices.Equal(after, want) {
		t.Errorf("counts after each task message %v, want %v", after, want)
	}
	if got, want := countsOf(t, all), []int{1, 0}; !slices.Equal(got, want) {
		t.Errorf("session.background %v, want %v", got, want)
	}
	es := taskEvents(t, all)
	if got, want := kindsOf(es), []event.EventKind{event.KindTaskStarted, event.KindTaskEnded,
		event.KindTaskUpdated}; !slices.Equal(got, want) {
		t.Fatalf("task events %v, want %v", got, want)
	}
	s := es[0].started
	if s.TaskID != "b30guf4k9" || s.Kind != event.TaskKindShell || !s.Background || !s.Output ||
		s.Title != "Run Vite dev server for harness" || s.Ambient || es[0].parentTool != "toolu_bg01" {
		t.Errorf("task.started %+v on %q", s, es[0].parentTool)
	}
	if e := es[1].ended; e.TaskID != "b30guf4k9" || e.Status != event.TaskEndStatusFailed || es[1].parentTool != "toolu_bg01" {
		t.Errorf("task.ended %+v on %q", e, es[1].parentTool)
	}
	if u := es[2].updated; u.TaskID != "b30guf4k9" ||
		u.Summary != `Background command "Run Vite dev server for harness" failed with exit code 1` {
		t.Errorf("task.updated after the end %+v", u)
	}
	for _, d := range all {
		if n := taskPassName(t, d); n != "" {
			t.Errorf("task pass-through %s left", n)
		}
	}
	if len(files) != 1 || !strings.HasPrefix(files[0], "b30guf4k9 /tmp/") {
		t.Errorf("output files %v", files)
	}
}

// The rule the table's count holds: background, not ambient, no end yet; a late run never reopens a task.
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
		// kinds: the task events that come out.
		kinds []event.EventKind
	}{
		{"backgrounded", []map[string]any{started("a", "r1", map[string]any{"is_backgrounded": true})}, 1,
			[]event.EventKind{event.KindTaskStarted}},
		{"not backgrounded", []map[string]any{started("a", "r1", map[string]any{"is_backgrounded": false})}, 0,
			[]event.EventKind{event.KindTaskStarted}},
		{"ambient", []map[string]any{started("a", "r1",
			map[string]any{"is_backgrounded": true, "ambient": true})}, 0, []event.EventKind{event.KindTaskStarted}},
		{"skip_transcript", []map[string]any{started("a", "r1",
			map[string]any{"is_backgrounded": true, "skip_transcript": true})}, 0, nil},
		{"patch ends it", []map[string]any{started("a", "r1", map[string]any{"is_backgrounded": true}),
			updated("a", "r1", map[string]any{"status": "killed"})}, 0,
			[]event.EventKind{event.KindTaskStarted, event.KindTaskEnded}},
		{"stale run never reopens", []map[string]any{
			started("a", "r2", map[string]any{"is_backgrounded": true}), notification("a", "r2", "stopped"),
			updated("a", "r1", map[string]any{"status": "running"}),
			started("a", "r1", map[string]any{"is_backgrounded": true})}, 0,
			[]event.EventKind{event.KindTaskStarted, event.KindTaskEnded}},
		{"a new run runs again", []map[string]any{
			started("a", "r1", map[string]any{"is_backgrounded": true}), notification("a", "r1", "completed"),
			started("a", "r2", nil)}, 1,
			[]event.EventKind{event.KindTaskStarted, event.KindTaskEnded, event.KindTaskStarted}},
		{"a workflow without the flag runs in the background", []map[string]any{
			started("a", "r1", map[string]any{"task_type": workflowTask})}, 1,
			[]event.EventKind{event.KindTaskStarted}},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			r, out := countRun(t)
			var all []event.EventDraft
			for _, m := range c.msgs {
				all = append(all, step(t, r, out, pass(t, m))...)
			}
			if n := r.tasks.Count(); n != c.want {
				t.Errorf("count %d, want %d", n, c.want)
			}
			if got := kindsOf(taskEvents(t, all)); !slices.Equal(got, c.kinds) {
				t.Errorf("task events %v, want %v", got, c.kinds)
			}
			got := countsOf(t, all)
			if len(got) > 0 {
				if last := got[len(got)-1]; last != c.want {
					t.Errorf("last session.background %d, want %d (all: %v)", last, c.want, got)
				}
			} else if c.want != 0 {
				t.Errorf("no session.background, want %d", c.want)
			}
		})
	}
}

// An optional field of an unexpected type is absent: it costs the message nothing, least of all an end. A fractional
// usage number is rounded, a negative one is absent. The status stays strict.
func TestTasks_lenientFields(t *testing.T) {
	t.Parallel()
	r, out := countRun(t)
	step(t, r, out, pass(t, map[string]any{"type": "system", "subtype": "task_started", "task_id": "a",
		"run_id": "r1", "is_backgrounded": true, "description": 7, "tool_use_id": false}))
	all := step(t, r, out, pass(t, map[string]any{"type": "system", "subtype": "task_notification", "task_id": "a",
		"run_id": "r1", "status": "completed", "summary": 42, "output_file": []any{},
		"usage": map[string]any{"duration_ms": 1234.5, "total_tokens": -3, "tool_uses": "x"}}))
	es := taskEvents(t, all)
	if len(es) != 1 || es[0].kind != event.KindTaskEnded || es[0].ended.Status != event.TaskEndStatusCompleted ||
		es[0].ended.Summary != "" || es[0].ended.Usage == nil ||
		*es[0].ended.Usage != (event.TaskUsage{DurationMs: 1235}) {
		t.Fatalf("notification %+v, want the end with usage {durationMs 1235}", es)
	}
	step(t, r, out, pass(t, map[string]any{"type": "system", "subtype": "task_started", "task_id": "b",
		"run_id": "r1", "is_backgrounded": true}))
	es = taskEvents(t, step(t, r, out, pass(t, map[string]any{"type": "system", "subtype": "task_progress",
		"task_id": "b", "run_id": "r1", "usage": "lots", "last_tool_name": "Read"})))
	if len(es) != 1 || es[0].updated.Usage != nil || es[0].updated.Activity == nil ||
		es[0].updated.Activity.Tool != "Read" {
		t.Errorf("progress %+v, want the activity alone", es)
	}
	d := pass(t, map[string]any{"type": "system", "subtype": "task_notification", "task_id": "b", "run_id": "r1",
		"status": 1})
	if got := step(t, r, out, d); len(got) != 1 || string(got[0].Data) != string(d.Data) {
		t.Errorf("numeric status: %v, want the pass-through unchanged", got)
	}
}
