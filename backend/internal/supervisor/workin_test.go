package supervisor

import (
	"context"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/trick77/flow/internal/event"
	"github.com/trick77/flow/internal/eventlog"
	"github.com/trick77/flow/internal/flowdproto"
	"github.com/trick77/flow/internal/host"
	"github.com/trick77/flow/internal/layout"
	"github.com/trick77/ship/kit/waittest"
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

// startedLogFields returns the fields of the host started log line of session id.
func startedLogFields(t *testing.T, logs *syncBuffer, id string) []string {
	t.Helper()
	for line := range strings.SplitSeq(logs.String(), "\n") {
		if !strings.Contains(line, `msg="host started"`) {
			continue
		}
		fields := strings.Fields(line)
		for _, f := range fields {
			if f == "session="+id {
				return fields
			}
		}
	}
	t.Fatalf("no host started log line for session %s: %s", id, logs.String())
	return nil
}

func hasLogField(fields []string, want string) bool {
	for _, f := range fields {
		if f == want {
			return true
		}
	}
	return false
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
		})
	}
}

// A build forked from a spec session starts as that one does: its directory, the preferences it kept (not the
// profile's now), its worktrees for the note, and what it had spent (counted as the host counts a resume). A session
// working in another one without forking it gets the profile's and no spent base.
func TestWorkIn_fork(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	ctx := context.Background()
	lead := sessionSpec("s1", "lead", "trick77/toolkit", "trick77/ship")
	lead.Spec, lead.Preferences = true, flowdproto.Preferences{Language: "de-CH", Instructions: "Be terse."}
	ensure(t, r, lead)
	if err := r.api.StopSession(ctx, "s1", false); err != nil {
		t.Fatal(err)
	}
	// The stopped host lets go of its log a moment after the stop returns.
	var w *eventlog.Writer
	waittest.For(t, "the spec session's log free", func() bool {
		var err error
		w, _, err = eventlog.Open(filepath.Join(r.root, layout.EventLog("s1")))
		if err != nil && !errors.Is(err, eventlog.ErrLocked) {
			t.Fatal(err)
		}
		return err == nil
	})
	cost := 0.5
	for _, e := range []struct {
		kind event.EventKind
		p    any
	}{
		{event.KindNotice, event.Notice{Code: host.NoticeProviderSession, Level: event.NoticeLevelInfo}},
		{event.KindTurnEnded, event.TurnEnded{Outcome: event.TurnOutcomeCompleted, CostUSD: &cost,
			ModelTotals: []event.ModelUsage{{Model: "m", InputTokens: 7, OutputTokens: 3}}}},
	} {
		ev, err := event.New("s1", e.kind, time.Now(), e.p)
		if err != nil {
			t.Fatal(err)
		}
		ev.Turn = "t-1"
		if _, err := w.Append(ev); err != nil {
			t.Fatal(err)
		}
	}
	_ = w.Close()
	fork := workIn("s2", "build", "s1")
	fork.ForkOf, fork.SpecID, fork.FromSpec = "s1", "s1", true
	fork.Preferences = flowdproto.Preferences{Language: "en"}
	plain := workIn("s3", "impl", "s1")
	plain.ParentID, plain.Preferences = "s1", flowdproto.Preferences{Language: "en"}
	ensure(t, r, fork, plain)

	kept := sessionSpecOf(t, r, "s1")
	got := sessionSpecOf(t, r, "s2")
	if got.Cwd != layout.SessionDir(testPD, "lead") || got.Cwd != kept.Cwd || len(got.Worktrees) != 0 {
		t.Errorf("fork cwd %q, worktrees %+v; spec session's cwd %q", got.Cwd, got.Worktrees, kept.Cwd)
	}
	if got.Preferences == nil || *got.Preferences != *kept.Preferences || got.Preferences.Language != "de-CH" {
		t.Errorf("fork preferences %+v, spec session's %+v", got.Preferences, kept.Preferences)
	}
	if !reflect.DeepEqual(got.Shared, kept.Worktrees) || len(got.Shared) != 2 {
		t.Errorf("fork shared %+v, spec session's worktrees %+v", got.Shared, kept.Worktrees)
	}
	if got.ForkBase == nil || got.ForkBase.CostUSD != 0.5 || len(got.ForkBase.ModelTotals) != 1 {
		t.Errorf("fork base %+v", got.ForkBase)
	}
	other := sessionSpecOf(t, r, "s3")
	if other.Preferences == nil || other.Preferences.Language != "en" || other.ForkBase != nil ||
		len(other.Shared) != 2 {
		t.Errorf("plain worker's spec: preferences %+v, base %+v, shared %d", other.Preferences, other.ForkBase,
			len(other.Shared))
	}
}

// A worker of an orchestrator that is a fork of its spec session runs in the spec session's directory with its
// worktrees for the note; the fork and its worker have no working directory of their own, and host started names whose
// directory each session got.
func TestWorkIn_workerOfFork(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	logs := &syncBuffer{}
	r.log = slog.New(slog.NewTextHandler(logs, nil))
	r.flowd()
	ctx := context.Background()
	if err := r.api.PutEnv(ctx, flowdproto.Env{Revision: 1}); err != nil {
		t.Fatal(err)
	}
	ensure(t, r, sessionSpec("s1", "lead", "trick77/toolkit"))
	fork := workIn("s2", "orch", "s1")
	fork.ForkOf, fork.SpecID, fork.FromSpec = "s1", "s1", true
	worker := workIn("s3", "impl", "s2")
	worker.ParentID = "s2"
	ensure(t, r, fork, worker)

	kept := sessionSpecOf(t, r, "s1")
	got := sessionSpecOf(t, r, "s3")
	if got.Cwd != kept.AgentDir() || got.Cwd != layout.Worktree(testPD, "lead", "toolkit") || len(got.Worktrees) != 0 {
		t.Errorf("worker cwd %q, worktrees %+v; spec session's agent dir %q", got.Cwd, got.Worktrees, kept.AgentDir())
	}
	if !reflect.DeepEqual(got.Shared, kept.Worktrees) || len(got.Shared) != 1 {
		t.Errorf("worker shared %+v, spec session's worktrees %+v", got.Shared, kept.Worktrees)
	}
	if _, err := os.Stat(filepath.Join(r.root, layout.Worktree(testPD, "impl", "toolkit"))); !os.IsNotExist(err) {
		t.Errorf("worker's worktree made (%v)", err)
	}
	if ents, err := os.ReadDir(filepath.Join(r.root, got.Dir)); err != nil || len(ents) != 0 {
		t.Errorf("own directory: %v, %v; want it empty", ents, err)
	}
	for _, tc := range []struct {
		id     string
		workIn string
		forkOf string
		cwdOf  string
	}{
		{"s1", "", "", "s1"},
		{"s2", "s1", "s1", "s1"},
		{"s3", "s2", "", "s1"},
	} {
		fields := startedLogFields(t, logs, tc.id)
		workIn, forkOf := `work_in=""`, `fork_of=""`
		if tc.workIn != "" {
			workIn = "work_in=" + tc.workIn
		}
		if tc.forkOf != "" {
			forkOf = "fork_of=" + tc.forkOf
		}
		for _, want := range []string{workIn, forkOf, "cwd_of=" + tc.cwdOf} {
			if !hasLogField(fields, want) {
				t.Errorf("host started of %s: %v lacks %s", tc.id, fields, want)
			}
		}
	}
}

// A session that cannot lend a directory fails the start before anything of the new one is made.
func TestWorkIn_refused(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	ensure(t, r, sessionSpec("s1", "lead", "trick77/toolkit"), workIn("s2", "impl", "s1"))
	fork := workIn("s2fork", "orch", "s1")
	fork.ForkOf, fork.SpecID, fork.FromSpec = "s1", "s1", true
	ensure(t, r, fork)
	worker := workIn("s2worker", "worker", "s2fork")
	worker.ParentID = "s2fork"
	ensure(t, r, worker)
	otherProject := workIn("x", "x", "s1")
	otherProject.ProjectDir = "other-abc123"
	notWorker := workIn("x", "x", "s2fork")
	otherParent := workIn("x", "x", "s2fork")
	otherParent.ParentID = "s1"
	thirdHop := workIn("x", "x", "s2worker")
	thirdHop.ParentID = "s2worker"
	plainWorker := workIn("x", "x", "s2")
	plainWorker.ParentID = "s2"
	for name, tc := range map[string]struct {
		sp   flowdproto.SessionSpec
		want string
	}{
		"unknown":                     {workIn("x", "x", "nope"), "does not know"},
		"other project":               {otherProject, "another project"},
		"a third session":             {workIn("x", "x", "s2"), "of its own"},
		"in a fork, not its worker":   {notWorker, "of its own"},
		"in a fork, another's worker": {otherParent, "of its own"},
		"worker of a worker":          {thirdHop, "of its own"},
		"worker of a plain worker":    {plainWorker, "of its own"},
	} {
		_, err := r.api.EnsureSession(context.Background(), tc.sp)
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: %v, want %q", name, err, tc.want)
		}
		if _, err := os.Lstat(filepath.Join(r.root, layout.SessionDir(tc.sp.ProjectDir, "x"))); !os.IsNotExist(err) {
			t.Errorf("%s: session directory made (%v)", name, err)
		}
	}
	// A worker of the fork is refused once the spec session's directory or its claim is gone.
	if err := os.RemoveAll(filepath.Join(r.root, sessionSpecOf(t, r, "s1").AgentDir())); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, remove, want string
	}{
		{"spec directory gone", "", "whose directory"},
		{"spec claim gone", layout.SessionClaim(testPD, "lead"), "no longer holds its directory"},
	} {
		if tc.remove != "" {
			if err := os.Remove(filepath.Join(r.root, tc.remove)); err != nil {
				t.Fatal(err)
			}
		}
		sp := workIn("x", "x", "s2fork")
		sp.ParentID = "s2fork"
		_, err := r.api.EnsureSession(context.Background(), sp)
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: %v, want %q", tc.name, err, tc.want)
		}
		if _, err := os.Lstat(filepath.Join(r.root, layout.SessionDir(testPD, "x"))); !os.IsNotExist(err) {
			t.Errorf("%s: session directory made (%v)", tc.name, err)
		}
	}
}

// Archiving the session loses nothing and leaves the other's worktree, branch and files as they are, while the own
// directory and claim go.
func TestWorkIn_archiveLeavesTheOther(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	ctx := context.Background()
	ensure(t, r, sessionSpec("s1", "lead", "trick77/toolkit"), workIn("s2", "impl", "s1"))
	wt := filepath.Join(r.root, layout.Worktree(testPD, "lead", "toolkit"))
	writeFile(t, filepath.Join(wt, "notes.txt"), "unsaved")
	if l := archiveCheck(t, r, "s2"); !l.Empty() {
		t.Errorf("loss %+v, want none", l)
	}
	if err := r.api.StopSession(ctx, "s2", true); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(wt, "notes.txt")); err != nil {
		t.Errorf("the other's file: %v", err)
	}
	for _, p := range []string{layout.SessionDir(testPD, "impl"), layout.SessionClaim(testPD, "impl")} {
		if _, err := os.Lstat(filepath.Join(r.root, p)); !os.IsNotExist(err) {
			t.Errorf("%s left: %v", p, err)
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
