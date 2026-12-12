package timeline

import (
	"encoding/json"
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
	b, err := json.Marshal(event.PermissionRequested{RequestID: req, Tool: "mcp__flow__request_secret", Kind: kind,
		Mode: event.PermissionModeAuto, Input: json.RawMessage(`{"name":"db-password","purpose":"migrations"}`)})
	if err != nil {
		t.Fatal(err)
	}
	r.fake.Script = func(string) []event.EventDraft {
		return []event.EventDraft{{Kind: event.KindPermissionRequested, Data: b}}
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

// Empty, oversized and malformed values are refused before anything reaches flowd, and the error names no part of
// the value.
func TestProvideSecret_invalid(t *testing.T) {
	r := secretRig(t, "s1", event.PermissionKindSecret)
	for name, body := range map[string]string{
		"spaces":    secretBody(t, "   "),
		"oversized": secretBody(t, strings.Repeat("a", flowdproto.MaxSecret+1)),
		"malformed": `{"value":"hunter2`,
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

// Only the session's open secret request takes a value: a request of another kind is request_not_pending, and the
// value staged for it is dropped again.
func TestProvideSecret_notPending(t *testing.T) {
	r := secretRig(t, "p1", event.PermissionKindCommand)
	code, b := r.do(t, "POST", "/s/"+r.id+"/secrets/p1", secretBody(t, "v"))
	if code != http.StatusConflict || !strings.Contains(string(b), "request_not_pending") {
		t.Errorf("%d %s", code, b)
	}
	if r.staged("p1") {
		t.Error("value left staged")
	}
	if got := r.resolved(t, "p1"); len(got) != 0 {
		t.Errorf("command request resolved by a secret: %v", got)
	}
}

// The browser's reply route grants no secret: an allow on a secret request is request_not_pending and the request
// stays open.
func TestReplyPermission_secretAllowRefused(t *testing.T) {
	r := secretRig(t, "s1", event.PermissionKindSecret)
	code, b := r.do(t, "POST", "/s/"+r.id+"/permissions/s1", `{"decision":"allow_once"}`)
	if code != http.StatusConflict || !strings.Contains(string(b), "request_not_pending") {
		t.Errorf("allow: %d %s", code, b)
	}
	if got := r.resolved(t, "s1"); len(got) != 0 {
		t.Errorf("resolved %v", got)
	}
}
