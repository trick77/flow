package timeline

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/trick77/ship/kit/waittest"

	"github.com/trick77/flow/internal/event"
	"github.com/trick77/flow/internal/flowdproto"
	"github.com/trick77/flow/internal/flowdproto/flowdfake"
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

// waitingOnQuestion is a rig whose session's turn waits on question q1, the row mirrored that far.
func waitingOnQuestion(t *testing.T) *rig {
	t.Helper()
	r := newRig(t)
	r.fake.Script = questionScript
	if err := r.api.Sessions.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	if c := r.post(t, "/s/"+r.id+"/messages", `{"clientId":"m1","text":"ask"}`); c != http.StatusAccepted {
		t.Fatalf("message: %d", c)
	}
	r.rowStatus(t, "question")
	return r
}

// The answer to a question reaches a session that waits for it with neither host nor sandbox running: both start,
// held (session.resumed command), the host resolves the question and the agent goes on in a turn of its own, told
// what the owner chose or that they declined; the host is left running for it.
func TestReplyQuestion_startsAStoppedSession(t *testing.T) {
	for name, c := range map[string]struct{ body, resolved, message string }{
		"answer": {`{"answers":[{"questionId":"q0","optionIds":["o2"]}]}`, "question.resolved:answered",
			"message.user:question_reply The owner answered your question.\nWhich one?: Option B"},
		"decline": {`{"declined":true}`, "question.resolved:declined",
			"message.user:question_reply The owner declined to answer your question. Go on with your best judgement."},
	} {
		t.Run(name, func(t *testing.T) {
			r := waitingOnQuestion(t)
			r.stopHostAndSandbox(t)
			se, err := r.api.Sessions.Store.Get(t.Context(), r.id)
			if err != nil || se.Status != "question" || se.WaitingFor != "Which one?" {
				t.Fatalf("row after the stop: %q %q, %v", se.Status, se.WaitingFor, err)
			}
			before, ensures := len(r.hostLog(t)), r.sb.count()
			if code, body := r.do(t, "POST", "/s/"+r.id+"/questions/q1", c.body); code != http.StatusNoContent {
				t.Fatalf("reply: %d %s", code, body)
			}
			if got := r.sb.count(); got != ensures+1 {
				t.Errorf("%d bring-ups for the reply, want 1", got-ensures)
			}
			if cmd := r.fake.last(); cmd.Kind != event.CmdQuestionReply || cmd.ID != "reply-q1" {
				t.Errorf("sent %s %s", cmd.Kind, cmd.ID)
			}
			waittest.For(t, "the turn the reply started to end", func() bool {
				return r.hostState(t).Status == event.SessionStatusDone
			})
			got := r.hostLog(t)[before:]
			if len(got) < 4 || got[0] != "session.resumed:command" || got[1] != c.resolved || got[2] != c.message ||
				got[3] != "turn.started" {
				t.Errorf("log after the reply: %v", got)
			}
			if st := r.hostState(t); st.Unit != flowdproto.UnitActive {
				t.Errorf("host after the reply: %s", st.Unit)
			}
			// One reply per request: a second click changes nothing.
			if code, body := r.do(t, "POST", "/s/"+r.id+"/questions/q1", c.body); code != http.StatusNoContent {
				t.Errorf("second reply: %d %s", code, body)
			}
			if n := len(r.hostLog(t)); n != before+len(got) {
				t.Errorf("the second reply wrote %d events", n-before-len(got))
			}
		})
	}
}

// A session that does not wait for a question answer starts nothing for a question reply: in a stopped sandbox it is
// request_not_pending, no bring-up, no command.
func TestReplyQuestion_staleStartsNothing(t *testing.T) {
	r := newRig(t)
	if err := r.fake.StopSession(t.Context(), r.id, false); err != nil {
		t.Fatal(err)
	}
	ensures := r.sb.set(true)
	code, body := r.do(t, "POST", "/s/"+r.id+"/questions/q1", `{"declined":true}`)
	if code != http.StatusConflict || !strings.Contains(string(body), "request_not_pending") {
		t.Errorf("stale reply: %d %s", code, body)
	}
	if r.sb.count() != ensures {
		t.Error("the stale reply started the sandbox")
	}
	if cmd := r.fake.last(); cmd.Kind == event.CmdQuestionReply {
		t.Error("the stale reply reached flowd")
	}
	if st := r.hostState(t); st.Unit == flowdproto.UnitActive {
		t.Error("the stale reply started the host")
	}
}

// In a warm sandbox a stale question reply (the session does not wait for one, its host is down) starts the host only
// held and stops it again: request_not_pending, nothing left running.
func TestReplyQuestion_staleInAWarmSandbox(t *testing.T) {
	r := newRig(t)
	if err := r.fake.StopSession(t.Context(), r.id, false); err != nil {
		t.Fatal(err)
	}
	code, body := r.do(t, "POST", "/s/"+r.id+"/questions/q1", `{"declined":true}`)
	if code != http.StatusConflict || !strings.Contains(string(body), "request_not_pending") {
		t.Errorf("stale reply: %d %s", code, body)
	}
	if st := r.hostState(t); st.Unit == flowdproto.UnitActive {
		t.Error("the host started for a stale reply still runs")
	}
}
