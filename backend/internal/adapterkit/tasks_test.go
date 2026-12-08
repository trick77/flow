package adapterkit_test

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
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

func usage(tokens int64) *event.TaskUsage { return &event.TaskUsage{Tokens: tokens} }

func flag(b bool) *bool { return &b }

func TestTasks(t *testing.T) {
	shell := func(run string, bg bool) *adapterkit.TaskStart {
		return &adapterkit.TaskStart{ID: "t1", Run: run, ParentTool: "call1", Kind: event.TaskKindShell,
			Title: "npm run dev", Background: flag(bg), Output: true}
	}
	// unsaid is shell's start without the background flag.
	unsaid := func(run string) *adapterkit.TaskStart {
		s := shell(run, false)
		s.Background = nil
		return s
	}
	startedFg := `task.started call1 {"taskId":"t1","kind":"shell","background":false,"output":true,"title":"npm run dev"}`
	startedBg := `task.started call1 {"taskId":"t1","kind":"shell","background":true,"output":true,"title":"npm run dev"}`
	resumedBg := `task.started call1 {"taskId":"t1","kind":"shell","background":true,"output":true,"title":"npm run dev","resumed":true}`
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
		{"start: older run is late", []taskStep{
			{start: shell("r2", true), ok: true, want: []string{startedBg}, count: 1},
			{start: shell("r1", true), ok: true, want: []string{}, count: 1},
		}},
		{"start: same run twice while running", []taskStep{
			{start: shell("r1", true), ok: true, want: []string{startedBg}, count: 1},
			{start: shell("r1", true), ok: true, want: []string{}, count: 1},
		}},
		{"start: same run after its end is late", []taskStep{
			{start: shell("r1", true), ok: true, want: []string{startedBg}, count: 1},
			{end: &adapterkit.TaskEnd{ID: "t1", Run: "r1", Status: event.TaskEndStatusCompleted}, ok: true,
				want: []string{completed}, count: 0},
			{start: shell("r1", true), ok: true, want: []string{}, count: 0},
		}},
		{"start: anew forgets usage, activity and end", []taskStep{
			{start: shell("r1", true), ok: true, want: []string{startedBg}, count: 1},
			{patch: &adapterkit.TaskPatch{ID: "t1", Run: "r1", Usage: usage(5),
				Activity: &event.TaskActivity{Tool: "Bash"}}, ok: true,
				want:  []string{`task.updated call1 {"taskId":"t1","usage":{"tokens":5},"activity":{"tool":"Bash"}}`},
				count: 1},
			{end: &adapterkit.TaskEnd{ID: "t1", Run: "r1", Status: event.TaskEndStatusFailed, Exit: 2}, ok: true,
				want: []string{`task.ended call1 {"taskId":"t1","status":"failed","exit":2}`}, count: 0},
			{start: shell("r2", true), ok: true, want: []string{startedBg}, count: 1},
			{patch: &adapterkit.TaskPatch{ID: "t1", Run: "r2", Usage: usage(5),
				Activity: &event.TaskActivity{Tool: "Bash"}}, ok: true,
				want:  []string{`task.updated call1 {"taskId":"t1","usage":{"tokens":5},"activity":{"tool":"Bash"}}`},
				count: 1},
		}},
		{"start: without runs an ended task runs anew", []taskStep{
			{start: shell("", true), ok: true, want: []string{startedBg}, count: 1},
			{end: &adapterkit.TaskEnd{ID: "t1", Status: event.TaskEndStatusCompleted}, ok: true,
				want: []string{completed}, count: 0},
			{start: shell("", true), ok: true, want: []string{startedBg}, count: 1},
		}},
		{"start: a newer run stays in the background without the flag", []taskStep{
			{start: shell("r1", true), ok: true, want: []string{startedBg}, count: 1},
			{end: &adapterkit.TaskEnd{ID: "t1", Run: "r1", Status: event.TaskEndStatusCompleted}, ok: true,
				want: []string{completed}, count: 0},
			{start: unsaid("r2"), ok: true, want: []string{startedBg}, count: 1},
			{start: unsaid("r3"), ok: true, want: []string{startedBg}, count: 1},
		}},
		{"start: a newer run in the foreground says so", []taskStep{
			{start: shell("r1", true), ok: true, want: []string{startedBg}, count: 1},
			{end: &adapterkit.TaskEnd{ID: "t1", Run: "r1", Status: event.TaskEndStatusCompleted}, ok: true,
				want: []string{completed}, count: 0},
			{start: shell("r2", false), ok: true, want: []string{startedFg}, count: 0},
		}},
		{"start: a new task without the flag is in the foreground", []taskStep{
			{start: unsaid("r1"), ok: true, want: []string{startedFg}, count: 0},
		}},
		{"start: a restart without runs stays in the background", []taskStep{
			{start: shell("", false), ok: true, want: []string{startedFg}, count: 0},
			{patch: &adapterkit.TaskPatch{ID: "t1", Background: true}, ok: true,
				want: []string{`task.updated call1 {"taskId":"t1","background":true}`}, count: 1},
			{end: &adapterkit.TaskEnd{ID: "t1", Status: event.TaskEndStatusCompleted}, ok: true,
				want: []string{completed}, count: 0},
			{start: unsaid(""), ok: true, want: []string{startedBg}, count: 1},
		}},
		{"start: without a call keeps the held one", []taskStep{
			{start: shell("r1", true), ok: true, want: []string{startedBg}, count: 1},
			{start: &adapterkit.TaskStart{ID: "t1", Run: "r2", Kind: event.TaskKindShell, Title: "npm run dev",
				Output: true}, ok: true, want: []string{startedBg}, count: 1},
		}},
		{"a reviving report's call is the task's call from then on", []taskStep{
			{start: shell("r1", true), ok: true, want: []string{startedBg}, count: 1},
			{end: &adapterkit.TaskEnd{ID: "t1", Run: "r1", Status: event.TaskEndStatusCompleted}, ok: true,
				want: []string{completed}, count: 0},
			{patch: &adapterkit.TaskPatch{ID: "t1", Run: "r2", ParentTool: "call2", Title: "vite"}, ok: true,
				want: []string{
					`task.started call2 {"taskId":"t1","kind":"shell","background":true,"output":true,"title":"npm run dev","resumed":true}`,
					`task.updated call2 {"taskId":"t1","title":"vite"}`}, count: 1},
			{patch: &adapterkit.TaskPatch{ID: "t1", Run: "r2", State: event.TaskRunStatePaused}, ok: true,
				want: []string{`task.updated call2 {"taskId":"t1","state":"paused"}`}, count: 0},
			{end: &adapterkit.TaskEnd{ID: "t1", Run: "r2", Status: event.TaskEndStatusCompleted}, ok: true,
				want: []string{`task.ended call2 {"taskId":"t1","status":"completed"}`}, count: 0},
		}},
		{"a task without a run adopts the first run reported", []taskStep{
			{start: shell("", true), ok: true, want: []string{startedBg}, count: 1},
			{patch: &adapterkit.TaskPatch{ID: "t1", Run: "r2", Title: "vite"}, ok: true,
				want: []string{`task.updated call1 {"taskId":"t1","title":"vite"}`}, count: 1},
			{end: &adapterkit.TaskEnd{ID: "t1", Run: "r1", Status: event.TaskEndStatusCompleted}, ok: true,
				want: []string{}, count: 1},
		}},
		{"patch: unknown task", []taskStep{
			{patch: &adapterkit.TaskPatch{ID: "nope", Title: "x"}, ok: false, want: []string{}},
		}},
		{"patch: older run is late", []taskStep{
			{start: shell("r2", true), ok: true, want: []string{startedBg}, count: 1},
			{patch: &adapterkit.TaskPatch{ID: "t1", Run: "r1", State: event.TaskRunStatePaused}, ok: true,
				want: []string{}, count: 1},
		}},
		{"patch: newer run revives an ended task", []taskStep{
			{start: shell("r1", true), ok: true, want: []string{startedBg}, count: 1},
			{end: &adapterkit.TaskEnd{ID: "t1", Run: "r1", Status: event.TaskEndStatusStopped}, ok: true,
				want: []string{`task.ended call1 {"taskId":"t1","status":"stopped"}`}, count: 0},
			{patch: &adapterkit.TaskPatch{ID: "t1", Run: "r2", ParentTool: "call2", State: event.TaskRunStateRunning,
				Title: "npm run build"}, ok: true,
				want: []string{`task.started call2 {"taskId":"t1","kind":"shell","background":true,"output":true,"title":"npm run dev","resumed":true}`,
					`task.updated call2 {"taskId":"t1","title":"npm run build"}`}, count: 1},
		}},
		{"patch: newer run revives a paused task", []taskStep{
			{start: shell("r1", true), ok: true, want: []string{startedBg}, count: 1},
			{patch: &adapterkit.TaskPatch{ID: "t1", Run: "r1", State: event.TaskRunStatePaused}, ok: true,
				want: []string{`task.updated call1 {"taskId":"t1","state":"paused"}`}, count: 0},
			{patch: &adapterkit.TaskPatch{ID: "t1", Run: "r2"}, ok: true, want: []string{resumedBg}, count: 1},
		}},
		{"patch: same run after the end tells more, never revives", []taskStep{
			{start: shell("r1", true), ok: true, want: []string{startedBg}, count: 1},
			{end: &adapterkit.TaskEnd{ID: "t1", Run: "r1", Status: event.TaskEndStatusCompleted, Summary: "done"},
				ok: true, want: []string{`task.ended call1 {"taskId":"t1","status":"completed","summary":"done"}`}},
			{patch: &adapterkit.TaskPatch{ID: "t1", Run: "r1", State: event.TaskRunStateRunning, Title: "x",
				Summary: "done", Usage: usage(9)}, ok: true,
				want: []string{`task.updated call1 {"taskId":"t1","usage":{"tokens":9}}`}, count: 0},
			{patch: &adapterkit.TaskPatch{ID: "t1", Run: "r1", State: event.TaskRunStateRunning, Usage: usage(9)},
				ok: true, want: []string{}, count: 0},
		}},
		{"patch: without runs after the end tells more", []taskStep{
			{start: shell("", true), ok: true, want: []string{startedBg}, count: 1},
			{end: &adapterkit.TaskEnd{ID: "t1", Status: event.TaskEndStatusCompleted}, ok: true,
				want: []string{completed}},
			{patch: &adapterkit.TaskPatch{ID: "t1", Summary: "all green", State: event.TaskRunStatePaused}, ok: true,
				want: []string{`task.updated call1 {"taskId":"t1","summary":"all green"}`}, count: 0},
		}},
		{"patch: only what changed", []taskStep{
			{start: shell("", false), ok: true, want: []string{startedFg}},
			{patch: &adapterkit.TaskPatch{ID: "t1", Title: "npm run dev", State: event.TaskRunStateRunning,
				Activity: &event.TaskActivity{}, Usage: &event.TaskUsage{}}, ok: true, want: []string{}},
			{patch: &adapterkit.TaskPatch{ID: "t1", Title: "vite", Summary: "s", Usage: usage(3),
				Activity: &event.TaskActivity{Text: "serving"}}, ok: true,
				want: []string{`task.updated call1 {"taskId":"t1","title":"vite","summary":"s","usage":{"tokens":3},"activity":{"text":"serving"}}`}},
			{patch: &adapterkit.TaskPatch{ID: "t1", Title: "vite", Summary: "s", Usage: usage(3),
				Activity: &event.TaskActivity{Text: "serving"}}, ok: true, want: []string{}},
		}},
		{"patch: background only ever turns true", []taskStep{
			{start: shell("", true), ok: true, want: []string{startedBg}, count: 1},
			{patch: &adapterkit.TaskPatch{ID: "t1", Background: false, Title: "y"}, ok: true,
				want: []string{`task.updated call1 {"taskId":"t1","title":"y"}`}, count: 1},
			{patch: &adapterkit.TaskPatch{ID: "t1", Background: true}, ok: true, want: []string{}, count: 1},
		}},
		{"patch: unknown state", []taskStep{
			{start: shell("", true), ok: true, want: []string{startedBg}, count: 1},
			{patch: &adapterkit.TaskPatch{ID: "t1", State: "pending"}, ok: false, want: []string{}, count: 1},
		}},
		{"end: unknown task", []taskStep{
			{end: &adapterkit.TaskEnd{ID: "nope", Status: event.TaskEndStatusCompleted}, ok: false, want: []string{}},
		}},
		{"end: older run is late", []taskStep{
			{start: shell("r2", true), ok: true, want: []string{startedBg}, count: 1},
			{end: &adapterkit.TaskEnd{ID: "t1", Run: "r1", Status: event.TaskEndStatusCompleted}, ok: true,
				want: []string{}, count: 1},
		}},
		{"end: newer run on an ended task", []taskStep{
			{start: shell("r1", true), ok: true, want: []string{startedBg}, count: 1},
			{end: &adapterkit.TaskEnd{ID: "t1", Run: "r1", Status: event.TaskEndStatusCompleted}, ok: true,
				want: []string{completed}},
			{end: &adapterkit.TaskEnd{ID: "t1", Run: "r2", Status: event.TaskEndStatusFailed, Exit: 1}, ok: true,
				want: []string{resumedBg, `task.ended call1 {"taskId":"t1","status":"failed","exit":1}`}, count: 0},
		}},
		{"end: a second end of the same run", []taskStep{
			{start: shell("r1", true), ok: true, want: []string{startedBg}, count: 1},
			{end: &adapterkit.TaskEnd{ID: "t1", Run: "r1", Status: event.TaskEndStatusCompleted, Usage: usage(1)},
				ok: true, want: []string{`task.ended call1 {"taskId":"t1","status":"completed","usage":{"tokens":1}}`}},
			{end: &adapterkit.TaskEnd{ID: "t1", Run: "r1", Status: event.TaskEndStatusStopped, Usage: usage(1)},
				ok: true, want: []string{}},
			{end: &adapterkit.TaskEnd{ID: "t1", Run: "r1", Status: event.TaskEndStatusStopped, Summary: "late"},
				ok: true, want: []string{`task.updated call1 {"taskId":"t1","summary":"late"}`}},
		}},
		{"end: late end of an old run after a resumed run", []taskStep{
			{start: shell("r1", true), ok: true, want: []string{startedBg}, count: 1},
			{end: &adapterkit.TaskEnd{ID: "t1", Run: "r1", Status: event.TaskEndStatusCompleted}, ok: true,
				want: []string{completed}},
			{patch: &adapterkit.TaskPatch{ID: "t1", Run: "r2", State: event.TaskRunStateRunning}, ok: true,
				want: []string{resumedBg}, count: 1},
			{end: &adapterkit.TaskEnd{ID: "t1", Run: "r1", Status: event.TaskEndStatusFailed}, ok: true,
				want: []string{}, count: 1},
			{end: &adapterkit.TaskEnd{ID: "t1", Run: "r2", Status: event.TaskEndStatusCompleted}, ok: true,
				want: []string{completed}, count: 0},
		}},
		{"end: unknown status", []taskStep{
			{start: shell("", true), ok: true, want: []string{startedBg}, count: 1},
			{end: &adapterkit.TaskEnd{ID: "t1", Status: "killed"}, ok: false, want: []string{}, count: 1},
		}},
		{"patch: turns ambient", []taskStep{
			{start: shell("r1", true), ok: true, want: []string{startedBg}, count: 1},
			{patch: &adapterkit.TaskPatch{ID: "t1", Run: "r1", Ambient: true}, ok: true,
				want: []string{`task.updated call1 {"taskId":"t1","ambient":true}`}, count: 0},
			{patch: &adapterkit.TaskPatch{ID: "t1", Run: "r1", Ambient: true}, ok: true, want: []string{}, count: 0},
			{end: &adapterkit.TaskEnd{ID: "t1", Run: "r1", Status: event.TaskEndStatusCompleted, Ambient: true},
				ok: true, want: []string{completed}, count: 0},
		}},
		{"end: turns ambient first", []taskStep{
			{start: shell("r1", true), ok: true, want: []string{startedBg}, count: 1},
			{end: &adapterkit.TaskEnd{ID: "t1", Run: "r1", Status: event.TaskEndStatusCompleted, Ambient: true},
				ok: true, want: []string{`task.updated call1 {"taskId":"t1","ambient":true}`, completed}, count: 0},
		}},
		{"end: a second end turns ambient", []taskStep{
			{start: shell("r1", true), ok: true, want: []string{startedBg}, count: 1},
			{end: &adapterkit.TaskEnd{ID: "t1", Run: "r1", Status: event.TaskEndStatusCompleted}, ok: true,
				want: []string{completed}},
			{end: &adapterkit.TaskEnd{ID: "t1", Run: "r1", Status: event.TaskEndStatusCompleted, Ambient: true},
				ok: true, want: []string{`task.updated call1 {"taskId":"t1","ambient":true}`}},
		}},
		{"start: without a kind a held task keeps kind, output and name", []taskStep{
			{start: &adapterkit.TaskStart{ID: "w", Run: "r1", Kind: event.TaskKindWorkflow, Name: "spec", Output: true},
				ok: true, want: []string{`task.started  {"taskId":"w","kind":"workflow","background":false,"output":true,"name":"spec"}`}},
			{end: &adapterkit.TaskEnd{ID: "w", Run: "r1", Status: event.TaskEndStatusCompleted}, ok: true,
				want: []string{`task.ended  {"taskId":"w","status":"completed"}`}},
			{start: &adapterkit.TaskStart{ID: "w", Run: "r2"}, ok: true,
				want: []string{`task.started  {"taskId":"w","kind":"workflow","background":false,"output":true,"name":"spec"}`}},
		}},
		{"start: a new task without a kind is an agent", []taskStep{
			{start: &adapterkit.TaskStart{ID: "a"}, ok: true,
				want: []string{`task.started  {"taskId":"a","kind":"agent","background":false,"output":false}`}},
		}},
		{"start: unknown kind", []taskStep{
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

func TestTasksClip(t *testing.T) {
	long := strings.Repeat("ä", adapterkit.MaxTaskSummary+10)
	var ts adapterkit.Tasks
	ds, _ := ts.Start(adapterkit.TaskStart{ID: "t", Kind: event.TaskKindWorkflow, Title: long, Name: long})
	ds2, _ := ts.Patch(adapterkit.TaskPatch{ID: "t", Summary: long, Activity: &event.TaskActivity{Tool: long, Text: long}})
	ds3, _ := ts.End(adapterkit.TaskEnd{ID: "t", Status: event.TaskEndStatusCompleted, Summary: long + "x"})
	text, summary := strings.Repeat("ä", adapterkit.MaxTaskText), strings.Repeat("ä", adapterkit.MaxTaskSummary)
	want := []string{
		fmt.Sprintf(` {"taskId":"t","kind":"workflow","background":false,"output":false,"title":%q,"name":%q}`, text, text),
		fmt.Sprintf(` {"taskId":"t","summary":%q,"activity":{"tool":%q,"text":%q}}`, summary, text, text),
		fmt.Sprintf(` {"taskId":"t","status":"completed","summary":%q}`, summary),
	}
	for i, d := range [][]event.EventDraft{ds, ds2, ds3} {
		if len(d) != 1 {
			t.Fatalf("draft %d: %d drafts", i, len(d))
		}
		if got := fmt.Sprintf("%s %s", d[0].ParentTool, d[0].Data); got != want[i] {
			t.Errorf("draft %d:\n%s\nwant\n%s", i, got, want[i])
		}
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

func TestTasksEndedBounded(t *testing.T) {
	var ts adapterkit.Tasks
	n := adapterkit.MaxEndedTasks + 1
	for i := range n {
		id := fmt.Sprint("t", i)
		if _, ok := ts.Start(adapterkit.TaskStart{ID: id, Run: "r1", Kind: event.TaskKindShell, Background: flag(true)}); !ok {
			t.Fatalf("start %s", id)
		}
		if _, ok := ts.End(adapterkit.TaskEnd{ID: id, Run: "r1", Status: event.TaskEndStatusCompleted}); !ok {
			t.Fatalf("end %s", id)
		}
	}
	if ts.Known("t0") {
		t.Fatal("the oldest end is still held")
	}
	if !ts.Known("t1") || !ts.Known(fmt.Sprint("t", n-1)) {
		t.Fatal("an end within the bound is gone")
	}
	if _, ok := ts.Patch(adapterkit.TaskPatch{ID: "t0", Run: "r2"}); ok {
		t.Fatal("an evicted task is still known to Patch")
	}
	if _, ok := ts.End(adapterkit.TaskEnd{ID: "t0", Run: "r2", Status: event.TaskEndStatusCompleted}); ok {
		t.Fatal("an evicted task is still known to End")
	}
	// A revived task leaves the ended list: it is not evicted while it runs.
	if ds, _ := ts.Patch(adapterkit.TaskPatch{ID: "t1", Run: "r2"}); len(ds) != 1 {
		t.Fatalf("revive: %d drafts", len(ds))
	}
	for i := range adapterkit.MaxEndedTasks {
		id := fmt.Sprint("u", i)
		ts.Start(adapterkit.TaskStart{ID: id, Kind: event.TaskKindShell})
		ts.End(adapterkit.TaskEnd{ID: id, Status: event.TaskEndStatusCompleted})
	}
	if !ts.Known("t1") || ts.Count() != 1 {
		t.Fatalf("running task evicted: known %v, count %d", ts.Known("t1"), ts.Count())
	}
}

func TestTasksRunningKnownReset(t *testing.T) {
	var ts adapterkit.Tasks
	ts.Start(adapterkit.TaskStart{ID: "a", ParentTool: "ca", Kind: event.TaskKindShell})
	ts.Start(adapterkit.TaskStart{ID: "w", Kind: event.TaskKindMonitor, Ambient: true})
	ts.Start(adapterkit.TaskStart{ID: "b", ParentTool: "cb", Kind: event.TaskKindAgent, Background: flag(true)})
	ts.Start(adapterkit.TaskStart{ID: "c", Kind: event.TaskKindJob})
	ts.Patch(adapterkit.TaskPatch{ID: "b", State: event.TaskRunStatePaused})
	ts.End(adapterkit.TaskEnd{ID: "c", Status: event.TaskEndStatusCompleted})
	// One that turns ambient later is left out like one that started so.
	ts.Start(adapterkit.TaskStart{ID: "q", Kind: event.TaskKindShell, Background: flag(true)})
	ts.Patch(adapterkit.TaskPatch{ID: "q", Ambient: true})
	want := []adapterkit.RunningTask{{ID: "a", ParentTool: "ca"}, {ID: "b", ParentTool: "cb"}}
	if got := ts.Running(); !slices.Equal(got, want) {
		t.Fatalf("running %v, want %v", got, want)
	}
	for id, known := range map[string]bool{"a": true, "w": true, "b": true, "c": true, "x": false} {
		if ts.Known(id) != known {
			t.Errorf("Known(%s) = %v", id, !known)
		}
	}
	ts.Reset()
	if ts.Known("a") || ts.Known("c") || len(ts.Running()) != 0 || ts.Count() != 0 {
		t.Fatal("Reset kept a task")
	}
}
