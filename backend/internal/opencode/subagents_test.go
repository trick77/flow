package opencode

import (
	"slices"
	"testing"
)

const (
	subagentTurnFixture    = "../../../contract/fixtures/opencode/subagent-turn.sse"
	subagentStoppedFixture = "../../../contract/fixtures/opencode/subagent-stopped.sse"
	subagentTurnRecord     = "../../../contract/fixtures/opencode/subagent-turn.messages.json"
)

// The sessions of the two recorded turns: the owner's, and the subagent's the server created under it.
const (
	subagentParent        = "ses_0193a1b2-c3d4-7e5f-8a9b-0c1d2e3f4a67"
	subagentChild         = "ses_dd723b71cffeDHJgULobDSOa0p"
	subagentStoppedParent = "ses_0193a1b2-c3d4-7e5f-8a9b-0c1d2e3f4a68"
	subagentStoppedChild  = "ses_dd721d97effeZhn4tvLI8TYXJl"
)

// subSnapshot is what the state says at one moment: whether the turn is held, and the children it names.
type subSnapshot struct {
	held    bool
	working []string
	ended   []string
}

func snapshotOf(s *subagents) subSnapshot {
	return subSnapshot{held: s.held(), working: s.working(), ended: s.ended()}
}

func sameSnapshot(a, b subSnapshot) bool {
	return a.held == b.held && slices.Equal(a.working, b.working) && slices.Equal(a.ended, b.ended)
}

// transcriptEntry is one state the frames brought the state to, named by the frame that changed what the caller can
// act on. A frame that changed nothing is left out, so the transcript is the turn's course, not the stream's.
type transcriptEntry struct {
	frame string
	state subSnapshot
}

// walkSub sends the recorded frames through the state and returns its transcript. It also holds observe to its
// contract: a frame reports a change exactly when being held flipped, so a child created while a report is answered
// is no change, and a report queued after the last child ended is one.
func walkSub(t *testing.T, s *subagents, frames []Envelope) []transcriptEntry {
	t.Helper()
	entries := []transcriptEntry{{frame: "start", state: snapshotOf(s)}}
	for _, f := range frames {
		before := s.held()
		changed := s.observe(f)
		if after := s.held(); changed != (before != after) {
			t.Errorf("%s %s: observe said %v, held went %v → %v", f.Type, f.SessionID, changed, before, after)
		}
		if state := snapshotOf(s); !sameSnapshot(state, entries[len(entries)-1].state) {
			entries = append(entries, transcriptEntry{frame: f.Type + " " + f.SessionID, state: state})
		}
	}
	return entries
}

func sameTranscript(a, b []transcriptEntry) bool {
	return slices.EqualFunc(a, b, func(x, y transcriptEntry) bool {
		return x.frame == y.frame && sameSnapshot(x.state, y.state)
	})
}

// The recorded turn: the child's session is created while the parent still answers, its report arrives as the
// server's own item after the parent's first execution ended, and the second execution answers it.
func TestSubagents_recordedTurn(t *testing.T) {
	got := walkSub(t, newSubagents(subagentParent), fixtureFrames(t, subagentTurnFixture))
	want := []transcriptEntry{
		{frame: "start", state: subSnapshot{}},
		// The tool's call returns at once and the child's session is its work: from here the turn waits for it. The
		// parent's own execution ends later without a trace in this transcript, since the child still works.
		{frame: "session.created " + subagentChild,
			state: subSnapshot{held: true, working: []string{subagentChild}}},
		// The child's execution ended: the turn now waits for the report the server queues for it.
		{frame: "session.execution.succeeded " + subagentChild,
			state: subSnapshot{held: true, ended: []string{subagentChild}}},
		// The report is in the parent's inbox, which the parent's next execution answers.
		{frame: "session.inbox.enqueued " + subagentParent, state: subSnapshot{held: true}},
		// Answered: nothing of the turn waits any more.
		{frame: "session.execution.succeeded " + subagentParent, state: subSnapshot{}},
	}
	if !sameTranscript(got, want) {
		t.Fatalf("transcript\n%v\nwant\n%v", got, want)
	}
}

// The recorded stop: the child's interrupted execution still queues its report, and the follow-up is interrupted
// itself.
func TestSubagents_recordedStopped(t *testing.T) {
	got := walkSub(t, newSubagents(subagentStoppedParent), fixtureFrames(t, subagentStoppedFixture))
	want := []transcriptEntry{
		{frame: "start", state: subSnapshot{}},
		{frame: "session.created " + subagentStoppedChild,
			state: subSnapshot{held: true, working: []string{subagentStoppedChild}}},
		// The owner's stop reached the child: a child that ended waits for its report whatever ended it.
		{frame: "session.execution.interrupted " + subagentStoppedChild,
			state: subSnapshot{held: true, ended: []string{subagentStoppedChild}}},
		{frame: "session.inbox.enqueued " + subagentStoppedParent, state: subSnapshot{held: true}},
		{frame: "session.execution.interrupted " + subagentStoppedParent, state: subSnapshot{}},
	}
	if !sameTranscript(got, want) {
		t.Fatalf("transcript\n%v\nwant\n%v", got, want)
	}
}

// childCreated is the frame the server sends when a session is created under another.
func childCreated(t *testing.T, sid, parent string) Envelope {
	t.Helper()
	return envOf(t, "session.created", `{"sessionID":"`+sid+`","parentID":"`+parent+`"}`)
}

// executing is a session's execution starting.
func executing(t *testing.T, sid string) Envelope {
	t.Helper()
	return envOf(t, "session.execution.started", `{"sessionID":"`+sid+`"}`)
}

// executionEnd is a session's execution ending, typ one of its three ends.
func executionEnd(t *testing.T, typ, sid string) Envelope {
	t.Helper()
	return envOf(t, typ, `{"sessionID":"`+sid+`"}`)
}

// launchReturned is the subagent tool's result for a child still working in the background: the call returned at once
// and named the child as running, which is what makes the child's end owe a report. A status of "completed" is the
// result of a call that waited for its subagent.
func launchReturned(t *testing.T, child, status string) Envelope {
	t.Helper()
	return envOf(t, "session.tool.success", `{"sessionID":"`+subagentParent+`","id":"call_sub","content":[],`+
		`"metadata":{"sessionID":"`+child+`","status":"`+status+`"}}`)
}

// report is the synthetic inbox item the server queues for a subagent's end: child is empty for one that names none.
func report(t *testing.T, sid, inbox, child string) Envelope {
	t.Helper()
	metadata := `{}`
	if child != "" {
		metadata = `{"source":"subagent","childID":"` + child + `","agent":"General","state":"completed"}`
	}
	return envOf(t, "session.inbox.enqueued", `{"inboxID":"`+inbox+`","sessionID":"`+sid+
		`","item":{"type":"synthetic","payload":{"text":"done","description":"work","metadata":`+metadata+
		`},"delivery":"steer"}}`)
}

// ownerPrompt is the item the owner's own message arrives as: an inbox item, but no report.
func ownerPrompt(t *testing.T, sid, inbox string) Envelope {
	t.Helper()
	return envOf(t, "session.inbox.enqueued", `{"inboxID":"`+inbox+`","sessionID":"`+sid+
		`","item":{"type":"user","payload":{"text":"now"},"delivery":"steer"}}`)
}

// inboxDelivered is a session taking an item out of its inbox.
func inboxDelivered(t *testing.T, sid, inbox string) Envelope {
	t.Helper()
	return envOf(t, "session.inbox.delivered", `{"sessionID":"`+sid+`","inboxID":"`+inbox+`"}`)
}

// wantState fails when the state is not what the case expects after the frames it just took.
func wantState(t *testing.T, s *subagents, what string, want subSnapshot) {
	t.Helper()
	if got := snapshotOf(s); !sameSnapshot(got, want) {
		t.Errorf("%s: %+v, want %+v", what, got, want)
	}
}

// Two children: the first one's report is answered while the second still works, so the turn stays held through the
// first follow-up and ends only with the second's.
func TestSubagents_twoChildren(t *testing.T) {
	const (
		first, second = "ses_a", "ses_b"
		firstInbox    = "msg_a"
		secondInbox   = "msg_b"
	)
	s := newSubagents(subagentParent)
	s.observe(childCreated(t, first, subagentParent))
	s.observe(launchReturned(t, first, "running"))
	s.observe(childCreated(t, second, subagentParent))
	s.observe(launchReturned(t, second, "running"))
	wantState(t, s, "two children created", subSnapshot{held: true, working: []string{first, second}})

	s.observe(executionEnd(t, "session.execution.succeeded", first))
	wantState(t, s, "the first ended", subSnapshot{held: true, working: []string{second}, ended: []string{first}})
	s.observe(report(t, subagentParent, firstInbox, first))
	wantState(t, s, "its report queued", subSnapshot{held: true, working: []string{second}})
	s.observe(inboxDelivered(t, subagentParent, firstInbox))
	s.observe(executionEnd(t, "session.execution.succeeded", subagentParent))
	wantState(t, s, "the first follow-up ended", subSnapshot{held: true, working: []string{second}})

	s.observe(executionEnd(t, "session.execution.failed", second))
	wantState(t, s, "the second failed", subSnapshot{held: true, ended: []string{second}})
	s.observe(report(t, subagentParent, secondInbox, second))
	s.observe(inboxDelivered(t, subagentParent, secondInbox))
	wantState(t, s, "its report delivered", subSnapshot{held: true})
	s.observe(executionEnd(t, "session.execution.succeeded", subagentParent))
	wantState(t, s, "the second follow-up ended", subSnapshot{})
}

// A second report arriving while the first follow-up executes waits for the execution after it: the turn is held
// until the execution that delivered it ended.
func TestSubagents_reportWhileAnswering(t *testing.T) {
	const (
		child         = "ses_a"
		first, second = "msg_1", "msg_2"
	)
	s := newSubagents(subagentParent)
	s.observe(childCreated(t, child, subagentParent))
	s.observe(executionEnd(t, "session.execution.succeeded", child))
	s.observe(report(t, subagentParent, first, child))
	s.observe(inboxDelivered(t, subagentParent, first))
	wantState(t, s, "the first report is answered", subSnapshot{held: true})

	s.observe(report(t, subagentParent, second, ""))
	s.observe(executionEnd(t, "session.execution.succeeded", subagentParent))
	wantState(t, s, "the execution that answered the first ended", subSnapshot{held: true})

	s.observe(inboxDelivered(t, subagentParent, second))
	wantState(t, s, "the second is answered", subSnapshot{held: true})
	s.observe(executionEnd(t, "session.execution.succeeded", subagentParent))
	wantState(t, s, "its execution ended", subSnapshot{})
}

// A child that executes again after its report — a follow-up — works again, and its next end is another report to
// wait for.
func TestSubagents_childRunsAgain(t *testing.T) {
	const (
		child         = "ses_a"
		first, second = "msg_1", "msg_2"
	)
	s := newSubagents(subagentParent)
	s.observe(childCreated(t, child, subagentParent))
	s.observe(launchReturned(t, child, "running"))
	s.observe(executionEnd(t, "session.execution.succeeded", child))
	s.observe(report(t, subagentParent, first, child))
	s.observe(inboxDelivered(t, subagentParent, first))
	s.observe(executionEnd(t, "session.execution.succeeded", subagentParent))
	wantState(t, s, "the child reported", subSnapshot{})

	s.observe(executing(t, child))
	wantState(t, s, "the child starts a follow-up", subSnapshot{held: true, working: []string{child}})
	s.observe(executionEnd(t, "session.execution.interrupted", child))
	wantState(t, s, "the follow-up ended", subSnapshot{held: true, ended: []string{child}})
	s.observe(report(t, subagentParent, second, child))
	wantState(t, s, "the second report queued", subSnapshot{held: true})
}

// A report that never comes is given up on once the caller's grace ran out: only a child that ended can be given up
// on, a working one still holds the turn.
func TestSubagents_giveUp(t *testing.T) {
	const child = "ses_a"
	s := newSubagents(subagentParent)
	s.observe(childCreated(t, child, subagentParent))
	s.observe(launchReturned(t, child, "running"))
	s.observe(executing(t, child))
	wantState(t, s, "the child works", subSnapshot{held: true, working: []string{child}})
	s.giveUp(child)
	wantState(t, s, "giving up a working child changes nothing", subSnapshot{held: true, working: []string{child}})

	s.observe(executionEnd(t, "session.execution.failed", child))
	wantState(t, s, "the child ended", subSnapshot{held: true, ended: []string{child}})
	s.giveUp(child)
	wantState(t, s, "the report given up", subSnapshot{})
}

// A synthetic item that names no child is a report all the same: the execution answering it is the turn's business.
func TestSubagents_reportWithoutChild(t *testing.T) {
	const inbox = "msg_1"
	s := newSubagents(subagentParent)
	if !s.observe(report(t, subagentParent, inbox, "")) {
		t.Error("a report with no child did not change whether the turn is held")
	}
	wantState(t, s, "a report naming no child", subSnapshot{held: true})
	s.observe(inboxDelivered(t, subagentParent, inbox))
	wantState(t, s, "its execution answers it", subSnapshot{held: true})
	s.observe(executionEnd(t, "session.execution.succeeded", subagentParent))
	wantState(t, s, "the execution ended", subSnapshot{})
}

// A grandchild's steps are the turn's, but its report goes to its own parent: it never holds this session's turn.
func TestSubagents_grandchildNeverHolds(t *testing.T) {
	const (
		child      = "ses_a"
		grandchild = "ses_b"
		inbox      = "msg_1"
	)
	s := newSubagents(subagentParent)
	s.observe(childCreated(t, child, subagentParent))
	s.observe(executionEnd(t, "session.execution.succeeded", child))
	s.observe(report(t, subagentParent, inbox, child))
	s.observe(inboxDelivered(t, subagentParent, inbox))
	s.observe(executionEnd(t, "session.execution.succeeded", subagentParent))
	wantState(t, s, "the child reported", subSnapshot{})

	if s.observe(childCreated(t, grandchild, child)) {
		t.Error("a grandchild created changed whether the turn is held")
	}
	wantState(t, s, "a grandchild created", subSnapshot{})
	if !s.owns(child) || !s.owns(grandchild) {
		t.Errorf("owns %v %v, want both", s.owns(child), s.owns(grandchild))
	}
	if s.owns("ses_other") || s.owns("") {
		t.Error("a session this turn never created is not its own")
	}
	// It works and ends — reporting to its own parent, not to this session's turn.
	s.observe(executing(t, grandchild))
	if s.observe(executionEnd(t, "session.execution.succeeded", grandchild)) {
		t.Error("a grandchild's end changed whether the turn is held")
	}
	wantState(t, s, "the grandchild ended", subSnapshot{})
}

// Frames of a session that is neither this one nor one of its subagents change nothing.
func TestSubagents_unrelatedSessions(t *testing.T) {
	s := newSubagents(subagentParent)
	for _, f := range []Envelope{
		childCreated(t, "ses_other_child", "ses_other"),
		executing(t, "ses_other"),
		executionEnd(t, "session.execution.succeeded", "ses_other"),
		report(t, "ses_other", "msg_other", "ses_other_child"),
	} {
		if s.observe(f) {
			t.Errorf("%s %s changed whether the turn is held", f.Type, f.SessionID)
		}
	}
	wantState(t, s, "unrelated sessions", subSnapshot{})
	if s.owns("ses_other_child") {
		t.Error("another session's child is not this turn's")
	}
}

// The owner's own prompt is an inbox item too, and never a report: with no child and no synthetic item the turn is
// not held at all.
func TestSubagents_ownerPromptNeverHolds(t *testing.T) {
	s := newSubagents(subagentParent)
	if s.observe(ownerPrompt(t, subagentParent, "msg_1")) {
		t.Error("the owner's prompt changed whether the turn is held")
	}
	wantState(t, s, "the owner's prompt", subSnapshot{})
}

// A report the state saw queued or delivered before the break is dropped by a restore: the delivery and the
// execution's end that would have answered it may both sit in the gap, while the record's own entry for the report and
// the children's states say what is left of the turn.
func TestSubagents_restoreDropsReports(t *testing.T) {
	const inbox = "msg_1"
	s := newSubagents(subagentParent)
	s.observe(report(t, subagentParent, inbox, ""))
	s.observe(inboxDelivered(t, subagentParent, inbox))
	wantState(t, s, "a report being answered", subSnapshot{held: true})

	s.restore(nil, nil, false)
	wantState(t, s, "a restore drops the reports the break left", subSnapshot{})
}

// A grandchild works under a session of its own: it is not awaited and never holds the turn, but a stop of the turn has
// to reach it like a child.
func TestSubagents_grandchildWorks(t *testing.T) {
	const (
		child      = "ses_a"
		grandchild = "ses_b"
	)
	s := newSubagents(subagentParent)
	s.observe(childCreated(t, child, subagentParent))
	s.observe(childCreated(t, grandchild, child))
	if got := s.running(); !slices.Equal(got, []string{child}) {
		t.Fatalf("running %v, want the child alone: a grandchild works from its own execution's start", got)
	}
	s.observe(executing(t, grandchild))
	wantState(t, s, "the grandchild works", subSnapshot{held: true, working: []string{child}})
	if got := s.running(); !slices.Equal(got, []string{child, grandchild}) {
		t.Errorf("running %v, want the child and the grandchild", got)
	}

	s.observe(executionEnd(t, "session.execution.succeeded", grandchild))
	if got := s.running(); !slices.Equal(got, []string{child}) {
		t.Errorf("running %v, want the working child alone", got)
	}
	wantState(t, s, "the grandchild ended", subSnapshot{held: true, working: []string{child}})
}

// reset forgets the turn's children and its reports: the next turn starts with none of them.
func TestSubagents_reset(t *testing.T) {
	s := newSubagents(subagentParent)
	s.observe(childCreated(t, "ses_a", subagentParent))
	s.observe(report(t, subagentParent, "msg_1", ""))
	wantState(t, s, "a child and a report", subSnapshot{held: true, working: []string{"ses_a"}})
	s.reset()
	wantState(t, s, "after a reset", subSnapshot{})
	if s.owns("ses_a") {
		t.Error("a reset keeps the child")
	}
}

// A restore resets the running flag of every session it is told about, a grandchild's too: one whose end frame the break
// swallowed does not work on for good.
func TestSubagents_restoreStopsEveryRunningSession(t *testing.T) {
	const (
		child      = "ses_a"
		grandchild = "ses_b"
	)
	s := newSubagents(subagentParent)
	s.observe(childCreated(t, child, subagentParent))
	s.observe(childCreated(t, grandchild, child))
	s.observe(executing(t, grandchild))
	if got := s.running(); !slices.Equal(got, []string{child, grandchild}) {
		t.Fatalf("running %v, want the child and the grandchild", got)
	}

	// The active list names neither of them: the grandchild's lost end is not what the state keeps.
	s.restore(nil, nil, false)
	if got := s.running(); len(got) != 0 {
		t.Errorf("running %v, want nothing at work once neither session runs", got)
	}
	// The grandchild is still one of the turn's, so a stop can reach it.
	if !s.owns(grandchild) {
		t.Error("a restore forgets the grandchild")
	}
}

// A report the state saw queued is known by its inbox id: a stop cancels that one, and not one an execution already took
// out of the inbox.
func TestSubagents_queuedReports(t *testing.T) {
	const (
		queued    = "msg_1"
		delivered = "msg_2"
	)
	s := newSubagents(subagentParent)
	s.observe(report(t, subagentParent, queued, ""))
	s.observe(report(t, subagentParent, delivered, ""))
	s.observe(inboxDelivered(t, subagentParent, delivered))
	if got := s.queuedReports(); !slices.Equal(got, []string{queued}) {
		t.Errorf("queued reports %v, want the one no execution took", got)
	}
}

// After a break the state is set from what the record and the active list say. Children it knew stay known, a child
// that runs works, one whose execution is over with no report in the record is awaited (the grace gives it up), one
// whose report the record holds is done, and a child the frames never showed is recorded from the record.
func TestSubagents_restore(t *testing.T) {
	const (
		known   = "ses_known"
		working = "ses_working"
		unfound = "ses_unfound"
	)
	s := newSubagents(subagentParent)
	s.observe(childCreated(t, known, subagentParent))
	s.observe(childCreated(t, working, subagentParent))
	wantState(t, s, "two children created", subSnapshot{held: true, working: []string{known, working}})

	// The break hid everything after the creation: known reported, working works on, and the record names a child the
	// state never saw created.
	s.restore([]string{working}, []string{unfound}, false)
	wantState(t, s, "restored from the record and the active list",
		subSnapshot{held: true, working: []string{working}, ended: []string{unfound}})
	if !s.owns(known) || !s.owns(unfound) {
		t.Errorf("owns %v %v, want every child the restore named or knew", s.owns(known), s.owns(unfound))
	}

	// A report the record holds that no execution answered holds the turn by itself.
	s.restore(nil, nil, true)
	wantState(t, s, "a record holding an unanswered report", subSnapshot{held: true})
	// The execution it waits for takes it out of the queue, and with it the hold.
	s.observe(executionEnd(t, "session.execution.succeeded", subagentParent))
	wantState(t, s, "the execution that answered it", subSnapshot{})
}

// Whether a child owes a report is what its launch said: a call that returned while the child works names it as running
// in the tool's result, and the child's end is then the report the turn waits for. A call that waited for its subagent
// returns once the child is done and names it not running, so that child holds nothing once its execution is over —
// while it works it is one of the turn's all the same.
func TestSubagents_launchDecidesTheReport(t *testing.T) {
	const (
		waited     = "ses_waited"
		background = "ses_background"
	)
	s := newSubagents(subagentParent)
	s.observe(childCreated(t, waited, subagentParent))
	wantState(t, s, "a child of a call still waiting", subSnapshot{held: true, working: []string{waited}})
	s.observe(launchReturned(t, waited, "completed"))
	s.observe(executionEnd(t, "session.execution.succeeded", waited))
	wantState(t, s, "the child of a call that waited for it", subSnapshot{})
	if !s.owns(waited) {
		t.Error("a child that owes nothing is still one of the turn's: its steps counted while it worked")
	}

	s.observe(childCreated(t, background, subagentParent))
	s.observe(launchReturned(t, background, "running"))
	s.observe(executionEnd(t, "session.execution.succeeded", background))
	wantState(t, s, "the child of a call that returned at once", subSnapshot{held: true, ended: []string{background}})
	s.observe(report(t, subagentParent, "msg_1", background))
	wantState(t, s, "its report queued", subSnapshot{held: true})
	s.observe(inboxDelivered(t, subagentParent, "msg_1"))
	s.observe(executionEnd(t, "session.execution.succeeded", subagentParent))
	wantState(t, s, "the execution that answered its report", subSnapshot{})
}

// A child under a child: the first one's execution ends because it started the second in the background, and its report
// is owed while the second still works. The turn is held by that work, so the wait for the report is armed only once
// the second one's execution is over too, and then with a full grace of its own.
func TestSubagents_grandchildHoldsWhileTheChildAwaits(t *testing.T) {
	const (
		child      = "ses_a"
		grandchild = "ses_b"
	)
	s := newSubagents(subagentParent)
	s.observe(childCreated(t, child, subagentParent))
	s.observe(launchReturned(t, child, "running"))
	s.observe(childCreated(t, grandchild, child))
	s.observe(executing(t, grandchild))
	s.observe(executionEnd(t, "session.execution.succeeded", child))
	wantState(t, s, "the child's execution ended, its report owed", subSnapshot{held: true, ended: []string{child}})
	if got := s.running(); !slices.Equal(got, []string{grandchild}) {
		t.Errorf("running %v, want the grandchild", got)
	}

	r := &run{sid: subagentParent, subs: s, turn: &turn{}}
	defer r.stopReport()
	r.armReport()
	if r.reportC != nil {
		t.Error("the report wait was armed while the grandchild still works")
	}

	s.observe(executionEnd(t, "session.execution.succeeded", grandchild))
	wantState(t, s, "the grandchild ended", subSnapshot{held: true, ended: []string{child}})
	r.armReport()
	if r.reportC == nil {
		t.Error("the report wait was not armed once nothing but the owed report holds the turn")
	}
}

// After a break, a child the record names is one whose launch left it running in the background: it is awaited when its
// execution is over with no report in the record, and it owes again when a follow-up's end comes. A child the state knew
// as one a call waited for is asked for nothing, and a background child the state knew stays awaited.
func TestSubagents_restoreFollowsTheLaunch(t *testing.T) {
	const (
		waited     = "ses_waited"
		background = "ses_background"
		awaited    = "ses_awaited"
	)
	s := newSubagents(subagentParent)
	s.observe(childCreated(t, waited, subagentParent))
	s.observe(launchReturned(t, waited, "completed"))
	s.observe(executionEnd(t, "session.execution.succeeded", waited))
	wantState(t, s, "a child a call waited for", subSnapshot{})

	s.restore(nil, []string{waited}, false)
	wantState(t, s, "the record asked about a child a call waited for", subSnapshot{})

	s.observe(childCreated(t, background, subagentParent))
	s.observe(launchReturned(t, background, "running"))
	s.observe(executionEnd(t, "session.execution.succeeded", background))
	wantState(t, s, "a child launched in the background", subSnapshot{held: true, ended: []string{background}})
	s.restore(nil, []string{background}, false)
	wantState(t, s, "the record named it as running", subSnapshot{held: true, ended: []string{background}})

	s.restore(nil, []string{awaited}, false)
	wantState(t, s, "a child the record named as running", subSnapshot{held: true, ended: []string{awaited}})
	s.observe(executing(t, awaited))
	wantState(t, s, "its follow-up works", subSnapshot{held: true, working: []string{awaited}})
	s.observe(executionEnd(t, "session.execution.interrupted", awaited))
	wantState(t, s, "its follow-up ended", subSnapshot{held: true, ended: []string{awaited}})
}
