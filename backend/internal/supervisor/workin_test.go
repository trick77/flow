package supervisor

import (
	"context"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/trick77/flow/internal/event"
	"github.com/trick77/flow/internal/flowdproto"
	"github.com/trick77/flow/internal/host"
	"github.com/trick77/flow/internal/layout"
)

// workIn is the spec of session id that works in session other.
func workIn(id, name, other string) flowdproto.SessionSpec {
	sp := sessionSpec(id, name)
	sp.WorkIn = other
	return sp
}

// ensure starts the sessions, in order.
func ensure(t *testing.T, r *rig, specs ...flowdproto.SessionSpec) {
	t.Helper()
	for _, sp := range specs {
		if _, err := r.api.EnsureSession(context.Background(), sp); err != nil {
			t.Fatalf("session %s: %v", sp.ID, err)
		}
	}
}

// The agent runs where the other session's does, its one worktree or its session directory with several or none; the
// session gets its own (empty) directory and claim, and no worktree.
func TestWorkIn_runsInTheOthersDir(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		repos []string
		want  string
	}{
		"one worktree": {[]string{"trick77/toolkit"}, layout.Worktree(testPD, "lead", "toolkit")},
		"several":      {[]string{"trick77/toolkit", "trick77/ship"}, layout.SessionDir(testPD, "lead")},
		"none":         {nil, layout.SessionDir(testPD, "lead")},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newRig(t)
			ensure(t, r, sessionSpec("s1", "lead", tc.repos...), workIn("s2", "impl", "s1"))
			sp := sessionSpecOf(t, r, "s2")
			if sp.Cwd != tc.want || sp.Dir != layout.SessionDir(testPD, "impl") || len(sp.Worktrees) != 0 {
				t.Errorf("spec cwd %q, dir %q, worktrees %+v; want cwd %q", sp.Cwd, sp.Dir, sp.Worktrees, tc.want)
			}
			if ents, err := os.ReadDir(filepath.Join(r.root, sp.Dir)); err != nil || len(ents) != 0 {
				t.Errorf("own directory: %v, %v; want it empty", ents, err)
			}
			for n, id := range map[string]string{"lead": "s1", "impl": "s2"} {
				b, _ := os.ReadFile(filepath.Join(r.root, layout.SessionClaim(testPD, n)))
				if strings.TrimSpace(string(b)) != id {
					t.Errorf("claim of %s: %q, want %s", n, b, id)
				}
			}
			evs := logOf(t, r, "s2")
			if len(evs) == 0 || !strings.Contains(string(evs[0].Data), `"cwd":"`+tc.want+`"`) {
				t.Errorf("session.started does not name %s: %+v", tc.want, evs)
			}
		})
	}
}

// The other session without a repository: its files are its own loss, not this one's, and stay through this one's
// archive. A session without a repository that works in no other runs in its own directory.
func TestWorkIn_otherWithoutRepos(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	ctx := context.Background()
	ensure(t, r, sessionSpec("s1", "lead"), workIn("s2", "impl", "s1"), sessionSpec("s3", "scratch"))
	if sp := sessionSpecOf(t, r, "s3"); sp.Cwd != layout.SessionDir(testPD, "scratch") {
		t.Errorf("session without a repository runs in %q", sp.Cwd)
	}
	file := filepath.Join(r.root, layout.SessionDir(testPD, "lead"), "notes.txt")
	writeFile(t, file, "unsaved")
	if l := archiveCheck(t, r, "s2"); !l.Empty() {
		t.Errorf("loss %+v, want none", l)
	}
	if l := archiveCheck(t, r, "s1"); l.Empty() {
		t.Error("the other session's file is no loss of its own")
	}
	if err := r.api.StopSession(ctx, "s2", true); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(file); err != nil {
		t.Errorf("the other session's file: %v", err)
	}
	if err := r.api.StopSession(ctx, "s1", true); err != nil {
		t.Fatal(err)
	}
	if _, err := r.api.EnsureSession(ctx, workIn("s4", "late", "s1")); err == nil ||
		!strings.Contains(err.Error(), "no longer holds") {
		t.Errorf("start in an archived session: %v", err)
	}
}

// A session that cannot lend a directory fails the start before anything of the new one is made.
func TestWorkIn_refused(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	ensure(t, r, sessionSpec("s1", "lead", "trick77/toolkit"), workIn("s2", "impl", "s1"))
	noCwd := sessionSpecOf(t, r, "s1")
	noCwd.Session.ID, noCwd.Session.Name, noCwd.Cwd = "bare", "bare", ""
	noCwd.Dir, noCwd.Worktrees = layout.SessionDir(testPD, "bare"), nil
	sv := New(Options{Root: r.root})
	if err := os.MkdirAll(filepath.Dir(sv.p(layout.SessionSpecFile("bare"))), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := sv.writeSpec(noCwd); err != nil {
		t.Fatal(err)
	}
	otherProject := workIn("x", "x", "s1")
	otherProject.ProjectDir = "other-abc123"
	ownWorktree := sessionSpec("x", "x", "trick77/ship")
	ownWorktree.WorkIn = "s1"
	for name, tc := range map[string]struct {
		sp   flowdproto.SessionSpec
		want string
	}{
		"unknown":         {workIn("x", "x", "nope"), "does not know"},
		"no valid id":     {workIn("x", "x", "../s1"), "session id"},
		"itself":          {workIn("x", "x", "x"), "works in session"},
		"other project":   {otherProject, "another project"},
		"a third session": {workIn("x", "x", "s2"), "of its own"},
		"no cwd yet":      {workIn("x", "x", "bare"), "no working directory yet"},
		"own worktrees":   {ownWorktree, "with worktrees"},
	} {
		_, err := r.api.EnsureSession(context.Background(), tc.sp)
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: %v, want %q", name, err, tc.want)
		}
		if _, err := os.Lstat(filepath.Join(r.root, layout.SessionDir(tc.sp.ProjectDir, "x"))); !os.IsNotExist(err) {
			t.Errorf("%s: session directory made (%v)", name, err)
		}
	}
}

// A resume keeps the directory, also after a flowd restart with both sessions stored and the other one stopped; a
// stored one that is not the other's is replaced by it.
func TestWorkIn_resumeKeepsTheCwd(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	ctx := context.Background()
	impl := workIn("s2", "impl", "s1")
	ensure(t, r, sessionSpec("s1", "lead", "trick77/toolkit"), impl)
	want := layout.Worktree(testPD, "lead", "toolkit")
	stop := func(ids ...string) {
		t.Helper()
		for _, id := range ids {
			if err := r.api.StopSession(ctx, id, false); err != nil {
				t.Fatal(err)
			}
		}
	}
	stop("s2", "s1")
	r.flowd()
	if err := r.api.PutEnv(ctx, flowdproto.Env{Revision: 1}); err != nil {
		t.Fatal(err)
	}
	ensure(t, r, impl)
	if sp := sessionSpecOf(t, r, "s2"); sp.Cwd != want || len(sp.Worktrees) != 0 {
		t.Errorf("resumed in %q, worktrees %+v; want %q", sp.Cwd, sp.Worktrees, want)
	}
	stop("s2")
	sp := sessionSpecOf(t, r, "s2")
	sp.Cwd = sp.Dir
	if err := New(Options{Root: r.root}).writeSpec(sp); err != nil {
		t.Fatal(err)
	}
	ensure(t, r, impl)
	if sp := sessionSpecOf(t, r, "s2"); sp.Cwd != want {
		t.Errorf("after a rewritten spec: %q, want %q", sp.Cwd, want)
	}
}

// With the other session's directory gone, a resume fails and never falls back to the own empty directory; once the
// other session is archived too, whoever holds its name next.
func TestWorkIn_resumeWithoutTheOthersDir(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	ctx := context.Background()
	impl := workIn("s2", "impl", "s1")
	ensure(t, r, sessionSpec("s1", "lead", "trick77/toolkit"), impl)
	if err := r.api.StopSession(ctx, "s2", false); err != nil {
		t.Fatal(err)
	}
	wt := filepath.Join(r.root, layout.Worktree(testPD, "lead", "toolkit"))
	if err := os.Rename(wt, wt+"-away"); err != nil {
		t.Fatal(err)
	}
	refused := func(want string) {
		t.Helper()
		if _, err := r.api.EnsureSession(ctx, impl); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("resume: %v, want %q", err, want)
		}
		if st, _ := r.units.State(ctx, layout.HostUnit("s2")); st != flowdproto.UnitMissing {
			t.Errorf("host unit %s", st)
		}
	}
	refused("is gone")
	if err := os.Rename(wt+"-away", wt); err != nil {
		t.Fatal(err)
	}
	if err := r.api.StopSession(ctx, "s1", true); err != nil {
		t.Fatal(err)
	}
	refused("no longer holds")
	ensure(t, r, sessionSpec("s3", "lead", "trick77/toolkit"))
	refused("no longer holds")
}

// Archiving the session loses nothing and leaves the other's worktree, branch and files as they are, while the own
// directory and claim go.
func TestWorkIn_archiveLeavesTheOther(t *testing.T) {
	t.Parallel()
	for name, repos := range map[string][]string{
		"one worktree": {"trick77/toolkit"},
		"several":      {"trick77/toolkit", "trick77/ship"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newRig(t)
			ctx := context.Background()
			ensure(t, r, sessionSpec("s1", "lead", repos...), workIn("s2", "impl", "s1"))
			wt := filepath.Join(r.root, layout.Worktree(testPD, "lead", "toolkit"))
			writeFile(t, filepath.Join(wt, "a.txt"), "a")
			gitRun(t, wt, "add", "a.txt")
			gitRun(t, wt, "commit", "--quiet", "-m", "a")
			writeFile(t, filepath.Join(wt, "README"), "edited")
			writeFile(t, filepath.Join(wt, "notes.txt"), "unsaved")
			state := func() string {
				return gitOut(t, wt, "rev-parse", "HEAD") + gitOut(t, wt, "symbolic-ref", "HEAD") +
					gitOut(t, wt, "status", "--porcelain")
			}
			before := state()
			if l := archiveCheck(t, r, "s2"); !l.Empty() {
				t.Errorf("loss %+v, want none", l)
			}
			if err := r.api.StopSession(ctx, "s2", true); err != nil {
				t.Fatal(err)
			}
			if after := state(); after != before || !strings.Contains(after, "refs/heads/flow/lead") {
				t.Errorf("the other's worktree:\n%s\nwas\n%s", after, before)
			}
			for _, p := range []string{layout.SessionDir(testPD, "impl"), layout.SessionClaim(testPD, "impl"),
				layout.SessionEnvFile("s2")} {
				if _, err := os.Lstat(filepath.Join(r.root, p)); !os.IsNotExist(err) {
					t.Errorf("%s left: %v", p, err)
				}
			}
			if st, err := r.api.Session(ctx, "s1"); err != nil || st.Unit != flowdproto.UnitActive ||
				len(st.Worktrees) != len(repos) {
				t.Errorf("the other session: %+v, %v", st, err)
			}
		})
	}
}

// The other session archived while this one runs (Flow stops this one first): nothing breaks, and this one can still
// be read and archived, also once the other's log is dropped.
func TestWorkIn_otherArchivedFirst(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	ctx := context.Background()
	ensure(t, r, sessionSpec("s1", "lead", "trick77/toolkit"), workIn("s2", "impl", "s1"))
	if err := r.api.StopSession(ctx, "s1", true); err != nil {
		t.Fatal(err)
	}
	if err := r.api.DropSessionLog(ctx, "s1", flowdproto.SessionHistory{}); err != nil {
		t.Fatal(err)
	}
	if st, err := r.api.Session(ctx, "s2"); err != nil || st.Unit != flowdproto.UnitActive {
		t.Errorf("session: %+v, %v", st, err)
	}
	if l := archiveCheck(t, r, "s2"); !l.Empty() {
		t.Errorf("loss %+v, want none", l)
	}
	if err := r.api.StopSession(ctx, "s2", true); err != nil {
		t.Errorf("archive: %v", err)
	}
	if err := r.api.DropSessionLog(ctx, "s2", flowdproto.SessionHistory{}); err != nil {
		t.Errorf("drop log: %v", err)
	}
}

// What an OpenCode session left running in the Claude session's directory it worked in ends with that one's archive;
// its own archive does not touch the shared directory.
func TestWorkIn_processesEndWithTheOther(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	ctx := context.Background()
	ensure(t, r, sessionSpec("s1", "lead", "trick77/toolkit"), workIn("s2", "impl", "s1"))
	s := New(Options{Version: "test", Root: r.root, Units: r.units, Run: ExecRunner{}, Exe: "flowd",
		Log: slog.New(slog.DiscardHandler)})
	s.dockerSock = filepath.Join(r.root, "no-docker.sock")
	var killed []string
	s.killProcs = func(_ context.Context, dirs []string) error {
		killed = dirs
		return nil
	}
	for id, name := range map[string]string{"s2": "impl", "s1": "lead"} {
		sp := sessionSpecOf(t, r, id)
		if sp.Session.Provider == event.ProviderOpencode && id == "s1" {
			t.Fatal("the lead is no Claude session")
		}
		killed = nil
		if err := s.StopSession(ctx, id, true); err != nil {
			t.Fatal(err)
		}
		if len(killed) == 0 || killed[0] != layout.SessionDir(testPD, name) {
			t.Errorf("archive of %s ends the processes in %v", name, killed)
		}
	}
	// A project's delete looks as well.
	killed = nil
	if err := s.dropSession(ctx, "s1"); err != nil {
		t.Fatal(err)
	}
	if len(killed) == 0 || killed[0] != layout.SessionDir(testPD, "lead") {
		t.Errorf("drop of lead ends the processes in %v", killed)
	}
}

// The files route finds nothing: the session has no worktrees, and the other's are not served under its id.
func TestWorkIn_files(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	ensure(t, r, sessionSpec("s1", "lead", "trick77/toolkit"), workIn("s2", "impl", "s1"))
	get := func(id string) int {
		w := httptest.NewRecorder()
		r.api.Files(id).ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/toolkit/README", nil))
		return w.Code
	}
	if c := get("s1"); c != http.StatusOK {
		t.Errorf("the other session's file: %d", c)
	}
	if c := get("s2"); c != http.StatusNotFound {
		t.Errorf("under this session: %d, want 404", c)
	}
}

// A terminal of the session, asked for in its own directory, opens in the shared one.
func TestWorkIn_terminal(t *testing.T) {
	r := newTermRig(t)
	for _, tc := range []struct{ id, cwd string }{
		{"s2", layout.Worktree(testPD, "lead", "toolkit")},
		{"s3", layout.SessionDir(testPD, "lead")},
	} {
		for _, d := range []string{r.sv.p(tc.cwd), filepath.Dir(r.sv.p(layout.SessionSpecFile(tc.id)))} {
			if err := os.MkdirAll(d, 0o755); err != nil {
				t.Fatal(err)
			}
		}
		if err := r.sv.writeSpec(host.Spec{Session: flowdproto.SessionSpec{ProjectDir: testPD, ID: tc.id, Name: "demo",
			WorkIn: "s1"}, Dir: layout.SessionDir(testPD, "demo"), Cwd: tc.cwd}); err != nil {
			t.Fatal(err)
		}
		st, err := r.api.EnsureTerminal(context.Background(), flowdproto.TerminalSpec{ID: "t" + tc.id, Session: tc.id,
			Dir: layout.SessionDir(testPD, "demo"), Cols: 80, Rows: 24})
		if err != nil || st.Dir != tc.cwd {
			t.Errorf("terminal of %s = %+v, %v; want dir %s", tc.id, st, err, tc.cwd)
		}
	}
}

// A stored working directory outside the project's session directories is no valid spec, WorkIn or not; another
// session's is one only with WorkIn.
func TestWorkIn_storedCwd(t *testing.T) {
	t.Parallel()
	lead := layout.SessionDir(testPD, "lead")
	for cwd, want := range map[string]bool{
		"": true, lead: true, lead + "/toolkit": true, layout.SessionDir(testPD, "impl"): true,
		"/etc": false, lead + "/a/b": false, lead + "/..": false, lead + "/../lead": false, "lead": false,
		layout.SessionsRoot(testPD): false, layout.SessionDir("other-abc123", "lead"): false,
		layout.Checkout(testPD, "toolkit"): false,
	} {
		sp := host.Spec{Session: workIn("s2", "impl", "s1"), Dir: layout.SessionDir(testPD, "impl"), Cwd: cwd}
		if got := validCwd(sp); got != want {
			t.Errorf("cwd %q: %v, want %v", cwd, got, want)
		}
		sp.Session.WorkIn = ""
		if got := validCwd(sp); got != (cwd == "" || cwd == sp.Dir) {
			t.Errorf("without WorkIn, cwd %q: %v", cwd, got)
		}
	}
}
