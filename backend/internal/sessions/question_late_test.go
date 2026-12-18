package sessions

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/trick77/ship/kit/waittest"

	"github.com/trick77/flow/internal/apitypes"
	"github.com/trick77/flow/internal/event"
	"github.com/trick77/flow/internal/flowdproto"
	"github.com/trick77/flow/internal/flowdproto/flowdfake"
	"github.com/trick77/flow/internal/sandboxes"
)

// questionScript asks question q1 ("Which one?", two options) for the message "ask" and echoes any other.
func questionScript(text string) []event.EventDraft {
	if text != "ask" {
		return flowdfake.Echo(text)
	}
	b, _ := json.Marshal(event.QuestionAsked{RequestID: "q1", Questions: []event.Question{{ID: "q0",
		Text: "Which one?", Options: []event.QuestionOption{{ID: "o1", Label: "Option A"},
			{ID: "o2", Label: "Option B"}}}}})
	return []event.EventDraft{{Kind: event.KindQuestionAsked, Data: b}}
}

// questionRig is planRig's twin: a rig with the idle stop on at an hour, one clock for Flow and the host, the Notify
// calls recorded, and a followed session whose turn waits on the question q1. setup runs before the service starts.
func questionRig(t *testing.T, setup ...func(*rig)) (*rig, *testClock, *noted, string) {
	t.Helper()
	r := newRig(t)
	for _, f := range setup {
		f(r)
	}
	clock := &testClock{t: time.Now()}
	r.svc.Now, r.sb.api.Now = clock.now, clock.now
	r.svc.IdleStopAfter = time.Hour
	r.sb.api.Script = questionScript
	n := new(noted)
	r.svc.Notify = func(_, what string, d NoteDetail) {
		n.mu.Lock()
		defer n.mu.Unlock()
		n.got = append(n.got, what)
		n.details = append(n.details, d)
	}
	if err := r.svc.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	id := newSession(t, r)
	if _, err := r.svc.Command(t.Context(), id, "m1", event.CmdMessageSend, event.MessageSend{MessageID: "m1",
		Text: "ask", Origin: event.MessageOriginUser}); err != nil {
		t.Fatal(err)
	}
	waittest.For(t, "the row waiting on the question", func() bool {
		se := row(t, r, id)
		return se.Status == "question" && se.TurnStartedAt != nil && se.WaitingFor != ""
	})
	return r, clock, n, id
}

// questionLog reads the session's log as "kind" or "kind:detail" (a question's outcome, a status, a resume's
// reason, a message's origin and a turn's outcome).
func questionLog(t *testing.T, r *rig, id string) []string {
	t.Helper()
	var out []string
	for _, e := range logOf(t, r, id) {
		p, err := e.Payload()
		if err != nil {
			t.Fatal(err)
		}
		s := string(e.Kind)
		switch p := p.(type) {
		case *event.QuestionResolved:
			s += ":" + string(p.Outcome)
		case *event.SessionStatusChanged:
			s += ":" + string(p.Status)
		case *event.SessionResumed:
			s += ":" + string(p.Reason)
		case *event.UserMessage:
			s += ":" + string(p.Origin)
		case *event.TurnEnded:
			s += ":" + string(p.Outcome)
		}
		out = append(out, s)
	}
	return out
}

// texts is the origin and text of the log's message.user events.
func texts(t *testing.T, r *rig, id string) []string {
	t.Helper()
	var out []string
	for _, e := range logOf(t, r, id) {
		if e.Kind != event.KindMessageUser {
			continue
		}
		p, err := e.Payload()
		if err != nil {
			t.Fatal(err)
		}
		u := p.(*event.UserMessage)
		out = append(out, string(u.Origin)+" "+u.Text)
	}
	return out
}

// archivedQuestionClosed checks an archived session that waited on a question: the row done and waiting for
// nothing, the log ending in the question expired by a host started for it.
func archivedQuestionClosed(t *testing.T, r *rig, id string) {
	t.Helper()
	se := row(t, r, id)
	if se.ArchivedAt == nil || se.Status != "done" || se.WaitingFor != "" {
		t.Errorf("row: archived %v status %q waiting for %q", se.ArchivedAt, se.Status, se.WaitingFor)
	}
	log := questionLog(t, r, id)
	if got := strings.Join(log[max(len(log)-5, 0):], " "); got !=
		"turn.ended:interrupted session.resumed:command question.resolved:expired session.status:done stream.caught_up" {
		t.Errorf("log's end: %s", got)
	}
	if n := count(log, "question.resolved:expired"); n != 1 {
		t.Errorf("%d question.resolved expired, want 1: %v", n, log)
	}
	if u := hostUnit(t, r, id); u == flowdproto.UnitActive {
		t.Error("the host started to close the question still runs")
	}
}

// An idle stop ends the host of a session that waits on a question and leaves the question open: the row still says
// question and what it waits for, with no turn open, and the owner is not told a second time. The owner's answer
// then starts the host, held, and the agent goes on in a turn of its own under Flow's line (question_reply), told
// what the owner chose or that they declined. The second click is the same command and changes nothing.
func TestReplyQuestion_afterIdleStop(t *testing.T) {
	for name, tc := range map[string]struct {
		reply   event.QuestionReply
		outcome string
		text    string
	}{
		"answered": {event.QuestionReply{RequestID: "q1",
			Answers: []event.Answer{{QuestionID: "q0", OptionIds: []string{"o2"}}}}, "answered",
			"The owner answered your question.\nWhich one?: Option B"},
		"declined": {event.QuestionReply{RequestID: "q1", Declined: true}, "declined",
			"The owner declined to answer your question. Go on with your best judgement."},
	} {
		t.Run(name, func(t *testing.T) {
			r, clock, n, id := questionRig(t)
			idleStopPlan(t, r, clock, id)
			se := row(t, r, id)
			if se.Status != "question" || se.WaitingFor != "Which one?" || se.TurnStartedAt != nil ||
				!se.TurnInterrupted {
				t.Errorf("row after the idle stop: status %q waiting for %q turn %v interrupted %v", se.Status,
					se.WaitingFor, se.TurnStartedAt, se.TurnInterrupted)
			}
			log := questionLog(t, r, id)
			if got := strings.Join(log[len(log)-4:], " "); got !=
				"question.asked session.status:question turn.ended:interrupted stream.caught_up" {
				t.Errorf("log's end after the idle stop: %s", got)
			}
			if slices.ContainsFunc(log, func(s string) bool { return strings.HasPrefix(s, "question.resolved") }) {
				t.Errorf("the idle stop resolved the question: %v", log)
			}
			ran, err := r.svc.ReplyQuestion(t.Context(), id, "q1", tc.reply)
			if err != nil || !ran {
				t.Fatalf("reply: ran %v, %v", ran, err)
			}
			waittest.For(t, "the turn the answer started to end", func() bool {
				return row(t, r, id).Status == "done"
			})
			mirrored(t, r, id)
			got := strings.Join(questionLog(t, r, id)[len(log)-1:], " ")
			want := "session.resumed:command question.resolved:" + tc.outcome + " message.user:question_reply " +
				"turn.started session.status:working assistant.text turn.ended:completed session.status:done " +
				"stream.caught_up"
			if got != want {
				t.Errorf("log after the reply:\n got %s\nwant %s", got, want)
			}
			if m := texts(t, r, id); m[len(m)-1] != "question_reply "+tc.text {
				t.Errorf("the agent was told %q, want %q", m[len(m)-1], "question_reply "+tc.text)
			}
			if u := hostUnit(t, r, id); u != flowdproto.UnitActive {
				t.Errorf("host after the reply: %s, want it left running for the turn", u)
			}
			se = row(t, r, id)
			if se.TurnPrompt != "ask" || se.WaitingFor != "" {
				t.Errorf("row after the reply: prompt %q waiting for %q", se.TurnPrompt, se.WaitingFor)
			}
			if notes := n.list(); count(notes, NoteQuestion) != 1 {
				t.Errorf("notified %v, want the question told once", notes)
			}
			// A second click is the same command: nothing more happens, no second turn.
			if ran, err := r.svc.ReplyQuestion(t.Context(), id, "q1", tc.reply); err != nil || !ran {
				t.Errorf("second reply: ran %v, %v", ran, err)
			}
			mirrored(t, r, id)
			if log := questionLog(t, r, id); count(log, "turn.started") != 2 ||
				count(log, "message.user:question_reply") != 1 {
				t.Errorf("after the second click: %v", log)
			}
		})
	}
}

// A reply the host does not take (the row still says question, the host knows no such open question) leaves nothing
// running: the host started for it is stopped again (replyStops), and the question stays open for its own reply.
func TestReplyQuestion_refusedStopsTheHostItStarted(t *testing.T) {
	r, clock, _, id := questionRig(t)
	idleStopPlan(t, r, clock, id)
	ran, err := r.svc.ReplyQuestion(t.Context(), id, "other", event.QuestionReply{RequestID: "other",
		Declined: true})
	if !ran {
		t.Error("ran false: the host was asked")
	}
	failsWith(t, "a reply to another request", err, apitypes.ErrorCodeRequestNotPending)
	if u := hostUnit(t, r, id); u == flowdproto.UnitActive {
		t.Error("the host started for a refused reply still runs")
	}
	mirrored(t, r, id)
	if se := row(t, r, id); se.Status != "question" || se.WaitingFor != "Which one?" {
		t.Errorf("row after the refused reply: %q %q", se.Status, se.WaitingFor)
	}
	if ran, err := r.svc.ReplyQuestion(t.Context(), id, "q1", event.QuestionReply{RequestID: "q1",
		Declined: true}); err != nil || !ran {
		t.Errorf("the question's own reply: ran %v, %v", ran, err)
	}
}

// A message sent while a stopped host's question is open starts a turn first: the host expires the question, and
// the reply that comes after it is not pending and starts no second turn.
func TestReplyQuestion_messageFirstExpires(t *testing.T) {
	r, clock, _, id := questionRig(t)
	idleStopPlan(t, r, clock, id)
	if _, err := r.svc.Command(t.Context(), id, "m2", event.CmdMessageSend, event.MessageSend{MessageID: "m2",
		Text: "never mind", Origin: event.MessageOriginUser}); err != nil {
		t.Fatal(err)
	}
	waittest.For(t, "the message's turn to end", func() bool { return row(t, r, id).Status == "done" })
	log := questionLog(t, r, id)
	if count(log, "question.resolved:expired") != 1 {
		t.Fatalf("log: %v", log)
	}
	_, err := r.svc.ReplyQuestion(t.Context(), id, "q1", event.QuestionReply{RequestID: "q1", Declined: true})
	failsWith(t, "a reply after the question expired", err, apitypes.ErrorCodeRequestNotPending)
	mirrored(t, r, id)
	if got := questionLog(t, r, id); !slices.Equal(got, log) {
		t.Errorf("the refused reply wrote to the log:\n got %v\nwant %v", got, log)
	}
}

// A reply while the turn runs reaches the running host and resolves the question inside it, as today: the host is
// not restarted (no session.resumed), and no turn of its own starts.
func TestReplyQuestion_whileTheTurnRuns(t *testing.T) {
	r, _, _, id := questionRig(t)
	ran, err := r.svc.ReplyQuestion(t.Context(), id, "q1", event.QuestionReply{RequestID: "q1",
		Answers: []event.Answer{{QuestionID: "q0", OptionIds: []string{"o1"}}}})
	if err != nil || !ran {
		t.Fatalf("reply: ran %v, %v", ran, err)
	}
	mirrored(t, r, id)
	log := questionLog(t, r, id)
	if count(log, "question.resolved:answered") != 1 || count(log, "turn.started") != 1 ||
		slices.ContainsFunc(log, func(s string) bool { return strings.HasPrefix(s, "session.resumed") }) {
		t.Errorf("log: %v", log)
	}
	if u := hostUnit(t, r, id); u != flowdproto.UnitActive {
		t.Errorf("host after the reply: %s", u)
	}
}

// A reply on a row that does not wait for a question starts no sandbox and no host: the answer had nothing to act
// on.
func TestReplyQuestion_staleStartsNothing(t *testing.T) {
	r := newRig(t)
	id := newSession(t, r)
	ctx := t.Context()
	if err := r.sb.api.StopSession(ctx, id, false); err != nil {
		t.Fatal(err)
	}
	r.sb.warmErr = sandboxes.ErrNotWarm
	ensures := r.sb.ensures.Load()
	ran, err := r.svc.ReplyQuestion(ctx, id, "q1", event.QuestionReply{RequestID: "q1", Declined: true})
	if err != nil {
		t.Fatal(err)
	}
	if ran {
		t.Error("ran true for a reply that reached no host")
	}
	if n := r.sb.ensures.Load(); n != ensures {
		t.Errorf("the stale reply started the sandbox (%d ensures)", n-ensures)
	}
	if u := hostUnit(t, r, id); u == flowdproto.UnitActive {
		t.Error("the stale reply started the host")
	}
}

// A started session that waits on a question is archived with the session that started it: stopped plainly first,
// then its question is closed as the parent's would be, and its row set without a report to the parent.
func TestArchive_closesTheQuestion(t *testing.T) {
	t.Run("running, waiting on the question", func(t *testing.T) {
		r, _, _, id := questionRig(t, keepLogs)
		if err := r.svc.ArchiveUnlessLoss(t.Context(), id); err != nil {
			t.Fatal(err)
		}
		archivedQuestionClosed(t, r, id)
	})
	t.Run("stopped idle before", func(t *testing.T) {
		r, clock, _, id := questionRig(t, keepLogs)
		idleStopPlan(t, r, clock, id)
		if err := r.svc.ArchiveUnlessLoss(t.Context(), id); err != nil {
			t.Fatal(err)
		}
		archivedQuestionClosed(t, r, id)
	})
	t.Run("stopped idle before, the owner's drop", func(t *testing.T) {
		r, clock, _, id := questionRig(t, keepLogs)
		idleStopPlan(t, r, clock, id)
		if err := r.svc.Archive(t.Context(), id); err != nil {
			t.Fatal(err)
		}
		archivedQuestionClosed(t, r, id)
	})
	t.Run("a started session's", func(t *testing.T) {
		r, parent := childRig(t, parentAuto, func(s *Service) {
			sb := s.Sandboxes.(*fakeSandboxes)
			sb.api.Script = func(text string) []event.EventDraft {
				if strings.Contains(text, "ask it") {
					return questionScript("ask")
				}
				return questionScript(text)
			}
			s.Sandboxes = keptLogs{sb}
		})
		c := startChild(t, r, "c1", parent, flowdproto.ChildCreate{Title: "kid", Prompt: "ask it"})
		waittest.For(t, "the started session waiting on its question", func() bool {
			se := row(t, r, c.ID)
			return se.Status == "question" && se.TurnStartedAt != nil
		})
		if err := r.svc.ArchiveUnlessLoss(t.Context(), parent); err != nil {
			t.Fatal(err)
		}
		if row(t, r, parent).ArchivedAt == nil {
			t.Fatal("the parent is not archived")
		}
		archivedQuestionClosed(t, r, c.ID)
	})
}

// In a stopped sandbox no host can close the question and none is started for it: Flow sets the row itself, and the
// log stays as the stop left it.
func TestArchive_closesTheQuestionInAStoppedSandbox(t *testing.T) {
	r := newRig(t)
	r.sb.api.Script = questionScript
	id := newSession(t, r)
	ctx := t.Context()
	if _, err := r.svc.Command(ctx, id, "m1", event.CmdMessageSend, event.MessageSend{MessageID: "m1", Text: "ask",
		Origin: event.MessageOriginUser}); err != nil {
		t.Fatal(err)
	}
	if err := r.sb.api.StopSession(ctx, id, false); err != nil {
		t.Fatal(err)
	}
	// As the mirror leaves the row of a session whose question a stop left open.
	if err := r.svc.Store.ApplyMirror(ctx, id, Mirror{Status: "question", WaitingFor: "Which one?",
		SetWaitingFor: true}); err != nil {
		t.Fatal(err)
	}
	log := questionLog(t, r, id)
	r.sb.warmErr = sandboxes.ErrNotWarm
	ensures := r.sb.ensures.Load()
	if err := r.svc.Archive(ctx, id); err != nil {
		t.Fatal(err)
	}
	if n := r.sb.ensures.Load(); n != ensures {
		t.Errorf("the archive started the sandbox (%d ensures)", n-ensures)
	}
	if se := row(t, r, id); se.ArchivedAt == nil || !se.CleanupPending || se.Status != "done" || se.WaitingFor != "" {
		t.Errorf("row: archived %v pending %v status %q waiting for %q", se.ArchivedAt, se.CleanupPending, se.Status,
			se.WaitingFor)
	}
	if got := questionLog(t, r, id); !slices.Equal(got, log) {
		t.Errorf("the archive wrote to the log:\n got %v\nwant %v", got, log)
	}
	if u := hostUnit(t, r, id); u == flowdproto.UnitActive {
		t.Error("the archive started a host")
	}
}

// A message of another session to a session whose question an idle stop left open starts its host and is queued
// there: the question stays open and the row still waits for it. The owner's answer then runs its turn, and the
// message runs behind it.
func TestReplyQuestion_anotherSessionsMessageWaitsBehindTheQuestion(t *testing.T) {
	r, clock, _, id := questionRig(t)
	idleStopPlan(t, r, clock, id)
	res, err := r.svc.Command(t.Context(), id, "x1", event.CmdMessageSend, event.MessageSend{MessageID: "x1",
		Text: "from a peer", Origin: event.MessageOriginPeerSession, FromSession: "other"})
	if err != nil || !res.Queued {
		t.Fatalf("the peer's message: queued %v, %v", res.Queued, err)
	}
	mirrored(t, r, id)
	if log := questionLog(t, r, id); count(log, "message.queued") != 1 || count(log, "turn.started") != 1 ||
		slices.ContainsFunc(log, func(s string) bool { return strings.HasPrefix(s, "question.resolved") }) {
		t.Fatalf("log after the peer's message: %v", log)
	}
	if se := row(t, r, id); se.Status != "question" || se.WaitingFor != "Which one?" || se.TurnStartedAt != nil {
		t.Errorf("row after the peer's message: %q %q %v", se.Status, se.WaitingFor, se.TurnStartedAt)
	}
	ran, err := r.svc.ReplyQuestion(t.Context(), id, "q1", event.QuestionReply{RequestID: "q1",
		Answers: []event.Answer{{QuestionID: "q0", OptionIds: []string{"o1"}}}})
	if err != nil || !ran {
		t.Fatalf("reply: ran %v, %v", ran, err)
	}
	waittest.For(t, "the peer's message to have run", func() bool {
		return count(questionLog(t, r, id), "turn.ended:completed") == 2
	})
	log := questionLog(t, r, id)
	answered, reply, peer := slices.Index(log, "question.resolved:answered"),
		slices.Index(log, "message.user:question_reply"), slices.Index(log, "message.user:peer_session")
	if answered < 0 || reply < answered || peer < reply || count(log, "question.resolved:expired") != 0 {
		t.Errorf("log: %v", log)
	}
}

// A sandbox stop leaves a session that waits on a question waiting: its row keeps status and text, where any other
// open turn is cut off as failed.
func TestTurnCutOff_keepsTheQuestion(t *testing.T) {
	r, _, _, id := questionRig(t)
	before := row(t, r, id)
	r.svc.turnCutOff(t.Context(), before)
	if se := row(t, r, id); se.Status != "question" || se.WaitingFor != before.WaitingFor || se.TurnStartedAt == nil {
		t.Errorf("row after the cut-off: %q %q %v", se.Status, se.WaitingFor, se.TurnStartedAt)
	}
}

// The line behind the owner's answer to a question (message.user, origin question_reply) is Flow's: it is neither
// the session's task nor the owner writing.
func TestMirror_questionReplyMessage(t *testing.T) {
	r, se, _ := noteRig(t)
	msg := func(seq int64, id, text string, origin event.MessageOrigin) event.Event {
		return ev(t, seq, 0, event.KindMessageUser, event.UserMessage{MessageID: id, Text: text, Origin: origin})
	}
	r.svc.mirror(t.Context(), scripted{API: r.sb.api, evs: []event.Event{
		msg(1, "reply-q1", "The owner declined to answer your question. Go on with your best judgement.",
			event.MessageOriginQuestionReply), turnStarted(t, 2)}}, se,
		map[string]bool{}, map[string]toolInfo{})
	if got := row(t, r, "s1"); got.TurnPrompt != "" || got.OwnerWrote || got.TurnStartedAt == nil {
		t.Errorf("row: prompt %q owner wrote %v turn %v", got.TurnPrompt, got.OwnerWrote, got.TurnStartedAt)
	}
}
