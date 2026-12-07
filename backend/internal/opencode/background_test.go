package opencode_test

import (
	"context"
	"encoding/json"
	"fmt"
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

// splitAtSuccess splits the recorded owner's turn behind the background call's success frame.
func splitAtSuccess(t *testing.T, owner []fixtureFrame) (head, tail []fixtureFrame) {
	t.Helper()
	i := slices.IndexFunc(owner, func(fr fixtureFrame) bool { return fr.typ == "session.tool.success" })
	if i < 0 {
		t.Fatal("the recording holds no success frame")
	}
	return owner[:i+1], owner[i+1:]
}

// A shell whose result comes while its turn still runs is started and ended in that turn, once each: the list read at
// the turn's end no longer holds it and reports nothing, and the next turn's end does not read it again.
func TestJobReportsShellEndsBeforeList(t *testing.T) {
	t.Parallel()
	owner, _, _ := shellRun(t)
	head, tail := splitAtSuccess(t, owner)
	f := newFake(t)
	f.onPrompt = func(n int, prompt string) {
		if n == 0 {
			f.replay(head, backgroundShellSID, backgroundShellInbox, prompt, "")
			exit := 0
			f.push(shellResult(f, "msg_result", shellJob, "completed", &exit))
			f.replay(tail, backgroundShellSID, backgroundShellInbox, prompt, "")
			return
		}
		f.sendFixture(fmt.Sprintf("msg_second%d", n), prompt, "", "")
	}
	r := newRig(t, opts{serve: f})
	r.send("m1", "run it in the background")
	evs := r.waitKind(event.KindTurnEnded, 1)
	_, turns := turnStarts(t, evs)
	started, ended := jobReports(t, evs, event.KindTaskStarted), jobReports(t, evs, event.KindTaskEnded)
	if len(started) != 1 || started[0].ev.Turn != turns[0] || started[0].ev.ParentTool != backgroundCall {
		t.Fatalf("task.started %+v, want the call's one in the turn", started)
	}
	if len(ended) != 1 || ended[0].raw["status"] != "completed" || ended[0].ev.Turn != turns[0] ||
		ended[0].ev.ParentTool != backgroundCall {
		t.Fatalf("task.ended %+v, want completed in the turn", ended)
	}
	if got, _ := backgroundCounts(t, evs); !slices.Equal(got, []int{1, 0}) {
		t.Errorf("session.background %v, want 1 then 0", got)
	}
	n := len(f.requests())
	r.send("m2", "two")
	evs = r.waitKind(event.KindTurnEnded, 2)
	if slices.Contains(f.orderSince(n), "jobs") {
		t.Errorf("requests %v: a job that ended keeps the list read", f.orderSince(n))
	}
	if len(jobReports(t, evs, event.KindTaskStarted)) != 1 || len(jobReports(t, evs, event.KindTaskEnded)) != 1 {
		t.Errorf("task reports %v, want one start and one end", kinds(evs))
	}
}

// A stream break between the shell's announce and its end changes nothing: the reconnect reports it no second time,
// and its result ends it once.
func TestJobReportsShellReconnectBeforeEnd(t *testing.T) {
	t.Parallel()
	f := newFake(t)
	r := jobShellRig(t, f)
	f.mu.Lock()
	f.jobs = []map[string]any{runningJob(f, shellJob)}
	f.mu.Unlock()
	opened := f.eventCount()
	f.closeStreams()
	waitFor(t, "the reconnect", func() bool { return f.eventCount() > opened })
	exit := 0
	f.push(shellResult(f, "msg_result", shellJob, "completed", &exit))
	ended := r.waitJobReports(event.KindTaskEnded, 1)
	if e := ended[0]; e.raw["id"] != shellJob || e.raw["status"] != "completed" || e.ev.ParentTool != backgroundCall {
		t.Errorf("task.ended %+v parent %q", e.raw, e.ev.ParentTool)
	}
	r.send("m2", "two")
	evs := r.waitKind(event.KindTurnEnded, 2)
	if n := len(jobReports(t, evs, event.KindTaskStarted)); n != 1 {
		t.Errorf("%d task.started, want one", n)
	}
	if n := len(jobReports(t, evs, event.KindTaskEnded)); n != 1 {
		t.Errorf("%d task.ended, want one", n)
	}
}

// A break right behind the call's success frame: the turn catches up from its record, which holds the call and its
// shell again, and the shell the frame announced is reported no second time; the list's title follows.
func TestJobReportsShellAnnouncedThenRecord(t *testing.T) {
	t.Parallel()
	owner, _, _ := shellRun(t)
	f := newFake(t)
	list := readMessages(t, backgroundShellMessages)[3:] // the owner's turn: its end, two steps, its prompt
	list[len(list)-1]["id"] = "msg_m2"
	f.messageList = list
	f.active = false
	f.onPrompt = func(n int, prompt string) {
		if n == 0 {
			f.sendFixture(fixtureMessage, prompt, "", "")
			return
		}
		f.mu.Lock()
		f.jobs = []map[string]any{runningJob(f, shellJob)}
		f.mu.Unlock()
		f.replay(owner, backgroundShellSID, backgroundShellInbox, prompt, "session.tool.success")
		f.closeStreams()
	}
	r := newRig(t, opts{serve: f})
	r.send("m1", "one")
	r.waitKind(event.KindTurnEnded, 1)
	r.send("m2", "run it in the background")
	evs := r.waitKind(event.KindTurnEnded, 2)
	_, turns := turnStarts(t, evs)
	started := jobReports(t, evs, event.KindTaskStarted)
	if len(started) != 1 || started[0].raw["id"] != shellJob || started[0].ev.ParentTool != backgroundCall ||
		started[0].ev.Turn != turns[1] {
		t.Fatalf("task.started %+v, want the frame's one: %v", started, kinds(evs))
	}
	var titles []string
	for _, e := range evs {
		if e.Kind != event.KindTaskUpdated {
			continue
		}
		var u event.TaskUpdated
		if err := json.Unmarshal(e.Data, &u); err != nil {
			t.Fatal(err)
		}
		titles = append(titles, u.Title)
	}
	if !slices.Equal(titles, []string{"sleep 300; echo finished"}) {
		t.Errorf("task.updated titles %q, want the list's once", titles)
	}
}

// A subagent's call whose success frame says its shell runs on announces that shell at once, under the subagent's
// call and without a stop. The list does not hold the shell (it ended meanwhile): only the frame can announce it.
func TestJobReportsSubagentShellFromFrame(t *testing.T) {
	t.Parallel()
	const child = "ses_child"
	r := subagentRig(t, func(f *fakeServe) {
		f.mu.Lock()
		f.jobs = []map[string]any{
			{"kind": "subagent", "id": child, "sessionID": f.sid, "status": "running", "title": "look around"}}
		f.mu.Unlock()
		launch(f, "call_sub", child)
		f.push(jsonFrame("session.tool.input.started", map[string]any{"sessionID": child, "id": "call_bash",
			"name": "bash"}))
		f.push(jsonFrame("session.tool.called", map[string]any{"sessionID": child, "id": "call_bash",
			"input": map[string]any{"command": "sleep 300", "description": "wait"}}))
		f.push(jsonFrame("session.tool.success", map[string]any{"sessionID": child, "id": "call_bash",
			"content":  []any{map[string]any{"type": "text", "text": "Command moved to the background"}},
			"metadata": map[string]any{"status": "running", "truncated": false, "shellID": "sh_child"}}))
	})
	evs := r.waitKind(event.KindTurnEnded, 1)
	var shell []jobReport
	for _, s := range jobReports(t, evs, event.KindTaskStarted) {
		if s.raw["id"] == "sh_child" {
			shell = append(shell, s)
		}
	}
	if len(shell) != 1 {
		t.Fatalf("%d task.started of the child's shell, want one: %v", len(shell), kinds(evs))
	}
	s := shell[0]
	if s.raw["noStop"] != true || s.raw["kind"] != "shell" || s.ev.ParentTool != "call_sub" {
		t.Errorf("task.started %+v parent %q, want a shell without a stop under call_sub", s.raw, s.ev.ParentTool)
	}
	var endSeq int64
	for _, e := range evs {
		if e.Kind == event.KindTurnEnded {
			endSeq = e.Seq
		}
	}
	if s.ev.Seq > endSeq {
		t.Errorf("task.started at %d, want before the turn's end at %d", s.ev.Seq, endSeq)
	}
}

// childShellRig runs a turn that starts a subagent with a background shell of its own, then the subagent's end and
// the run that reports it: no turn is open, and the list holds the shell unless gone.
func childShellRig(t *testing.T, o opts, child string, gone bool) *rig {
	t.Helper()
	r := subagentRigWith(t, o, func(f *fakeServe) {
		f.mu.Lock()
		own := runningJob(f, "sh_child")
		own["sessionID"] = child
		f.jobs = []map[string]any{own,
			{"kind": "subagent", "id": child, "sessionID": f.sid, "status": "running", "title": "look around"}}
		f.mu.Unlock()
		launch(f, "call_sub", child)
		f.push(jsonFrame("session.tool.progress", map[string]any{"sessionID": child, "assistantMessageID": "msg_c",
			"id": "call_child_bash", "metadata": map[string]any{"shellID": "sh_child"}}))
	})
	f := r.f
	r.waitJobReports(event.KindTaskStarted, 2)
	f.mu.Lock()
	f.jobs = f.jobs[:1]
	if gone {
		f.jobs = nil
	}
	f.mu.Unlock()
	childEnds(f, child, "msg_result")
	reportRun(f, "msg_result", "msg_report", "the report")
	r.waitKind(event.KindTurnEnded, 2)
	if ended := jobReports(t, r.events(), event.KindTaskEnded); len(ended) != 1 || ended[0].raw["id"] != child {
		t.Fatalf("task.ended %+v, want the subagent's alone", ended)
	}
	return r
}

// A subagent that ended still gets the item with its shell's result: a list that misses the shell once, at the end of
// the turn in between, concludes nothing.
func TestJobReportsSubagentShellOutlivesChild(t *testing.T) {
	t.Parallel()
	const child = "ses_child"
	r := childShellRig(t, opts{}, child, true)
	r.f.push(childShellResult(child, "msg_child_result", "sh_child", "completed", 0))
	ended := r.waitJobReports(event.KindTaskEnded, 2)
	if e := ended[1]; e.raw["id"] != "sh_child" || e.raw["status"] != "completed" || e.ev.ParentTool != "call_sub" {
		t.Errorf("task.ended %+v parent %q, want the child's shell completed under call_sub", e.raw, e.ev.ParentTool)
	}
}

// A deleted subagent's shell that still runs with no turn open is looked for in the job list until it is gone: a list
// that cannot be read keeps the read due, an open turn holds it up, and the shell's end ends it.
func TestJobReportsDeletedSubagentShell(t *testing.T) {
	t.Parallel()
	const (
		child = "ses_child"
		poll  = 20 * time.Millisecond
	)
	r := childShellRig(t, opts{orphanPoll: poll}, child, false)
	f := r.f
	reads := func(n int) int {
		c := 0
		for _, req := range f.orderSince(n) {
			if req == "jobs" {
				c++
			}
		}
		return c
	}
	status := func(code int) {
		f.mu.Lock()
		defer f.mu.Unlock()
		f.jobsStatus = code
	}
	n := len(f.requests())
	time.Sleep(5 * poll)
	if got := reads(n); got != 0 {
		t.Errorf("%d reads of the list for a subagent that only ended", got)
	}
	f.push(jsonFrame("session.deleted", map[string]any{"sessionID": child}))
	waitFor(t, "the list read again", func() bool { return reads(n) >= 3 })
	status(500)
	n = len(f.requests())
	waitFor(t, "the failing list read again", func() bool { return reads(n) >= 3 })
	status(0)
	f.push(jsonFrame("session.execution.started", map[string]any{"sessionID": f.sid}))
	r.waitKind(event.KindTurnStarted, 3)
	n = len(f.requests())
	time.Sleep(5 * poll)
	if got := reads(n); got != 0 {
		t.Errorf("%d reads of the list with a turn open", got)
	}
	f.push(jsonFrame("session.execution.succeeded", map[string]any{"sessionID": f.sid}))
	r.waitKind(event.KindTurnEnded, 3)
	if ended := jobReports(t, r.events(), event.KindTaskEnded); len(ended) != 1 {
		t.Fatalf("task.ended %+v while the list holds the shell", ended)
	}
	f.mu.Lock()
	f.jobs = nil
	f.mu.Unlock()
	ended := r.waitJobReports(event.KindTaskEnded, 2)
	if e := ended[1]; e.raw["id"] != "sh_child" || e.raw["status"] != "stopped" || e.ev.ParentTool != "call_sub" {
		t.Errorf("task.ended %+v parent %q, want the shell stopped under call_sub", e.raw, e.ev.ParentTool)
	}
	waitFor(t, "the count at 0", func() bool {
		got, _ := backgroundCounts(t, r.events())
		return got[len(got)-1] == 0
	})
	n = len(f.requests())
	time.Sleep(5 * poll)
	if got := reads(n); got != 0 {
		t.Errorf("%d reads of the list after the shell ended", got)
	}
}

// At a life's start the running shell of a subagent that idles (no running subagent job names its session) is a task
// without a stop, and the item with its result, enqueued for that session, ends it.
func TestJobReportsIdleSubagentShellAtLifeStart(t *testing.T) {
	t.Parallel()
	f := newFake(t)
	shell := runningJob(f, "sh_idle")
	shell["sessionID"] = "ses_idle"
	f.jobs = []map[string]any{shell,
		{"kind": "subagent", "id": "ses_deep", "sessionID": "ses_idle", "status": "running", "title": "deeper"}}
	r := newRig(t, opts{serve: f})
	s := r.waitJobReports(event.KindTaskStarted, 1)[0]
	if s.raw["id"] != "sh_idle" || s.raw["kind"] != "shell" || s.raw["noStop"] != true || s.ev.ParentTool != "" {
		t.Errorf("task.started %+v parent %q, want the shell without a stop", s.raw, s.ev.ParentTool)
	}
	f.push(childShellResult("ses_idle", "msg_child_result", "sh_idle", "completed", 0))
	if e := r.waitJobReports(event.KindTaskEnded, 1)[0]; e.raw["id"] != "sh_idle" || e.raw["status"] != "completed" {
		t.Errorf("task.ended %+v, want the shell completed", e.raw)
	}
	waitFor(t, "the counts", func() bool {
		got, _ := backgroundCounts(t, r.events())
		return slices.Equal(got, []int{1, 0})
	})
	if got := jobReports(t, r.events(), event.KindTaskStarted); len(got) != 1 {
		t.Errorf("task.started %+v, want the shell's alone", got)
	}
}

// A shell job listed under another id than its shell's is the task its call announced, and its result ends that task
// whichever of the two ids it finds it by.
func TestJobReportsShellJobID(t *testing.T) {
	t.Parallel()
	for _, named := range []bool{false, true} {
		t.Run(fmt.Sprintf("result names the shell %v", named), func(t *testing.T) {
			t.Parallel()
			owner, _, _ := shellRun(t)
			f := newFake(t)
			f.onPrompt = func(n int, prompt string) {
				if n > 0 {
					f.sendFixture(fmt.Sprintf("msg_second%d", n), prompt, "", "")
					return
				}
				job := runningJob(f, shellJob)
				job["id"] = "job_1"
				f.mu.Lock()
				// A result that names the shell needs no list to find the task.
				f.jobs = nil
				if !named {
					f.jobs = []map[string]any{job}
				}
				f.mu.Unlock()
				f.replay(owner, backgroundShellSID, backgroundShellInbox, prompt, "")
			}
			r := newRig(t, opts{serve: f})
			r.send("m1", "run it in the background")
			r.waitKind(event.KindTurnEnded, 1)
			if !named {
				// Two more reads that hold the job: no second task, no miss.
				r.send("m2", "two")
				r.waitKind(event.KindTurnEnded, 2)
				r.send("m3", "three")
				r.waitKind(event.KindTurnEnded, 3)
			}
			md := map[string]any{"source": "shell", "jobID": "job_1", "state": "completed", "exit": 0}
			if named {
				md["shellID"] = shellJob
			}
			f.push(jsonFrame("session.inbox.enqueued", map[string]any{"inboxID": "msg_result", "sessionID": f.sid,
				"item": map[string]any{"type": "synthetic", "payload": map[string]any{"text": "done", "metadata": md}}}))
			ended := r.waitJobReports(event.KindTaskEnded, 1)
			started := jobReports(t, r.events(), event.KindTaskStarted)
			if len(started) != 1 || started[0].raw["id"] != shellJob || started[0].ev.ParentTool != backgroundCall {
				t.Errorf("task.started %+v, want the call's one", started)
			}
			if len(ended) != 1 || ended[0].raw["id"] != shellJob || ended[0].raw["status"] != "completed" {
				t.Errorf("task.ended %+v, want the shell completed once", ended)
			}
			waitFor(t, "the counts", func() bool {
				got, _ := backgroundCounts(t, r.events())
				return slices.Equal(got, []int{1, 0})
			})
		})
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
