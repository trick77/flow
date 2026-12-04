package flowdfake

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/trick77/flow/internal/event"
	"github.com/trick77/flow/internal/flowdproto"
	"github.com/trick77/flow/internal/layout"
)

func TestSecrets(t *testing.T) {
	ctx := context.Background()
	f := New("sb")
	if err := f.PutSecret(ctx, "s1", "token", []byte("v")); !errors.Is(err, flowdproto.ErrNotFound) {
		t.Errorf("unknown session: %v", err)
	}
	if _, err := f.EnsureSession(ctx, flowdproto.SessionSpec{ID: "s1"}); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		key   string
		value []byte
	}{{"../x", []byte("v")}, {"token", nil}, {"token", make([]byte, flowdproto.MaxSecret+1)}} {
		if err := f.PutSecret(ctx, "s1", c.key, c.value); !errors.Is(err, flowdproto.ErrInvalid) {
			t.Errorf("put %q (%d bytes): %v", c.key, len(c.value), err)
		}
	}
	value := []byte("line\nline")
	if err := f.PutSecret(ctx, "s1", "token", value); err != nil {
		t.Fatal(err)
	}
	if got, ok := f.Staged("s1", "token"); !ok || !bytes.Equal(got, value) {
		t.Errorf("staged value kept: %v, %d bytes", ok, len(got))
	}
	if _, ok := f.Secret("s1", "token"); ok {
		t.Error("a staged value reads as the secret")
	}
	if err := f.DropSecret(ctx, "s1", "token"); err != nil {
		t.Fatal(err)
	}
	if _, ok := f.Staged("s1", "token"); ok {
		t.Error("dropped value kept")
	}
	if err := f.PutSecret(ctx, "s1", "token", value); err != nil {
		t.Fatal(err)
	}
	if err := f.StopSession(ctx, "s1", false); err != nil {
		t.Fatal(err)
	}
	if _, ok := f.Staged("s1", "token"); ok {
		t.Error("staged value kept after the stop")
	}
	if puts, drops := f.SecretCalls(); puts != 6 || drops != 1 {
		t.Errorf("calls: %d puts, %d drops", puts, drops)
	}
}

// As the host: a secret request takes an allow only with provided and a staged value, which then becomes the secret;
// a deny drops the staged value.
func TestSecretReply(t *testing.T) {
	ctx := context.Background()
	f := New("sb")
	f.Script = func(string) []event.EventDraft {
		b, _ := json.Marshal(event.PermissionRequested{RequestID: "per_X", Kind: event.PermissionKindSecret,
			Tool: "mcp__flow__request_secret", Input: json.RawMessage(`{"name":"db","purpose":"p"}`)})
		return []event.EventDraft{{Kind: event.KindPermissionRequested, Data: b}}
	}
	if _, err := f.EnsureSession(ctx, flowdproto.SessionSpec{ID: "s1"}); err != nil {
		t.Fatal(err)
	}
	send := func(id string, kind event.CommandKind, p any) error {
		c, err := event.NewCommand(id, "s1", kind, p)
		if err != nil {
			t.Fatal(err)
		}
		_, err = f.Command(ctx, c)
		return err
	}
	if err := send("m1", event.CmdMessageSend, event.MessageSend{MessageID: "m1", Text: "go"}); err != nil {
		t.Fatal(err)
	}
	allow := event.PermissionReply{RequestID: "per_X", Decision: event.ReplyDecisionAllowOnce}
	if err := send("a1", event.CmdPermissionReply, allow); !errors.Is(err, flowdproto.ErrNotPending) {
		t.Errorf("allow without provided: %v", err)
	}
	allow.Provided = true
	if err := send("a2", event.CmdPermissionReply, allow); !errors.Is(err, flowdproto.ErrNotPending) {
		t.Errorf("provided without a staged value: %v", err)
	}
	key := layout.SecretKey("per_X")
	if err := f.PutSecret(ctx, "s1", key, []byte("v")); err != nil {
		t.Fatal(err)
	}
	if err := send("a3", event.CmdPermissionReply, allow); err != nil {
		t.Fatal(err)
	}
	if v, ok := f.Secret("s1", "db"); !ok || string(v) != "v" {
		t.Errorf("secret after the provided allow: %v", ok)
	}
	if _, ok := f.Staged("s1", key); ok {
		t.Error("staged value left after the move")
	}
}
