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

func notPending(t *testing.T, err error, what string) {
	t.Helper()
	var ce *CommandError
	if !errors.As(err, &ce) || ce.Code != hostproto.CodeNotPending {
		t.Errorf("%s: %v, want not pending", what, err)
	}
}

func (r *rig) stillPending(id string) {
	r.t.Helper()
	r.h.mu.Lock()
	defer r.h.mu.Unlock()
	if r.h.pendingID != id || r.h.pendingPerm == nil {
		r.t.Errorf("request %s no longer pending (%q)", id, r.h.pendingID)
	}
	if r.h.status != event.SessionStatusApproval {
		r.t.Errorf("status %s, want approval", r.h.status)
	}
}

func reply(t *testing.T, id string, d event.ReplyDecision, provided bool) event.Command {
	return cmd(t, "reply-"+id+"-"+string(d), event.CmdPermissionReply, event.PermissionReply{RequestID: id,
		Decision: d, Provided: provided})
}

// An allow without the value is refused, the request stays open and nothing is logged; the provided allow moves
// the staged value to the secret's name, replacing an earlier one, and resolves the request as allow once.
func TestSecret_providedMovesTheValue(t *testing.T) {
	r, f := secretHost(t, "per_A1", "new-value", "earlier")
	for _, d := range []event.ReplyDecision{event.ReplyDecisionAllowOnce, event.ReplyDecisionAllowAlways} {
		_, err := r.h.Command(reply(t, "per_A1", d, false))
		notPending(t, err, string(d)+" without provided")
		r.stillPending("per_A1")
	}
	_, err := r.h.Command(reply(t, "per_A1", event.ReplyDecisionAllowAlways, true))
	notPending(t, err, "allow always with provided")
	if n := count(r.events(), event.KindPermissionResolved); n != 0 {
		t.Errorf("%d resolutions logged for refused replies", n)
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

// No staged value: the provided allow is refused and the request stays open.
func TestSecret_providedWithoutValue(t *testing.T) {
	r, _ := secretHost(t, "per_B1", "", "earlier")
	_, err := r.h.Command(reply(t, "per_B1", event.ReplyDecisionAllowOnce, true))
	notPending(t, err, "provided without a staged value")
	r.stillPending("per_B1")
	fileIs(t, r.secret("db-password"), "earlier")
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

// A request that expires (the turn interrupted) loses its staged value, and so does one the provider withdraws; an
// earlier secret of that name stays.
func TestSecret_expiryDropsTheValue(t *testing.T) {
	r, _ := secretHost(t, "per_D1", "typed", "earlier")
	if _, err := r.h.Command(cmd(t, "i1", event.CmdTurnInterrupt, event.TurnInterrupt{})); err != nil {
		t.Fatal(err)
	}
	fileIs(t, r.staged("per_D1"), "")
	fileIs(t, r.secret("db-password"), "earlier")
	_, err := r.h.Command(reply(t, "per_D1", event.ReplyDecisionAllowOnce, true))
	notPending(t, err, "provided after the expiry")

	r, f := secretHost(t, "per_D2", "typed", "earlier")
	f.out <- draft(event.KindPermissionResolved, event.PermissionResolved{RequestID: "per_D2",
		Decision: event.PermissionDecisionExpired})
	r.waitKind(event.KindPermissionResolved, 1)
	fileIs(t, r.staged("per_D2"), "")
	fileIs(t, r.secret("db-password"), "earlier")
}

// provided fits only a secret request.
func TestSecret_providedOnOtherRequest(t *testing.T) {
	f := newFake()
	r := start(t, filepath.Join(t.TempDir(), "events.jsonl"), f)
	if _, err := r.h.Command(send(t, "m1", "go")); err != nil {
		t.Fatal(err)
	}
	<-f.got
	f.out <- bash("p1", "ls", nil)
	r.waitKind(event.KindPermissionRequested, 1)
	_, err := r.h.Command(reply(t, "p1", event.ReplyDecisionAllowOnce, true))
	notPending(t, err, "provided on a command request")
	r.stillPending("p1")
	if _, err := r.h.Command(reply(t, "p1", event.ReplyDecisionAllowOnce, false)); err != nil {
		t.Errorf("plain allow: %v", err)
	}
}

// fileLacks fails when the file at p holds v anywhere.
func fileLacks(t *testing.T, p, v string) {
	t.Helper()
	b, err := os.ReadFile(p) //nolint:gosec // test path
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(b, []byte(v)) {
		t.Errorf("%s holds the secret", filepath.Base(p))
	}
}

// provide answers secret request id with its staged value.
func provide(t *testing.T, r *rig, f *fakeAdapter, id string) {
	t.Helper()
	if _, err := r.h.Command(reply(t, id, event.ReplyDecisionAllowOnce, true)); err != nil {
		t.Fatal(err)
	}
	nextReply(t, f)
}

// A provided value is masked in the session's events from then on, in the log file too; a trailing newline of the
// staged value does not keep the printed one from matching.
func TestSecret_providedValueIsMasked(t *testing.T) {
	for _, staged := range []string{secretValue, secretValue + "\n"} {
		r, f := secretHost(t, "per_E1", staged, "")
		provide(t, r, f, "per_E1")
		fileIs(t, r.secret("db-password"), staged) // the value masked is the one moved in
		f.out <- finished("t1", secretValue)
		isMasked(t, last(t, r.waitKind(event.KindToolFinished, 1), event.KindToolFinished), secretValue)
		fileLacks(t, r.path, secretValue)
	}
}

// A denied or expired request's staged value never enters the set.
func TestSecret_unprovidedValueStaysUnmasked(t *testing.T) {
	r, f := secretHost(t, "per_F1", secretValue, "")
	if _, err := r.h.Command(reply(t, "per_F1", event.ReplyDecisionDeny, false)); err != nil {
		t.Fatal(err)
	}
	nextReply(t, f)
	f.out <- finished("t1", secretValue)
	isPlain(t, last(t, r.waitKind(event.KindToolFinished, 1), event.KindToolFinished), secretValue)

	r, f = secretHost(t, "per_F2", secretValue, "")
	if _, err := r.h.Command(cmd(t, "i1", event.CmdTurnInterrupt, event.TurnInterrupt{})); err != nil {
		t.Fatal(err)
	}
	f.out <- finished("t1", secretValue)
	isPlain(t, last(t, r.waitKind(event.KindToolFinished, 1), event.KindToolFinished), secretValue)
}

// A value replaced under the same name stays masked, and so is the new one.
func TestSecret_replacedValueStaysMasked(t *testing.T) {
	const newer = "an0ther-secret-value"
	r, f := secretHost(t, "per_G1", secretValue, "")
	provide(t, r, f, "per_G1")
	f.out <- draft(event.KindPermissionRequested, event.PermissionRequested{RequestID: "per_G2",
		Tool: "mcp__flow__request_secret", Kind: event.PermissionKindSecret, Mode: event.PermissionModeAuto,
		Input: json.RawMessage(`{"name":"db-password","purpose":"migrations"}`)})
	r.waitKind(event.KindPermissionRequested, 2)
	writeSecret(t, r.staged("per_G2"), newer)
	provide(t, r, f, "per_G2")
	fileIs(t, r.secret("db-password"), newer)
	f.out <- finished("t1", secretValue+" "+newer)
	e := last(t, r.waitKind(event.KindToolFinished, 1), event.KindToolFinished)
	isMasked(t, e, secretValue)
	isMasked(t, e, newer)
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
