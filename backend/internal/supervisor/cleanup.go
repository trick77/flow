package supervisor

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"time"

	"github.com/trick77/flow/internal/event"
	"github.com/trick77/flow/internal/flowdproto"
	"github.com/trick77/flow/internal/layout"
)

// Project cleanup (flowdproto.JobProjectCleanup): a deleted project's work goes in two halves. flowd itself stops
// what runs and drops its own state of the sessions (it alone holds that state), then a root job unit removes the
// directories: removing a project's checkouts and node_modules takes longer than a call may.

// cleanupWait bounds the terminal questions of a cleanup's start: a terminal that does not answer in time is judged
// by its unit alone (and kept).
const cleanupWait = 5 * time.Second

// startCleanup starts a project cleanup as job j.ID (layout.CleanupJobID of j.ProjectDir). A cleanup that ended or
// runs is reported as it is; otherwise every session's host and terminals are stopped first.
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
	// An archive keeps the spec, so an archived OpenCode session is found here too; the processes its agent left in
	// opencode serve's unit end once serve dropped it.
	if sp.Session.Provider == event.ProviderOpencode {
		s.dropOpenCodeSession(ctx, id)
		if ok {
			if err := s.killProcs(ctx, dirs); err != nil {
				errs = append(errs, fmt.Errorf("session processes: %w", err))
			}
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

// runCleanup is `flowd job --kind project_cleanup` (root): every path of cleanupPaths below --root goes, never
// through a link (removeTreeNoFollow: the agent owns most of them). A path that is gone counts as removed; one that
// cannot be removed fails the job (exit 1) after the others were tried.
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
