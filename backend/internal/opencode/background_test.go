package opencode_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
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
	f.push(childShellResult(child, "msg_child_result", "sh_child", "completed", 3))
	ended := r.waitJobReports(event.KindTaskEnded, 2)
	if got := f.jobCancelIDs(); len(got) != 0 {
		t.Errorf("cancelled %v, want the child's shell left to it", got)
	}
	if e := ended[1]; e.raw["id"] != "sh_child" || e.raw["status"] != "failed" || e.raw["exit"] != float64(3) ||
		e.ev.ParentTool != "call_sub" {
		t.Errorf("task.ended %+v parent %q, want the child's shell failed under call_sub", e.raw, e.ev.ParentTool)
	}
	waitFor(t, "the count back at the other shell's 1", func() bool {
		got, _ := backgroundCounts(t, r.events())
		return got[len(got)-1] == 1
	})
}

// shellChild is the subagent of the tests below, whose background shell sh_child outlives its round.
const shellChild = "ses_child"

// setJobs replaces the jobs the list holds.
func (f *fakeServe) setJobs(jobs ...map[string]any) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.jobs = jobs
}

// childRefusal refuses reads of the subagent's message list with a 500 while on, and counts the refused ones.
type childRefusal struct {
	on     atomic.Bool
	served atomic.Int64
}

// refuseChildRecord puts the refusal in front of the fake; before the rig starts.
func refuseChildRecord(t *testing.T, f *fakeServe) *childRefusal {
	t.Helper()
	c := &childRefusal{}
	f.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if c.on.Load() && req.URL.Path == "/api/session/"+shellChild+"/message" {
			w.WriteHeader(http.StatusInternalServerError)
			c.served.Add(1)
			return
		}
		f.ServeHTTP(w, req)
	}))
	t.Cleanup(f.srv.Close)
	return c
}

// idleChildShellRig returns with the subagent's round and its report over and its background shell still running, one
// started as persistent, which holds no report back: two turns ended, the shell and the subagent reported started, the
// subagent alone ended.
func idleChildShellRig(t *testing.T, o opts) *rig {
	t.Helper()
	if o.serve == nil {
		o.serve = newFake(t)
	}
	// Cover turns opened later for the woken subagent end after this wait, as no report run follows those. It does not
	// run for the first round: that ends inside the owner's turn, and its report run opens a turn of its own.
	o.reportTimeout = 50 * time.Millisecond
	o.serve.active = false
	r := subagentRigWith(t, o, func(f *fakeServe) {
		f.mu.Lock()
		own := runningJob(f, "sh_child")
		own["sessionID"] = shellChild
		f.jobs = []map[string]any{own}
		f.mu.Unlock()
		launch(f, "call_sub", shellChild)
		f.push(jsonFrame("session.tool.success", map[string]any{"sessionID": shellChild, "id": "call_child_bash",
			"content":  []any{map[string]any{"type": "text", "text": "running in the background"}},
			"metadata": map[string]any{"shellID": "sh_child", "status": "running"}}))
		childStep(f, shellChild, "msg_c1", "started a shell", 100, 10)
		childEnds(f, shellChild, "msg_result")
	})
	r.waitJobReports(event.KindTaskEnded, 1)
	reportRun(r.f, "msg_result", "msg_report", "the report")
	evs := r.waitKind(event.KindTurnEnded, 2)
	if n := len(endsOf(t, evs, "sh_child")); n != 0 {
		t.Fatalf("the shell ended %d times before the break", n)
	}
	return r
}

// endsOf are the logged ends of one task.
func endsOf(t *testing.T, evs []event.Event, task string) []jobReport {
	t.Helper()
	return slices.DeleteFunc(jobReports(t, evs, event.KindTaskEnded), func(e jobReport) bool { return e.raw["id"] != task })
}

// shellEntry is the subagent's record entry with its shell's result.
func shellEntry(exit int) map[string]any {
	return map[string]any{"id": "msg_shell", "type": "synthetic", "metadata": map[string]any{"source": "shell",
		"shellID": "sh_child", "jobID": "sh_child", "state": "completed", "exit": exit}}
}

// grandChild is a subagent of the subagent's own.
const grandChild = "ses_grand"

// grandEntry is the subagent's record entry with its own subagent's result.
func grandEntry() map[string]any {
	return map[string]any{"id": "msg_grand", "type": "synthetic",
		"metadata": map[string]any{"source": "subagent", "childID": grandChild, "state": "completed"}}
}

// breakWith ends the shell while the stream is down: the jobs still listed and the subagent's record, whose newest
// entries, newest first, are given, and whose first round is always the same.
func breakWith(f *fakeServe, jobs []map[string]any, newest ...map[string]any) {
	f.mu.Lock()
	f.jobs = jobs
	f.shellChildRecord(newest...)
	f.mu.Unlock()
	f.closeStreams()
}

// shellChildRecord sets the subagent's record: the given entries, newest first, on top of its first round. The caller
// holds the lock.
func (f *fakeServe) shellChildRecord(newest ...map[string]any) {
	f.messageBySession = map[string][]map[string]any{shellChild: append(slices.Clone(newest),
		idleEntry("msg_cidle", "succeeded"), recordStep("msg_c1", "started a shell", 100, 10), childPrompt())}
}

// setChildActive says whether the active list holds the subagent.
func (f *fakeServe) setChildActive(active bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.activeChildren = map[string]bool{}
	if active {
		f.activeChildren[shellChild] = true
	}
}

// subagentStarts are the logged starts of the subagent's row.
func subagentStarts(t *testing.T, evs []event.Event) []jobReport {
	t.Helper()
	return slices.DeleteFunc(jobReports(t, evs, event.KindTaskStarted),
		func(s jobReport) bool { return s.raw["id"] != shellChild })
}

func childReads(f *fakeServe) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.childMessageCalls[shellChild]
}

// A subagent's shell that ended in a break ends with the result the subagent's record holds, the subagent idle and no
// turn following. The lost frame coming after all ends nothing again.
func TestSubagentShellEndsInBreak(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		exit   int
		status string
	}{{3, "failed"}} {
		t.Run(tc.status, func(t *testing.T) {
			t.Parallel()
			r := idleChildShellRig(t, opts{})
			breakWith(r.f, nil, shellEntry(tc.exit))
			var ends []jobReport
			r.waitLog("the shell's end", func(evs []event.Event) bool {
				ends = endsOf(t, evs, "sh_child")
				return len(ends) > 0
			})
			if e := ends[0]; e.raw["status"] != tc.status || e.raw["exit"] != float64(tc.exit) || e.ev.ParentTool != "call_sub" {
				t.Errorf("task.ended %+v parent %q, want %s with exit %d under call_sub", e.raw, e.ev.ParentTool, tc.status, tc.exit)
			}
			waitFor(t, "the new stream", func() bool { return r.f.connectedCount() == 2 })
			r.f.push(childShellResult(shellChild, "msg_shell", "sh_child", "completed", tc.exit))
			childText(r.f, shellChild, "msg_after", "after the late frame")
			waitFor(t, "the frame after the late one", func() bool { return blockCount(r.events(), "msg_after:0") == 1 })
			if ends = endsOf(t, r.events(), "sh_child"); len(ends) != 1 {
				t.Errorf("task.ended %+v, want the shell's once", ends)
			}
		})
	}
}

// A result the subagent's record does not hold is concluded by the job list as before: the reconnect's look counts as
// no miss, the first turn's end that misses the shell leaves it, the second ends it stopped.
func TestSubagentShellResultMissing(t *testing.T) {
	t.Parallel()
	r := idleChildShellRig(t, opts{})
	breakWith(r.f, nil)
	waitFor(t, "the look into the subagent's record", func() bool { return childReads(r.f) >= 1 })
	r.send("m2", "two")
	if ends := endsOf(t, r.waitKind(event.KindTurnEnded, 3), "sh_child"); len(ends) != 0 {
		t.Fatalf("task.ended %+v after one miss, want none", ends)
	}
	r.send("m3", "three")
	ends := endsOf(t, r.waitKind(event.KindTurnEnded, 4), "sh_child")
	if len(ends) != 1 || ends[0].raw["status"] != "stopped" {
		t.Errorf("task.ended %+v, want the shell's stopped at the second miss", ends)
	}
}

// A record that cannot be read concludes nothing, however often: the shell neither ends nor counts as missed. Read at
// last at a turn's end, it ends the shell with its result, and the answer that result woke the subagent for is shown
// without another break.
func TestSubagentShellRecordUnreadable(t *testing.T) {
	t.Parallel()
	f := newFake(t)
	refusal := refuseChildRecord(t, f)
	r := idleChildShellRig(t, opts{serve: f})
	refusal.on.Store(true)
	breakWith(f, nil, idleEntry("msg_cidle2", "succeeded"), recordStep("msg_c2", "the shell is done", 200, 20), shellEntry(3))
	waitFor(t, "the reconnect's look", func() bool { return refusal.served.Load() == 1 })
	for i, m := range []string{"m2", "m3", "m4"} {
		r.send(m, "go on")
		evs := r.waitKind(event.KindTurnEnded, 3+i)
		if got := refusal.served.Load(); got != int64(2+i) {
			t.Fatalf("%d looks refused at %s's end, want %d", got, m, 2+i)
		}
		if ends := endsOf(t, evs, "sh_child"); len(ends) != 0 {
			t.Fatalf("task.ended %+v from a record nobody could read", ends)
		}
	}
	refusal.on.Store(false)
	r.send("m5", "and now")
	evs := r.waitLog("the subagent's answer", func(evs []event.Event) bool { return blockCount(evs, "msg_c2:0") == 1 })
	if ends := endsOf(t, evs, "sh_child"); len(ends) != 1 || ends[0].raw["status"] != "failed" || ends[0].raw["exit"] != float64(3) {
		t.Errorf("task.ended %+v, want the shell's failed with exit 3", ends)
	}
	if parent, turn, _ := parentOf(evs, "msg_c2:0"); parent != "call_sub" || turn == "" {
		t.Errorf("the answer: parent %q turn %q, want the call in a turn", parent, turn)
	}
	// The turn opened for the woken subagent ends: nothing holds the subagent running any more.
	evs = r.waitKind(event.KindTurnEnded, 7)
	if ends := endsOf(t, evs, shellChild); len(ends) != 1 {
		t.Errorf("the subagent's task.ended %+v, want its first round's alone", ends)
	}
}

// The subagent still works on the result when the stream is back, which the active list says and the job list does not:
// its row runs again, as at a round's start frame, in a turn opened for its work, and its end frame ends the row once
// more.
func TestSubagentShellWokenStillRunning(t *testing.T) {
	t.Parallel()
	r := idleChildShellRig(t, opts{})
	f := r.f
	f.setChildActive(true)
	breakWith(f, nil, recordStep("msg_c2", "looking at it", 200, 20), shellEntry(0))
	r.waitLog("the subagent's text", func(evs []event.Event) bool { return blockCount(evs, "msg_c2:0") == 1 })
	evs := r.waitKind(event.KindTurnStarted, 3)
	started := subagentStarts(t, evs)
	if len(started) != 2 || started[1].ev.ParentTool != "call_sub" {
		t.Errorf("the subagent's task.started %+v, want a second under call_sub", started)
	}
	childText(f, shellChild, "msg_c3", "done")
	coverText(t, r, "msg_c3:0")
	f.push(jsonFrame("session.execution.succeeded", map[string]any{"sessionID": shellChild}))
	evs = r.waitKind(event.KindTurnEnded, 3)
	if ends := endsOf(t, evs, shellChild); len(ends) != 2 || ends[1].raw["status"] != "completed" {
		t.Errorf("the subagent's task.ended %+v, want one per round", ends)
	}
}

// The frame with the shell's result was lost and no reconnect follows: a turn's end finds the result in the subagent's
// record, and the active list then says the subagent works on it, though the job list does not hold it. Its row runs
// again until its own end frame.
func TestSubagentShellWokenFoundAtTurnEnd(t *testing.T) {
	t.Parallel()
	r := idleChildShellRig(t, opts{})
	f := r.f
	f.setChildActive(true)
	f.mu.Lock()
	f.jobs = nil
	f.shellChildRecord(recordStep("msg_c2", "looking at it", 200, 20), shellEntry(0))
	f.mu.Unlock()
	r.send("m2", "two")
	r.waitLog("the subagent's row running again", func(evs []event.Event) bool { return len(subagentStarts(t, evs)) == 2 })
	childText(f, shellChild, "msg_c3", "done")
	coverText(t, r, "msg_c3:0")
	evs := r.events()
	for _, block := range []string{"msg_c2:0", "msg_c3:0"} {
		if parent, _, _ := parentOf(evs, block); parent != "call_sub" || blockCount(evs, block) != 1 {
			t.Errorf("text %s logged %d times, parent %q, want once under call_sub", block, blockCount(evs, block), parent)
		}
	}
	if ends := endsOf(t, evs, shellChild); len(ends) != 1 {
		t.Errorf("the subagent's task.ended %+v while it works, want its first round's alone", ends)
	}
	f.push(jsonFrame("session.execution.succeeded", map[string]any{"sessionID": shellChild}))
	evs = r.waitKind(event.KindTurnEnded, 4)
	if ends := endsOf(t, evs, shellChild); len(ends) != 2 || ends[1].raw["status"] != "completed" {
		t.Errorf("the subagent's task.ended %+v, want one per round", ends)
	}
	if n := f.connectedCount(); n != 1 {
		t.Errorf("%d streams, want the first alone", n)
	}
}

// runningChildRig returns with a subagent in its first round, a call of its open, in the turn opened for its work; the
// job list holds it running from here on, and the parent's run is over.
func runningChildRig(t *testing.T) *rig {
	t.Helper()
	f := newFake(t)
	f.active = false
	f.dropJobOnStop()
	r := breakRig(t, opts{serve: f, reportTimeout: 50 * time.Millisecond})
	f.push(jsonFrame("session.tool.input.started", map[string]any{"sessionID": shellChild, "id": "call_c", "name": "shell"}))
	f.push(jsonFrame("session.tool.called", map[string]any{"sessionID": shellChild, "id": "call_c",
		"input": map[string]any{"command": "sleep 90"}}))
	r.waitLog("the subagent's call", func(evs []event.Event) bool { return toolEnd(evs, "call_c") == "open" })
	f.mu.Lock()
	f.jobs = []map[string]any{{"kind": "subagent", "id": shellChild, "sessionID": f.sid, "status": "running"}}
	f.messageBySession = map[string][]map[string]any{shellChild: {recordStep("msg_c1", "child at work", 100, 10),
		childPrompt()}}
	f.messageList = []map[string]any{idleEntry("msg_lidle", "succeeded"), {"id": firstPrompt, "type": "user"}}
	f.mu.Unlock()
	return r
}

// toolEnd is the status the call's row ended with, "open" while it has not, "" when it never started.
func toolEnd(evs []event.Event, call string) event.ToolStatus {
	var status event.ToolStatus
	for _, e := range evs {
		var p struct {
			ToolID string           `json:"toolId"`
			Status event.ToolStatus `json:"status"`
		}
		if (e.Kind != event.KindToolStarted && e.Kind != event.KindToolFinished) || json.Unmarshal(e.Data, &p) != nil ||
			p.ToolID != call {
			continue
		}
		if status = p.Status; e.Kind == event.KindToolStarted {
			status = "open"
		}
	}
	return status
}

// A server restart cut the subagent's round off: the job list goes on holding it running, but nothing executes and its
// record shows no end. It ends stopped, its open call with it, and the turn opened for it ends.
func TestSubagentGoneThoughJobListed(t *testing.T) {
	t.Parallel()
	r := runningChildRig(t)
	r.f.closeStreams()
	evs := r.waitKind(event.KindTurnEnded, 2)
	if ends := endsOf(t, evs, shellChild); len(ends) != 1 || ends[0].raw["status"] != "stopped" {
		t.Errorf("the subagent's task.ended %+v, want one, stopped", ends)
	}
	if got := toolEnd(evs, "call_c"); got != event.ToolStatusInterrupted {
		t.Errorf("the subagent's open call ended %q, want interrupted", got)
	}
	if te := lastTurnEnded(t, evs); te.Outcome != event.TurnOutcomeCompleted {
		t.Errorf("turn.ended %+v, want the turn opened for the subagent completed", te)
	}
}

// The subagent's round ended in the break and nothing executes, while the job list still holds it running: it ends with
// the outcome its record holds, not taken for one woken again.
func TestSubagentEndedThoughJobListed(t *testing.T) {
	t.Parallel()
	r := runningChildRig(t)
	f := r.f
	f.mu.Lock()
	f.messageBySession[shellChild] = append([]map[string]any{idleEntry("msg_cidle", "failed"),
		recordStep("msg_c2", "it broke", 200, 20)}, f.messageBySession[shellChild]...)
	f.mu.Unlock()
	f.closeStreams()
	evs := r.waitKind(event.KindTurnEnded, 2)
	if ends := endsOf(t, evs, shellChild); len(ends) != 1 || ends[0].raw["status"] != "failed" {
		t.Errorf("the subagent's task.ended %+v, want one, failed", ends)
	}
	if n := blockCount(evs, "msg_c2:0"); n != 1 {
		t.Errorf("text msg_c2:0 logged %d times, want once", n)
	}
}

// An active list that cannot be read ends no subagent whose record shows no end, however often its record is read; once
// the list answers that it still runs, the subagent goes on.
func TestSubagentActiveListUnreadable(t *testing.T) {
	t.Parallel()
	r := runningChildRig(t)
	f := r.f
	f.setChildActive(true)
	f.mu.Lock()
	f.activeStatus = http.StatusInternalServerError
	f.mu.Unlock()
	before := childReads(f)
	f.closeStreams()
	// The third read of its record comes after the second conclusion without the list.
	waitFor(t, "the subagent's record read again", func() bool { return childReads(f) >= before+3 })
	if ends := endsOf(t, r.events(), shellChild); len(ends) != 0 {
		t.Fatalf("the subagent's task.ended %+v without a list to say so", ends)
	}
	f.mu.Lock()
	f.activeStatus = 0
	calls := f.activeCalls
	f.mu.Unlock()
	waitFor(t, "the list read", func() bool {
		f.mu.Lock()
		defer f.mu.Unlock()
		return f.activeCalls > calls
	})
	childText(f, shellChild, "msg_c2", "still at work")
	coverText(t, r, "msg_c2:0")
	f.setJobs()
	f.push(jsonFrame("session.execution.succeeded", map[string]any{"sessionID": shellChild}))
	evs := r.waitKind(event.KindTurnEnded, 2)
	if ends := endsOf(t, evs, shellChild); len(ends) != 1 || ends[0].raw["status"] != "completed" {
		t.Errorf("the subagent's task.ended %+v, want one, completed", ends)
	}
}

// The owner's stop of the row of a subagent its own shell's result woke interrupts the subagent's session, though the
// job list does not hold it, and the row ends stopped.
func TestTaskStopWokenSubagent(t *testing.T) {
	t.Parallel()
	f := newFake(t)
	f.onChildInterrupt = func(session string) {
		f.push(jsonFrame("session.execution.interrupted", map[string]any{"sessionID": session, "reason": "user"}))
	}
	r := idleChildShellRig(t, opts{serve: f})
	f.setChildActive(true)
	f.mu.Lock()
	f.jobs = nil
	f.mu.Unlock()
	f.push(childShellResult(shellChild, "msg_shell", "sh_child", "completed", 0))
	f.push(jsonFrame("session.execution.started", map[string]any{"sessionID": shellChild}))
	childText(f, shellChild, "msg_c2", "looking at it")
	coverText(t, r, "msg_c2:0")
	r.taskStop("i1", shellChild)
	evs := r.waitKind(event.KindTurnEnded, 3)
	if got := f.childInterrupts(); !slices.Equal(got, []string{shellChild}) {
		t.Errorf("interrupted %v, want the subagent once", got)
	}
	if ends := endsOf(t, evs, shellChild); len(ends) != 2 || ends[1].raw["status"] != "stopped" {
		t.Errorf("the subagent's task.ended %+v, want the second round's stopped", ends)
	}
	for _, nt := range notices(t, evs) {
		if nt.Code == "interrupt_failed" {
			t.Errorf("notice %+v", nt)
		}
	}
}

// The owner's stop of a subagent that had ended, its end frame not here yet, stops nothing: the row ends completed and
// the run that reports its result is shown, not stopped.
func TestTaskStopEndedSubagent(t *testing.T) {
	t.Parallel()
	f := newFake(t)
	f.active = false
	f.childEnded = map[string]bool{shellChild: true}
	r := breakRig(t, opts{serve: f})
	interrupts := f.interruptCount()
	r.taskStop("i1", shellChild)
	// The adapter's loop is in the call from here on: it takes the frames below only once the stop is handled.
	waitFor(t, "the subagent's interrupt", func() bool { return len(f.childInterrupts()) == 1 })
	childEnds(f, shellChild, "msg_result")
	reportRun(f, "msg_result", "msg_report", "the report")
	evs := r.waitKind(event.KindTurnEnded, 2)
	if n := blockCount(evs, "msg_report:0"); n != 1 {
		t.Errorf("the report logged %d times, want once", n)
	}
	if n := f.interruptCount(); n != interrupts {
		t.Errorf("%d interrupts of the parent, want none", n-interrupts)
	}
	if ends := endsOf(t, evs, shellChild); len(ends) != 1 || ends[0].raw["status"] != "completed" {
		t.Errorf("the subagent's task.ended %+v, want one, completed", ends)
	}
	if te := lastTurnEnded(t, evs); te.Outcome != event.TurnOutcomeCompleted {
		t.Errorf("turn.ended %+v, want completed", te)
	}
	for _, nt := range notices(t, evs) {
		if nt.Code == "interrupt_failed" {
			t.Errorf("notice %+v", nt)
		}
	}
}

// Two background shells of an idle subagent end in one break and each result woke it for a round of its own: both
// rounds are shown and counted once, whichever shell's id sorts first, as the shells are asked about in that order.
func TestSubagentShellsWakeTwoRounds(t *testing.T) {
	t.Parallel()
	for _, first := range []string{"sh_a", "sh_z"} {
		t.Run(first+" before sh_child", func(t *testing.T) {
			t.Parallel()
			r := idleChildShellRig(t, opts{})
			r.f.push(jsonFrame("session.tool.success", map[string]any{"sessionID": shellChild, "id": "call_child_bash2",
				"content":  []any{map[string]any{"type": "text", "text": "running in the background"}},
				"metadata": map[string]any{"shellID": first, "status": "running"}}))
			r.waitLog("the second shell", func(evs []event.Event) bool {
				return slices.ContainsFunc(jobReports(t, evs, event.KindTaskStarted),
					func(s jobReport) bool { return s.raw["id"] == first })
			})
			result := map[string]any{"id": "msg_first", "type": "synthetic", "metadata": map[string]any{"source": "shell",
				"shellID": first, "jobID": first, "state": "completed", "exit": 0}}
			breakWith(r.f, nil,
				idleEntry("msg_cidle3", "succeeded"), recordStep("msg_c3", "the second is done", 300, 30), shellEntry(0),
				idleEntry("msg_cidle2", "succeeded"), recordStep("msg_c2", "the first is done", 200, 20), result)
			r.waitLog("the last round's answer", func(evs []event.Event) bool { return blockCount(evs, "msg_c3:0") > 0 })
			r.send("m2", "two")
			evs := r.waitKind(event.KindTurnEnded, 3)
			for _, block := range []string{"msg_c1:0", "msg_c2:0", "msg_c3:0"} {
				if parent, _, _ := parentOf(evs, block); parent != "call_sub" || blockCount(evs, block) != 1 {
					t.Errorf("text %s logged %d times, parent %q, want once under call_sub", block, blockCount(evs, block), parent)
				}
			}
			if te := lastTurnEnded(t, evs); te.Usage == nil || *te.Usage != (event.Usage{InputTokens: 500, OutputTokens: 50}) {
				t.Errorf("turn.ended usage %+v, want both rounds' steps carried into it", te.Usage)
			}
			for _, task := range []string{first, "sh_child", shellChild} {
				if ends := endsOf(t, evs, task); len(ends) != 1 {
					t.Errorf("%s ended %+v, want once", task, ends)
				}
			}
		})
	}
}

// A subagent that ran at the break ended its round there, was woken by its shell's result and ended that round too:
// both rounds are shown and counted, and its row ends once, with the last round's outcome. The same when its round's
// delivery was not seen, so no trigger is known to read from, and when a subagent of its own woke it.
func TestSubagentRoundsInBreak(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name            string
		delivered, runs bool
		wake            map[string]any
	}{
		{"delivery seen", true, false, shellEntry(0)},
		{"delivery not seen", false, false, shellEntry(0)},
		{"delivery not seen, woken by its subagent", false, false, grandEntry()},
		{"last round still runs", true, true, shellEntry(0)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newFake(t)
			f.active = false
			f.dropJobOnStop()
			r := subagentRigWith(t, opts{serve: f, reportTimeout: 50 * time.Millisecond}, func(f *fakeServe) {
				launch(f, "call_sub", shellChild)
				if tc.delivered {
					f.push(jsonFrame("session.inbox.delivered", map[string]any{"sessionID": shellChild, "inboxID": "msg_cp"}))
				}
				f.push(jsonFrame("session.tool.success", map[string]any{"sessionID": shellChild, "id": "call_child_bash",
					"content":  []any{map[string]any{"type": "text", "text": "running in the background"}},
					"metadata": map[string]any{"shellID": "sh_child", "status": "running"}}))
			})
			childStep(f, shellChild, "msg_c1", "started a shell", 100, 10)
			coverText(t, r, "msg_c1:0")
			newest := []map[string]any{recordStep("msg_c3", "it is done", 300, 30), tc.wake,
				idleEntry("msg_cidle2", "succeeded"), recordStep("msg_c2", "waiting for it", 200, 20)}
			// Woken by its shell, a persistent one, the subagent is in the active list alone.
			f.setChildActive(tc.runs)
			if !tc.runs {
				newest = append([]map[string]any{idleEntry("msg_cidle3", "failed")}, newest...)
			}
			f.mu.Lock()
			f.messageBySession = map[string][]map[string]any{shellChild: append(newest,
				recordStep("msg_c1", "started a shell", 100, 10), childPrompt())}
			f.messageList = []map[string]any{idleEntry("msg_lidle", "succeeded"), {"id": firstPrompt, "type": "user"}}
			f.mu.Unlock()
			f.closeStreams()
			evs := r.waitLog("the last round's answer", func(evs []event.Event) bool { return blockCount(evs, "msg_c3:0") > 0 })
			status := "failed"
			if tc.runs {
				if ends := endsOf(t, evs, shellChild); len(ends) != 0 {
					t.Errorf("the subagent's task.ended %+v while it runs", ends)
				}
				waitFor(t, "the new stream", func() bool { return f.connectedCount() == 2 })
				f.push(jsonFrame("session.execution.succeeded", map[string]any{"sessionID": shellChild}))
				status = "completed"
			}
			evs = r.waitKind(event.KindTurnEnded, 2)
			for _, block := range []string{"msg_c1:0", "msg_c2:0", "msg_c3:0"} {
				if n := blockCount(evs, block); n != 1 {
					t.Errorf("text %s logged %d times, want once", block, n)
				}
			}
			if ends := endsOf(t, evs, shellChild); len(ends) != 1 || ends[0].raw["status"] != status {
				t.Errorf("the subagent's task.ended %+v, want one, %s", ends, status)
			}
			if te := lastTurnEnded(t, evs); te.Usage == nil || *te.Usage != (event.Usage{InputTokens: 600, OutputTokens: 60}) {
				t.Errorf("turn.ended usage %+v, want every round's step once", te.Usage)
			}
		})
	}
}

// shellRunsRig returns with a subagent at work in the turn opened for it, its background shell reported, whose job goes
// by another id than the shell. The job list holds both.
func shellRunsRig(t *testing.T, o opts) *rig {
	t.Helper()
	if o.serve == nil {
		o.serve = newFake(t)
	}
	f := o.serve
	f.active = false
	r := subagentRigWith(t, o, func(f *fakeServe) {
		f.setJobs(subagentJob(f, shellChild, 1), childShellJob(f, shellChild, "job_sh", "sh_child"))
		launch(f, "call_sub", shellChild)
		f.push(jsonFrame("session.inbox.delivered", map[string]any{"sessionID": shellChild, "inboxID": "msg_cp"}))
		f.push(jsonFrame("session.tool.success", map[string]any{"sessionID": shellChild, "id": "call_child_bash",
			"content":  []any{map[string]any{"type": "text", "text": "running in the background"}},
			"metadata": map[string]any{"shellID": "sh_child", "status": "running"}}))
	})
	childStep(f, shellChild, "msg_c1", "started a shell", 100, 10)
	coverText(t, r, "msg_c1:0")
	f.mu.Lock()
	f.shellChildRecord()
	f.messageList = []map[string]any{idleEntry("msg_lidle", "succeeded"), {"id": firstPrompt, "type": "user"}}
	f.mu.Unlock()
	return r
}

// roundEnds pushes the end of the subagent's round and returns once the adapter asked the job list about it: its loop
// handles that end before anything sent from here on.
func roundEnds(t *testing.T, r *rig) {
	t.Helper()
	reads := r.f.jobReadCount()
	r.f.push(jsonFrame("session.execution.succeeded", map[string]any{"sessionID": shellChild}))
	waitFor(t, "the job list read at the round's end", func() bool { return r.f.jobReadCount() > reads })
}

// heldRig is shellRunsRig with the subagent's round ended and its result held back, as its shell still runs.
func heldRig(t *testing.T, o opts) *rig {
	t.Helper()
	r := shellRunsRig(t, o)
	roundEnds(t, r)
	return r
}

// stillHeld checks that the subagent's row and the turn that carries it are open, once a frame sent now was handled.
func stillHeld(t *testing.T, r *rig, marker string) {
	t.Helper()
	childText(r.f, shellChild, marker, "marker")
	evs := r.waitLog("the marker", func(evs []event.Event) bool { return blockCount(evs, marker+":0") == 1 })
	if ends := endsOf(t, evs, shellChild); len(ends) != 0 {
		t.Fatalf("the subagent's task.ended %+v while its report is held", ends)
	}
	if n := count(evs, event.KindTurnEnded); n != 1 {
		t.Fatalf("%d turn.ended while the report is held, want the owner's alone", n)
	}
}

// reportComes delivers the held result and the parent's run for it, and checks that the row ended once, completed, and
// that the run went into the turn that waited.
func reportComes(t *testing.T, r *rig) {
	t.Helper()
	r.f.setJobs()
	r.f.push(childResult(r.f, shellChild, "msg_result", "completed"))
	reportRun(r.f, "msg_result", "msg_report", "the report")
	evs := r.waitKind(event.KindTurnEnded, 2)
	if ends := endsOf(t, evs, shellChild); len(ends) != 1 || ends[0].raw["status"] != "completed" {
		t.Errorf("the subagent's task.ended %+v, want one, completed", ends)
	}
	_, turns := turnStarts(t, evs)
	if _, turn, ok := parentOf(evs, "msg_report:0"); !ok || turn != turns[1] {
		t.Errorf("the report in turn %q (logged %t), want the turn that waited", turn, ok)
	}
	if te := lastTurnEnded(t, evs); te.Outcome != event.TurnOutcomeCompleted {
		t.Errorf("turn.ended %+v, want completed", te)
	}
}

// A held report comes when the shell is done, however long that takes: the wait for a report run, which ends another
// rig's turn meanwhile, does not run for it.
func TestSubagentHeldOutlastsReportWait(t *testing.T) {
	t.Parallel()
	const wait = 50 * time.Millisecond
	r := heldRig(t, opts{reportTimeout: wait})
	other := shellRunsRig(t, opts{reportTimeout: wait})
	other.f.setJobs()
	roundEnds(t, other)
	other.waitKind(event.KindTurnEnded, 2)
	stillHeld(t, r, "msg_mark")
	// The result alone, no run for it: with a wait this short, a run pushed behind it could come too late.
	r.f.setJobs()
	r.f.push(childResult(r.f, shellChild, "msg_result", "completed"))
	evs := r.waitKind(event.KindTurnEnded, 2)
	if ends := endsOf(t, evs, shellChild); len(ends) != 1 || ends[0].raw["status"] != "completed" {
		t.Errorf("the subagent's task.ended %+v, want one, completed", ends)
	}
}

// A job list that cannot be read at the round's end ends nothing, however often it fails; once it answers without the
// subagent, the row and the turn end as for any other.
func TestSubagentHeldListUnreadable(t *testing.T) {
	t.Parallel()
	r := shellRunsRig(t, opts{reportTimeout: 50 * time.Millisecond})
	f := r.f
	f.mu.Lock()
	f.jobsStatus = http.StatusInternalServerError
	f.mu.Unlock()
	roundEnds(t, r)
	reads := f.jobReadCount()
	waitFor(t, "the list asked again", func() bool { return f.jobReadCount() >= reads+2 })
	stillHeld(t, r, "msg_mark")
	f.mu.Lock()
	f.jobsStatus, f.jobs = 0, nil
	f.mu.Unlock()
	evs := r.waitKind(event.KindTurnEnded, 2)
	if ends := endsOf(t, evs, shellChild); len(ends) != 1 || ends[0].raw["status"] != "completed" {
		t.Errorf("the subagent's task.ended %+v, want one, completed", ends)
	}
}

// stoppedWithShell checks that the subagent's row and its shell's ended once, stopped, by one quiet cancel of the
// subagent's job, and that neither ran again though the job list still named both for a moment.
func stoppedWithShell(t *testing.T, r *rig, evs []event.Event) {
	t.Helper()
	for _, task := range []string{shellChild, "sh_child"} {
		if ends := endsOf(t, evs, task); len(ends) != 1 || ends[0].raw["status"] != "stopped" {
			t.Errorf("%s task.ended %+v, want one, stopped", task, ends)
		}
	}
	if starts := jobReports(t, evs, event.KindTaskStarted); len(starts) != 2 {
		t.Errorf("task.started %+v, want the subagent's and its shell's once", starts)
	}
	if got := r.f.quietCancelIDs(); !slices.Equal(got, []string{shellChild}) {
		t.Errorf("cancelled quietly %v, want the subagent's job", got)
	}
	if got := r.f.childInterrupts(); len(got) != 0 {
		t.Errorf("interrupted %v, want none: it finds nothing running", got)
	}
}

// The owner's stop of a held subagent, by its turn or its row, ends it with its shell and the turn at once: no report
// comes, so none is waited for. The turn's stop does so too when the parent's own interrupt fails, as nothing else would
// end that turn.
func TestSubagentHeldStop(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		stop    func(r *rig)
		outcome event.TurnOutcome
	}{
		{"turn", func(r *rig) { r.plainStop("i1") }, event.TurnOutcomeInterrupted},
		{"turn, the parent's interrupt fails", func(r *rig) {
			r.f.mu.Lock()
			r.f.interruptStatusFor = func(int) int { return http.StatusInternalServerError }
			r.f.mu.Unlock()
			r.plainStop("i1")
		}, event.TurnOutcomeInterrupted},
		{"row", func(r *rig) { r.taskStop("i1", shellChild) }, event.TurnOutcomeCompleted},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := heldRig(t, opts{reportTimeout: time.Hour})
			tc.stop(r)
			evs := r.waitKind(event.KindTurnEnded, 2)
			if te := lastTurnEnded(t, evs); te.Outcome != tc.outcome {
				t.Errorf("turn.ended %+v, want %s", te, tc.outcome)
			}
			stoppedWithShell(t, r, evs)
		})
	}
}

// The shell's result woke the held subagent just before the owner's stop: the cancel then interrupts a round, and the
// server reports it to the parent though the cancel was quiet. The run for that report is stopped, not shown.
func TestSubagentHeldStopWokenMeanwhile(t *testing.T) {
	t.Parallel()
	r := heldRig(t, opts{reportTimeout: time.Hour})
	f := r.f
	interrupts := f.interruptCount()
	f.mu.Lock()
	// The owner's stop finds nothing running; the stop of the report run stops it.
	f.interruptReplyFor = func(i int) bool { return i > interrupts }
	f.mu.Unlock()
	r.plainStop("i1")
	r.waitKind(event.KindTurnEnded, 2)
	f.setJobs()
	f.push(jsonFrame("session.execution.started", map[string]any{"sessionID": shellChild}))
	f.push(jsonFrame("session.execution.interrupted", map[string]any{"sessionID": shellChild, "reason": "user"}))
	f.push(childResult(f, shellChild, "msg_result", "cancelled"))
	muteWakeUp(t, f, "msg_result")
	r.send("m2", "next")
	evs := r.waitKind(event.KindTurnEnded, 3)
	if starts, _ := turnStarts(t, evs); len(starts) != 3 || starts[2].MessageID != "m2" {
		t.Errorf("turn.started %+v, want no turn for the stopped subagent's report", starts)
	}
}

// The owner's stop reaches the server when the round has just ended, its end frame not here yet: the interrupt finds
// nothing running and leaves the subagent held, so it goes by its job, at once by its row, at that frame by its turn.
func TestSubagentStopBeforeHoldSeen(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		stop    func(t *testing.T, r *rig)
		outcome event.TurnOutcome
	}{
		{"turn", func(t *testing.T, r *rig) {
			r.plainStop("i1")
			waitFor(t, "the parent's stop", func() bool { return r.f.interruptCount() == 1 })
			roundEnds(t, r)
		}, event.TurnOutcomeInterrupted},
		{"row", func(_ *testing.T, r *rig) { r.taskStop("i1", shellChild) }, event.TurnOutcomeCompleted},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newFake(t)
			f.childEnded = map[string]bool{shellChild: true}
			// Zero but for the life's first post.
			r := shellRunsRig(t, opts{serve: f, reportTimeout: time.Hour})
			f.mu.Lock()
			f.interruptCalls = 0
			f.mu.Unlock()
			tc.stop(t, r)
			evs := r.waitKind(event.KindTurnEnded, 2)
			if te := lastTurnEnded(t, evs); te.Outcome != tc.outcome {
				t.Errorf("turn.ended %+v, want %s", te, tc.outcome)
			}
			if got := f.quietCancelIDs(); len(got) == 0 || got[len(got)-1] != shellChild {
				t.Errorf("cancelled quietly %v, want the held subagent's job", got)
			}
			if ends := endsOf(t, evs, shellChild); len(ends) != 1 || ends[0].raw["status"] != "stopped" {
				t.Errorf("the subagent's task.ended %+v, want one, stopped", ends)
			}
		})
	}
}

// otherChild is the second subagent of twoChildrenRig.
const otherChild = "ses_other"

// twoChildrenRig is heldRig with another subagent at work beside the held one, in the third turn: the parent ran once
// more to start it.
func twoChildrenRig(t *testing.T, o opts) *rig {
	t.Helper()
	r := shellRunsRig(t, o)
	f := r.f
	f.push(jsonFrame("session.execution.started", map[string]any{"sessionID": f.sid}))
	launch(f, "call_other", otherChild)
	childText(f, otherChild, "msg_o1", "the other at work")
	r.waitLog("the other subagent", func(evs []event.Event) bool { return blockCount(evs, "msg_o1:0") == 1 })
	f.push(jsonFrame("session.execution.succeeded", map[string]any{"sessionID": f.sid}))
	r.waitKind(event.KindTurnStarted, 3)
	roundEnds(t, r)
	return r
}

// The owner stops the turn of two subagents, and the server refuses it for the held one: the other's end does not end
// the turn, which the held one's work goes on in.
func TestSubagentHeldKeepsStoppedTurn(t *testing.T) {
	t.Parallel()
	f := newFake(t)
	f.jobCancelStatusFor = func(string) int { return http.StatusInternalServerError }
	f.onChildInterrupt = func(session string) {
		f.push(jsonFrame("session.execution.interrupted", map[string]any{"sessionID": session, "reason": "user"}))
	}
	r := twoChildrenRig(t, opts{serve: f, reportTimeout: time.Hour})
	r.plainStop("i1")
	r.waitLog("the other's end", func(evs []event.Event) bool { return len(endsOf(t, evs, otherChild)) == 1 })
	childText(f, shellChild, "msg_mark", "marker")
	evs := r.waitLog("the marker", func(evs []event.Event) bool { return blockCount(evs, "msg_mark:0") == 1 })
	if n := count(evs, event.KindTurnEnded); n != 2 {
		t.Errorf("%d turn.ended, want the stopped turn open while a subagent is held", n)
	}
}

// The row stop of a held subagent leaves the turn to another one still at work, whose report ends it.
func TestSubagentHeldStopOtherWorks(t *testing.T) {
	t.Parallel()
	r := twoChildrenRig(t, opts{reportTimeout: time.Hour})
	f := r.f
	r.taskStop("i1", shellChild)
	r.waitLog("the stopped row's end", func(evs []event.Event) bool { return len(endsOf(t, evs, shellChild)) == 1 })
	f.setJobs()
	childEnds(f, otherChild, "msg_result")
	reportRun(f, "msg_result", "msg_report", "the report")
	evs := r.waitKind(event.KindTurnEnded, 3)
	_, turns := turnStarts(t, evs)
	if len(turns) != 3 {
		t.Fatalf("%d turns, want the stop to end none", len(turns))
	}
	if _, turn, _ := parentOf(evs, "msg_report:0"); turn != turns[2] {
		t.Errorf("the other's report in turn %q, want %q, the one open at the stop", turn, turns[2])
	}
}

// A run of the parent's ends the turn it went into, a held subagent's or not: the next turn opens at once for the held
// one, which sends no frame that would open it.
func TestSubagentHeldGetsNextTurn(t *testing.T) {
	t.Parallel()
	r := heldRig(t, opts{reportTimeout: time.Hour})
	r.f.push(jsonFrame("session.execution.started", map[string]any{"sessionID": r.f.sid}))
	r.f.push(jsonFrame("session.execution.succeeded", map[string]any{"sessionID": r.f.sid}))
	starts, _ := turnStarts(t, r.waitKind(event.KindTurnStarted, 3))
	if starts[2].Origin != event.TurnOriginProvider {
		t.Errorf("turn.started %+v, want one of the provider's for the held subagent", starts[2])
	}
}

// A stop the server refuses leaves the subagent held: the owner hears of it, and the report still comes and is shown.
func TestSubagentHeldStopFails(t *testing.T) {
	t.Parallel()
	f := newFake(t)
	f.jobCancelStatusFor = func(string) int { return http.StatusInternalServerError }
	r := heldRig(t, opts{serve: f, reportTimeout: time.Hour})
	r.taskStop("i1", shellChild)
	r.waitNotice("interrupt_failed")
	stillHeld(t, r, "msg_mark")
	reportComes(t, r)
}

// The owner's stop of a running subagent ends its background shell too, by the shell's job, and so does the stop a change
// to plan makes: left alone, its result would wake the stopped subagent.
func TestSubagentStopEndsItsShell(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		stop func(r *rig)
	}{
		{"turn", func(r *rig) { r.plainStop("i1") }},
		{"row", func(r *rig) { r.taskStop("i1", shellChild) }},
		{"change to plan", func(r *rig) { r.settings("c1", event.SettingsSet{Mode: event.PermissionModePlan}) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newFake(t)
			f.onChildInterrupt = func(session string) {
				f.push(jsonFrame("session.execution.interrupted", map[string]any{"sessionID": session, "reason": "user"}))
			}
			r := shellRunsRig(t, opts{serve: f, reportTimeout: 50 * time.Millisecond})
			tc.stop(r)
			evs := r.waitKind(event.KindTurnEnded, 2)
			if got := f.quietCancelIDs(); !slices.Equal(got, []string{"job_sh"}) {
				t.Errorf("cancelled quietly %v, want the shell's job", got)
			}
			for _, task := range []string{shellChild, "sh_child"} {
				if ends := endsOf(t, evs, task); len(ends) != 1 || ends[0].raw["status"] != "stopped" {
					t.Errorf("%s task.ended %+v, want one, stopped", task, ends)
				}
			}
		})
	}
}

// A host that goes away takes a held subagent with it, whose shell would wake it and through it the parent with nobody
// recording either.
func TestSubagentHeldHostStops(t *testing.T) {
	t.Parallel()
	r := heldRig(t, opts{})
	r.stop()
	if got := r.f.quietCancelIDs(); !slices.Equal(got, []string{shellChild}) {
		t.Errorf("cancelled quietly %v, want the held subagent's job", got)
	}
}

// The server deletes the session of a held subagent: no report comes any more, so its row ends stopped and the turn
// that waited ends.
func TestSubagentHeldDeleted(t *testing.T) {
	t.Parallel()
	r := heldRig(t, opts{reportTimeout: 50 * time.Millisecond})
	r.f.setJobs()
	r.f.push(jsonFrame("session.deleted", map[string]any{"sessionID": shellChild}))
	evs := r.waitKind(event.KindTurnEnded, 2)
	if ends := endsOf(t, evs, shellChild); len(ends) != 1 || ends[0].raw["status"] != "stopped" {
		t.Errorf("the subagent's task.ended %+v, want one, stopped", ends)
	}
}

// A stream break while the report is held, the server the same: held on when only the job list names the subagent, at
// work again when the active list does, and ended with its report's run when neither does. No row ends early or twice.
func TestSubagentHeldBreak(t *testing.T) {
	t.Parallel()
	// The subagent's own subagent woke it for a second round.
	woken := []map[string]any{recordStep("msg_c2", "round two", 200, 20), grandEntry()}
	reconnected := func(t *testing.T, r *rig) {
		t.Helper()
		waitFor(t, "the new stream", func() bool { return r.f.connectedCount() == 2 })
	}
	t.Run("held on", func(t *testing.T) {
		t.Parallel()
		r := heldRig(t, opts{reportTimeout: time.Hour})
		reads := childReads(r.f)
		r.f.closeStreams()
		waitFor(t, "the subagent caught up", func() bool { return childReads(r.f) > reads })
		reconnected(t, r)
		stillHeld(t, r, "msg_mark")
		reportComes(t, r)
	})
	t.Run("ended in the break, the end frame late", func(t *testing.T) {
		t.Parallel()
		r := shellRunsRig(t, opts{reportTimeout: time.Hour})
		r.f.closeStreams()
		reconnected(t, r)
		r.f.push(jsonFrame("session.execution.succeeded", map[string]any{"sessionID": shellChild}))
		stillHeld(t, r, "msg_mark")
		reportComes(t, r)
	})
	t.Run("ended in the break, the record unreadable", func(t *testing.T) {
		t.Parallel()
		f := newFake(t)
		refusal := refuseChildRecord(t, f)
		r := shellRunsRig(t, opts{serve: f, reportTimeout: time.Hour})
		f.mu.Lock()
		f.shellChildRecord(idleEntry("msg_cidle2", "succeeded"), recordStep("msg_c2", "its last words", 200, 20))
		f.mu.Unlock()
		refusal.on.Store(true)
		f.closeStreams()
		// The second refused read comes after the first conclusion without the record.
		waitFor(t, "the record read again", func() bool { return refusal.served.Load() >= 2 })
		reconnected(t, r)
		stillHeld(t, r, "msg_mark")
		refusal.on.Store(false)
		r.waitLog("the hidden step", func(evs []event.Event) bool { return blockCount(evs, "msg_c2:0") == 1 })
		reportComes(t, r)
	})
	t.Run("woken", func(t *testing.T) {
		t.Parallel()
		r := heldRig(t, opts{reportTimeout: time.Hour})
		f := r.f
		f.setChildActive(true)
		f.mu.Lock()
		f.shellChildRecord(woken...)
		f.mu.Unlock()
		f.closeStreams()
		r.waitLog("the hidden round", func(evs []event.Event) bool { return blockCount(evs, "msg_c2:0") == 1 })
		reconnected(t, r)
		stillHeld(t, r, "msg_mark")
		// Its start frame was lost: only the catch-up says that a round ends here, whose result is held again.
		f.setChildActive(false)
		roundEnds(t, r)
		stillHeld(t, r, "msg_mark2")
		reportComes(t, r)
		if n := blockCount(r.events(), "msg_c2:0"); n != 1 {
			t.Errorf("the hidden round's text logged %d times, want once", n)
		}
	})
	t.Run("reported", func(t *testing.T) {
		t.Parallel()
		r := heldRig(t, opts{reportTimeout: time.Hour})
		f := r.f
		f.mu.Lock()
		f.jobs = nil
		f.shellChildRecord(append([]map[string]any{idleEntry("msg_cidle2", "succeeded")}, woken...)...)
		f.messageList = []map[string]any{idleEntry("msg_ridle", "succeeded"), recordStep("msg_report", "the report", 10, 1),
			{"id": "msg_result", "type": "synthetic", "metadata": map[string]any{"source": "subagent", "childID": shellChild,
				"state": "completed"}},
			idleEntry("msg_lidle", "succeeded"), {"id": firstPrompt, "type": "user"}}
		f.mu.Unlock()
		f.closeStreams()
		evs := r.waitKind(event.KindTurnEnded, 2)
		if ends := endsOf(t, evs, shellChild); len(ends) != 1 || ends[0].raw["status"] != "completed" {
			t.Errorf("the subagent's task.ended %+v, want one, completed", ends)
		}
		for _, block := range []string{"msg_c2:0", "msg_report:0"} {
			if n := blockCount(evs, block); n != 1 {
				t.Errorf("text %s logged %d times, want once", block, n)
			}
		}
	})
}

// The server restarted while the report was held: its work is gone and no report comes, though the job list goes on
// naming the subagent and its shell as running. Both end stopped and the turn ends, also when the server's pid is only
// readable later, or the job list only once they ended. A later call's round of the same subagent ends as any other: the old row does not hold it.
func TestSubagentHeldServerRestarts(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		late bool
		// jobs is the status the job list's reads answer with around the restart.
		jobs int
	}{{"at the reconnect", false, 0}, {"pid read late", true, 0}, {"job list unreadable", false, http.StatusInternalServerError}} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := heldRig(t, opts{reportTimeout: 50 * time.Millisecond})
			f := r.f
			f.mu.Lock()
			f.pid++
			f.jobsStatus = tc.jobs
			if first := f.infoReads; tc.late {
				f.infoStatusFor = func(n int) int {
					if n < first+2 {
						return http.StatusServiceUnavailable
					}
					return 0
				}
			}
			f.mu.Unlock()
			f.closeStreams()
			evs := r.waitKind(event.KindTurnEnded, 2)
			for _, task := range []string{shellChild, "sh_child"} {
				if ends := endsOf(t, evs, task); len(ends) != 1 || ends[0].raw["status"] != "stopped" {
					t.Errorf("%s task.ended %+v, want one, stopped", task, ends)
				}
			}
			f.mu.Lock()
			f.jobsStatus = 0
			f.onPrompt = func(_ int, prompt string) {
				f.push(delivered(f, prompt))
				subagentStart(f, "call_sub2", shellChild, false)
				f.push(jsonFrame("session.execution.started", map[string]any{"sessionID": shellChild}))
				f.push(jsonFrame("session.execution.succeeded", map[string]any{"sessionID": f.sid}))
			}
			f.mu.Unlock()
			r.send("m2", "again")
			childTurns := r.waitKind(event.KindTurnStarted, 4)
			if ends := endsOf(t, childTurns, shellChild); len(ends) != 1 {
				t.Fatalf("the subagent's task.ended %+v while it works again", ends)
			}
			f.push(jsonFrame("session.execution.succeeded", map[string]any{"sessionID": shellChild}))
			evs = r.waitKind(event.KindTurnEnded, 4)
			if ends := endsOf(t, evs, shellChild); len(ends) != 2 || ends[1].raw["status"] != "completed" {
				t.Errorf("the subagent's task.ended %+v, want the new round's completed", ends)
			}
			if starts := jobReports(t, evs, event.KindTaskStarted); len(starts) != 3 {
				t.Errorf("task.started %+v, want the dead shell's row not started again", starts)
			}
		})
	}
}

// A server restart kills the background shells, with no turn open and no message after it: their rows end stopped, and
// one started on the new server before its pid could be read keeps running.
func TestServerRestartEndsShells(t *testing.T) {
	t.Parallel()
	restart := func(r *rig) {
		f := r.f
		f.mu.Lock()
		f.pid++
		f.active = false
		f.mu.Unlock()
		f.closeStreams()
	}
	stopped := func(t *testing.T, r *rig, shell string) {
		t.Helper()
		evs := r.waitLog("the shell's end", func(evs []event.Event) bool { return len(endsOf(t, evs, shell)) > 0 })
		if ends := endsOf(t, evs, shell); len(ends) != 1 || ends[0].raw["status"] != "stopped" {
			t.Errorf("%s task.ended %+v, want one, stopped", shell, ends)
		}
	}
	t.Run("the session's own", func(t *testing.T) {
		t.Parallel()
		r := jobShellRig(t, newFake(t))
		restart(r)
		stopped(t, r, shellJob)
	})
	t.Run("an idle subagent's", func(t *testing.T) {
		t.Parallel()
		r := idleChildShellRig(t, opts{})
		restart(r)
		stopped(t, r, "sh_child")
	})
	t.Run("pid read late", func(t *testing.T) {
		t.Parallel()
		f := newFake(t)
		r := jobShellRig(t, f)
		var known atomic.Bool
		f.mu.Lock()
		f.infoStatusFor = func(int) int {
			if known.Load() {
				return 0
			}
			return http.StatusServiceUnavailable
		}
		conn := f.connected
		f.mu.Unlock()
		restart(r)
		waitFor(t, "the new stream", func() bool { return f.connectedCount() == conn+1 })
		f.push(jsonFrame("session.execution.started", map[string]any{"sessionID": f.sid}))
		f.push(jsonFrame("session.tool.success", map[string]any{"sessionID": f.sid, "id": "call_new",
			"content":  []any{map[string]any{"type": "text", "text": "running in the background"}},
			"metadata": map[string]any{"shellID": "sh_new", "status": "running"}}))
		r.waitJobReports(event.KindTaskStarted, 2)
		known.Store(true)
		stopped(t, r, shellJob)
		n := len(f.modelCalls())
		r.settings("b1", event.SettingsSet{Model: "p/other"})
		waitFor(t, "the barrier", func() bool { return len(f.modelCalls()) > n })
		if ends := endsOf(t, r.events(), "sh_new"); len(ends) != 0 {
			t.Errorf("the new server's shell ended: %+v", ends)
		}
	})
}

// The pid of a restarted server is readable only after work started on it: what was held before the break ends stopped,
// while the new server's held subagent keeps its row, also over another round, as its job is no dead one.
func TestSubagentServerRestartFoundLate(t *testing.T) {
	t.Parallel()
	f := newFake(t)
	r := heldRig(t, opts{serve: f, reportTimeout: time.Hour})
	var known atomic.Bool
	f.mu.Lock()
	f.pid++
	f.infoStatusFor = func(int) int {
		if known.Load() {
			return 0
		}
		return http.StatusServiceUnavailable
	}
	f.mu.Unlock()
	f.closeStreams()
	waitFor(t, "the new stream", func() bool { return f.connectedCount() == 2 })
	f.setJobs(subagentJob(f, shellChild, 1), childShellJob(f, shellChild, "job_sh", "sh_child"),
		subagentJob(f, otherChild, time.Now().Add(time.Hour).UnixMilli()))
	f.push(jsonFrame("session.execution.started", map[string]any{"sessionID": f.sid}))
	launch(f, "call_other", otherChild)
	f.push(jsonFrame("session.execution.succeeded", map[string]any{"sessionID": f.sid}))
	f.push(jsonFrame("session.execution.succeeded", map[string]any{"sessionID": otherChild}))
	childText(f, otherChild, "msg_o1", "held")
	r.waitLog("the new subagent held", func(evs []event.Event) bool { return blockCount(evs, "msg_o1:0") == 1 })
	known.Store(true)
	r.waitLog("the old one's end", func(evs []event.Event) bool { return len(endsOf(t, evs, shellChild)) == 1 })
	f.push(jsonFrame("session.execution.started", map[string]any{"sessionID": otherChild}))
	f.push(jsonFrame("session.execution.succeeded", map[string]any{"sessionID": otherChild}))
	childText(f, otherChild, "msg_o2", "held again")
	evs := r.waitLog("the new subagent held again", func(evs []event.Event) bool { return blockCount(evs, "msg_o2:0") == 1 })
	if ends := endsOf(t, evs, otherChild); len(ends) != 0 {
		t.Errorf("the new subagent's task.ended %+v while its report is held", ends)
	}
	if ends := endsOf(t, evs, shellChild); len(ends) != 1 || ends[0].raw["status"] != "stopped" {
		t.Errorf("the old subagent's task.ended %+v, want one, stopped", ends)
	}
}

// grandRig is a subagent at work whose own subagent works too, both known by their frames and listed as jobs. Each
// interrupt of one of them ends its round.
func grandRig(t *testing.T) *rig {
	t.Helper()
	f := newFake(t)
	f.active = false
	f.onChildInterrupt = func(session string) {
		f.push(jsonFrame("session.execution.interrupted", map[string]any{"sessionID": session, "reason": "user"}))
	}
	r := subagentRigWith(t, opts{serve: f, reportTimeout: time.Hour}, func(f *fakeServe) {
		grand := subagentJob(f, grandChild, 2)
		grand["sessionID"] = shellChild
		f.setJobs(subagentJob(f, shellChild, 1), grand, childShellJob(f, grandChild, "job_grand", "sh_grand"))
		launch(f, "call_sub", shellChild)
		f.push(jsonFrame("session.created", map[string]any{"sessionID": grandChild, "parentID": shellChild}))
		f.push(jsonFrame("session.execution.started", map[string]any{"sessionID": grandChild}))
	})
	childText(f, shellChild, "msg_c1", "child at work")
	coverText(t, r, "msg_c1:0")
	return r
}

// The owner's stop reaches the subagent's own subagent and its shell, before the subagent: their results would wake it
// again. A result that comes after its round ended all the same wakes it: that round is stopped as well, and neither of
// its two reports is shown.
func TestSubagentStopEndsItsSubagent(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		stop func(r *rig)
		want []string
	}{
		{"turn", func(r *rig) { r.plainStop("i1") },
			[]string{"jobs", "quietcancel", "quietcancel", "interrupt " + shellChild}},
		// Its interrupt first: the answer says whether there is anything to stop.
		{"row", func(r *rig) { r.taskStop("i1", shellChild) },
			[]string{"interrupt " + shellChild, "jobs", "quietcancel", "quietcancel"}},
		{"change to plan", func(r *rig) { r.settings("c1", event.SettingsSet{Mode: event.PermissionModePlan}) },
			[]string{"agent", "permissions", "permissions " + shellChild, "permissions " + grandChild,
				"jobs", "quietcancel", "quietcancel", "interrupt " + shellChild}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := grandRig(t)
			f := r.f
			n := len(f.requests())
			f.mu.Lock()
			f.interruptReplyFor = func(int) bool { return true }
			f.mu.Unlock()
			tc.stop(r)
			r.waitLog("the subagent's end", func(evs []event.Event) bool { return len(endsOf(t, evs, shellChild)) == 1 })
			if got := f.orderSince(n); len(got) < len(tc.want) || !slices.Equal(got[:len(tc.want)], tc.want) {
				t.Errorf("requests %v, want %v first", got, tc.want)
			}
			if got := f.quietCancelIDs(); !slices.Equal(got, []string{grandChild, "job_grand"}) {
				t.Errorf("cancelled quietly %v, want the subagent's subagent, then its shell", got)
			}
			f.setJobs()
			f.push(childResult(f, shellChild, "msg_res1", "cancelled"))
			muteWakeUp(t, f, "msg_res1")
			f.push(strings.Replace(childResult(f, grandChild, "msg_grand", "cancelled"), f.sid, shellChild, 1))
			f.push(jsonFrame("session.execution.started", map[string]any{"sessionID": shellChild}))
			waitFor(t, "the stop of the woken subagent", func() bool { return len(f.childInterrupts()) == 2 })
			f.push(childResult(f, shellChild, "msg_res2", "cancelled"))
			muteWakeUp(t, f, "msg_res2")
			r.send("m2", "next")
			evs := r.waitLog("the next message's turn", func(evs []event.Event) bool {
				starts, _ := turnStarts(t, evs)
				return len(starts) > 0 && starts[len(starts)-1].MessageID == "m2"
			})
			if starts, _ := turnStarts(t, evs); len(starts) != 3 {
				t.Errorf("turn.started %+v, want no turn for the stopped subagent's reports", starts)
			}
		})
	}
}

// A host that goes away takes the subagent's own subagent and its shell along too, with nobody left to stop what they wake.
func TestSubagentHostStopsItsSubagent(t *testing.T) {
	t.Parallel()
	r := grandRig(t)
	r.stop()
	if got := r.f.quietCancelIDs(); !slices.Equal(got, []string{grandChild, "job_grand"}) {
		t.Errorf("cancelled quietly %v, want the subagent's subagent, then its shell", got)
	}
}

// A subagent only seen running, whose call this life does not know, is stopped with the turn as well.
func TestSubagentUnmappedStopped(t *testing.T) {
	t.Parallel()
	r := subagentRig(t, func(f *fakeServe) {
		launch(f, "call_sub", shellChild)
		f.push(jsonFrame("session.created", map[string]any{"sessionID": otherChild, "parentID": f.sid}))
		f.push(jsonFrame("session.execution.started", map[string]any{"sessionID": otherChild}))
	})
	childText(r.f, shellChild, "msg_c1", "child at work")
	coverText(t, r, "msg_c1:0")
	r.plainStop("i1")
	waitFor(t, "both stopped", func() bool { return len(r.f.childInterrupts()) == 2 })
	if got := r.f.childInterrupts(); !slices.Equal(got, []string{shellChild, otherChild}) {
		t.Errorf("interrupted %v, want both subagents", got)
	}
}

// A shell the subagent moved to the background in a stream break was never reported: the owner's stop finds it in the job
// list. A list that cannot be read may hide one, so the owner hears that the stop may not have taken.
func TestSubagentStopReadsJobList(t *testing.T) {
	t.Parallel()
	for _, readable := range []bool{true, false} {
		t.Run(fmt.Sprintf("readable %t", readable), func(t *testing.T) {
			t.Parallel()
			r := runningChildRig(t)
			f := r.f
			f.setChildActive(true)
			f.closeStreams()
			waitFor(t, "the new stream", func() bool { return f.connectedCount() == 2 })
			childText(f, shellChild, "msg_c2", "still at work")
			coverText(t, r, "msg_c2:0")
			f.setJobs(subagentJob(f, shellChild, 1), childShellJob(f, shellChild, "job_sh", "sh_child"))
			if !readable {
				f.mu.Lock()
				f.jobsStatus = http.StatusInternalServerError
				f.mu.Unlock()
				r.plainStop("i1")
				r.waitNotice("interrupt_failed")
				return
			}
			r.plainStop("i1")
			waitFor(t, "the subagent's stop", func() bool { return len(f.childInterrupts()) == 1 })
			if got := f.quietCancelIDs(); !slices.Equal(got, []string{"job_sh"}) {
				t.Errorf("cancelled quietly %v, want the shell the list holds", got)
			}
		})
	}
}

// The owner's turn ends in a stream break and the server starts a run for a background result behind it, which still
// goes on: that run is announced, and its prompt is shown, whichever read of the record ended the owner's turn.
func TestRunBehindTurnEndedInBreak(t *testing.T) {
	t.Parallel()
	for name, failedReads := range map[string]int{"read at the reconnect": 0, "read at the retry": 1} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newFake(t)
			h := newSteerHarness(t, f, 0)
			h.live()
			f.mu.Lock()
			f.messageList = []map[string]any{ // newest first
				recordStep("msg_run", "the run", 100, 10),
				recordTrigger("msg_trigger"),
				idleEntry("msg_idle", "succeeded"),
				recordStep("msg_a1", "msg_a1", 100, 10),
				{"id": "msg_m1", "type": "user"},
			}
			readable := f.messageCalls + failedReads
			f.messageStatusFor = func(n int) int {
				if n < readable {
					return http.StatusInternalServerError
				}
				return 0
			}
			f.active = true
			f.mu.Unlock()
			f.closeStreams()
			h.waitKind(event.KindTurnEnded, 1)
			waitFor(t, "the new stream", func() bool { return f.connectedCount() == 2 })
			h.frame("permission.asked", map[string]any{"id": "per_1", "action": "shell", "resources": []string{"uname"}})
			waitFor(t, "a card or an answer for the run's prompt", func() bool {
				decisions, _ := f.permissionReplies()
				return len(decisions) > 0 || countDrafts(h.drafts(), event.KindPermissionRequested) > 0
			})
			if decisions, _ := f.permissionReplies(); len(decisions) > 0 {
				t.Errorf("the run's prompt was answered %v unseen", decisions)
			}
			ds := h.drafts()
			if n := countDrafts(ds, event.KindTurnStarted); n != 1 {
				t.Errorf("%d turn.started, want the run's", n)
			}
			if n := countDrafts(ds, event.KindAssistantText); n != 2 {
				t.Errorf("%d texts, want the turn's and the run's", n)
			}
		})
	}
}

// A held subagent that did not take the plan rules would run its next round under the old ones: a change to plan stops
// it, and the owner hears of a stop that fails. One that took them stays held.
func TestSubagentHeldPlan(t *testing.T) {
	t.Parallel()
	plan := event.SettingsSet{Mode: event.PermissionModePlan}
	refuse := func(string) int { return http.StatusInternalServerError }
	t.Run("rules taken", func(t *testing.T) {
		t.Parallel()
		r := heldRig(t, opts{reportTimeout: time.Hour})
		r.settings("c1", plan)
		waitFor(t, "the rules", func() bool { return len(r.f.childRuleLists(shellChild)) == 1 })
		stillHeld(t, r, "msg_mark")
	})
	t.Run("rules refused", func(t *testing.T) {
		t.Parallel()
		f := newFake(t)
		f.childRulesStatus = map[string]int{shellChild: http.StatusInternalServerError}
		r := heldRig(t, opts{serve: f, reportTimeout: time.Hour})
		r.settings("c1", plan)
		stoppedWithShell(t, r, r.waitKind(event.KindTurnEnded, 2))
	})
	t.Run("rules and stop refused", func(t *testing.T) {
		t.Parallel()
		f := newFake(t)
		f.childRulesStatus = map[string]int{shellChild: http.StatusInternalServerError}
		f.jobCancelStatusFor = refuse
		r := heldRig(t, opts{serve: f, reportTimeout: time.Hour})
		r.settings("c1", plan)
		r.waitNotice("interrupt_failed")
		stillHeld(t, r, "msg_mark")
	})
}
