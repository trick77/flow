package sessions

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/trick77/flow/internal/apitypes"
	"github.com/trick77/flow/internal/event"
	"github.com/trick77/flow/internal/flowdproto"
	"github.com/trick77/flow/internal/flowdproto/flowdfake"
	"github.com/trick77/flow/internal/sandboxes"
)

// peerRig is a childRig with a second session the owner made, "target". A message starting with "hold" is answered
// "heard <message>" and keeps its turn open until release.
func peerRig(t *testing.T) (r *rig, par, target string) {
	t.Helper()
	r, par = childRig(t, parentAuto, shortReports)
	r.sb.api.Script = func(text string) []event.EventDraft {
		if !strings.HasPrefix(text, "hold") {
			return flowdfake.Echo(text)
		}
		return []event.EventDraft{
			draft(t, event.KindAssistantText, event.AssistantText{BlockID: "b1", Text: "heard " + text}),
			draft(t, event.KindQuestionAsked, event.QuestionAsked{RequestID: "q-" + text,
				Questions: []event.Question{{ID: "x", Text: "go on?", Options: []event.QuestionOption{}}}}),
		}
	}
	return r, par, peerSession(t, r, "target")
}

// peerSession is another session the owner made.
func peerSession(t *testing.T, r *rig, title string) string {
	t.Helper()
	w := create(t, r, strings.Replace(parentAuto, `"title":"parent"`, `"title":"`+title+`"`, 1))
	var s apitypes.Session
	if err := json.Unmarshal(w.Body.Bytes(), &s); err != nil || s.Summary.ID == "" {
		t.Fatalf("create: %d %s", w.Code, w.Body)
	}
	return s.Summary.ID
}

// ownerTurn opens a turn the owner's message starts, held open, and waits until the row shows it.
func ownerTurn(t *testing.T, r *rig, id, text string) {
	t.Helper()
	if _, err := r.svc.Command(t.Context(), id, "owner-"+id+text, event.CmdMessageSend, event.MessageSend{
		MessageID: "owner-" + id + text, Text: text, Origin: event.MessageOriginUser}); err != nil {
		t.Fatal(err)
	}
	waitRow(t, r, id, func(se Session) bool {
		return se.TurnOrigin == "user" && se.TurnStartedAt != nil && se.Status == "question"
	})
}

// release ends the held turn of the message text.
func release(t *testing.T, r *rig, id, text string) {
	t.Helper()
	if _, err := r.svc.Command(t.Context(), id, "release-"+id+text, event.CmdQuestionReply,
		event.QuestionReply{RequestID: "q-" + text, Text: "yes"}); err != nil {
		t.Fatal(err)
	}
}

// rowTurn shows an open turn of that origin on the row alone.
func rowTurn(t *testing.T, r *rig, id, origin string) {
	t.Helper()
	if err := r.svc.Store.ApplyMirror(t.Context(), id, Mirror{TurnStarted: true, TurnOrigin: origin,
		SetTurnOrigin: true}); err != nil {
		t.Fatal(err)
	}
}

// requestState is a request's state, "" for none.
func requestState(t *testing.T, r *rig, id string) string {
	t.Helper()
	var state string
	_ = r.svc.Store.(SQL).DB.QueryRowContext(t.Context(), `SELECT state FROM session_requests WHERE id = ?`, id).Scan(&state)
	return state
}

func waitState(t *testing.T, r *rig, id, state string) {
	t.Helper()
	eventually(t, "request "+id+" never "+state, func() bool { return requestState(t, r, id) == state })
}

func sendTo(t *testing.T, r *rig, reqID, from, to, text string) flowdproto.ControlReply {
	t.Helper()
	return ask(t, r, reqID, from, flowdproto.ControlChildSend, flowdproto.ChildSend{Session: to, Text: text})
}

// sentPeer sends a message to a session the caller did not start and returns what the caller is told.
func sentPeer(t *testing.T, r *rig, reqID, from, to, text string) flowdproto.ChildSent {
	t.Helper()
	rep := sendTo(t, r, reqID, from, to, text)
	var out flowdproto.ChildSent
	if rep.Error != "" || json.Unmarshal(rep.Data, &out) != nil || !out.Peer {
		t.Fatalf("send: %s %s", rep.Error, rep.Data)
	}
	return out
}

// messagesIn are the messages of a log with that id.
func messagesIn(t *testing.T, r *rig, session, id string) []event.UserMessage {
	t.Helper()
	var out []event.UserMessage
	for _, e := range logOf(t, r, session) {
		var um event.UserMessage
		if e.Kind == event.KindMessageUser && json.Unmarshal(e.Data, &um) == nil && um.MessageID == id {
			out = append(out, um)
		}
	}
	return out
}

// A message to a session the caller did not start waits behind its turn, starts one of its own, and that turn's text
// comes back to the sender once, as a report marked peer.
func TestPeerSend(t *testing.T) {
	r, par, target := peerRig(t)
	ownerTurn(t, r, par, "hold")
	ownerTurn(t, r, target, "hold first")
	if got := sentPeer(t, r, "req-1", par, target, "hold peer"); !got.WaitsForOwner {
		t.Errorf("answer %+v", got)
	}
	if st := requestState(t, r, "req-1"); st != "sent" {
		t.Errorf("state %q behind a running turn", st)
	}
	release(t, r, target, "hold first")
	waitState(t, r, "req-1", "started")
	ms := messagesIn(t, r, target, "req-1")
	if len(ms) != 1 || ms[0].Origin != event.MessageOriginPeerSession || ms[0].FromSession != par ||
		ms[0].Text != "hold peer" {
		t.Errorf("messages %+v", ms)
	}
	waitRow(t, r, target, func(se Session) bool { return se.TurnOrigin == "peer_session" })
	release(t, r, target, "hold peer")
	waitState(t, r, "req-1", "answered")
	goReports(t, r.svc)
	waitState(t, r, "req-1", "delivered")
	release(t, r, par, "hold")
	got := waitReports(t, r, par, 1)
	if len(got) != 1 || !got[0].Peer || got[0].Session != target || got[0].Title != "target" ||
		got[0].Outcome != event.ReportOutcomeDone || got[0].Summary != "heard hold peer" {
		t.Errorf("reports %+v", got)
	}
	waitRow(t, r, par, func(se Session) bool { return se.Status == "done" && se.TurnOrigin == "" })
}

// Only a turn the owner's own message started sends to a session the caller did not start.
func TestPeerSend_turnOrigin(t *testing.T) {
	r, par, target := peerRig(t)
	refused(t, sendTo(t, r, "none", par, target, "x"), apitypes.ErrorCodeForbidden)
	for _, origin := range []string{"parent_session", "peer_session", "child_report", "provider", ""} {
		rowTurn(t, r, par, origin)
		rep := sendTo(t, r, "o-"+origin, par, target, "x")
		refused(t, rep, apitypes.ErrorCodeForbidden)
		if !strings.Contains(string(rep.Data), "tell the owner instead") {
			t.Errorf("%q: %s", origin, rep.Data)
		}
	}
	if err := r.svc.Store.ApplyMirror(t.Context(), par, Mirror{TurnEnded: true}); err != nil {
		t.Fatal(err)
	}
	// The owner's message is mirrored, its turn not yet.
	if err := r.svc.Store.ApplyMirror(t.Context(), par, Mirror{TurnOrigin: "user", SetTurnOrigin: true}); err != nil {
		t.Fatal(err)
	}
	refused(t, sendTo(t, r, "early", par, target, "x"), apitypes.ErrorCodeForbidden)
	rowTurn(t, r, par, "user")
	sentPeer(t, r, "ok", par, target, "x")
	if n, err := r.svc.Store.RequestsSince(t.Context(), par, time.Time{}); err != nil || n != 1 {
		t.Errorf("%d requests, %v", n, err)
	}
}

func TestPeerSend_target(t *testing.T) {
	r, par, target := peerRig(t)
	rowTurn(t, r, par, "user")
	other := target
	for _, se := range []Session{
		{ID: "gone", Mode: "auto"},
		{ID: "worker", Mode: "auto", ParentID: &other, WorksIn: &other},
		{ID: "broad", Mode: "full_access"},
	} {
		se.ProjectID, se.Name, se.Provider, se.Model = "p1", se.ID, "claude", "m"
		if err := r.svc.Store.Create(t.Context(), se, nil); err != nil {
			t.Fatal(err)
		}
	}
	if err := r.svc.Store.Archive(t.Context(), "gone", false); err != nil {
		t.Fatal(err)
	}
	for id, code := range map[string]apitypes.ErrorCode{
		par:      apitypes.ErrorCodeInvalidRequest,
		"gone":   apitypes.ErrorCodeSessionArchived,
		"worker": apitypes.ErrorCodeForbidden,
		"broad":  apitypes.ErrorCodeForbidden,
		"nope":   apitypes.ErrorCodeNotFound,
	} {
		refused(t, sendTo(t, r, "t-"+id, par, id, "x"), code)
	}
	refused(t, sendTo(t, r, "blank", par, target, " "), apitypes.ErrorCodeInvalidRequest)
	if n, err := r.svc.Store.RequestsSince(t.Context(), par, time.Time{}); err != nil || n != 0 {
		t.Errorf("%d requests, %v", n, err)
	}
}

// At most MaxPeerMessages per turn; a request flowd sends again counts once and sends once; the next turn starts anew.
func TestPeerSend_limit(t *testing.T) {
	r, par, target := peerRig(t)
	rowTurn(t, r, par, "user")
	for i := range 5 {
		sentPeer(t, r, fmt.Sprintf("m%d", i), par, target, "x")
		raw, _ := json.Marshal(flowdproto.ChildSend{Session: target, Text: "x"})
		again, _ := r.svc.decide(t.Context(), flowdproto.ControlRequest{ID: fmt.Sprintf("m%d", i), Session: par,
			Kind: flowdproto.ControlChildSend, Data: raw})
		if again.Error != "" {
			t.Errorf("m%d again: %s %s", i, again.Error, again.Data)
		}
	}
	rep := sendTo(t, r, "m5", par, target, "x")
	refused(t, rep, apitypes.ErrorCodeInvalidRequest)
	if !strings.Contains(string(rep.Data), "at most 5 messages") || requestState(t, r, "m5") != "" {
		t.Errorf("sixth: %s, state %q", rep.Data, requestState(t, r, "m5"))
	}
	for i := range 6 {
		if n := len(messagesIn(t, r, target, fmt.Sprintf("m%d", i))); n != min(1, 5-i) {
			t.Errorf("m%d: %d messages", i, n)
		}
	}
	if err := r.svc.Store.ApplyMirror(t.Context(), par, Mirror{At: time.Now().Add(time.Minute), TurnStarted: true}); err != nil {
		t.Fatal(err)
	}
	sentPeer(t, r, "m6", par, target, "x")
}

// A send that fails leaves no request behind.
func TestPeerSend_fails(t *testing.T) {
	r, par := reportRows(t, "c1")
	if err := r.svc.Store.Create(t.Context(), Session{ID: "target", ProjectID: "p1", Name: "target", Provider: "claude",
		Model: "m", Mode: "auto"}, nil); err != nil {
		t.Fatal(err)
	}
	rowTurn(t, r, par, "user")
	caller := row(t, r, par)
	r.svc.Sandboxes = &fakeSandboxesAPI{api: &failingCommand{Fake: r.sb.api}}
	if _, err := r.svc.childSend(t.Context(), "req-1", caller, flowdproto.ChildSend{Session: "target", Text: "x"}); err == nil {
		t.Error("no error")
	}
	if st := requestState(t, r, "req-1"); st != "" {
		t.Errorf("state %q", st)
	}
}

// A started session sends in a turn the owner started, its own parent included.
func TestPeerSend_startedSession(t *testing.T) {
	r, par, target := peerRig(t)
	child := startChild(t, r, "c1", par, flowdproto.ChildCreate{Title: "t", Prompt: "p"})
	waitRow(t, r, child.ID, func(se Session) bool { return se.Status == "done" })
	refused(t, sendTo(t, r, "early", child.ID, par, "x"), apitypes.ErrorCodeForbidden)
	ownerTurn(t, r, child.ID, "hold")
	for i, to := range []string{par, target} {
		id := fmt.Sprintf("s%d", i)
		sentPeer(t, r, id, child.ID, to, "x")
		if ms := messagesIn(t, r, to, id); len(ms) != 1 || ms[0].Origin != event.MessageOriginPeerSession {
			t.Errorf("messages %+v", ms)
		}
	}
}

// Two messages queued at one session are answered by a turn each; each sender gets its own.
func TestPeerReply_two(t *testing.T) {
	r, par, target := peerRig(t)
	second := peerSession(t, r, "second")
	ownerTurn(t, r, target, "hold")
	rowTurn(t, r, par, "user")
	rowTurn(t, r, second, "user")
	sentPeer(t, r, "a", par, target, "from par")
	sentPeer(t, r, "b", second, target, "from second")
	release(t, r, target, "hold")
	goReports(t, r.svc)
	for id, want := range map[string]string{par: "You said: from par", second: "You said: from second"} {
		if got := waitReports(t, r, id, 1); len(got) != 1 || !got[0].Peer || got[0].Summary != want ||
			got[0].Outcome != event.ReportOutcomeDone {
			t.Errorf("%s: %+v", id, got)
		}
	}
}

// A message the owner removes from the queue, or whose session is archived, is answered as failed.
func TestPeerReply_unread(t *testing.T) {
	for want, end := range map[string]func(r *rig, target string) error{
		replyRemoved: func(r *rig, target string) error {
			_, err := r.svc.Command(t.Context(), target, "rm", event.CmdMessageRemove, event.MessageRemove{MessageID: "req-1"})
			return err
		},
		replyArchived: func(r *rig, target string) error { return r.svc.Archive(t.Context(), target) },
	} {
		t.Run(want, func(t *testing.T) {
			r, par, target := peerRig(t)
			ownerTurn(t, r, target, "hold")
			rowTurn(t, r, par, "user")
			sentPeer(t, r, "req-1", par, target, "x")
			if err := end(r, target); err != nil {
				t.Fatal(err)
			}
			goReports(t, r.svc)
			got := waitReports(t, r, par, 1)
			if len(got) != 1 || !got[0].Peer || got[0].Outcome != event.ReportOutcomeFailed || got[0].Summary != want ||
				got[0].cmd != "reply-req-1" {
				t.Errorf("reports %+v", got)
			}
		})
	}
}

// requestRig is a noteRig (session s1) with a request "req-1" from "sender" to s1.
func requestRig(t *testing.T) *rig {
	t.Helper()
	r, _, _ := noteRig(t)
	if err := r.svc.Store.Create(t.Context(), Session{ID: "sender", ProjectID: "p1", Name: "sender", Provider: "claude",
		Model: "m", Mode: "auto"}, nil); err != nil {
		t.Fatal(err)
	}
	if added, err := r.svc.Store.AddRequest(t.Context(), Request{ID: "req-1", FromSession: "sender",
		ToSession: "s1"}); err != nil || !added {
		t.Fatal(added, err)
	}
	return r
}

// followed mirrors the events as a follower started now does.
func followed(t *testing.T, r *rig, evs ...event.Event) Session {
	t.Helper()
	r.svc.mirror(t.Context(), scripted{evs: evs}, row(t, r, "s1"), map[string]bool{}, map[string]toolInfo{})
	return row(t, r, "s1")
}

func userMessage(t *testing.T, seq int64, id string, o event.MessageOrigin) event.Event {
	t.Helper()
	return ev(t, seq, 0, event.KindMessageUser, event.UserMessage{MessageID: id, Text: "x", Origin: o})
}

// The reply is the turn's text also when the follower restarts at any point of the turn; a turn that said nothing
// says so, one that did not complete failed.
func TestPeerReply_followerRestarts(t *testing.T) {
	turn := func(t *testing.T, o event.TurnOutcome, texts ...string) []event.Event {
		evs := []event.Event{userMessage(t, 1, "req-1", event.MessageOriginPeerSession), turnStarted(t, 2)}
		for _, s := range texts {
			evs = append(evs, text(t, int64(len(evs))+1, s))
		}
		return append(evs, turnEnded(t, int64(len(evs))+1, o))
	}
	for name, tc := range map[string]struct {
		outcome    event.TurnOutcome
		texts      []string
		want, told string
	}{
		"text":        {event.TurnOutcomeCompleted, []string{"first", "last"}, "done", "last"},
		"long":        {event.TurnOutcomeCompleted, []string{long(5000)}, "done", long(reportSummaryMax)},
		"silent":      {event.TurnOutcomeCompleted, nil, "done", replyEmpty},
		"interrupted": {event.TurnOutcomeInterrupted, []string{"so far"}, "failed", "so far"},
		"lost":        {event.TurnOutcomeLost, nil, "failed", replyEmpty},
	} {
		t.Run(name, func(t *testing.T) {
			evs := turn(t, tc.outcome, tc.texts...)
			for cut := range evs {
				r := requestRig(t)
				// An earlier turn's text is no reply.
				if err := r.svc.Store.ApplyMirror(t.Context(), "s1", Mirror{LastText: "old", SetLastText: true}); err != nil {
					t.Fatal(err)
				}
				followed(t, r, evs[:cut]...)
				if len(evs[:cut]) > 0 && requestState(t, r, "req-1") != "started" {
					t.Errorf("cut %d: %q", cut, requestState(t, r, "req-1"))
				}
				followed(t, r, evs[cut:]...)
				due, err := r.svc.Store.RequestsDue(t.Context())
				if err != nil || len(due) != 1 || due[0].Outcome != tc.want || due[0].Reply != tc.told {
					t.Errorf("cut %d: %+v %v", cut, due, err)
				}
			}
		})
	}
}

// An apply that fails replays the turn's end: the request stays answered once, as it was.
func TestPeerReply_replayed(t *testing.T) {
	r := requestRig(t)
	followed(t, r, userMessage(t, 1, "req-1", event.MessageOriginPeerSession), turnStarted(t, 2), text(t, 3, "said"))
	st := r.svc.Store
	end := turnEnded(t, 4, event.TurnOutcomeCompleted)
	se := row(t, r, "s1")
	r.svc.Store = failingMirror{st.(SQL)}
	r.svc.mirror(t.Context(), scripted{evs: []event.Event{end}}, se, map[string]bool{}, map[string]toolInfo{})
	r.svc.Store = st
	followed(t, r, end)
	due, err := st.RequestsDue(t.Context())
	if err != nil || len(due) != 1 || due[0].Reply != "said" {
		t.Errorf("%+v %v", due, err)
	}
}

// turn_origin is the message's that started the turn, or the provider's; a message logged into an open turn changes
// nothing, and the turn's end clears it.
func TestMirror_turnOrigin(t *testing.T) {
	r := requestRig(t)
	seq := int64(0)
	next := func() int64 { seq++; return seq }
	for _, o := range event.MessageOriginValues {
		if se := followed(t, r, userMessage(t, next(), "m", o), turnStarted(t, next())); se.TurnOrigin != string(o) {
			t.Errorf("%s: %q", o, se.TurnOrigin)
		}
		if se := followed(t, r, turnEnded(t, next(), event.TurnOutcomeCompleted)); se.TurnOrigin != "" {
			t.Errorf("%s ended: %q", o, se.TurnOrigin)
		}
	}
	if se := followed(t, r, ev(t, next(), 0, event.KindTurnStarted, event.TurnStarted{Origin: event.TurnOriginProvider}),
		userMessage(t, next(), "m", event.MessageOriginUser)); se.TurnOrigin != "provider" {
		t.Errorf("provider: %q", se.TurnOrigin)
	}
}

// A sender archived before its reply is told nothing; the reply counts as delivered.
func TestReplyPass_senderArchived(t *testing.T) {
	r := requestRig(t)
	if _, err := r.svc.Store.FailRequest(t.Context(), "req-1", "x"); err != nil {
		t.Fatal(err)
	}
	if err := r.svc.Store.Archive(t.Context(), "sender", false); err != nil {
		t.Fatal(err)
	}
	r.svc.replyPass(t.Context())
	if st := requestState(t, r, "req-1"); st != "delivered" {
		t.Errorf("state %q", st)
	}
	if got := reportsIn(t, r, "sender"); len(got) != 0 {
		t.Errorf("reports %+v", got)
	}
}

// A reply never starts the sandbox; a failed send backs its sender off and stays due under the same command id, the
// other senders' go out.
func TestReplyPass_backoff(t *testing.T) {
	r, api, now := passRig(t)
	ctx := t.Context()
	for id, from := range map[string]string{"a": "par", "b": "par2"} {
		if _, err := r.svc.Store.AddRequest(ctx, Request{ID: id, FromSession: from, ToSession: "c1"}); err != nil {
			t.Fatal(err)
		}
		if _, err := r.svc.Store.FailRequest(ctx, id, "x"); err != nil {
			t.Fatal(err)
		}
	}
	warm := r.svc.Sandboxes
	r.svc.Sandboxes = &fakeSandboxes{warmErr: sandboxes.ErrNotWarm}
	r.svc.replyPass(ctx)
	if requestState(t, r, "a") != "answered" || requestState(t, r, "b") != "answered" {
		t.Error("sent with no sandbox")
	}
	r.svc.Sandboxes = warm
	api.fail["par"] = true
	tries := func(want int) {
		t.Helper()
		r.svc.replyPass(ctx)
		got := api.sentTo("par")
		if len(got) != want {
			t.Errorf("tries %v, want %d", got, want)
		}
		for _, id := range got {
			if id != "reply-a" {
				t.Errorf("command %s", id)
			}
		}
	}
	tries(1)
	if requestState(t, r, "a") != "answered" || requestState(t, r, "b") != "delivered" {
		t.Errorf("states %s %s", requestState(t, r, "a"), requestState(t, r, "b"))
	}
	*now = now.Add(reportBackoffMin - time.Second)
	tries(1)
	*now = now.Add(time.Second)
	tries(2)
	*now = now.Add(2*reportBackoffMin - time.Second)
	tries(2)
	api.fail["par"] = false
	*now = now.Add(time.Second)
	tries(3)
	if st := requestState(t, r, "a"); st != "delivered" {
		t.Errorf("state %s", st)
	}
	r.svc.replyPass(ctx)
	if len(api.sentTo("par2")) != 1 || len(r.svc.replyBackoff) != 0 {
		t.Errorf("sent %v, back-off %v", api.sentTo("par2"), r.svc.replyBackoff)
	}
}
