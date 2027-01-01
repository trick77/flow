package supervisor

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"os/exec"
	"os/user"
	"path"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/trick77/ship/kit/logging"

	"github.com/trick77/flow/internal/event"
	"github.com/trick77/flow/internal/flowdproto"
	"github.com/trick77/flow/internal/host/claude"
	"github.com/trick77/flow/internal/layout"
)

// Jobs: a repository's .flow/setup.sh, run once per script blob and attempt (layout.SetupJobID) and again after a
// rebuild, which loses the results on the root filesystem, the config sync
// (configsync.go), a new job on every sync, a deleted project's cleanup and the removal of one repository's checkout
// (cleanup.go). Each job is a root unit
// flow-job-<id> running `flowd job` (RunJob): the runner owns the job's log and result in layout.JobDir (root 0700,
// files opened without following links) and runs the script as the agent user, with a session's limits and the
// environment a terminal of the subscription_login mode gets (caches, gh; the git identity from /etc/gitconfig,
// writeGitIdentity; no Claude credential, no MCP token). flowd keeps nothing about a job in memory: a result on disk means it ended (and it is never started
// again), an active unit that it runs, neither that it never ran or was cut off (the sandbox stopped under it), and
// only then does StartJob start it.

// Bounds of a job's log: lines past jobLineMax bytes are cut, and past jobLogMax bytes no more lines are kept (a
// closing line counts what was dropped). Line numbers stay stable: the log only grows.
const (
	jobLogMax  = 4 << 20
	jobLineMax = 4 << 10
	// jobLogLineRead is the longest line JobLog reads.
	jobLogLineRead = 64 << 10
)

// jobGrace is how long a job's processes get after SIGTERM (time limit reached, unit stopped) before SIGKILL.
const jobGrace = 10 * time.Second

// jobResult is layout.JobResult.
type jobResult struct {
	ID       string             `json:"id"`
	Kind     flowdproto.JobKind `json:"kind"`
	Repo     string             `json:"repo"`
	Commit   string             `json:"commit"`
	Script   string             `json:"script"`
	Files    int                `json:"files,omitempty"`
	ExitCode int                `json:"exitCode"`
	TimedOut bool               `json:"timedOut,omitempty"`
	Lines    int                `json:"lines"`
	Started  time.Time          `json:"started"`
	Ended    time.Time          `json:"ended"`
}

// validJobID: a layout name, a setup job's (layout.SetupJobID), a config sync's (layout.ConfigSyncJobID) or a project
// cleanup's (layout.CleanupJobID, a layout name).
func validJobID(id string) bool {
	if rest, ok := strings.CutPrefix(id, layout.ConfigSyncJobPrefix); ok && layout.ValidName(rest) {
		return true
	}
	_, _, _, setup := layout.ParseSetupJobID(id)
	return setup || layout.ValidName(id)
}

// openNoFollow opens a file in layout.JobDir for reading, refusing a link at its name.
func openNoFollow(p string) (*os.File, error) {
	return os.OpenFile(p, os.O_RDONLY|syscall.O_NOFOLLOW, 0) //nolint:gosec // layout path of a checked job id
}

// jobDir makes layout.JobDir root 0700 and refuses a link or a file at its name. Its parent is root's, so no agent
// can own it: one owned by someone else is handed to root.
func (s *Supervisor) jobDir() error {
	_, err := s.rootDir(layout.JobDir, 0o700)
	return err
}

// errNoDefault: the checkout names no default branch (refs/remotes/origin/HEAD) and the caller gave none.
var errNoDefault = errors.New("no default branch")

// originBranch is the remote-tracking ref of branch, or of origin/HEAD's branch when branch is empty.
func (s *Supervisor) originBranch(ctx context.Context, checkout, branch string) (string, error) {
	if branch == "" {
		ref, err := s.git(ctx, checkout, "symbolic-ref", "--quiet", "refs/remotes/origin/HEAD")
		if err != nil {
			return "", fmt.Errorf("%w: %s has no refs/remotes/origin/HEAD", errNoDefault, checkout)
		}
		branch, _ = strings.CutPrefix(ref, "refs/remotes/origin/")
	}
	if branch == "" || strings.HasPrefix(branch, "-") || strings.ContainsAny(branch, " \t\n:^~?*[\\") ||
		strings.Contains(branch, "..") {
		return "", invalid("default branch %q", branch)
	}
	return "refs/remotes/origin/" + branch, nil
}

// setupScript is origin/<branch>'s commit and the setup script's blob there (blob "": none). Read from the fetched
// branch, never the working tree: the agent may have changed that, and the job id must name what runs. Only a
// regular file counts (mode 100644 or 100755) below a real directory: no link at .flow or at the script. A branch the
// remote no longer has (renamed, pruned by the fetch) falls back to refs/remotes/origin/HEAD's; with none of them
// there is no script, never a failure: the checkout itself works.
func (s *Supervisor) setupScript(ctx context.Context, checkout, branch string) (commit, blob string, err error) {
	ref, err := s.originBranch(ctx, checkout, branch)
	if err != nil {
		return "", "", err
	}
	commit, err = s.git(ctx, checkout, "rev-parse", "--verify", "--quiet", ref+"^{commit}")
	if err != nil && branch != "" && ctx.Err() == nil {
		head, herr := s.originBranch(ctx, checkout, "")
		if herr != nil {
			if errors.Is(herr, errNoDefault) {
				return "", "", nil
			}
			return "", "", herr
		}
		ref = head
		commit, err = s.git(ctx, checkout, "rev-parse", "--verify", "--quiet", ref+"^{commit}")
		if err != nil && ctx.Err() == nil {
			return "", "", nil // origin/HEAD names a branch that is gone too
		}
	}
	if err != nil {
		return "", "", fmt.Errorf("%s not in %s: %w", ref, checkout, err)
	}
	dir, err := s.git(ctx, checkout, "ls-tree", commit, "--", path.Dir(layout.SetupScript))
	if err != nil {
		return "", "", err
	}
	if f := strings.Fields(dir); len(f) < 3 || f[0] != "040000" || f[1] != "tree" {
		return commit, "", nil
	}
	out, err := s.git(ctx, checkout, "ls-tree", commit, "--", layout.SetupScript)
	if err != nil {
		return "", "", err
	}
	f := strings.Fields(out)
	if len(f) < 3 || f[1] != "blob" || f[0] != "100644" && f[0] != "100755" {
		return commit, "", nil
	}
	return commit, f[2], nil
}

// StartJob implements flowdproto.API for setup, config sync, project and repository cleanup jobs: a job that ended (its result) or runs is
// reported as it is; otherwise its unit is started. A setup job's id must be the repository's layout.SetupJobID.
func (s *Supervisor) StartJob(ctx context.Context, j flowdproto.JobSpec) (flowdproto.JobState, error) {
	switch j.Kind {
	case flowdproto.JobSetup:
		return s.startSetup(ctx, j)
	case flowdproto.JobConfigSync:
		return s.startConfigSync(ctx, j)
	case flowdproto.JobProjectCleanup:
		return s.startCleanup(ctx, j)
	case flowdproto.JobRepoCleanup:
		return s.startRepoCleanup(ctx, j)
	}
	return flowdproto.JobState{}, &codeError{code: flowdproto.CodeNotImplemented,
		err: fmt.Errorf("%w: job kind %q", flowdproto.ErrNotImplemented, j.Kind)}
}

// validLimits reports whether a job's timeout and limits are usable (zero: unset).
func validLimits(j flowdproto.JobSpec) bool {
	return j.TimeoutSeconds >= 0 && j.Limits.MemoryMaxBytes >= 0 && j.Limits.CPUQuotaPercent >= 0 &&
		j.Limits.TasksMax >= 0
}

func (s *Supervisor) startSetup(ctx context.Context, j flowdproto.JobSpec) (flowdproto.JobState, error) {
	dir, ok := repoDir(j.Repo)
	key, hash12, _, idOK := layout.ParseSetupJobID(j.ID)
	if !ok || !layout.ValidProjectDir(j.ProjectDir) || !idOK || key != layout.SetupKey(j.ProjectDir, dir) ||
		!validLimits(j) {
		return flowdproto.JobState{}, invalid("job %q of repo %q in project dir %q", j.ID, j.Repo, j.ProjectDir)
	}
	return s.startJobUnit(ctx, j, func() (jobArgv, []any, error) {
		checkout := s.p(layout.Checkout(j.ProjectDir, dir))
		unlock := s.lock(checkout) // a fetch must not move the branch between this check and the commit recorded
		commit, blob, err := s.setupScript(ctx, checkout, j.DefaultBranch)
		unlock()
		if err != nil {
			return nil, nil, err
		}
		if blob == "" || !strings.HasPrefix(blob, hash12) {
			return nil, nil, invalid("job %s names script %s, origin's default branch of %s holds %q", j.ID, hash12,
				j.Repo, blob)
		}
		argv := func(envFile string, timeout time.Duration) []string {
			return []string{s.o.Exe, "job", "--id", j.ID, "--repo", j.Repo, "--dir", checkout, "--worktree",
				s.p(layout.SetupWorktree(j.ProjectDir, dir)), "--script", layout.SetupScript, "--log",
				s.p(layout.JobLog(j.ID)), "--result", s.p(layout.JobResult(j.ID)), "--env-file", envFile,
				"--timeout", timeout.String(), "--commit", commit, "--blob", blob}
		}
		return argv, []any{"commit", commit, "script", blob}, nil
	})
}

// jobArgv is a job unit's command line, given its environment file and time limit.
type jobArgv func(envFile string, timeout time.Duration) []string

// startJobUnit is the start every job kind shares (setup, config sync, project and repository cleanup), under the job unit's
// lock: a job that ended or runs is reported as it is; otherwise prepare (the kind's checks, done only when the job
// is to start) names the runner's command line and what to log, and the unit is started with the job's limits and
// an environment file.
func (s *Supervisor) startJobUnit(ctx context.Context, j flowdproto.JobSpec,
	prepare func() (jobArgv, []any, error)) (flowdproto.JobState, error) {
	unit := layout.JobUnit(j.ID)
	defer s.lock(unit)()
	st, err := s.job(ctx, j.ID)
	switch {
	case err == nil && (st.Done || st.Running()):
		return st, nil
	case err != nil && !errors.Is(err, flowdproto.ErrNotFound):
		return st, err
	}
	if err := s.envReady(); err != nil {
		return flowdproto.JobState{}, err
	}
	if err := s.jobDir(); err != nil {
		return flowdproto.JobState{}, err
	}
	argvOf, attrs, err := prepare()
	if err != nil {
		return flowdproto.JobState{}, err
	}
	if st.Unit != "" && st.Unit != flowdproto.UnitMissing {
		if err := s.o.Units.Stop(ctx, unit); err != nil { // a failed or ending unit keeps its name loaded
			return flowdproto.JobState{}, err
		}
	}
	// A log left by a run that was cut off goes: the new run starts at line 1. So does a result that does not parse
	// (readResult). Remove never follows a link.
	for _, p := range []string{layout.JobLog(j.ID), layout.JobResult(j.ID)} {
		if err := os.Remove(s.p(p)); err != nil && !errors.Is(err, os.ErrNotExist) {
			return flowdproto.JobState{}, err
		}
	}
	envFile, err := s.writeSessionEnv(layout.JobEnvFile(j.ID), flowdproto.SessionSpec{ID: "job-" + j.ID, Provider: event.ProviderClaude,
		ClaudeAuth: event.ClaudeAuthSubscriptionLogin}, "")
	if err != nil {
		return flowdproto.JobState{}, err
	}
	timeout := flowdproto.JobTimeout
	if j.TimeoutSeconds > 0 {
		timeout = time.Duration(j.TimeoutSeconds) * time.Second
	}
	props := limitProps(j.Limits)
	// systemd's own bound behind the runner's: the runner ends the script at the limit and needs jobGrace to kill it.
	props = append(props, fmt.Sprintf("RuntimeMaxSec=%d", int((timeout+2*jobGrace+30*time.Second).Seconds())),
		"EnvironmentFile="+envFile)
	if err := s.o.Units.StartRoot(ctx, unit, argvOf(envFile, timeout), props); err != nil {
		return flowdproto.JobState{}, err
	}
	s.o.Log.Info("job started", append(append([]any{"job", j.ID, "repo", j.Repo}, attrs...), "unit", unit)...)
	return s.job(ctx, j.ID)
}

// Job implements flowdproto.API.
func (s *Supervisor) Job(ctx context.Context, id string) (flowdproto.JobState, error) {
	if !validJobID(id) {
		return flowdproto.JobState{}, invalid("job id %q", id)
	}
	return s.job(ctx, id)
}

// job is a job's state from its result, else its unit and log; ErrNotFound when it has none of them (Unit is set
// all the same).
func (s *Supervisor) job(ctx context.Context, id string) (flowdproto.JobState, error) {
	unit, err := s.o.Units.State(ctx, layout.JobUnit(id))
	if err != nil {
		return flowdproto.JobState{}, err
	}
	st := flowdproto.JobState{ID: id, Kind: flowdproto.JobSetup, Unit: unit}
	if strings.HasPrefix(id, layout.ConfigSyncJobPrefix) {
		st.Kind = flowdproto.JobConfigSync
	}
	if _, _, ok := layout.ParseCleanupJobID(id); ok {
		st.Kind = flowdproto.JobProjectCleanup
	}
	if _, _, _, ok := layout.ParseRepoCleanupJobID(id); ok {
		st.Kind = flowdproto.JobRepoCleanup
	}
	if r, err := s.readResult(id); err == nil {
		st.Done, st.ExitCode, st.TimedOut, st.Lines, st.Commit, st.Script, st.Files = true, r.ExitCode, r.TimedOut,
			r.Lines, r.Commit, r.Script, r.Files
		if r.Kind != "" {
			st.Kind = r.Kind
		}
		return st, nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return st, err
	}
	n, err := s.countLines(id)
	if errors.Is(err, os.ErrNotExist) {
		if st.Running() {
			return st, nil // started, its runner has not opened the log yet
		}
		return st, fmt.Errorf("%w: job %s", flowdproto.ErrNotFound, id)
	}
	st.Lines = n
	return st, err
}

// readResult reads a job's result. One that does not parse (empty or cut short by a power loss: it is renamed into
// place without a sync) counts as none, os.ErrNotExist: the job was cut off and may run again.
func (s *Supervisor) readResult(id string) (jobResult, error) {
	var r jobResult
	f, err := openNoFollow(s.p(layout.JobResult(id)))
	if err != nil {
		return r, err
	}
	defer func() { _ = f.Close() }()
	b, err := io.ReadAll(io.LimitReader(f, 64<<10))
	if err != nil {
		return r, fmt.Errorf("job %s result: %w", id, err)
	}
	if err := json.Unmarshal(b, &r); err != nil {
		s.o.Log.Warn("job result unreadable, taken as none", "job", id, "size_bytes", len(b), logging.Err(err))
		return jobResult{}, os.ErrNotExist
	}
	return r, nil
}

func (s *Supervisor) countLines(id string) (int, error) {
	f, err := openNoFollow(s.p(layout.JobLog(id)))
	if err != nil {
		return 0, err
	}
	defer func() { _ = f.Close() }()
	n := 0
	buf := make([]byte, 64<<10)
	for {
		k, err := f.Read(buf)
		n += bytes.Count(buf[:k], []byte{'\n'})
		if errors.Is(err, io.EOF) {
			return n, nil
		}
		if err != nil {
			return n, err
		}
	}
}

// JobLog implements flowdproto.API: the runner writes whole lines only, so every line read is complete.
func (s *Supervisor) JobLog(_ context.Context, id string, after int) ([]flowdproto.LogLine, error) {
	if !validJobID(id) {
		return nil, invalid("job id %q", id)
	}
	f, err := openNoFollow(s.p(layout.JobLog(id)))
	if errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("%w: job %s", flowdproto.ErrNotFound, id)
	}
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	out := []flowdproto.LogLine{}
	sc := bufio.NewScanner(f)
	// A line is at most jobLineMax and its mark (copy, note); the bound reads the 64 KiB notes an older runner wrote
	// uncut too. bufio takes the buffer's capacity as a bound as well: it starts at one line's size.
	sc.Buffer(make([]byte, 0, jobLineMax+len(lineCutMark)+1), jobLogLineRead)
	for n := 1; sc.Scan(); n++ {
		if n > after {
			out = append(out, flowdproto.LogLine{N: n, Text: sc.Text()})
			if len(out) == flowdproto.JobLogPage {
				break
			}
		}
	}
	return out, sc.Err()
}

// jobRoutes mounts the job routes on mux.
func (s *Supervisor) jobRoutes(mux *http.ServeMux) {
	mux.HandleFunc(flowdproto.RouteJobPut, func(w http.ResponseWriter, r *http.Request) {
		var spec flowdproto.JobSpec
		if decode(w, r, &spec) {
			if spec.ID != r.PathValue("id") {
				reply(w, nil, invalid("job id in path and body differ"))
				return
			}
			st, err := s.StartJob(r.Context(), spec)
			reply(w, st, err)
		}
	})
	mux.HandleFunc(flowdproto.RouteJobGet, func(w http.ResponseWriter, r *http.Request) {
		st, err := s.Job(r.Context(), r.PathValue("id"))
		reply(w, st, err)
	})
	mux.HandleFunc(flowdproto.RouteJobLog, func(w http.ResponseWriter, r *http.Request) {
		after := 0
		if v := r.URL.Query().Get("after"); v != "" {
			n, err := strconv.Atoi(v)
			if err != nil || n < 0 {
				reply(w, nil, invalid("after %q", v))
				return
			}
			after = n
		}
		lines, err := s.JobLog(r.Context(), r.PathValue("id"), after)
		reply(w, lines, err)
	})
}

// jobArgs are `flowd job`'s flags.
type jobArgs struct {
	kind                                                      flowdproto.JobKind
	id, repo, dir, script, log, result, envFile, commit, blob string
	// worktree is a setup job's temporary detached worktree of dir at commit, where the script runs.
	worktree string
	// cloneURL, memory, skills and home are a config sync's: the repository's URL, Claude Code's user memory and
	// user skills and the home volume they lie below (anchored there).
	cloneURL, memory, skills, home string
	// projectDir, sessions and root are a project or repository cleanup's: what goes, below root (/ in a sandbox); a
	// repository cleanup names its repository in repo.
	projectDir, root string
	sessions         []string
	timeout          time.Duration
}

// RunJob is `flowd job`, a job unit's runner (root): it runs the job's work as the agent user (a setup script with
// bash in its checkout, a config sync's git), writes its output to the bounded log and, when the work ended (or its
// time limit did), the result. A runner stopped from outside (the unit stopped, the sandbox shutting down) kills the
// work and records no result: the job counts as cut off and the next StartJob runs it again.
func RunJob(ctx context.Context, args []string, log *slog.Logger) error {
	fs := flag.NewFlagSet("job", flag.ContinueOnError)
	var a jobArgs
	kind := string(flowdproto.JobSetup)
	fs.StringVar(&kind, "kind", kind, "job kind")
	for name, p := range map[string]*string{"id": &a.id, "repo": &a.repo, "dir": &a.dir, "script": &a.script,
		"log": &a.log, "result": &a.result, "env-file": &a.envFile, "commit": &a.commit, "blob": &a.blob,
		"clone-url": &a.cloneURL, "memory": &a.memory, "skills": &a.skills, "home": &a.home,
		"worktree": &a.worktree, "project-dir": &a.projectDir, "root": &a.root} {
		fs.StringVar(p, name, "", name)
	}
	var sessions string
	fs.StringVar(&sessions, "sessions", "", "session ids, comma-separated")
	fs.DurationVar(&a.timeout, "timeout", flowdproto.JobTimeout, "time limit")
	if err := fs.Parse(args); err != nil {
		return err
	}
	a.kind = flowdproto.JobKind(kind)
	if sessions != "" {
		a.sessions = strings.Split(sessions, ",")
	}
	switch a.kind {
	case flowdproto.JobSetup:
		if a.id == "" || a.dir == "" || a.worktree == "" || a.commit == "" || a.script == "" || a.log == "" ||
			a.result == "" || a.timeout <= 0 {
			return errors.New("job: --id, --dir, --worktree, --commit, --script, --log, --result and a positive " +
				"--timeout are required")
		}
		return runJob(ctx, a, log)
	case flowdproto.JobConfigSync:
		// No --repo (and so no --clone-url): unlink the memory and skills link, no config repository any more.
		if a.id == "" || (a.repo == "") != (a.cloneURL == "") || a.dir == "" || a.memory == "" || a.skills == "" ||
			a.home == "" || a.log == "" || a.result == "" || a.timeout <= 0 {
			return errors.New("job: --id, --dir, --memory, --skills, --home, --log, --result, a positive " +
				"--timeout, and --repo with --clone-url or neither, are required")
		}
		return runConfigSync(ctx, a, log)
	case flowdproto.JobProjectCleanup:
		if a.id == "" || a.projectDir == "" || a.root == "" || a.log == "" || a.result == "" {
			return errors.New("job: --id, --project-dir, --root, --log and --result are required")
		}
		return runCleanup(ctx, a, log)
	case flowdproto.JobRepoCleanup:
		if a.id == "" || a.projectDir == "" || a.repo == "" || a.root == "" || a.log == "" || a.result == "" {
			return errors.New("job: --id, --project-dir, --repo, --root, --log and --result are required")
		}
		return runRepoCleanup(ctx, a, log)
	}
	return fmt.Errorf("job: unknown --kind %q", kind)
}

func runJob(ctx context.Context, a jobArgs, log *slog.Logger) error {
	first := fmt.Sprintf("[flow] %s of %s at %.12s, as %s, time limit %s", a.script, a.repo, a.commit,
		layout.AgentUser, a.timeout)
	r := jobResult{ID: a.id, Kind: flowdproto.JobSetup, Repo: a.repo, Commit: a.commit, Script: a.blob}
	return runLogged(ctx, a, log, first, r,
		func(ctx context.Context, w *jobLog, _ *jobResult) (int, bool, error) { return w.run(ctx, a) },
		func(w *jobLog, code int, timedOut bool, err error) int {
			if err != nil {
				w.note("[flow] " + a.script + " could not run: " + err.Error())
				code = -1
			}
			switch {
			case timedOut:
				w.note(fmt.Sprintf("[flow] %s ran past its time limit of %s and was ended", a.script, a.timeout))
			case err == nil:
				w.note(fmt.Sprintf("[flow] %s exited with status %d", a.script, code))
			}
			return code
		})
}

// jobWork is a job's work: it writes its output into w, fills in r what the work found out, and returns its exit
// status (128 + the signal that ended it), whether its time limit ended it, and why it could not run (ctx's end
// among the reasons).
type jobWork func(ctx context.Context, w *jobLog, r *jobResult) (code int, timedOut bool, err error)

// jobEnd writes a job's closing lines once its work ended (not cut off) and returns the exit status to record.
type jobEnd func(w *jobLog, code int, timedOut bool, err error) int

// runLogged is what every job runner shares: the log (first is its first line), the work, the closing lines, the
// bounded log's own closing count and the result r, or none when the runner was stopped from outside.
func runLogged(ctx context.Context, a jobArgs, log *slog.Logger, first string, r jobResult, work jobWork,
	end jobEnd) error {
	if a.envFile != "" {
		// Read by systemd at the unit's start; nothing needs it afterwards.
		defer func() { _ = os.Remove(a.envFile) }()
	}
	started := time.Now()
	// O_EXCL never follows a link at the name, and JobDir is root's.
	f, err := os.OpenFile(a.log, os.O_WRONLY|os.O_CREATE|os.O_EXCL|syscall.O_NOFOLLOW, 0o600) //nolint:gosec // flowd's path
	if err != nil {
		return err
	}
	w := &jobLog{f: f}
	defer func() { _ = f.Close() }()
	w.note(first)
	code, timedOut, err := work(ctx, w, &r)
	if err == nil && !timedOut && code > 128 {
		// A unit stop signals the whole cgroup: the script may die of it before the runner sees its own stop. Such
		// an end is a cut-off, not the script's result.
		select {
		case <-ctx.Done():
		case <-time.After(2 * time.Second):
		}
	}
	if ctx.Err() != nil {
		log.Warn("job stopped before its end: no result recorded", "job", a.id)
		return nil
	}
	code = end(w, code, timedOut, err)
	if w.dropped > 0 {
		w.note(fmt.Sprintf("[flow] %d more lines (%d bytes) not kept: the log keeps its first %d MiB", w.dropped,
			w.droppedBytes, jobLogMax>>20))
	}
	r.ExitCode, r.TimedOut, r.Lines, r.Started, r.Ended = code, timedOut, w.lines, started, time.Now()
	if err := writeResult(a.result, r); err != nil {
		return err
	}
	log.Info("job ended", "job", a.id, "exit_code", code, "timed_out", timedOut, "lines", w.lines)
	return nil
}

// writeResult writes the result beside the log: a new file (O_EXCL) renamed into place, never through a link.
func writeResult(p string, r jobResult) error {
	b, err := json.Marshal(r)
	if err != nil {
		return err
	}
	return writeRootFile(p, string(b)+"\n", 0o600)
}

// jobEnv is the script's environment from the runner's (the unit's, with its EnvironmentFile): what claude.Env
// passes a subscription_login agent, as the agent user.
func jobEnv(base []string) []string {
	base = append(base, "HOME="+layout.Home, "USER="+layout.AgentUser, "LOGNAME="+layout.AgentUser, "SHELL=/bin/bash")
	env, _ := claude.Env(base, event.ClaudeAuthSubscriptionLogin)
	return env
}

// agentGroups are the agent user's supplementary groups (docker among them on a rootful image; a rootless image
// puts the agent in no docker group, its other groups still count): setting only uid and gid would drop them.
func agentGroups() []uint32 {
	u, err := user.LookupId(strconv.Itoa(layout.AgentUID))
	if err != nil {
		return nil
	}
	ids, err := u.GroupIds()
	if err != nil {
		return nil
	}
	var out []uint32
	for _, id := range ids {
		if n, err := strconv.ParseUint(id, 10, 32); err == nil {
			out = append(out, uint32(n))
		}
	}
	return out
}

// run runs the setup script to its end, its time limit, or ctx's end (exec), in a detached worktree of the main
// checkout at the job's commit: the script sees the files of the commit its blob came from, and the main checkout
// (every session's worktrees hang off it) is never moved. The worktree goes afterwards, whatever the end; one left by
// a runner killed outright (SIGKILL past RuntimeMaxSec) goes at the next start.
func (w *jobLog) run(ctx context.Context, a jobArgs) (code int, timedOut bool, err error) {
	dropSetupWorktree(a)
	if err := agentGit(ctx, a.dir, "worktree", "add", "--quiet", "--detach", a.worktree, a.commit); err != nil {
		dropSetupWorktree(a)
		return 0, false, err
	}
	defer dropSetupWorktree(a)
	cmd := exec.Command("/bin/bash", a.script) //nolint:gosec // the repository's setup script, run as the agent
	cmd.Dir, cmd.Env = a.worktree, jobEnv(os.Environ())
	return w.exec(ctx, cmd, a.timeout)
}

// dropSetupWorktree removes a setup job's worktree and git's record of it. As the agent: the directory is below the
// agent's tree, and root removing there could be led elsewhere by a planted link. Failures are left to the next run.
func dropSetupWorktree(a jobArgs) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	_ = agentGit(ctx, a.dir, "worktree", "remove", "--force", "--force", a.worktree)
	rm := exec.CommandContext(ctx, "rm", "-rf", "--", a.worktree) //nolint:gosec // flowd's own path, as the agent
	asAgent(rm)
	_ = rm.Run()
	_ = agentGit(ctx, a.dir, "worktree", "prune")
}

// agentGit runs git as the agent user in dir.
func agentGit(ctx context.Context, dir string, args ...string) error {
	cmd := exec.CommandContext(ctx, "git", args...) //nolint:gosec // fixed git subcommands on flowd's paths
	cmd.Dir, cmd.Env = dir, append(jobEnv(os.Environ()), "GIT_TERMINAL_PROMPT=0")
	asAgent(cmd)
	out, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("git %s: %w: %s", strings.Join(args, " "), err, strings.TrimSpace(string(out)))
	}
	return nil
}

// asAgent makes cmd run as the agent user, with its groups, when the runner is root.
func asAgent(cmd *exec.Cmd) {
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	if asRoot() {
		cmd.SysProcAttr.Credential = agentCredential(agentGroups())
	}
}

// exec runs cmd as the agent user in its own process group, its output into the log, to its end, the time limit,
// or ctx's end, and returns its exit status (128 + the signal that ended it).
func (w *jobLog) exec(ctx context.Context, cmd *exec.Cmd, timeout time.Duration) (code int, timedOut bool, err error) {
	pr, pw, err := os.Pipe()
	if err != nil {
		return 0, false, err
	}
	defer func() { _ = pr.Close() }()
	cmd.Stdout, cmd.Stderr = pw, pw
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	asAgent(cmd)
	if err := cmd.Start(); err != nil {
		_ = pw.Close()
		return 0, false, err
	}
	_ = pw.Close()
	copied := make(chan struct{})
	go func() {
		defer close(copied)
		w.copy(pr)
	}()
	exited := make(chan error, 1)
	go func() { exited <- cmd.Wait() }()
	pgid := cmd.Process.Pid
	limit := time.NewTimer(timeout)
	defer limit.Stop()
	var werr error
	select {
	case werr = <-exited:
	case <-limit.C:
		timedOut = true
		werr = endGroup(pgid, exited)
	case <-ctx.Done():
		_ = endGroup(pgid, exited)
		return 0, false, ctx.Err()
	}
	// A process the script left behind may hold the pipe open: its output is taken for a moment, then cut.
	select {
	case <-copied:
	case <-time.After(5 * time.Second):
		_ = pr.Close()
		<-copied
	}
	var ee *exec.ExitError
	switch {
	case werr == nil:
		return 0, timedOut, nil
	case errors.As(werr, &ee):
		if ws, ok := ee.Sys().(syscall.WaitStatus); ok && ws.Signaled() {
			return 128 + int(ws.Signal()), timedOut, nil
		}
		return ee.ExitCode(), timedOut, nil
	}
	return 0, timedOut, werr
}

// endGroup ends the script's process group: SIGTERM, jobGrace, SIGKILL; it returns the script's wait result.
func endGroup(pgid int, exited <-chan error) error {
	_ = syscall.Kill(-pgid, syscall.SIGTERM)
	select {
	case err := <-exited:
		_ = syscall.Kill(-pgid, syscall.SIGKILL) // whatever of the group is left
		return err
	case <-time.After(jobGrace):
		_ = syscall.Kill(-pgid, syscall.SIGKILL)
		return <-exited
	}
}

// jobLog is the bounded log a runner writes: one write per whole line.
type jobLog struct {
	f                     *os.File
	bytes, lines          int
	dropped, droppedBytes int
}

// line keeps one output line, while the log is under jobLogMax.
func (w *jobLog) line(b []byte) {
	if w.dropped > 0 || w.bytes+len(b)+1 > jobLogMax {
		w.dropped++
		w.droppedBytes += len(b) + 1
		return
	}
	w.write(b)
}

// note writes one of the runner's own lines, past the bound too, cut as copy cuts an output line: the text may carry a
// command's whole output (git's), and JobLog reads no line longer than jobLineMax and its mark.
func (w *jobLog) note(s string) {
	for line := range strings.SplitSeq(s, "\n") {
		b := []byte(strings.TrimSuffix(line, "\r"))
		if len(b) > jobLineMax {
			b = append(b[:jobLineMax:jobLineMax], lineCutMark...)
		}
		w.write(b)
	}
}

// lineCutMark ends a log line that was cut at jobLineMax.
const lineCutMark = " [line cut]"

func (w *jobLog) write(b []byte) {
	if _, err := w.f.Write(append(bytes.Clone(b), '\n')); err == nil {
		w.bytes += len(b) + 1
		w.lines++
	}
}

// copy splits r into lines, each cut at jobLineMax bytes, a carriage return before the newline dropped.
func (w *jobLog) copy(r io.Reader) {
	br := bufio.NewReaderSize(r, 64<<10)
	var cur []byte
	cut := false
	emit := func() {
		line := bytes.TrimSuffix(cur, []byte{'\r'})
		if cut {
			line = append(line, lineCutMark...)
		}
		w.line(line)
		cur, cut = cur[:0], false
	}
	for {
		chunk, err := br.ReadSlice('\n')
		body, nl := bytes.CutSuffix(chunk, []byte{'\n'})
		if room := jobLineMax - len(cur); room < len(body) {
			cur, cut = append(cur, body[:max(room, 0)]...), true
		} else {
			cur = append(cur, body...)
		}
		if nl {
			emit()
		}
		if errors.Is(err, bufio.ErrBufferFull) {
			continue
		}
		if err != nil {
			if len(cur) > 0 || cut {
				emit()
			}
			return
		}
	}
}
