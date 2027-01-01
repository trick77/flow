package supervisor

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/trick77/flow/internal/flowdproto"
	"github.com/trick77/flow/internal/layout"
)

// scriptRemote makes a bare repository base/owner/name.git whose one commit holds script as .flow/setup.sh.
func scriptRemote(t *testing.T, base, full, script string) {
	t.Helper()
	bare := filepath.Join(base, full+".git")
	_ = os.MkdirAll(bare, 0o755)
	gitRun(t, bare, "init", "--quiet", "--bare", "--initial-branch=master")
	work := filepath.Join(t.TempDir(), "w")
	gitRun(t, "", "clone", "--quiet", bare, work)
	_ = os.MkdirAll(filepath.Join(work, ".flow"), 0o755)
	_ = os.WriteFile(filepath.Join(work, layout.SetupScript), []byte(script), 0o644)
	gitRun(t, work, "add", ".")
	gitRun(t, work, "commit", "--quiet", "-m", "setup")
	gitRun(t, work, "push", "--quiet", "origin", "HEAD:master")
}

// setupRepo makes the repository trick77/setup with script and its main checkout.
func (r *rig) setupRepo(script string) flowdproto.RepoState {
	r.t.Helper()
	scriptRemote(r.t, r.base, "trick77/setup", script)
	st, err := r.api.EnsureRepo(context.Background(), flowdproto.RepoSpec{ProjectDir: testPD, Repo: "trick77/setup", DefaultBranch: "master"})
	if err != nil {
		r.t.Fatal(err)
	}
	return st
}

// specOf is the setup job of the checkout's current script, attempt 0.
func specOf(st flowdproto.RepoState) flowdproto.JobSpec {
	hash := st.SetupBlob
	if len(hash) >= 12 {
		hash = hash[:12]
	}
	return flowdproto.JobSpec{ID: layout.SetupJobID(testPD, "setup", hash, 0), ProjectDir: testPD,
		Kind: flowdproto.JobSetup, Repo: "trick77/setup", DefaultBranch: "master",
		Limits: flowdproto.Limits{MemoryMaxBytes: 1 << 30, CPUQuotaPercent: 200, TasksMax: 512}}
}

// waitJob polls the job until it ended.
func (r *rig) waitJob(id string) flowdproto.JobState {
	r.t.Helper()
	deadline := time.Now().Add(30 * time.Second)
	for {
		st, err := r.api.Job(context.Background(), id)
		if err == nil && st.Done {
			return st
		}
		if time.Now().After(deadline) {
			r.t.Fatalf("job %s did not end: %+v, %v", id, st, err)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func (r *rig) jobLog(id string) []string {
	r.t.Helper()
	lines, err := r.api.JobLog(context.Background(), id, 0)
	if err != nil {
		r.t.Fatal(err)
	}
	var out []string
	for i, l := range lines {
		if l.N != i+1 {
			r.t.Fatalf("line %d numbered %d", i+1, l.N)
		}
		out = append(out, l.Text)
	}
	return out
}

// The setup script runs once, in a detached worktree at origin's commit (removed afterwards), with its output and
// status in the log and the commit and blob it ran from in the result; asking again (a later bring-up of the same
// instance) reports the job, never runs it.
func TestSetupJob_runsOnceAndRecordsWhatRan(t *testing.T) {
	r := newRig(t)
	counter := filepath.Join(t.TempDir(), "count")
	st := r.setupRepo("echo ran >> " + counter + "\npwd\necho to stderr >&2\n")
	if len(st.SetupBlob) != 40 {
		t.Fatalf("EnsureRepo did not report the setup script: %+v", st)
	}
	commit := gitOut(t, filepath.Join(r.root, st.Path), "rev-parse", "origin/master")
	setupSpec := specOf(st)
	ctx := context.Background()
	if _, err := r.api.StartJob(ctx, setupSpec); err != nil {
		t.Fatal(err)
	}
	done := r.waitJob(setupSpec.ID)
	if done.ExitCode != 0 || done.TimedOut || done.Commit != commit || done.Script != st.SetupBlob {
		t.Errorf("job %+v, repo %+v", done, st)
	}
	wt := layout.SetupWorktree(testPD, "setup")
	lines := r.jobLog(setupSpec.ID)
	if done.Lines != len(lines) || !slices.Contains(lines, "to stderr") ||
		!slices.ContainsFunc(lines, func(l string) bool { return strings.HasSuffix(l, wt) }) ||
		lines[len(lines)-1] != "[flow] .flow/setup.sh exited with status 0" {
		t.Errorf("log %q", lines)
	}
	if _, err := os.Lstat(filepath.Join(r.root, wt)); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the setup worktree stayed: %v", err)
	}
	if again, err := r.api.StartJob(ctx, setupSpec); err != nil || !again.Done || again.Commit != done.Commit {
		t.Errorf("asked again: %+v, %v", again, err)
	}
	if b, _ := os.ReadFile(counter); bytes.Count(b, []byte("ran\n")) != 1 {
		t.Errorf("the script ran %q", b)
	}
	props := strings.Join(r.units.rootPropsOf(layout.JobUnit(setupSpec.ID)), " ")
	for _, p := range []string{"MemoryMax=1073741824", "CPUQuota=200%", "TasksMax=512", "RuntimeMaxSec=1250",
		"EnvironmentFile=" + r.root + layout.JobEnvFile(setupSpec.ID)} {
		if !strings.Contains(props, p) {
			t.Errorf("unit props %q lack %s", props, p)
		}
	}
	if _, err := os.Stat(filepath.Join(r.root, layout.JobEnvFile(setupSpec.ID))); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the job's environment file stayed: %v", err)
	}
}

// A result left empty or cut short (a power loss right after its rename) counts as none: the job is not known to have
// ended, and the next start runs it again and records its result.
func TestJob_unreadableResultCountsAsNone(t *testing.T) {
	r := newRig(t)
	configRemote(t, r.base)
	ctx := context.Background()
	for n, left := range map[string]string{"1": "", "2": `{"id":"con`} {
		spec := syncSpec(n)
		put(t, r.root, layout.JobResult(spec.ID), left)
		if st, err := r.api.Job(ctx, spec.ID); !errors.Is(err, flowdproto.ErrNotFound) {
			t.Errorf("result %q, before the start: %+v, %v", left, st, err)
		}
		if _, err := r.api.StartJob(ctx, spec); err != nil {
			t.Fatalf("result %q: %v", left, err)
		}
		if st := r.waitJob(spec.ID); st.ExitCode != 0 || st.Lines == 0 {
			t.Errorf("result %q, after the start: %+v", left, st)
		}
	}
}

// A wrong id is refused, and a link planted at a log's name is never read through.
func TestSetupJob_refusals(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	ctx := context.Background()
	if _, err := r.api.StartJob(ctx, flowdproto.JobSpec{ID: "../x", Kind: flowdproto.JobSetup,
		Repo: "trick77/setup"}); !errors.Is(err, flowdproto.ErrInvalid) {
		t.Errorf("bad id: %v", err)
	}
	secret := filepath.Join(t.TempDir(), "secret")
	_ = os.WriteFile(secret, []byte("not yours\n"), 0o600)
	_ = os.MkdirAll(filepath.Join(r.root, layout.JobDir), 0o700)
	if err := os.Symlink(secret, filepath.Join(r.root, layout.JobLog("setup-planted"))); err != nil {
		t.Fatal(err)
	}
	if lines, err := r.api.JobLog(ctx, "setup-planted", 0); err == nil {
		t.Errorf("read through a link: %v", lines)
	}
}

// The log keeps whole lines, cuts long ones and stops at its bound with a closing count; the script's environment
// has git identity and caches but no Claude credential or MCP token.
func TestJobLog_boundsAndEnvironment(t *testing.T) {
	t.Parallel()
	f, err := os.Create(filepath.Join(t.TempDir(), "log"))
	if err != nil {
		t.Fatal(err)
	}
	w := &jobLog{f: f}
	var in bytes.Buffer
	in.WriteString("short\r\n")
	in.WriteString(strings.Repeat("x", 3*jobLineMax) + "\n")
	for in.Len() < jobLogMax+(1<<20) {
		in.WriteString(strings.Repeat("y", 1000) + "\n")
	}
	in.WriteString("tail without newline")
	w.copy(&in)
	if w.dropped == 0 || w.bytes > jobLogMax {
		t.Errorf("kept %d bytes, dropped %d lines", w.bytes, w.dropped)
	}
	_ = f.Close()
	b, _ := os.ReadFile(f.Name())
	lines := strings.Split(strings.TrimSuffix(string(b), "\n"), "\n")
	if lines[0] != "short" || lines[1] != strings.Repeat("x", jobLineMax)+" [line cut]" || len(lines) != w.lines {
		t.Errorf("first lines %q, %q; %d lines, counted %d", lines[0], lines[1][:20], len(lines), w.lines)
	}

	env := strings.Join(jobEnv([]string{"PATH=/bin", "GIT_AUTHOR_NAME=Dev", "CLAUDE_CODE_OAUTH_TOKEN=tok",
		"ANTHROPIC_API_KEY=key", "BACKEND_MCP_TOKEN=mcp", "HOME=/root", "USER=root"}), "\n")
	for _, want := range []string{"GOMODCACHE=" + layout.GoModCache,
		"GOCACHE=" + layout.GoBuildCache, "GOFLAGS=" + layout.GoFlags, "HOME=" + layout.Home, "USER=" + layout.AgentUser,
		"GH_CONFIG_DIR=" + layout.GHConfigDir} {
		if !strings.Contains(env, want) {
			t.Errorf("environment lacks %s:\n%s", want, env)
		}
	}
	if strings.Contains(env, "GIT_AUTHOR_NAME") {
		t.Errorf("environment holds a git identity:\n%s", env)
	}
	for _, not := range []string{"tok", "key", "mcp", "/root"} {
		if strings.Contains(env, "="+not) {
			t.Errorf("environment holds %s:\n%s", not, env)
		}
	}
}

// emptyRemote makes a bare repository base/owner/name.git without a single commit, as GitHub creates one.
func emptyRemote(t *testing.T, base, full string) string {
	t.Helper()
	bare := filepath.Join(base, full+".git")
	if err := os.MkdirAll(bare, 0o755); err != nil {
		t.Fatal(err)
	}
	gitRun(t, bare, "init", "--quiet", "--bare", "--initial-branch=main")
	return bare
}

// A repository just created on GitHub has no branch: its checkout pushes one empty commit on the default branch, by
// the profile's identity, and is then an ordinary clone; the next checkout only fetches.
func TestEnsureRepo_emptyRemoteGetsARootCommit(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	if err := r.api.PutEnv(context.Background(), flowdproto.Env{Revision: 2, GitName: "Jan",
		GitEmail: "j@example.com"}); err != nil {
		t.Fatal(err)
	}
	bare := emptyRemote(t, r.base, "trick77/empty")
	spec := flowdproto.RepoSpec{ProjectDir: testPD, Repo: "trick77/empty", DefaultBranch: "main"}
	got, err := r.api.EnsureRepo(context.Background(), spec)
	if err != nil {
		t.Fatalf("EnsureRepo of an empty remote: %v", err)
	}
	root := gitOut(t, bare, "rev-parse", "main")
	if head := gitOut(t, filepath.Join(r.root, got.Path), "rev-parse", "HEAD"); head != root {
		t.Errorf("HEAD %s, the remote's root commit %s", head, root)
	}
	if a := gitOut(t, bare, "log", "-1", "--format=%an <%ae>|%cn <%ce>|%s"); a != "Jan <j@example.com>|Jan <j@example.com>|Initial commit" {
		t.Errorf("root commit %q", a)
	}
	if _, err := r.api.EnsureRepo(context.Background(), spec); err != nil {
		t.Fatalf("second EnsureRepo: %v", err)
	}
	if n := gitOut(t, bare, "rev-list", "--count", "--all"); n != "1" {
		t.Errorf("after a second checkout the remote holds %s commits, want 1", n)
	}
}

// A runner's note carrying a long command output is cut as an output line is, one log line per line of it: JobLog
// reads every page after it.
func TestJobLog_longNote(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	s := New(Options{Root: root, Units: janitorUnits{}, Log: slog.New(slog.DiscardHandler)})
	p := s.p(layout.JobLog("j1"))
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	f, err := os.Create(p) //nolint:gosec // the test's own file
	if err != nil {
		t.Fatal(err)
	}
	w := &jobLog{f: f}
	w.note("[flow] failed: " + strings.Repeat("z", 100<<10) + "\nsecond")
	w.note("[flow] after")
	_ = f.Close()
	got, err := s.JobLog(context.Background(), "j1", 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 3 || len(got[0].Text) != jobLineMax+len(lineCutMark) || got[1].Text != "second" ||
		got[2].Text != "[flow] after" || w.lines != 3 {
		t.Errorf("%d lines read, %d counted", len(got), w.lines)
	}
}
