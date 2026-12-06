package supervisor

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"testing"

	"github.com/trick77/flow/internal/flowdproto"
	"github.com/trick77/flow/internal/layout"
)

func TestWritePreview(t *testing.T) {
	t.Parallel()
	s, _, _ := credSupervisor(t)
	ctx := context.Background()
	path := s.p(layout.PreviewFile)

	// Previews off from the start: there is nothing to remove.
	_ = s.PutEnv(ctx, flowdproto.Env{Revision: 1})
	if _, err := os.Stat(path); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("preview file without settings: %v", err)
	}

	_ = s.PutEnv(ctx, flowdproto.Env{Revision: 2,
		Preview: &flowdproto.Preview{Scheme: "https", Domain: "preview.example.com"}})
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if want := `{"scheme":"https","domain":"preview.example.com","port":0}` + "\n"; string(b) != want {
		t.Fatalf("preview.json\n got %s\nwant %s", b, want)
	}
	if fi, err := os.Stat(path); err != nil || fi.Mode().Perm() != 0o644 {
		t.Errorf("preview.json mode %v %v", fi, err)
	}

	// An older push changes nothing.
	_ = s.PutEnv(ctx, flowdproto.Env{Revision: 1})
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("an older push removed it: %v", err)
	}

	_ = s.PutEnv(ctx, flowdproto.Env{Revision: 3})
	if _, err := os.Stat(path); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("a push without settings left it: %v", err)
	}
}

func TestWritePreviewOwed(t *testing.T) {
	t.Parallel()
	s, _, _ := credSupervisor(t)
	ctx := context.Background()
	path := s.p(layout.PreviewFile)
	// A non-empty directory where the file should be: the rename over it fails, and so does a removal.
	if err := os.MkdirAll(path+"/x", 0o755); err != nil {
		t.Fatal(err)
	}
	owed := func() bool {
		s.mu.Lock()
		defer s.mu.Unlock()
		return s.previewOwed
	}
	_ = s.PutEnv(ctx, flowdproto.Env{Revision: 2,
		Preview: &flowdproto.Preview{Scheme: "http", Domain: "localhost", Port: 8080}})
	if !owed() {
		t.Fatal("a failed write is not owed")
	}
	if err := os.RemoveAll(path); err != nil {
		t.Fatal(err)
	}

	// An older push retries the write owed, with the settings held.
	_ = s.PutEnv(ctx, flowdproto.Env{Revision: 1})
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if want := `{"scheme":"http","domain":"localhost","port":8080}` + "\n"; string(b) != want {
		t.Fatalf("owed write\n got %s\nwant %s", b, want)
	}
	if owed() {
		t.Error("still owed after a write")
	}

	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(path+"/x", 0o755); err != nil {
		t.Fatal(err)
	}
	_ = s.PutEnv(ctx, flowdproto.Env{Revision: 3})
	if !owed() {
		t.Error("a failed removal is not owed")
	}
}
