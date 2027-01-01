package sandboxes

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net"
	"net/http"
	"slices"
	"strconv"
	"time"

	"golang.org/x/sync/errgroup"

	"github.com/trick77/ship/kit/logging"

	"github.com/trick77/flow/internal/apitypes"
	"github.com/trick77/flow/internal/flowdproto"
	"github.com/trick77/flow/internal/httpapi"
	"github.com/trick77/flow/internal/layout"
	"github.com/trick77/flow/internal/projects"
	"github.com/trick77/flow/internal/redact"
	"github.com/trick77/flow/internal/sandbox"
)

// Setup scripts run per repository (docs/projects.md, Setup scripts). flowd reads .flow/setup.sh from the
// fetched default branch and reports its blob (flowdproto.RepoState.SetupBlob); the job id carries the blob's hash
// and the row's attempt (layout.SetupJobID), so a changed script or a retry is a new job, and the same id is the same
// job across Flow's and flowd's restarts. The project_repos row keeps hash, attempt and status (projects.Setup*).
// Flow compares at every bring-up, when a project is added (SetupProject) and before a session's host starts
// (ProjectReady; for a resume at most once per HostFreshFor); jobs of one project run one at a time in project order
// under the project's lock, never the sandbox's, so other projects never wait for them. A failed or timed-out script marks its repository failed, which
// blocks its project's sessions until the hash changes or the owner retries (RetrySetup); the sandbox goes on.

// ErrSetupFailed means a repository's setup script exited with a status other than 0 or ran past its time limit, or
// its checkout failed: its project is blocked.
var ErrSetupFailed = errors.New("sandboxes: setup script failed")

// errJobCutOff: a job's unit ended without a result (the sandbox stopped under it). Its repository stays running, so
// the next look starts the same job again.
var errJobCutOff = errors.New("sandboxes: setup job ended without a result")

// setupGrace is what Flow waits for a job past its time limit: flowd ends it at the limit and needs a moment to
// kill what is left and record the result.
const setupGrace = 2 * time.Minute

// setupPoll is how often a running job is asked about. A var for tests.
var setupPoll = 2 * time.Second

// setupPollFast is how often a running job is asked about during its first setupPollFastFor: a job that ends fast
// (a config sync on a session resume) must not cost a full setupPoll of waiting. Past that window the job is a long
// setup script and setupPoll takes over. Vars for tests.
var (
	setupPollFast    = 100 * time.Millisecond
	setupPollFastFor = 3 * time.Second
)

// jobPollAfter waits out one poll interval. A var for tests.
var jobPollAfter = time.After

// jobPollWait is the wait before the next look at a job: setupPollFast while the last answer was a running job and
// waiting began less than setupPollFastFor ago, else setupPoll. flowd unavailable (err set) always waits setupPoll.
func jobPollWait(err error, waited time.Duration) time.Duration {
	if err == nil && waited < setupPollFastFor {
		return setupPollFast
	}
	return setupPoll
}

// setupLogPage bounds the lines one setup-log answer carries.
const setupLogPage = flowdproto.JobLogPage

// setupHeader is the setup log's line before a repository's part: "== owner/name (project): what ==", marked
// SetupLine.Header so a script printing the same text is never taken for one. The log spans every project and two
// projects may hold the same repository; a project's card keeps the parts whose header starts with its own
// repository and name (ui/src/pages/SetupLog.tsx).
func setupHeader(projectName, repo, what string) string {
	return "== " + repo + " (" + projectName + "): " + what + " =="
}

func (m *Manager) setupTimeout() time.Duration {
	if m.SetupTimeout > 0 {
		return m.SetupTimeout
	}
	return flowdproto.JobTimeout
}

// setupBudget is the time a bring-up may spend in setup scripts on top of bringTimeout: each repository's limit and
// grace, over every project, as if all ran one after another (the worst case: one project holds them all).
func (m *Manager) setupBudget(ctx context.Context) time.Duration {
	ps, err := m.Projects.List(ctx)
	if err != nil {
		return 0 // the bring-up fails reading them again
	}
	n := 0
	for _, p := range ps {
		repos, err := m.Projects.Repos(ctx, p.ID)
		if err != nil {
			return 0
		}
		n += len(repos)
	}
	return time.Duration(n) * (m.setupTimeout() + setupGrace)
}

// projectLock serializes a project's checkouts and setup jobs (a bring-up, a new project, a retry, a session's
// start), waiting as long as ctx lasts.
func (m *Manager) projectLock(ctx context.Context, projectID string) (func(), error) {
	l := m.projectLockChan(projectID)
	select {
	case l <- struct{}{}:
		return func() { <-l }, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func (m *Manager) projectLockChan(projectID string) chan struct{} {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.projectLocks == nil {
		m.projectLocks = map[string]chan struct{}{}
	}
	l, ok := m.projectLocks[projectID]
	if !ok {
		l = make(chan struct{}, 1)
		m.projectLocks[projectID] = l
	}
	return l
}

// repoErrs keeps the last checkout error of each repository (by row id) for the setup log; guarded by mu.
func (m *Manager) noteRepoErr(repoID string, err error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.repoErrs == nil {
		m.repoErrs = map[string]string{}
	}
	if err == nil {
		delete(m.repoErrs, repoID)
		return
	}
	m.repoErrs[repoID] = err.Error()
}

func (m *Manager) repoErr(repoID string) string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.repoErrs[repoID]
}

func (m *Manager) projectChanged(projectID string) {
	if m.ProjectChanged != nil {
		m.ProjectChanged(projectID)
	}
}

// cleanupLockWait bounds an owner's wait behind a repository cleanup that holds the project's lock (projectTryLock):
// its job drops the removed sessions and the checkout, seconds as a rule.
const cleanupLockWait = 2 * time.Minute

// projectTryLock takes the project's lock when it is free within LockWait, else sandbox_busy: an owner's delete
// answers at once instead of waiting minutes for a running setup job. A repository cleanup holding the lock (the pass
// after a removal) is no setup: it is waited for, as long as ctx lasts and at most cleanupLockWait, and LockWait counts
// again from its end.
func (m *Manager) projectTryLock(ctx context.Context, projectID string) (func(), error) {
	l := m.projectLockChan(projectID)
	unlock := func() { <-l }
	start := time.Now()
	deadline := start.Add(m.LockWait)
	tick := time.NewTicker(lockPoll)
	defer tick.Stop()
	for {
		select {
		case l <- struct{}{}:
			return unlock, nil
		default:
		}
		now := time.Now()
		switch {
		case m.cleanupHolds(projectID):
			if now.Sub(start) > cleanupLockWait {
				return nil, apitypes.Fail(apitypes.ErrorCodeSandboxBusy, "a repository cleanup of the project runs")
			}
			deadline = now.Add(m.LockWait)
		case !now.Before(deadline):
			return nil, apitypes.Fail(apitypes.ErrorCodeSandboxBusy, "a setup of the project runs")
		}
		select {
		case l <- struct{}{}:
			return unlock, nil
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-tick.C:
		}
	}
}

// holdForCleanup marks the project's lock, taken by the caller, as held by a repository cleanup until the returned
// func runs (before the unlock).
func (m *Manager) holdForCleanup(projectID string) func() {
	m.mu.Lock()
	if m.cleanupHeld == nil {
		m.cleanupHeld = map[string]bool{}
	}
	m.cleanupHeld[projectID] = true
	m.mu.Unlock()
	return func() {
		m.mu.Lock()
		delete(m.cleanupHeld, projectID)
		m.mu.Unlock()
	}
}

func (m *Manager) cleanupHolds(projectID string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.cleanupHeld[projectID]
}

// bringIn is syncProject under the project's lock, naming every step and asking no kept job again (a new project, a
// retry; a bring-up rechecks through bringInNaming). A project deleted while it waited for the lock is left alone:
// its directory went with its cleanup and must not be cloned again.
func (m *Manager) bringIn(ctx context.Context, api flowdproto.API, p projects.Project) error {
	return m.bringInNaming(ctx, api, p, false, namesAll)
}

// stepNaming says which steps a sync names (Sandbox.step).
type stepNaming int

const (
	// namesNone: no step at all (a no-start reconnect: no operation).
	namesNone stepNaming = iota
	// namesScripts: only a setup script that really runs (a session's start, ProjectReady: its fetch of a set-up
	// project is no setup and tells nothing).
	namesScripts
	// namesAll: each checkout and each script that really runs (a setup: a bring-up, a new project, a retry).
	namesAll
)

// setupParallel is how many projects a bring-up takes in at once at most. After a rebuild their scripts are near
// no-ops and the time goes into waiting for GitHub, git and systemd (about 0.9 s a repository, measured with 16); the
// bound is for scripts that really build. setupShare is the memory each one gets at least: less memory, fewer at once.
const (
	setupParallel = 6
	setupShare    = 4 << 30
)

// bringUpLimits are how many projects a bring-up takes in at once and each script's limits: one script's memory
// divided among them, as that is near the whole sandbox by default and several full ones would have the kernel kill
// scripts, their projects blocked. No memory bound to divide: one at a time. A script that needs more than its share
// gets the full limit on a retry.
func (m *Manager) bringUpLimits() (int, flowdproto.Limits) {
	l := m.setupLimits()
	n := int(min(max(l.MemoryMaxBytes/setupShare, 1), setupParallel))
	l.MemoryMaxBytes /= int64(n)
	return n, l
}

// bringInAll takes every project in at a bring-up, several at a time (bringUpLimits), each under its own lock. Every job is
// asked for again: a new instance holds no results and runs them; a kept one only answers. A project that fails is
// logged and blocked on its own; one that could not be settled (a store error) keeps its rows, which may say done for
// an instance before this one, so its next ProjectReady asks for every job again (markRecheck). flowd gone is the
// sandbox's trouble: it ends the other projects' waits and is the answer (jobs already started run on, the next
// bring-up finds them).
func (m *Manager) bringInAll(ctx context.Context, api flowdproto.API, instance string, naming stepNaming) error {
	ps, err := m.Projects.List(ctx)
	if err != nil {
		return fmt.Errorf("projects: %w", err)
	}
	g, gctx := errgroup.WithContext(ctx)
	atOnce, _ := m.bringUpLimits()
	g.SetLimit(atOnce)
	for _, p := range ps {
		g.Go(func() error {
			// cutShort: another project found flowd gone; its error is the answer.
			cutShort := func() bool { return gctx.Err() != nil && ctx.Err() == nil }
			if cutShort() {
				return nil
			}
			err := m.bringInNaming(gctx, api, p, true, naming)
			switch {
			case err == nil, cutShort():
				return nil
			case errors.Is(err, flowdproto.ErrUnavailable):
				return err
			}
			m.Log.Warn("project setup", "sandbox", instance, "project", p.ID, logging.Err(err))
			return nil
		})
	}
	return g.Wait()
}

// bringInNaming is bringIn naming the steps naming says. A recheck that could not settle the project is left to its
// next ProjectReady (markRecheck).
func (m *Manager) bringInNaming(ctx context.Context, api flowdproto.API, p projects.Project, recheck bool,
	naming stepNaming) (err error) {
	unlock, err := m.projectLock(ctx, p.ID)
	if err != nil {
		return err
	}
	defer unlock()
	defer func() { // under the lock: no ProjectReady runs between the failure and its mark
		if recheck && err != nil && !errors.Is(err, ErrSetupFailed) {
			m.markRecheck(p.ID)
		}
	}()
	if _, err := m.Projects.Get(ctx, p.ID); errors.Is(err, projects.ErrNotFound) {
		m.Log.Debug("project deleted before its setup", "project", p.ID)
		return nil
	} else if err != nil {
		return err
	}
	_, err = m.syncProject(ctx, api, p, recheck, naming)
	return err
}

// syncProject makes sure the project's main checkouts exist (cloned, else fetched) and brings their setup scripts
// up to date, in project order. A pending cleanup of an earlier removal of a repository's directory runs first
// (finishRemovals); one that does not finish holds that repository back as failed, uncloned, until a retry. A checkout
// that fails (a clone, or one that is broken) marks its repository failed
// (hash cleared, so the first checkout that works again runs its script) and the others go on. A failed fetch of a
// working checkout (GitHub away, DNS, an expired token) is only logged: the checkout goes on as it was, its script
// read from its last fetch, so the stored hash and status hold. Per repository with a script: a new hash is a new
// job; the same hash done or failed is left as it is, unless recheck (a bring-up: the instance may be new, its job
// results gone, so every job is asked for again and a gone one runs; a kept one only answers); running is waited for
// on the same job. The answer: nil when every repository is done or has no script; ErrSetupFailed when one failed;
// another error when one could not be settled (flowd away, a job cut off: it stays running for the next look).
// The sync names its step (Sandbox.step) through an owner of its own, as naming says: checkout per repository,
// setup_script while a job really runs (not one that only answers its kept result). fetched is false when a
// checkout's fetch failed.
func (m *Manager) syncProject(ctx context.Context, api flowdproto.API, p projects.Project, recheck bool,
	naming stepNaming) (fetched bool, err error) {
	repos, err := m.Projects.Repos(ctx, p.ID)
	if err != nil {
		return false, fmt.Errorf("repos of project %s: %w", p.ID, err)
	}
	removals, err := m.pendingRepoCleanups(ctx, p.Dir)
	if err != nil {
		return false, fmt.Errorf("repository cleanups of project %s: %w", p.ID, err)
	}
	var steps *stepper // nil names nothing
	if naming != namesNone {
		steps = m.beginProjectStep(p.ID)
		defer steps.end()
	}
	fetched = true
	states := make([]flowdproto.RepoState, len(repos))
	broken := make([]bool, len(repos))
	var failed, unsettled []error
	for i, r := range repos {
		if naming == namesAll {
			steps.set(apitypes.SandboxStepCheckout, r.FullName)
		}
		if err := m.finishRemovals(ctx, api, r, removals); err != nil {
			if errors.Is(err, flowdproto.ErrUnavailable) || ctx.Err() != nil {
				return false, fmt.Errorf("repo %s: %w", r.FullName, err)
			}
			err = fmt.Errorf("its earlier removal from the project has not finished: %w", err)
			m.noteRepoErr(r.ID, err)
			m.Log.Warn("checkout held back: project blocked", "project", p.ID, "repo", r.FullName, logging.Err(err))
			m.setRepo(ctx, p.ID, &repos[i], "", r.SetupAttempt, projects.SetupFailed)
			failed = append(failed, fmt.Errorf("%w: checkout of %s: %w", ErrSetupFailed, r.FullName, err))
			broken[i] = true
			continue
		}
		rs, err := api.EnsureRepo(ctx, flowdproto.RepoSpec{Repo: r.FullName, DefaultBranch: r.DefaultBranch,
			ProjectDir: p.Dir})
		if err != nil && (errors.Is(err, flowdproto.ErrUnavailable) || ctx.Err() != nil) {
			return false, fmt.Errorf("repo %s: %w", r.FullName, err) // the sandbox's trouble, not the repository's
		}
		m.noteRepoErr(r.ID, err)
		if err != nil {
			m.Log.Warn("checkout failed: project blocked", "project", p.ID, "repo", r.FullName, logging.Err(err))
			m.setRepo(ctx, p.ID, &repos[i], "", r.SetupAttempt, projects.SetupFailed)
			failed = append(failed, fmt.Errorf("%w: checkout of %s: %w", ErrSetupFailed, r.FullName, err))
			broken[i] = true
			continue
		}
		if rs.FetchError != "" {
			fetched = false
			m.Log.Warn("fetch failed: the checkout goes on as it was", "project", p.ID, "repo", r.FullName,
				logging.Err(errors.New(rs.FetchError)))
		}
		states[i] = rs
	}
	steps.set("", "") // the checkouts are made; a script that really runs names its step
	for i := range repos {
		r := &repos[i]
		if broken[i] {
			continue
		}
		if ctx.Err() != nil { // the rest was never asked for: its rows stay as they are
			unsettled = append(unsettled, ctx.Err())
			break
		}
		if err := m.syncRepo(ctx, api, p, r, states[i].SetupBlob, recheck, steps); errors.Is(err, ErrSetupFailed) {
			failed = append(failed, err)
		} else if err != nil {
			unsettled = append(unsettled, err)
		}
	}
	if len(failed) > 0 {
		return fetched, errors.Join(failed...)
	}
	return fetched, errors.Join(unsettled...)
}

// finishRemovals runs the pending repository cleanups (removals, the project's) of r's directory before r is cloned:
// a cleanup still pending would remove the new checkout. The caller holds the project's lock. nil when none is pending
// or every one is done now.
func (m *Manager) finishRemovals(ctx context.Context, api flowdproto.API, r projects.Repo,
	removals []projects.RepoCleanup) error {
	dir, ok := layout.RepoDir(r.FullName)
	if !ok {
		return nil
	}
	for _, c := range removals {
		if d, ok := layout.RepoDir(c.Repo); !ok || d != dir {
			continue
		}
		if err := m.runRepoCleanup(ctx, api, c); err != nil {
			return err
		}
	}
	return nil
}

// syncRepo is syncProject's step for one repository whose checkout worked; blob is its script ("" none). steps is
// the sync's step owner (nil: none): setup_script once flowd reports its job running, so a recheck's job that only
// answers its kept result names none.
func (m *Manager) syncRepo(ctx context.Context, api flowdproto.API, p projects.Project, r *projects.Repo,
	blob string, recheck bool, steps *stepper) error {
	if blob == "" {
		if r.SetupHash != "" || r.SetupStatus != projects.SetupNone {
			m.setRepo(ctx, p.ID, r, "", r.SetupAttempt, projects.SetupNone)
		}
		return nil
	}
	same := blob == r.SetupHash
	switch {
	case same && r.SetupStatus == projects.SetupDone && !recheck:
		return nil
	case same && r.SetupStatus == projects.SetupFailed && !recheck:
		return fmt.Errorf("%w: %s of %s (attempt %d)", ErrSetupFailed, layout.SetupScript, r.FullName, r.SetupAttempt)
	}
	dir, ok := layout.RepoDir(r.FullName)
	if !ok || len(blob) < 12 {
		return fmt.Errorf("repo %s: no valid directory name or script blob %q", r.FullName, blob)
	}
	if !same && r.SetupHash != "" {
		r.SetupAttempt++ // flowd keeps results per job id: a content that ran before needs a new one
	}
	prev := r.SetupStatus
	if !same || prev == projects.SetupNone {
		m.setRepo(ctx, p.ID, r, blob, r.SetupAttempt, projects.SetupRunning)
	}
	limits := m.setupLimits()
	if recheck {
		_, limits = m.bringUpLimits()
	}
	spec := flowdproto.JobSpec{ID: layout.SetupJobID(p.Dir, dir, blob[:12], r.SetupAttempt), Kind: flowdproto.JobSetup,
		Repo: r.FullName, ProjectDir: p.Dir, DefaultBranch: r.DefaultBranch,
		Limits: limits, TimeoutSeconds: int(m.setupTimeout() / time.Second)}
	t0 := time.Now()
	jctx, cancel := context.WithTimeout(ctx, m.setupTimeout()+setupGrace)
	// A no-start reconnect (steps nil) holds the sandbox's lock for a script that really runs, up to its time limit:
	// counted busy and bringing for that stretch only, so the card says why Delete and Rebuild answer sandbox_busy and
	// Warm does not wait behind it. A kept result's answer stays uncounted (no flash at every read).
	var held *op
	ran := false
	st, err := m.waitJobRunning(jctx, api, spec, func() {
		ran = true
		if steps == nil {
			m.setBringing(true)
			held = m.beginOp()
		}
		steps.set(apitypes.SandboxStepSetupScript, r.FullName)
	})
	if held != nil {
		m.setBringing(false)
		held.end()
	}
	cancel()
	steps.set("", "")
	if err != nil {
		// Not the script's result: the repository runs on (or again) at the next look. ctx may be what ended the wait
		// (another project found flowd gone): a job not seen running then leaves the row, or a kept failed result
		// would be told to the owner a second time.
		if r.SetupStatus != projects.SetupRunning && (ran || ctx.Err() == nil) {
			m.setRepo(context.WithoutCancel(ctx), p.ID, r, blob, r.SetupAttempt, projects.SetupRunning)
		}
		m.Log.Warn("setup job not settled", "project", p.ID, "repo", r.FullName, "job", spec.ID, logging.Err(err))
		return fmt.Errorf("setup script of %s: %w", r.FullName, err)
	}
	status := projects.SetupDone
	switch {
	case st.TimedOut:
		status, err = projects.SetupFailed, fmt.Errorf("%w: %s of %s ran past its time limit of %s", ErrSetupFailed,
			layout.SetupScript, r.FullName, m.setupTimeout())
	case st.ExitCode != 0:
		status, err = projects.SetupFailed, fmt.Errorf("%w: %s of %s exited with status %d", ErrSetupFailed,
			layout.SetupScript, r.FullName, st.ExitCode)
	}
	if status != r.SetupStatus {
		m.setRepo(ctx, p.ID, r, blob, r.SetupAttempt, status)
	}
	if err != nil {
		m.Log.Warn("setup script failed: project blocked", "project", p.ID, "repo", r.FullName, "job", spec.ID,
			logging.Err(err))
		return err
	}
	if prev != projects.SetupDone || !same {
		m.Log.Info("setup script done", "project", p.ID, "repo", r.FullName, "job", spec.ID, "commit", st.Commit,
			"lines", st.Lines, "took", time.Since(t0))
	}
	return nil
}

// setRepo records a repository's setup state in its row and r, and tells ProjectChanged. A failed write is logged:
// the next look compares again.
func (m *Manager) setRepo(ctx context.Context, projectID string, r *projects.Repo, hash string, attempt int,
	status string) {
	if err := m.Projects.SetRepoSetup(ctx, r.ID, hash, attempt, status); err != nil {
		m.Log.Error("repo setup state", "project", projectID, "repo", r.FullName, logging.Err(err))
		return
	}
	prev := r.SetupStatus
	r.SetupHash, r.SetupAttempt, r.SetupStatus = hash, attempt, status
	m.projectChanged(projectID)
	if status == projects.SetupFailed && prev != projects.SetupFailed && m.SetupFailed != nil {
		m.SetupFailed(projectID, *r)
	}
}

// ProjectReady brings a project's checkouts and setup scripts up to date before a session's host starts (a fetch,
// so a script changed on the default branch runs now): one EnsureRepo per repository here rather than a blob in
// flowd's session answer, since the check must come before the host starts. A resume (the session's worktrees exist)
// within HostFreshFor of the start of the project's last clean fetch (a sync in which every repository fetched and
// every script ended done) over the same repositories, with every repository's setup still done or without a script, answers nil without asking
// flowd: a script pushed within the window runs at the first start or resume after it. A first start always syncs:
// flowd cuts its worktrees from a fresh fetch, so it must run that commit's scripts. It waits for the
// project's lock (a running job of the project, a bring-up taking it in) as long as ctx lasts, as Ensure waits for
// a bring-up; the work itself runs to its end without the caller. project_setup_failed while one of the project's
// scripts failed, sandbox_unavailable when one could not be settled. A session without worktrees does not ask it.
func (m *Manager) ProjectReady(ctx context.Context, api flowdproto.API, projectID string, resume bool) error {
	unlock, err := m.projectLock(ctx, projectID)
	if err != nil {
		return err
	}
	defer unlock()
	// Read under the lock: a delete holds it while the rows go.
	p, err := m.Projects.Get(ctx, projectID)
	if errors.Is(err, projects.ErrNotFound) {
		m.forgetFresh(projectID)
		return apitypes.Fail(apitypes.ErrorCodeNotFound, "the project was deleted")
	}
	if err != nil {
		return err
	}
	repos, err := m.Projects.Repos(ctx, projectID)
	if err != nil {
		return err
	}
	if resume && m.isFresh(projectID, repos) {
		return nil
	}
	gen := m.freshGeneration()
	wctx, cancel := context.WithTimeout(context.WithoutCancel(ctx),
		bringTimeout+time.Duration(len(repos))*(m.setupTimeout()+setupGrace))
	defer cancel()
	// The mark dates from the fetch's start, not the sync's end: a long setup script does not stretch the window.
	began := freshNow()
	recheck := m.needsRecheck(projectID)
	fetched, err := m.syncProject(wctx, api, p, recheck, namesScripts)
	m.markFresh(projectID, repos, gen, began, fetched && err == nil)
	if recheck && err != nil && !errors.Is(err, ErrSetupFailed) {
		m.markRecheck(projectID)
	}
	switch {
	case err == nil:
		return nil
	case errors.Is(err, ErrSetupFailed):
		return apitypes.Fail(apitypes.ErrorCodeProjectSetupFailed, err.Error())
	}
	return apitypes.Fail(apitypes.ErrorCodeSandboxUnavailable, err.Error())
}

// freshMark is a ProjectReady whose sync ended clean: when its fetch began (the window counts from the fetch, not
// from the scripts' end), and the repository rows (ids, sorted) it covered. recheck marks the opposite, a project its
// bring-up could not settle (markRecheck): never fresh.
type freshMark struct {
	at      time.Time
	repos   []string
	recheck bool
}

// freshNow is the clock of the fresh marks. A var for tests.
var freshNow = time.Now

func repoIDs(repos []projects.Repo) []string {
	ids := make([]string, len(repos))
	for i, r := range repos {
		ids[i] = r.ID
	}
	slices.Sort(ids)
	return ids
}

// isFresh reports whether ProjectReady may skip its sync: a mark younger than HostFreshFor over the same
// repositories, each of them done or without a script now (a failed, running or retried one syncs).
func (m *Manager) isFresh(projectID string, repos []projects.Repo) bool {
	if m.HostFreshFor <= 0 {
		return false
	}
	for _, r := range repos {
		if r.SetupStatus != projects.SetupDone && r.SetupStatus != projects.SetupNone {
			return false
		}
	}
	m.mu.Lock()
	mk, ok := m.fresh[projectID]
	m.mu.Unlock()
	return ok && !mk.recheck && freshNow().Sub(mk.at) < m.HostFreshFor && slices.Equal(mk.repos, repoIDs(repos))
}

// freshGeneration is the count of dropFresh calls: a sync that began before one leaves no mark.
func (m *Manager) freshGeneration() uint64 {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.freshGen
}

// markFresh records ProjectReady's sync of repos, begun at generation gen and time at (before its fetch): a mark
// dated at when it ended clean and no dropFresh came meanwhile, else none (an earlier mark goes too).
func (m *Manager) markFresh(projectID string, repos []projects.Repo, gen uint64, at time.Time, clean bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if !clean || gen != m.freshGen || m.HostFreshFor <= 0 {
		delete(m.fresh, projectID)
		return
	}
	if m.fresh == nil {
		m.fresh = map[string]freshMark{}
	}
	m.fresh[projectID] = freshMark{at: at, repos: repoIDs(repos)}
}

// markRecheck has the project's next ProjectReady ask for every setup job again, whatever the rows say. The next
// bring-up drops the mark (dropFresh), as it asks for every job itself.
func (m *Manager) markRecheck(projectID string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.fresh == nil {
		m.fresh = map[string]freshMark{}
	}
	m.fresh[projectID] = freshMark{recheck: true}
}

// needsRecheck reports markRecheck's mark.
func (m *Manager) needsRecheck(projectID string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.fresh[projectID].recheck
}

// forgetFresh drops a project's mark (deleted, its setup retried).
func (m *Manager) forgetFresh(projectID string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.fresh, projectID)
}

// dropFresh drops every project's mark and tells FreshDropped: the checkouts may be new or gone (a bring-up, a
// rebuild, a dropped connection).
func (m *Manager) dropFresh() {
	m.mu.Lock()
	m.fresh = nil
	m.freshGen++
	m.mu.Unlock()
	if m.FreshDropped != nil {
		m.FreshDropped()
	}
}

// RetrySetup gives every failed repository of the project a new attempt (a new job id) and starts them in the
// background; conflict when none failed.
func (m *Manager) RetrySetup(ctx context.Context, projectID string) error {
	unlock, err := m.projectLock(ctx, projectID)
	if err != nil {
		return err
	}
	if _, err := m.Projects.Get(ctx, projectID); err != nil {
		unlock()
		if errors.Is(err, projects.ErrNotFound) {
			return apitypes.Fail(apitypes.ErrorCodeNotFound, "the project was deleted")
		}
		return err
	}
	repos, err := m.Projects.Repos(ctx, projectID)
	if err != nil {
		unlock()
		return err
	}
	n := 0
	for i := range repos {
		r := &repos[i]
		if r.SetupStatus != projects.SetupFailed {
			continue
		}
		n++
		if err := m.Projects.SetRepoSetup(ctx, r.ID, r.SetupHash, r.SetupAttempt+1, projects.SetupNone); err != nil {
			unlock()
			return err
		}
	}
	if n > 0 && !m.needsRecheck(projectID) {
		// The retried rows read none until their job runs: a session's start must wait for it, not pass on a mark.
		m.forgetFresh(projectID)
	}
	unlock()
	if n == 0 {
		return apitypes.Fail(apitypes.ErrorCodeConflict, "no setup script of this project failed")
	}
	m.Log.Info("setup retried", "project", projectID, "repos", n)
	m.projectChanged(projectID)
	m.SetupProject(projectID)
	return nil
}

// waitJobRunning is RunJob telling running (nil: nobody) once, when flowd first reports the job running: a job that
// answers done at once (a kept result) never tells it. flowd away is waited out only while its instance is there: one
// stopped or gone brings no flowd back, and the answer is ErrUnavailable at once.
func (m *Manager) waitJobRunning(ctx context.Context, api flowdproto.API, spec flowdproto.JobSpec,
	running func()) (flowdproto.JobState, error) {
	began := time.Now()
	st, err := api.StartJob(ctx, spec)
	for {
		switch {
		case err == nil && st.Done:
			return st, nil
		case err == nil && !st.Running():
			return st, fmt.Errorf("%w: job %s (its unit was stopped)", errJobCutOff, spec.ID)
		case err != nil && !errors.Is(err, flowdproto.ErrUnavailable):
			return st, err
		case err != nil && m.instanceDown(ctx):
			return st, fmt.Errorf("waiting for job %s, its sandbox is stopped or gone: %w", spec.ID, err)
		}
		if err == nil && running != nil {
			running()
			running = nil
		}
		select {
		case <-ctx.Done():
			if err == nil {
				err = ctx.Err()
			}
			return st, fmt.Errorf("waiting for job %s: %w", spec.ID, err)
		case <-jobPollAfter(jobPollWait(err, time.Since(began))):
		}
		if err != nil {
			if perr := m.pushEnv(ctx, api); perr != nil {
				m.Log.Debug("environment push while waiting for a job", "job", spec.ID, logging.Err(perr))
			}
			st, err = api.StartJob(ctx, spec)
		} else {
			st, err = api.Job(ctx, spec.ID)
		}
	}
}

// instanceDown says whether the sandbox's instance is stopped or gone. A look that fails or takes too long proves
// nothing: false.
func (m *Manager) instanceDown(ctx context.Context) bool {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	st, err := m.Runtime.State(ctx, InstanceName)
	return errors.Is(err, sandbox.ErrNotFound) || err == nil && st.Status == sandbox.StatusStopped
}

// noteDialed keeps the flowd a bring-up greets, so the setup log is read during the bring-up (which holds the
// lock) and after one that failed.
func (m *Manager) noteDialed(c cachedAPI) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.dialed = c
}

// logAPI is a flowd for reading the setup log without the lock: the cached or last dialled one, else one dialled now
// at the instance's address with the sealed token (never made anew here: that is a bring-up's). nil when there is
// none to reach.
func (m *Manager) logAPI(ctx context.Context, sb Sandbox) flowdproto.API {
	m.mu.Lock()
	c := m.api
	if c.api == nil {
		c = m.dialed
	}
	m.mu.Unlock()
	if c.api != nil {
		return c.api
	}
	if len(sb.FlowdToken) == 0 {
		return nil
	}
	token, err := m.Sealer.Open(sb.FlowdToken)
	if err != nil {
		return nil
	}
	st, err := m.Runtime.State(ctx, sb.Instance)
	if err != nil || st.Status != sandbox.StatusRunning || st.IPv4 == "" {
		return nil
	}
	return m.Dialer.Dial(flowdproto.Endpoint{Sandbox: sb.Instance, Address: net.JoinHostPort(st.IPv4,
		strconv.Itoa(flowdproto.Port)), Token: string(token)})
}

// SetupLog is the setup log of every project's repositories in the sandbox after line after: each one's current job
// (its row's hash and attempt) in project order, then repository order, after a header line, numbered across them; a
// repository whose checkout failed shows its error as the header. Projects' jobs
// run at once: the ended ones come first, then the first one still running, the others not yet, as numbers after a
// part that grows would shift under a reader that asks for what came after its last line. One that ends out of order
// moves up and changes the run's name, so the reader reads the end again. A sandbox that is stopped, never made or being deleted has no
// log to read (sandbox_unavailable); one in setup whose flowd does not answer yet has no lines yet.
func (m *Manager) SetupLog(ctx context.Context, after int) (apitypes.SetupLog, error) {
	return m.setupLog(ctx, after, 0)
}

// SetupLogTail is the last tail lines of the setup log (at most a page): where a failed script's error and exit
// status are. The first line's number says whether earlier ones exist.
func (m *Manager) SetupLogTail(ctx context.Context, tail int) (apitypes.SetupLog, error) {
	return m.setupLog(ctx, 0, max(min(tail, setupLogPage), 1))
}

// setupLog is SetupLog; tail above 0 replaces after with the number tail lines before the end of the jobs' logs as
// their states count them now.
func (m *Manager) setupLog(ctx context.Context, after, tail int) (apitypes.SetupLog, error) {
	sb, err := m.Store.Get(ctx)
	if errors.Is(err, ErrNotFound) {
		return apitypes.SetupLog{}, apitypes.Fail(apitypes.ErrorCodeSandboxUnavailable, "the sandbox was never set up")
	}
	if err != nil {
		return apitypes.SetupLog{}, err
	}
	// Until the jobs are known the log reads as the run of none.
	out := apitypes.SetupLog{State: apitypes.SandboxState(sb.State), Lines: []apitypes.SetupLine{},
		Run: setupRun(nil)}
	switch sb.State {
	case StateSetup, StateWarm, StateFailed:
	default:
		return apitypes.SetupLog{}, apitypes.Fail(apitypes.ErrorCodeSandboxUnavailable,
			"the sandbox is "+sb.State+": start it to read its setup log")
	}
	unreachable := func(err error) (apitypes.SetupLog, error) {
		if sb.State == StateSetup {
			// flowd not up yet, or restarting: nothing to show, and no run, so a reader holding lines keeps them
			// rather than taking this for a new run's empty log.
			return apitypes.SetupLog{State: out.State, Lines: []apitypes.SetupLine{}}, nil
		}
		return apitypes.SetupLog{}, apitypes.Fail(apitypes.ErrorCodeSandboxUnavailable, err.Error())
	}
	api := m.logAPI(ctx, sb)
	if api == nil {
		return unreachable(errors.New("the sandbox's flowd is not reachable"))
	}
	ps, err := m.Projects.List(ctx)
	if err != nil {
		return apitypes.SetupLog{}, err
	}
	type job struct {
		header, id string
		st         flowdproto.JobState
	}
	var jobs []job
	for _, p := range ps {
		repos, err := m.Projects.Repos(ctx, p.ID)
		if err != nil {
			return apitypes.SetupLog{}, err
		}
		for _, r := range repos {
			dir, ok := layout.RepoDir(r.FullName)
			if !ok {
				continue
			}
			if r.SetupHash == "" {
				if r.SetupStatus == projects.SetupFailed {
					why := m.repoErr(r.ID)
					if why == "" {
						why = "checkout failed"
					}
					jobs = append(jobs, job{header: setupHeader(p.Name, r.FullName, why)})
				}
				continue
			}
			if len(r.SetupHash) < 12 {
				continue
			}
			id := layout.SetupJobID(p.Dir, dir, r.SetupHash[:12], r.SetupAttempt)
			st, err := api.Job(ctx, id)
			if errors.Is(err, flowdproto.ErrNotFound) {
				continue
			}
			if err != nil {
				return unreachable(err)
			}
			jobs = append(jobs, job{header: setupHeader(p.Name, r.FullName, layout.SetupScript), id: id, st: st})
		}
	}
	running := func(j job) bool { return j.id != "" && j.st.Running() }
	slices.SortStableFunc(jobs, func(a, b job) int {
		switch ra, rb := running(a), running(b); {
		case ra == rb:
			return 0
		case rb:
			return -1
		}
		return 1
	})
	parts := make([]string, len(jobs))
	for i, j := range jobs {
		parts[i] = j.id
		if j.id == "" {
			parts[i] = j.header // a failed checkout: its error names it
		}
	}
	out.Run = setupRun(parts)
	if i := slices.IndexFunc(jobs, running); i >= 0 {
		jobs = jobs[:i+1]
	}
	if tail > 0 {
		end := 0
		for _, j := range jobs {
			end += 1 + j.st.Lines // its header, then its lines
		}
		after = max(end-tail, 0)
	}
	n := 0 // the last number given out
	for _, j := range jobs {
		id, st := j.id, j.st
		header := n + 1
		if header > after {
			out.Lines = append(out.Lines, apitypes.SetupLine{N: header, Text: j.header, Header: true})
		}
		total := st.Lines
		for from := max(after-header, 0); id != "" && (from < total || st.Running()); {
			lines, err := api.JobLog(ctx, id, from)
			if err != nil {
				return unreachable(err)
			}
			for _, l := range lines {
				out.Lines = append(out.Lines, apitypes.SetupLine{N: header + l.N, Text: l.Text})
				from, total = l.N, max(total, l.N)
			}
			if len(lines) < flowdproto.JobLogPage || len(out.Lines) >= setupLogPage {
				break
			}
		}
		n = header + total
		if len(out.Lines) >= setupLogPage {
			out.Lines = out.Lines[:setupLogPage]
			break
		}
	}
	return out, nil
}

// setupRun names the runs a setup log is read from: its parts in order (a job id carries the script's hash and the
// attempt, so a retry or a changed script is a new one). A reader holding lines of another run re-reads the end: a
// new run numbers its lines from where the old one's were. A rebuild runs the same job ids again: the name stays
// (flowd reports no start of a job's run to tell them apart).
func setupRun(parts []string) string {
	h := sha256.New()
	for _, p := range parts {
		h.Write([]byte(p))
		h.Write([]byte{0})
	}
	return hex.EncodeToString(h.Sum(nil))[:16]
}

// GetSetupLog implements httpapi.Sandboxes.
func (a *API) GetSetupLog(w http.ResponseWriter, r *http.Request) {
	after := 0
	if v := r.URL.Query().Get("after"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 0 {
			httpapi.WriteError(w, apitypes.Invalid("after"))
			return
		}
		after = n
	}
	tail := 0
	if v := r.URL.Query().Get("tail"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 || r.URL.Query().Has("after") {
			httpapi.WriteError(w, apitypes.Invalid("tail"))
			return
		}
		tail = n
	}
	var log apitypes.SetupLog
	var err error
	if tail > 0 {
		log, err = a.Manager.SetupLogTail(r.Context(), tail)
	} else {
		log, err = a.Manager.SetupLog(r.Context(), after)
	}
	if err != nil {
		httpapi.WriteError(w, err)
		return
	}
	// A token reader is not the owner: a setup script's output may print a secret.
	if httpapi.ViaToken(r.Context()) {
		for i := range log.Lines {
			log.Lines[i].Text = redact.String(log.Lines[i].Text)
		}
	}
	httpapi.WriteJSON(w, http.StatusOK, log)
}
