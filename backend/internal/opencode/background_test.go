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

// A job reported running counts from its job/started until its job/ended, each change logged once behind the report.
func TestJobReportsBackgroundCount(t *testing.T) {
	t.Parallel()
	f := newFake(t)
	r := jobShellRig(t, f)
	started := jobReports(t, r.events(), opencode.JobStartedName)
	got, seqs := backgroundCounts(t, r.events())
	if !slices.Equal(got, []int{1}) || seqs[0] < started[0].ev.Seq {
		t.Fatalf("session.background %v at %v, want 1 after the job/started at %d", got, seqs, started[0].ev.Seq)
	}
	exit := 0
	f.push(shellResult(f, "msg_result", shellJob, "completed", &exit))
	ended := r.waitJobReports(opencode.JobEndedName, 1)
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if got, _ = backgroundCounts(t, r.events()); len(got) == 2 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	got, seqs = backgroundCounts(t, r.events())
	if !slices.Equal(got, []int{1, 0}) || seqs[1] < ended[0].ev.Seq {
		t.Errorf("session.background %v at %v, want 1 then 0 after the job/ended at %d", got, seqs, ended[0].ev.Seq)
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
