package claude

import (
	"encoding/json"
	"testing"

	"github.com/trick77/flow/internal/adapterkit"
	"github.com/trick77/flow/internal/event"
	"github.com/trick77/flow/internal/hostproto"
)

// A task's end names its output file, and TaskOutput hands it out; a task that has not ended names none. The file
// stays known when the sidecar goes and its tasks are forgotten.
func TestTaskOutputFile(t *testing.T) {
	a := New(Config{})
	r, _ := countRun(t)
	r.a = a
	r.tasks.output = a.noteOutput
	file := "/tmp/claude-65532/-home-flow-work--sessions-spike/s1/tasks/b30guf4k9.output"
	raw, _ := json.Marshal(map[string]any{"type": "system", "subtype": "task_notification", "task_id": "b30guf4k9",
		"status": "completed", "output_file": file})
	r.forward(adapterkit.Draft(event.KindProviderPassthrough, event.ProviderPassthrough{Provider: event.ProviderClaude,
		Name: "system/task_notification", Raw: raw}))
	r.tasks.unreported()

	got, err := a.TaskOutput(t.Context(), hostproto.TaskRead{ID: "b30guf4k9", Offset: -1, Limit: 1})
	if err != nil || got.File != file || got.Data != nil {
		t.Fatalf("ended task: %+v %v", got, err)
	}
	if got, err := a.TaskOutput(t.Context(), hostproto.TaskRead{ID: "b2", Offset: -1, Limit: 1}); err != nil ||
		got.File != "" {
		t.Fatalf("running task: %+v %v", got, err)
	}
	if r.tasks.output == nil {
		t.Fatal("the reset dropped the output callback")
	}
}
