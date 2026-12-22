package adapterkit_test

import (
	"encoding/json"
	"fmt"
	"slices"
	"testing"

	"github.com/trick77/flow/internal/adapterkit"
	"github.com/trick77/flow/internal/event"
)

// taskStep is one report to the table and what it must answer: ok, the drafts (kind, parentTool, data as encoded)
// and the count after it.
type taskStep struct {
	start *adapterkit.TaskStart
	patch *adapterkit.TaskPatch
	end   *adapterkit.TaskEnd
	ok    bool
	want  []string
	count int
}

func (s taskStep) run(ts *adapterkit.Tasks) ([]event.EventDraft, bool) {
	switch {
	case s.start != nil:
		return ts.Start(*s.start)
	case s.patch != nil:
		return ts.Patch(*s.patch)
	default:
		return ts.End(*s.end)
	}
}

func drafted(ds []event.EventDraft) []string {
	out := []string{}
	for _, d := range ds {
		out = append(out, fmt.Sprintf("%s %s %s", d.Kind, d.ParentTool, d.Data))
	}
	return out
}

func flag(b bool) *bool { return &b }

func TestTasks(t *testing.T) {
	shell := func(run string, bg bool) *adapterkit.TaskStart {
		return &adapterkit.TaskStart{ID: "t1", Run: run, ParentTool: "call1", Kind: event.TaskKindShell,
			Title: "npm run dev", Background: flag(bg), Output: true}
	}
	startedFg := `task.started call1 {"taskId":"t1","kind":"shell","background":false,"output":true,"title":"npm run dev"}`
	startedBg := `task.started call1 {"taskId":"t1","kind":"shell","background":true,"output":true,"title":"npm run dev"}`
	completed := `task.ended call1 {"taskId":"t1","status":"completed"}`

	cases := []struct {
		name  string
		steps []taskStep
	}{
		{"count follows background, pause, run again and end", []taskStep{
			{start: shell("", false), ok: true, want: []string{startedFg}, count: 0},
			{patch: &adapterkit.TaskPatch{ID: "t1", Background: true}, ok: true,
				want: []string{`task.updated call1 {"taskId":"t1","background":true}`}, count: 1},
			{patch: &adapterkit.TaskPatch{ID: "t1", State: event.TaskRunStatePaused}, ok: true,
				want: []string{`task.updated call1 {"taskId":"t1","state":"paused"}`}, count: 0},
			{patch: &adapterkit.TaskPatch{ID: "t1", State: event.TaskRunStateRunning}, ok: true,
				want: []string{`task.updated call1 {"taskId":"t1","state":"running"}`}, count: 1},
			{end: &adapterkit.TaskEnd{ID: "t1", Status: event.TaskEndStatusCompleted}, ok: true,
				want: []string{completed}, count: 0},
		}},
		{"ambient never counts", []taskStep{
			{start: &adapterkit.TaskStart{ID: "w", Kind: event.TaskKindMonitor, Background: flag(true), Ambient: true}, ok: true,
				want:  []string{`task.started  {"taskId":"w","kind":"monitor","background":true,"output":false,"ambient":true}`},
				count: 0},
			{patch: &adapterkit.TaskPatch{ID: "w", State: event.TaskRunStateRunning}, ok: true, want: []string{}, count: 0},
		}},
		{"older run is late", []taskStep{
			{start: shell("r2", true), ok: true, want: []string{startedBg}, count: 1},
			{start: shell("r1", true), ok: true, want: []string{}, count: 1},
			{end: &adapterkit.TaskEnd{ID: "t1", Run: "r1", Status: event.TaskEndStatusCompleted}, ok: true,
				want: []string{}, count: 1},
		}},
		{"a reviving report's call is the task's call from then on", []taskStep{
			{start: shell("r1", true), ok: true, want: []string{startedBg}, count: 1},
			{end: &adapterkit.TaskEnd{ID: "t1", Run: "r1", Status: event.TaskEndStatusCompleted}, ok: true,
				want: []string{completed}, count: 0},
			{patch: &adapterkit.TaskPatch{ID: "t1", Run: "r2", ParentTool: "call2", Title: "vite"}, ok: true,
				want: []string{
					`task.started call2 {"taskId":"t1","kind":"shell","background":true,"output":true,"title":"npm run dev","resumed":true}`,
					`task.updated call2 {"taskId":"t1","title":"vite"}`}, count: 1},
			{end: &adapterkit.TaskEnd{ID: "t1", Run: "r2", Status: event.TaskEndStatusCompleted}, ok: true,
				want: []string{`task.ended call2 {"taskId":"t1","status":"completed"}`}, count: 0},
		}},
		{"patch: only what changed", []taskStep{
			{start: shell("", false), ok: true, want: []string{startedFg}},
			{patch: &adapterkit.TaskPatch{ID: "t1", Title: "vite"}, ok: true,
				want: []string{`task.updated call1 {"taskId":"t1","title":"vite"}`}},
			{patch: &adapterkit.TaskPatch{ID: "t1", Title: "vite"}, ok: true, want: []string{}},
		}},
		{"unknown task or kind", []taskStep{
			{patch: &adapterkit.TaskPatch{ID: "nope", Title: "x"}, ok: false, want: []string{}},
			{start: &adapterkit.TaskStart{ID: "t1", Kind: "local_bash"}, ok: false, want: []string{}},
		}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			var ts adapterkit.Tasks
			for i, s := range c.steps {
				ds, ok := s.run(&ts)
				if ok != s.ok {
					t.Fatalf("step %d: ok %v, want %v", i, ok, s.ok)
				}
				if got := drafted(ds); !slices.Equal(got, s.want) {
					t.Fatalf("step %d: drafts\n%q\nwant\n%q", i, got, s.want)
				}
				if n := ts.Count(); n != s.count {
					t.Fatalf("step %d: count %d, want %d", i, n, s.count)
				}
			}
		})
	}
}

// taskData reads the payload of the one draft ds must be.
func taskData(t *testing.T, ds []event.EventDraft, v any) {
	t.Helper()
	if len(ds) != 1 {
		t.Fatalf("%d drafts, want 1", len(ds))
	}
	if err := json.Unmarshal(ds[0].Data, v); err != nil {
		t.Fatal(err)
	}
}

// checkTaskText checks the clip of a task's title, name and activity.
func checkTaskText(t *testing.T, in, want string) {
	t.Helper()
	var ts adapterkit.Tasks
	var started event.TaskStarted
	ds, _ := ts.Start(adapterkit.TaskStart{ID: "t", Kind: event.TaskKindWorkflow, Title: in, Name: in})
	taskData(t, ds, &started)
	var updated event.TaskUpdated
	ds, _ = ts.Patch(adapterkit.TaskPatch{ID: "t", Activity: &event.TaskActivity{Tool: in, Text: in}})
	taskData(t, ds, &updated)
	if updated.Activity == nil {
		t.Fatal("no activity")
	}
	for _, got := range []string{started.Title, started.Name, updated.Activity.Tool, updated.Activity.Text} {
		if got != want {
			t.Errorf("clipped to %q, want %q", got, want)
		}
	}
}

// checkTaskSummary checks the clip of a task's summary, in a patch and at the end.
func checkTaskSummary(t *testing.T, in, want string) {
	t.Helper()
	var ts adapterkit.Tasks
	ts.Start(adapterkit.TaskStart{ID: "t", Kind: event.TaskKindWorkflow})
	var updated event.TaskUpdated
	ds, _ := ts.Patch(adapterkit.TaskPatch{ID: "t", Summary: in})
	taskData(t, ds, &updated)
	var ended event.TaskEnded
	ds, _ = ts.End(adapterkit.TaskEnd{ID: "t", Status: event.TaskEndStatusCompleted, Summary: in})
	taskData(t, ds, &ended)
	for _, got := range []string{updated.Summary, ended.Summary} {
		if got != want {
			t.Errorf("clipped to %q, want %q", got, want)
		}
	}
}

// Ended tasks are held up to a bound: the oldest end goes, a running one never.
func TestTasksEndedBounded(t *testing.T) {
	var ts adapterkit.Tasks
	n := adapterkit.MaxEndedTasks + 1
	for i := range n {
		id := fmt.Sprint("t", i)
		ts.Start(adapterkit.TaskStart{ID: id, Run: "r1", Kind: event.TaskKindShell, Background: flag(true)})
		ts.End(adapterkit.TaskEnd{ID: id, Run: "r1", Status: event.TaskEndStatusCompleted})
	}
	if ts.Known("t0") || !ts.Known("t1") {
		t.Fatal("the oldest end is still held, or a later one is gone")
	}
	ts.Start(adapterkit.TaskStart{ID: "run", Kind: event.TaskKindShell, Background: flag(true)})
	for i := range adapterkit.MaxEndedTasks {
		id := fmt.Sprint("u", i)
		ts.Start(adapterkit.TaskStart{ID: id, Kind: event.TaskKindShell})
		ts.End(adapterkit.TaskEnd{ID: id, Status: event.TaskEndStatusCompleted})
	}
	if !ts.Known("run") || ts.Count() != 1 {
		t.Fatalf("running task evicted: known %v, count %d", ts.Known("run"), ts.Count())
	}
}

// A task is live from its start to its end, and again once it is started again.
func TestTasksLive(t *testing.T) {
	var ts adapterkit.Tasks
	check := func(when string, want bool) {
		t.Helper()
		if got := ts.Live("a"); got != want {
			t.Fatalf("%s: live %v, want %v", when, got, want)
		}
	}
	check("never started", false)
	ts.Start(adapterkit.TaskStart{ID: "a", Kind: event.TaskKindShell})
	check("started", true)
	ts.End(adapterkit.TaskEnd{ID: "a", Status: event.TaskEndStatusCompleted})
	check("ended", false)
	ts.Start(adapterkit.TaskStart{ID: "a", Kind: event.TaskKindShell})
	check("started again", true)
}

// Running leaves ambient tasks out; Reset forgets every task.
func TestTasksRunningReset(t *testing.T) {
	var ts adapterkit.Tasks
	ts.Start(adapterkit.TaskStart{ID: "a", ParentTool: "ca", Kind: event.TaskKindShell})
	ts.Start(adapterkit.TaskStart{ID: "w", Kind: event.TaskKindMonitor, Ambient: true})
	if got, want := ts.Running(), []adapterkit.RunningTask{{ID: "a", ParentTool: "ca"}}; !slices.Equal(got, want) {
		t.Fatalf("running %v, want %v", got, want)
	}
	ts.Reset()
	if ts.Known("a") || ts.Count() != 0 {
		t.Fatal("Reset kept a task")
	}
}
