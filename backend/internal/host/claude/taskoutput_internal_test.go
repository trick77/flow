package claude

import (
	"encoding/json"
	"testing"

	"github.com/trick77/flow/internal/adapterkit"
	"github.com/trick77/flow/internal/event"
	"github.com/trick77/flow/internal/hostproto"
)

// A task's end names its output file, and TaskOutput hands it out; a task that has not ended names none. The file
// is kept whether the end is the table's (a task it holds) or passes through (one it does not know), and stays known
// when the sidecar goes and its tasks are forgotten.
func TestTaskOutputFile(t *testing.T) {
	a := New(Config{})
	r, _ := countRun(t)
	r.a = a
	r.output = a.noteOutput
	file := "/tmp/claude-65532/-home-flow-work--sessions-spike/s1/tasks/b30guf4k9.output"
	known := "/tmp/claude-65532/-home-flow-work--sessions-spike/s1/tasks/k1.output"
	send := func(m map[string]any) {
		raw, _ := json.Marshal(m)
		r.forward(adapterkit.Draft(event.KindProviderPassthrough, event.ProviderPassthrough{
			Provider: event.ProviderClaude, Name: "system/" + m["subtype"].(string), Raw: raw}))
	}
	send(map[string]any{"type": "system", "subtype": "task_notification", "task_id": "b30guf4k9",
		"status": "completed", "output_file": file})
	send(map[string]any{"type": "system", "subtype": "task_started", "task_id": "k1", "run_id": "r1",
		"task_type": "local_bash"})
	send(map[string]any{"type": "system", "subtype": "task_notification", "task_id": "k1", "run_id": "r1",
		"status": "completed", "output_file": known})
	r.endTasks()

	for id, want := range map[string]string{"b30guf4k9": file, "k1": known} {
		got, err := a.TaskOutput(t.Context(), hostproto.TaskRead{ID: id, Offset: -1, Limit: 1})
		if err != nil || got.File != want || got.Data != nil {
			t.Fatalf("ended task %s: %+v %v", id, got, err)
		}
	}
	if got, err := a.TaskOutput(t.Context(), hostproto.TaskRead{ID: "b2", Offset: -1, Limit: 1}); err != nil ||
		got.File != "" {
		t.Fatalf("running task: %+v %v", got, err)
	}
	if r.output == nil {
		t.Fatal("the reset dropped the output callback")
	}
}
