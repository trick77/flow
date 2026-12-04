package timeline

import (
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"

	"github.com/trick77/flow/internal/event"
	"github.com/trick77/flow/internal/flowdproto"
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
				Tool: "mcp__flow__request_secret", Kind: kind, Mode: event.PermissionModeAsk,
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

// The value reaches flowd byte for byte, then the request is allowed once under the reply's command id; a second
// submit sends no second reply.
func TestProvideSecret(t *testing.T) {
	r := secretRig(t, "s1", event.PermissionKindSecret)
	value := "  line one\nline two\t\n"
	if code, body := r.do(t, "POST", "/s/"+r.id+"/secrets/s1", secretBody(t, value)); code != http.StatusNoContent {
		t.Fatalf("provide: %d %s", code, body)
	}
	got, ok := r.fake.Secret(r.id, "db-password")
	if !ok || string(got) != value {
		t.Errorf("secret %q %v, want %q", got, ok, value)
	}
	cmds := r.fake.replies()
	if len(cmds) != 1 {
		t.Fatalf("%d replies", len(cmds))
	}
	var pr event.PermissionReply
	_ = json.Unmarshal(cmds[0].Data, &pr)
	if cmds[0].ID != "reply-s1" || pr.RequestID != "s1" || pr.Decision != event.ReplyDecisionAllowOnce {
		t.Errorf("reply %s %+v", cmds[0].ID, pr)
	}
	if code, _ := r.do(t, "POST", "/s/"+r.id+"/secrets/s1", secretBody(t, "other")); code != http.StatusNoContent &&
		code != http.StatusConflict {
		t.Errorf("second submit: %d", code)
	}
	if n := len(r.fake.replies()); n != 1 {
		t.Errorf("%d replies after a double submit", n)
	}
	if got, _ := r.fake.Secret(r.id, "db-password"); string(got) != value {
		t.Errorf("secret replaced by a second submit: %q", got)
	}
}

// Empty, oversized and malformed values are refused before anything reaches flowd, and the error names no part of
// the value.
func TestProvideSecret_invalid(t *testing.T) {
	r := secretRig(t, "s1", event.PermissionKindSecret)
	for name, body := range map[string]string{
		"empty":     secretBody(t, ""),
		"oversized": secretBody(t, strings.Repeat("a", flowdproto.MaxSecret+1)),
		"missing":   `{}`,
		"unknown":   `{"value":"x","name":"y"}`,
		"malformed": `{"value":"hunter2`,
	} {
		code, b := r.do(t, "POST", "/s/"+r.id+"/secrets/s1", body)
		if code != http.StatusBadRequest || !strings.Contains(string(b), "invalid_request") {
			t.Errorf("%s: %d %s", name, code, b)
		}
		if strings.Contains(string(b), "hunter2") {
			t.Errorf("%s: value in the error: %s", name, b)
		}
	}
	if puts, _ := r.fake.SecretCalls(); puts != 0 {
		t.Errorf("%d writes for refused values", puts)
	}
	if n := len(r.fake.replies()); n != 0 {
		t.Errorf("%d replies for refused values", n)
	}
}

// Only the session's open secret request takes a value: an unknown id, a request of another kind, one resolved
// already and a stopped sandbox are request_not_pending, and nothing is written.
func TestProvideSecret_notPending(t *testing.T) {
	r := secretRig(t, "p1", event.PermissionKindCommand)
	for _, req := range []string{"nope", "p1"} {
		code, b := r.do(t, "POST", "/s/"+r.id+"/secrets/"+req, secretBody(t, "v"))
		if code != http.StatusConflict || !strings.Contains(string(b), "request_not_pending") {
			t.Errorf("%s: %d %s", req, code, b)
		}
	}
	// A secret request answered (denied) already.
	r = secretRig(t, "s1", event.PermissionKindSecret)
	if c := r.post(t, "/s/"+r.id+"/permissions/s1", `{"decision":"deny"}`); c != http.StatusNoContent {
		t.Fatalf("deny: %d", c)
	}
	if code, _ := r.do(t, "POST", "/s/"+r.id+"/secrets/s1", secretBody(t, "v")); code != http.StatusConflict {
		t.Errorf("resolved request: %d", code)
	}
	r = secretRig(t, "s2", event.PermissionKindSecret)
	ensures, _ := r.sb.set(true)
	if code, _ := r.do(t, "POST", "/s/"+r.id+"/secrets/s2", secretBody(t, "v")); code != http.StatusConflict {
		t.Errorf("stopped sandbox: %d", code)
	}
	if n, _ := r.sb.counts(); n != ensures {
		t.Errorf("%d bring-ups for a secret", n-ensures)
	}
	if puts, _ := r.fake.SecretCalls(); puts != 0 {
		t.Errorf("%d writes", puts)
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

// A request that ends between the lookup and the reply gets its file dropped again.
func TestProvideSecret_expiredBeforeReply(t *testing.T) {
	r := secretRig(t, "gone", event.PermissionKindSecret)
	if code, b := r.do(t, "POST", "/s/"+r.id+"/secrets/gone", secretBody(t, "v")); code != http.StatusConflict ||
		!strings.Contains(string(b), "request_not_pending") {
		t.Errorf("expired: %d %s", code, b)
	}
	if puts, drops := r.fake.SecretCalls(); puts != 1 || drops != 1 {
		t.Errorf("%d writes, %d drops", puts, drops)
	}
	if _, ok := r.fake.Secret(r.id, "db-password"); ok {
		t.Error("secret of an expired request kept")
	}
}
