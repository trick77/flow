package sessions

import (
	"context"
	"encoding/json"
	"iter"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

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

// A session in plan, a spec session say, messages one in auto: the modes are not compared.
func TestPeerSend_planToAuto(t *testing.T) {
	r := peerRows(t)
	if _, err := r.svc.Store.(SQL).DB.ExecContext(t.Context(),
		`UPDATE sessions SET mode = 'plan', mode_cap = 'plan' WHERE id = 'par'`); err != nil {
		t.Fatal(err)
	}
	say(t, r, "par", "hold", event.MessageOriginUser)
	if got, err := send(t, r, "req-1", "par", "target", "x"); err != nil || !got.Peer {
		t.Fatalf("%+v %v", got, err)
	}
	if ms := messagesIn(t, r, "target", "req-1"); len(ms) != 1 || ms[0].Origin != event.MessageOriginPeerSession {
		t.Errorf("messages %+v", ms)
	}
}

// A session switched to plan messages one it started in auto only in the owner's turn; in auto itself, in any turn.
func TestStartedSend_planToAuto(t *testing.T) {
	r, par := reportRows(t, "kid")
	r.sb.api.Script = holdScript(t)
	setMode := func(mode string) {
		t.Helper()
		if _, err := r.svc.Store.(SQL).DB.ExecContext(t.Context(), `UPDATE sessions SET mode = ? WHERE id = ?`,
			mode, par); err != nil {
			t.Fatal(err)
		}
	}
	say(t, r, par, "hold peer", event.MessageOriginPeerSession)
	if _, err := send(t, r, "auto", par, "kid", "x"); err != nil {
		t.Errorf("caller in auto: %v", err)
	}
	setMode("plan")
	_, err := send(t, r, "foreign", par, "kid", "x")
	failsWith(t, "not the owner's turn", err, apitypes.ErrorCodeForbidden)
	if ms := messagesIn(t, r, "kid", "foreign"); len(ms) != 0 {
		t.Errorf("messages %+v", ms)
	}
	// Sent before the change, asked again after it: the message is there, so it is no refusal.
	if _, err := send(t, r, "auto", par, "kid", "x"); err != nil {
		t.Errorf("sent again: %v", err)
	}
	if ms := messagesIn(t, r, "kid", "auto"); len(ms) != 1 {
		t.Errorf("sent again: messages %+v", ms)
	}
	release(t, r, par, "hold peer")
	say(t, r, par, "hold owner", event.MessageOriginUser)
	if _, err := send(t, r, "owner", par, "kid", "x"); err != nil {
		t.Errorf("owner's turn: %v", err)
	}
}

// The caller's log says which mode it runs in, not its row, which may still show the one before the change.
func TestStartedSend_modeFromLog(t *testing.T) {
	r, par := reportRows(t, "kid")
	r.sb.api.Script = holdScript(t)
	say(t, r, par, "hold peer", event.MessageOriginPeerSession)
	set := func(id string, mode event.PermissionMode) {
		t.Helper()
		if _, err := r.svc.Command(t.Context(), par, id, event.CmdSettingsSet, event.SettingsSet{Mode: mode}); err != nil {
			t.Fatal(err)
		}
	}
	set("to-plan", event.PermissionModePlan)
	if m := row(t, r, par).Mode; m != "auto" {
		t.Fatalf("row's mode %s: nothing follows it", m)
	}
	_, err := send(t, r, "in plan", par, "kid", "x")
	failsWith(t, "in plan by its log", err, apitypes.ErrorCodeForbidden)
	set("to-auto", event.PermissionModeAuto)
	if _, err := send(t, r, "in auto", par, "kid", "x"); err != nil {
		t.Errorf("back in auto: %v", err)
	}
}

// logDown answers a read of session down's log with an error.
type logDown struct {
	*flowdfake.Fake
	down string
}

func (l logDown) Events(ctx context.Context, id string, after int64) iter.Seq2[event.Event, error] {
	if id == l.down {
		return func(yield func(event.Event, error) bool) { yield(event.Event{}, flowdproto.ErrUnavailable) }
	}
	return l.Fake.Events(ctx, id, after)
}

// A caller whose log cannot be read counts as in plan. A target whose log cannot be read is no refusal: nobody knows
// whether an earlier try reached it. One still queued there did.
func TestStartedSend_logDown(t *testing.T) {
	r, par := reportRows(t, "kid")
	r.sb.api.Script = holdScript(t)
	say(t, r, par, "hold peer", event.MessageOriginPeerSession)
	say(t, r, "kid", "hold kid", event.MessageOriginUser)
	if _, err := send(t, r, "queued", par, "kid", "x"); err != nil {
		t.Fatal(err)
	}
	if ms := messagesIn(t, r, "kid", "queued"); len(ms) != 0 {
		t.Fatalf("not queued: %+v", ms)
	}
	r.svc.Sandboxes = &fakeSandboxesAPI{api: logDown{r.sb.api, par}}
	_, err := send(t, r, "new", par, "kid", "x")
	failsWith(t, "caller's log down", err, apitypes.ErrorCodeForbidden)
	if _, err := send(t, r, "queued", par, "kid", "x"); err != nil {
		t.Errorf("queued, sent again: %v", err)
	}
	r.svc.Sandboxes = &fakeSandboxesAPI{api: logDown{r.sb.api, "kid"}}
	if _, err := r.svc.Command(t.Context(), par, "to-plan", event.CmdSettingsSet,
		event.SettingsSet{Mode: event.PermissionModePlan}); err != nil {
		t.Fatal(err)
	}
	_, err = send(t, r, "new", par, "kid", "x")
	failsWith(t, "target's log down", err, apitypes.ErrorCodeSandboxUnavailable)
}

// A schedule's or signal's session has no owner turn in the turn its creating message starts; a later owner message
// opens one it may message a foreign session in.
func TestPeerSend_scheduledRunNotOwnerTurn(t *testing.T) {
	r := peerRows(t)
	schedTarget, sigTarget := "t1", "t2"
	for _, tc := range []struct {
		name string
		se   Session
	}{
		{"schedule", Session{ID: "sched", ProjectID: "p1", Name: "sched", Provider: "claude", Model: "m",
			Mode: "auto", ClientID: "say-sched-hold created", ScheduleTargetID: &schedTarget}},
		{"signal", Session{ID: "sig", ProjectID: "p1", Name: "sig", Provider: "claude", Model: "m",
			Mode: "auto", ClientID: "say-sig-hold created", SignalTargetID: &sigTarget}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := r.svc.Store.Create(t.Context(), tc.se, nil); err != nil {
				t.Fatal(err)
			}
			say(t, r, tc.se.ID, "hold created", event.MessageOriginUser)
			_, err := send(t, r, "req-"+tc.se.ID, tc.se.ID, "target", "x")
			failsWith(t, "creating turn", err, apitypes.ErrorCodeForbidden)
			if err != nil && !strings.Contains(err.Error(), "tell the owner instead") {
				t.Errorf("%v", err)
			}
			if st := requestState(t, r, "req-"+tc.se.ID); st != "" {
				t.Errorf("request left behind: %q", st)
			}
			release(t, r, tc.se.ID, "hold created")
			say(t, r, tc.se.ID, "hold later", event.MessageOriginUser)
			if got, err := send(t, r, "req-"+tc.se.ID+"-later", tc.se.ID, "target", "x"); err != nil || !got.Peer {
				t.Errorf("later owner turn: %+v %v", got, err)
			}
		})
	}
}

// A reply over reportSummaryMax bytes is cut at a rune boundary with the cut line inside the limit.
func TestTurnAnswer_cut(t *testing.T) {
	line := "\n[Flow: cut here. get_status holds the session's last text in full.]"
	long := strings.Repeat("x", 3900) + strings.Repeat("é", 100)
	out, reply := turnAnswer(event.TurnOutcomeCompleted, long)
	if out != event.ReportOutcomeDone || len(reply) > reportSummaryMax || !utf8.ValidString(reply) ||
		!strings.HasSuffix(reply, line) {
		t.Errorf("long reply: %s, %d bytes, valid %v", out, len(reply), utf8.ValidString(reply))
	}
	if out, reply = turnAnswer(event.TurnOutcomeError, ""); out != event.ReportOutcomeFailed || reply != replyEmpty {
		t.Errorf("empty reply: %s %q", out, reply)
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
	} {
		se.ProjectID, se.Name, se.Provider, se.Model = "p1", se.ID, "claude", "m"
		if err := r.svc.Store.Create(t.Context(), se, nil); err != nil {
			t.Fatal(err)
		}
	}
	if err := r.svc.Store.Archive(t.Context(), "gone", false); err != nil {
		t.Fatal(err)
	}
	for id, want := range map[string]struct {
		code apitypes.ErrorCode
		text string
	}{
		par:       {apitypes.ErrorCodeInvalidRequest, "is this session"},
		"gone":    {apitypes.ErrorCodeSessionArchived, "is archived"},
		"started": {apitypes.ErrorCodeForbidden, "session started was started by session " + target + ": message that session"},
		"worker":  {apitypes.ErrorCodeForbidden, "works in another session's worktrees"},
		"nope":    {apitypes.ErrorCodeNotFound, "no session nope"},
	} {
		rep := sendTo(t, r, "t-"+id, par, id, "x")
		refused(t, rep, want.code)
		if !strings.Contains(string(rep.Data), want.text) {
			t.Errorf("%s: %s", id, rep.Data)
		}
	}
	refused(t, sendTo(t, r, "blank", par, target, " "), apitypes.ErrorCodeInvalidRequest)
	if n, err := r.svc.Store.RequestsSince(t.Context(), par, time.Time{}); err != nil || n != 0 {
		t.Errorf("%d requests, %v", n, err)
	}
}

// A definite refusal of the message leaves no request behind; any other failure may have sent it: the request stays.
func TestPeerSend_fails(t *testing.T) {
	for name, tc := range map[string]struct {
		err  error
		want string
	}{
		"refused":     {flowdproto.ErrInvalid, ""},
		"unreachable": {flowdproto.ErrUnavailable, "sent"},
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

// The reply is the turn's text also when the follower restarts at any point of the turn; one that did not complete
// failed.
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
		"interrupted": {event.TurnOutcomeInterrupted, []string{"so far"}, "failed", "so far"},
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

// The sweep settles what nothing else moved; young requests and those still waiting or running are left alone.
func TestSweepRequests(t *testing.T) {
	q := func(seq int64, id string) event.Event {
		return ev(t, seq, 0, event.KindMessageQueued, event.MessageQueued{MessageID: id, Origin: event.MessageOriginPeerSession})
	}
	d := func(seq int64, id string, why event.DequeueReason) event.Event {
		return ev(t, seq, 0, event.KindMessageDequeued, event.MessageDequeued{MessageID: id, Reason: why})
	}
	u := func(seq int64) event.Event { return userMessage(t, seq, "req-1", event.MessageOriginPeerSession) }
	// The host has taken the message off the queue, its message.user is not logged: age before the sweep.
	taken := func(age time.Duration) []event.Event {
		e := d(2, "req-1", event.DequeueReasonSent)
		e.TS = time.Now().Add(requestStale - age)
		return []event.Event{q(1, "req-1"), e}
	}
	for name, tc := range map[string]struct {
		evs            []event.Event
		outcome, reply string // "": left alone
	}{
		"never arrived": {nil, "failed", replyLost},
		"removed":       {[]event.Event{q(1, "req-1"), d(2, "req-1", event.DequeueReasonRemoved)}, "failed", replyRemoved},
		"ended": {[]event.Event{u(1), turnStarted(t, 2), text(t, 3, "mine"), turnEnded(t, 4, event.TurnOutcomeCompleted)},
			"done", "mine"},
		"running":           {[]event.Event{u(1), turnStarted(t, 2), text(t, 3, "so far")}, "", ""},
		"just taken":        {taken(0), "", ""},
		"taken, never read": {taken(time.Hour), "failed", replyLost},
	} {
		for _, state := range []string{"sent", "started"} {
			// With no message of it in the log the state changes nothing: one does.
			if state == "started" && !slices.ContainsFunc(tc.evs, func(e event.Event) bool { return e.Kind == event.KindMessageUser }) {
				continue
			}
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

// sendReplies is one pass of the replies with its sends over and booked in the back-off.
func (s *Service) sendReplies(ctx context.Context) {
	out := newOutbox(s.kickReports)
	s.startReplies(ctx, out)
	out.wg.Wait()
	out.settle(s.replyBackoff, s.now())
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
	r.svc.sendReplies(t.Context())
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
	r.svc.sendReplies(ctx)
	if requestState(t, r, "a") != "answered" || requestState(t, r, "b") != "answered" {
		t.Error("sent with no sandbox")
	}
	r.svc.Sandboxes = warm
	api.fail["par"] = true
	tries := func(want int) {
		t.Helper()
		r.svc.sendReplies(ctx)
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
	api.fail["par"] = false
	*now = now.Add(2 * reportBackoffMin)
	tries(3)
	if st := requestState(t, r, "a"); st != "delivered" {
		t.Errorf("state %s", st)
	}
	r.svc.sendReplies(ctx)
	if len(api.sentTo("par2")) != 1 || len(r.svc.replyBackoff) != 0 {
		t.Errorf("sent %v, back-off %v", api.sentTo("par2"), r.svc.replyBackoff)
	}
}
