package sessions

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"iter"
	"slices"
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
	r.sb.api.Script = holdScript(t)
	return r, par, peerSession(t, r, "target")
}

func holdScript(t *testing.T) flowdfake.Script {
	return func(text string) []event.EventDraft {
		if !strings.HasPrefix(text, "hold") {
			return flowdfake.Echo(text)
		}
		return []event.EventDraft{
			draft(t, event.KindAssistantText, event.AssistantText{BlockID: "b1", Text: "heard " + text}),
			draft(t, event.KindQuestionAsked, event.QuestionAsked{RequestID: "q-" + text,
				Questions: []event.Question{{ID: "x", Text: "go on?", Options: []event.QuestionOption{}}}}),
		}
	}
}

// peerRows is a rig with sessions "par" and "target" as rows, which nothing follows; peerRig's script.
func peerRows(t *testing.T) *rig {
	t.Helper()
	r, _ := reportRows(t)
	if err := r.svc.Store.Create(t.Context(), Session{ID: "target", ProjectID: "p1", Name: "target", Title: "target",
		Provider: "claude", Model: "m", Mode: "auto"}, nil); err != nil {
		t.Fatal(err)
	}
	r.sb.api.Script = holdScript(t)
	return r
}

// say sends a session a message of that origin.
func say(t *testing.T, r *rig, id, text string, origin event.MessageOrigin) {
	t.Helper()
	msg := "say-" + id + "-" + text
	if _, err := r.svc.Command(t.Context(), id, msg, event.CmdMessageSend, event.MessageSend{MessageID: msg, Text: text,
		Origin: origin}); err != nil {
		t.Fatal(err)
	}
}

// send is a child.send decided by the service itself, from the caller's row as it is.
func send(t *testing.T, r *rig, reqID, from, to, text string) (flowdproto.ChildSent, error) {
	t.Helper()
	return r.svc.childSend(t.Context(), reqID, row(t, r, from), flowdproto.ChildSend{Session: to, Text: text})
}

// commandFails answers every command with err.
type commandFails struct {
	*flowdfake.Fake
	err error
}

func (c commandFails) Command(context.Context, event.Command) (flowdproto.CommandResult, error) {
	return flowdproto.CommandResult{}, c.err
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
	say(t, r, id, text, event.MessageOriginUser)
	waitRow(t, r, id, func(se Session) bool { return se.TurnStartedAt != nil && se.Status == "question" })
}

// release ends the held turn of the message text.
func release(t *testing.T, r *rig, id, text string) {
	t.Helper()
	if _, err := r.svc.Command(t.Context(), id, "release-"+id+text, event.CmdQuestionReply,
		event.QuestionReply{RequestID: "q-" + text, Text: "yes"}); err != nil {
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
}

// Only a turn the owner's own message started sends to a session the caller did not start: the caller's log says
// which turn is open, not its row, which may show an earlier one or none.
func TestPeerSend_ownerTurn(t *testing.T) {
	r := peerRows(t)
	no := func(id string) {
		t.Helper()
		_, err := send(t, r, id, "par", "target", "x")
		failsWith(t, id, err, apitypes.ErrorCodeForbidden)
		if err != nil && !strings.Contains(err.Error(), "tell the owner instead") {
			t.Errorf("%s: %v", id, err)
		}
	}
	yes := func(id string) {
		t.Helper()
		if got, err := send(t, r, id, "par", "target", "x"); err != nil || !got.Peer {
			t.Errorf("%s: %+v %v", id, got, err)
		}
	}
	no("no log")
	say(t, r, "par", "hold 1", event.MessageOriginUser)
	yes("owner, row without a turn")
	release(t, r, "par", "hold 1")
	// The row as a follower that stopped in the owner's turn left it.
	if err := r.svc.Store.ApplyMirror(t.Context(), "par", Mirror{LastSeq: 3, Status: "working", TurnStarted: true}); err != nil {
		t.Fatal(err)
	}
	no("ended")
	for _, o := range []event.MessageOrigin{event.MessageOriginPeerSession, event.MessageOriginParentSession} {
		text := "hold " + string(o)
		say(t, r, "par", text, o)
		no(string(o))
		release(t, r, "par", text)
	}
	if _, err := r.svc.Command(t.Context(), "par", "report", event.CmdChildReport, event.ChildReport{Session: "target",
		Outcome: event.ReportOutcomeDone, Summary: "hold report", Peer: true}); err != nil {
		t.Fatal(err)
	}
	no("report")
	release(t, r, "par", "hold report")
	say(t, r, "par", "hold 2", event.MessageOriginUser)
	yes("owner, row behind")
	warm := r.svc.Sandboxes
	r.svc.Sandboxes = &fakeSandboxesAPI{api: failingLog{reads: new(int)}}
	no("unreadable log")
	r.svc.Sandboxes = &fakeSandboxes{warmErr: sandboxes.ErrNotWarm}
	no("no sandbox")
	r.svc.Sandboxes = warm
	if n, err := r.svc.Store.RequestsSince(t.Context(), "par", time.Time{}); err != nil || n != 2 {
		t.Errorf("%d requests, %v", n, err)
	}
}

// sessionFails answers every read of a session's state with an error.
type sessionFails struct{ *flowdfake.Fake }

func (sessionFails) Session(context.Context, string) (flowdproto.SessionState, error) {
	return flowdproto.SessionState{}, errors.New("flowd busy")
}

// A running host of a build without peer messages gets none; one that stopped starts from the current build.
func TestPeerSend_oldHost(t *testing.T) {
	r := peerRows(t)
	say(t, r, "par", "hold", event.MessageOriginUser)
	say(t, r, "target", "hold", event.MessageOriginUser)
	nothing := func(id string) {
		t.Helper()
		if st := requestState(t, r, id); st != "" || queuedIn(t, r, "target") != 0 || len(messagesIn(t, r, "target", id)) != 0 {
			t.Errorf("%s: request %q, something sent", id, st)
		}
	}
	r.sb.api.SetHello("target", true, false)
	_, err := send(t, r, "old", "par", "target", "x")
	failsWith(t, "old host", err, apitypes.ErrorCodeForbidden)
	if err != nil && !strings.Contains(err.Error(), "session target still runs on an earlier Flow build") {
		t.Error(err)
	}
	nothing("old")
	r.svc.Sandboxes = &fakeSandboxesAPI{api: sessionFails{r.sb.api}}
	_, err = send(t, r, "unread", "par", "target", "x")
	failsWith(t, "unreadable state", err, apitypes.ErrorCodeSandboxUnavailable)
	nothing("unread")
	r.svc.Sandboxes = r.sb
	if err := r.sb.api.StopSession(t.Context(), "target", false); err != nil {
		t.Fatal(err)
	}
	if got, err := send(t, r, "stopped", "par", "target", "x"); err != nil || !got.Peer {
		t.Errorf("stopped: %+v %v", got, err)
	}
	if n := len(messagesIn(t, r, "target", "stopped")); n != 1 {
		t.Errorf("%d messages", n)
	}
}

// A host that is starting answers no hello yet: it is no old one.
func TestPeerSend_startingHost(t *testing.T) {
	r := peerRows(t)
	say(t, r, "par", "hold", event.MessageOriginUser)
	say(t, r, "target", "first", event.MessageOriginUser)
	r.sb.api.SetHello("target", false, false)
	if got, err := send(t, r, "req-1", "par", "target", "x"); err != nil || !got.Peer {
		t.Errorf("%+v %v", got, err)
	}
	if n := len(messagesIn(t, r, "target", "req-1")); n != 1 {
		t.Errorf("%d messages", n)
	}
}

func TestOwnerTurn_log(t *testing.T) {
	r, se, _ := noteRig(t)
	at := func(seq int64, id string, o event.TurnOrigin) event.Event {
		return ev(t, seq, 0, event.KindTurnStarted, event.TurnStarted{MessageID: id, Origin: o})
	}
	user := userMessage(t, 1, "m", event.MessageOriginUser)
	for name, tc := range map[string]struct {
		evs  []event.Event
		want bool
	}{
		"owner":           {[]event.Event{user, at(2, "m", "")}, true},
		"not started":     {[]event.Event{user}, false},
		"provider":        {[]event.Event{user, at(2, "", event.TurnOriginProvider)}, false},
		"no message":      {[]event.Event{at(2, "m", "")}, false},
		"other message":   {[]event.Event{user, at(2, "n", "")}, false},
		"crossed":         {[]event.Event{at(1, "", event.TurnOriginProvider), userMessage(t, 2, "m", event.MessageOriginUser)}, false},
		"ended":           {[]event.Event{user, at(2, "m", ""), turnEnded(t, 3, event.TurnOutcomeCompleted)}, false},
		"provider behind": {[]event.Event{user, at(2, "m", ""), turnEnded(t, 3, event.TurnOutcomeCompleted), at(4, "", event.TurnOriginProvider)}, false},
	} {
		r.svc.Sandboxes = &fakeSandboxesAPI{api: scripted{evs: tc.evs}}
		since, ok := r.svc.ownerTurn(t.Context(), se)
		if ok != tc.want || ok && !since.Equal(noteNow) {
			t.Errorf("%s: %v %v", name, since, ok)
		}
	}
}

func TestPeerSend_target(t *testing.T) {
	r, par, target := peerRig(t)
	ownerTurn(t, r, par, "hold")
	other := target
	for _, se := range []Session{
		{ID: "gone", Mode: "auto"},
		{ID: "started", Mode: "auto", ParentID: &other},
		{ID: "worker", Mode: "auto", ParentID: &other, WorksIn: &other},
		{ID: "broad", Mode: "auto"},
	} {
		se.ProjectID, se.Name, se.Provider, se.Model = "p1", se.ID, "claude", "m"
		if err := r.svc.Store.Create(t.Context(), se, nil); err != nil {
			t.Fatal(err)
		}
	}
	if err := r.svc.Store.Archive(t.Context(), "gone", false); err != nil {
		t.Fatal(err)
	}
	// The caller in plan, so that a session in auto runs above it.
	setMode := func(mode string) {
		if _, err := r.svc.Store.(SQL).DB.ExecContext(t.Context(), `UPDATE sessions SET mode = ? WHERE id = ?`,
			mode, par); err != nil {
			t.Fatal(err)
		}
	}
	setMode("plan")
	for id, want := range map[string]struct {
		code apitypes.ErrorCode
		text string
	}{
		par:       {apitypes.ErrorCodeInvalidRequest, "is this session"},
		"gone":    {apitypes.ErrorCodeSessionArchived, "is archived"},
		"started": {apitypes.ErrorCodeForbidden, "session started was started by session " + target + ": message that session"},
		"worker":  {apitypes.ErrorCodeForbidden, "works in another session's worktrees"},
		"broad":   {apitypes.ErrorCodeForbidden, "runs in mode auto"},
		"nope":    {apitypes.ErrorCodeNotFound, "no session nope"},
	} {
		rep := sendTo(t, r, "t-"+id, par, id, "x")
		refused(t, rep, want.code)
		if !strings.Contains(string(rep.Data), want.text) {
			t.Errorf("%s: %s", id, rep.Data)
		}
	}
	setMode("auto")
	refused(t, sendTo(t, r, "blank", par, target, " "), apitypes.ErrorCodeInvalidRequest)
	if n, err := r.svc.Store.RequestsSince(t.Context(), par, time.Time{}); err != nil || n != 0 {
		t.Errorf("%d requests, %v", n, err)
	}
}

// At most MaxPeerMessages per turn; a request flowd sends again counts once and sends once; the next turn starts anew.
func TestPeerSend_limit(t *testing.T) {
	r, par, target := peerRig(t)
	ownerTurn(t, r, par, "hold")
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
	release(t, r, par, "hold")
	waitRow(t, r, par, func(se Session) bool { return se.Status == "done" })
	ownerTurn(t, r, par, "hold again")
	sentPeer(t, r, "m6", par, target, "x")
}

// A definite refusal of the message leaves no request behind; any other failure may have sent it: the request stays.
func TestPeerSend_fails(t *testing.T) {
	for name, tc := range map[string]struct {
		err  error
		want string
	}{
		"refused":     {flowdproto.ErrInvalid, ""},
		"unreachable": {flowdproto.ErrUnavailable, "sent"},
		"timeout":     {context.DeadlineExceeded, "sent"},
	} {
		t.Run(name, func(t *testing.T) {
			r := peerRows(t)
			say(t, r, "par", "hold", event.MessageOriginUser)
			r.svc.Sandboxes = &fakeSandboxesAPI{api: commandFails{r.sb.api, tc.err}}
			if _, err := send(t, r, "req-1", "par", "target", "x"); err == nil {
				t.Error("no error")
			}
			if st := requestState(t, r, "req-1"); st != tc.want {
				t.Errorf("state %q, want %q", st, tc.want)
			}
		})
	}
}

// ensureFails starts no host, ending the caller's context when cancel is set.
type ensureFails struct {
	*flowdfake.Fake
	cancel context.CancelFunc
}

func (e ensureFails) EnsureSession(context.Context, flowdproto.SessionSpec) (flowdproto.SessionState, error) {
	if e.cancel != nil {
		e.cancel()
	}
	return flowdproto.SessionState{}, errors.New("no space")
}

// A failure before the command went out leaves no request, unless an earlier try may have sent it.
func TestPeerSend_noHost(t *testing.T) {
	r := peerRows(t)
	say(t, r, "par", "hold", event.MessageOriginUser)
	fails := func(id string, cancelled bool, want string) {
		t.Helper()
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		api := ensureFails{Fake: r.sb.api}
		if cancelled {
			api.cancel = cancel
		}
		r.svc.Sandboxes = &fakeSandboxesAPI{api: api}
		if _, err := r.svc.childSend(ctx, id, row(t, r, "par"), flowdproto.ChildSend{Session: "target", Text: "x"}); err == nil {
			t.Errorf("%s: no error", id)
		}
		if st := requestState(t, r, id); st != want {
			t.Errorf("%s: state %q, want %q", id, st, want)
		}
	}
	fails("no-host", false, "")
	fails("cancelled", true, "")
	r.svc.Sandboxes = &fakeSandboxesAPI{api: commandFails{r.sb.api, flowdproto.ErrUnavailable}}
	if _, err := send(t, r, "again", "par", "target", "x"); err == nil || requestState(t, r, "again") != "sent" {
		t.Fatalf("%v, state %q", err, requestState(t, r, "again"))
	}
	fails("again", false, "sent")
}

// cancelsCommand cancels the caller's context in the middle of a command and then refuses it.
type cancelsCommand struct {
	*flowdfake.Fake
	cancel context.CancelFunc
}

func (c cancelsCommand) Command(context.Context, event.Command) (flowdproto.CommandResult, error) {
	c.cancel()
	return flowdproto.CommandResult{}, flowdproto.ErrInvalid
}

func TestPeerSend_cancelled(t *testing.T) {
	r := peerRows(t)
	say(t, r, "par", "hold", event.MessageOriginUser)
	ctx, cancel := context.WithCancel(t.Context())
	r.svc.Sandboxes = &fakeSandboxesAPI{api: cancelsCommand{r.sb.api, cancel}}
	if _, err := r.svc.childSend(ctx, "req-1", row(t, r, "par"), flowdproto.ChildSend{Session: "target", Text: "x"}); err == nil {
		t.Error("no error")
	}
	if st := requestState(t, r, "req-1"); st != "sent" {
		t.Errorf("state %q", st)
	}
}

// A request that was started is not dropped by a refusal that comes late.
func TestDropRequest_started(t *testing.T) {
	r := requestRig(t)
	if err := r.svc.Store.StartRequest(t.Context(), "req-1", 1); err != nil {
		t.Fatal(err)
	}
	r.svc.dropRequest(t.Context(), "req-1")
	if st := requestState(t, r, "req-1"); st != "started" {
		t.Errorf("state %q", st)
	}
}

// A control request that comes again is answered as sent whatever the rules say by then; its message is sent again only
// while nothing tells that it arrived.
func TestPeerSend_retried(t *testing.T) {
	r := peerRows(t)
	say(t, r, "par", "hold", event.MessageOriginUser)
	r.svc.Sandboxes = &fakeSandboxesAPI{api: commandFails{r.sb.api, flowdproto.ErrUnavailable}}
	if _, err := send(t, r, "req-1", "par", "target", "x"); err == nil {
		t.Error("no error")
	}
	r.svc.Sandboxes = r.sb
	release(t, r, "par", "hold") // the turn is over
	for range 2 {                // the second one finds the message taken, the host takes it once
		if got, err := send(t, r, "req-1", "par", "target", "x"); err != nil || !got.Peer {
			t.Errorf("again: %+v %v", got, err)
		}
	}
	if n := len(messagesIn(t, r, "target", "req-1")); n != 1 {
		t.Errorf("%d messages", n)
	}
	if err := r.svc.Store.StartRequest(t.Context(), "req-1", 1); err != nil {
		t.Fatal(err)
	}
	r.svc.Sandboxes = &fakeSandboxesAPI{api: commandFails{r.sb.api, flowdproto.ErrInvalid}} // a command would fail
	if got, err := send(t, r, "req-1", "par", "target", "x"); err != nil || !got.Peer {
		t.Errorf("started: %+v %v", got, err)
	}
	_, err := send(t, r, "req-1", "target", "par", "x")
	failsWith(t, "another caller's id", err, apitypes.ErrorCodeInvalidRequest)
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
	ownerTurn(t, r, par, "hold")
	ownerTurn(t, r, second, "hold")
	sentPeer(t, r, "a", par, target, "from par")
	sentPeer(t, r, "b", second, target, "from second")
	release(t, r, target, "hold")
	goReports(t, r.svc)
	waitState(t, r, "a", "delivered")
	waitState(t, r, "b", "delivered")
	release(t, r, par, "hold")
	release(t, r, second, "hold")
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
			ownerTurn(t, r, par, "hold")
			sentPeer(t, r, "req-1", par, target, "x")
			release(t, r, par, "hold")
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

// oneRead streams the events once; every later read of the log fails.
type oneRead struct {
	flowdproto.API
	evs   []event.Event
	reads *int
}

func (o oneRead) Events(ctx context.Context, id string, after int64) iter.Seq2[event.Event, error] {
	if *o.reads++; *o.reads > 1 {
		return failingLog{reads: new(int)}.Events(ctx, id, after)
	}
	return scripted{evs: o.evs}.Events(ctx, id, after)
}

// A turn whose text cannot be read is no turn that said nothing.
func TestPeerReply_unreadable(t *testing.T) {
	r := requestRig(t)
	followed(t, r, userMessage(t, 1, "req-1", event.MessageOriginPeerSession), turnStarted(t, 2))
	reads := 0
	r.svc.mirror(t.Context(), oneRead{evs: []event.Event{turnEnded(t, 9, event.TurnOutcomeCompleted)}, reads: &reads},
		row(t, r, "s1"), map[string]bool{}, map[string]toolInfo{})
	due, err := r.svc.Store.RequestsDue(t.Context())
	if err != nil || len(due) != 1 || due[0].Outcome != "failed" || due[0].Reply != replyUnreadable || reads != 2 {
		t.Errorf("%+v %v, %d reads", due, err, reads)
	}
}

// failingFail refuses every FailRequestsTo.
type failingFail struct{ SQL }

func (failingFail) FailRequestsTo(context.Context, string, string) (int, error) {
	return 0, errors.New("database locked")
}

// The sweep settles what nothing else moved; young requests and those still waiting or running are left alone.
func TestSweepRequests(t *testing.T) {
	q := func(seq int64, id string) event.Event {
		return ev(t, seq, 0, event.KindMessageQueued, event.MessageQueued{MessageID: id, Origin: event.MessageOriginPeerSession})
	}
	d := func(seq int64, id string, why event.DequeueReason) event.Event {
		return ev(t, seq, 0, event.KindMessageDequeued, event.MessageDequeued{MessageID: id, Reason: why})
	}
	u := func(seq int64) event.Event { return userMessage(t, seq, "req-1", event.MessageOriginPeerSession) }
	ended := func(o event.TurnOutcome) []event.Event {
		return []event.Event{turnStarted(t, 1), text(t, 2, "earlier"), turnEnded(t, 3, event.TurnOutcomeCompleted), u(4),
			turnStarted(t, 5), text(t, 6, "mine"), turnEnded(t, 7, o), turnStarted(t, 8), text(t, 9, "later"),
			turnEnded(t, 10, event.TurnOutcomeCompleted)}
	}
	for name, tc := range map[string]struct {
		evs            []event.Event
		outcome, reply string // "": left alone
	}{
		"never arrived":     {nil, "failed", replyLost},
		"dequeued, no turn": {[]event.Event{q(1, "req-1"), d(2, "req-1", event.DequeueReasonSent)}, "failed", replyLost},
		"removed":           {[]event.Event{q(1, "req-1"), d(2, "req-1", event.DequeueReasonRemoved)}, "failed", replyRemoved},
		"ended":             {ended(event.TurnOutcomeCompleted), "done", "mine"},
		"interrupted":       {ended(event.TurnOutcomeInterrupted), "failed", "mine"},
		"silent":            {[]event.Event{u(1), turnStarted(t, 2), turnEnded(t, 3, event.TurnOutcomeCompleted)}, "done", replyEmpty},
		"queued":            {[]event.Event{q(1, "req-1"), q(2, "other"), d(3, "other", event.DequeueReasonSent)}, "", ""},
		"running":           {[]event.Event{u(1), turnStarted(t, 2), text(t, 3, "so far")}, "", ""},
	} {
		for _, state := range []string{"sent", "started"} {
			t.Run(name+" "+state, func(t *testing.T) {
				r := requestRig(t)
				ctx := t.Context()
				if state == "started" {
					if err := r.svc.Store.StartRequest(ctx, "req-1", 1); err != nil {
						t.Fatal(err)
					}
				}
				r.svc.Sandboxes = &fakeSandboxesAPI{api: scripted{evs: tc.evs}}
				now := time.Now()
				r.svc.Now = func() time.Time { return now }
				r.svc.sweepRequests(ctx)
				if st := requestState(t, r, "req-1"); st != state {
					t.Errorf("young: %s", st)
				}
				now = now.Add(requestStale + time.Second)
				r.svc.sweepRequests(ctx)
				got, err := r.svc.Store.Request(ctx, "req-1")
				want := "answered"
				if tc.reply == "" {
					want = state
				}
				if err != nil || got.State != want || got.Outcome != tc.outcome || got.Reply != tc.reply {
					t.Errorf("%+v %v", got, err)
				}
			})
		}
	}
}

// logReads streams the events and notes the seq each read starts after.
type logReads struct {
	scripted
	after *[]int64
}

func (l logReads) Events(ctx context.Context, id string, after int64) iter.Seq2[event.Event, error] {
	*l.after = append(*l.after, after)
	return l.scripted.Events(ctx, id, after)
}

// The sweep reads the log from where the request begins, and one that still waits or runs not again before requestStale.
func TestSweepRequests_reads(t *testing.T) {
	q := ev(t, 31, 0, event.KindMessageQueued, event.MessageQueued{MessageID: "req-1", Origin: event.MessageOriginPeerSession})
	end := turnEnded(t, 35, event.TurnOutcomeCompleted) // of the turn it waits behind
	for state, tc := range map[string]struct {
		evs   []event.Event
		after int64
	}{
		"sent":    {[]event.Event{q, end}, 30},
		"started": {[]event.Event{q, end, userMessage(t, 40, "req-1", event.MessageOriginPeerSession), turnStarted(t, 41)}, 39},
	} {
		t.Run(state, func(t *testing.T) {
			r := requestRig(t)
			ctx := t.Context()
			if err := r.svc.Store.DropRequest(ctx, "req-1"); err != nil {
				t.Fatal(err)
			}
			if _, err := r.svc.Store.AddRequest(ctx, Request{ID: "req-1", FromSession: "sender", ToSession: "s1",
				StartedSeq: 30}); err != nil {
				t.Fatal(err)
			}
			if state == "started" {
				followed(t, r, tc.evs...)
			}
			var got []int64
			r.svc.Sandboxes = &fakeSandboxesAPI{api: logReads{scripted{evs: tc.evs}, &got}}
			now := time.Now()
			r.svc.Now = func() time.Time { return now }
			sweep := func(d time.Duration, want ...int64) {
				t.Helper()
				now = now.Add(d)
				r.svc.sweepRequests(ctx)
				if !r.svc.requestsSweptAt.Equal(now) || !slices.Equal(got, want) || requestState(t, r, "req-1") != state {
					t.Errorf("read after %v, want %v; state %s", got, want, requestState(t, r, "req-1"))
				}
			}
			sweep(requestStale+time.Second, tc.after)
			sweep(requestStale/2+time.Second, tc.after)
			sweep(requestStale/2+time.Second, tc.after, tc.after)
		})
	}
}

// A sent request begins after the last event known of its target.
func TestPeerSend_startedSeq(t *testing.T) {
	r := peerRows(t)
	say(t, r, "par", "hold", event.MessageOriginUser)
	if err := r.svc.Store.ApplyMirror(t.Context(), "target", Mirror{LastSeq: 12}); err != nil {
		t.Fatal(err)
	}
	if _, err := send(t, r, "req-1", "par", "target", "x"); err != nil {
		t.Fatal(err)
	}
	if got, err := r.svc.Store.Request(t.Context(), "req-1"); err != nil || got.StartedSeq != 12 {
		t.Errorf("%+v %v", got, err)
	}
}

// A request whose log cannot be read, whose sandbox does not run or whose message is being sent is left alone.
func TestSweepRequests_leftAlone(t *testing.T) {
	r := requestRig(t)
	now := time.Now()
	r.svc.Now = func() time.Time { return now }
	sweep := func(want string) {
		t.Helper()
		now = now.Add(requestStale + time.Second)
		r.svc.sweepRequests(t.Context())
		if st := requestState(t, r, "req-1"); st != want {
			t.Errorf("state %s, want %s", st, want)
		}
	}
	r.svc.Sandboxes = &fakeSandboxesAPI{api: failingLog{reads: new(int)}}
	sweep("sent")
	r.svc.Sandboxes = &fakeSandboxes{warmErr: sandboxes.ErrNotWarm}
	sweep("sent")
	r.svc.Sandboxes = &fakeSandboxesAPI{api: scripted{}}
	r.svc.inflight = map[string]bool{"req-1": true}
	sweep("sent")
	r.svc.inflight = nil
	sweep("answered")
}

// An archive whose own answer failed is made up for, with no sandbox too.
func TestSweepRequests_archived(t *testing.T) {
	r := requestRig(t)
	st := r.svc.Store
	r.svc.Store = failingFail{st.(SQL)}
	if err := r.svc.Archive(t.Context(), "s1"); err != nil {
		t.Fatal(err)
	}
	r.svc.Store = st
	if got := requestState(t, r, "req-1"); got != "sent" {
		t.Fatalf("state %s", got)
	}
	r.svc.Sandboxes = &fakeSandboxes{warmErr: sandboxes.ErrNotWarm}
	r.svc.Now = func() time.Time { return time.Now().Add(requestStale + time.Second) }
	r.svc.replyPass(t.Context())
	due, err := st.RequestsDue(t.Context())
	if err != nil || len(due) != 1 || due[0].Outcome != "failed" || due[0].Reply != replyArchived {
		t.Errorf("%+v %v", due, err)
	}
}

// The open requests are found by their indexes, not by a scan of every request ever sent.
func TestRequests_indexes(t *testing.T) {
	r := requestRig(t)
	for cond, index := range map[string]string{
		`state = 'answered' AND state <> 'delivered'`:                                "session_requests_open",
		`state IN ('sent', 'started') AND state <> 'delivered' AND updated_at < 'x'`: "session_requests_open",
		`to_session = 'x' AND state = 'started' AND state <> 'delivered'`:            "session_requests_to_open",
		`to_session = 'x' AND state IN ('sent', 'started') AND state <> 'delivered'`: "session_requests_to_open",
		`from_session = 'x' AND created_at >= 'x'`:                                   "session_requests_from",
	} {
		var id, parent, unused int
		var detail string
		if err := r.svc.Store.(SQL).DB.QueryRowContext(t.Context(), `EXPLAIN QUERY PLAN SELECT reply FROM session_requests WHERE `+
			cond).Scan(&id, &parent, &unused, &detail); err != nil || !strings.Contains(detail, "INDEX "+index+" ") {
			t.Errorf("%s: %s %v", cond, detail, err)
		}
	}
}

// An answered reply outlives the session that gave it.
func TestReplyPass_targetDeleted(t *testing.T) {
	r := requestRig(t)
	if _, err := r.svc.Store.AnswerRequest(t.Context(), "req-1", "done", "said"); err != nil {
		t.Fatal(err)
	}
	if err := r.svc.Store.Delete(t.Context(), "s1"); err != nil {
		t.Fatal(err)
	}
	r.svc.replyPass(t.Context())
	if st := requestState(t, r, "req-1"); st != "delivered" {
		t.Errorf("state %q", st)
	}
	if got := reportsIn(t, r, "sender"); len(got) != 1 {
		t.Errorf("reports %+v", got)
	}
}

// A sweep's slow read holds up no reply: those due are sent first.
func TestReplyPass_sweepsLast(t *testing.T) {
	r := requestRig(t)
	ctx := t.Context()
	if _, err := r.svc.Store.AddRequest(ctx, Request{ID: "req-2", FromSession: "sender", ToSession: "s1"}); err != nil {
		t.Fatal(err)
	}
	if _, err := r.svc.Store.AnswerRequest(ctx, "req-2", "done", "said"); err != nil {
		t.Fatal(err)
	}
	r.svc.Now = func() time.Time { return time.Now().Add(requestStale + time.Second) }
	atRead := ""
	r.svc.Sandboxes = &fakeSandboxesAPI{api: onRead{r.sb.api, func(id string) {
		if id == "s1" {
			atRead = requestState(t, r, "req-2")
		}
	}}}
	r.svc.replyPass(ctx)
	if atRead != "delivered" {
		t.Errorf("the due reply was %q when the sweep read the log", atRead)
	}
	if st := requestState(t, r, "req-1"); st != "answered" || len(r.svc.reportKicks()) != 1 {
		t.Errorf("swept: %q, %d kicks", st, len(r.svc.reportKicks()))
	}
}

// onRead calls fn at every read of a session's log.
type onRead struct {
	*flowdfake.Fake
	fn func(id string)
}

func (o onRead) Events(ctx context.Context, id string, after int64) iter.Seq2[event.Event, error] {
	o.fn(id)
	return o.Fake.Events(ctx, id, after)
}

// A sender archived before its reply is told nothing; the reply counts as delivered.
func TestReplyPass_senderArchived(t *testing.T) {
	r := requestRig(t)
	if _, err := r.svc.Store.AnswerRequest(t.Context(), "req-1", "failed", "x"); err != nil {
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
		if _, err := r.svc.Store.AnswerRequest(ctx, id, "failed", "x"); err != nil {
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
