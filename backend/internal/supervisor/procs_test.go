package supervisor

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/trick77/flow/internal/event"
	"github.com/trick77/flow/internal/flowdproto"
	"github.com/trick77/flow/internal/host"
	"github.com/trick77/flow/internal/layout"
)

// fakeProcs is a cgroup v2 tree and a /proc of cwd links in a temporary directory; its signal ends a process (drops it
// from its cgroup.procs) unless it is stubborn and the signal is SIGTERM.
type fakeProcs struct {
	t        *testing.T
	cg, proc string
	mu       sync.Mutex
	groups   map[string][]int // cgroup.procs file → its pids
	stubborn map[int]bool
	sent     map[int][]syscall.Signal
}

func newFakeProcs(t *testing.T) *fakeProcs {
	dir := t.TempDir()
	return &fakeProcs{t: t, cg: filepath.Join(dir, "cg"), proc: filepath.Join(dir, "proc"), groups: map[string][]int{},
		stubborn: map[int]bool{}, sent: map[int][]syscall.Signal{}}
}

// add puts pid with cwd into the cgroup rel (below the cgroup root); rel "" puts it in no cgroup of the tree.
func (f *fakeProcs) add(rel string, pid int, cwd string) {
	f.t.Helper()
	pd := filepath.Join(f.proc, strconv.Itoa(pid))
	if err := os.MkdirAll(pd, 0o755); err != nil {
		f.t.Fatal(err)
	}
	if err := os.Symlink(cwd, filepath.Join(pd, "cwd")); err != nil {
		f.t.Fatal(err)
	}
	if rel == "" {
		return
	}
	file := filepath.Join(f.cg, rel, "cgroup.procs")
	f.groups[file] = append(f.groups[file], pid)
	f.write(file)
}

func (f *fakeProcs) write(file string) {
	f.t.Helper()
	var b strings.Builder
	for _, p := range f.groups[file] {
		b.WriteString(strconv.Itoa(p) + "\n")
	}
	if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
		f.t.Fatal(err)
	}
	if err := os.WriteFile(file, []byte(b.String()), 0o644); err != nil {
		f.t.Fatal(err)
	}
}

func (f *fakeProcs) signal(pid int, sig syscall.Signal) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.sent[pid] = append(f.sent[pid], sig)
	if sig == syscall.SIGTERM && f.stubborn[pid] {
		return nil
	}
	for file, pids := range f.groups {
		if i := slices.Index(pids, pid); i >= 0 {
			f.groups[file] = slices.Delete(pids, i, i+1)
			f.write(file)
			return nil
		}
	}
	return syscall.ESRCH
}

func (f *fakeProcs) supervisor(run Runner) *Supervisor {
	s := New(Options{Run: run, Log: slog.New(slog.DiscardHandler)})
	s.procs = procKill{cgroupRoot: f.cg, procRoot: f.proc, signal: f.signal, grace: 50 * time.Millisecond,
		poll: 5 * time.Millisecond}
	return s
}

// The processes of serve's cgroup tree working in the session directory end, a stubborn one by SIGKILL; serve itself,
// a sibling session sharing the name's prefix and a process outside the tree are never signalled.
func TestKillUnitProcs(t *testing.T) {
	f := newFakeProcs(t)
	unit := "system.slice/" + layout.OpenCodeUnit
	dir := "/srv/flow-work/work/p/.sessions/demo"
	f.add(unit, 100, dir+"/repo")                  // serve's main process
	f.add(unit, 101, dir+"/repo")                  // a background server
	f.add(unit+"/sub", 102, dir+"/repo (deleted)") // its worktree removed under it
	f.add(unit+"/sub", 103, "/srv/flow-work/work/p/.sessions/demo2/repo")
	f.add(unit+"/sub", 104, dir) // ignores SIGTERM
	f.add("", 200, dir+"/repo")  // not in serve's cgroup tree
	f.stubborn[104] = true
	run := &fakeRun{out: "100\n"}
	s := f.supervisor(run)
	if err := s.killUnitProcs(context.Background(), layout.OpenCodeUnit, dir); err != nil {
		t.Fatal(err)
	}
	term, kill := []syscall.Signal{syscall.SIGTERM}, []syscall.Signal{syscall.SIGTERM, syscall.SIGKILL}
	for pid, want := range map[int][]syscall.Signal{100: nil, 101: term, 102: term, 103: nil, 104: kill, 200: nil} {
		if got := f.sent[pid]; !slices.Equal(got, want) {
			t.Errorf("pid %d got %v, want %v", pid, got, want)
		}
	}
	if len(run.cmds) != 1 || !slices.Equal(run.cmds[0].Args, []string{"show", "-p", "MainPID", "--value",
		layout.OpenCodeUnit}) {
		t.Errorf("main process asked as %+v", run.cmds)
	}
}

// No cgroup (serve not running) is nothing to end, without asking systemd; a main process systemd cannot name fails
// before anything is signalled; a session directory of / is refused.
func TestKillUnitProcs_refusalsAndNothing(t *testing.T) {
	ctx := context.Background()
	dir := "/srv/flow-work/work/p/.sessions/demo"
	f := newFakeProcs(t)
	run := &fakeRun{out: "100\n"}
	if err := f.supervisor(run).killUnitProcs(ctx, layout.OpenCodeUnit, dir); err != nil || len(run.cmds) != 0 {
		t.Errorf("no cgroup: %v, %+v", err, run.cmds)
	}
	f.add("system.slice/"+layout.OpenCodeUnit, 101, dir+"/repo")
	if err := f.supervisor(&fakeRun{err: errors.New("systemctl failed")}).killUnitProcs(ctx, layout.OpenCodeUnit,
		dir); err == nil || len(f.sent) != 0 {
		t.Errorf("unknown main process: %v, sent %v", err, f.sent)
	}
	if err := f.supervisor(run).killUnitProcs(ctx, layout.OpenCodeUnit, "/"); err == nil || len(f.sent) != 0 {
		t.Errorf("session dir /: %v, sent %v", err, f.sent)
	}
}

// ocActiveUnits reports opencode serve active, so an archive's drop reaches the fake serve.
type ocActiveUnits struct{ *procUnits }

func (u ocActiveUnits) State(ctx context.Context, unit string) (flowdproto.UnitState, error) {
	if unit == layout.OpenCodeUnit {
		return flowdproto.UnitActive, nil
	}
	return u.procUnits.State(ctx, unit)
}

// An OpenCode session's archive drops it on serve, then ends its processes, both before its containers and worktrees
// go; a kill that fails leaves everything for a retry.
func TestStopWithRemove_openCodeDropAndKillFirst(t *testing.T) {
	r := newRig(t)
	ctx := context.Background()
	if _, err := r.api.EnsureSession(ctx, sessionSpec("s1", "demo", "trick77/toolkit")); err != nil {
		t.Fatal(err)
	}
	wt := filepath.Join(r.root, layout.Worktree(testPD, "demo", "toolkit"))
	d := newFakeDocker(t, mountContainer("bind", "bind", layout.Worktree(testPD, "demo", "toolkit")))
	var mu sync.Mutex
	var steps []string
	step := func(name string) {
		mu.Lock()
		defer mu.Unlock()
		if _, err := os.Stat(wt); err != nil {
			t.Errorf("%s: worktree already gone: %v", name, err)
		}
		if got := d.removed(); len(got) != 0 {
			t.Errorf("%s: containers already removed: %v", name, got)
		}
		steps = append(steps, name)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodDelete && r.URL.Path == "/api/session/ses_s1" {
			step("drop")
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()
	prev := openCodeBase
	openCodeBase = srv.URL
	t.Cleanup(func() { openCodeBase = prev })
	if err := os.MkdirAll(filepath.Join(r.root, filepath.Dir(layout.OpenCodeEnv)), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(r.root, layout.OpenCodeEnv),
		[]byte("OPENCODE_PASSWORD="+strings.Repeat("ab", 32)+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	s := New(Options{Version: "test", Root: r.root, Units: ocActiveUnits{r.units}, Run: ExecRunner{}, Exe: "flowd",
		Log: slog.New(slog.DiscardHandler)})
	s.dockerSock = d.sock
	sp, err := s.readSpec("s1")
	if err != nil {
		t.Fatal(err)
	}
	sp.Session.Provider = event.ProviderOpencode
	if err := s.writeSpec(sp); err != nil {
		t.Fatal(err)
	}
	killErr := errors.New("kill failed")
	s.killProcs = func(_ context.Context, unit, dir string) error {
		if unit != layout.OpenCodeUnit || dir != layout.SessionDir(testPD, "demo") {
			t.Errorf("kill in %s below %s", unit, dir)
		}
		step("kill")
		return killErr
	}
	if err := s.StopSession(ctx, "s1", true); !errors.Is(err, flowdproto.ErrCleanupIncomplete) {
		t.Fatalf("archive with a failing kill = %v, want ErrCleanupIncomplete", err)
	}
	if _, err := os.Stat(wt); err != nil {
		t.Errorf("worktree gone after the failed kill: %v", err)
	}
	killErr = nil
	if err := s.StopSession(ctx, "s1", true); err != nil {
		t.Fatal(err)
	}
	if want := []string{"drop", "kill", "drop", "kill"}; !slices.Equal(steps, want) {
		t.Errorf("steps %v, want %v", steps, want)
	}
	if got := d.removed(); !slices.Equal(got, []string{"bind"}) {
		t.Errorf("containers removed %v", got)
	}
	if _, err := os.Stat(wt); err == nil {
		t.Error("worktree kept")
	}
}

// A plain stop closes every terminal of the session, and only those.
func TestStopSession_closesTheSessionsTerminals(t *testing.T) {
	r := newTermRig(t)
	ctx := context.Background()
	dir := layout.SessionDir(testPD, "demo")
	if err := os.MkdirAll(filepath.Dir(r.sv.p(layout.SessionSpecFile("s1"))), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := r.sv.writeSpec(host.Spec{Session: flowdproto.SessionSpec{ProjectDir: testPD, ID: "s1", Name: "demo"}, Dir: dir}); err != nil {
		t.Fatal(err)
	}
	for _, tm := range []struct{ id, session string }{{"t1", "s1"}, {"t2", "s1"}, {"t3", "s2"}} {
		if _, err := r.api.EnsureTerminal(ctx, flowdproto.TerminalSpec{ID: tm.id, Session: tm.session, Dir: dir,
			Cols: 80, Rows: 24}); err != nil {
			t.Fatal(err)
		}
	}
	if err := r.sv.StopSession(ctx, "s1", false); err != nil {
		t.Fatal(err)
	}
	for id, running := range map[string]bool{"t1": false, "t2": false, "t3": true} {
		if st, _ := r.units.State(ctx, layout.TerminalUnit(id)); (st == flowdproto.UnitActive) != running {
			t.Errorf("terminal %s: %s, want running %v", id, st, running)
		}
	}
}
