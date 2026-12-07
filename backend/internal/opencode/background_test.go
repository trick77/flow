package opencode_test

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"slices"
	"testing"
	"time"

	"github.com/trick77/flow/internal/event"
	"github.com/trick77/flow/internal/opencode"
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
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if got, _ = backgroundCounts(t, r.events()); len(got) == 2 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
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

// A stop of one task while only a cover turn is open (the child runs, the parent is idle) stops that child on its own
// session, the parent is not interrupted, and the run its result wakes is stopped: it is not announced.
func TestTaskStopInCoverTurn(t *testing.T) {
	t.Parallel()
	const child = "ses_child"
	r := subagentRig(t, func(f *fakeServe) { launch(f, "call_sub", child) })
	f := r.f
	childText(f, child, "msg_c", "child at work")
	coverText(t, r, "msg_c:0")
	f.mu.Lock()
	f.jobs = []map[string]any{{"kind": "subagent", "id": child, "sessionID": f.sid, "status": "running",
		"title": "look around"}}
	f.mu.Unlock()
	n := len(f.requests())
	r.taskStop("i1", child)
	waitFor(t, "the child's stop", func() bool { return slices.Contains(f.orderSince(n), "interrupt "+child) })
	if got := f.orderSince(n); !slices.Equal(got, []string{"jobs", "interrupt " + child}) {
		t.Errorf("requests %v, want the job list, then the child's stop alone", got)
	}
	childStopped(f, child)
	f.push(childResult(f, child, "msg_res", "cancelled"))
	muteWakeUp(t, f, "msg_res")
	if starts, _ := turnStarts(t, r.events()); len(starts) != 2 {
		t.Errorf("turn.started %+v, want the owner's and the cover turn alone", starts)
	}
	if len(f.jobCancelIDs()) != 0 {
		t.Errorf("cancels %v, want the child stopped by its session", f.jobCancelIDs())
	}
}

// A stop of one task while a turn is open cancels nothing: the run a muted result wakes could stop the owner's turn.
// The adapter is driven on its own, as the host forwards such a stop whether a turn is open or not.
func TestTaskStopInTurnIgnored(t *testing.T) {
	t.Parallel()
	f := newFake(t)
	f.mu.Lock()
	f.jobs = []map[string]any{runningJob(f, "sh_1")}
	f.mu.Unlock()
	f.onPrompt = func(int, string) {} // the prompt stays queued: the turn stays open
	a := opencode.New(opencode.Config{Client: opencode.NewClient(f.URL(), password), Session: sid,
		Dir: t.TempDir(), Model: model, Reconnect: 10 * time.Millisecond,
		Log: slog.New(slog.NewTextHandler(io.Discard, nil))})
	ctx, cancel := context.WithCancel(context.Background())
	out := make(chan event.EventDraft, 64)
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = a.Run(ctx, out)
	}()
	t.Cleanup(func() {
		cancel()
		<-done
	})
	_ = a.Send(command(t, "c1", event.CmdMessageSend, event.MessageSend{MessageID: "m1", Text: "one",
		Origin: event.MessageOriginUser}))
	waitFor(t, "the post", func() bool { return f.promptCount() == 1 })
	before := f.interruptCount()
	n := len(f.requests())
	_ = a.Send(command(t, "i1", event.CmdTurnInterrupt, event.TurnInterrupt{TaskID: "sh_1"}))
	// A plain stop behind it: once it is seen, the task stop was handled.
	_ = a.Send(command(t, "i2", event.CmdTurnInterrupt, event.TurnInterrupt{}))
	waitFor(t, "the plain stop", func() bool { return f.interruptCount() > before })
	if got := f.orderSince(n); slices.Contains(got, "jobs") || len(f.jobCancelIDs()) != 0 {
		t.Errorf("requests %v, cancels %v: want no job touched", got, f.jobCancelIDs())
	}
}

// At a life's start a subagent's own shell is reported even when the list holds it ahead of the subagent's job: it
// runs under no known call, and is no task the owner can stop.
func TestJobReportsSubagentShellAtLifeStart(t *testing.T) {
	t.Parallel()
	f := newFake(t)
	shell := runningJob(f, "sh_child")
	shell["sessionID"] = "ses_child"
	f.jobs = []map[string]any{shell,
		{"kind": "subagent", "id": "ses_child", "sessionID": f.sid, "status": "running", "title": "look around"}}
	r := newRig(t, opts{serve: f})
	started := r.waitJobReports(event.KindTaskStarted, 2)
	if s := started[0]; s.raw["id"] != "sh_child" || s.raw["noStop"] != true || s.ev.ParentTool != "" {
		t.Errorf("task.started %+v parent %q, want the child's shell without a stop", s.raw, s.ev.ParentTool)
	}
	if s := started[1]; s.raw["id"] != "ses_child" || s.raw["kind"] != "agent" || s.raw["noStop"] != nil {
		t.Errorf("task.started %+v, want the subagent", s.raw)
	}
	waitFor(t, "the count", func() bool {
		got, _ := backgroundCounts(t, r.events())
		return len(got) > 0 && got[len(got)-1] == 2
	})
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
// A job of a session that is none of this session's subagents is not reported.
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
	started := r.waitJobReports(event.KindTaskStarted, 2)
	var shell *jobReport
	for i, s := range started {
		switch s.raw["id"] {
		case "sh_child":
			shell = &started[i]
		case child:
			if s.raw["kind"] != "agent" || s.ev.ParentTool != "call_sub" || s.raw["noStop"] != nil {
				t.Errorf("subagent's task.started %+v parent %q", s.raw, s.ev.ParentTool)
			}
		default:
			t.Errorf("task.started %+v, want the subagent's and its shell's alone", s.raw)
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
	if got, _ := backgroundCounts(t, r.events()); len(got) == 0 || got[len(got)-1] != 2 {
		t.Errorf("session.background %v, want 2 last", got)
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
	if got, _ := backgroundCounts(t, r.events()); got[len(got)-1] != 1 {
		t.Errorf("session.background %v, want the shell's 1 last", got)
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
	waitFor(t, "the count back at 0", func() bool {
		got, _ := backgroundCounts(t, r.events())
		return got[len(got)-1] == 0
	})
	for _, s := range jobReports(t, r.events(), event.KindTaskStarted) {
		if s.raw["id"] == "sh_foreign" {
			t.Errorf("task.started %+v of a foreign session's job", s.raw)
		}
	}
}
