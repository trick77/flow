package claude

import (
	"bufio"
	"context"
	"encoding/json"
	"os"
	"slices"
	"strconv"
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

// isTask: a task.* draft.
func isTask(k event.EventKind) bool {
	return k == event.KindTaskStarted || k == event.KindTaskUpdated || k == event.KindTaskEnded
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
		typed = typed || isTask(x.Kind)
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

// toolStarted is the tool.started of a call named name.
func toolStarted(id, name string) event.EventDraft {
	return adapterkit.Draft(event.KindToolStarted, event.ToolStarted{ToolID: id, Name: name, Kind: event.ToolKindRead})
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
	// The count changes right behind the task.started.
	for i, d := range all {
		if d.Kind == event.KindTaskStarted && (i+1 == len(all) || all[i+1].Kind != event.KindSessionBackground) {
			t.Errorf("no session.background right behind the task.started")
		}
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

// The recorded Workflow: its task_started does not say backgrounded, a workflow always is; it counts until it
// completes.
func TestBackgroundCount_workflowFixture(t *testing.T) {
	t.Parallel()
	b, err := os.ReadFile(workflowFixture)
	if err != nil {
		t.Fatal(err)
	}
	r, out := countRun(t)
	var all []event.EventDraft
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
		all = append(all, step(t, r, out, pass(t, m))...)
		switch sub {
		case "task_started":
			started = true
			if n := r.tasks.Count(); n != 1 {
				t.Errorf("count %d after the workflow's start, want 1", n)
			}
		case "task_notification":
			ended = true
		}
	}
	if !started || !ended {
		t.Fatalf("fixture without the workflow's start and end (%v, %v)", started, ended)
	}
	if got, want := countsOf(t, all), []int{1, 0}; !slices.Equal(got, want) {
		t.Errorf("session.background %v, want %v", got, want)
	}
	es := taskEvents(t, all)
	if len(es) < 3 || es[0].kind != event.KindTaskStarted {
		t.Fatalf("task events %v", kindsOf(es))
	}
	const tool = "toolu_01X1tS7JG4Zffrced9XedSa1"
	s := es[0].started
	if s.TaskID != "w8xclgdg6" || s.Kind != event.TaskKindWorkflow || !s.Background || s.Output ||
		s.Name != "twowords" || s.Title != "two agents, one word each" || es[0].parentTool != tool {
		t.Errorf("task.started %+v on %q", s, es[0].parentTool)
	}
	endAt, nEnded := -1, 0
	for i, e := range es {
		if e.kind == event.KindTaskEnded {
			endAt, nEnded = i, nEnded+1
		}
	}
	if nEnded != 1 || es[endAt].ended.Status != event.TaskEndStatusCompleted {
		t.Fatalf("task events %v, want one task.ended, completed", kindsOf(es))
	}
	// Progress before the end: usage and activity.
	var progressed bool
	for _, e := range es[1:endAt] {
		if e.kind != event.KindTaskUpdated {
			t.Errorf("%s before the end, want task.updated", e.kind)
		}
		if e.updated.Activity != nil && e.updated.Activity.Tool == "Reply with exactly one word: beta" &&
			e.updated.Usage != nil && e.updated.Usage.Tokens > 0 {
			progressed = true
		}
	}
	if !progressed {
		t.Errorf("no progress with usage and activity in %+v", es[1:endAt])
	}
	// The notification after the patch's end tells more: its summary.
	last := es[len(es)-1]
	if endAt != len(es)-2 || last.kind != event.KindTaskUpdated ||
		last.updated.Summary != `Dynamic workflow "two agents, one word each" completed` {
		t.Errorf("after the end %+v, want the notification's summary as task.updated", last)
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
		{"no flag", []map[string]any{started("a", "r1", nil)}, 0, []event.EventKind{event.KindTaskStarted}},
		{"ambient", []map[string]any{started("a", "r1",
			map[string]any{"is_backgrounded": true, "ambient": true})}, 0, []event.EventKind{event.KindTaskStarted}},
		{"skip_transcript", []map[string]any{started("a", "r1",
			map[string]any{"is_backgrounded": true, "skip_transcript": true})}, 0, nil},
		{"backgrounded later", []map[string]any{started("a", "r1", map[string]any{"is_backgrounded": false}),
			updated("a", "r1", map[string]any{"is_backgrounded": true})}, 1,
			[]event.EventKind{event.KindTaskStarted, event.KindTaskUpdated}},
		{"patch ends it", []map[string]any{started("a", "r1", map[string]any{"is_backgrounded": true}),
			updated("a", "r1", map[string]any{"status": "killed"})}, 0,
			[]event.EventKind{event.KindTaskStarted, event.KindTaskEnded}},
		{"paused", []map[string]any{started("a", "r1", map[string]any{"is_backgrounded": true}),
			updated("a", "r1", map[string]any{"status": "paused"})}, 0,
			[]event.EventKind{event.KindTaskStarted, event.KindTaskUpdated}},
		{"notification ends it", []map[string]any{started("a", "r1", map[string]any{"is_backgrounded": true}),
			notification("a", "r1", "completed")}, 0, []event.EventKind{event.KindTaskStarted, event.KindTaskEnded}},
		{"stale run never reopens", []map[string]any{
			started("a", "r2", map[string]any{"is_backgrounded": true}), notification("a", "r2", "stopped"),
			updated("a", "r1", map[string]any{"status": "running"}),
			started("a", "r1", map[string]any{"is_backgrounded": true})}, 0,
			[]event.EventKind{event.KindTaskStarted, event.KindTaskEnded}},
		{"a new run runs again", []map[string]any{
			started("a", "r1", map[string]any{"is_backgrounded": true}), notification("a", "r1", "completed"),
			started("a", "r2", nil)}, 1,
			[]event.EventKind{event.KindTaskStarted, event.KindTaskEnded, event.KindTaskStarted}},
		{"a new run in the foreground says so", []map[string]any{
			started("a", "r1", map[string]any{"is_backgrounded": true}), notification("a", "r1", "completed"),
			started("a", "r2", map[string]any{"is_backgrounded": false})}, 0,
			[]event.EventKind{event.KindTaskStarted, event.KindTaskEnded, event.KindTaskStarted}},
		{"a workflow without the flag runs in the background", []map[string]any{
			started("a", "r1", map[string]any{"task_type": workflowTask})}, 1,
			[]event.EventKind{event.KindTaskStarted}},
		{"a flag of another type is no flag", []map[string]any{
			started("a", "r1", map[string]any{"is_backgrounded": "yes", "ambient": 1, "task_type": workflowTask})}, 1,
			[]event.EventKind{event.KindTaskStarted}},
		{"patch of an unknown task", []map[string]any{updated("a", "r1", map[string]any{"is_backgrounded": true})},
			0, nil},
		{"two", []map[string]any{started("a", "r1", map[string]any{"is_backgrounded": true}),
			started("b", "r1", map[string]any{"task_type": workflowTask})}, 2,
			[]event.EventKind{event.KindTaskStarted, event.KindTaskStarted}},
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
			for i := 1; i < len(got); i++ {
				if got[i] == got[i-1] {
					t.Errorf("session.background repeats %d: %v", got[i], got)
				}
			}
		})
	}
}

// A message of a newer run of an ended task runs it again: task.started resumed, then the change; the task counts
// again as the background task it was.
func TestTasks_newRunResumed(t *testing.T) {
	t.Parallel()
	r, out := countRun(t)
	step(t, r, out, pass(t, map[string]any{"type": "system", "subtype": "task_started", "task_id": "a",
		"run_id": "r1", "is_backgrounded": true}))
	step(t, r, out, pass(t, map[string]any{"type": "system", "subtype": "task_notification", "task_id": "a",
		"run_id": "r1", "status": "completed"}))
	all := step(t, r, out, pass(t, map[string]any{"type": "system", "subtype": "task_progress", "task_id": "a",
		"run_id": "r2", "last_tool_name": "Read"}))
	es := taskEvents(t, all)
	if len(es) != 2 || es[0].kind != event.KindTaskStarted || !es[0].started.Resumed ||
		es[1].kind != event.KindTaskUpdated || es[1].updated.Activity == nil || es[1].updated.Activity.Tool != "Read" {
		t.Errorf("newer run %+v, want task.started resumed, then the activity", es)
	}
	if got, want := countsOf(t, all), []int{1}; !slices.Equal(got, want) {
		t.Errorf("session.background %v, want %v", got, want)
	}
}

// A local_bash task a Monitor call launched is a monitor; one a Bash call launched a shell. Both have output.
func TestTasks_monitorKind(t *testing.T) {
	t.Parallel()
	r, out := countRun(t)
	step(t, r, out, toolStarted("toolu_mon", "Monitor"))
	step(t, r, out, toolStarted("toolu_bash", "Bash"))
	for _, c := range []struct {
		id, tool string
		want     event.TaskKind
	}{{"m", "toolu_mon", event.TaskKindMonitor}, {"b", "toolu_bash", event.TaskKindShell},
		{"x", "toolu_unknown", event.TaskKindShell}} {
		d := pass(t, map[string]any{"type": "system", "subtype": "task_started", "task_id": c.id, "run_id": "r1",
			"task_type": "local_bash", "tool_use_id": c.tool, "is_backgrounded": true})
		d.ParentTool = c.tool
		es := taskEvents(t, step(t, r, out, d))
		if len(es) != 1 || es[0].started.Kind != c.want || !es[0].started.Output || es[0].parentTool != c.tool {
			t.Errorf("task %s: %+v, want kind %s with output on %s", c.id, es, c.want, c.tool)
		}
	}
	d := pass(t, map[string]any{"type": "system", "subtype": "task_started", "task_id": "s", "run_id": "r1",
		"task_type": "local_agent", "tool_use_id": "toolu_mon"})
	if es := taskEvents(t, step(t, r, out, d)); len(es) != 1 || es[0].started.Kind != event.TaskKindAgent ||
		es[0].started.Output {
		t.Errorf("agent task %+v", es)
	}
	// The call names are forgotten with the tasks.
	r.endTasks()
	if len(r.tools) != 0 || len(r.toolOrder) != 0 {
		t.Errorf("call names kept: %v", r.tools)
	}
}

// The call names are bounded: the oldest goes first.
func TestTasks_toolsBounded(t *testing.T) {
	t.Parallel()
	r, out := countRun(t)
	for i := range maxTools + 5 {
		r.forward(toolStarted("toolu_"+strconv.Itoa(i), "Bash"))
		drain(out)
	}
	if len(r.tools) != maxTools || len(r.toolOrder) != maxTools || r.tools["toolu_4"] != "" ||
		r.tools["toolu_5"] != "Bash" {
		t.Errorf("tools %d/%d", len(r.tools), len(r.toolOrder))
	}
}

// A task that skips the transcript stays a pass-through, later messages included, and never counts.
func TestTasks_skipTranscriptPassesThrough(t *testing.T) {
	t.Parallel()
	r, out := countRun(t)
	msgs := []map[string]any{
		{"type": "system", "subtype": "task_started", "task_id": "h", "run_id": "r1", "is_backgrounded": true,
			"skip_transcript": true},
		{"type": "system", "subtype": "task_progress", "task_id": "h", "run_id": "r1", "summary": "x"},
		{"type": "system", "subtype": "task_updated", "task_id": "h", "run_id": "r1",
			"patch": map[string]any{"status": "running"}},
		{"type": "system", "subtype": "task_notification", "task_id": "h", "run_id": "r1", "status": "completed"},
	}
	for _, m := range msgs {
		got := step(t, r, out, pass(t, m))
		if len(got) != 1 || taskPassName(t, got[0]) != "system/"+m["subtype"].(string) {
			t.Errorf("%s: %v, want its pass-through alone", m["subtype"], got)
		}
	}
	if r.tasks.Count() != 0 || r.tasks.Known("h") {
		t.Errorf("the table holds the hidden task")
	}
}

// A task message the table cannot read or does not handle stays a pass-through, unchanged.
func TestTasks_unreadablePassesThrough(t *testing.T) {
	t.Parallel()
	r, out := countRun(t)
	step(t, r, out, pass(t, map[string]any{"type": "system", "subtype": "task_started", "task_id": "a",
		"run_id": "r1", "is_backgrounded": true}))
	truncated := adapterkit.Draft(event.KindProviderPassthrough, event.ProviderPassthrough{
		Provider: event.ProviderClaude, Name: "system/task_notification", RawTruncated: true,
		Raw: json.RawMessage(`"{\"type\":\"system\",\"subtype\":\"task_notification\",\"task_id\":\"a\"…"`)})
	unparsable := adapterkit.Draft(event.KindProviderPassthrough, event.ProviderPassthrough{
		Provider: event.ProviderClaude, Name: "system/task_updated",
		Raw: json.RawMessage(`{"type":"system","subtype":"task_updated","task_id":"a","patch":"x"}`)})
	for _, d := range []event.EventDraft{
		truncated, unparsable,
		pass(t, map[string]any{"type": "system", "subtype": "task_updated", "task_id": "a", "run_id": "r1",
			"patch": map[string]any{"status": "exploded"}}),
		pass(t, map[string]any{"type": "system", "subtype": "task_notification", "task_id": "a", "run_id": "r1",
			"status": "vanished"}),
		pass(t, map[string]any{"type": "system", "subtype": "task_notification", "task_id": "zz", "run_id": "r1",
			"status": "completed"}),
	} {
		got := step(t, r, out, d)
		if len(got) != 1 || string(got[0].Data) != string(d.Data) {
			t.Errorf("%s: %v, want the pass-through unchanged", d.Data, got)
		}
	}
	if r.tasks.Count() != 1 {
		t.Errorf("count %d, want the task still running", r.tasks.Count())
	}
}

// An optional field of an unexpected type is absent: it costs the message nothing, least of all an end. A fractional
// usage number is rounded, a negative one is absent.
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
	if r.tasks.Count() != 0 {
		t.Errorf("count %d, want the task ended", r.tasks.Count())
	}
	// A usage that is no object and a patch that is no object read as none.
	step(t, r, out, pass(t, map[string]any{"type": "system", "subtype": "task_started", "task_id": "b",
		"run_id": "r1", "is_backgrounded": true}))
	es = taskEvents(t, step(t, r, out, pass(t, map[string]any{"type": "system", "subtype": "task_progress",
		"task_id": "b", "run_id": "r1", "usage": "lots", "last_tool_name": "Read"})))
	if len(es) != 1 || es[0].updated.Usage != nil || es[0].updated.Activity == nil ||
		es[0].updated.Activity.Tool != "Read" {
		t.Errorf("progress %+v, want the activity alone", es)
	}
	// The status stays strict: one of another type leaves the message a pass-through.
	d := pass(t, map[string]any{"type": "system", "subtype": "task_notification", "task_id": "b", "run_id": "r1",
		"status": 1})
	if got := step(t, r, out, d); len(got) != 1 || string(got[0].Data) != string(d.Data) {
		t.Errorf("numeric status: %v, want the pass-through unchanged", got)
	}
}

// A task that turns out to be housekeeping (ambient or skip_transcript on a later message) goes quiet and leaves the
// count, from each later message that can say so; on an end the change comes ahead of it.
func TestTasks_ambientLate(t *testing.T) {
	t.Parallel()
	ended := []event.EventKind{event.KindTaskUpdated, event.KindTaskEnded}
	for _, c := range []struct {
		name string
		msg  map[string]any
		want []event.EventKind
	}{
		{"task_progress", map[string]any{"ambient": true}, []event.EventKind{event.KindTaskUpdated}},
		{"task_updated", map[string]any{"ambient": true, "patch": map[string]any{}},
			[]event.EventKind{event.KindTaskUpdated}},
		{"task_updated", map[string]any{"ambient": true, "patch": map[string]any{"status": "killed"}}, ended},
		{"task_notification", map[string]any{"skip_transcript": true, "status": "completed"}, ended},
	} {
		r, out := countRun(t)
		step(t, r, out, pass(t, map[string]any{"type": "system", "subtype": "task_started", "task_id": "a",
			"run_id": "r1", "is_backgrounded": true}))
		c.msg["subtype"], c.msg["task_id"], c.msg["run_id"] = c.name, "a", "r1"
		all := step(t, r, out, pass(t, c.msg))
		es := taskEvents(t, all)
		if !slices.Equal(kindsOf(es), c.want) || !es[0].updated.Ambient {
			t.Errorf("%s %v: %+v, want %v with ambient first", c.name, c.msg, es, c.want)
		}
		if got := countsOf(t, all); !slices.Equal(got, []int{0}) {
			t.Errorf("%s: session.background %v, want 0", c.name, got)
		}
	}
}

// A shell that runs again with a start that leaves task_type out is still a shell with output.
func TestTasks_rerunKeepsKind(t *testing.T) {
	t.Parallel()
	r, out := countRun(t)
	step(t, r, out, pass(t, map[string]any{"subtype": "task_started", "task_id": "a", "run_id": "r1",
		"task_type": "local_bash", "is_backgrounded": true}))
	step(t, r, out, pass(t, map[string]any{"subtype": "task_notification", "task_id": "a", "run_id": "r1",
		"status": "completed"}))
	es := taskEvents(t, step(t, r, out, pass(t, map[string]any{"subtype": "task_started", "task_id": "a",
		"run_id": "r2"})))
	if len(es) != 1 || es[0].kind != event.KindTaskStarted || es[0].started.Kind != event.TaskKindShell ||
		!es[0].started.Output || !es[0].started.Background {
		t.Errorf("second run %+v, want a background shell with output", es)
	}
}

// A late message of a run the table refuses is handled with nothing to log: no pass-through either.
func TestTasks_lateMessageDropped(t *testing.T) {
	t.Parallel()
	r, out := countRun(t)
	step(t, r, out, pass(t, map[string]any{"type": "system", "subtype": "task_started", "task_id": "a",
		"run_id": "r2"}))
	if got := step(t, r, out, pass(t, map[string]any{"type": "system", "subtype": "task_progress", "task_id": "a",
		"run_id": "r1", "summary": "old"})); len(got) != 0 {
		t.Errorf("late progress sent %v", got)
	}
}

// A sidecar that dies takes its tasks along: each one that is work ends, stopped, on its call's row, and the count
// goes to 0 with it. An ambient task gets no end.
func TestBackgroundCount_sidecarDeath(t *testing.T) {
	t.Parallel()
	r, out := countRun(t)
	r.forward(pass(t, map[string]any{"type": "system", "subtype": "task_started", "task_id": "a", "run_id": "r1",
		"tool_use_id": "toolu_a", "is_backgrounded": true}))
	r.forward(pass(t, map[string]any{"type": "system", "subtype": "task_started", "task_id": "w", "run_id": "r1",
		"ambient": true, "is_backgrounded": true}))
	r.endTasks()
	all := drain(out)
	if got, want := countsOf(t, all), []int{1, 0}; !slices.Equal(got, want) {
		t.Errorf("session.background %v, want %v", got, want)
	}
	es := taskEvents(t, all)
	if len(es) != 3 || es[2].kind != event.KindTaskEnded || es[2].ended.TaskID != "a" ||
		es[2].ended.Status != event.TaskEndStatusStopped || es[2].parentTool != "toolu_a" {
		t.Errorf("task events %+v, want a's stopped end last", es)
	}
	if r.tasks.Known("a") {
		t.Error("the table kept its tasks")
	}
}

// A sidecar stopped inside the run reports 0 at once: its tasks went with it, each with its end.
func TestBackgroundCount_stop(t *testing.T) {
	t.Parallel()
	r, out := countRun(t)
	r.forward(pass(t, map[string]any{"type": "system", "subtype": "task_started", "task_id": "a", "run_id": "r1",
		"is_backgrounded": true}))
	r.stop()
	all := drain(out)
	if got, want := countsOf(t, all), []int{1, 0}; !slices.Equal(got, want) {
		t.Errorf("session.background %v, want %v", got, want)
	}
	if got, want := kindsOf(taskEvents(t, all)), []event.EventKind{event.KindTaskStarted,
		event.KindTaskEnded}; !slices.Equal(got, want) {
		t.Errorf("task events %v, want %v", got, want)
	}
}

// Ended tasks leave the count; the last MaxEndedTasks of them still refuse a late message of their run, and a newer
// run of one still runs again.
func TestBackgroundCount_endedBounded(t *testing.T) {
	t.Parallel()
	r, _ := countRun(t)
	// A sink that never fills: the test forwards far more drafts than countRun's buffer holds.
	out := make(chan event.EventDraft)
	go func() {
		for range out {
		}
	}()
	t.Cleanup(func() { close(out) })
	r.out = out
	start := func(id, run string) {
		r.forward(pass(t, map[string]any{"type": "system", "subtype": "task_started", "task_id": id, "run_id": run,
			"is_backgrounded": true}))
	}
	end := func(id, run string) {
		r.forward(pass(t, map[string]any{"type": "system", "subtype": "task_notification", "task_id": id,
			"run_id": run, "status": "completed"}))
	}
	n := adapterkit.MaxEndedTasks + 10
	for i := range n {
		id := "t" + strconv.Itoa(i)
		start(id, "r1")
		end(id, "r1")
	}
	if r.tasks.Count() != 0 || r.tasks.Known("t9") || !r.tasks.Known("t10") {
		t.Fatalf("count %d, t9 %v, t10 %v: want 0, the oldest ends gone", r.tasks.Count(), r.tasks.Known("t9"),
			r.tasks.Known("t10"))
	}
	last := "t" + strconv.Itoa(n-1)
	start(last, "r1") // late: the run that ended
	r.forward(pass(t, map[string]any{"type": "system", "subtype": "task_updated", "task_id": last, "run_id": "r1",
		"patch": map[string]any{"status": "running"}}))
	if c := r.tasks.Count(); c != 0 {
		t.Errorf("count %d after late messages of an ended run, want 0", c)
	}
	start(last, "r2")
	if c := r.tasks.Count(); c != 1 {
		t.Errorf("count %d, want the newer run running", c)
	}
	end(last, "r2")
	if c := r.tasks.Count(); c != 0 {
		t.Errorf("count %d after the newer run ended", c)
	}
}

// The adapter keeps the newest maxOutputs output files.
func TestTaskOutputBounded(t *testing.T) {
	t.Parallel()
	a := &Adapter{}
	for i := range maxOutputs + 5 {
		a.noteOutput("t"+strconv.Itoa(i), "/tmp/t"+strconv.Itoa(i)+".output")
	}
	a.noteOutput("t10", "/tmp/again.output") // a known id keeps its place
	if len(a.outputs) != maxOutputs || len(a.outputOrder) != maxOutputs {
		t.Fatalf("outputs %d/%d, want %d", len(a.outputs), len(a.outputOrder), maxOutputs)
	}
	if _, ok := a.outputs["t4"]; ok {
		t.Error("the oldest output file kept")
	}
	if a.outputs["t5"] == "" || a.outputs["t10"] != "/tmp/again.output" {
		t.Errorf("t5 %q, t10 %q", a.outputs["t5"], a.outputs["t10"])
	}
}
