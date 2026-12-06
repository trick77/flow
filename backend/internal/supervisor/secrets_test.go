package supervisor

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/trick77/flow/internal/flowdproto"
	"github.com/trick77/flow/internal/layout"
)

// syncBuffer is a log sink the handler's goroutines write to while the test reads it.
type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

// secretRig is a rig with session s1 running and flowd's log captured.
func secretRig(t *testing.T) (*rig, *syncBuffer) {
	t.Helper()
	r := newRig(t)
	logs := &syncBuffer{}
	r.log = slog.New(slog.NewTextHandler(logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	r.flowd()
	ctx := context.Background()
	if err := r.api.PutEnv(ctx, flowdproto.Env{Revision: 1}); err != nil {
		t.Fatal(err)
	}
	if _, err := r.api.EnsureSession(ctx, sessionSpec("s1", "demo", "trick77/toolkit")); err != nil {
		t.Fatal(err)
	}
	return r, logs
}

// checkStaged checks the value staged under key: the bytes sent, 0600, in .pending 0700 in the session's directory
// 0700 below the secrets root 0711. flowd never writes the secret's own file.
func checkStaged(t *testing.T, r *rig, key string, want []byte) {
	t.Helper()
	p := filepath.Join(r.root, layout.SecretPendingFile("s1", key))
	got, err := os.ReadFile(p) //nolint:gosec // test path
	if err != nil {
		t.Fatalf("staged %s: %v", key, err)
	}
	if !bytes.Equal(got, want) {
		t.Fatalf("staged %s: %d bytes on disk, want the %d sent", key, len(got), len(want))
	}
	fi, err := os.Stat(p)
	if err != nil {
		t.Fatal(err)
	}
	if fi.Mode().Perm() != 0o600 {
		t.Errorf("staged file mode %v, want 0600", fi.Mode().Perm())
	}
	for _, d := range []string{filepath.Dir(p), filepath.Dir(filepath.Dir(p))} {
		di, err := os.Lstat(d)
		if err != nil {
			t.Fatal(err)
		}
		if !di.IsDir() || di.Mode().Perm() != 0o700 {
			t.Errorf("%s: mode %v, want a directory 0700", d, di.Mode())
		}
	}
	if _, err := os.Lstat(filepath.Join(r.root, layout.SecretFile("s1", key))); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("flowd wrote the secret's own file: %v", err)
	}
	ri, err := os.Stat(filepath.Join(r.root, layout.SecretsDir))
	if err != nil {
		t.Fatal(err)
	}
	if ri.Mode().Perm() != 0o711 {
		t.Errorf("secrets root mode %v, want 0711", ri.Mode().Perm())
	}
}

// A multi-line value goes through flowdclient and the handler byte for byte into the staging directory, a second
// put under the key replaces it, and neither the value nor a part of it reaches flowd's log.
func TestPutSecret_roundTripAndReplace(t *testing.T) {
	t.Parallel()
	r, logs := secretRig(t)
	ctx := context.Background()
	key := layout.SecretKey("per_ABC1")
	first := []byte("line one\r\nline two\n\x00\xff trailing \"quotes\" $HOME `x`\n")
	if err := r.api.PutSecret(ctx, "s1", key, first); err != nil {
		t.Fatal(err)
	}
	checkStaged(t, r, key, first)
	second := []byte("replacement-value-7f3a")
	if err := r.api.PutSecret(ctx, "s1", key, second); err != nil {
		t.Fatal(err)
	}
	checkStaged(t, r, key, second)
	// Exactly the limit is taken.
	big := layout.SecretKey("per_ABC2")
	full := bytes.Repeat([]byte("k"), flowdproto.MaxSecret)
	if err := r.api.PutSecret(ctx, "s1", big, full); err != nil {
		t.Fatal(err)
	}
	checkStaged(t, r, big, full)
	entries, err := os.ReadDir(filepath.Join(r.root, layout.SecretPendingDir("s1")))
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 2 {
		t.Errorf("%d entries in the staging directory, want 2 (no temp files left)", len(entries))
	}
	if entries, err := os.ReadDir(filepath.Join(r.root, layout.SecretsDir, "s1")); err != nil || len(entries) != 1 {
		t.Errorf("session's secrets directory: %d entries, want .pending alone (%v)", len(entries), err)
	}
	for _, v := range [][]byte{[]byte("line one"), second} {
		if strings.Contains(logs.String(), string(v)) {
			t.Error("a secret's value reached flowd's log")
		}
	}
}

// Refusals write nothing and quote no value.
func TestPutSecret_refusals(t *testing.T) {
	t.Parallel()
	r, logs := secretRig(t)
	ctx := context.Background()
	value := []byte("refused-value-91c2")
	for _, c := range []struct {
		session, name string
		value         []byte
		want          error
	}{
		{"s1", "../x", value, flowdproto.ErrInvalid},
		{"s1", "a/b", value, flowdproto.ErrInvalid},
		{"s1", ".hidden", value, flowdproto.ErrInvalid},
		{"s1", ".pending", value, flowdproto.ErrInvalid},
		{"s1", "Upper", value, flowdproto.ErrInvalid},
		{"../s1", "name", value, flowdproto.ErrInvalid},
		{"S1", "name", value, flowdproto.ErrInvalid},
		{"s1", "empty", nil, flowdproto.ErrInvalid},
		{"s1", "huge", bytes.Repeat([]byte("v"), flowdproto.MaxSecret+1), flowdproto.ErrInvalid},
		{"s1", "huger", bytes.Repeat([]byte("v"), 2*flowdproto.MaxSecret), flowdproto.ErrInvalid},
		{"nobody", "name", value, flowdproto.ErrNotFound},
	} {
		err := r.api.PutSecret(ctx, c.session, c.name, c.value)
		if !errors.Is(err, c.want) {
			t.Errorf("put %q/%q (%d bytes): %v, want %v", c.session, c.name, len(c.value), err, c.want)
		}
		if err != nil && strings.Contains(err.Error(), string(value)) {
			t.Errorf("put %q/%q: the error quotes the value", c.session, c.name)
		}
	}
	if _, err := os.Stat(filepath.Join(r.root, layout.SecretsDir)); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("a refused put left the secrets directory: %v", err)
	}
	if strings.Contains(logs.String(), string(value)) {
		t.Error("a refused secret's value reached flowd's log")
	}
}

// The supervisor itself refuses a name ValidName refuses, below the HTTP layer too (a path value arrives unescaped;
// an empty or dot segment never reaches the route).
func TestPutSecret_namesBelowHTTP(t *testing.T) {
	t.Parallel()
	r, _ := secretRig(t)
	s := New(Options{Root: r.root, Log: slog.New(slog.DiscardHandler)})
	refused := func(err error) bool {
		var ce *codeError
		return errors.As(err, &ce) && ce.code == flowdproto.CodeInvalid
	}
	for _, c := range [][2]string{{"s1", ""}, {"s1", "."}, {"s1", ".."}, {"s1", "../escape"}, {"s1", "a/b"},
		{"s1", "/abs"}, {"", "name"}, {"..", "name"}} {
		if err := s.PutSecret(context.Background(), c[0], c[1], []byte("v")); !refused(err) {
			t.Errorf("put %q/%q: %v", c[0], c[1], err)
		}
		if err := s.DropSecret(context.Background(), c[0], c[1]); !refused(err) {
			t.Errorf("drop %q/%q: %v", c[0], c[1], err)
		}
	}
	if _, err := os.Stat(filepath.Join(r.root, layout.SecretsDir)); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("a refused name left the secrets directory: %v", err)
	}
}

// A link the agent planted at .pending (its own directory) is refused, and nothing is written where it points.
func TestPutSecret_plantedLink(t *testing.T) {
	t.Parallel()
	r, _ := secretRig(t)
	ctx := context.Background()
	if err := r.api.PutSecret(ctx, "s1", "k1", []byte("v")); err != nil {
		t.Fatal(err)
	}
	pending := filepath.Join(r.root, layout.SecretPendingDir("s1"))
	if err := os.RemoveAll(pending); err != nil {
		t.Fatal(err)
	}
	outside := t.TempDir()
	if err := os.Symlink(outside, pending); err != nil {
		t.Fatal(err)
	}
	if err := r.api.PutSecret(ctx, "s1", "k2", []byte("v")); err == nil {
		t.Error("put through a planted link succeeded")
	}
	if entries, _ := os.ReadDir(outside); len(entries) != 0 {
		t.Errorf("%d files written through the link", len(entries))
	}
}

// DropSecret removes one staged value and leaves the others and the session's secrets; one that is not there is no
// error.
func TestDropSecret(t *testing.T) {
	t.Parallel()
	r, _ := secretRig(t)
	ctx := context.Background()
	for _, n := range []string{"a", "b"} {
		if err := r.api.PutSecret(ctx, "s1", n, []byte("v-"+n)); err != nil {
			t.Fatal(err)
		}
	}
	// A secret the host moved in earlier under the same name.
	earlier := filepath.Join(r.root, layout.SecretFile("s1", "a"))
	if err := os.WriteFile(earlier, []byte("earlier"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := r.api.DropSecret(ctx, "s1", "a"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(r.root, layout.SecretPendingFile("s1", "a"))); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("dropped staged value still there: %v", err)
	}
	if _, err := os.Stat(earlier); err != nil {
		t.Errorf("the drop removed the session's secret: %v", err)
	}
	checkStaged(t, r, "b", []byte("v-b"))
	if err := r.api.DropSecret(ctx, "s1", "a"); err != nil {
		t.Errorf("dropping a missing staged value: %v", err)
	}
	if err := r.api.DropSecret(ctx, "never", "x"); err != nil {
		t.Errorf("dropping a secret of a session without any: %v", err)
	}
}

// Stopping a session removes its secrets directory, staged values and secrets alike, with remove false and true, and
// leaves another session's.
func TestStopSession_removesSecrets(t *testing.T) {
	t.Parallel()
	for _, remove := range []bool{false, true} {
		r, _ := secretRig(t)
		ctx := context.Background()
		if _, err := r.api.EnsureSession(ctx, sessionSpec("s2", "other", "trick77/toolkit")); err != nil {
			t.Fatal(err)
		}
		for _, id := range []string{"s1", "s2"} {
			if err := r.api.PutSecret(ctx, id, "token", []byte("v")); err != nil {
				t.Fatal(err)
			}
		}
		if err := os.WriteFile(filepath.Join(r.root, layout.SecretFile("s1", "db")), []byte("v"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := r.api.StopSession(ctx, "s1", remove); err != nil {
			t.Fatalf("stop (remove %v): %v", remove, err)
		}
		dir := filepath.Join(r.root, layout.SecretsDir, "s1")
		if _, err := os.Stat(dir); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("remove %v: the session's secrets directory is left: %v", remove, err)
		}
		if _, err := os.Stat(filepath.Join(r.root, layout.SecretPendingFile("s2", "token"))); err != nil {
			t.Errorf("remove %v: another session's staged value went too: %v", remove, err)
		}
	}
}
