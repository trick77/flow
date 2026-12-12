package supervisor

import (
	"context"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/trick77/flow/internal/flowdproto"
	"github.com/trick77/flow/internal/layout"
)

// The file lands in the checks directory beside .sessions, replaced whole, nothing left aside; a link the agent planted
// in its place is replaced, not followed, one in the directory's place refused; a project directory not there is
// not_found, a bad name invalid, a body too large 413.
func TestPutFlakyTests(t *testing.T) {
	t.Parallel()
	r, _ := secretRig(t)
	ctx := context.Background()
	file := filepath.Join(r.root, layout.FlakyTestsFile(testPD))
	for _, text := range []string{"# Flaky tests\n\n- TestA\n", "# Flaky tests\n\nNone seen.\n"} {
		if err := r.api.PutFlakyTests(ctx, testPD, []byte(text)); err != nil {
			t.Fatal(err)
		}
		got, err := os.ReadFile(file) //nolint:gosec // test path
		if err != nil || string(got) != text {
			t.Fatalf("file %q %v, want %q", got, err, text)
		}
	}
	fi, err := os.Stat(file)
	if err != nil || fi.Mode().Perm() != 0o640 {
		t.Fatalf("mode %v %v", fi.Mode(), err)
	}
	if fi, err := os.Lstat(filepath.Dir(file)); err != nil || !fi.IsDir() || fi.Mode().Perm() != 0o750 {
		t.Fatalf("checks dir %v %v", fi, err)
	}
	entries, err := os.ReadDir(filepath.Dir(file))
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), ".tmp-") {
			t.Errorf("left %s", e.Name())
		}
	}

	outside := filepath.Join(t.TempDir(), "outside")
	if err := os.WriteFile(outside, []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(file); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, file); err != nil {
		t.Fatal(err)
	}
	if err := r.api.PutFlakyTests(ctx, testPD, []byte("new\n")); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(outside); string(b) != "keep" { //nolint:gosec // test path
		t.Fatalf("followed the planted link: %q", b)
	}
	if fi, err := os.Lstat(file); err != nil || fi.Mode()&os.ModeSymlink != 0 {
		t.Fatalf("link not replaced: %v %v", fi, err)
	}
	dir := filepath.Dir(file)
	if err := os.RemoveAll(dir); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(t.TempDir(), dir); err != nil {
		t.Fatal(err)
	}
	if err := r.api.PutFlakyTests(ctx, testPD, []byte("new\n")); err == nil {
		t.Fatal("wrote through a link planted as the checks directory")
	}

	if err := r.api.PutFlakyTests(ctx, "nope-123456", []byte("x")); !errors.Is(err, flowdproto.ErrNotFound) {
		t.Errorf("missing project dir: %v", err)
	}
	if err := r.api.PutFlakyTests(ctx, "../x", []byte("x")); !errors.Is(err, flowdproto.ErrInvalid) {
		t.Errorf("bad project dir: %v", err)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPut, r.srv.URL+"/v1/projects/"+testPD+"/flaky-tests",
		strings.NewReader(strings.Repeat("x", flowdproto.MaxFlakyTests+1)))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer tok")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusRequestEntityTooLarge {
		t.Errorf("too large: %d", resp.StatusCode)
	}
}
