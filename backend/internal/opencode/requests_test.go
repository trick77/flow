package opencode

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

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

// A secret request's name is valid as contract/fixtures/names.jsonl says; the sidecar's suite checks the same lines.
func TestSecretRequestNames(t *testing.T) {
	for _, c := range contractfixture.Lines[contractfixture.Name](t, "names.jsonl") {
		input, err := json.Marshal(map[string]string{"name": c.In, "purpose": "p"})
		if err != nil {
			t.Fatal(err)
		}
		if _, _, ok := secretInput(input); ok != c.Out {
			t.Errorf("%s: name %q taken %t, want %t", c.Case, c.In, ok, c.Out)
		}
	}
}

const requestFixture = "../../../contract/fixtures/opencode/request-turn.sse"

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

// requestFrames is the recorded turn's frames, read through the stream as the run reads them.
func requestFrames(t *testing.T) []Envelope {
	t.Helper()
	b, err := os.ReadFile(filepath.Clean(requestFixture))
	if err != nil {
		t.Fatal(err)
	}
	return collect(t, openStream(t, string(b)))
}

// fixtureTools is the fixture's memory of its tool calls: the name from the frame that started a call and the input
// from the one that called it.
func fixtureTools(t *testing.T) func(string) (string, json.RawMessage, bool) {
	t.Helper()
	names := map[string]string{}
	inputs := map[string]json.RawMessage{}
	for _, e := range requestFrames(t) {
		switch e.Type {
		case "session.tool.input.started":
			var d struct {
				ID   string `json:"id"`
				Name string `json:"name"`
			}
			_ = json.Unmarshal(e.Data, &d)
			names[d.ID] = d.Name
		case "session.tool.called":
			var d struct {
				ID    string          `json:"id"`
				Input json.RawMessage `json:"input"`
			}
			_ = json.Unmarshal(e.Data, &d)
			inputs[d.ID] = d.Input
		}
	}
	return func(id string) (string, json.RawMessage, bool) {
		name, ok := names[id]
		if !ok {
			return "", nil, false
		}
		return name, inputs[id], true
	}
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

// questionAsked decodes a draft as the question the owner would see.
func questionAsked(t *testing.T, d event.EventDraft) event.QuestionAsked {
	t.Helper()
	if d.Kind != event.KindQuestionAsked {
		t.Fatalf("draft kind %s, want question.asked", d.Kind)
	}
	var p event.QuestionAsked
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

// The recorded turn: two writes ask for permission at once, the first is shown and the second waits; the owner allows
// the first "always", and the server's answered frames then settle the second while it still waits, so it is never
// shown. Later the question tool's form arrives and the owner answers it with an option.
func TestRequestsRecordedTurn(t *testing.T) {
	t.Parallel()
	frames := requestFrames(t)
	// The file's order: asked(todo.md), asked(hello.txt), replied(todo.md, always), replied(hello.txt, always),
	// then the form and its answer. Nothing is denied, so the failing shell command prompts nobody.
	byType := func(typ string) []Envelope {
		var out []Envelope
		for _, e := range frames {
			if e.Type == typ {
				out = append(out, e)
			}
		}
		return out
	}
	asked, replied, forms := byType("permission.asked"), byType("permission.replied"), byType("form.created")
	if len(asked) != 2 || len(replied) != 2 || len(forms) != 1 {
		t.Fatalf("%d asked, %d replied, %d forms", len(asked), len(replied), len(forms))
	}
	r := &fakeReplier{}
	q := newRequests(r, fixtureTools(t))

	drafts := q.frame(t.Context(), asked[0], true)
	if len(drafts) != 1 {
		t.Fatalf("%d drafts for the first prompt, want one", len(drafts))
	}
	first := permissionRequested(t, drafts[0])
	input := first.Input
	first.Input = nil
	want := event.PermissionRequested{
		RequestID: first.RequestID, ToolID: "call_00_xdkvEW0c3vMtEaEuqaY32971", Tool: "write",
		Kind: event.PermissionKindWrite, Path: "todo.md", Cwd: "/home/flow/work/.sessions/wal",
		Mode: event.PermissionModeAuto, CanAlwaysAllow: true,
	}
	if !reflect.DeepEqual(first, want) {
		t.Errorf("first request = %+v, want %+v", first, want)
	}
	if len(input) == 0 || string(input) == "null" {
		t.Errorf("input = %s, want the write call's arguments", input)
	}
	first.Input = input
	if drafts := q.frame(t.Context(), asked[1], true); len(drafts) != 0 {
		t.Errorf("%d drafts for the second prompt, want none while the first is shown", len(drafts))
	}

	// The "always" answer to the first: one call, and nothing shown yet. The server's answered frames come first,
	// and the second prompt is one of the ones that answer settled.
	drafts = q.permissionReply(t.Context(), event.PermissionReply{RequestID: first.RequestID,
		Decision: event.ReplyDecisionAllowAlways})
	if len(r.calls) != 1 || r.calls[0].decision != "always" || r.calls[0].id != first.RequestID {
		t.Errorf("calls %+v, want one always for the first", r.calls)
	}
	if len(drafts) != 0 {
		t.Errorf("%d drafts after the reply, want none while it settles (%+v)", len(drafts), drafts)
	}

	// Our own reply arriving back changes nothing; the second prompt's frame settles it while it still waits, so the
	// owner never sees it.
	if drafts := q.frame(t.Context(), replied[0], true); len(drafts) != 0 {
		t.Errorf("%d drafts for our own reply, want none", len(drafts))
	}
	if drafts := q.frame(t.Context(), replied[1], true); len(drafts) != 0 {
		t.Errorf("%d drafts for the settled prompt, want none", len(drafts))
	}
	if len(q.queue) != 0 || q.shown != nil {
		t.Errorf("state after the answers: shown %+v, %d queued, want both gone", q.shown, len(q.queue))
	}
	// The first frame after them ends the settling; nothing waits anymore.
	if drafts := q.settle(); len(drafts) != 0 {
		t.Errorf("%d drafts from the settle, want none", len(drafts))
	}
	if q.settling {
		t.Error("still settling after the turn's next frame")
	}

	drafts = q.frame(t.Context(), forms[0], true)
	if len(drafts) != 1 {
		t.Fatalf("%d drafts for the form, want one", len(drafts))
	}
	question := questionAsked(t, drafts[0])
	if len(question.Questions) != 1 {
		t.Fatalf("%d questions, want one", len(question.Questions))
	}
	only := question.Questions[0]
	if only.ID != "q0" || only.Header != "Checkpoint mode" || only.Text != "Which checkpoint mode do you want?" {
		t.Errorf("question %+v", only)
	}
	var labels []string
	for _, o := range only.Options {
		labels = append(labels, o.ID+"/"+o.Label)
	}
	if want := []string{"TRUNCATE/TRUNCATE", "PASSIVE/PASSIVE"}; !reflect.DeepEqual(labels, want) {
		t.Errorf("options %v, want %v", labels, want)
	}
	if question.ToolID != "call_00_ET_9YvB17FetVkoEOpSlF0A2936" {
		t.Errorf("tool id %q", question.ToolID)
	}

	drafts = q.questionReply(t.Context(), event.QuestionReply{RequestID: question.RequestID,
		Answers: []event.Answer{{QuestionID: "q0", OptionIds: []string{"PASSIVE"}}}})
	if len(drafts) != 0 {
		t.Errorf("%d drafts after the answer, want none", len(drafts))
	}
	if n := len(r.calls); n != 2 || r.calls[1].kind != "form" ||
		!reflect.DeepEqual(r.calls[1].answer, map[string]any{"q0": "PASSIVE"}) {
		t.Errorf("calls %+v, want the form answered q0=PASSIVE", r.calls)
	}
	if drafts := q.frame(t.Context(), frameOf(t, "form.replied", map[string]any{"id": question.RequestID,
		"sessionID": requestSID, "answer": map[string]any{"q0": "PASSIVE"}}), true); len(drafts) != 0 {
		t.Errorf("%d drafts for our own form reply, want none", len(drafts))
	}
	if q.shown != nil || len(q.queue) != 0 || len(q.replied) != 0 {
		t.Errorf("state left: shown %+v, %d queued, %d replied", q.shown, len(q.queue), len(q.replied))
	}
}

// A prompt the answer did not settle waits through the settling and shows at the next frame of the turn.
func TestRequests_settledPromptShownAfterSettling(t *testing.T) {
	t.Parallel()
	r := &fakeReplier{}
	q := newRequests(r, nil)
	q.frame(t.Context(), askedFrame(t, "per_1", "uname", ""), true)
	q.frame(t.Context(), askedFrame(t, "per_2", "whoami", ""), true)
	if drafts := q.permissionReply(t.Context(), event.PermissionReply{RequestID: "per_1",
		Decision: event.ReplyDecisionAllowOnce}); len(drafts) != 0 {
		t.Errorf("%d drafts after the reply, want none while it settles", len(drafts))
	}
	// The answered frame of the replied call itself: the other prompt is not one it settled.
	if drafts := q.frame(t.Context(), repliedFrame(t, "per_1", "once"), true); len(drafts) != 0 {
		t.Errorf("%d drafts for our own reply, want none", len(drafts))
	}
	drafts := q.settle()
	if len(drafts) != 1 || permissionRequested(t, drafts[0]).RequestID != "per_2" {
		t.Fatalf("drafts from the settle %+v, want the waiting prompt", drafts)
	}
	if q.settling || q.shown == nil || q.shown.id != "per_2" {
		t.Errorf("state after the settle: settling %t, shown %+v", q.settling, q.shown)
	}
	// Nothing settles without a reply of this code.
	if drafts := q.settle(); len(drafts) != 0 {
		t.Errorf("%d drafts from a second settle, want none", len(drafts))
	}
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

// A deny carries the owner's note to the agent; a note is only sent with one.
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

	// Without a note, a prompt of another kind than secret is rejected with no message.
	r = &fakeReplier{}
	q = newRequests(r, nil)
	q.frame(t.Context(), askedFrame(t, "per_1", "rm -rf x", ""), true)
	q.permissionReply(t.Context(), event.PermissionReply{RequestID: "per_1", Decision: event.ReplyDecisionDeny})
	want = replyCall{kind: "permission", id: "per_1", decision: "reject"}
	if len(r.calls) != 1 || !reflect.DeepEqual(r.calls[0], want) {
		t.Errorf("calls %+v, want %+v", r.calls, want)
	}
}

// Only an explicit allow approves: a reply that names no decision, and one this code does not know, are both a
// rejection, so a host sending something unexpected can never grant anything.
func TestRequests_unknownDecisionRejects(t *testing.T) {
	t.Parallel()
	for _, decision := range []event.ReplyDecision{"", event.ReplyDecision("maybe")} {
		t.Run(string(decision), func(t *testing.T) {
			r := &fakeReplier{}
			q := newRequests(r, nil)
			q.frame(t.Context(), askedFrame(t, "per_1", "uname", ""), true)
			// A note that comes with an unknown decision is not sent for a prompt of another kind than secret.
			if drafts := q.permissionReply(t.Context(), event.PermissionReply{RequestID: "per_1",
				Decision: decision, Message: "not now"}); len(drafts) != 0 {
				t.Errorf("%d drafts, want none", len(drafts))
			}
			want := replyCall{kind: "permission", id: "per_1", decision: "reject"}
			if len(r.calls) != 1 || !reflect.DeepEqual(r.calls[0], want) {
				t.Errorf("calls %+v, want %+v", r.calls, want)
			}
		})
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
	t.Run("no answer withdraws", func(t *testing.T) {
		r := &fakeReplier{}
		q := newRequests(r, nil)
		q.frame(t.Context(), questionForm(t, "q0", "Mode", "Which mode?", ""), true)
		q.questionReply(t.Context(), event.QuestionReply{RequestID: "frm_1"})
		want := replyCall{kind: "withdraw", id: "frm_1"}
		if len(r.calls) != 1 || !reflect.DeepEqual(r.calls[0], want) {
			t.Errorf("calls %+v, want %+v", r.calls, want)
		}
	})
	t.Run("declined withdraws", func(t *testing.T) {
		r := &fakeReplier{}
		q := newRequests(r, nil)
		q.frame(t.Context(), questionForm(t, "q0", "Mode", "Which mode?", ""), true)
		q.questionReply(t.Context(), event.QuestionReply{RequestID: "frm_1", Declined: true})
		want := replyCall{kind: "withdraw", id: "frm_1"}
		if len(r.calls) != 1 || !reflect.DeepEqual(r.calls[0], want) {
			t.Errorf("calls %+v, want %+v", r.calls, want)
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

// The text typed in the composer instead of the options answers the form as a whole: every field the owner left
// empty takes it, and only a reply with neither answers nor text is the refusal that withdraws the form.
func TestRequests_composerText(t *testing.T) {
	t.Parallel()
	t.Run("text only", func(t *testing.T) {
		r := &fakeReplier{}
		q := newRequests(r, nil)
		q.frame(t.Context(), questionForm(t, "q0", "Mode", "Which mode?", "", "A", "B"), true)
		q.questionReply(t.Context(), event.QuestionReply{RequestID: "frm_1", Text: "only at night"})
		want := map[string]any{"q0": "only at night"}
		if len(r.calls) != 1 || r.calls[0].kind != "form" || !reflect.DeepEqual(r.calls[0].answer, want) {
			t.Errorf("calls %+v, want %v", r.calls, want)
		}
	})
	t.Run("text fills what an answer left empty", func(t *testing.T) {
		r := &fakeReplier{}
		q := newRequests(r, nil)
		q.frame(t.Context(), questionForm(t, "q0", "Mode", "Which mode?", "", "A", "B"), true)
		q.questionReply(t.Context(), event.QuestionReply{RequestID: "frm_1", Text: "only at night",
			Answers: []event.Answer{{QuestionID: "q0"}}})
		want := map[string]any{"q0": "only at night"}
		if len(r.calls) != 1 || !reflect.DeepEqual(r.calls[0].answer, want) {
			t.Errorf("calls %+v, want %v", r.calls, want)
		}
	})
	t.Run("neither answers nor text", func(t *testing.T) {
		r := &fakeReplier{}
		q := newRequests(r, nil)
		q.frame(t.Context(), questionForm(t, "q0", "Mode", "Which mode?", ""), true)
		q.questionReply(t.Context(), event.QuestionReply{RequestID: "frm_1"})
		want := replyCall{kind: "withdraw", id: "frm_1"}
		if len(r.calls) != 1 || !reflect.DeepEqual(r.calls[0], want) {
			t.Errorf("calls %+v, want %+v", r.calls, want)
		}
	})
}

// A tool call the turn does not remember leaves tool and kind to the action and carries no input.
func TestRequests_unknownToolCall(t *testing.T) {
	t.Parallel()
	q := newRequests(&fakeReplier{}, fixtureTools(t))
	drafts := q.frame(t.Context(), askedFrame(t, "per_1", "ls -la", "call_unknown"), true)
	if len(drafts) != 1 {
		t.Fatalf("%d drafts, want one", len(drafts))
	}
	got := permissionRequested(t, drafts[0])
	want := event.PermissionRequested{RequestID: "per_1", ToolID: "call_unknown", Tool: "shell",
		Kind: event.PermissionKindCommand, Command: "ls -la", Cwd: "/home/flow/work/.sessions/wal",
		Mode: event.PermissionModeAuto, CanAlwaysAllow: true}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("request = %+v, want %+v", got, want)
	}
}

// A prompt of a subagent's session names its action: the parent turn's tool memory must not describe it with a tool
// of its own, even when the subagent's call happens to carry an id the parent turn knows.
func TestRequests_childPromptToolUnknown(t *testing.T) {
	t.Parallel()
	// The parent turn knows this id as its write call.
	q := newRequests(&fakeReplier{}, fixtureTools(t))
	e := askedFrameOf(t, "ses_child", "per_1", "edit", "todo.md", "call_00_xdkvEW0c3vMtEaEuqaY32971")
	drafts := q.frame(t.Context(), e, true)
	if len(drafts) != 1 {
		t.Fatalf("%d drafts, want one", len(drafts))
	}
	got := permissionRequested(t, drafts[0])
	want := event.PermissionRequested{RequestID: "per_1", ToolID: "call_00_xdkvEW0c3vMtEaEuqaY32971",
		Tool: "edit", Kind: event.PermissionKindEdit, Path: "todo.md", Cwd: "/home/flow/work/.sessions/wal",
		Mode: event.PermissionModeAuto, CanAlwaysAllow: true}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("request = %+v, want %+v", got, want)
	}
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

// A form of another kind is nothing the owner is shown, and leaving it open would wait for an answer that cannot
// come. A form of another session never gets here: the adapter drops it (TestOtherSessionsDropped).
func TestRequests_formsOfOtherKinds(t *testing.T) {
	t.Parallel()
	r := &fakeReplier{}
	q := newRequests(r, nil)
	other := frameOf(t, "form.created", map[string]any{"form": map[string]any{"id": "frm_auth",
		"sessionID": requestSID, "metadata": map[string]any{"kind": "auth"}}})
	if drafts := q.frame(t.Context(), other, true); len(drafts) != 0 {
		t.Errorf("%d drafts for an auth form, want none", len(drafts))
	}
	want := []replyCall{{kind: "withdraw", id: "frm_auth"}}
	if !reflect.DeepEqual(r.calls, want) {
		t.Errorf("calls %+v, want %+v", r.calls, want)
	}
	if q.shown != nil {
		t.Errorf("shown %+v, want nothing", q.shown)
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

// A reply the server does not take is tried once more: the first call may have arrived without an answer. Only a
// second failure tells the owner; the next request waits through a settling reply and shows at once after a failed one.
func TestRequests_replyRetries(t *testing.T) {
	t.Parallel()
	t.Run("one failure is enough", func(t *testing.T) {
		r := &fakeReplier{fail: 1}
		q := newRequests(r, nil)
		q.frame(t.Context(), askedFrame(t, "per_1", "uname", ""), true)
		q.frame(t.Context(), askedFrame(t, "per_2", "whoami", ""), true)
		drafts := q.permissionReply(t.Context(), event.PermissionReply{RequestID: "per_1",
			Decision: event.ReplyDecisionAllowOnce})
		if len(drafts) != 0 {
			t.Errorf("drafts %+v, want none while the reply settles", drafts)
		}
		if len(r.calls) != 2 || r.calls[0].decision != "once" {
			t.Errorf("calls %+v, want the reply twice", r.calls)
		}
		if drafts := q.settle(); len(drafts) != 1 || permissionRequested(t, drafts[0]).RequestID != "per_2" {
			t.Errorf("drafts %+v, want the next request", drafts)
		}
	})
	t.Run("two failures are reported", func(t *testing.T) {
		r := &fakeReplier{fail: 2}
		q := newRequests(r, nil)
		q.frame(t.Context(), askedFrame(t, "per_1", "uname", ""), true)
		q.frame(t.Context(), askedFrame(t, "per_2", "whoami", ""), true)
		drafts := q.permissionReply(t.Context(), event.PermissionReply{RequestID: "per_1",
			Decision: event.ReplyDecisionAllowOnce})
		if len(drafts) != 2 {
			t.Fatalf("%d drafts, want the notice and the next request", len(drafts))
		}
		if drafts[0].Kind != event.KindNotice {
			t.Fatalf("first draft %s, want the notice", drafts[0].Kind)
		}
		var n event.Notice
		if err := json.Unmarshal(drafts[0].Data, &n); err != nil {
			t.Fatal(err)
		}
		if n.Code != "reply_failed" || n.Level != event.NoticeLevelError || n.Params["requestId"] != "per_1" {
			t.Errorf("notice %+v, want reply_failed for per_1", n)
		}
		if permissionRequested(t, drafts[1]).RequestID != "per_2" {
			t.Errorf("second draft %+v, want the next request", drafts[1])
		}
	})
}

// A new request frame ends what a reply was settling: the server sends its answered frames before a new prompt, so
// the prompt a tool now waits on is shown at once instead of waiting for a frame that may never come.
func TestRequests_newRequestEndsSettling(t *testing.T) {
	t.Parallel()
	r := &fakeReplier{}
	q := newRequests(r, nil)
	q.frame(t.Context(), askedFrame(t, "per_1", "uname", ""), true)
	if drafts := q.permissionReply(t.Context(), event.PermissionReply{RequestID: "per_1",
		Decision: event.ReplyDecisionAllowOnce}); len(drafts) != 0 {
		t.Fatalf("%d drafts after the reply, want none while it settles", len(drafts))
	}
	// Our own answered frame settles nothing and keeps the state.
	if drafts := q.frame(t.Context(), repliedFrame(t, "per_1", "once"), true); len(drafts) != 0 {
		t.Fatalf("%d drafts for our own reply, want none", len(drafts))
	}
	drafts := q.frame(t.Context(), askedFrame(t, "per_2", "uname", ""), true)
	if len(drafts) != 1 || permissionRequested(t, drafts[0]).RequestID != "per_2" {
		t.Fatalf("drafts %+v from the new request, want it shown at once", drafts)
	}
	if q.settling || q.shown == nil || q.shown.id != "per_2" {
		t.Errorf("settling %t, shown %+v, want per_2 shown and no settling", q.settling, q.shown)
	}
}

// A prompt that arrives while a reply settles is shown at its asked frame, and the answered frame behind it closes it
// as expired: the answer settled it before our own echo of the first reply reached us. Showing it here is accepted:
// hiding a prompt the tool waits on risks a turn that hangs, while an expiration is the resolution an adapter may
// write.
func TestRequests_shownThenSettledWhileSettling(t *testing.T) {
	t.Parallel()
	r := &fakeReplier{}
	q := newRequests(r, nil)
	q.frame(t.Context(), askedFrame(t, "per_1", "uname", ""), true)
	q.permissionReply(t.Context(), event.PermissionReply{RequestID: "per_1", Decision: event.ReplyDecisionAllowOnce})
	if drafts := q.frame(t.Context(), repliedFrame(t, "per_1", "once"), true); len(drafts) != 0 {
		t.Fatalf("%d drafts for our own reply, want none", len(drafts))
	}
	drafts := q.frame(t.Context(), askedFrame(t, "per_2", "whoami", ""), true)
	if len(drafts) != 1 || permissionRequested(t, drafts[0]).RequestID != "per_2" {
		t.Fatalf("drafts %+v for per_2, want it shown", drafts)
	}
	drafts = q.frame(t.Context(), repliedFrame(t, "per_2", "always"), true)
	if len(drafts) != 1 {
		t.Fatalf("%d drafts for per_2's answered frame, want its expiration", len(drafts))
	}
	if id, verdict := resolvedID(t, drafts[0]); id != "per_2" || verdict != "expired" {
		t.Errorf("resolution %s/%s, want per_2 expired", id, verdict)
	}
	if q.shown != nil || len(q.queue) != 0 {
		t.Errorf("shown %+v, %d queued, want nothing left", q.shown, len(q.queue))
	}
}

// A question always carries arrays: the contract requires them and the UI maps over them, so a field without options
// must not encode null, and neither must a form without fields.
func TestRequests_questionArrays(t *testing.T) {
	t.Parallel()
	t.Run("free text", func(t *testing.T) {
		q := newRequests(&fakeReplier{}, nil)
		drafts := q.frame(t.Context(), questionForm(t, "q0", "Mode", "Which mode?", ""), true)
		if len(drafts) != 1 {
			t.Fatalf("%d drafts, want one", len(drafts))
		}
		if !strings.Contains(string(drafts[0].Data), `"options":[]`) {
			t.Errorf("asked %s, want an empty options array", drafts[0].Data)
		}
	})
	t.Run("no fields", func(t *testing.T) {
		q := newRequests(&fakeReplier{}, nil)
		drafts := q.frame(t.Context(), frameOf(t, "form.created", map[string]any{"form": map[string]any{
			"id": "frm_2", "sessionID": requestSID, "title": "Questions",
			"metadata": map[string]any{"kind": "question"}}}), true)
		if len(drafts) != 1 {
			t.Fatalf("%d drafts, want one", len(drafts))
		}
		if !strings.Contains(string(drafts[0].Data), `"questions":[]`) {
			t.Errorf("asked %s, want an empty questions array", drafts[0].Data)
		}
	})
}

// A prompt names everything it covers: several resources all reach the one field the owner reads, so no part of what
// is asked stays hidden.
func TestRequests_allResources(t *testing.T) {
	t.Parallel()
	t.Run("paths", func(t *testing.T) {
		q := newRequests(&fakeReplier{}, nil)
		drafts := q.frame(t.Context(), frameOf(t, "permission.asked", map[string]any{"id": "per_1",
			"sessionID": requestSID, "action": "edit", "resources": []string{"a.go", "../secrets.env"},
			"save":   []string{"*"},
			"source": map[string]any{"type": "tool", "messageID": "msg_1", "id": "call_1"}}), true)
		if len(drafts) != 1 {
			t.Fatalf("%d drafts, want one", len(drafts))
		}
		got := permissionRequested(t, drafts[0])
		if got.Kind != event.PermissionKindEdit {
			t.Errorf("kind %s, want edit", got.Kind)
		}
		// The second path lies outside the working directory, so it stays as given.
		if want := "a.go, ../secrets.env"; got.Path != want {
			t.Errorf("path %q, want %q", got.Path, want)
		}
	})
	t.Run("web", func(t *testing.T) {
		q := newRequests(&fakeReplier{}, nil)
		drafts := q.frame(t.Context(), frameOf(t, "permission.asked", map[string]any{"id": "per_2",
			"sessionID": requestSID, "action": "webfetch",
			"resources": []string{"https://example.com/a", "https://example.com/b"},
			"source":    map[string]any{"type": "tool", "messageID": "msg_1", "id": "call_2"}}), true)
		if len(drafts) != 1 {
			t.Fatalf("%d drafts, want one", len(drafts))
		}
		got := permissionRequested(t, drafts[0])
		if got.Kind != event.PermissionKindWeb || got.Command != "https://example.com/a, https://example.com/b" {
			t.Errorf("request %+v, want both resources in command", got)
		}
	})
}

// retryReplier fails the first call and answers every later one with second, as a server that took the reply without
// answering it does.
type retryReplier struct {
	first, second error
	calls         int
}

func (r *retryReplier) reply() error {
	r.calls++
	if r.calls == 1 {
		return r.first
	}
	return r.second
}

func (r *retryReplier) ReplyPermission(context.Context, string, string, string, string) error {
	return r.reply()
}

func (r *retryReplier) ReplyForm(context.Context, string, string, map[string]any) error {
	return r.reply()
}

func (r *retryReplier) WithdrawForm(context.Context, string, string) error { return r.reply() }

// A retry the server answers as gone counts as delivered: the first attempt reached it and only its answer was lost,
// so the owner's decision did arrive, and the next prompt waits through the settling as after any success.
func TestRequests_replyGoneOnRetry(t *testing.T) {
	t.Parallel()
	for _, status := range []int{404, 409} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			r := &retryReplier{first: os.ErrDeadlineExceeded, second: &APIError{Status: status, Message: "gone"}}
			q := newRequests(r, nil)
			q.frame(t.Context(), askedFrame(t, "per_1", "uname", ""), true)
			q.frame(t.Context(), askedFrame(t, "per_2", "whoami", ""), true)
			drafts := q.permissionReply(t.Context(), event.PermissionReply{RequestID: "per_1",
				Decision: event.ReplyDecisionAllowOnce})
			if len(drafts) != 0 {
				t.Fatalf("drafts %+v, want none: no reply_failed after a gone answer", drafts)
			}
			if r.calls != 2 {
				t.Errorf("%d calls, want the retry", r.calls)
			}
			if !q.settling || !q.replied["per_1"] {
				t.Errorf("settling %t, replied %v, want the settling of a delivered reply", q.settling, q.replied)
			}
			if drafts := q.settle(); len(drafts) != 1 || permissionRequested(t, drafts[0]).RequestID != "per_2" {
				t.Errorf("drafts %+v, want the waiting request", drafts)
			}
		})
	}
}

// A turn that ends drops what it held without resolving anything: the host expires the shown request itself, and a
// reply that still arrives names one this code no longer holds.
func TestRequests_clear(t *testing.T) {
	t.Parallel()
	r := &fakeReplier{}
	q := newRequests(r, nil)
	q.frame(t.Context(), askedFrame(t, "per_1", "uname", ""), true)
	q.frame(t.Context(), askedFrame(t, "per_2", "whoami", ""), true)
	q.clear()
	if q.shown != nil || len(q.queue) != 0 || len(q.replied) != 0 {
		t.Fatalf("state after clear: shown %+v, %d queued, %d replied", q.shown, len(q.queue), len(q.replied))
	}
	if drafts := q.permissionReply(t.Context(), event.PermissionReply{RequestID: "per_1",
		Decision: event.ReplyDecisionAllowOnce}); len(drafts) != 0 {
		t.Errorf("%d drafts for a late reply, want none", len(drafts))
	}
	if len(r.calls) != 0 {
		t.Errorf("calls %+v, want none after clear", r.calls)
	}
	if drafts := q.frame(t.Context(), repliedFrame(t, "per_1", "reject"), true); len(drafts) != 0 {
		t.Errorf("%d drafts for a late reply frame, want none", len(drafts))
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

// A secret prompt without a valid name or a purpose is never shown: it is rejected at once on the session it came
// from, a child's included, with a note telling the agent how to call request_secret. The server's reply frame for
// it is our own doing and shows nothing either.
func TestRequests_secretWithoutName(t *testing.T) {
	t.Parallel()
	for _, sid := range []string{requestSID, "ses_child"} {
		for _, input := range []string{
			``,
			`null`,
			`{}`,
			`{"purpose":"x"}`,
			`{"name":"GitHub-token","purpose":"push"}`,
			`{"name":"gh/token","purpose":"push"}`,
			`{"name":"gh-token","purpose":""}`,
			`{"name":"gh-token"}`,
			`{"name":7,"purpose":"push"}`,
			`{"name":"gh-token","purpose":"` + strings.Repeat("ä", 1001) + `"}`,
		} {
			data := `{"id":"per_secret","sessionID":"` + sid + `","action":"flow_request_secret","resources":["*"],` +
				`"save":["*"],"source":{"type":"tool","messageID":"msg_1","id":"call_secret"}`
			if input != "" {
				data += `,"metadata":{"input":` + input + `}`
			}
			data += `}`
			r := &fakeReplier{}
			q := newRequests(r, nil)
			if drafts := q.frame(t.Context(), Envelope{Type: "permission.asked", SessionID: sid,
				Data: json.RawMessage(data)}, true); len(drafts) != 0 {
				t.Errorf("%s %s: %d drafts, want none", sid, input, len(drafts))
			}
			want := replyCall{kind: "permission", id: "per_secret", decision: "reject", message: badSecretRequest}
			if len(r.calls) != 1 || !reflect.DeepEqual(r.calls[0], want) || r.sids[0] != sid {
				t.Errorf("%s %s: calls %+v on %v, want %+v on %s", sid, input, r.calls, r.sids, want, sid)
			}
			if q.shown != nil || len(q.queue) != 0 {
				t.Errorf("%s %s: shown %+v, queue %d, want nothing held", sid, input, q.shown, len(q.queue))
			}
			if drafts := q.frame(t.Context(), repliedFrame(t, "per_secret", "reject"), true); len(drafts) != 0 {
				t.Errorf("%s %s: %d drafts for our own reply frame, want none", sid, input, len(drafts))
			}
		}
	}
	if badSecretRequest != "request_secret needs a name (lowercase letters, digits, `.`, `_`, `-`) and a purpose of "+
		"at most 1000 characters. Load the tool's schema and call it again with both." {
		t.Errorf("note %q", badSecretRequest)
	}
}

// planFrame is a propose_plan prompt with that input, from the session sid.
func planFrame(sid, input string) Envelope {
	return Envelope{Type: "permission.asked", SessionID: sid, Data: json.RawMessage(`{"id":"per_plan",` +
		`"sessionID":"` + sid + `","action":"flow_propose_plan","resources":["*"],"save":["*"],` +
		`"metadata":{"input":` + input + `},"source":{"type":"tool","messageID":"msg_1","id":"call_execute"}}`)}
}

// newPlanRequests is newRequests in plan mode.
func newPlanRequests(r replier) *requests {
	q := newRequests(r, nil)
	q.modes = func() (event.PermissionMode, event.PermissionMode) { return event.PermissionModePlan, "" }
	return q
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
		{"no input", event.PermissionModePlan, requestSID, `null`, true, "Give the whole plan in `plan`."},
		{"no plan", event.PermissionModePlan, requestSID, `{}`, true, "Give the whole plan in `plan`."},
		{"blank plan", event.PermissionModePlan, requestSID, `{"plan":" \n"}`, true, "Give the whole plan in `plan`."},
		{"no text", event.PermissionModePlan, requestSID, `{"plan":["a"]}`, true, "Give the whole plan in `plan`."},
		{"auto", event.PermissionModeAuto, requestSID, plan, true,
			"The plan is approved and the session has left plan mode: implement it."},
		{"auto, no turn", event.PermissionModeAuto, requestSID, plan, false,
			"No turn is open for a plan request. End your turn."},
		{"subagent", event.PermissionModePlan, "ses_child", plan, true,
			"Only the session itself proposes a plan, not a subagent: hand your result back."},
		{"no turn", event.PermissionModePlan, requestSID, plan, false,
			"No turn is open for a plan request. End your turn."},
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

// A rejection the server did not take is tried once more at once; one that fails twice leaves the prompt unanswered, so
// the same prompt is rejected when it comes again.
func TestRequests_planRejectRetried(t *testing.T) {
	t.Parallel()
	for _, fail := range []int{1, 2} {
		r := &fakeReplier{fail: fail}
		q := newPlanRequests(r)
		data := planFrame(requestSID, `{"plan":"# Plan"}`).Data
		handled, err := q.pendingPlan(t.Context(), requestSID, data, true)
		if !handled || (err != nil) != (fail == 2) {
			t.Errorf("%d failures: handled %t, %v", fail, handled, err)
		}
		if handled, err := q.pendingPlan(t.Context(), requestSID, data, true); !handled || err != nil {
			t.Errorf("%d failures, again: handled %t, %v", fail, handled, err)
		}
		if len(r.calls) != fail+1 || r.calls[fail].message != planExpired {
			t.Errorf("%d failures: calls %+v, want one more", fail, r.calls)
		}
	}
}

// A shown plan stays shown when its prompt arrives again after the mode changed, and only a plan's reply takes it: a
// permission's reply under its id does not, nor a plan's reply another prompt.
func TestRequests_planHeld(t *testing.T) {
	t.Parallel()
	r := &fakeReplier{}
	q := newPlanRequests(r)
	frame := planFrame(requestSID, `{"plan":"# Plan"}`)
	if drafts := q.frame(t.Context(), frame, true); len(drafts) != 1 || drafts[0].Kind != event.KindPlanProposed {
		t.Fatalf("drafts %+v, want the plan", drafts)
	}
	q.modes = func() (event.PermissionMode, event.PermissionMode) { return event.PermissionModeAuto, "" }
	q.frame(t.Context(), frame, true)
	_, _ = q.pendingPlan(t.Context(), requestSID, frame.Data, true)
	q.permissionReply(t.Context(), event.PermissionReply{RequestID: "per_plan", Decision: event.ReplyDecisionAllowOnce})
	if len(r.calls) != 0 {
		t.Errorf("calls %+v, want none", r.calls)
	}
	if q.takePlan("per_plan") == nil {
		t.Error("the plan is not held any more")
	}
	q.frame(t.Context(), secretFrame(requestSID), true)
	handled, _ := q.pendingPlan(t.Context(), requestSID, secretFrame(requestSID).Data, true)
	if q.takePlan("per_secret") != nil || handled {
		t.Error("a secret prompt was taken for a plan")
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
