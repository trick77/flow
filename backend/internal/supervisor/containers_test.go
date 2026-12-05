package supervisor

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/trick77/flow/internal/flowdclient"
	"github.com/trick77/flow/internal/flowdproto"
	"github.com/trick77/flow/internal/layout"
)

// flowdWith restarts flowd as flowd() does, with run as its Runner and, when set, sock as its Docker socket.
func (r *rig) flowdWith(run Runner, sock string) {
	if r.srv != nil {
		r.srv.CloseClientConnections()
		r.srv.Close()
	}
	var units Units = r.units
	if r.over != nil {
		units = r.over
	}
	s := New(Options{Version: "test", Root: r.root, Units: units, Run: run, Exe: "flowd",
		HostArgs: []string{"--pace", "0"}, CloneBase: "file://" + r.base, Log: slog.New(slog.DiscardHandler)})
	if sock != "" {
		s.dockerSock = sock
	}
	s.Reattach(context.Background())
	r.srv = httptest.NewServer(s.Handler("tok"))
	r.t.Cleanup(r.srv.Close)
	r.api = flowdclient.NewDialer().Dial(flowdproto.Endpoint{Address: strings.TrimPrefix(r.srv.URL, "http://"), Token: "tok"})
}

// fakeDocker is a Docker Engine on a unix socket: it lists its containers (all=1 required) and records the forced
// removals; deleteStatus, when set, answers every removal.
type fakeDocker struct {
	sock         string
	mu           sync.Mutex
	containers   []map[string]any
	deleted      []string
	deleteStatus int
}

func newFakeDocker(t *testing.T, containers ...map[string]any) *fakeDocker {
	t.Helper()
	dir, err := os.MkdirTemp("", "dk") // unix socket paths are short
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	d := &fakeDocker{sock: filepath.Join(dir, "docker.sock"), containers: containers}
	ln, err := net.Listen("unix", d.sock)
	if err != nil {
		t.Skipf("unix socket: %v", err)
	}
	srv := &http.Server{ReadHeaderTimeout: time.Second, Handler: http.HandlerFunc(d.serve)}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() { _ = srv.Close() })
	return d
}

func (d *fakeDocker) serve(w http.ResponseWriter, r *http.Request) {
	d.mu.Lock()
	defer d.mu.Unlock()
	switch {
	case r.Method == http.MethodGet && r.URL.Path == "/containers/json":
		if r.URL.Query().Get("all") != "1" {
			http.Error(w, "all=1 expected", http.StatusBadRequest)
			return
		}
		_ = json.NewEncoder(w).Encode(d.containers)
	case r.Method == http.MethodDelete && strings.HasPrefix(r.URL.Path, "/containers/"):
		if r.URL.Query().Get("force") != "1" || r.URL.Query().Has("v") {
			http.Error(w, "force=1 without v expected", http.StatusBadRequest)
			return
		}
		if d.deleteStatus != 0 {
			http.Error(w, "refused", d.deleteStatus)
			return
		}
		d.deleted = append(d.deleted, strings.TrimPrefix(r.URL.Path, "/containers/"))
		w.WriteHeader(http.StatusNoContent)
	default:
		http.NotFound(w, r)
	}
}

func (d *fakeDocker) removed() []string {
	d.mu.Lock()
	defer d.mu.Unlock()
	out := slices.Clone(d.deleted)
	slices.Sort(out)
	return out
}

func composeContainer(id, workingDir string) map[string]any {
	return map[string]any{"Id": id, "State": "running", "Labels": map[string]string{composeWorkingDir: workingDir}}
}

func mountContainer(id, typ, source string) map[string]any {
	return map[string]any{"Id": id, "State": "exited", "Mounts": []map[string]string{{"Type": typ, "Source": source,
		"Name": "vol"}}}
}

// A container belongs to a session by its Compose directory or a bind mount at or below the session directory, by
// path components; a volume mount alone or a sibling directory sharing the name's prefix is not the session's.
func TestSessionContainer(t *testing.T) {
	dir := "/work/p/.sessions/ab"
	for _, tc := range []struct {
		name string
		c    container
		want bool
	}{
		{"compose below", container{Labels: map[string]string{composeWorkingDir: dir + "/repo"}}, true},
		{"compose at", container{Labels: map[string]string{composeWorkingDir: dir + "/"}}, true},
		{"compose of a prefix sibling", container{Labels: map[string]string{composeWorkingDir: dir + "c/repo"}}, false},
		{"bind below", container{Mounts: []containerMount{{Type: "bind", Source: dir + "/repo"}}}, true},
		{"bind of a prefix sibling", container{Mounts: []containerMount{{Type: "bind", Source: dir + "c"}}}, false},
		{"bind above", container{Mounts: []containerMount{{Type: "bind", Source: "/work/p"}}}, false},
		{"volume only", container{Mounts: []containerMount{{Type: "volume", Source: dir + "/repo"}}}, false},
		{"nothing", container{}, false},
	} {
		if got := sessionContainer(tc.c, dir); got != tc.want {
			t.Errorf("%s: %v, want %v", tc.name, got, tc.want)
		}
	}
}

// Archive removes the session's containers (Compose below the session directory, a bind mount of a worktree) and
// keeps those of another session whose directory shares the name's prefix and those with only a volume there.
func TestStopWithRemove_removesSessionContainers(t *testing.T) {
	r := newRig(t)
	ctx := context.Background()
	if _, err := r.api.EnsureSession(ctx, sessionSpec("s1", "demo", "trick77/toolkit")); err != nil {
		t.Fatal(err)
	}
	sessionDir := layout.SessionDir(testPD, "demo")
	d := newFakeDocker(t,
		composeContainer("compose", layout.Worktree(testPD, "demo", "toolkit")),
		mountContainer("bind", "bind", layout.Worktree(testPD, "demo", "toolkit")),
		composeContainer("other", sessionDir+"x/toolkit"),
		mountContainer("othermount", "bind", sessionDir+"x"),
		mountContainer("volume", "volume", layout.Worktree(testPD, "demo", "toolkit")),
	)
	r.flowdWith(ExecRunner{}, d.sock)
	if err := r.api.StopSession(ctx, "s1", true); err != nil {
		t.Fatal(err)
	}
	if got := d.removed(); !slices.Equal(got, []string{"bind", "compose"}) {
		t.Errorf("removed %v, want [bind compose]", got)
	}
	if _, err := os.Stat(filepath.Join(r.root, layout.Worktree(testPD, "demo", "toolkit"))); err == nil {
		t.Error("worktree kept")
	}
}

// A container that cannot be removed fails the archive as ErrCleanupIncomplete, across the HTTP hop, before anything
// else goes: the worktree stays for the retry.
func TestStopWithRemove_containerRemovalFails(t *testing.T) {
	r := newRig(t)
	ctx := context.Background()
	if _, err := r.api.EnsureSession(ctx, sessionSpec("s1", "demo", "trick77/toolkit")); err != nil {
		t.Fatal(err)
	}
	d := newFakeDocker(t, mountContainer("bind", "bind", layout.Worktree(testPD, "demo", "toolkit")))
	d.deleteStatus = http.StatusInternalServerError
	r.flowdWith(ExecRunner{}, d.sock)
	err := r.api.StopSession(ctx, "s1", true)
	if !errors.Is(err, flowdproto.ErrCleanupIncomplete) {
		t.Fatalf("archive = %v, want ErrCleanupIncomplete", err)
	}
	if _, err := os.Stat(filepath.Join(r.root, layout.Worktree(testPD, "demo", "toolkit"))); err != nil {
		t.Errorf("worktree gone after the failed archive: %v", err)
	}
	if got := gitOut(t, filepath.Join(r.root, layout.Checkout(testPD, "toolkit")), "branch", "--list", "flow/demo"); got == "" {
		t.Error("branch gone after the failed archive")
	}
	d.mu.Lock()
	d.deleteStatus = 0
	d.mu.Unlock()
	if err := r.api.StopSession(ctx, "s1", true); err != nil {
		t.Fatalf("retry: %v", err)
	}
	if got := d.removed(); !slices.Equal(got, []string{"bind"}) {
		t.Errorf("removed %v on retry", got)
	}
}

// No Docker socket (no Docker in the sandbox) is nothing to remove.
func TestRemoveSessionContainers_noSocket(t *testing.T) {
	s := New(Options{Root: t.TempDir(), Log: slog.New(slog.DiscardHandler)})
	if err := s.removeSessionContainers(context.Background(), layout.SessionDir(testPD, "demo")); err != nil {
		t.Error(err)
	}
}
