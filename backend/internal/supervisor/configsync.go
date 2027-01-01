package supervisor

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/trick77/flow/internal/flowdproto"
	"github.com/trick77/flow/internal/layout"
)

// Config sync: the owner's agent config repository, cloned into layout.AgentConfig or fast-forwarded there by a job
// unit (flowdproto.JobConfigSync), every git command as the agent user (the checkout is the agent's, so git's
// safe.directory never refuses it; GitHub's token comes from the credential helper in /etc/gitconfig). A sync never
// discards anything of the owner's: a checkout with local commits or changes is left as it is (exit 2); a clean
// checkout of another repository (the previous config repository) is replaced by a clone. Then Claude Code's user
// memory (layout.ClaudeMemory) imports the repository's layout.AgentConfigEntry through memoryLink, unless the owner
// keeps a file of their own there (one without memoryMarker as its first line), and Claude Code's user skills
// (layout.ClaudeSkills) become a link at the repository's layout.AgentConfigSkills directory (linkSkills), unless
// the owner keeps a directory or link of their own there. A sync with no repository only removes the sync's memory
// file and skills link (unlink).

// syncFailed is a config sync's exit status besides 0, flowdproto.ConfigSyncRefused and git's own: a memory or skills
// link could not be written, or git said 2 (which means refused here).
const syncFailed = 1

// memoryMarker is the first line of a memory file the config sync wrote: only such a file is rewritten or removed.
const memoryMarker = "<!-- Written by Flow's config sync: imports the config repository. " +
	"Remove this line to keep your own file. -->"

// memoryLink is the memory file the config sync writes.
func memoryLink() string {
	return memoryMarker + "\n@" + path.Join(layout.AgentConfig, layout.AgentConfigEntry) + "\n"
}

// startConfigSync starts a config sync of j.Repo (owner/name) as job j.ID (layout.ConfigSyncJobID); an empty Repo
// unlinks the memory and skills link instead (no config repository any more). A sync that ended or runs is reported
// as it is. Starting one prunes the results and logs of earlier syncs.
func (s *Supervisor) startConfigSync(ctx context.Context, j flowdproto.JobSpec) (flowdproto.JobState, error) {
	seq, ok := strings.CutPrefix(j.ID, layout.ConfigSyncJobPrefix)
	repoOK := j.Repo == ""
	if !repoOK {
		_, repoOK = repoDir(j.Repo)
	}
	if !ok || !layout.ValidName(seq) || !repoOK || !validLimits(j) {
		return flowdproto.JobState{}, invalid("job %q of repo %q", j.ID, j.Repo)
	}
	// One sync starts at a time: the pruning of one must not race another's start.
	defer s.lock(layout.ConfigSyncJobPrefix)()
	return s.startJobUnit(ctx, j, func() (jobArgv, []any, error) {
		if err := s.pruneConfigSyncs(ctx, j.ID); err != nil {
			return nil, nil, err
		}
		var repoArgs []string
		if j.Repo != "" {
			repoArgs = []string{"--repo", j.Repo, "--clone-url", s.o.CloneBase + j.Repo + ".git"}
		}
		argv := func(envFile string, timeout time.Duration) []string {
			argv := append([]string{s.o.Exe, "job", "--kind", string(flowdproto.JobConfigSync), "--id", j.ID},
				repoArgs...)
			return append(argv, "--dir", s.p(layout.AgentConfig), "--memory", s.p(layout.ClaudeMemory),
				"--skills", s.p(layout.ClaudeSkills), "--home", s.p(layout.HomeVolume),
				"--log", s.p(layout.JobLog(j.ID)), "--result", s.p(layout.JobResult(j.ID)), "--env-file", envFile,
				"--timeout", timeout.String())
		}
		return argv, nil, nil
	})
}

// pruneConfigSyncs removes the result and log of every config sync but keep whose unit no longer runs: one that
// ended (its result) or was cut off (a log, no result). Only regular files count; Remove never follows a link, and
// layout.JobDir is root's.
func (s *Supervisor) pruneConfigSyncs(ctx context.Context, keep string) error {
	entries, err := os.ReadDir(s.p(layout.JobDir))
	if err != nil {
		return err
	}
	var ids []string
	for _, e := range entries {
		id, ok := strings.CutSuffix(e.Name(), ".json")
		if !ok {
			id, ok = strings.CutSuffix(e.Name(), ".log")
		}
		if !ok || id == keep || !strings.HasPrefix(id, layout.ConfigSyncJobPrefix) || !validJobID(id) ||
			!e.Type().IsRegular() || slices.Contains(ids, id) {
			continue
		}
		ids = append(ids, id)
	}
	for _, id := range ids {
		unit, err := s.o.Units.State(ctx, layout.JobUnit(id))
		if err != nil {
			return err
		}
		if unit.Running() {
			continue
		}
		for _, p := range []string{layout.JobLog(id), layout.JobResult(id)} {
			if err := os.Remove(s.p(p)); err != nil && !errors.Is(err, os.ErrNotExist) {
				return err
			}
		}
		s.o.Log.Info("config sync pruned", "job", id)
	}
	return nil
}

// runConfigSync is `flowd job --kind config_sync`.
func runConfigSync(ctx context.Context, a jobArgs, log *slog.Logger) error {
	first := fmt.Sprintf("[flow] config sync of %s into %s, as %s, time limit %s", a.repo, a.dir, layout.AgentUser,
		a.timeout)
	if a.repo == "" {
		first = fmt.Sprintf("[flow] config sync without a config repository: unlinking %s and %s, %s left as it is",
			a.memory, a.skills, a.dir)
	}
	r := jobResult{ID: a.id, Kind: flowdproto.JobConfigSync, Repo: a.repo}
	var outcome string
	return runLogged(ctx, a, log, first, r,
		func(ctx context.Context, w *jobLog, r *jobResult) (int, bool, error) {
			c := &configSync{a: a, w: w, deadline: time.Now().Add(a.timeout)}
			e := c.run(ctx, r)
			outcome = c.outcome
			return e.code, e.timedOut, e.err
		},
		func(w *jobLog, code int, timedOut bool, err error) int {
			switch {
			case err != nil:
				w.note("[flow] config sync could not run: " + err.Error())
				code = -1
			case timedOut:
				w.note(fmt.Sprintf("[flow] config sync ran past its time limit of %s and was ended", a.timeout))
			case code == 0:
				w.note(outcome)
			default:
				w.note(fmt.Sprintf("[flow] config sync failed with status %d", code))
			}
			return code
		})
}

// step is how a part of the sync ended.
type step struct {
	code     int
	timedOut bool
	err      error
}

func (e step) failed() bool { return e.code != 0 || e.timedOut || e.err != nil }

// gitFailure is a failed git command's end as the sync's: git's 2 would read as refused, so it becomes 1.
func (e step) gitFailure() step {
	if e.code == flowdproto.ConfigSyncRefused {
		e.code = syncFailed
	}
	return e
}

// configSync is one sync's run.
type configSync struct {
	a        jobArgs
	w        *jobLog
	deadline time.Time
	// outcome is the closing line of a sync that succeeded.
	outcome string
}

// configSyncLock is the file in layout.JobDir a running sync holds a lock on, to its process's end.
const configSyncLock = layout.ConfigSyncJobPrefix + "running.lock"

// alone waits, within the sync's time limit, until no other sync runs; release lets the next one run. Flow starts
// one at a time, but a Flow or flowd restarted during a sync loses track of its unit, which runs on.
func (c *configSync) alone(ctx context.Context) (release func(), e step) {
	// JobDir is root's: no link planted there, and the lock goes with the process however it ends.
	f, err := os.OpenFile(filepath.Join(filepath.Dir(c.a.log), configSyncLock), //nolint:gosec // flowd's path
		os.O_RDWR|os.O_CREATE|syscall.O_NOFOLLOW, 0o600)
	if err != nil {
		return nil, step{err: err}
	}
	for waited := false; ; waited = true {
		err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
		if err == nil {
			return func() { _ = f.Close() }, step{}
		}
		if !errors.Is(err, syscall.EWOULDBLOCK) && !errors.Is(err, syscall.EINTR) {
			_ = f.Close()
			return nil, step{err: err}
		}
		if !waited {
			c.w.note("[flow] waiting for the config sync still running")
		}
		if time.Until(c.deadline) <= 0 {
			_ = f.Close()
			return nil, step{timedOut: true}
		}
		select {
		case <-ctx.Done():
			_ = f.Close()
			return nil, step{err: ctx.Err()}
		case <-time.After(100 * time.Millisecond):
		}
	}
}

func (c *configSync) run(ctx context.Context, r *jobResult) step {
	release, e := c.alone(ctx)
	if e.failed() {
		return e
	}
	defer release()
	if c.a.repo == "" {
		return c.unlink()
	}
	if e := c.checkout(ctx); e.failed() {
		return e
	}
	head, e := c.out(ctx, "rev-parse", "HEAD")
	if e.failed() {
		return e.gitFailure()
	}
	files, e := c.out(ctx, "ls-files", "-z")
	if e.failed() {
		return e.gitFailure()
	}
	r.Commit, r.Files = head, strings.Count(files, "\x00")
	link, err := linkMemory(c.a.dir, c.a.home, c.a.memory)
	if err != nil {
		c.w.note(fmt.Sprintf("[flow] Claude Code's memory %s could not be written: %v", c.a.memory, err))
		return step{code: syncFailed}
	}
	c.noteOwn(link)
	switch link {
	case memoryRemoved:
		link += " (the repository has no " + layout.AgentConfigEntry + ")"
	case memoryAbsent:
		link = "not written (the repository has no " + layout.AgentConfigEntry + ")"
	}
	skills, err := linkSkills(c.a.dir, c.a.home, c.a.skills, true)
	if err != nil {
		c.w.note(fmt.Sprintf("[flow] Claude Code's skills %s could not be linked: %v", c.a.skills, err))
		return step{code: syncFailed}
	}
	c.noteSkillsOwn(skills)
	reason := "the repository has no " + layout.AgentConfigSkills
	source := filepath.Join(c.a.dir, layout.AgentConfigSkills)
	if fi, err := os.Lstat(source); err == nil && !fi.IsDir() {
		reason = "the repository's " + layout.AgentConfigSkills + " is not a directory"
		c.w.note(fmt.Sprintf("[flow] %s is not a directory (a link is not followed): no skills linked", source))
	}
	switch skills {
	case skillsRemoved:
		skills += " (" + reason + ")"
	case skillsAbsent:
		skills = "not written (" + reason + ")"
	}
	c.outcome = fmt.Sprintf("[flow] synced %.12s, %d files; memory link %s; skills link %s", head, r.Files, link,
		skills)
	return step{}
}

// unlink is a sync without a config repository: no git, the checkout left as it is, only a memory file and a skills
// link the sync wrote removed.
func (c *configSync) unlink() step {
	link, err := linkMemory("", c.a.home, c.a.memory)
	if err != nil {
		c.w.note(fmt.Sprintf("[flow] Claude Code's memory %s could not be removed: %v", c.a.memory, err))
		return step{code: syncFailed}
	}
	c.noteOwn(link)
	if link == memoryAbsent {
		link = "none there"
	}
	skills, err := linkSkills(c.a.dir, c.a.home, c.a.skills, false)
	if err != nil {
		c.w.note(fmt.Sprintf("[flow] Claude Code's skills %s could not be removed: %v", c.a.skills, err))
		return step{code: syncFailed}
	}
	c.noteSkillsOwn(skills)
	if skills == skillsAbsent {
		skills = "none there"
	}
	c.outcome = "[flow] unlinked: memory link " + link + "; skills link " + skills
	return step{}
}

// noteOwn logs that the memory file is the owner's and was left alone.
func (c *configSync) noteOwn(link string) {
	if link == memoryOwn {
		c.w.note(fmt.Sprintf("[flow] %s does not start with Flow's line: the owner's own file, left as it is",
			c.a.memory))
	}
}

// noteSkillsOwn logs that the skills directory or link is the owner's and was left alone.
func (c *configSync) noteSkillsOwn(link string) {
	if link == skillsOwn {
		c.w.note(fmt.Sprintf("[flow] %s is not Flow's link: the owner's own, left as it is", c.a.skills))
	}
}

// checkout clones the repository into the empty directory, fast-forwards the checkout there, or replaces a clean
// checkout of another repository (the previous config repository) with a clone.
func (c *configSync) checkout(ctx context.Context) step {
	dir := c.a.dir
	if err := c.dropAside(); err != nil {
		return step{err: err}
	}
	if _, err := os.Lstat(filepath.Join(dir, ".git")); errors.Is(err, os.ErrNotExist) {
		entries, err := os.ReadDir(dir)
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return step{err: err}
		}
		if len(entries) > 0 {
			c.w.note(fmt.Sprintf("[flow] %s holds files but no git checkout: left as it is, nothing cloned", dir))
			return step{code: flowdproto.ConfigSyncRefused}
		}
		return c.clone(ctx, nil)
	} else if err != nil {
		return step{err: err}
	}
	url, e := c.out(ctx, "config", "--get", "remote.origin.url")
	if e.timedOut || e.err != nil {
		return e
	}
	if e.code != 0 || url != c.a.cloneURL {
		return c.replace(ctx, url)
	}
	changes, e := c.out(ctx, "status", "--porcelain")
	if e.failed() {
		return e.gitFailure()
	}
	if changes != "" {
		c.w.note(fmt.Sprintf("[flow] %s has local changes: not fast-forwarded, left as it is", dir))
		for l := range strings.SplitSeq(changes, "\n") {
			c.w.line([]byte(l))
		}
		return step{code: flowdproto.ConfigSyncRefused}
	}
	pulled := c.git(ctx, dir, "pull", "--ff-only", "--quiet")
	if pulled.timedOut || pulled.err != nil {
		return pulled
	}
	// A pull that succeeds leaves commits of the checkout's own in place; one that fails may have failed for them.
	head, e := c.out(ctx, "rev-parse", "HEAD")
	if e.failed() {
		return e.gitFailure()
	}
	upstream, e := c.out(ctx, "rev-parse", "--verify", "--quiet", "@{upstream}")
	if e.timedOut || e.err != nil {
		return e
	}
	if e.code != 0 {
		c.w.note(fmt.Sprintf("[flow] %s has no upstream branch: not fast-forwarded, left as it is", dir))
		return step{code: flowdproto.ConfigSyncRefused}
	}
	if pulled.code == 0 {
		if head != upstream {
			c.w.note(fmt.Sprintf("[flow] %s has local commits: not fast-forwarded, left as it is", dir))
			return step{code: flowdproto.ConfigSyncRefused}
		}
		return step{}
	}
	if _, e := c.out(ctx, "merge-base", "--is-ancestor", "HEAD", "@{upstream}"); e.code == 1 {
		c.w.note(fmt.Sprintf("[flow] %s has local commits: not fast-forwarded, left as it is", dir))
		return step{code: flowdproto.ConfigSyncRefused}
	}
	return pulled.gitFailure()
}

// replace swaps the checkout of another repository (url) for a clone of the config repository, but only a checkout
// that holds nothing of its own: no local changes, no commits missing from its upstream. Anything else is left as
// it is (refused). It stays in use until the clone is complete, and is looked at again then: cloning takes time.
func (c *configSync) replace(ctx context.Context, url string) step {
	if e := c.nothingOwn(ctx, url); e.failed() {
		return e
	}
	c.w.note(fmt.Sprintf("[flow] %s is a clean checkout of %q: to be replaced by a clone of %s", c.a.dir, url,
		c.a.cloneURL))
	return c.clone(ctx, func() step { return c.nothingOwn(ctx, url) })
}

// nothingOwn refuses a checkout of another repository (url) that holds something of its own.
func (c *configSync) nothingOwn(ctx context.Context, url string) step {
	dir := c.a.dir
	refuse := func(why string) step {
		c.w.note(fmt.Sprintf("[flow] %s is a checkout of %q, not of %s, and %s: left as it is", dir, url,
			c.a.cloneURL, why))
		return step{code: flowdproto.ConfigSyncRefused}
	}
	changes, e := c.out(ctx, "status", "--porcelain")
	if e.timedOut || e.err != nil {
		return e
	}
	if e.code != 0 {
		return refuse("git cannot read it")
	}
	if changes != "" {
		return refuse("has local changes")
	}
	if _, e := c.out(ctx, "rev-parse", "--verify", "--quiet", "@{upstream}"); e.timedOut || e.err != nil {
		return e
	} else if e.code != 0 {
		return refuse("has no upstream branch")
	}
	if _, e := c.out(ctx, "merge-base", "--is-ancestor", "HEAD", "@{upstream}"); e.timedOut || e.err != nil {
		return e
	} else if e.code != 0 {
		return refuse("has local commits")
	}
	return step{}
}

// aside are the names beside the checkout (name) that are the sync's own: the clone being made and the checkout it
// replaces. Hidden and named for the sync, so no copy the owner keeps beside the checkout is taken for one.
func aside(name string) (clone, old string) {
	return "." + name + ".sync-clone", "." + name + ".sync-old"
}

// dropAside removes what a sync that was cut off left at the names of aside.
func (c *configSync) dropAside() error {
	clone, old := aside(filepath.Base(c.a.dir))
	return errors.Join(removeTreeNoFollow(c.a.home, clone), removeTreeNoFollow(c.a.home, old))
}

// clone clones the repository beside the checkout directory and moves it in once complete: a sync cut off on the way
// (the sandbox stopped, the time limit) leaves no half-made checkout, which every later one would take for the
// owner's changes. The directory it moves to is empty or missing, or, with mayGo set, a checkout that goes if mayGo
// does not fail once the clone is there. The home volume's root is not the agent's, so flowd (root) makes the
// directory, renames and removes; git fills it as the agent user.
func (c *configSync) clone(ctx context.Context, mayGo func() step) step {
	home, name := c.a.home, filepath.Base(c.a.dir)
	if filepath.Dir(c.a.dir) != filepath.Clean(home) {
		return step{err: fmt.Errorf("%s lies not in %s", c.a.dir, home)}
	}
	clone, old := aside(name)
	if err := mkdirNoFollow(home, clone, 0o755, 0o755, func(f *os.File) error {
		if !asRoot() {
			return nil
		}
		return f.Chown(layout.AgentUID, layout.AgentGID)
	}); err != nil {
		return step{err: err}
	}
	if e := c.git(ctx, "", "clone", "--quiet", c.a.cloneURL, filepath.Join(home, clone)); e.failed() {
		return e.gitFailure()
	}
	root, err := os.OpenRoot(home)
	if err != nil {
		return step{err: err}
	}
	defer func() { _ = root.Close() }()
	if mayGo != nil {
		if e := mayGo(); e.failed() {
			return e
		}
		if err := root.Rename(name, old); err != nil {
			return step{err: err}
		}
	} else if err := root.Remove(name); err != nil && !errors.Is(err, os.ErrNotExist) {
		return step{err: err} // no longer empty: a directory with something in it is never removed
	}
	if err := root.Rename(clone, name); err != nil {
		if mayGo != nil {
			err = errors.Join(err, root.Rename(old, name))
		}
		return step{err: err}
	}
	if err := c.dropAside(); err != nil {
		c.w.note(fmt.Sprintf("[flow] the replaced checkout could not be removed, the next sync tries again: %v", err))
	}
	return step{}
}

// gitCmd is a git command for the agent user, with the job's environment.
func (c *configSync) gitCmd(ctx context.Context, dir string, args ...string) *exec.Cmd {
	if dir != "" {
		args = append([]string{"-C", dir}, args...)
	}
	cmd := exec.CommandContext(ctx, "git", args...) //nolint:gosec // fixed git commands of the config sync
	cmd.Env = append(jobEnv(os.Environ()), "GIT_TERMINAL_PROMPT=0")
	return cmd
}

// git runs a git command with its output into the log, within the sync's time limit.
func (c *configSync) git(ctx context.Context, dir string, args ...string) step {
	left := time.Until(c.deadline)
	if left <= 0 {
		return step{timedOut: true}
	}
	// exec ends the command at ctx's end or the time limit itself.
	code, timedOut, err := c.w.exec(ctx, c.gitCmd(context.Background(), dir, args...), left)
	return step{code: code, timedOut: timedOut, err: err}
}

// out runs a short git command in the checkout and returns its output, trimmed; a failure's message goes into the
// log. Its exit status is in the step (code), not an error.
func (c *configSync) out(ctx context.Context, args ...string) (string, step) {
	if time.Until(c.deadline) <= 0 {
		return "", step{timedOut: true}
	}
	dctx, cancel := context.WithDeadline(ctx, c.deadline)
	defer cancel()
	cmd := c.gitCmd(dctx, c.a.dir, args...)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	asAgent(cmd)
	out, err := cmd.Output()
	var ee *exec.ExitError
	switch {
	case ctx.Err() != nil:
		return "", step{err: ctx.Err()}
	case dctx.Err() != nil:
		return "", step{timedOut: true}
	case errors.As(err, &ee):
		c.w.copy(&stderr)
		if ws, ok := ee.Sys().(syscall.WaitStatus); ok && ws.Signaled() {
			return "", step{code: 128 + int(ws.Signal())} // a unit stop: the runner tells it from a failure
		}
		return strings.TrimSpace(string(out)), step{code: ee.ExitCode()}
	case err != nil:
		return "", step{err: err}
	}
	return strings.TrimSpace(string(out)), step{}
}

// What linkMemory did.
const (
	memoryWritten = "written"
	memoryCurrent = "up to date"
	memoryOwn     = "kept (the owner's own file)"
	memoryRemoved = "removed"
	memoryAbsent  = "absent" // no entry, no memory file of the sync's
)

// What linkSkills did.
const (
	skillsWritten = "written"
	skillsCurrent = "up to date"
	skillsOwn     = "kept (the owner's own directory or link)"
	skillsRemoved = "removed"
	skillsAbsent  = "absent" // no entry, no link of the sync's
)

// linkMemory points Claude Code's user memory at the checkout's layout.AgentConfigEntry (memoryLink) when the
// checkout dir has one as a regular file, and removes a memory file it wrote when it has none (or dir is "": no
// config repository); a memory file without memoryMarker as its first line (or not a regular file) is never touched.
// The memory's parent is anchored below home (no link followed there); the file is acted on through it by its last
// name only: the agent's, 0600, written atomically (a new file renamed over the name, never through a link at it).
func linkMemory(dir, home, memory string) (string, error) {
	entry := false
	if dir != "" {
		fi, err := os.Lstat(filepath.Join(dir, layout.AgentConfigEntry))
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return "", err
		}
		entry = err == nil && fi.Mode().IsRegular()
	}
	root, name, ok, err := anchorBelow(home, memory)
	switch {
	case !ok:
		return "", fmt.Errorf("%s lies not below %s", memory, home)
	case !entry && (errors.Is(err, fs.ErrNotExist) || errors.Is(err, errPlantedPath)):
		// Only a removal is due: a planted directory holds no memory file of the sync's.
		return memoryAbsent, nil
	case err != nil:
		return "", err
	}
	defer func() { _ = root.Close() }()
	content, exists, err := readMemory(root, name)
	if err != nil {
		return "", err
	}
	marked := exists && strings.HasPrefix(content, memoryMarker+"\n")
	switch {
	case exists && !marked:
		return memoryOwn, nil
	case !entry && marked:
		if err := root.Remove(name); err != nil && !errors.Is(err, os.ErrNotExist) {
			return "", err
		}
		return memoryRemoved, nil
	case !entry:
		return memoryAbsent, nil
	case content == memoryLink():
		return memoryCurrent, nil
	}
	uid, gid := agentOwner(asRoot())
	if err := writeInRoot(root, name, memoryLink(), 0o600, uid, gid); err != nil {
		return "", err
	}
	return memoryWritten, nil
}

// linkSkills points Claude Code's user skills at the checkout's layout.AgentConfigSkills directory while the config
// repository has one as a directory (repo), and removes a link it wrote when it has none (or repo is false: no config
// repository any more). A symlink carries no marker line like a memory file's, so Flow's link is the one whose target
// is exactly the checkout's directory: a directory at skills or a link elsewhere there is the owner's own and never
// touched. dir is passed even when unlinking because it is needed to recognise Flow's link then, and the checkout
// may still lie there after the repository was removed from the profile. The link's parent is anchored below home (no
// link followed there) and the link is created at its name in one step: symlink(2) is atomic and fails when an entry
// appeared there meanwhile, so nothing is ever replaced. The link stays owned by whoever runs the job: a root-run
// chown by name in a directory the agent owns is redirected by swapping the name, and a root-owned link in the
// agent's own 0700 directory is followed all the same and the agent can still remove it.
func linkSkills(dir, home, skills string, repo bool) (string, error) {
	source := filepath.Join(dir, layout.AgentConfigSkills)
	want := false
	if repo {
		fi, err := os.Lstat(source)
		switch {
		case err == nil:
			// A real directory only: a committed symlink is not followed, it may point outside the checkout.
			want = fi.IsDir()
		case !errors.Is(err, os.ErrNotExist):
			return "", err
		}
	}
	root, name, ok, err := anchorBelow(home, skills)
	switch {
	case !ok:
		return "", fmt.Errorf("%s lies not below %s", skills, home)
	case !want && (errors.Is(err, fs.ErrNotExist) || errors.Is(err, errPlantedPath)):
		// Only a removal is due: a planted directory holds no link of the sync's.
		return skillsAbsent, nil
	case err != nil:
		return "", err
	}
	defer func() { _ = root.Close() }()
	fi, err := root.Lstat(name)
	exists := err == nil
	switch {
	case exists:
	case errors.Is(err, os.ErrNotExist):
	default:
		return "", err
	}
	if exists {
		if fi.Mode()&fs.ModeSymlink == 0 {
			return skillsOwn, nil
		}
		target, err := root.Readlink(name)
		if err != nil {
			return "", err
		}
		if target != source {
			return skillsOwn, nil
		}
		if want {
			return skillsCurrent, nil
		}
		// Also the dangling link left once the repository drops its skills directory.
		if err := root.Remove(name); err != nil && !errors.Is(err, os.ErrNotExist) {
			return "", err
		}
		return skillsRemoved, nil
	}
	if !want {
		return skillsAbsent, nil
	}
	// One step at the name (see the doc comment: atomic, nothing replaced, no chown). One config sync runs at a
	// time, so an entry that appeared at the name between the Lstat and the Symlink is not the sync's: the owner's
	// own, left as it is (the next sync reads it properly).
	err = root.Symlink(source, name)
	if errors.Is(err, fs.ErrExist) {
		return skillsOwn, nil
	}
	if err != nil {
		return "", err
	}
	return skillsWritten, nil
}

// readMemory reads the start of the memory file name in its anchored parent dir (enough to know whether the config
// sync wrote it), never through a link and never blocking on a FIFO; anything but a regular file (a link, a socket)
// exists with no content.
func readMemory(dir *os.Root, name string) (content string, exists bool, err error) {
	f, err := openLeafNoFollow(dir, name, os.O_RDONLY|syscall.O_NONBLOCK)
	switch {
	case errors.Is(err, os.ErrNotExist):
		return "", false, nil
	case errors.Is(err, syscall.ELOOP), errors.Is(err, syscall.ENXIO), errors.Is(err, syscall.EOPNOTSUPP):
		return "", true, nil
	case err != nil:
		return "", false, err
	}
	defer func() { _ = f.Close() }()
	fi, err := f.Stat()
	if err != nil {
		return "", false, err
	}
	if !fi.Mode().IsRegular() {
		return "", true, nil
	}
	b, err := io.ReadAll(io.LimitReader(f, 64<<10))
	return string(b), true, err
}
