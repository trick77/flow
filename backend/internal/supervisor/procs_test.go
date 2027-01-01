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
func TestKillOpenCodeProcs(t *testing.T) {
	t.Parallel()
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
	if err := s.killOpenCodeProcs(context.Background(), []string{dir}); err != nil {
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

// A process forked while the others end is ended too, whether its parent was going on SIGTERM or on SIGKILL.
func TestKillOpenCodeProcs_forkedMeanwhile(t *testing.T) {
	t.Parallel()
	unit := "system.slice/" + layout.OpenCodeUnit
	dir := "/srv/flow-work/work/p/.sessions/demo"
	for _, tc := range []struct {
		on    syscall.Signal // the parent's signal that the fork comes with
		grace time.Duration
	}{{syscall.SIGTERM, 30 * time.Second}, {syscall.SIGKILL, 0}} {
		f := newFakeProcs(t)
		f.add(unit, 101, dir+"/repo")
		f.stubborn[101] = tc.on == syscall.SIGKILL
		s := f.supervisor(&fakeRun{out: "100\n"})
		s.procs.grace = tc.grace
		s.procs.signal = func(pid int, sig syscall.Signal) error {
			if pid == 101 && sig == tc.on {
				f.add(unit, 102, dir+"/repo")
			}
			return f.signal(pid, sig)
		}
		if err := s.killOpenCodeProcs(context.Background(), []string{dir}); err != nil {
			t.Fatal(err)
		}
		if got := f.sent[102]; !slices.Equal(got, []syscall.Signal{tc.on}) {
			t.Errorf("forked on %v: got %v, want %v", tc.on, got, tc.on)
		}
	}
}

// A session directory of / is refused before anything is signalled.
func TestKillOpenCodeProcs_rootRefused(t *testing.T) {
	t.Parallel()
	f := newFakeProcs(t)
	f.add("system.slice/"+layout.OpenCodeUnit, 101, "/srv/flow-work/work/p/.sessions/demo/repo")
	if err := f.supervisor(&fakeRun{out: "100\n"}).killOpenCodeProcs(context.Background(), []string{"/"}); err == nil ||
		len(f.sent) != 0 {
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
// go; a kill that fails keeps nothing else from going, ends in ErrCleanupIncomplete, and a retry kills again.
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
	first := true
	step := func(name string) {
		mu.Lock()
		defer mu.Unlock()
		if first {
			if _, err := os.Stat(wt); err != nil {
				t.Errorf("%s: worktree already gone: %v", name, err)
			}
			if got := d.removed(); len(got) != 0 {
				t.Errorf("%s: containers already removed: %v", name, got)
			}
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
		Log: slog.New(slog.DiscardHandler), HostWait: rigHostWait})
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
	s.killProcs = func(_ context.Context, dirs []string) error {
		if len(dirs) == 0 || dirs[0] != layout.SessionDir(testPD, "demo") {
			t.Errorf("kill below %v", dirs)
		}
		step("kill")
		return killErr
	}
	err = s.StopSession(ctx, "s1", true)
	if !errors.Is(err, flowdproto.ErrCleanupIncomplete) || !errors.Is(err, killErr) {
		t.Fatalf("archive with a failing kill = %v, want ErrCleanupIncomplete with the kill's error", err)
	}
	if _, err := os.Stat(wt); err == nil {
		t.Error("worktree kept after the failed kill")
	}
	if got := d.removed(); !slices.Equal(got, []string{"bind"}) {
		t.Errorf("containers removed %v after the failed kill", got)
	}
	// A process may still run on the path: the claim stays, so no new session of the name takes the directory.
	if _, err := os.Stat(filepath.Join(r.root, layout.SessionClaim(testPD, "demo"))); err != nil {
		t.Errorf("claim released after the failed kill: %v", err)
	}
	mu.Lock()
	first, killErr = false, nil
	mu.Unlock()
	if err := s.StopSession(ctx, "s1", true); err != nil {
		t.Fatal(err)
	}
	if want := []string{"drop", "kill", "drop", "kill"}; !slices.Equal(steps, want) {
		t.Errorf("steps %v, want %v", steps, want)
	}
	if got := gitOut(t, filepath.Join(r.root, layout.Checkout(testPD, "toolkit")), "branch", "--list", "flow/demo"); got != "" {
		t.Errorf("branch kept: %q", got)
	}
}

// startTerminals opens the terminals ids (id: session) in the session directory of demo.
func startTerminals(t *testing.T, r *termRig, ids map[string]string) {
	t.Helper()
	dir := layout.SessionDir(testPD, "demo")
	for id, session := range ids {
		if _, err := r.api.EnsureTerminal(context.Background(), flowdproto.TerminalSpec{ID: id, Session: session,
			Dir: dir, Cols: 80, Rows: 24}); err != nil {
			t.Fatal(err)
		}
	}
}

// writeDemoSpec writes session s1's spec for the directory of demo.
func writeDemoSpec(t *testing.T, sv *Supervisor) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(sv.p(layout.SessionSpecFile("s1"))), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := sv.writeSpec(host.Spec{Session: flowdproto.SessionSpec{ProjectDir: testPD, ID: "s1", Name: "demo"},
		Dir: layout.SessionDir(testPD, "demo")}); err != nil {
		t.Fatal(err)
	}
}

// A plain stop leaves every terminal; an archive closes every terminal of the session by its id (s-<session>-<slot>),
// and only those: not another session's, not one of a session whose id starts with this one's.
func TestStopSession_terminalsOnlyOnArchive(t *testing.T) {
	r := newTermRig(t)
	ctx := context.Background()
	writeDemoSpec(t, r.sv)
	startTerminals(t, r, map[string]string{"s-s1-1": "s1", "s-s1-2": "s1", "s-s2-1": "s2", "s-s1-x-1": "s1-x"})
	running := func(want map[string]bool) {
		t.Helper()
		for id, run := range want {
			if st, _ := r.units.State(ctx, layout.TerminalUnit(id)); (st == flowdproto.UnitActive) != run {
				t.Errorf("terminal %s: %s, want running %v", id, st, run)
			}
		}
	}
	if err := r.sv.StopSession(ctx, "s1", false); err != nil {
		t.Fatal(err)
	}
	running(map[string]bool{"s-s1-1": true, "s-s1-2": true, "s-s2-1": true, "s-s1-x-1": true})
	if err := r.sv.StopSession(ctx, "s1", true); err != nil {
		t.Fatal(err)
	}
	running(map[string]bool{"s-s1-1": false, "s-s1-2": false, "s-s2-1": true, "s-s1-x-1": true})
	if _, err := os.Stat(r.sv.p(layout.SessionEnvFile("s-s1-1"))); err == nil {
		t.Error("closed terminal's env file kept")
	}
}

// A project cleanup closes a session's terminal by its unit name, also one whose socket no longer answers: it would
// otherwise survive the project with its env file.
func TestDropSession_closesWedgedTerminal(t *testing.T) {
	r := newTermRig(t)
	ctx := context.Background()
	writeDemoSpec(t, r.sv)
	startTerminals(t, r, map[string]string{"s-s1-1": "s1"})
	if err := os.Remove(r.sv.termSocket("s-s1-1")); err != nil {
		t.Fatal(err)
	}
	r.sv.killProcs = func(context.Context, []string) error { return nil }
	if err := r.sv.dropSession(ctx, "s1"); err != nil {
		t.Fatal(err)
	}
	if st, _ := r.units.State(ctx, layout.TerminalUnit("s-s1-1")); st == flowdproto.UnitActive {
		t.Errorf("wedged terminal: %s", st)
	}
	if _, err := os.Stat(r.sv.p(layout.SessionEnvFile("s-s1-1"))); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("its env file: %v", err)
	}
}
