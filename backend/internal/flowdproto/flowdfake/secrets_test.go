package flowdfake

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/trick77/flow/internal/event"
	"github.com/trick77/flow/internal/flowdproto"
	"github.com/trick77/flow/internal/layout"
)

// As the host: a secret request takes an allow only with provided and a staged value, which then becomes the secret;
// a staged value never reads as the secret before.
func TestSecretReply(t *testing.T) {
	ctx := context.Background()
	f := New()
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
	allow := event.PermissionReply{RequestID: "per_X", Decision: event.ReplyDecisionAllowOnce, Provided: true}
	if err := send("a1", event.CmdPermissionReply, allow); !errors.Is(err, flowdproto.ErrNotPending) {
		t.Errorf("provided without a staged value: %v", err)
	}
	key := layout.SecretKey("per_X")
	if err := f.PutSecret(ctx, "s1", key, []byte("v")); err != nil {
		t.Fatal(err)
	}
	if _, ok := f.Secret("s1", "db"); ok {
		t.Error("a staged value reads as the secret")
	}
	if err := send("a2", event.CmdPermissionReply, allow); err != nil {
		t.Fatal(err)
	}
	if v, ok := f.Secret("s1", "db"); !ok || string(v) != "v" {
		t.Errorf("secret after the provided allow: %v", ok)
	}
	if _, ok := f.Staged("s1", key); ok {
		t.Error("staged value left after the move")
	}
}
