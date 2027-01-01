package supervisor

import (
	"errors"
	"log/slog"
	"math"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/trick77/flow/internal/flowdclient"
	"github.com/trick77/flow/internal/flowdproto"
	"github.com/trick77/flow/internal/layout"
)

// A work volume below the minimum refuses a start before anything is written or started, and the refusal reaches
// Flow as ErrWorkFull. Production sets no minimum: without the default, 16 MiB, it would never refuse.
func TestEnsureSession_refusesAFullWorkVolume(t *testing.T) {
	if got := New(Options{Root: t.TempDir()}).o.MinWorkFree; got != 16<<20 {
		t.Errorf("default minimum %d bytes, want 16 MiB", got)
	}
	r := newRig(t)
	if err := os.MkdirAll(filepath.Join(r.root, layout.WorkVolume), 0o750); err != nil {
		t.Fatal(err)
	}
	if _, _, ok := diskUsage(filepath.Join(r.root, layout.WorkVolume)); !ok {
		t.Skip("no disk usage on this system")
	}
	s := New(Options{Version: "test", Root: r.root, Units: r.units, Run: ExecRunner{}, Exe: "flowd",
		HostArgs: []string{"--pace", "0"}, CloneBase: "file://" + r.base, Log: slog.New(slog.DiscardHandler),
		MinWorkFree: math.MaxInt64})
	srv := httptest.NewServer(s.Handler("tok"))
	t.Cleanup(srv.Close)
	api := flowdclient.NewDialer().Dial(flowdproto.Endpoint{Address: strings.TrimPrefix(srv.URL, "http://"), Token: "tok"})
	if err := api.PutEnv(t.Context(), flowdproto.Env{Revision: 1}); err != nil {
		t.Fatal(err)
	}
	_, err := api.EnsureSession(t.Context(), sessionSpec("s1", "demo", "trick77/toolkit"))
	if !errors.Is(err, flowdproto.ErrWorkFull) || len(r.units.started) != 0 {
		t.Errorf("start on a full work volume: %v (starts %v), want ErrWorkFull and none", err, r.units.started)
	}
	if _, err := os.Stat(filepath.Join(r.root, layout.SessionSpecFile("s1"))); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the refused start left a spec: %v", err)
	}
}
