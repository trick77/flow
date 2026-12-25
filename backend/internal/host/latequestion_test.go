package host

import (
	"errors"
	"path/filepath"
	"slices"
	"strconv"
	"testing"

	"github.com/trick77/flow/internal/event"
	"github.com/trick77/flow/internal/hostproto"
)

// openQuestions are the questions of the request "q1" the tests leave open.
var openQuestions = []event.Question{
	{ID: "qa", Text: "Which one?", Options: []event.QuestionOption{
		{ID: "a1", Label: "Option A"}, {ID: "a2", Label: "Option B"}}},
	{ID: "qb", Text: "How far?", Options: []event.QuestionOption{
		{ID: "b1", Label: "All the way"}, {ID: "b2", Label: "Halfway"}}},
}

// questionOpen is a host whose turn m1 waits on the question "q1".
func questionOpen(t *testing.T, path string, sp Spec) (*rig, *fakeAdapter) {
	t.Helper()
	r, f := life(t, path, sp)
	openTurn(t, r, f)
	f.out <- draft(event.KindQuestionAsked, event.QuestionAsked{RequestID: "q1", Questions: openQuestions})
	r.waitStatusAfter(event.KindQuestionAsked, 1)
	return r, f
}

// stoppedWithQuestion is the log of a session whose host an idle stop ended while the question "q1" was open.
func stoppedWithQuestion(t *testing.T, sp Spec) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "events.jsonl")
	r, f := questionOpen(t, path, sp)
	shutdown(t, r, f, event.ShutdownReasonStop)
	return path
}

// questionReply is the owner's answer to the request "q1", under the command id.
func questionReply(t *testing.T, id string, answers []event.Answer, text string) event.Command {
	t.Helper()
	return cmd(t, id, event.CmdQuestionReply, event.QuestionReply{RequestID: "q1", Answers: answers, Text: text})
}

// answer is what the owner answered one question: the option they chose.
func answer(question, option string) event.Answer {
	return event.Answer{QuestionID: question, OptionIds: []string{option}}
}

// cutAfterQuestion is the log of a session whose host died right behind the owner's answer to the late question
// "q1": the question.resolved under the reply's command id is its last event.
func cutAfterQuestion(t *testing.T, sp Spec, res event.QuestionResolved) string {
	t.Helper()
	path := stoppedWithQuestion(t, sp)
	e := ev(t, event.KindQuestionResolved, "", res)
	e.Cmd = "reply-q1"
	writeLog(t, path, e)
	return path
}

// The owner answers a question whose turn has ended: question.resolved holds the answers under the reply's command
// id, and a turn of Flow's own message (origin question_reply) tells the agent every question with the chosen
// labels and the composer text. No mode change. The command applies once, in this host's life and the next.
func TestLateQuestion_answerStartsATurn(t *testing.T) {
	sp := planSpec("")
	path := stoppedWithQuestion(t, sp)
	f := newFake()
	r := startCfg(t, Config{Spec: sp, LogPath: path, Adapter: f, Secrets: [][]byte{[]byte(secretValue)}})
	if h := r.h.Hello(0); h.Status != event.SessionStatusQuestion || h.Busy {
		t.Fatalf("hello %+v, want question and no turn", h)
	}
	answers := []event.Answer{answer("qa", "a1"),
		{QuestionID: "qb", OptionIds: []string{"b2"}, Text: "and " + secretValue}}
	if dup, err := r.h.Command(questionReply(t, "reply-q1", answers, "more words")); dup || err != nil {
		t.Fatal(dup, err)
	}
	evs := r.waitStatusAfter(event.KindTurnStarted, 2)
	want := []event.EventKind{event.KindQuestionResolved, event.KindMessageUser, event.KindTurnStarted,
		event.KindSessionStatus}
	if got := since(evs, event.KindSessionResumed); !slices.Equal(got, want) {
		t.Fatalf("the reply logged %v, want %v", got, want)
	}
	for _, e := range evs[len(evs)-len(want) : len(evs)-1] {
		if e.Cmd != "reply-q1" {
			t.Errorf("%s under command %q", e.Kind, e.Cmd)
		}
	}
	res := payloads[event.QuestionResolved](t, evs, event.KindQuestionResolved)[0]
	if res.RequestID != "q1" || res.Outcome != event.QuestionOutcomeAnswered || len(res.Answers) != 2 ||
		res.Text != "more words" {
		t.Errorf("question.resolved %+v", res)
	}
	isMasked(t, last(t, evs, event.KindQuestionResolved), secretValue)
	text := "The owner answered your question.\nWhich one?: Option A\nHow far?: Halfway, and [redacted]\nmore words"
	u := userMessage(t, last(t, evs, event.KindMessageUser))
	if u.Origin != event.MessageOriginQuestionReply || u.Text != text || u.MessageID != "reply-q1" {
		t.Errorf("message.user %+v", u)
	}
	if started, turn := turnStartedOf(t, evs, 2); started.MessageID != u.MessageID || turn != "t-2" {
		t.Errorf("turn.started %+v in %s", started, turn)
	}
	if s := lastStatus(t, evs); s != event.SessionStatusWorking {
		t.Errorf("status %s, want working", s)
	}
	if st := r.h.AgentState(); st.Mode != event.PermissionModePlan {
		t.Errorf("agent mode %s, want plan: the answer changes no mode", st.Mode)
	}
	if m := sentMessage(t, f); m.Text != text || m.Origin != event.MessageOriginQuestionReply ||
		m.MessageID != u.MessageID {
		t.Errorf("the adapter got %+v", m)
	}
	nothingSent(t, r, f)

	// The owner's next message goes into this turn as into any turn of the owner's.
	steerOne(t, r, f, "s1")

	// A retry is a duplicate now and after a restart.
	if dup, err := r.h.Command(questionReply(t, "reply-q1", answers, "more words")); !dup || err != nil {
		t.Errorf("retry: duplicate %v, %v", dup, err)
	}
	r.stop()
	r3, _ := life(t, path, sp)
	if dup, err := r3.h.Command(questionReply(t, "reply-q1", answers, "more words")); !dup || err != nil {
		t.Errorf("retry in the next life: duplicate %v, %v", dup, err)
	}
	evs = r3.events()
	if n, _ := told(t, evs, event.MessageOriginQuestionReply); n != 1 ||
		count(evs, event.KindQuestionResolved) != 1 {
		t.Errorf("%d messages of the reply, %d question.resolved, want one each", n,
			count(evs, event.KindQuestionResolved))
	}
}

// The owner declines to answer a question whose turn has ended: the log says declined and never an answer the
// command happened to carry, and the turn tells the agent to go on with its best judgement.
func TestLateQuestion_declinedStartsATurn(t *testing.T) {
	sp := planSpec("")
	f := newFake()
	r := startCfg(t, Config{Spec: sp, LogPath: stoppedWithQuestion(t, sp), Adapter: f})
	command(t, r, cmd(t, "reply-q1", event.CmdQuestionReply, event.QuestionReply{RequestID: "q1",
		Answers: []event.Answer{answer("qa", "a1")}, Declined: true}))
	evs := r.waitStatusAfter(event.KindTurnStarted, 2)
	want := []event.EventKind{event.KindQuestionResolved, event.KindMessageUser, event.KindTurnStarted,
		event.KindSessionStatus}
	if got := since(evs, event.KindSessionResumed); !slices.Equal(got, want) {
		t.Fatalf("the reply logged %v, want %v", got, want)
	}
	res := payloads[event.QuestionResolved](t, evs, event.KindQuestionResolved)[0]
	if res.Outcome != event.QuestionOutcomeDeclined || len(res.Answers) != 0 || res.Text != "" {
		t.Errorf("question.resolved %+v", res)
	}
	const text = "The owner declined to answer your question. Go on with your best judgement."
	if u := userMessage(t, last(t, evs, event.KindMessageUser)); u.Origin != event.MessageOriginQuestionReply ||
		u.Text != text {
		t.Errorf("message.user %+v", u)
	}
	if m := sentMessage(t, f); m.Text != text || m.Origin != event.MessageOriginQuestionReply {
		t.Errorf("the adapter got %+v", m)
	}
	nothingSent(t, r, f)
}

// An archive closes a question an earlier stop left open.
func TestLateQuestion_archiveExpiresIt(t *testing.T) {
	expired := func(t *testing.T, r *rig) {
		t.Helper()
		evs := r.events()
		res := payloads[event.QuestionResolved](t, evs, event.KindQuestionResolved)
		if len(res) != 1 || res[0].RequestID != "q1" || res[0].Outcome != event.QuestionOutcomeExpired {
			t.Errorf("question.resolved %+v", res)
		}
		if s := lastStatus(t, evs); s != event.SessionStatusDone {
			t.Errorf("status %s, want done", s)
		}
	}
	t.Run("left open by a stop", func(t *testing.T) {
		r, f := life(t, stoppedWithQuestion(t, planSpec("")), planSpec(""))
		shutdown(t, r, f, event.ShutdownReasonArchive)
		expired(t, r)
	})
}

// The owner's stop of the running turn expires the question it asked in it: the host keeps running, and an answer
// would reach no one.
func TestLateQuestion_interruptExpiresIt(t *testing.T) {
	path := filepath.Join(t.TempDir(), "events.jsonl")
	r, f := questionOpen(t, path, planSpec(""))
	command(t, r, cmd(t, "stop", event.CmdTurnInterrupt, event.TurnInterrupt{}))
	endTurn(f, event.TurnOutcomeInterrupted) // the adapter reports the turn's end
	evs := r.waitStatusAfter(event.KindTurnEnded, 1)
	res := payloads[event.QuestionResolved](t, evs, event.KindQuestionResolved)
	if len(res) != 1 || res[0].RequestID != "q1" || res[0].Outcome != event.QuestionOutcomeExpired {
		t.Errorf("question.resolved %+v", res)
	}
	notPending(t, r, questionReply(t, "reply-q1", nil, ""))
	if s := lastStatus(t, evs); s != event.SessionStatusDone {
		t.Errorf("status %s, want done", s)
	}
	if n := count(r.events(), event.KindTurnStarted); n != 1 {
		t.Errorf("%d turn.started, want the first alone", n)
	}
}

// A host that died behind the answer's question.resolved left the agent untold, and the reply's command is seen: a
// retry could never tell it. The next host does, once, whatever it was started for, and a third life tells nothing
// again.
func TestLateQuestion_answerLoggedTurnOwed(t *testing.T) {
	for name, tc := range map[string]struct {
		res    event.QuestionResolved
		reason event.ResumeReason
		text   string
	}{
		"answered, started held": {event.QuestionResolved{RequestID: "q1", Outcome: event.QuestionOutcomeAnswered,
			Answers: []event.Answer{answer("qa", "a1")}, Text: "go on"}, event.ResumeReasonCommand,
			"The owner answered your question.\nWhich one?: Option A\ngo on"},
		"declined": {event.QuestionResolved{RequestID: "q1", Outcome: event.QuestionOutcomeDeclined}, "",
			"The owner declined to answer your question. Go on with your best judgement."},
	} {
		t.Run(name, func(t *testing.T) {
			sp := planSpec("")
			path := cutAfterQuestion(t, sp, tc.res)
			f := newFake()
			r := startCfg(t, Config{Spec: sp, LogPath: path, Adapter: f, ResumeReason: tc.reason})
			if m := sentMessage(t, f); m.Origin != event.MessageOriginQuestionReply || m.Text != tc.text ||
				m.MessageID != "reply-q1" {
				t.Fatalf("the adapter got %+v first", m)
			}
			evs := r.waitStatusAfter(event.KindTurnStarted, 2)
			want := []event.EventKind{event.KindMessageUser, event.KindTurnStarted, event.KindSessionStatus}
			if got := since(evs, event.KindSessionResumed); !slices.Equal(got, want) {
				t.Errorf("the start logged %v, want %v", got, want)
			}
			if e := last(t, evs, event.KindMessageUser); e.Cmd != "reply-q1" || e.Turn != "t-2" {
				t.Errorf("message.user under command %q in turn %q", e.Cmd, e.Turn)
			}
			if dup, err := r.h.Command(questionReply(t, "reply-q1", nil, "")); !dup || err != nil {
				t.Errorf("retry: duplicate %v, %v", dup, err)
			}
			nothingSent(t, r, f)
			endTurn(f, event.TurnOutcomeCompleted)
			r.waitStatusAfter(event.KindTurnEnded, 2)
			r.stop()
			r, f = life(t, path, sp)
			pumped(t, r, f)
			nothingSent(t, r, f)
			evs = r.events()
			if n, _ := told(t, evs, event.MessageOriginQuestionReply); n != 1 ||
				count(evs, event.KindTurnStarted) != 2 || count(evs, event.KindQuestionResolved) != 1 {
				t.Errorf("after a third life: %d messages of the reply, log %v", n, kinds(evs))
			}
		})
	}
}

// What is not the owner's does not cost the owner the question: a message of another session and a started session's
// report, sent to a session whose question waits with no turn open, are queued and start no turn. The owner's answer
// then runs its turn, and the queue drains behind it.
func TestLateQuestion_othersWaitBehindIt(t *testing.T) {
	for name, c := range map[string]func(t *testing.T) event.Command{
		"a peer's message":     func(t *testing.T) event.Command { return from(t, "x1", event.MessageOriginPeerSession) },
		"the parent's message": func(t *testing.T) event.Command { return from(t, "x1", event.MessageOriginParentSession) },
		"a report": func(t *testing.T) event.Command {
			return report(t, "x1", "c1", event.ReportOutcomeDone, "one", "a")
		},
	} {
		t.Run(name, func(t *testing.T) {
			sp := planSpec("")
			r, f := life(t, stoppedWithQuestion(t, sp), sp)
			command(t, r, c(t))
			if !r.h.Queued("x1") {
				t.Fatal("not queued")
			}
			pumped(t, r, f)
			nothingSent(t, r, f)
			evs := r.events()
			if n, q := count(evs, event.KindQuestionResolved), count(evs, event.KindMessageQueued); n != 0 || q != 1 {
				t.Fatalf("%d question.resolved, %d message.queued, want the question open and the message queued: %v",
					n, q, kinds(evs))
			}
			if h := r.h.Hello(0); h.Status != event.SessionStatusQuestion || h.Busy {
				t.Fatalf("hello %+v, want question and no turn", h)
			}
			// The question outlives another stop with the queue behind it.
			shutdown(t, r, f, event.ShutdownReasonStop)
			r, f = life(t, r.path, sp)
			pumped(t, r, f)
			command(t, r, questionReply(t, "reply-q1", []event.Answer{answer("qa", "a1")}, ""))
			if m := nextSend(t, f); m.Origin != event.MessageOriginQuestionReply {
				t.Fatalf("the adapter got %+v first", m)
			}
			endTurn(f, event.TurnOutcomeCompleted)
			if m := sentMessage(t, f); m.MessageID != "x1" {
				t.Errorf("the adapter got %+v next", m)
			}
			evs = r.waitKind(event.KindTurnStarted, 3)
			if res := payloads[event.QuestionResolved](t, evs, event.KindQuestionResolved); len(res) != 1 ||
				res[0].Outcome != event.QuestionOutcomeAnswered {
				t.Errorf("question.resolved %+v", res)
			}
		})
	}
}

// An answer naming a question or option the request does not have is refused and leaves the question open; a good
// answer still starts the turn.
func TestLateQuestion_unknownAnswerIsRefused(t *testing.T) {
	sp := planSpec("")
	r, f := life(t, stoppedWithQuestion(t, sp), sp)
	var ce *CommandError
	for i, answers := range [][]event.Answer{
		{{QuestionID: "q9", OptionIds: []string{"a1"}}},
		{{QuestionID: "qa", OptionIds: []string{"x7"}}},
	} {
		_, err := r.h.Command(questionReply(t, "bad"+strconv.Itoa(i), answers, ""))
		if !errors.As(err, &ce) || ce.Code != hostproto.CodeInvalid {
			t.Errorf("answers %+v: %v, want invalid", answers, err)
		}
	}
	evs := r.events()
	if n := count(evs, event.KindQuestionResolved); n != 0 || count(evs, event.KindTurnStarted) != 1 {
		t.Fatalf("a refused answer resolved the question: %v", kinds(evs))
	}
	if h := r.h.Hello(0); h.Status != event.SessionStatusQuestion {
		t.Errorf("status %s, want question", h.Status)
	}
	command(t, r, questionReply(t, "reply-q1", []event.Answer{answer("qa", "a1")}, ""))
	if m := nextSend(t, f); m.Origin != event.MessageOriginQuestionReply {
		t.Errorf("the adapter got %+v", m)
	}
}

// A host that died behind the expiry a starting turn wrote left the status at question with no question open: the
// next host says done, and the question's answer is not pending.
func TestLateQuestion_expiredWithNoStatusBehindIt(t *testing.T) {
	sp := planSpec("")
	path := stoppedWithQuestion(t, sp)
	writeLog(t, path, ev(t, event.KindQuestionResolved, "", event.QuestionResolved{RequestID: "q1",
		Outcome: event.QuestionOutcomeExpired}))
	r, _ := life(t, path, sp)
	if h := r.h.Hello(0); h.Status != event.SessionStatusDone || h.Busy ||
		lastStatus(t, r.events()) != event.SessionStatusDone {
		t.Errorf("hello %+v, want done and no turn", h)
	}
	notPending(t, r, questionReply(t, "reply-q1", nil, ""))
}
