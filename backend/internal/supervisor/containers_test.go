package supervisor

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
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
	log := r.log
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}
	s := New(Options{Version: "test", Root: r.root, Units: units, Run: run, Exe: "flowd",
		HostArgs: []string{"--pace", "0"}, CloneBase: "file://" + r.base, Log: log})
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
	sock, ln := shortSocket(t)
	d := &fakeDocker{sock: sock, containers: containers}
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
	t.Parallel()
	dir := "/work/p/.sessions/ab"
	for _, tc := range []struct {
		name string
		c    container
		want bool
	}{
		{"compose below", container{Labels: map[string]string{composeWorkingDir: dir + "/repo"}}, true},
		{"compose of a prefix sibling", container{Labels: map[string]string{composeWorkingDir: dir + "c/repo"}}, false},
		{"bind below", container{Mounts: []containerMount{{Type: "bind", Source: dir + "/repo"}}}, true},
		{"bind of a prefix sibling", container{Mounts: []containerMount{{Type: "bind", Source: dir + "c"}}}, false},
		{"volume only", container{Mounts: []containerMount{{Type: "volume", Source: dir + "/repo"}}}, false},
	} {
		if got := sessionContainer(tc.c, dir); got != tc.want {
			t.Errorf("%s: %v, want %v", tc.name, got, tc.want)
		}
	}
}

// Archive removes the session's containers (Compose below the session directory, a bind mount of a worktree) and
// keeps those of another session whose directory shares the name's prefix and those with only a volume there.
func TestStopWithRemove_removesSessionContainers(t *testing.T) {
	t.Parallel()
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
		mountContainer("volume", "volume", layout.Worktree(testPD, "demo", "toolkit")),
	)
	r.flowdWith(ExecRunner{}, d.sock)
	if err := r.api.StopSession(ctx, "s1", true); err != nil {
		t.Fatal(err)
	}
	if got := d.removed(); !slices.Equal(got, []string{"bind", "compose"}) {
		t.Errorf("removed %v, want [bind compose]", got)
	}
}

// A container that cannot be removed fails the archive as ErrCleanupIncomplete, across the HTTP hop. The claim stays
// (the container still runs on the path), so the retry is not refused as another session's: it still finds the
// container by its mount, removes it and releases the claim.
func TestStopWithRemove_containerRemovalFails(t *testing.T) {
	t.Parallel()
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
	claim := filepath.Join(r.root, layout.SessionClaim(testPD, "demo"))
	if _, err := os.Stat(claim); err != nil {
		t.Errorf("claim released after the failed container removal: %v", err)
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
	if _, err := os.Stat(claim); err == nil {
		t.Error("claim kept after the retry")
	}
}

// Docker reports a bind mount's Source resolved: with the work volume behind a link, a container mounting the
// resolved session directory is the session's all the same; one of a sibling directory is not.
func TestRemoveSessionContainers_symlinkedWorkRoot(t *testing.T) {
	t.Parallel()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	dir := layout.SessionDir(testPD, "demo")
	volume := "/data/flow-work"
	if err := os.MkdirAll(filepath.Join(root, volume, strings.TrimPrefix(dir, layout.WorkVolume)), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(root, filepath.Dir(layout.WorkVolume)), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(root, volume), filepath.Join(root, layout.WorkVolume)); err != nil {
		t.Fatal(err)
	}
	resolved := volume + strings.TrimPrefix(dir, layout.WorkVolume)
	s := New(Options{Root: root, Log: slog.New(slog.DiscardHandler)})
	dirs := s.sessionDirs(dir)
	d := newFakeDocker(t, mountContainer("resolved", "bind", resolved+"/toolkit"),
		mountContainer("sibling", "bind", resolved+"x/toolkit"))
	s.dockerSock = d.sock
	if err := s.removeSessionContainers(context.Background(), dirs); err != nil {
		t.Fatal(err)
	}
	if got := d.removed(); !slices.Equal(got, []string{"resolved"}) {
		t.Errorf("removed %v, want [resolved]", got)
	}
}

// writeDockerUserUnit puts the rootless daemon's user unit below root: the image runs Docker rootless.
func writeDockerUserUnit(t *testing.T, root string) {
	t.Helper()
	p := filepath.Join(root, layout.DockerUserUnit)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte("[Service]\n"), 0o644); err != nil { //nolint:gosec // test fixture
		t.Fatal(err)
	}
}

// The user unit below Root, not a socket, picks the rootless daemon: its socket, volume root and agent environment.
func TestDockerDaemonChoice(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	s := New(Options{Root: root, Log: slog.New(slog.DiscardHandler)})
	if s.rootlessDocker() || s.activeDockerSock() != filepath.Join(root, dockerSocket) ||
		s.dockerVolumes() != dockerVolumeRoot || s.agentDockerEnv() != nil {
		t.Errorf("no unit: rootless %v, socket %q, volumes %q, env %q", s.rootlessDocker(), s.activeDockerSock(),
			s.dockerVolumes(), s.agentDockerEnv())
	}
	writeDockerUserUnit(t, root)
	want := []string{"XDG_RUNTIME_DIR=/run/user/65532", "DOCKER_HOST=unix:///run/user/65532/docker.sock"}
	if !s.rootlessDocker() || s.activeDockerSock() != filepath.Join(root, layout.AgentDockerSock) ||
		s.dockerVolumes() != layout.AgentVolumeRoot || !slices.Equal(s.agentDockerEnv(), want) {
		t.Errorf("unit: rootless %v, socket %q, volumes %q, env %q", s.rootlessDocker(), s.activeDockerSock(),
			s.dockerVolumes(), s.agentDockerEnv())
	}
}

// With the user unit, an archive removes the session's containers through the rootless daemon; its socket missing
// (right after a boot) is Docker unreachable, never the rootful daemon. Rootful, a missing socket is no Docker in the
// sandbox, nothing to remove.
func TestRemoveSessionContainers_rootless(t *testing.T) {
	t.Parallel()
	dirs := []string{layout.SessionDir(testPD, "demo")}
	root := t.TempDir()
	writeDockerUserUnit(t, root)
	rootless := newFakeDocker(t, composeContainer("web", layout.Worktree(testPD, "demo", "toolkit")))
	rootful := newFakeDocker(t, composeContainer("web", layout.Worktree(testPD, "demo", "toolkit")))
	s := New(Options{Root: root, Log: slog.New(slog.DiscardHandler)})
	s.dockerSock, s.rootlessSock = rootful.sock, rootless.sock
	if err := s.removeSessionContainers(context.Background(), dirs); err != nil {
		t.Fatal(err)
	}
	if got := rootless.removed(); !slices.Equal(got, []string{"web"}) || len(rootful.removed()) != 0 {
		t.Errorf("rootless removed %v, rootful %v", got, rootful.removed())
	}
	s.rootlessSock = filepath.Join(root, "missing.sock")
	if err := s.removeSessionContainers(context.Background(), dirs); !errors.Is(err, fs.ErrNotExist) ||
		len(rootful.removed()) != 0 {
		t.Errorf("socket missing: %v, rootful removed %v", err, rootful.removed())
	}
	rf := New(Options{Root: t.TempDir(), Log: slog.New(slog.DiscardHandler)})
	rf.dockerSock = filepath.Join(root, "missing.sock")
	if err := rf.removeSessionContainers(context.Background(), dirs); err != nil {
		t.Errorf("rootful socket missing: %v", err)
	}
}

// systemctlRunner answers the rootless daemon's state query with out (or err) and records what ran.
type systemctlRunner struct {
	mu   sync.Mutex
	out  string
	err  error
	cmds []Cmd
}

func (r *systemctlRunner) Run(_ context.Context, c Cmd) ([]byte, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.cmds = append(r.cmds, c)
	if c.Name != "systemctl" {
		return nil, errors.New("unexpected command " + c.Name)
	}
	return []byte(r.out), r.err
}

func (r *systemctlRunner) ran() []Cmd {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.cmds)
}

// The rootless daemon unreachable asks its user unit as root: down with nothing starting it is nothing to remove,
// any other answer is an error the archive retries.
func TestRemoveSessionContainers_rootlessDown(t *testing.T) {
	t.Parallel()
	dirs := []string{layout.SessionDir(testPD, "demo")}
	wantArgs := []string{"--machine=flow@.host", "--user", "show", "docker.service", "-p", "ActiveState", "-p", "Job"}
	for _, tc := range []struct {
		name    string
		out     string
		wantErr bool
	}{
		{name: "missing inactive", out: "ActiveState=inactive\nJob=\n"},
		{name: "missing active", out: "ActiveState=active\nJob=\n", wantErr: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			root := t.TempDir()
			writeDockerUserUnit(t, root)
			run := &systemctlRunner{out: tc.out}
			s := New(Options{Root: root, Run: run, Log: slog.New(slog.DiscardHandler)})
			s.rootlessSock = filepath.Join(root, "missing.sock")
			err := s.removeSessionContainers(context.Background(), dirs)
			if (err != nil) != tc.wantErr {
				t.Errorf("err %v, want error %v", err, tc.wantErr)
			}
			cmds := run.ran()
			if len(cmds) != 1 || cmds[0].AsAgent || !slices.Equal(cmds[0].Args, wantArgs) {
				t.Errorf("ran %+v, want one systemctl %q as root", cmds, wantArgs)
			}
		})
	}
}

// shortSocket listens on a unix socket below a short temporary directory, closed at the test's end.
func shortSocket(t *testing.T) (string, net.Listener) {
	t.Helper()
	dir, err := os.MkdirTemp("", "dk") // unix socket paths are short
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	sock := filepath.Join(dir, "docker.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Skipf("unix socket: %v", err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	return sock, ln
}
