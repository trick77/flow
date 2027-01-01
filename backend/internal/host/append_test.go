package host

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/trick77/ship/kit/waittest"

	"github.com/trick77/flow/internal/event"
	"github.com/trick77/flow/internal/hostproto"
)

// An event the log does not take ends the host in the middle of the turn: Pump returns only once the adapter did, and
// the fake one returns only when it is cancelled.
func TestHost_failedAppendStopsHost(t *testing.T) {
	f := newFake()
	r := start(t, filepath.Join(t.TempDir(), "events.jsonl"), f)
	openTurn(t, r, f)
	// The writer closes itself when it cannot cut a failed write.
	if err := r.h.w.Close(); err != nil {
		t.Fatal(err)
	}
	f.out <- draft(event.KindAssistantText, event.AssistantText{BlockID: "b1", Text: "hello"})
	waittest.Done(t, "the host stopped", r.h.Stopped())
	err := waittest.Recv(t, "the pump's end", r.done)
	r.done <- err // the rig's stop takes it again
	if !errors.Is(err, os.ErrClosed) {
		t.Errorf("the host ended with %v, want the writer's error", err)
	}
	if n := count(r.events(), event.KindTurnEnded); n != 0 {
		t.Errorf("%d turn.ended, want the turn left open for the next host", n)
	}
}

// A command whose event the log did not take is refused, also when it is sent again, and never reaches the agent.
func TestCommand_failedAppendIsRefused(t *testing.T) {
	f := newFake()
	r := start(t, filepath.Join(t.TempDir(), "events.jsonl"), f)
	openTurn(t, r, f)
	f.out <- draft(event.KindPermissionRequested, event.PermissionRequested{RequestID: "p1", Tool: "Bash",
		Kind: event.PermissionKindCommand, Mode: event.PermissionModeAuto})
	r.waitStatusAfter(event.KindPermissionRequested, 1)
	if err := r.h.w.Close(); err != nil {
		t.Fatal(err)
	}
	reply := cmd(t, "r1", event.CmdPermissionReply, event.PermissionReply{RequestID: "p1",
		Decision: event.ReplyDecisionAllowOnce})
	for _, try := range []string{"first", "again"} {
		dup, err := r.h.Command(reply)
		var ce *CommandError
		if dup || !errors.As(err, &ce) || ce.Code != hostproto.CodeShutdown {
			t.Errorf("%s: duplicate %v, error %v, want shutdown", try, dup, err)
		}
	}
	r.stop() // the forwarder is gone: nothing reaches the adapter any more
	select {
	case c := <-f.got:
		t.Errorf("the adapter got %s", c.Kind)
	default:
	}
}

// A log that ends between a turn.ended and its session.status: the next host logs the status the turn's outcome owes.
func TestAnnounce_statusOfAnEndedTurn(t *testing.T) {
	for _, tc := range []struct {
		logged  event.SessionStatus
		outcome event.TurnOutcome
		want    event.SessionStatus
	}{
		{event.SessionStatusWorking, event.TurnOutcomeCompleted, event.SessionStatusDone},
		{event.SessionStatusWorking, event.TurnOutcomeLost, event.SessionStatusFailed},
		{event.SessionStatusApproval, event.TurnOutcomeError, event.SessionStatusFailed},
	} {
		t.Run(string(tc.logged)+", "+string(tc.outcome), func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "events.jsonl")
			writeLog(t, path,
				ev(t, event.KindSessionStarted, "", event.SessionStarted{Provider: event.ProviderClaude, Model: "m",
					Mode: event.PermissionModeAuto, Cwd: "/"}),
				ev(t, event.KindMessageUser, "t-1", event.UserMessage{MessageID: "m1", Text: "go",
					Origin: event.MessageOriginUser}),
				ev(t, event.KindTurnStarted, "t-1", event.TurnStarted{MessageID: "m1", Provider: event.ProviderClaude}),
				ev(t, event.KindSessionStatus, "t-1", event.SessionStatusChanged{Status: tc.logged}),
				ev(t, event.KindTurnEnded, "t-1", event.TurnEnded{Outcome: tc.outcome}))
			r := start(t, path, newFake())
			if h, s := r.h.Hello(0), lastStatus(t, r.events()); h.Status != tc.want || h.Busy || s != tc.want {
				t.Errorf("status %s (busy %v), logged %s, want %s", h.Status, h.Busy, s, tc.want)
			}
			r.stop()
		})
	}
}

// A log that ends behind a message.user, no turn.started after it, owes the message its turn: the next host starts it,
// once and without logging the message again. A host started held leaves it to the sender's retry, but for the message
// that tells of an answer to a late plan. A report whose outcome the log does not hold waits for its command. A log that
// ends one step earlier, behind the message.dequeued, owes it too: the message is queued again.
func TestRecover_messageWithoutItsTurn(t *testing.T) {
	logged := func(cmd string, m event.UserMessage) event.Event {
		e := ev(t, event.KindMessageUser, "t-1", m)
		e.Cmd = cmd
		return e
	}
	one := event.ChildReport{Session: "c1", Outcome: event.ReportOutcomeDone, Title: "one", Summary: "a"}
	two := event.ChildReport{Session: "c2", Outcome: event.ReportOutcomeFailed, Title: "two", Summary: "b"}
	inQueue := func(id string, r event.ChildReport) event.Event {
		return ev(t, event.KindMessageQueued, "", event.MessageQueued{MessageID: id, Text: r.Summary,
			Origin: event.MessageOriginChildReport, FromSession: r.Session, Report: &r})
	}
	sent := func(id string) event.Event {
		return ev(t, event.KindMessageDequeued, "", event.MessageDequeued{MessageID: id, Reason: event.DequeueReasonSent})
	}
	owner := event.UserMessage{MessageID: "m1", Text: "go", Origin: event.MessageOriginUser}
	header := func(r event.ChildReport) string {
		return reportHeader(r.Title, r.Session, r.Outcome) + "\n" + r.Summary
	}
	retry := send(t, "m1", "go")
	reportRetry := report(t, "r1", "c1", one.Outcome, one.Title, one.Summary)
	for name, tc := range map[string]struct {
		log    []event.Event
		reason event.ResumeReason
		waits  bool           // for retry
		retry  *event.Command // nil: the message came from the queue
		dup    bool
		id     string
		text   string
		cards  int
	}{
		"sent": {log: []event.Event{logged("m1", owner)}, retry: &retry, dup: true, id: "m1", text: "go"},
		"sent, host started held": {log: []event.Event{logged("m1", owner)}, reason: event.ResumeReasonCommand,
			waits: true, retry: &retry, dup: true, id: "m1", text: "go"},
		"queued": {log: []event.Event{ev(t, event.KindMessageQueued, "", event.MessageQueued{MessageID: "m1", Text: "go",
			Origin: event.MessageOriginUser}), sent("m1"), logged("", owner)}, id: "m1", text: "go"},
		"queued, the log ends behind the dequeue": {log: []event.Event{ev(t, event.KindMessageQueued, "",
			event.MessageQueued{MessageID: "m1", Text: "go", Origin: event.MessageOriginUser}), sent("m1")}, id: "m1",
			text: "go"},
		"queued reports, the log ends behind the dequeues": {log: []event.Event{inQueue("r1", one), inQueue("r2", two),
			sent("r1"), sent("r2")}, id: "r1", text: header(one) + "\n\n" + header(two), cards: 2},
		"queued reports, one card logged": {log: []event.Event{inQueue("r1", one), inQueue("r2", two), sent("r1"),
			sent("r2"), logged("", event.UserMessage{MessageID: "r1", Text: "both", Origin: event.MessageOriginChildReport}),
			ev(t, event.KindChildReported, "t-1", event.ChildReported(one))}, id: "r1",
			text: header(one) + "\n\n" + header(two), cards: 2},
		"report without its card": {log: []event.Event{logged("r1", event.UserMessage{MessageID: "r1", Text: "a",
			Origin: event.MessageOriginChildReport, FromSession: "c1"})}, waits: true, retry: &reportRetry, id: "r1",
			text: header(one), cards: 1},
		"answer to a late plan, host started held": {log: []event.Event{logged("reply-pl", event.UserMessage{
			MessageID: "reply-pl", Text: planApproved, Origin: event.MessageOriginPlanReply})},
			reason: event.ResumeReasonCommand, id: "reply-pl", text: planApproved},
	} {
		t.Run(name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "events.jsonl")
			writeLog(t, path, append([]event.Event{ev(t, event.KindSessionStarted, "", event.SessionStarted{
				Provider: event.ProviderClaude, Model: "m", Mode: event.PermissionModeAuto, Cwd: "/"})}, tc.log...)...)
			f := newFake()
			r := startCfg(t, Config{LogPath: path, Adapter: f, ResumeReason: tc.reason})
			if tc.waits {
				pumped(t, r, f)
				nothingSent(t, r, f)
			}
			if tc.retry != nil {
				if dup, err := r.h.Command(*tc.retry); dup != tc.dup || err != nil {
					t.Errorf("retry: duplicate %v, %v", dup, err)
				}
			}
			if m := nextSend(t, f); m.MessageID != tc.id || m.Text != tc.text {
				t.Errorf("the adapter got %+v", m)
			}
			r.waitStatusAfter(event.KindTurnStarted, 1)
			endTurn(f, event.TurnOutcomeCompleted)
			r.waitStatusAfter(event.KindTurnEnded, 1)
			r.stop()
			r, f = life(t, path, spec())
			pumped(t, r, f)
			nothingSent(t, r, f)
			evs := r.events()
			if got := users(t, evs); !slices.Equal(got, []string{tc.id}) || count(evs, event.KindTurnStarted) != 1 ||
				count(evs, event.KindChildReported) != tc.cards {
				t.Errorf("messages %v, log %v", got, kinds(evs))
			}
		})
	}
}
