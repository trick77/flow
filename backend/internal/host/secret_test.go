package host

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/trick77/flow/internal/event"
	"github.com/trick77/flow/internal/hostproto"
	"github.com/trick77/flow/internal/layout"
)

// secretHost is a host whose turn waits on secret request id (for the secret "db-password"); stage, when set, is
// the value flowd staged for it, and earlier the session's secret of that name from before.
func secretHost(t *testing.T, id, stage, earlier string) (*rig, *fakeAdapter) {
	t.Helper()
	f := newFake()
	r := start(t, filepath.Join(t.TempDir(), "events.jsonl"), f)
	if err := os.MkdirAll(filepath.Join(r.root, layout.SecretPendingDir(sid)), 0o700); err != nil {
		t.Fatal(err)
	}
	if stage != "" {
		writeSecret(t, r.staged(id), stage)
	}
	if earlier != "" {
		writeSecret(t, r.secret("db-password"), earlier)
	}
	if _, err := r.h.Command(send(t, "m1", "go")); err != nil {
		t.Fatal(err)
	}
	<-f.got
	f.out <- draft(event.KindPermissionRequested, event.PermissionRequested{RequestID: id,
		Tool: "mcp__flow__request_secret", Kind: event.PermissionKindSecret, Mode: event.PermissionModeAuto,
		Input: json.RawMessage(`{"name":"db-password","purpose":"migrations"}`)})
	r.waitKind(event.KindPermissionRequested, 1)
	return r, f
}

func writeSecret(t *testing.T, p, v string) {
	t.Helper()
	if err := os.WriteFile(p, []byte(v), 0o600); err != nil {
		t.Fatal(err)
	}
}

func (r *rig) staged(id string) string {
	return filepath.Join(r.root, layout.SecretPendingFile(sid, layout.SecretKey(id)))
}

func (r *rig) secret(name string) string { return filepath.Join(r.root, layout.SecretFile(sid, name)) }

// fileIs reports whether p holds want; "" wants no file. The message names no content.
func fileIs(t *testing.T, p, want string) {
	t.Helper()
	got, err := os.ReadFile(p) //nolint:gosec // test path
	switch {
	case want == "" && !errors.Is(err, os.ErrNotExist):
		t.Errorf("%s: still there (%v)", filepath.Base(p), err)
	case want != "" && err != nil:
		t.Errorf("%s: %v", filepath.Base(p), err)
	case want != "" && string(got) != want:
		t.Errorf("%s: %d bytes, not the %d expected", filepath.Base(p), len(got), len(want))
	}
}

func reply(t *testing.T, id string, d event.ReplyDecision, provided bool) event.Command {
	return cmd(t, "reply-"+id+"-"+string(d), event.CmdPermissionReply, event.PermissionReply{RequestID: id,
		Decision: d, Provided: provided})
}

// provide answers secret request id with its staged value.
func provide(t *testing.T, r *rig, f *fakeAdapter, id string) {
	t.Helper()
	if _, err := r.h.Command(reply(t, id, event.ReplyDecisionAllowOnce, true)); err != nil {
		t.Fatal(err)
	}
	nextReply(t, f)
}

// An allow without the value is refused, the request stays open and nothing is logged; the provided allow moves
// the staged value to the secret's name, replacing an earlier one, and resolves the request as allow once.
func TestSecret_providedMovesTheValue(t *testing.T) {
	r, f := secretHost(t, "per_A1", "new-value", "earlier")
	_, err := r.h.Command(reply(t, "per_A1", event.ReplyDecisionAllowOnce, false))
	var ce *CommandError
	if !errors.As(err, &ce) || ce.Code != hostproto.CodeNotPending {
		t.Errorf("allow without provided: %v, want not pending", err)
	}
	r.h.mu.Lock()
	pending := r.h.pendingID
	r.h.mu.Unlock()
	if pending != "per_A1" {
		t.Errorf("request no longer pending (%q)", pending)
	}
	if n := count(r.events(), event.KindPermissionResolved); n != 0 {
		t.Errorf("%d resolutions logged for a refused reply", n)
	}
	fileIs(t, r.secret("db-password"), "earlier")

	if _, err := r.h.Command(reply(t, "per_A1", event.ReplyDecisionAllowOnce, true)); err != nil {
		t.Fatal(err)
	}
	if _, p := nextReply(t, f); p.Decision != event.ReplyDecisionAllowOnce || !p.Provided {
		t.Errorf("adapter got %+v", p)
	}
	res := resolutions(t, r.waitKind(event.KindPermissionResolved, 1))
	if got := res["per_A1"]; got.Decision != event.PermissionDecisionAllowOnce {
		t.Errorf("logged %+v", got)
	}
	fileIs(t, r.secret("db-password"), "new-value")
	fileIs(t, r.staged("per_A1"), "")
}

// A deny removes the staged value and leaves the earlier secret of that name.
func TestSecret_denyDropsTheValue(t *testing.T) {
	r, f := secretHost(t, "per_C1", "typed", "earlier")
	if _, err := r.h.Command(reply(t, "per_C1", event.ReplyDecisionDeny, false)); err != nil {
		t.Fatal(err)
	}
	nextReply(t, f)
	fileIs(t, r.staged("per_C1"), "")
	fileIs(t, r.secret("db-password"), "earlier")
}

// A provided value is masked in the session's events from then on, in the log file too; a trailing newline of the
// staged value does not keep the printed one from matching.
func TestSecret_providedValueIsMasked(t *testing.T) {
	r, f := secretHost(t, "per_E1", secretValue+"\n", "")
	provide(t, r, f, "per_E1")
	f.out <- finished("t1", secretValue)
	isMasked(t, last(t, r.waitKind(event.KindToolFinished, 1), event.KindToolFinished), secretValue)
	b, err := os.ReadFile(r.path)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(b, []byte(secretValue)) {
		t.Error("the log file holds the secret")
	}
}

// A restarted host masks the session's secrets again, read from its directory; a value only staged is not.
func TestSecret_restartLoadsTheSecrets(t *testing.T) {
	const staged = "only-st4ged-value"
	r, f := secretHost(t, "per_H1", secretValue, "")
	provide(t, r, f, "per_H1")
	r.stop()
	writeSecret(t, r.staged("per_H9"), staged)

	f2 := newFake()
	r2 := startCfg(t, Config{LogPath: r.path, Adapter: f2, Root: r.root})
	if _, err := r2.h.Command(send(t, "m2", "go")); err != nil {
		t.Fatal(err)
	}
	<-f2.got
	f2.out <- finished("t1", secretValue)
	isMasked(t, last(t, r2.waitKind(event.KindToolFinished, 1), event.KindToolFinished), secretValue)
	f2.out <- finished("t2", staged)
	isPlain(t, last(t, r2.waitKind(event.KindToolFinished, 2), event.KindToolFinished), staged)
}
