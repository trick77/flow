package timeline

import (
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"

	"github.com/trick77/flow/internal/event"
	"github.com/trick77/flow/internal/flowdproto"
	"github.com/trick77/flow/internal/layout"
)

// secretRig is a rig whose session's turn waits on one permission request (requestId req, of kind kind, asking for
// the secret "db-password" when it is a secret).
func secretRig(t *testing.T, req string, kind event.PermissionKind) *rig {
	t.Helper()
	r := newRig(t)
	draft := func(k event.EventKind, payload any) event.EventDraft {
		b, err := json.Marshal(payload)
		if err != nil {
			t.Fatal(err)
		}
		return event.EventDraft{Kind: k, Data: b}
	}
	r.fake.Script = func(string) []event.EventDraft {
		return []event.EventDraft{
			draft(event.KindPermissionRequested, event.PermissionRequested{RequestID: req,
				Tool: "mcp__flow__request_secret", Kind: kind, Mode: event.PermissionModeAuto,
				Input: json.RawMessage(`{"name":"db-password","purpose":"migrations"}`)}),
			draft(event.KindAssistantText, event.AssistantText{BlockID: "b1", Text: "done"}),
		}
	}
	if c := r.post(t, "/s/"+r.id+"/messages", `{"clientId":"c1","text":"go"}`); c != http.StatusAccepted {
		t.Fatalf("message: %d", c)
	}
	return r
}

func secretBody(t *testing.T, value string) string {
	t.Helper()
	b, err := json.Marshal(map[string]string{"value": value})
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// replies counts the permission.reply commands sent to flowd.
func (f *flaky) replies() []event.Command {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []event.Command
	for _, c := range f.sent {
		if c.Kind == event.CmdPermissionReply {
			out = append(out, c)
		}
	}
	return out
}

// resolved is the permission.resolved decisions the fake host logged for req.
func (r *rig) resolved(t *testing.T, req string) []event.PermissionDecision {
	t.Helper()
	st, err := r.fake.Session(t.Context(), r.id)
	if err != nil {
		t.Fatal(err)
	}
	var out []event.PermissionDecision
	for e, err := range r.fake.Fake.Events(t.Context(), r.id, 0) {
		if err != nil {
			t.Fatal(err)
		}
		var p event.PermissionResolved
		if e.Kind == event.KindPermissionResolved && json.Unmarshal(e.Data, &p) == nil && p.RequestID == req {
			out = append(out, p.Decision)
		}
		if e.Seq >= st.LastSeq {
			break
		}
	}
	return out
}

// staged reports whether a value for req is still staged.
func (r *rig) staged(req string) bool {
	_, ok := r.fake.Staged(r.id, layout.SecretKey(req))
	return ok
}

// The value is staged under the request's key without the white space at both ends, the rest as typed and a
// multi-line value ending in one newline, then the request is allowed once with provided under the hand-over's own
// command id, and the host moves the value to the secret's name.
func TestProvideSecret(t *testing.T) {
	r := secretRig(t, "S1", event.PermissionKindSecret)
	value := "line one\n  line two\tx\n"
	if code, body := r.do(t, "POST", "/s/"+r.id+"/secrets/S1", secretBody(t, "\n  "+value+"\t\n")); code != http.StatusNoContent {
		t.Fatalf("provide: %d %s", code, body)
	}
	cmds := r.fake.replies()
	if len(cmds) != 1 {
		t.Fatalf("%d replies", len(cmds))
	}
	var pr event.PermissionReply
	_ = json.Unmarshal(cmds[0].Data, &pr)
	if cmds[0].ID != "secret-S1" || pr.RequestID != "S1" || pr.Decision != event.ReplyDecisionAllowOnce || !pr.Provided {
		t.Errorf("reply %s %+v", cmds[0].ID, pr)
	}
	if got, ok := r.fake.Secret(r.id, "db-password"); !ok || string(got) != value {
		t.Errorf("secret moved in: %v, %d bytes, want the %d sent", ok, len(got), len(value))
	}
	if r.staged("S1") {
		t.Error("staged value left after the move")
	}
	if got := r.resolved(t, "S1"); len(got) != 1 || got[0] != event.PermissionDecisionAllowOnce {
		t.Errorf("resolved %v", got)
	}
}

// A second submit of the same hand-over is a duplicate: 204, no second resolution, the first value kept and the
// second one dropped.
func TestProvideSecret_doubleSubmit(t *testing.T) {
	r := secretRig(t, "s1", event.PermissionKindSecret)
	if code, _ := r.do(t, "POST", "/s/"+r.id+"/secrets/s1", secretBody(t, "first")); code != http.StatusNoContent {
		t.Fatalf("first submit: %d", code)
	}
	if code, b := r.do(t, "POST", "/s/"+r.id+"/secrets/s1", secretBody(t, "second")); code != http.StatusNoContent {
		t.Errorf("second submit: %d %s", code, b)
	}
	if got := r.resolved(t, "s1"); len(got) != 1 {
		t.Errorf("%d resolutions after a double submit", len(got))
	}
	if got, _ := r.fake.Secret(r.id, "db-password"); string(got) != "first" {
		t.Error("secret replaced by a second submit")
	}
	if r.staged("s1") {
		t.Error("the second value is left staged")
	}
}

// White space a paste carries along at either end (U+0085 and a byte order mark included) is not part of the
// secret; a multi-line value ends in exactly one newline, its inner lines and indentation as typed. A value over the
// limit only because of the white space around it passes.
func TestProvideSecret_trimmed(t *testing.T) {
	long := strings.Repeat("a", flowdproto.MaxSecret)
	key := "-----BEGIN KEY-----\n  abc\r\n\tdef\n-----END KEY-----"
	for name, tc := range map[string]struct{ sent, want string }{
		"newline":                {"tok\n", "tok"},
		"crlf":                   {"tok\r\n", "tok"},
		"two newlines":           {"tok\n\n", "tok"},
		"spaces":                 {" tok ", "tok"},
		"space and tab":          {" tok\t", "tok"},
		"mixed":                  {"\n\ttok \n", "tok"},
		"byte order mark":        {"\ufefftok\n", "tok"},
		"next line":              {"tok\u0085", "tok"},
		"over by space":          {"  " + long + "\n", long},
		"multi-line, newlines":   {"\n  " + key + "\n\n\n", key + "\n"},
		"multi-line, no newline": {"\ufeff " + key, key + "\n"},
	} {
		t.Run(name, func(t *testing.T) {
			r := secretRig(t, "s1", event.PermissionKindSecret)
			if code, _ := r.do(t, "POST", "/s/"+r.id+"/secrets/s1", secretBody(t, tc.sent)); code != http.StatusNoContent {
				t.Fatalf("provide: %d", code)
			}
			if got, ok := r.fake.Secret(r.id, "db-password"); !ok || string(got) != tc.want {
				t.Errorf("secret moved in: %v, %d bytes, want %d", ok, len(got), len(tc.want))
			}
		})
	}
}

// Empty, white-space-only, oversized and malformed values are refused before anything reaches flowd, and the error
// names no part of the value.
func TestProvideSecret_invalid(t *testing.T) {
	r := secretRig(t, "s1", event.PermissionKindSecret)
	for name, body := range map[string]string{
		"empty":     secretBody(t, ""),
		"newline":   secretBody(t, "\n"),
		"spaces":    secretBody(t, "   "),
		"bom":       secretBody(t, "\ufeff"),
		"next line": secretBody(t, "\u0085 \n"),
		"oversized": secretBody(t, strings.Repeat("a", flowdproto.MaxSecret+1)),
		// MaxSecret bytes as sent, one more with the newline a multi-line value ends in.
		"over by its newline": secretBody(t, "a\n"+strings.Repeat("a", flowdproto.MaxSecret-2)),
		"missing":             `{}`,
		"unknown":             `{"value":"x","name":"y"}`,
		"malformed":           `{"value":"hunter2`,
	} {
		code, b := r.do(t, "POST", "/s/"+r.id+"/secrets/s1", body)
		if code != http.StatusBadRequest || !strings.Contains(string(b), "invalid_request") {
			t.Errorf("%s: %d %s", name, code, b)
		}
		if strings.Contains(string(b), "hunter2") {
			t.Errorf("%s: value in the error", name)
		}
	}
	if puts, _ := r.fake.SecretCalls(); puts != 0 {
		t.Errorf("%d writes for refused values", puts)
	}
	if n := len(r.fake.replies()); n != 0 {
		t.Errorf("%d replies for refused values", n)
	}
}

// Only the session's open secret request takes a value: an unknown id and a request of another kind are
// request_not_pending, and the value staged for them is dropped again.
func TestProvideSecret_notPending(t *testing.T) {
	r := secretRig(t, "p1", event.PermissionKindCommand)
	for _, req := range []string{"nope", "p1"} {
		code, b := r.do(t, "POST", "/s/"+r.id+"/secrets/"+req, secretBody(t, "v"))
		if code != http.StatusConflict || !strings.Contains(string(b), "request_not_pending") {
			t.Errorf("%s: %d %s", req, code, b)
		}
		if r.staged(req) {
			t.Errorf("%s: value left staged", req)
		}
	}
	if puts, drops := r.fake.SecretCalls(); puts != 2 || drops != 2 {
		t.Errorf("%d writes, %d drops", puts, drops)
	}
	if got := r.resolved(t, "p1"); len(got) != 0 {
		t.Errorf("command request resolved by a secret: %v", got)
	}
}

// A decline from another tab (the browser's reply-<req>) applied first: the hand-over under its own id is no silent
// duplicate but request_not_pending, and its value is dropped.
func TestProvideSecret_declinedFirst(t *testing.T) {
	r := secretRig(t, "s1", event.PermissionKindSecret)
	if c := r.post(t, "/s/"+r.id+"/permissions/s1", `{"decision":"deny"}`); c != http.StatusNoContent {
		t.Fatalf("deny: %d", c)
	}
	code, b := r.do(t, "POST", "/s/"+r.id+"/secrets/s1", secretBody(t, "v"))
	if code != http.StatusConflict || !strings.Contains(string(b), "request_not_pending") {
		t.Errorf("after the decline: %d %s", code, b)
	}
	if r.staged("s1") {
		t.Error("value left staged")
	}
	if _, ok := r.fake.Secret(r.id, "db-password"); ok {
		t.Error("a declined request's value became the secret")
	}
	if got := r.resolved(t, "s1"); len(got) != 1 || got[0] != event.PermissionDecisionDeny {
		t.Errorf("resolved %v", got)
	}
}

// The browser's reply route grants no secret: an allow on a secret request is request_not_pending and the request
// stays open.
func TestReplyPermission_secretAllowRefused(t *testing.T) {
	r := secretRig(t, "s1", event.PermissionKindSecret)
	for _, d := range []string{"allow_once", "allow_always"} {
		code, b := r.do(t, "POST", "/s/"+r.id+"/permissions/s1", `{"decision":"`+d+`"}`)
		if code != http.StatusConflict || !strings.Contains(string(b), "request_not_pending") {
			t.Errorf("%s: %d %s", d, code, b)
		}
	}
	if got := r.resolved(t, "s1"); len(got) != 0 {
		t.Errorf("resolved %v", got)
	}
	if code, _ := r.do(t, "POST", "/s/"+r.id+"/secrets/s1", secretBody(t, "v")); code != http.StatusNoContent {
		t.Errorf("value after the refused allows: %d", code)
	}
}

// A stopped sandbox is request_not_pending and is not started; nothing is written.
func TestProvideSecret_stoppedSandbox(t *testing.T) {
	r := secretRig(t, "s2", event.PermissionKindSecret)
	ensures, _ := r.sb.set(true)
	if code, b := r.do(t, "POST", "/s/"+r.id+"/secrets/s2", secretBody(t, "v")); code != http.StatusConflict ||
		!strings.Contains(string(b), "request_not_pending") {
		t.Errorf("stopped sandbox: %d %s", code, b)
	}
	if n, _ := r.sb.counts(); n != ensures {
		t.Errorf("%d bring-ups for a secret", n-ensures)
	}
	if puts, _ := r.fake.SecretCalls(); puts != 0 {
		t.Errorf("%d writes", puts)
	}
	if n := len(r.fake.replies()); n != 0 {
		t.Errorf("%d replies", n)
	}
}

// A write flowd refuses answers no request.
func TestProvideSecret_writeFails(t *testing.T) {
	r := secretRig(t, "s1", event.PermissionKindSecret)
	r.fake.mu.Lock()
	r.fake.putErr = errors.New("disk full")
	r.fake.mu.Unlock()
	if code, b := r.do(t, "POST", "/s/"+r.id+"/secrets/s1", secretBody(t, "v")); code < 500 ||
		!strings.Contains(string(b), "sandbox_unavailable") {
		t.Errorf("write failed: %d %s", code, b)
	}
	if n := len(r.fake.replies()); n != 0 {
		t.Errorf("%d replies after a failed write", n)
	}
}

// A reply that fails for any other reason drops the staged value too.
func TestProvideSecret_replyFails(t *testing.T) {
	r := secretRig(t, "s1", event.PermissionKindSecret)
	r.fake.mu.Lock()
	r.fake.cmdErr = flowdproto.ErrUnavailable
	r.fake.mu.Unlock()
	if code, b := r.do(t, "POST", "/s/"+r.id+"/secrets/s1", secretBody(t, "v")); code < 500 {
		t.Errorf("reply failed: %d %s", code, b)
	}
	if r.staged("s1") {
		t.Error("value left staged")
	}
	if puts, drops := r.fake.SecretCalls(); puts != 1 || drops != 1 {
		t.Errorf("%d writes, %d drops", puts, drops)
	}
}

// A request that ends between the write and the reply gets its value dropped again.
func TestProvideSecret_expiredBeforeReply(t *testing.T) {
	r := secretRig(t, "gone", event.PermissionKindSecret)
	if code, b := r.do(t, "POST", "/s/"+r.id+"/secrets/gone", secretBody(t, "v")); code != http.StatusConflict ||
		!strings.Contains(string(b), "request_not_pending") {
		t.Errorf("expired: %d %s", code, b)
	}
	if puts, drops := r.fake.SecretCalls(); puts != 1 || drops != 1 {
		t.Errorf("%d writes, %d drops", puts, drops)
	}
	if r.staged("gone") {
		t.Error("value of an expired request kept")
	}
}
