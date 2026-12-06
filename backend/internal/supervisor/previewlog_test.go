package supervisor

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/trick77/flow/internal/flowdproto"
	"github.com/trick77/flow/internal/layout"
)

func testPreviewLog(path string) flowdproto.PreviewLog {
	at := time.Date(2026, 12, 5, 14, 5, 0, 0, time.UTC)
	item := flowdproto.PreviewLogItem{Seq: 7, At: at, Method: "GET", Path: path, Port: 5173, Status: 200, Ms: 1.5}
	bad := flowdproto.PreviewLogItem{Seq: 8, At: at, Method: "POST", Path: "/api", Port: 0, Status: 500, Ms: 12}
	return flowdproto.PreviewLog{Log: "log-1", AsOf: at, Items: []flowdproto.PreviewLogItem{item, bad},
		Errors: []flowdproto.PreviewLogItem{bad}}
}

// readPreviewLog reads the session's file, checks root 0644 in the 0711 directory and decodes it.
func readPreviewLog(t *testing.T, root, id string) flowdproto.PreviewLog {
	t.Helper()
	p := filepath.Join(root, layout.PreviewLogFile(id))
	b, err := os.ReadFile(p) //nolint:gosec // test path
	if err != nil {
		t.Fatalf("preview log: %v", err)
	}
	fi, err := os.Stat(p)
	if err != nil {
		t.Fatal(err)
	}
	if fi.Mode().Perm() != 0o644 {
		t.Errorf("preview log mode %v, want 0644", fi.Mode().Perm())
	}
	di, err := os.Stat(filepath.Dir(p))
	if err != nil {
		t.Fatal(err)
	}
	if di.Mode().Perm() != 0o711 {
		t.Errorf("preview log directory mode %v, want 0711", di.Mode().Perm())
	}
	var l flowdproto.PreviewLog
	if err := json.Unmarshal(b, &l); err != nil {
		t.Fatal(err)
	}
	return l
}

func samePreviewLog(a, b flowdproto.PreviewLog) bool {
	x, _ := json.Marshal(a)
	y, _ := json.Marshal(b)
	return string(x) == string(y)
}

// A put through flowdclient and the handler writes the file, a second replaces it without a temp file left; a drop
// removes it and a second drop is no error.
func TestPreviewLog_putReplaceDrop(t *testing.T) {
	t.Parallel()
	r, _ := secretRig(t)
	ctx := context.Background()
	first := testPreviewLog("/first")
	if err := r.api.PutPreviewLog(ctx, "s1", first); err != nil {
		t.Fatal(err)
	}
	if got := readPreviewLog(t, r.root, "s1"); !samePreviewLog(got, first) {
		t.Errorf("preview log %+v, want %+v", got, first)
	}
	second := testPreviewLog("/second")
	second.Log = "log-2"
	if err := r.api.PutPreviewLog(ctx, "s1", second); err != nil {
		t.Fatal(err)
	}
	if got := readPreviewLog(t, r.root, "s1"); !samePreviewLog(got, second) {
		t.Errorf("replaced preview log %+v, want %+v", got, second)
	}
	entries, err := os.ReadDir(filepath.Join(r.root, layout.PreviewLogDir))
	if err != nil || len(entries) != 1 {
		t.Errorf("preview log directory: %d entries, want the file alone (%v)", len(entries), err)
	}
	for range 2 {
		if err := r.api.DropPreviewLog(ctx, "s1"); err != nil {
			t.Fatal(err)
		}
		if _, err := os.Lstat(filepath.Join(r.root, layout.PreviewLogFile("s1"))); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("preview log after drop: %v", err)
		}
	}
}

// An unknown session or a bad id is refused and writes nothing; a body over the limit is 413.
func TestPreviewLog_refusals(t *testing.T) {
	t.Parallel()
	r, _ := secretRig(t)
	ctx := context.Background()
	if err := r.api.PutPreviewLog(ctx, "nope", testPreviewLog("/")); !errors.Is(err, flowdproto.ErrNotFound) {
		t.Errorf("unknown session: %v", err)
	}
	if err := r.api.PutPreviewLog(ctx, ".x", testPreviewLog("/")); !errors.Is(err, flowdproto.ErrInvalid) {
		t.Errorf("bad id: %v", err)
	}
	if err := r.api.DropPreviewLog(ctx, ".x"); !errors.Is(err, flowdproto.ErrInvalid) {
		t.Errorf("drop with a bad id: %v", err)
	}
	if _, err := os.Lstat(filepath.Join(r.root, layout.PreviewLogFile("nope"))); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("refused put wrote a file: %v", err)
	}
	for _, c := range []struct {
		body string
		want int
	}{
		{`{"log":`, http.StatusBadRequest},
		{`{"log":"` + strings.Repeat("x", flowdproto.MaxPreviewLog) + `"}`, http.StatusRequestEntityTooLarge},
	} {
		req, err := http.NewRequestWithContext(ctx, http.MethodPut, r.srv.URL+"/v1/sessions/s1/preview-log",
			strings.NewReader(c.body))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer tok")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		if resp.StatusCode != c.want {
			t.Errorf("body of %d bytes: %d, want %d", len(c.body), resp.StatusCode, c.want)
		}
	}
	if _, err := os.Lstat(filepath.Join(r.root, layout.PreviewLogFile("s1"))); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("refused body wrote a file: %v", err)
	}
}

// An archive (StopSession with remove) removes the session's preview log; a plain stop keeps it.
func TestPreviewLog_archiveRemoves(t *testing.T) {
	t.Parallel()
	r, _ := secretRig(t)
	ctx := context.Background()
	if err := r.api.PutPreviewLog(ctx, "s1", testPreviewLog("/")); err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(r.root, layout.PreviewLogFile("s1"))
	if err := r.api.StopSession(ctx, "s1", false); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(p); err != nil {
		t.Errorf("preview log after a plain stop: %v", err)
	}
	if err := r.api.StopSession(ctx, "s1", true); err != nil && !errors.Is(err, flowdproto.ErrCleanupIncomplete) {
		t.Fatal(err)
	}
	if _, err := os.Lstat(p); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("preview log after an archive: %v", err)
	}
}

// An archive whose spec cannot be read still removes the preview log; the archive itself may fail.
func TestPreviewLog_archiveCorruptSpecRemoves(t *testing.T) {
	t.Parallel()
	r, _ := secretRig(t)
	ctx := context.Background()
	if err := r.api.PutPreviewLog(ctx, "s1", testPreviewLog("/")); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(r.root, layout.SessionSpecFile("s1")), []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	_ = r.api.StopSession(ctx, "s1", true)
	if _, err := os.Lstat(filepath.Join(r.root, layout.PreviewLogFile("s1"))); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("preview log after an archive with a corrupt spec: %v", err)
	}
}

// dropSession (a project's cleanup) removes the session's preview log; a plain stop keeps it.
func TestPreviewLog_dropSessionRemoves(t *testing.T) {
	t.Parallel()
	r, _ := secretRig(t)
	ctx := context.Background()
	if err := r.api.PutPreviewLog(ctx, "s1", testPreviewLog("/")); err != nil {
		t.Fatal(err)
	}
	if err := r.api.StopSession(ctx, "s1", false); err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(r.root, layout.PreviewLogFile("s1"))
	if _, err := os.Stat(p); err != nil {
		t.Errorf("preview log after a plain stop: %v", err)
	}
	s := New(Options{Root: r.root, Units: r.units, Log: slog.New(slog.DiscardHandler)})
	if err := s.dropSession(ctx, "s1"); err != nil && !errors.Is(err, flowdproto.ErrCleanupIncomplete) {
		t.Fatal(err)
	}
	if _, err := os.Lstat(p); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("preview log after dropSession: %v", err)
	}
}
