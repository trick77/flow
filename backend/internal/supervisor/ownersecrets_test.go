package supervisor

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"slices"
	"testing"
	"time"

	"github.com/trick77/flow/internal/flowdproto"
	"github.com/trick77/flow/internal/layout"
)

func TestWriteOwnerSecrets(t *testing.T) {
	t.Parallel()
	s, _, _ := credSupervisor(t)
	ctx := context.Background()
	dir := s.p(layout.OwnerSecretsDir)
	file := func(name string) string { return s.p(layout.OwnerSecretFile(name)) }
	names := func() []string {
		t.Helper()
		entries, err := os.ReadDir(dir)
		if err != nil {
			t.Fatal(err)
		}
		var out []string
		for _, e := range entries {
			out = append(out, e.Name())
		}
		return out
	}

	_ = s.PutEnv(ctx, flowdproto.Env{Revision: 1, Secrets: map[string]string{
		"flow-api-token": "fake-token", "deploy.key": "fake-key\n", "Bad/Name": "fake"}})
	if got := names(); !slices.Equal(got, []string{"deploy.key", "flow-api-token"}) {
		t.Fatalf("files %v", got)
	}
	if b, err := os.ReadFile(file("deploy.key")); err != nil || string(b) != "fake-key\n" {
		t.Fatalf("deploy.key %q %v", b, err)
	}
	if fi, err := os.Stat(file("flow-api-token")); err != nil || fi.Mode().Perm() != 0o600 {
		t.Errorf("file mode %v %v", fi, err)
	}
	if fi, err := os.Stat(dir); err != nil || fi.Mode().Perm() != 0o755 {
		t.Errorf("dir mode %v %v", fi, err)
	}

	// A push that changes nothing leaves the directory alone; one the agent changed on disk is put back.
	old := time.Unix(1_000_000, 0)
	if err := os.Chtimes(dir, old, old); err != nil {
		t.Fatal(err)
	}
	_ = s.PutEnv(ctx, flowdproto.Env{Revision: 2, Secrets: map[string]string{
		"flow-api-token": "fake-token", "deploy.key": "fake-key\n"}})
	if fi, _ := os.Stat(dir); !fi.ModTime().Equal(old) {
		t.Errorf("an unchanged push touched the directory: %v", fi.ModTime())
	}
	if err := os.WriteFile(file("flow-api-token"), []byte("changed"), 0o600); err != nil {
		t.Fatal(err)
	}
	_ = s.PutEnv(ctx, flowdproto.Env{Revision: 3, Secrets: map[string]string{
		"flow-api-token": "fake-token", "deploy.key": "fake-key\n"}})
	if b, _ := os.ReadFile(file("flow-api-token")); string(b) != "fake-token" {
		t.Errorf("not put back: %q", b)
	}

	// An older push changes nothing; a newer one without a secret removes its file, one without any all of them.
	_ = s.PutEnv(ctx, flowdproto.Env{Revision: 2})
	if got := names(); len(got) != 2 {
		t.Fatalf("an older push changed the files: %v", got)
	}
	_ = s.PutEnv(ctx, flowdproto.Env{Revision: 4, Secrets: map[string]string{"deploy.key": "fake-key-2\n"}})
	if got := names(); !slices.Equal(got, []string{"deploy.key"}) {
		t.Fatalf("files %v", got)
	}
	_ = s.PutEnv(ctx, flowdproto.Env{Revision: 5})
	if got := names(); len(got) != 0 {
		t.Fatalf("files %v", got)
	}
}

// A write that failed is owed: the next push retries it, even one that is not newer.
func TestWriteOwnerSecrets_owed(t *testing.T) {
	t.Parallel()
	s, _, _ := credSupervisor(t)
	ctx := context.Background()
	dir := s.p(layout.OwnerSecretsDir)
	if err := os.MkdirAll(s.p(layout.Credentials), 0o711); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(dir, nil, 0o600); err != nil { // a file where the directory goes
		t.Fatal(err)
	}
	_ = s.PutEnv(ctx, flowdproto.Env{Revision: 2, Secrets: map[string]string{"flow-api-token": "fake-token"}})
	if _, err := os.Stat(s.p(layout.OwnerSecretFile("flow-api-token"))); err == nil {
		t.Fatal("written through a file")
	}
	if err := os.Remove(dir); err != nil {
		t.Fatal(err)
	}
	_ = s.PutEnv(ctx, flowdproto.Env{Revision: 1})
	if b, err := os.ReadFile(s.p(layout.OwnerSecretFile("flow-api-token"))); err != nil || string(b) != "fake-token" {
		t.Fatalf("owed write not retried: %q %v", b, err)
	}
	// Done: a further older push has nothing owed and changes nothing.
	if err := os.Remove(s.p(layout.OwnerSecretFile("flow-api-token"))); err != nil {
		t.Fatal(err)
	}
	_ = s.PutEnv(ctx, flowdproto.Env{Revision: 1})
	if _, err := os.Stat(s.p(layout.OwnerSecretFile("flow-api-token"))); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("an older push wrote without anything owed: %v", err)
	}
}
