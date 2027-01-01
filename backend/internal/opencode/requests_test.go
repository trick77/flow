package opencode

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"reflect"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/trick77/flow/internal/contractfixture"
	"github.com/trick77/flow/internal/event"
)

// TestSecretRequestFixture checks every case of contract/fixtures/secretrequest.jsonl against the Go rules; the
// sidecar's suite checks the same lines against its own.
func TestSecretRequestFixture(t *testing.T) {
	// Purpose, when set, is in's purpose. Out: what the agent hears at once, null when the owner is asked.
	type secretCase struct {
		Case, Fn string
		In       json.RawMessage
		Purpose  contractfixture.Text
		Out      string
	}
	seen := map[string]int{}
	for _, c := range contractfixture.Lines[secretCase](t, "secretrequest.jsonl") {
		seen[c.Fn]++
		switch c.Fn {
		case "request":
			input := c.In
			if c.Purpose != "" {
				in := contractfixture.Read[map[string]string](t, c.In)
				in["purpose"] = string(c.Purpose)
				var err error
				if input, err = json.Marshal(in); err != nil {
					t.Fatal(err)
				}
			}
			got := ""
			if _, _, ok := secretInput(input); !ok {
				got = badSecretRequest
			}
			if got != c.Out {
				t.Errorf("%s: refused with %q, want %q", c.Case, got, c.Out)
			}
		case "declined":
			note := contractfixture.Read[string](t, c.In)
			if got := secretRejection(note); got != c.Out {
				t.Errorf("%s: secretRejection(%q) = %q, want %q", c.Case, note, got, c.Out)
			}
		default:
			t.Fatalf("unknown fn %q", c.Fn)
		}
	}
	for _, fn := range []string{"request", "declined"} {
		if seen[fn] == 0 {
			t.Errorf("fixture carries no %s case", fn)
		}
	}
}

// requestSID is the fixture's session; the form frames carry it inside the form, the others in data.sessionID.
const requestSID = "ses_0193a1b2-c3d4-7e5f-8a9b-0c1d2e3f4a5e"

// replyCall is one call the fake replier saw: the kind of request, its id, what was sent, or the answer map.
type replyCall struct {
	kind     string
	id       string
	decision string
	message  string
	answer   map[string]any
}

// fakeReplier records the calls and fails the first fail of them, as a server that does not answer does.
type fakeReplier struct {
	fail  int
	calls []replyCall
	// sids are the sessions of the permission replies, in call order.
	sids []string
}

func (f *fakeReplier) ReplyPermission(_ context.Context, sessionID, requestID, decision, message string) error {
	f.calls = append(f.calls, replyCall{kind: "permission", id: requestID, decision: decision, message: message})
	f.sids = append(f.sids, sessionID)
	return f.failFirst()
}

func (f *fakeReplier) ReplyForm(_ context.Context, _, formID string, answer map[string]any) error {
	f.calls = append(f.calls, replyCall{kind: "form", id: formID, answer: answer})
	return f.failFirst()
}

func (f *fakeReplier) WithdrawForm(_ context.Context, _, formID string) error {
	f.calls = append(f.calls, replyCall{kind: "withdraw", id: formID})
	return f.failFirst()
}

func (f *fakeReplier) failFirst() error {
	if len(f.calls) <= f.fail {
		return errors.New("the server did not answer")
	}
	return nil
}

// newRequests is the request code over r, in the auto mode without a cap.
func newRequests(r replier, tool func(string) (string, json.RawMessage, bool)) *requests {
	return &requests{r: r, sid: requestSID, cwd: "/home/flow/work/.sessions/wal",
		modes: func() (event.PermissionMode, event.PermissionMode) { return event.PermissionModeAuto, "" },
		tool:  tool, leavePlan: func() error { return nil }, log: slog.New(slog.DiscardHandler)}
}

// frameOf is an envelope of a type with a data object, as the stream hands it over.
func frameOf(t *testing.T, typ string, data any) Envelope {
	t.Helper()
	b, err := json.Marshal(data)
	if err != nil {
		t.Fatal(err)
	}
	return Envelope{Type: typ, Data: b}
}

// askedFrame is one shell permission prompt for a tool call, from this session.
func askedFrame(t *testing.T, id, resource, toolID string) Envelope {
	t.Helper()
	return askedFrameOf(t, requestSID, id, "shell", resource, toolID)
}

// askedFrameOf is one permission prompt from the session sid, as the stream hands it over: the envelope's session is
// what tells this session's own prompts from a subagent's, since a form carries its session inside itself.
func askedFrameOf(t *testing.T, sid, id, action, resource, toolID string) Envelope {
	t.Helper()
	e := frameOf(t, "permission.asked", map[string]any{
		"id": id, "sessionID": sid, "action": action, "resources": []string{resource},
		"save":   []string{"*"},
		"source": map[string]any{"type": "tool", "messageID": "msg_1", "id": toolID},
	})
	e.SessionID = sid
	return e
}

// repliedFrame is the server saying a prompt is answered; reply is "once", "always" or "reject".
func repliedFrame(t *testing.T, id, reply string) Envelope {
	t.Helper()
	return frameOf(t, "permission.replied", map[string]any{"sessionID": requestSID, "requestID": id, "reply": reply})
}

// questionForm is the form.created frame of form frm_1 with one question field; typ "" is the recorded "string".
func questionForm(t *testing.T, key, title, description, typ string, options ...string) Envelope {
	t.Helper()
	opts := make([]map[string]any, 0, len(options))
	for _, o := range options {
		opts = append(opts, map[string]any{"value": o, "label": o, "description": "the " + o + " option"})
	}
	return frameOf(t, "form.created", map[string]any{"form": map[string]any{
		"id": "frm_1", "sessionID": requestSID, "title": "Questions",
		"metadata": map[string]any{"kind": "question", "tool": map[string]any{"messageID": "msg_1", "id": "call_q"}},
		"fields": []map[string]any{{"key": key, "title": title, "description": description, "type": typ,
			"options": opts, "custom": true}},
	}})
}

// permissionRequested decodes a draft as the request the owner would see.
func permissionRequested(t *testing.T, d event.EventDraft) event.PermissionRequested {
	t.Helper()
	if d.Kind != event.KindPermissionRequested {
		t.Fatalf("draft kind %s, want permission.requested", d.Kind)
	}
	var p event.PermissionRequested
	if err := json.Unmarshal(d.Data, &p); err != nil {
		t.Fatal(err)
	}
	return p
}

// resolvedID is the request a resolution draft settles and the decision or outcome it names.
func resolvedID(t *testing.T, d event.EventDraft) (id, verdict string) {
	t.Helper()
	switch d.Kind {
	case event.KindPermissionResolved:
		var p event.PermissionResolved
		if err := json.Unmarshal(d.Data, &p); err != nil {
			t.Fatal(err)
		}
		return p.RequestID, string(p.Decision)
	case event.KindQuestionResolved:
		var p event.QuestionResolved
		if err := json.Unmarshal(d.Data, &p); err != nil {
			t.Fatal(err)
		}
		return p.RequestID, string(p.Outcome)
	default:
		t.Fatalf("draft kind %s, want a resolution", d.Kind)
		return "", ""
	}
}

// A prompt that reaches this code twice — as its own frame and again from the server's list of pending ones — is
// shown once: the repeat adds nothing, and a prompt behind the shown one is queued once as well.
func TestRequests_samePromptNotShownTwice(t *testing.T) {
	t.Parallel()
	r := &fakeReplier{}
	q := newRequests(r, nil)
	asked := askedFrame(t, "per_1", "make test", "call_1")
	drafts := q.frame(t.Context(), asked, true)
	if len(drafts) != 1 || drafts[0].Kind != event.KindPermissionRequested {
		t.Fatalf("the first arrival: %v", drafts)
	}
	if drafts = q.frame(t.Context(), asked, true); len(drafts) != 0 {
		t.Errorf("the same prompt again: %v", drafts)
	}
	if q.shown == nil || q.shown.id != "per_1" || len(q.queue) != 0 {
		t.Errorf("shown %+v queue %d, want the one prompt shown", q.shown, len(q.queue))
	}
	// A second prompt waits behind the first, whether it arrives once or twice.
	second := askedFrame(t, "per_2", "make test", "call_2")
	for range 2 {
		if drafts = q.frame(t.Context(), second, true); len(drafts) != 0 {
			t.Errorf("a prompt behind the shown one: %v", drafts)
		}
	}
	if len(q.queue) != 1 || q.queue[0].id != "per_2" {
		t.Fatalf("queue %d, want the second prompt once", len(q.queue))
	}
}

// The server's pending lists, read after a stream break, name what still waits: a held request that is missing there
// was settled while no frame could say so. Only the asked session's entries may go, and only the shown one had a card
// to close.
func TestRequests_reconcile(t *testing.T) {
	t.Parallel()
	const child = "ses_child"
	cases := []struct {
		name    string
		pending []string
		// resolved and asked are what the owner's view gets; shown and queue are what is held afterwards.
		resolved, asked, shown string
		queue                  []string
	}{
		{name: "all pending", pending: []string{"per_1", "per_2"}, shown: "per_1", queue: []string{"per_child", "per_2"}},
		{name: "shown gone", pending: []string{"per_2"}, resolved: "per_1", asked: "per_child", shown: "per_child",
			queue: []string{"per_2"}},
		{name: "queued gone", pending: []string{"per_1"}, shown: "per_1", queue: []string{"per_child"}},
		{name: "both gone", resolved: "per_1", asked: "per_child", shown: "per_child"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			q := newRequests(&fakeReplier{}, nil)
			q.frame(t.Context(), askedFrame(t, "per_1", "uname", ""), true)
			q.frame(t.Context(), askedFrameOf(t, child, "per_child", "shell", "ls", ""), true)
			q.frame(t.Context(), askedFrame(t, "per_2", "make", ""), true)
			pending := map[string]bool{}
			for _, id := range c.pending {
				pending[id] = true
			}
			drafts := q.reconcile(requestSID, pending)
			if c.resolved != "" {
				if len(drafts) != 2 {
					t.Fatalf("%d drafts, want the expiry and the next request", len(drafts))
				}
				if id, verdict := resolvedID(t, drafts[0]); id != c.resolved || verdict != "expired" {
					t.Errorf("resolved %s %s, want %s expired", id, verdict, c.resolved)
				}
				if p := permissionRequested(t, drafts[1]); p.RequestID != c.asked {
					t.Errorf("shown next %s, want %s", p.RequestID, c.asked)
				}
			} else if len(drafts) != 0 {
				t.Errorf("drafts %v, want none", drafts)
			}
			var queue []string
			for _, req := range q.queue {
				queue = append(queue, req.id)
			}
			if q.shown == nil || q.shown.id != c.shown || !reflect.DeepEqual(queue, c.queue) {
				t.Errorf("shown %+v queue %v, want %s and %v", q.shown, queue, c.shown, c.queue)
			}
			if again := q.reconcile(requestSID, pending); len(again) != 0 {
				t.Errorf("the same lists again: %v, want nothing", again)
			}
		})
	}
}

// A reply still settling keeps what waits back until the server said what it covered: the pending lists drop a stale
// waiting prompt, but show none.
func TestRequests_reconcileWhileSettling(t *testing.T) {
	t.Parallel()
	q := newRequests(&fakeReplier{}, nil)
	for _, id := range []string{"per_1", "per_2", "per_3"} {
		q.frame(t.Context(), askedFrame(t, id, "uname", ""), true)
	}
	q.permissionReply(t.Context(), event.PermissionReply{RequestID: "per_1", Decision: event.ReplyDecisionAllowOnce})
	if drafts := q.reconcile(requestSID, map[string]bool{"per_3": true}); len(drafts) != 0 {
		t.Errorf("drafts %v while the reply settles, want none", drafts)
	}
	drafts := q.settle()
	if len(drafts) != 1 {
		t.Fatalf("%d drafts once settled, want the open prompt", len(drafts))
	}
	if p := permissionRequested(t, drafts[0]); p.RequestID != "per_3" {
		t.Errorf("shown %s, want per_3: per_2 is gone", p.RequestID)
	}
}

// The stream broke behind a reply while another prompt waited: the agent waits for that prompt and sends no further
// frame, so the pending lists read after the break show it, once they were read.
func TestPendingRequests_showsWhatWaitedBehindAReply(t *testing.T) {
	t.Parallel()
	r := newDownRun(t, map[string][]string{
		"POST /reply":     {`{}`},
		"GET /permission": {"", `{"data":[{"id":"per_3","action":"shell","resources":["uname"]}]}`},
		"GET /form":       {`{"data":[]}`},
	})
	r.turn = &turn{message: "m1", prompt: "msg_1", live: true}
	for _, id := range []string{"per_1", "per_2", "per_3"} {
		r.requestFrame(t.Context(), askedFrameOf(t, r.sid, id, "shell", "uname", ""))
	}
	r.emitAll(r.requests.permissionReply(t.Context(),
		event.PermissionReply{RequestID: "per_1", Decision: event.ReplyDecisionAllowOnce}))
	if got := r.said(t); len(got) != 1 || !r.requests.settling {
		t.Fatalf("sent %v, settling %v, want per_1 alone and its reply settling", got, r.requests.settling)
	}
	r.pendingRequests(t.Context(), time.Hour)
	if got := r.said(t); len(got) != 0 {
		t.Errorf("sent %v with the lists unread, want nothing", got)
	}
	r.pendingRequests(t.Context(), time.Hour)
	if len(r.out) != 1 {
		t.Fatalf("%d drafts once the lists were read, want the waiting prompt", len(r.out))
	}
	if p := permissionRequested(t, <-r.out); p.RequestID != "per_3" {
		t.Errorf("shown %s, want per_3: per_2 is gone", p.RequestID)
	}
}

// A prompt raised in a stream break is known from the pending lists alone: they are asked for until they were read,
// however often that fails.
func TestPendingRequests_askedForUntilRead(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		const sid, perms = "ses_s1", "/api/session/ses_s1/permission"
		s := newStuckServe(t)
		s.answers = map[string]string{
			"/api/session/" + sid + "/message": `{"data":[{"id":"` + promptID("m1") + `","type":"user"}]}`,
			"/api/session/active":              `{"data":{"` + sid + `":{"type":"running"}}}`,
			perms:                              `{`, // no list: the read fails
		}
		out, send, stop := s.start()
		defer stop()
		w := <-s.streams
		s.push(w, "server.connected", nil)
		send("m1", event.CmdMessageSend, event.MessageSend{MessageID: "m1", Text: "go"})
		s.push(w, "session.execution.started", map[string]any{"sessionID": sid})
		s.push(w, "session.inbox.delivered", map[string]any{"sessionID": sid, "inboxID": promptID("m1")})
		_ = w.Close()
		s.push(<-s.streams, "server.connected", nil)
		time.Sleep(10 * time.Minute)
		synctest.Wait()
		for len(out) > 0 {
			if d := <-out; d.Kind == event.KindPermissionRequested || d.Kind == event.KindTurnEnded {
				t.Fatalf("%s with the list unread", d.Kind)
			}
		}
		s.answers[perms] = `{"data":[{"id":"per_1","action":"shell","resources":["uname"]}]}`
		// A command that does nothing: taking it orders the new answer before the loop's next read of it.
		send("c1", event.CmdMessageRemove, event.MessageRemove{MessageID: "none"})
		time.Sleep(maxReconnect)
		synctest.Wait()
		if len(out) != 1 {
			t.Fatalf("%d drafts once the list can be read, want the prompt", len(out))
		}
		if p := permissionRequested(t, <-out); p.RequestID != "per_1" {
			t.Errorf("shown %s, want per_1", p.RequestID)
		}
	})
}

// A server that takes the calls and answers none holds the loop only for a moment per read of the pending lists, however
// many subagents there are: a frame behind it is handled, and the lists are still asked for again.
func TestPendingRequests_unansweredRetryIsShort(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		const sid = "ses_s1"
		s := newStuckServe(t)
		s.answers = map[string]string{
			"/api/session/" + sid + "/message": `{"data":[{"id":"` + promptID("m1") + `","type":"user"}]}`,
			"/api/session/active": `{"data":{"` + sid + `":{"type":"running"},"ses_a":{"type":"running"},` +
				`"ses_b":{"type":"running"},"ses_c":{"type":"running"}}}`,
			"/api/session/" + sid + "/form": `{`, // no list: the catch-up's read fails
			"/api/info":                     `{"pid":1}`,
		}
		out, send, stop := s.start()
		defer stop()
		w := <-s.streams
		s.push(w, "server.connected", nil)
		send("m1", event.CmdMessageSend, event.MessageSend{MessageID: "m1", Text: "go"})
		s.push(w, "session.execution.started", map[string]any{"sessionID": sid})
		s.push(w, "session.inbox.delivered", map[string]any{"sessionID": sid, "inboxID": promptID("m1")})
		for _, child := range []string{"ses_a", "ses_b", "ses_c"} {
			s.startChild(w, sid, child)
		}
		_ = w.Close()
		w = <-s.streams
		s.push(w, "server.connected", nil)
		for len(out) > 0 {
			<-out
		}

		s.stuck.Store(true)
		for range 60 {
			if s.held.Load() > 0 {
				break
			}
			time.Sleep(time.Second)
		}
		s.push(w, "permission.asked", map[string]any{"sessionID": sid, "id": "per_1", "action": "shell",
			"resources": []string{"uname"}})
		if s.held.Load() == 0 || len(out) > 0 {
			t.Fatalf("%d calls held, %d drafts: the read does not hold the loop", s.held.Load(), len(out))
		}
		time.Sleep(10 * time.Second)
		synctest.Wait()
		if len(out) != 1 {
			t.Fatalf("%d drafts behind the unanswered read, want the prompt", len(out))
		}
		if p := permissionRequested(t, <-out); p.RequestID != "per_1" {
			t.Errorf("shown %s, want per_1", p.RequestID)
		}
		held := s.held.Load()
		time.Sleep(2 * maxReconnect)
		synctest.Wait()
		if s.held.Load() == held {
			t.Error("the lists were not asked for again")
		}
	})
}

// A shown prompt the server settles without this code: a rule or another prompt's "always". The owner's view closes
// it as expired and the waiting one takes its place.
func TestRequests_shownAnsweredElsewhere(t *testing.T) {
	t.Parallel()
	r := &fakeReplier{}
	q := newRequests(r, nil)
	if drafts := q.frame(t.Context(), askedFrame(t, "per_1", "uname", ""), true); len(drafts) != 1 {
		t.Fatalf("%d drafts, want the first shown", len(drafts))
	}
	q.frame(t.Context(), askedFrame(t, "per_2", "whoami", ""), true)
	drafts := q.frame(t.Context(), repliedFrame(t, "per_1", "always"), true)
	if len(drafts) != 2 {
		t.Fatalf("%d drafts, want the expiration and the next request", len(drafts))
	}
	if id, verdict := resolvedID(t, drafts[0]); id != "per_1" || verdict != "expired" {
		t.Errorf("resolution %s/%s, want per_1 expired", id, verdict)
	}
	if got := permissionRequested(t, drafts[1]); got.RequestID != "per_2" || got.Command != "whoami" {
		t.Errorf("next request %+v, want per_2", got)
	}
	if len(r.calls) != 0 {
		t.Errorf("calls %+v, want none: the server settled it", r.calls)
	}

	// The same for a request still waiting: it leaves the queue without a draft, so it is never shown after the
	// requests before it settle. per_2 is still shown here, so per_3 and per_4 wait behind it.
	if drafts := q.frame(t.Context(), askedFrame(t, "per_3", "uname", ""), true); len(drafts) != 0 {
		t.Errorf("%d drafts for a second waiting request, want none", len(drafts))
	}
	q.frame(t.Context(), askedFrame(t, "per_4", "whoami", ""), true)
	if drafts := q.frame(t.Context(), repliedFrame(t, "per_4", "always"), true); len(drafts) != 0 {
		t.Errorf("%d drafts for a waiting request's reply, want none", len(drafts))
	}
	if len(q.queue) != 1 || q.queue[0].id != "per_3" || q.shown == nil || q.shown.id != "per_2" {
		t.Errorf("shown %+v, %d queued, want per_2 shown and per_3 waiting", q.shown, len(q.queue))
	}
	// A reply for the other kind of request settles nothing and takes nothing away.
	if drafts := q.questionReply(t.Context(), event.QuestionReply{RequestID: "per_2"}); len(drafts) != 0 {
		t.Errorf("%d drafts for a question.reply about a permission, want none", len(drafts))
	}
	if q.shown == nil || q.shown.id != "per_2" {
		t.Errorf("shown %+v, want per_2 kept", q.shown)
	}
}

// A deny carries the owner's note to the agent.
func TestRequests_denyWithMessage(t *testing.T) {
	t.Parallel()
	r := &fakeReplier{}
	q := newRequests(r, nil)
	q.frame(t.Context(), askedFrame(t, "per_1", "rm -rf x", ""), true)
	drafts := q.permissionReply(t.Context(), event.PermissionReply{RequestID: "per_1",
		Decision: event.ReplyDecisionDeny, Message: "not this repo"})
	if len(drafts) != 0 {
		t.Errorf("%d drafts, want none", len(drafts))
	}
	want := replyCall{kind: "permission", id: "per_1", decision: "reject", message: "not this repo"}
	if len(r.calls) != 1 || !reflect.DeepEqual(r.calls[0], want) {
		t.Errorf("calls %+v, want %+v", r.calls, want)
	}
}

// A question answered with text only sends the text, one answered with an option and a text sends both; one the host
// answered with neither is withdrawn; a field that takes several values gets the list, the typed text included.
func TestRequests_questionAnswers(t *testing.T) {
	t.Parallel()
	t.Run("free text", func(t *testing.T) {
		r := &fakeReplier{}
		q := newRequests(r, nil)
		q.frame(t.Context(), questionForm(t, "q0", "Mode", "Which mode?", "", "A", "B"), true)
		q.questionReply(t.Context(), event.QuestionReply{RequestID: "frm_1",
			Answers: []event.Answer{{QuestionID: "q0", Text: "whatever"}}})
		want := map[string]any{"q0": "whatever"}
		if len(r.calls) != 1 || !reflect.DeepEqual(r.calls[0].answer, want) {
			t.Errorf("calls %+v, want %v", r.calls, want)
		}
	})
	t.Run("declined withdraws despite answers", func(t *testing.T) {
		r := &fakeReplier{}
		q := newRequests(r, nil)
		q.frame(t.Context(), questionForm(t, "q0", "Mode", "Which mode?", "", "fast", "safe"), true)
		q.questionReply(t.Context(), event.QuestionReply{RequestID: "frm_1", Declined: true,
			Answers: []event.Answer{{QuestionID: "q0", OptionIds: []string{"fast"}}}, Text: "go"})
		want := replyCall{kind: "withdraw", id: "frm_1"}
		if len(r.calls) != 1 || !reflect.DeepEqual(r.calls[0], want) {
			t.Errorf("calls %+v, want %+v", r.calls, want)
		}
	})
	t.Run("option and text", func(t *testing.T) {
		r := &fakeReplier{}
		q := newRequests(r, nil)
		q.frame(t.Context(), questionForm(t, "q0", "Mode", "Which mode?", "", "TRUNCATE", "PASSIVE"), true)
		q.questionReply(t.Context(), event.QuestionReply{RequestID: "frm_1",
			Answers: []event.Answer{{QuestionID: "q0", OptionIds: []string{"PASSIVE"}, Text: "but only at night"}}})
		// The field takes one value, and the agent gets the option and what the owner added to it.
		want := map[string]any{"q0": "PASSIVE: but only at night"}
		if len(r.calls) != 1 || !reflect.DeepEqual(r.calls[0].answer, want) {
			t.Errorf("calls %+v, want %v", r.calls, want)
		}
	})
	t.Run("empty answer withdraws", func(t *testing.T) {
		r := &fakeReplier{}
		q := newRequests(r, nil)
		q.frame(t.Context(), questionForm(t, "q0", "Mode", "Which mode?", "", "A", "B"), true)
		q.questionReply(t.Context(), event.QuestionReply{RequestID: "frm_1",
			Answers: []event.Answer{{QuestionID: "q0"}}})
		// Neither an option nor text nor a composer text: nothing to send, so the form goes unanswered.
		want := replyCall{kind: "withdraw", id: "frm_1"}
		if len(r.calls) != 1 || !reflect.DeepEqual(r.calls[0], want) {
			t.Errorf("calls %+v, want %+v", r.calls, want)
		}
	})
	t.Run("several values", func(t *testing.T) {
		r := &fakeReplier{}
		q := newRequests(r, nil)
		// Only a string field was measured; an array field is what takes several values.
		q.frame(t.Context(), questionForm(t, "q1", "Tags", "Which tags?", "array", "a", "b"), true)
		q.questionReply(t.Context(), event.QuestionReply{RequestID: "frm_1",
			Answers: []event.Answer{{QuestionID: "q1", OptionIds: []string{"a", "b"}, Text: "own"}}})
		want := map[string]any{"q1": []string{"a", "b", "own"}}
		if len(r.calls) != 1 || !reflect.DeepEqual(r.calls[0].answer, want) {
			t.Errorf("calls %+v, want %v", r.calls, want)
		}
	})
}

// Without a turn nothing may be shown: a prompt is refused and a form withdrawn at once, and the owner seeing
// nothing is the point.
func TestRequests_outsideATurn(t *testing.T) {
	t.Parallel()
	r := &fakeReplier{}
	q := newRequests(r, nil)
	if drafts := q.frame(t.Context(), askedFrame(t, "per_1", "uname", ""), false); len(drafts) != 0 {
		t.Errorf("%d drafts without a turn, want none", len(drafts))
	}
	if drafts := q.frame(t.Context(), questionForm(t, "q0", "Mode", "Which mode?", ""), false); len(drafts) != 0 {
		t.Errorf("%d drafts without a turn, want none", len(drafts))
	}
	want := []replyCall{{kind: "permission", id: "per_1", decision: "reject"},
		{kind: "withdraw", id: "frm_1"}}
	if !reflect.DeepEqual(r.calls, want) {
		t.Errorf("calls %+v, want %+v", r.calls, want)
	}
	// The server's reply frames for them are our own doing and change nothing.
	if drafts := q.frame(t.Context(), repliedFrame(t, "per_1", "reject"), true); len(drafts) != 0 {
		t.Errorf("%d drafts for the refusal's reply, want none", len(drafts))
	}

	// A secret request refused this way carries no message either: the owner never saw it.
	r = &fakeReplier{}
	q = newRequests(r, nil)
	if drafts := q.frame(t.Context(), secretFrame(requestSID), false); len(drafts) != 0 {
		t.Errorf("%d drafts for a secret without a turn, want none", len(drafts))
	}
	want = []replyCall{{kind: "permission", id: "per_secret", decision: "reject"}}
	if !reflect.DeepEqual(r.calls, want) {
		t.Errorf("secret calls %+v, want %+v", r.calls, want)
	}
}

// secretFrame is a request_secret prompt as opencode 2.4.4 sends it, from the session sid.
func secretFrame(sid string) Envelope {
	return Envelope{Type: "permission.asked", SessionID: sid, Data: json.RawMessage(`{"id":"per_secret",` +
		`"sessionID":"` + sid + `","action":"flow_request_secret","resources":["*"],"save":["*"],` +
		`"metadata":{"input":{"name":"github-token","purpose":"push the release branch"}},` +
		`"source":{"type":"tool","messageID":"msg_1","id":"call_secret"}}`)}
}

// A request_secret prompt is a secret request: the tool is the action, the input the frame's metadata.input (what the
// owner decides on), and it can never be allowed "always", whatever save offers. A subagent's prompt is the same
// request, held for the child's session.
func TestRequests_secret(t *testing.T) {
	t.Parallel()
	for _, sid := range []string{requestSID, "ses_child"} {
		t.Run(sid, func(t *testing.T) {
			// The turn holds the call under another name: the secret request still names the action.
			q := newRequests(&fakeReplier{}, func(string) (string, json.RawMessage, bool) {
				return "execute", json.RawMessage(`{"code":"tools.flow.request_secret()"}`), true
			})
			drafts := q.frame(t.Context(), secretFrame(sid), true)
			if len(drafts) != 1 {
				t.Fatalf("%d drafts, want one", len(drafts))
			}
			got := permissionRequested(t, drafts[0])
			want := event.PermissionRequested{RequestID: "per_secret", ToolID: "call_secret",
				Tool: "flow_request_secret", Kind: event.PermissionKindSecret, Cwd: "/home/flow/work/.sessions/wal",
				Mode:  event.PermissionModeAuto,
				Input: json.RawMessage(`{"name":"github-token","purpose":"push the release branch"}`)}
			if !reflect.DeepEqual(got, want) {
				t.Errorf("request = %+v, want %+v", got, want)
			}
			if q.shown == nil || q.shown.sid != sid {
				t.Errorf("shown %+v, want the request held for session %s", q.shown, sid)
			}
		})
	}
}

// The event's input is the validated name and purpose alone: whatever else the frame's input carries stays out, and
// a purpose of exactly 1000 characters is taken whole.
func TestRequests_secretInputNameAndPurposeOnly(t *testing.T) {
	t.Parallel()
	purpose := strings.Repeat("ä", 1000)
	q := newRequests(&fakeReplier{}, nil)
	drafts := q.frame(t.Context(), Envelope{Type: "permission.asked", SessionID: requestSID,
		Data: json.RawMessage(`{"id":"per_secret","sessionID":"` + requestSID + `","action":"flow_request_secret",` +
			`"resources":["*"],"metadata":{"input":{"purpose":"` + purpose + `","extra":{"x":1},"name":"gh-token"}},` +
			`"source":{"type":"tool","messageID":"msg_1","id":"call_secret"}}`)}, true)
	if len(drafts) != 1 {
		t.Fatalf("%d drafts, want one", len(drafts))
	}
	got := permissionRequested(t, drafts[0])
	want := `{"name":"gh-token","purpose":"` + purpose + `"}`
	if string(got.Input) != want {
		t.Errorf("input %d bytes, want the %d of name and purpose alone", len(got.Input), len(want))
	}
}

// planFrame is a propose_plan prompt with that input, from the session sid.
func planFrame(sid, input string) Envelope {
	return Envelope{Type: "permission.asked", SessionID: sid, Data: json.RawMessage(`{"id":"per_plan",` +
		`"sessionID":"` + sid + `","action":"flow_propose_plan","resources":["*"],"save":["*"],` +
		`"metadata":{"input":` + input + `},"source":{"type":"tool","messageID":"msg_1","id":"call_execute"}}`)}
}

// A propose_plan prompt nobody can approve is rejected at once with what the agent should do, and neither it nor the
// server's frame for that reply becomes an event.
func TestRequests_planRefused(t *testing.T) {
	t.Parallel()
	const plan = `{"plan":"# Plan"}`
	for _, tc := range []struct {
		name  string
		mode  event.PermissionMode
		sid   string
		input string
		live  bool
		want  string
	}{
		{"no plan", event.PermissionModePlan, requestSID, `{}`, true, "Give the whole plan in `plan`."},
		{"blank plan", event.PermissionModePlan, requestSID, `{"plan":" \n"}`, true, "Give the whole plan in `plan`."},
		{"auto, no turn", event.PermissionModeAuto, requestSID, plan, false,
			"No turn is open for a plan request. End your turn."},
		{"subagent", event.PermissionModePlan, "ses_child", plan, true,
			"Only the session itself proposes a plan, not a subagent: hand your result back."},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := &fakeReplier{}
			q := newRequests(r, nil)
			q.modes = func() (event.PermissionMode, event.PermissionMode) { return tc.mode, "" }
			if drafts := q.frame(t.Context(), planFrame(tc.sid, tc.input), tc.live); len(drafts) != 0 {
				t.Errorf("%d drafts, want none", len(drafts))
			}
			want := replyCall{kind: "permission", id: "per_plan", decision: "reject", message: tc.want}
			if len(r.calls) != 1 || !reflect.DeepEqual(r.calls[0], want) || r.sids[0] != tc.sid {
				t.Errorf("calls %+v on %v, want %+v on %s", r.calls, r.sids, want, tc.sid)
			}
			if drafts := q.frame(t.Context(), repliedFrame(t, "per_plan", "reject"), true); len(drafts) != 0 {
				t.Errorf("%d drafts for our own reply frame, want none", len(drafts))
			}
		})
	}
}

// declinedText is what the agent hears for a secret request that ends without a value.
const declinedText = "The secret request was declined. Continue without it or stop; do not ask for it in chat."

// "Allow always" on a secret is sent as once: no rule is saved, so the next call asks again. The owner's rejection
// tells the agent not to ask in chat, after the owner's note if there is one; an unknown decision rejects the same way.
func TestRequests_secretReply(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		decision event.ReplyDecision
		message  string
		want     replyCall
	}{
		{"always", event.ReplyDecisionAllowAlways, "not now",
			replyCall{kind: "permission", id: "per_secret", decision: "once"}},
		{"once", event.ReplyDecisionAllowOnce, "not now",
			replyCall{kind: "permission", id: "per_secret", decision: "once"}},
		{"deny with note", event.ReplyDecisionDeny, "not now",
			replyCall{kind: "permission", id: "per_secret", decision: "reject",
				message: "not now\n\n" + declinedText}},
		{"deny", event.ReplyDecisionDeny, "",
			replyCall{kind: "permission", id: "per_secret", decision: "reject", message: declinedText}},
		{"unknown", event.ReplyDecision("maybe"), "",
			replyCall{kind: "permission", id: "per_secret", decision: "reject", message: declinedText}},
		{"unknown with note", event.ReplyDecision("maybe"), "not now",
			replyCall{kind: "permission", id: "per_secret", decision: "reject",
				message: "not now\n\n" + declinedText}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := &fakeReplier{}
			q := newRequests(r, nil)
			q.frame(t.Context(), secretFrame(requestSID), true)
			q.permissionReply(t.Context(), event.PermissionReply{RequestID: "per_secret", Decision: tc.decision,
				Message: tc.message})
			if len(r.calls) != 1 || !reflect.DeepEqual(r.calls[0], tc.want) {
				t.Errorf("calls %+v, want %+v", r.calls, tc.want)
			}
		})
	}
}

// A request frame whose fields do not decode is still one the agent waits on: its id is read on its own and the
// request settled by it — a permission rejected, a form withdrawn — so nothing hangs, and nothing of the frame is
// shown to the owner. A frame without a readable id cannot be answered and is dropped.
func TestRequests_unreadableRequestFrames(t *testing.T) {
	t.Parallel()
	t.Run("permission", func(t *testing.T) {
		r := &fakeReplier{}
		q := newRequests(r, nil)
		e := frameOf(t, "permission.asked", map[string]any{
			"id": "per_1", "sessionID": requestSID, "action": "shell", "resources": []string{"uname"},
			// The save list holds objects where the prompt keeps the rule strings it may remember.
			"save":   []map[string]any{{"pattern": "*"}},
			"source": map[string]any{"type": "tool", "messageID": "msg_1", "id": "call_1"},
		})
		e.SessionID = requestSID
		if drafts := q.frame(t.Context(), e, true); len(drafts) != 0 {
			t.Errorf("%d drafts, want none", len(drafts))
		}
		want := []replyCall{{kind: "permission", id: "per_1", decision: "reject"}}
		if !reflect.DeepEqual(r.calls, want) {
			t.Errorf("calls %+v, want %+v", r.calls, want)
		}
		if q.shown != nil {
			t.Errorf("shown %+v, want nothing", q.shown)
		}
	})
	t.Run("form", func(t *testing.T) {
		r := &fakeReplier{}
		q := newRequests(r, nil)
		e := frameOf(t, "form.created", map[string]any{"form": map[string]any{
			"id": "frm_1", "sessionID": requestSID, "title": "Questions",
			"metadata": map[string]any{"kind": "question"},
			// A numeric option value is where the form keeps the string an answer names it by.
			"fields": []map[string]any{{"key": "q0", "title": "Mode", "type": "string",
				"options": []map[string]any{{"value": 1, "label": "A"}}}},
		}})
		if drafts := q.frame(t.Context(), e, true); len(drafts) != 0 {
			t.Errorf("%d drafts, want none", len(drafts))
		}
		want := []replyCall{{kind: "withdraw", id: "frm_1"}}
		if !reflect.DeepEqual(r.calls, want) {
			t.Errorf("calls %+v, want %+v", r.calls, want)
		}
		if q.shown != nil {
			t.Errorf("shown %+v, want nothing", q.shown)
		}
	})
	t.Run("no readable id", func(t *testing.T) {
		r := &fakeReplier{}
		q := newRequests(r, nil)
		e := frameOf(t, "permission.asked", map[string]any{
			"action": "shell", "save": []map[string]any{{"pattern": "*"}}})
		if drafts := q.frame(t.Context(), e, true); len(drafts) != 0 {
			t.Errorf("%d drafts, want none", len(drafts))
		}
		if len(r.calls) != 0 {
			t.Errorf("calls %+v, want none: there is nothing to answer", r.calls)
		}
	})
}

// A request refused outside a turn still waits when the refusal did not arrive: a question that comes again with a turn
// open is shown instead of taken for settled.
func TestRequests_refusalLost(t *testing.T) {
	t.Parallel()
	t.Run("question", func(t *testing.T) {
		r := &fakeReplier{fail: 1}
		q := newRequests(r, nil)
		form := questionForm(t, "q0", "Which one?", "", "string", "o1")
		if drafts := q.frame(t.Context(), form, false); len(drafts) != 0 {
			t.Errorf("%d drafts, want none", len(drafts))
		}
		if drafts := q.frame(t.Context(), form, true); len(drafts) != 1 || drafts[0].Kind != event.KindQuestionAsked {
			t.Errorf("the same form with a turn open: %v, want it shown", drafts)
		}
	})
}

// A pending question form of a run this life has taken up is its own: the pending list of a reconnect must not take
// it away from the owner, and one answered here is settled already. One this code never saw is an earlier host's and
// goes.
func TestPendingForm_keepsWhatThisLifeShows(t *testing.T) {
	t.Parallel()
	element := func(id string) json.RawMessage {
		b, _ := json.Marshal(map[string]any{"id": id, "metadata": map[string]any{"kind": "question"}})
		return b
	}
	ask := func(t *testing.T, q *requests) {
		t.Helper()
		if ds := q.frame(t.Context(), questionForm(t, "q0", "Which one?", "", "string", "o1"), true); len(ds) != 1 ||
			ds[0].Kind != event.KindQuestionAsked {
			t.Fatalf("form.created: %v", ds)
		}
	}
	t.Run("shown here", func(t *testing.T) {
		r := &fakeReplier{}
		q := newRequests(r, nil)
		ask(t, q)
		handled, err := q.pendingForm(t.Context(), requestSID, element("frm_1"), true)
		if handled || err != nil {
			t.Errorf("a form this code shows: handled %v, %v", handled, err)
		}
		if len(r.calls) != 0 {
			t.Errorf("calls %+v, want none: the form stays open for the owner", r.calls)
		}
		if ds := q.frame(t.Context(), questionForm(t, "q0", "Which one?", "", "string", "o1"), true); len(ds) != 0 {
			t.Errorf("the same form again: %v, want no second card", ds)
		}
	})
	t.Run("answered here", func(t *testing.T) {
		r := &fakeReplier{}
		q := newRequests(r, nil)
		ask(t, q)
		q.questionReply(t.Context(), event.QuestionReply{RequestID: "frm_1",
			Answers: []event.Answer{{QuestionID: "q0", OptionIds: []string{"o1"}}}})
		handled, err := q.pendingForm(t.Context(), requestSID, element("frm_1"), true)
		if !handled || err != nil {
			t.Errorf("a form answered here: handled %v, %v", handled, err)
		}
		if !reflect.DeepEqual(r.calls, []replyCall{{kind: "form", id: "frm_1",
			answer: map[string]any{"q0": "o1"}}}) {
			t.Errorf("calls %+v, want the reply alone", r.calls)
		}
	})
	t.Run("of an earlier host, the first withdrawal lost", func(t *testing.T) {
		r := &fakeReplier{fail: 1}
		q := newRequests(r, nil)
		if handled, err := q.pendingForm(t.Context(), requestSID, element("frm_1"), true); !handled || err == nil {
			t.Errorf("a withdrawal that failed: handled %v, %v, want it to say the form still waits", handled, err)
		}
		for range 2 {
			if handled, err := q.pendingForm(t.Context(), requestSID, element("frm_1"), true); !handled || err != nil {
				t.Errorf("read again: handled %v, %v", handled, err)
			}
		}
		withdraw := replyCall{kind: "withdraw", id: "frm_1"}
		if !reflect.DeepEqual(r.calls, []replyCall{withdraw, withdraw}) {
			t.Errorf("calls %+v, want the withdrawal tried again, and no more once it arrived", r.calls)
		}
	})
}
