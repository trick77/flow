package opencode_test

import (
	"slices"
	"testing"
	"time"

	"github.com/trick77/flow/internal/event"
)

// earlierQuestion is the log of a session whose turn asked the question per_question and got no answer: ended, the
// host stopped idle with it; not ended, the host died.
func earlierQuestion(t *testing.T, ended bool) []event.Event {
	t.Helper()
	ev := func(kind event.EventKind, turn string, payload any) event.Event {
		e, err := event.New(sid, kind, time.Now(), payload)
		if err != nil {
			t.Fatal(err)
		}
		e.Turn = turn
		return e
	}
	evs := []event.Event{
		ev(event.KindSessionStarted, "", event.SessionStarted{Provider: event.ProviderOpencode, Model: model,
			Mode: event.PermissionModeAuto, Cwd: "/"}),
		ev(event.KindMessageUser, "t-1", event.UserMessage{MessageID: "m0", Text: "ask it",
			Origin: event.MessageOriginUser}),
		ev(event.KindTurnStarted, "t-1", event.TurnStarted{MessageID: "m0", Provider: event.ProviderOpencode}),
		ev(event.KindSessionStatus, "", event.SessionStatusChanged{Status: event.SessionStatusWorking}),
		ev(event.KindQuestionAsked, "t-1", event.QuestionAsked{RequestID: "per_question", Questions: []event.Question{{
			ID: "q0", Text: "Which one?", Options: []event.QuestionOption{{ID: "o1", Label: "Option A"},
				{ID: "o2", Label: "Option B"}}}}}),
		ev(event.KindSessionStatus, "", event.SessionStatusChanged{Status: event.SessionStatusQuestion}),
	}
	if ended {
		evs = append(evs, ev(event.KindTurnEnded, "t-1", event.TurnEnded{Outcome: event.TurnOutcomeInterrupted}))
	}
	return evs
}

// questionFormPrompt is a question form the server still holds for the session, as the pending list's element (the
// shape of a form.created frame's data.form).
func questionFormPrompt(session string) map[string]any {
	return map[string]any{
		"id": "frm_question", "sessionID": session, "title": "Questions",
		"metadata": map[string]any{"kind": "question", "tool": map[string]any{"messageID": "msg_1", "id": "call_q"}},
		"fields": []map[string]any{{"key": "q0", "title": "Which one?", "type": "string", "custom": true,
			"options": []map[string]any{{"value": "o1", "label": "Option A"}, {"value": "o2", "label": "Option B"}}}},
	}
}

func answerLate(t *testing.T, r *rig) {
	t.Helper()
	if _, err := r.h.Command(command(t, "reply-per_question", event.CmdQuestionReply, event.QuestionReply{
		RequestID: "per_question", Answers: []event.Answer{{QuestionID: "q0", OptionIds: []string{"o2"}}}})); err != nil {
		t.Fatal(err)
	}
}

// oneQuestionAnswered checks that the log holds the earlier question alone, answered into the reply's turn.
func oneQuestionAnswered(t *testing.T, r *rig) {
	t.Helper()
	evs := r.events()
	var res event.QuestionResolved
	turnEvent(t, evs, event.KindQuestionResolved, &res)
	if n, m := count(evs, event.KindQuestionAsked), count(evs, event.KindQuestionResolved); n != 1 || m != 1 ||
		res.Outcome != event.QuestionOutcomeAnswered {
		t.Errorf("%d question.asked, %d question.resolved, the last %+v", n, m, res)
	}
}

// The owner answers a question after the idle stop ended its turn: the next host's adapter is started and gets Flow's
// message with the answer as its prompt. The form the stop's interrupt ended is gone: nothing is answered or taken.
func TestLateQuestion_answeredAfterAStop(t *testing.T) {
	t.Parallel()
	f := newFake(t)
	r := newRig(t, opts{serve: f, mcpCommand: flowdMCP, earlier: earlierQuestion(t, true)})
	answerLate(t, r)
	waitFor(t, "the prompt", func() bool { return f.promptCount() >= 1 })
	f.mu.Lock()
	text := f.prompts[0].text
	f.mu.Unlock()
	if text != "The owner answered your question.\nWhich one?: Option B" {
		t.Errorf("prompt %q", text)
	}
	if a := f.formAnswers(); len(a) != 0 {
		t.Errorf("form answers %v, want none: the stop ended the question's call", a)
	}
	r.waitKind(event.KindTurnStarted, 2)
	oneQuestionAnswered(t, r)
}

// The host died with the question open and the server still holds its form: a question a stop left open outlives the
// host, and its card is in the owner's timeline already. This host life has posted nothing when the reconnect takes
// the run up, so the form may be the earlier host's: it is taken away unseen, and no card is created under its id
// again (the agent hears the answer from the question_reply turn, as TestLateQuestion_answeredAfterAStop shows).
func TestLateQuestion_formOfAnEarlierHostIsRefused(t *testing.T) {
	t.Parallel()
	f := newFake(t)
	f.messageList = readMessages(t, backgroundShellMessages)[1:]
	f.active = true
	f.pendingForms = []map[string]any{questionFormPrompt(f.sid)}
	r := newRig(t, opts{serve: f, mcpCommand: flowdMCP, earlier: earlierQuestion(t, false)})
	waitFor(t, "the connect", func() bool { return f.connectedCount() >= 1 })
	f.closeStreams()
	waitFor(t, "the old form's withdrawal", func() bool {
		return slices.Contains(f.requests(), "form withdraw")
	})
	if a := f.formAnswers(); len(a) != 0 {
		t.Errorf("form answers %v, want none: the form is withdrawn, not answered", a)
	}
	if n := count(r.events(), event.KindQuestionAsked); n != 1 {
		t.Errorf("%d question.asked, want the earlier one alone: no card under the same id again", n)
	}
}

// A question the agent asks in a run this life took up is shown to the owner; the pending list a reconnect reads
// must not take that form away again.
func TestLateQuestion_formShownHereSurvivesAReconnect(t *testing.T) {
	t.Parallel()
	f := newFake(t)
	f.messageList = readMessages(t, backgroundShellMessages)[1:]
	f.active = true
	r := newRig(t, opts{serve: f, mcpCommand: flowdMCP})
	waitFor(t, "the connect", func() bool { return f.connectedCount() >= 1 })
	f.closeStreams()
	waitFor(t, "the run to be taken up", func() bool {
		return count(r.events(), event.KindTurnStarted) >= 1
	})
	// The agent asks its question in that run: the owner sees the card.
	f.push(jsonFrame("form.created", map[string]any{"form": questionFormPrompt(f.sid)}))
	waitFor(t, "the question asked", func() bool { return count(r.events(), event.KindQuestionAsked) == 1 })
	// The server still holds the form, and the reconnect reads the pending list.
	f.mu.Lock()
	f.pendingForms = []map[string]any{questionFormPrompt(f.sid)}
	f.mu.Unlock()
	f.closeStreams()
	waitFor(t, "the lists read again", func() bool { return len(f.pendingAskedSessions()) >= 2 })
	if slices.Contains(f.requests(), "form withdraw") {
		t.Error("the form the owner sees was taken away")
	}
	if n := count(r.events(), event.KindQuestionAsked); n != 1 {
		t.Errorf("%d question.asked, want the one card", n)
	}
}
