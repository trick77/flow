package opencode_test

import (
	"encoding/json"
	"slices"
	"testing"
	"time"

	"github.com/trick77/flow/internal/event"
)

// backgroundCounts are the session.background counts the log holds, with their seqs, in order.
func backgroundCounts(t *testing.T, evs []event.Event) (counts []int, seqs []int64) {
	t.Helper()
	for _, e := range evs {
		if e.Kind != event.KindSessionBackground {
			continue
		}
		var p event.SessionBackground
		if err := json.Unmarshal(e.Data, &p); err != nil {
			t.Fatal(err)
		}
		counts, seqs = append(counts, p.Count), append(seqs, e.Seq)
	}
	return counts, seqs
}

// taskStop sends the owner's stop of one background task.
func (r *rig) taskStop(id, task string) {
	r.t.Helper()
	if _, err := r.h.Command(command(r.t, id, event.CmdTurnInterrupt, event.TurnInterrupt{TaskID: task})); err != nil {
		r.t.Fatal(err)
	}
}

// A job reported running counts from its task.started until its task.ended, each change logged once behind the report.
func TestJobReportsBackgroundCount(t *testing.T) {
	t.Parallel()
	f := newFake(t)
	r := jobShellRig(t, f)
	started := jobReports(t, r.events(), event.KindTaskStarted)
	got, seqs := backgroundCounts(t, r.events())
	if !slices.Equal(got, []int{1}) || seqs[0] < started[0].ev.Seq {
		t.Fatalf("session.background %v at %v, want 1 after the task.started at %d", got, seqs, started[0].ev.Seq)
	}
	exit := 0
	f.push(shellResult(f, "msg_result", shellJob, "completed", &exit))
	ended := r.waitJobReports(event.KindTaskEnded, 1)
	waitFor(t, "the background count to drop", func() bool {
		got, _ = backgroundCounts(t, r.events())
		return len(got) >= 2
	})
	got, seqs = backgroundCounts(t, r.events())
	if !slices.Equal(got, []int{1, 0}) || seqs[1] < ended[0].ev.Seq {
		t.Errorf("session.background %v at %v, want 1 then 0 after the task.ended at %d", got, seqs, ended[0].ev.Seq)
	}
}

// The owner's stop of one task with no turn open cancels that job alone, and the run its result wakes is stopped
// before the model is called. A task the list does not hold running is nothing to stop.
func TestTaskStopCancelsThatJob(t *testing.T) {
	t.Parallel()
	f := newFake(t)
	r := providerRig(t, f)
	f.mu.Lock()
	f.jobs = []map[string]any{runningJob(f, "sh_1"), runningJob(f, "sh_2")}
	f.interruptReplyFor = func(int) bool { return true }
	f.mu.Unlock()
	n := len(f.requests())
	interrupts := f.interruptCount()
	r.taskStop("i0", "sh_gone")
	r.taskStop("i1", "sh_2")
	waitFor(t, "the cancel", func() bool { return len(f.jobCancelIDs()) == 1 })
	if got := f.jobCancelIDs(); !slices.Equal(got, []string{"sh_2"}) {
		t.Errorf("cancelled %v, want sh_2 alone", got)
	}
	f.push(jobResult(f, "msg_wake", "sh_2", "cancelled"))
	f.push(jsonFrame("session.execution.started", map[string]any{"sessionID": f.sid}))
	f.push(jsonFrame("session.inbox.delivered", map[string]any{"sessionID": f.sid, "inboxID": "msg_wake"}))
	waitFor(t, "the stop of the wake-up", func() bool { return f.interruptCount() > interrupts })
	f.push(jsonFrame("session.execution.interrupted", map[string]any{"sessionID": f.sid, "reason": "user"}))
	r.send("m2", "two")
	evs := r.waitKind(event.KindTurnEnded, 2)
	starts, _ := turnStarts(t, evs)
	if len(starts) != 2 || starts[0].MessageID != "m1" || starts[1].MessageID != "m2" {
		t.Errorf("turn.started %+v, want the two messages' alone", starts)
	}
	want := []string{"jobs", "jobs", "jobcancel", "interrupt", "prompt"}
	if got := f.orderSince(n); !slices.Equal(got, want) {
		t.Errorf("requests %v, want %v", got, want)
	}
	for _, nt := range notices(t, evs) {
		if nt.Code == "interrupt_failed" {
			t.Errorf("notice %+v", nt)
		}
	}
}

// childShellResult is the inbox item the server enqueues for a subagent's session with its own shell job's result.
func childShellResult(child, inbox, job, state string, exit int) string {
	return jsonFrame("session.inbox.enqueued", map[string]any{"inboxID": inbox, "sessionID": child,
		"item": map[string]any{"type": "synthetic", "delivery": "steer", "payload": map[string]any{
			"text":        "<background-result kind=\"shell\" id=\"" + job + "\" state=\"" + state + "\">\n</background-result>",
			"description": "sleep 300; echo finished",
			"metadata":    map[string]any{"source": "shell", "shellID": job, "jobID": job, "state": state, "exit": exit}}}})
}

// A subagent's own background shell is reported under the subagent's call as a task the owner cannot stop, with its
// output readable, and counted; a stop leaves it running; the item with its result, enqueued for the child, ends it.
// A shell of a session this life does not know is a descendant's too, under no call; it goes on when the other ends.
func TestJobReportsSubagentShell(t *testing.T) {
	t.Parallel()
	const child = "ses_child"
	r := subagentRig(t, func(f *fakeServe) {
		f.mu.Lock()
		own := runningJob(f, "sh_child")
		own["sessionID"] = child
		foreign := runningJob(f, "sh_foreign")
		foreign["sessionID"] = "ses_other"
		f.jobs = []map[string]any{own, foreign,
			{"kind": "subagent", "id": child, "sessionID": f.sid, "status": "running", "title": "look around"}}
		f.mu.Unlock()
		launch(f, "call_sub", child)
		f.push(jsonFrame("session.tool.progress", map[string]any{"sessionID": child, "assistantMessageID": "msg_c",
			"id": "call_child_bash", "metadata": map[string]any{"shellID": "sh_child"}}))
	})
	f := r.f
	started := r.waitJobReports(event.KindTaskStarted, 3)
	var shell *jobReport
	for i, s := range started {
		switch s.raw["id"] {
		case "sh_child":
			shell = &started[i]
		case "sh_foreign":
			if s.raw["kind"] != "shell" || s.raw["noStop"] != true || s.ev.ParentTool != "" {
				t.Errorf("unknown descendant's shell task.started %+v parent %q", s.raw, s.ev.ParentTool)
			}
		case child:
			if s.raw["kind"] != "agent" || s.ev.ParentTool != "call_sub" || s.raw["noStop"] != nil {
				t.Errorf("subagent's task.started %+v parent %q", s.raw, s.ev.ParentTool)
			}
		default:
			t.Errorf("task.started %+v, want the subagent's and the two shells' alone", s.raw)
		}
	}
	if shell == nil {
		t.Fatalf("no task.started of the child's shell in %+v", started)
	}
	if shell.raw["kind"] != "shell" || shell.raw["noStop"] != true || shell.raw["output"] != true ||
		shell.raw["background"] != true || shell.ev.ParentTool != "call_sub" {
		t.Errorf("child's shell task.started %+v parent %q, want a shell without a stop under call_sub", shell.raw,
			shell.ev.ParentTool)
	}
	if got, _ := backgroundCounts(t, r.events()); len(got) == 0 || got[len(got)-1] != 3 {
		t.Errorf("session.background %v, want 3 last", got)
	}
	// The subagent ends and its report run with it; its shell goes on, and the stop finds no turn open.
	f.mu.Lock()
	f.jobs = f.jobs[:2]
	f.mu.Unlock()
	childEnds(f, child, "msg_result")
	reportRun(f, "msg_result", "msg_report", "the report")
	r.waitKind(event.KindTurnEnded, 2)
	if ended := jobReports(t, r.events(), event.KindTaskEnded); len(ended) != 1 || ended[0].raw["id"] != child {
		t.Fatalf("task.ended %+v, want the subagent's alone", ended)
	}
	if got, _ := backgroundCounts(t, r.events()); got[len(got)-1] != 2 {
		t.Errorf("session.background %v, want the shells' 2 last", got)
	}
	n := len(f.requests())
	r.backgroundStop("i1")
	waitFor(t, "the job list", func() bool { return slices.Contains(f.orderSince(n), "jobs") })
	time.Sleep(50 * time.Millisecond)
	if got := f.jobCancelIDs(); len(got) != 0 {
		t.Errorf("cancelled %v, want the child's shell left to it", got)
	}
	f.push(childShellResult(child, "msg_child_result", "sh_child", "completed", 3))
	ended := r.waitJobReports(event.KindTaskEnded, 2)
	if e := ended[1]; e.raw["id"] != "sh_child" || e.raw["status"] != "failed" || e.raw["exit"] != float64(3) ||
		e.ev.ParentTool != "call_sub" {
		t.Errorf("task.ended %+v parent %q, want the child's shell failed under call_sub", e.raw, e.ev.ParentTool)
	}
	waitFor(t, "the count back at the other shell's 1", func() bool {
		got, _ := backgroundCounts(t, r.events())
		return got[len(got)-1] == 1
	})
}
