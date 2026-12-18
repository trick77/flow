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

// planScript proposes plan pl1 for the message "plan" and echoes any other.
func planScript(text string) []event.EventDraft {
	if text != "plan" {
		return flowdfake.Echo(text)
	}
	b, _ := json.Marshal(event.PlanProposed{RequestID: "pl1", Plan: "# Move the API\n\n1. step"})
	return []event.EventDraft{{Kind: event.KindPlanProposed, Data: b}}
}

// waitingOnPlan is a rig whose session's turn waits on plan pl1, the row mirrored that far.
func waitingOnPlan(t *testing.T) *rig {
	t.Helper()
	r := newRig(t)
	r.fake.Script = planScript
	if err := r.api.Sessions.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	if c := r.post(t, "/s/"+r.id+"/messages", `{"clientId":"m1","text":"plan"}`); c != http.StatusAccepted {
		t.Fatalf("message: %d", c)
	}
	r.rowStatus(t, "plan")
	return r
}

// rowStatus waits for the session's row to have the status, mirrored up to the log's end.
func (r *rig) rowStatus(t *testing.T, status string) {
	t.Helper()
	waittest.For(t, "the row at status "+status, func() bool {
		st, err := r.fake.Session(t.Context(), r.id)
		if err != nil {
			t.Fatal(err)
		}
		se, err := r.api.Sessions.Store.Get(t.Context(), r.id)
		if err != nil {
			t.Fatal(err)
		}
		return se.Status == status && se.LastSeq >= st.LastSeq
	})
}

// stopHostAndSandbox stops the session's host as an idle stop does (a plain stop), waits for the row to show the
// turn ended, then stops the sandbox.
func (r *rig) stopHostAndSandbox(t *testing.T) {
	t.Helper()
	if err := r.fake.StopSession(t.Context(), r.id, false); err != nil {
		t.Fatal(err)
	}
	waittest.For(t, "the row's turn to end", func() bool {
		se, err := r.api.Sessions.Store.Get(t.Context(), r.id)
		if err != nil {
			t.Fatal(err)
		}
		return se.TurnStartedAt == nil
	})
	r.sb.set(true)
}

// hostLog reads the fake host's log as "kind" or "kind:detail" (a plan's decision and feedback, a resume's reason,
// a message's origin and text).
func (r *rig) hostLog(t *testing.T) []string {
	t.Helper()
	var out []string
	for e, err := range r.fake.Fake.Events(waittest.Context(t), r.id, 0) {
		if err != nil {
			t.Fatal(err)
		}
		if e.Kind == event.KindStreamCaughtUp {
			return out
		}
		p, err := e.Payload()
		if err != nil {
			t.Fatal(err)
		}
		s := string(e.Kind)
		switch p := p.(type) {
		case *event.PlanResolved:
			s += ":" + strings.TrimSpace(string(p.Decision)+" "+p.Feedback)
		case *event.QuestionResolved:
			s += ":" + string(p.Outcome)
		case *event.SessionResumed:
			s += ":" + string(p.Reason)
		case *event.UserMessage:
			s += ":" + string(p.Origin) + " " + p.Text
		}
		out = append(out, s)
	}
	t.Fatal("log: stream ended before stream.caught_up")
	return nil
}

func (r *rig) hostState(t *testing.T) flowdproto.SessionState {
	t.Helper()
	st, err := r.fake.Session(t.Context(), r.id)
	if err != nil {
		t.Fatal(err)
	}
	return st
}

// The answer to a plan reaches a session that waits for it with neither host nor sandbox running: both start, held
// (session.resumed command), the host resolves the plan and the agent goes on in a turn of its own; the host is left
// running for it.
func TestReplyPlan_startsAStoppedSession(t *testing.T) {
	for name, c := range map[string]struct{ body, resolved, message string }{
		"approve": {`{"decision":"approved","mode":"auto"}`, "plan.resolved:approved",
			"message.user:plan_reply " + flowdfake.PlanReplyText},
		"reject": {`{"decision":"rejected","feedback":"smaller steps"}`, "plan.resolved:rejected smaller steps",
			"message.user:plan_reply smaller steps"},
	} {
		t.Run(name, func(t *testing.T) {
			r := waitingOnPlan(t)
			r.stopHostAndSandbox(t)
			se, err := r.api.Sessions.Store.Get(t.Context(), r.id)
			if err != nil || se.Status != "plan" || se.WaitingFor != "Move the API" {
				t.Fatalf("row after the stop: %q %q, %v", se.Status, se.WaitingFor, err)
			}
			before, ensures := len(r.hostLog(t)), r.sb.count()
			if code, body := r.do(t, "POST", "/s/"+r.id+"/plans/pl1", c.body); code != http.StatusNoContent {
				t.Fatalf("reply: %d %s", code, body)
			}
			if got := r.sb.count(); got != ensures+1 {
				t.Errorf("%d bring-ups for the reply, want 1", got-ensures)
			}
			if cmd := r.fake.last(); cmd.Kind != event.CmdPlanReply || cmd.ID != "reply-pl1" {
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
			if code, body := r.do(t, "POST", "/s/"+r.id+"/plans/pl1", c.body); code != http.StatusNoContent {
				t.Errorf("second reply: %d %s", code, body)
			}
			if n := len(r.hostLog(t)); n != before+len(got) {
				t.Errorf("the second reply wrote %d events", n-before-len(got))
			}
		})
	}
}

// A session that does not wait for a plan answer starts nothing for a plan reply: in a stopped sandbox it is
// request_not_pending, no bring-up, no command.
func TestReplyPlan_staleStartsNothing(t *testing.T) {
	r := newRig(t)
	if err := r.fake.StopSession(t.Context(), r.id, false); err != nil {
		t.Fatal(err)
	}
	ensures := r.sb.set(true)
	code, body := r.do(t, "POST", "/s/"+r.id+"/plans/pl1", `{"decision":"approved"}`)
	if code != http.StatusConflict || !strings.Contains(string(body), "request_not_pending") {
		t.Errorf("stale reply: %d %s", code, body)
	}
	if r.sb.count() != ensures {
		t.Error("the stale reply started the sandbox")
	}
	if cmd := r.fake.last(); cmd.Kind == event.CmdPlanReply {
		t.Error("the stale reply reached flowd")
	}
	if st := r.hostState(t); st.Unit == flowdproto.UnitActive {
		t.Error("the stale reply started the host")
	}
}

// In a warm sandbox a stale plan reply (the session does not wait for one, its host is down) starts the host only
// held and stops it again: request_not_pending, nothing left running.
func TestReplyPlan_staleInAWarmSandbox(t *testing.T) {
	r := newRig(t)
	if err := r.fake.StopSession(t.Context(), r.id, false); err != nil {
		t.Fatal(err)
	}
	code, body := r.do(t, "POST", "/s/"+r.id+"/plans/pl1", `{"decision":"approved"}`)
	if code != http.StatusConflict || !strings.Contains(string(body), "request_not_pending") {
		t.Errorf("stale reply: %d %s", code, body)
	}
	if st := r.hostState(t); st.Unit == flowdproto.UnitActive {
		t.Error("the host started for a stale reply still runs")
	}
}
