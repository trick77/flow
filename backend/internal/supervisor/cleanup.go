package supervisor

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/trick77/flow/internal/event"
	"github.com/trick77/flow/internal/flowdproto"
	"github.com/trick77/flow/internal/host"
	"github.com/trick77/flow/internal/layout"
)

// Project cleanup (flowdproto.JobProjectCleanup): a deleted project's work goes in two halves. flowd itself stops
// what runs and drops its own state of the sessions (it alone holds that state), then a root job unit removes the
// directories: removing a project's checkouts and node_modules takes longer than a call may.

// cleanupWait bounds the terminal questions of a cleanup's start: a terminal that does not answer in time is judged
// by its unit alone (and kept).
const cleanupWait = 5 * time.Second

// startCleanup starts a project cleanup as job j.ID (layout.CleanupJobID of j.ProjectDir). A cleanup that ended or
// runs is reported as it is; otherwise the repositories' setup jobs and every session's host and terminals are stopped
// first.
func (s *Supervisor) startCleanup(ctx context.Context, j flowdproto.JobSpec) (flowdproto.JobState, error) {
	pd, _, ok := layout.ParseCleanupJobID(j.ID)
	if !ok || pd != j.ProjectDir || !validLimits(j) {
		return flowdproto.JobState{}, invalid("job %q of project dir %q", j.ID, j.ProjectDir)
	}
	for _, id := range j.SessionIDs {
		if !layout.ValidName(id) {
			return flowdproto.JobState{}, invalid("job %q: session id %q", j.ID, id)
		}
	}
	return s.startJobUnit(ctx, j, func() (jobArgv, []any, error) {
		keys, err := projectSetupKeys(s.p(""), pd)
		if err != nil {
			return nil, nil, fmt.Errorf("setup jobs: %w", err)
		}
		if err := s.stopSetupJobs(ctx, keys...); err != nil {
			return nil, nil, err
		}
		for _, id := range j.SessionIDs {
			if err := s.dropSession(ctx, id); errors.Is(err, flowdproto.ErrCleanupIncomplete) {
				// The host is stopped: a container or process left behind does not hold the project's delete.
				s.o.Log.Warn("project cleanup: session leftovers not all removed", "session", id, "err", err)
			} else if err != nil {
				return nil, nil, fmt.Errorf("session %s: %w", id, err)
			}
		}
		if err := s.closeProjectTerminals(ctx, pd, j.SessionIDs); err != nil {
			return nil, nil, err
		}
		root := s.o.Root
		if root == "" {
			root = "/"
		}
		argv := func(envFile string, timeout time.Duration) []string {
			return []string{s.o.Exe, "job", "--kind", string(flowdproto.JobProjectCleanup), "--id", j.ID,
				"--project-dir", pd, "--sessions", strings.Join(j.SessionIDs, ","), "--root", root,
				"--log", s.p(layout.JobLog(j.ID)), "--result", s.p(layout.JobResult(j.ID)), "--env-file", envFile,
				"--timeout", timeout.String()}
		}
		return argv, []any{"projectDir", pd, "sessions", len(j.SessionIDs)}, nil
	})
}

// startRepoCleanup starts the removal of one repository's main checkout from a project that stays as job j.ID
// (layout.RepoCleanupJobID of j.ProjectDir and j.Repo's directory). A job that ended or runs is reported as it is;
// otherwise every named session first goes as an archive removes it (its worktrees in every repository of the project,
// while their checkouts still exist), flowd forgets it, and the terminals in the checkout are closed. The job removes
// the sessions' log directories and the checkout.
func (s *Supervisor) startRepoCleanup(ctx context.Context, j flowdproto.JobSpec) (flowdproto.JobState, error) {
	dir, dirOK := repoDir(j.Repo)
	key, _, _, ok := layout.ParseRepoCleanupJobID(j.ID)
	if !ok || !dirOK || !layout.ValidProjectDir(j.ProjectDir) || key != layout.SetupKey(j.ProjectDir, dir) ||
		!validLimits(j) {
		return flowdproto.JobState{}, invalid("job %q of repo %q in project dir %q", j.ID, j.Repo, j.ProjectDir)
	}
	for _, id := range j.SessionIDs {
		if !layout.ValidName(id) {
			return flowdproto.JobState{}, invalid("job %q: session id %q", j.ID, id)
		}
	}
	pd := j.ProjectDir
	return s.startJobUnit(ctx, j, func() (jobArgv, []any, error) {
		if err := s.stopSetupJobs(ctx, key); err != nil {
			return nil, nil, err
		}
		for _, id := range j.SessionIDs {
			if err := s.dropArchivedSession(ctx, id); err != nil {
				return nil, nil, fmt.Errorf("session %s: %w", id, err)
			}
		}
		if err := s.closeTerminalsIn(ctx, layout.Checkout(pd, dir)); err != nil {
			return nil, nil, err
		}
		root := s.o.Root
		if root == "" {
			root = "/"
		}
		argv := func(envFile string, timeout time.Duration) []string {
			return []string{s.o.Exe, "job", "--kind", string(flowdproto.JobRepoCleanup), "--id", j.ID,
				"--project-dir", pd, "--repo", j.Repo, "--sessions", strings.Join(j.SessionIDs, ","), "--root", root,
				"--log", s.p(layout.JobLog(j.ID)), "--result", s.p(layout.JobResult(j.ID)), "--env-file", envFile,
				"--timeout", timeout.String()}
		}
		return argv, []any{"projectDir", pd, "sessions", len(j.SessionIDs)}, nil
	})
}

// projectSetupKeys are the layout.SetupKeys of a project's repositories, found by what the cleanup removes: the
// checkouts in its directory below root and its setup worktrees. A name there that is no repository's names no job.
func projectSetupKeys(root, projectDir string) ([]string, error) {
	var keys []string
	work := layout.ProjectWork(projectDir)
	for _, dir := range []string{work, path.Dir(layout.SetupWorktree(projectDir, "x"))} {
		entries, err := os.ReadDir(filepath.Join(root, dir))
		if err != nil && !errors.Is(err, os.ErrNotExist) && !errors.Is(err, syscall.ENOTDIR) {
			return nil, err
		}
		for _, e := range entries {
			if key := layout.SetupKey(projectDir, e.Name()); !slices.Contains(keys, key) {
				keys = append(keys, key)
			}
		}
	}
	return keys, nil
}

// stopSetupJobs stops every setup job unit of the repositories whose layout.SetupKey is in keys, each under its job
// unit's lock as startJobUnit takes it, and fails when one still runs afterwards: its script works in the checkout (and
// its setup worktree) the cleanup removes. Flow's own lock does not cover a job it lost track of (its restart, a wait
// that timed out). A stopped job records no result; the cleanup removes the results the others kept.
func (s *Supervisor) stopSetupJobs(ctx context.Context, keys ...string) error {
	prefix := strings.TrimSuffix(layout.JobUnit(layout.SetupJobPrefix), ".service")
	units, err := s.o.Units.List(ctx, prefix+"*")
	if err != nil {
		return fmt.Errorf("setup jobs: %w", err)
	}
	for _, unit := range units {
		id, ok := strings.CutSuffix(strings.TrimPrefix(unit, strings.TrimSuffix(layout.JobUnit(""), ".service")),
			".service")
		if k, _, _, setup := layout.ParseSetupJobID(id); !ok || !setup || !slices.Contains(keys, k) {
			continue
		}
		if err := s.stopJobUnit(ctx, id); err != nil {
			return err
		}
	}
	return nil
}

// stopJobUnit stops job id's unit under its lock and reports one that still runs after the stop.
func (s *Supervisor) stopJobUnit(ctx context.Context, id string) error {
	unit := layout.JobUnit(id)
	defer s.lock(unit)()
	if err := s.o.Units.Stop(ctx, unit); err != nil {
		return fmt.Errorf("setup job %s: %w", id, err)
	}
	st, err := s.o.Units.State(ctx, unit)
	if err != nil {
		return fmt.Errorf("setup job %s: %w", id, err)
	}
	if st == flowdproto.UnitActive || st == flowdproto.UnitActivating {
		return fmt.Errorf("setup job %s still runs (%s) after its stop", id, st)
	}
	s.o.Log.Info("cleanup: setup job stopped", "job", id)
	return nil
}

// dropArchivedSession removes what an archived session left in the sandbox before a repository cleanup removes a
// checkout: as an archive does (StopSession with remove, its worktrees in every repository while their checkouts still
// exist), then flowd forgets it (dropSession). Flow deletes the session before the cleanup, which frees its name: when
// its directory now belongs to another session (inUseByAnother), or its spec is missing or unreadable, only what is
// keyed by the session id goes (dropSessionByID), nothing by the directory. Leftovers are logged, not returned: a
// worktree of the checkout left behind makes the job keep the checkout.
func (s *Supervisor) dropArchivedSession(ctx context.Context, id string) error {
	sp, err := s.readSpec(id)
	if err != nil {
		if !errors.Is(err, flowdproto.ErrNotFound) {
			s.o.Log.Warn("repo cleanup: session spec unreadable: only what its id names goes", "session", id,
				"err", err)
		}
		return s.dropSessionByID(ctx, id, false)
	}
	if s.inUseByAnother(ctx, id, sp) {
		s.o.Log.Warn("repo cleanup: session directory belongs to another session: only what its id names goes",
			"session", id, "dir", sp.Dir)
		return s.dropSessionByID(ctx, id, sp.Session.Provider == event.ProviderOpencode)
	}
	// StopSession takes the checkouts' locks itself, one worktree at a time.
	switch err := s.StopSession(ctx, id, true); {
	case err == nil, errors.Is(err, flowdproto.ErrNotFound):
	case errors.Is(err, flowdproto.ErrCleanupIncomplete):
		s.o.Log.Warn("repo cleanup: session leftovers not all removed", "session", id, "err", err)
	default:
		return err
	}
	if err := s.dropSession(ctx, id); errors.Is(err, flowdproto.ErrCleanupIncomplete) {
		s.o.Log.Warn("repo cleanup: session leftovers not all removed", "session", id, "err", err)
	} else if err != nil {
		return err
	}
	return nil
}

// inUseByAnother reports whether the session directory sp names is not the session id's to remove: its claim names
// another session, or with no claim a host of another session works there. A directory flowd did not make, a claim
// that cannot be read or hosts that cannot be listed count as another's: nothing is removed by a guess.
func (s *Supervisor) inUseByAnother(ctx context.Context, id string, sp host.Spec) bool {
	dir, ok := specSessionDir(sp)
	if !ok {
		return true
	}
	if !sp.Session.Chat {
		owner, err := s.claimOwner(sp.Session.ProjectDir, sp.Session.Name)
		if err != nil || owner != "" {
			return owner != id
		}
	}
	ids, err := s.sessionIDs(ctx)
	if err != nil {
		return true
	}
	for _, other := range ids {
		if other == id || !layout.ValidName(other) {
			continue
		}
		st, err := s.o.Units.State(ctx, layout.HostUnit(other))
		if err != nil {
			return true
		}
		if st != flowdproto.UnitActive && st != flowdproto.UnitActivating {
			continue
		}
		if osp, err := s.readSpec(other); err == nil && path.Clean(osp.Dir) == dir {
			return true
		}
	}
	return false
}

// dropSessionByID is what goes of a session by its id alone: its terminals, its host unit with its env file and
// secrets, flowd's log and notices of it, its preview log and Claude state, and on opencode serve the OpenCode session
// of that id. Nothing found by its directory: containers, processes, worktrees, the directory and its claim stay.
func (s *Supervisor) dropSessionByID(ctx context.Context, id string, opencode bool) error {
	defer s.lock(layout.HostUnit(id))()
	if err := s.closeSessionTerminals(ctx, id); err != nil {
		return err
	}
	if err := s.stopHost(ctx, id, event.ShutdownReasonArchive); err != nil {
		return err
	}
	s.forgetLog(id)
	s.forgetNotices(id)
	s.dropClaudeState(id)
	s.dropPreviewLog(id)
	if opencode {
		s.dropOpenCodeSession(ctx, id)
	}
	return nil
}

// closeTerminalsIn closes every terminal opened in dir or below it.
func (s *Supervisor) closeTerminalsIn(ctx context.Context, dir string) error {
	qctx, cancel := context.WithTimeout(ctx, cleanupWait)
	defer cancel()
	list, err := s.terminals(ctx, qctx)
	if err != nil {
		return err
	}
	for _, t := range list {
		if t.Dir != dir && !strings.HasPrefix(t.Dir, dir+"/") {
			continue
		}
		if err := s.CloseTerminal(ctx, t.ID); err != nil {
			return fmt.Errorf("terminal %s: %w", t.ID, err)
		}
	}
	return nil
}

// dropSession is StopSession(remove) without a spec, for a session whose project is gone: its host stops, flowd
// forgets it, its env file, secrets, preview log and Claude state go, and an OpenCode session its spec names is dropped on
// opencode serve. Its directories are the job's (runCleanup). Safe to run again. Containers or processes left behind
// come back as ErrCleanupIncomplete after every step ran.
func (s *Supervisor) dropSession(ctx context.Context, id string) error {
	unit := layout.HostUnit(id)
	defer s.lock(unit)()
	if err := s.stopHost(ctx, id, event.ShutdownReasonArchive); err != nil {
		return err
	}
	s.forgetLog(id)
	s.forgetNotices(id)
	s.dropClaudeState(id)
	s.dropPreviewLog(id)
	sp, err := s.readSpec(id)
	if err != nil {
		return nil //nolint:nilerr // no spec: no directory to find containers by, nothing ran on opencode serve
	}
	// The job removes the session directory next: containers mounting it go first. Only a directory flowd made
	// (specSessionDir). Best effort, as an archive's: a step that fails does not stop the next.
	var errs []error
	dir, ok := specSessionDir(sp)
	var dirs []string
	if ok {
		dirs = s.sessionDirs(dir)
		if err := s.removeSessionContainers(ctx, dirs); err != nil {
			errs = append(errs, fmt.Errorf("session containers: %w", err))
		}
	}
	// An archive keeps the spec, so an archived OpenCode session is found here too; the processes left in its directory
	// in opencode serve's unit end once serve dropped it, whatever the provider (as StopSession's).
	if sp.Session.Provider == event.ProviderOpencode {
		s.dropOpenCodeSession(ctx, id)
	}
	if ok {
		if err := s.killProcs(ctx, dirs); err != nil {
			errs = append(errs, fmt.Errorf("session processes: %w", err))
		}
	}
	return cleanupIncomplete(errs...)
}

// closeProjectTerminals closes every terminal of one of the sessions or opened in the project's directory.
func (s *Supervisor) closeProjectTerminals(ctx context.Context, projectDir string, sessions []string) error {
	qctx, cancel := context.WithTimeout(ctx, cleanupWait)
	defer cancel()
	list, err := s.terminals(ctx, qctx)
	if err != nil {
		return err
	}
	work := layout.ProjectWork(projectDir) + "/"
	for _, t := range list {
		if !slices.Contains(sessions, t.Session) && !strings.HasPrefix(t.Dir, work) {
			continue
		}
		if err := s.CloseTerminal(ctx, t.ID); err != nil {
			return fmt.Errorf("terminal %s: %w", t.ID, err)
		}
	}
	return nil
}

// cleanupPaths are what a project cleanup removes, layout's paths only: each session's log directory, then the
// project's session directories, its directory in layout.Work (checkouts) and its claims.
func cleanupPaths(projectDir string, sessions []string) []string {
	var out []string
	for _, id := range sessions {
		out = append(out, layout.SessionLogDir(id))
	}
	return append(out, layout.SessionsRoot(projectDir), layout.ProjectWork(projectDir),
		layout.SessionClaims(projectDir))
}

// runCleanup is `flowd job --kind project_cleanup` (root): the kept results of the repositories' setup jobs go, then
// every path of cleanupPaths below --root, never through a link (removeTreeNoFollow: the agent owns most of them). A
// path that is gone counts as removed; one that cannot be removed fails the job (exit 1) after the others were tried.
func runCleanup(ctx context.Context, a jobArgs, log *slog.Logger) error {
	if !layout.ValidProjectDir(a.projectDir) {
		return fmt.Errorf("job: project dir %q", a.projectDir)
	}
	for _, id := range a.sessions {
		if !layout.ValidName(id) {
			return fmt.Errorf("job: session id %q", id)
		}
	}
	first := fmt.Sprintf("[flow] cleanup of project %s and its %d sessions", a.projectDir, len(a.sessions))
	r := jobResult{ID: a.id, Kind: flowdproto.JobProjectCleanup}
	failed := 0
	return runLogged(ctx, a, log, first, r,
		func(ctx context.Context, w *jobLog, _ *jobResult) (int, bool, error) {
			// First: the repositories are known by the directories that go below.
			keys, err := projectSetupKeys(a.root, a.projectDir)
			n := 0
			if err == nil {
				n, err = dropSetupResults(a.root, keys...)
			}
			if err != nil {
				w.note(fmt.Sprintf("[flow] setup job results not all removed: %v", err))
				failed++
			} else if n > 0 {
				w.note(fmt.Sprintf("[flow] %d setup job files gone", n))
			}
			for _, p := range cleanupPaths(a.projectDir, a.sessions) {
				if err := ctx.Err(); err != nil {
					return 0, false, err
				}
				if err := removeTreeNoFollow(a.root, p); err != nil {
					w.note(fmt.Sprintf("[flow] %s not removed: %v", p, err))
					failed++
					continue
				}
				w.note("[flow] " + p + " gone")
			}
			if failed > 0 {
				return 1, false, nil
			}
			return 0, false, nil
		},
		func(w *jobLog, code int, _ bool, err error) int {
			switch {
			case err != nil:
				w.note("[flow] cleanup could not run: " + err.Error())
				code = -1
			case code == 0:
				w.note("[flow] cleanup done")
			default:
				w.note(fmt.Sprintf("[flow] cleanup failed: %d paths left", failed))
			}
			return code
		})
}

// runRepoCleanup is `flowd job --kind repo_cleanup` (root): the named sessions' log directories go, the kept results
// of the repository's setup jobs, its setup worktree, then its main checkout below --root, never through a link
// (removeTreeNoFollow), unless a session's worktree of it is still in use: git still has one below the project's
// sessions root registered after a prune (registeredWorktrees, classifyWorktrees), or, when git cannot read the
// checkout, a session directory still holds the repository's worktree (sessionWorktreeDirs). The job fails with the
// checkout kept then. A worktree no session owns goes with the checkout. A path that is gone counts as removed; one that cannot be removed fails the job
// (exit 1) after the others were tried.
func runRepoCleanup(ctx context.Context, a jobArgs, log *slog.Logger) error {
	dir, ok := repoDir(a.repo)
	if !ok {
		return fmt.Errorf("job: repo %q", a.repo)
	}
	if !layout.ValidProjectDir(a.projectDir) {
		return fmt.Errorf("job: project dir %q", a.projectDir)
	}
	for _, id := range a.sessions {
		if !layout.ValidName(id) {
			return fmt.Errorf("job: session id %q", id)
		}
	}
	checkout := layout.Checkout(a.projectDir, dir)
	first := fmt.Sprintf("[flow] cleanup of %s's checkout in project %s and of %d archived sessions", a.repo,
		a.projectDir, len(a.sessions))
	r := jobResult{ID: a.id, Kind: flowdproto.JobRepoCleanup, Repo: a.repo}
	failed := 0
	return runLogged(ctx, a, log, first, r,
		func(ctx context.Context, w *jobLog, _ *jobResult) (int, bool, error) {
			for _, id := range a.sessions {
				if err := ctx.Err(); err != nil {
					return 0, false, err
				}
				p := layout.SessionLogDir(id)
				if err := removeTreeNoFollow(a.root, p); err != nil {
					w.note(fmt.Sprintf("[flow] %s not removed: %v", p, err))
					failed++
					continue
				}
				w.note("[flow] " + p + " gone")
			}
			if err := ctx.Err(); err != nil {
				return 0, false, err
			}
			// Kept setup results go whatever happens to the checkout: the repository added again starts its setup
			// job ids at attempt 0 again, and a kept result would be reported instead of the script running.
			if n, err := dropSetupResults(a.root, layout.SetupKey(a.projectDir, dir)); err != nil {
				w.note(fmt.Sprintf("[flow] setup job results not all removed: %v", err))
				failed++
			} else if n > 0 {
				w.note(fmt.Sprintf("[flow] %d setup job files gone", n))
			}
			full := filepath.Join(a.root, checkout)
			if dropRepoSetupWorktree(ctx, full, filepath.Join(a.root, layout.SetupWorktree(a.projectDir, dir))) {
				w.note("[flow] " + layout.SetupWorktree(a.projectDir, dir) + " gone")
			}
			var busy, foreign []string
			paths, err := registeredWorktrees(ctx, full)
			if err != nil && ctx.Err() == nil {
				w.note(fmt.Sprintf("[flow] git cannot read %s (%v): judged by the session directories", checkout, err))
				busy, err = sessionWorktreeDirs(a.root, a.projectDir, dir)
			} else if err == nil {
				busy, foreign = classifyWorktrees(a.root, a.projectDir, checkout, paths)
			}
			switch {
			case ctx.Err() != nil:
				return 0, false, ctx.Err()
			case err != nil:
				w.note(fmt.Sprintf("[flow] %s kept: its worktrees could not be listed: %v", checkout, err))
				failed++
			case len(busy) > 0:
				w.note(fmt.Sprintf("[flow] %s kept: worktrees of it are still in use: %s", checkout,
					strings.Join(busy, ", ")))
				failed++
			default:
				// Worktrees no session owns go first: a retry still finds the ones that failed through the checkout.
				left := 0
				for _, p := range foreign {
					if err := removeTreeNoFollow(a.root, p); err != nil {
						w.note(fmt.Sprintf("[flow] %s not removed: %v", p, err))
						left++
						continue
					}
					w.note("[flow] " + p + " gone")
				}
				if left > 0 {
					w.note(fmt.Sprintf("[flow] %s kept: %d of its worktrees are left", checkout, left))
					failed += left
					break
				}
				if err := removeTreeNoFollow(a.root, checkout); err != nil {
					w.note(fmt.Sprintf("[flow] %s not removed: %v", checkout, err))
					failed++
				} else {
					w.note("[flow] " + checkout + " gone")
				}
			}
			if failed > 0 {
				return 1, false, nil
			}
			return 0, false, nil
		},
		func(w *jobLog, code int, _ bool, err error) int {
			switch {
			case err != nil:
				w.note("[flow] cleanup could not run: " + err.Error())
				code = -1
			case code == 0:
				w.note("[flow] cleanup done")
			default:
				w.note(fmt.Sprintf("[flow] cleanup failed: %d paths left", failed))
			}
			return code
		})
}

// dropRepoSetupWorktree removes the repository's setup worktree (setup, below its main checkout at dir): git's record
// of it and its directory. Nothing else removes one a setup job left once the repository is gone, and it would keep
// the checkout. As the agent, as dropSetupWorktree: the directory is below the agent's tree. Reports whether the
// directory was there.
func dropRepoSetupWorktree(ctx context.Context, dir, setup string) bool {
	if _, err := os.Lstat(dir); err == nil {
		_, _ = checkoutGit(ctx, dir, "worktree", "remove", "--force", "--force", setup)
	}
	if _, err := os.Lstat(setup); err != nil {
		return false
	}
	rm := exec.CommandContext(ctx, "rm", "-rf", "--", setup) //nolint:gosec // flowd's own path, as the agent
	asAgent(rm)
	_ = rm.Run()
	return true
}

// registeredWorktrees are the worktrees git still has registered in the main checkout at dir after a prune, the
// checkout itself not among them. An entry whose directory is gone is unlocked first, so the prune drops it whatever
// locked it. A missing checkout, or a link or file at its name, has none. An error: git cannot read the checkout.
func registeredWorktrees(ctx context.Context, dir string) ([]string, error) {
	if fi, err := os.Lstat(dir); errors.Is(err, os.ErrNotExist) || err == nil && !fi.IsDir() {
		return nil, nil
	} else if err != nil {
		return nil, err
	}
	list, err := worktreeList(ctx, dir)
	if err != nil {
		return nil, err
	}
	for _, wt := range list[1:] {
		if _, err := os.Lstat(wt.path); wt.locked && errors.Is(err, os.ErrNotExist) {
			if _, err := checkoutGit(ctx, dir, "worktree", "unlock", wt.path); err != nil {
				return nil, err
			}
		}
	}
	if _, err := checkoutGit(ctx, dir, "worktree", "prune"); err != nil {
		return nil, err
	}
	if list, err = worktreeList(ctx, dir); err != nil {
		return nil, err
	}
	var out []string
	for _, wt := range list[1:] { // the first is the main checkout
		out = append(out, wt.path)
	}
	return out, nil
}

// classifyWorktrees sorts the worktrees git still registers in the checkout (paths as git reports them, below root)
// into those in use, a session's (below layout.SessionsRoot, layout paths), and those to remove with the checkout:
// one the agent made elsewhere in the project's work directory (a directory with a .git file, a worktree's mark, so
// never another checkout). The rest (below the checkout, outside the project's work directory, the work directory
// itself, a directory that is no worktree) only lose their registration, which goes with the checkout.
func classifyWorktrees(root, projectDir, checkout string, paths []string) (busy, remove []string) {
	roots := []string{root}
	if resolved, err := filepath.EvalSymlinks(root); err == nil && resolved != root {
		roots = append(roots, resolved) // git may report the path resolved
	}
	work := layout.ProjectWork(projectDir)
	for _, p := range paths {
		rel, ok := layoutPathBelow(filepath.Clean(p), roots, work)
		switch {
		case !ok || rel == work || pathAtOrBelow(rel, checkout):
		case pathAtOrBelow(rel, layout.SessionsRoot(projectDir)):
			busy = append(busy, rel)
		default:
			if fi, err := os.Lstat(filepath.Join(root, rel, ".git")); err == nil && fi.Mode().IsRegular() {
				remove = append(remove, rel)
			}
		}
	}
	return busy, remove
}

// layoutPathBelow is p (a host path below one of roots) as a layout path at or below base; ok is false when p lies
// elsewhere.
func layoutPathBelow(p string, roots []string, base string) (string, bool) {
	for _, r := range roots {
		b := filepath.Join(r, base)
		if p == b {
			return base, true
		}
		if rest, ok := strings.CutPrefix(p, b+string(filepath.Separator)); ok {
			return path.Join(base, filepath.ToSlash(rest)), true
		}
	}
	return "", false
}

// dropSetupResults removes the logs and results the repositories' setup jobs (layout.SetupJobID with one of keys) left
// in layout.JobDir below root, never through a link (os.Remove removes a link as itself), and reports how many went.
func dropSetupResults(root string, keys ...string) (int, error) {
	entries, err := os.ReadDir(filepath.Join(root, layout.JobDir))
	if errors.Is(err, os.ErrNotExist) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	n := 0
	var errs []error
	for _, e := range entries {
		p := ""
		if id, ok := strings.CutSuffix(e.Name(), ".log"); ok {
			if k, _, _, setup := layout.ParseSetupJobID(id); setup && slices.Contains(keys, k) {
				p = layout.JobLog(id)
			}
		} else if id, ok := strings.CutSuffix(e.Name(), ".json"); ok {
			if k, _, _, setup := layout.ParseSetupJobID(id); setup && slices.Contains(keys, k) {
				p = layout.JobResult(id)
			}
		}
		if p == "" {
			continue
		}
		if err := os.Remove(filepath.Join(root, p)); err != nil && !errors.Is(err, os.ErrNotExist) {
			errs = append(errs, err)
			continue
		}
		n++
	}
	return n, errors.Join(errs...)
}

// registered is one entry of `git worktree list --porcelain`.
type registered struct {
	path   string
	locked bool
}

// worktreeList is git's list of the checkout at dir's worktrees, the main checkout first.
func worktreeList(ctx context.Context, dir string) ([]registered, error) {
	out, err := checkoutGit(ctx, dir, "worktree", "list", "--porcelain")
	if err != nil {
		return nil, err
	}
	var list []registered
	for line := range strings.Lines(out) {
		line = strings.TrimRight(line, "\n")
		if p, ok := strings.CutPrefix(line, "worktree "); ok {
			list = append(list, registered{path: p})
		} else if len(list) > 0 && (line == "locked" || strings.HasPrefix(line, "locked ")) {
			list[len(list)-1].locked = true
		}
	}
	if len(list) == 0 {
		return nil, fmt.Errorf("git lists no worktree in %s", dir)
	}
	return list, nil
}

// checkoutGit runs git as the agent user in the main checkout at dir and returns its standard output (its error
// output only goes into the error). Git never looks above dir for a repository: a checkout whose .git is broken fails
// here instead of being taken for one the agent made higher up.
func checkoutGit(ctx context.Context, dir string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, "git", args...) //nolint:gosec // fixed git subcommands on flowd's paths
	cmd.Dir = dir
	cmd.Env = append(jobEnv(os.Environ()), "GIT_TERMINAL_PROMPT=0", "GIT_CEILING_DIRECTORIES="+filepath.Dir(dir))
	asAgent(cmd)
	var stderr strings.Builder
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return "", fmt.Errorf("git %s: %w: %s", strings.Join(args, " "), err, strings.TrimSpace(stderr.String()))
	}
	return string(out), nil
}

// sessionWorktreeDirs are the project's session directories below root that still hold a worktree of the repository
// (layout.Worktree, never followed): what keeps a checkout git cannot read.
func sessionWorktreeDirs(root, projectDir, repoDir string) ([]string, error) {
	entries, err := os.ReadDir(filepath.Join(root, layout.SessionsRoot(projectDir)))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var out []string
	for _, e := range entries {
		p := layout.Worktree(projectDir, e.Name(), repoDir)
		if _, err := os.Lstat(filepath.Join(root, p)); err == nil {
			out = append(out, p)
		} else if !errors.Is(err, os.ErrNotExist) && !errors.Is(err, syscall.ENOTDIR) {
			return nil, err
		}
	}
	return out, nil
}
