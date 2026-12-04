package flowdfake

import (
	"bytes"
	"context"
	"errors"
	"testing"

	"github.com/trick77/flow/internal/flowdproto"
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
		name  string
		value []byte
	}{{"../x", []byte("v")}, {"token", nil}, {"token", make([]byte, flowdproto.MaxSecret+1)}} {
		if err := f.PutSecret(ctx, "s1", c.name, c.value); !errors.Is(err, flowdproto.ErrInvalid) {
			t.Errorf("put %q (%d bytes): %v", c.name, len(c.value), err)
		}
	}
	value := []byte("line\nline")
	if err := f.PutSecret(ctx, "s1", "token", value); err != nil {
		t.Fatal(err)
	}
	if got, ok := f.Secret("s1", "token"); !ok || !bytes.Equal(got, value) {
		t.Errorf("secret kept: %v, %d bytes", ok, len(got))
	}
	if err := f.DropSecret(ctx, "s1", "token"); err != nil {
		t.Fatal(err)
	}
	if _, ok := f.Secret("s1", "token"); ok {
		t.Error("dropped secret kept")
	}
	if err := f.PutSecret(ctx, "s1", "token", value); err != nil {
		t.Fatal(err)
	}
	if err := f.StopSession(ctx, "s1", false); err != nil {
		t.Fatal(err)
	}
	if _, ok := f.Secret("s1", "token"); ok {
		t.Error("secret kept after the stop")
	}
	if puts, drops := f.SecretCalls(); puts != 6 || drops != 1 {
		t.Errorf("calls: %d puts, %d drops", puts, drops)
	}
}
