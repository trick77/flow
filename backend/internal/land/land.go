// Package land is "flowd land <pr>": it merges a pull request from its session's worktree. Sessions of one project
// that change the same files land one after another, so the gate of one is not made worthless by the merge of
// another while it runs. A pull request that shares nothing with what came since merges at once.
package land

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/trick77/flow/internal/course"
	"github.com/trick77/flow/internal/turnfacts"
)

const usage = `usage: flowd land <pull request number> [--rebase|--squash|--merge]

Run it in the worktree that has the pull request's branch checked out. Rebases, pushes (the pre-push gate) and merges
the pull request; waits first while another session lands changes to the same files. No gate runs when the base branch
took nothing this branch touches.`

const (
	// maxGates bounds the pushes of one landing: only a merge past the queue (by hand, from another machine) makes a
	// second one necessary.
	maxGates = 3
	// poll is how often a waiting landing looks at the queue.
	poll = time.Second
	// mergeTries, mergeWait: GitHub works out for some seconds after a push whether a pull request can be merged, and
	// refuses until then.
	mergeTries = 5
	mergeWait  = 3 * time.Second
	// lastLook bounds the question whether the merge of a landing told to stop went through: whoever stops it waits.
	lastLook = 5 * time.Second
	// netTries, netWait: a fetch fails when another session's moves the same ref of the shared clone meanwhile.
	netTries = 4
	netWait  = time.Second
	// killWait: a git or gh told to stop gets this long, killPoll is how often a stopped push is looked at meanwhile.
	killWait = 10 * time.Second
	killPoll = 50 * time.Millisecond
	// netTimeout: a git or gh that takes longer hangs.
	netTimeout = 2 * time.Minute
	// gateTimeout: a gate takes minutes, under load too; one that takes longer hangs.
	gateTimeout = 30 * time.Minute
	// staleAfter: a landing that has had its turn for longer than its gate may take is told to those behind it.
	staleAfter = 45 * time.Minute
)

// pull is a pull request as GitHub has it.
type pull struct {
	Number int    `json:"number"`
	State  string `json:"state"`
	Draft  bool   `json:"isDraft"`
	Fork   bool   `json:"isCrossRepository"`
	Branch string `json:"headRefName"`
	Head   string `json:"headRefOid"`
	Base   string `json:"baseRefName"`
	// local is the branch this worktree has it on: Branch, or its new name when it was renamed after the push.
	local string
}

// hub is GitHub.
type hub interface {
	view(ctx context.Context, pr int) (pull, error)
	merge(ctx context.Context, pr int, method, head string) error
}

// daemon is flowd: it hears where the landing stands in the queue and how it ended, and holds a push until the sandbox
// has room for its gate (admit; release ends the push's turn).
type daemon interface {
	queued(place int)
	started()
	failed(ctx context.Context)
	merged(ctx context.Context)
	admit(ctx context.Context, repo string) (release func())
}

type lander struct {
	dir   string // the worktree
	hub   hub
	flowd daemon
	out   io.Writer
	sleep func(ctx context.Context, d time.Duration) error

	netTimeout  time.Duration // one git or gh call, each try of its own
	gateTimeout time.Duration // the push with its gate, from its admission on
	killWait    time.Duration // from the push's SIGTERM to its SIGKILL
}

func newLander(dir string, out io.Writer) *lander {
	return &lander{dir: dir, hub: ghCLI{dir, netTimeout}, out: out, sleep: sleep,
		netTimeout: netTimeout, gateTimeout: gateTimeout, killWait: killWait}
}

// Run is the command; its exit status.
func Run(ctx context.Context, args []string, out io.Writer) int {
	pr, method, err := parse(args)
	dir, derr := os.Getwd()
	l := newLander(dir, out)
	repo := ""
	if common, err := l.commonDir(ctx); err == nil {
		repo = repoName(common)
	}
	l.flowd = newCall(pr, repo)
	switch {
	case err != nil:
		return l.notMerged(ctx, 2, fmt.Errorf("%w\n%s", err, usage))
	case derr != nil:
		return l.notMerged(ctx, 1, derr)
	}
	return l.run(ctx, pr, method)
}

// run lands the pull request and tells flowd how it ended; the command's exit status.
func (l *lander) run(ctx context.Context, pr int, method string) int {
	if err := l.land(ctx, pr, method); err != nil {
		return l.notMerged(ctx, 1, err)
	}
	l.flowd.merged(ctx)
	return 0
}

// notMerged ends a landing that merged nothing because of err; status.
func (l *lander) notMerged(ctx context.Context, status int, err error) int {
	l.flowd.failed(ctx)
	// The marker comes last: a pipe through tail hides the exit status and may cut what stands before it.
	_, _ = fmt.Fprintf(l.out, "%v\n%s\n", err, course.LandNotMerged)
	return status
}

// parse reads the arguments; the pull request also beside an error, when one is named: its call is told.
func parse(args []string) (pr int, method string, err error) {
	method = "--rebase"
	for _, a := range args {
		n, nerr := strconv.Atoi(strings.TrimPrefix(a, "#"))
		switch {
		case a == "--rebase" || a == "--squash" || a == "--merge":
			method = a
		case nerr == nil && n > 0 && pr == 0:
			pr = n
		case err == nil:
			err = fmt.Errorf("unexpected argument %q", a)
		}
	}
	if pr == 0 && err == nil {
		err = errors.New("which pull request?")
	}
	return pr, method, err
}

func sleep(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-t.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (l *lander) say(format string, a ...any) { _, _ = fmt.Fprintf(l.out, format+"\n", a...) }

func (l *lander) land(ctx context.Context, pr int, method string) error {
	p, head, err := l.ready(ctx, pr)
	if err != nil {
		return err
	}
	if p.State == "MERGED" {
		l.say("#%d is merged already (%.8s)", pr, p.Head)
		return nil
	}
	base := "origin/" + p.Base
	if err := l.fetch(ctx, p.Base); err != nil {
		return err
	}
	mine, err := l.changed(ctx, base, "HEAD")
	if err != nil {
		return err
	}
	if len(mine) == 0 {
		return fmt.Errorf("the branch changes nothing against %s", base)
	}
	common, err := l.commonDir(ctx)
	if err != nil {
		return err
	}
	t, err := queue{filepath.Join(common, "flow-land")}.enter(entry{PR: pr, Files: mine, PID: os.Getpid()})
	if err != nil {
		return err
	}
	defer t.leave()
	if err := l.wait(ctx, t); err != nil {
		return err
	}
	if err := t.starts(time.Now()); err != nil {
		return err
	}
	for gates := 0; ; gates++ {
		if err := l.fetch(ctx, p.Base); err != nil {
			return err
		}
		if err := l.stands(ctx, p); err != nil {
			return err
		}
		theirs, err := l.changed(ctx, "HEAD", base)
		if err != nil {
			return err
		}
		if err := l.still(ctx, p.local, head); err != nil {
			return err
		}
		both := shared(mine, theirs)
		if head == p.Head && len(both) == 0 {
			// A push of this landing went through the hook ready saw.
			if gates == 0 {
				if err := l.ran(ctx, head); err != nil {
					return err
				}
			}
			return l.merge(ctx, p, method)
		}
		if gates == maxGates {
			return fmt.Errorf("%s changed the same files again after each of %d gates (%s): something merges past the queue",
				base, maxGates, list(both))
		}
		if len(both) > 0 {
			l.say("%s changed the same files since: %s", base, list(both))
		}
		if head, err = l.push(ctx, p, head, repoName(common)); err != nil {
			return err
		}
		p.Head = head
	}
}

func (l *lander) commonDir(ctx context.Context) (string, error) {
	return l.git(ctx, "rev-parse", "--path-format=absolute", "--git-common-dir")
}

// still refuses once the worktree is no longer as the landing knows it: what the session committed or checked out
// while it waited is neither reviewed nor meant for this merge.
func (l *lander) still(ctx context.Context, branch, head string) error {
	b, err := l.git(ctx, "rev-parse", "--abbrev-ref", "HEAD")
	if err != nil {
		return err
	}
	h, err := l.git(ctx, "rev-parse", "HEAD")
	if err != nil {
		return err
	}
	if b != branch || h != head {
		return fmt.Errorf("the worktree moved while this landing ran (%s at %.8s, was %s at %.8s): land again when it is ready",
			b, h, branch, head)
	}
	return nil
}

// stands refuses once the pull request is no longer the one this landing began with: it may have waited long. Its head
// is not asked here, GitHub shows a push late; the push's lease and the merge itself hold it.
func (l *lander) stands(ctx context.Context, p pull) error {
	var now pull
	err := l.retry(ctx, func() (err error) {
		now, err = l.hub.view(ctx, p.Number)
		return err
	})
	switch {
	case err != nil:
		return err
	case now.State != "OPEN":
		return fmt.Errorf("#%d is %s by now", p.Number, strings.ToLower(now.State))
	case now.Draft:
		return fmt.Errorf("#%d is a draft by now", p.Number)
	case now.Base != p.Base || now.Branch != p.Branch:
		return fmt.Errorf("#%d merges %s into %s by now, not %s into %s: land again", p.Number, now.Branch, now.Base,
			p.Branch, p.Base)
	}
	return nil
}

// ready checks that this worktree can land the pull request; the pull request and the worktree's HEAD. One merged with
// that very HEAD is landed: an earlier landing may have been cut off before it could tell.
func (l *lander) ready(ctx context.Context, pr int) (p pull, head string, err error) {
	if p, err = l.hub.view(ctx, pr); err != nil {
		return p, "", err
	}
	if p.State == "MERGED" {
		if head, err = l.git(ctx, "rev-parse", "HEAD"); err != nil {
			return p, "", err
		}
		if head != p.Head {
			return p, "", fmt.Errorf("#%d is merged at %.8s, this worktree is at %.8s", pr, p.Head, head)
		}
		return p, head, nil
	}
	branch, err := l.git(ctx, "rev-parse", "--abbrev-ref", "HEAD")
	if err != nil {
		return p, "", err
	}
	switch {
	case p.State != "OPEN":
		return p, "", fmt.Errorf("#%d is %s", pr, strings.ToLower(p.State))
	case p.Draft:
		return p, "", fmt.Errorf("#%d is a draft", pr)
	case p.Fork:
		return p, "", fmt.Errorf("#%d comes from a fork: merge it with gh pr merge", pr)
	case branch != p.Branch && !l.renamed(ctx, p.Branch, branch):
		return p, "", fmt.Errorf("this worktree is on %s, #%d is %s: run it in that branch's worktree", branch, pr, p.Branch)
	}
	if dirty, err := l.git(ctx, "status", "--porcelain", "--untracked-files=no"); err != nil {
		return p, "", err
	} else if dirty != "" {
		return p, "", errors.New("the worktree has uncommitted changes: commit them first")
	}
	if head, err = l.git(ctx, "rev-parse", "HEAD"); err != nil {
		return p, "", err
	}
	p.local = branch
	if !l.had(ctx, p) {
		return p, "", fmt.Errorf("#%d has commits this branch never had: git fetch origin and take them in first", pr)
	}
	return p, head, l.gated(ctx)
}

// renamed reports whether the local branch had the pull request's name when it was pushed: git branch -m writes it into
// the reflog it moves along. The upstream would say it too, but a branch started off another's has that one's. A name
// made again since is a branch of its own, and git branch -c copies the reflog: the line must name both, as in
// turnfacts.renamedTo.
func (l *lander) renamed(ctx context.Context, from, to string) bool {
	if _, err := l.git(ctx, "rev-parse", "--verify", "--quiet", "refs/heads/"+from); err == nil {
		return false
	}
	log, err := l.git(ctx, "log", "-g", "--format=%gs", "refs/heads/"+to, "--")
	return err == nil && slices.Contains(strings.Split(log, "\n"),
		"Branch: renamed refs/heads/"+from+" to refs/heads/"+to)
}

// had reports whether the pull request's head is this branch's own: in its history, or where it stood before a rebase
// or an amend. A push over any other would drop commits somebody else put there; that the clone has them says
// nothing, any session's fetch brings them.
func (l *lander) had(ctx context.Context, p pull) bool {
	if _, err := l.git(ctx, "merge-base", "--is-ancestor", p.Head, "HEAD"); err == nil {
		return true
	}
	was, err := l.git(ctx, "log", "-g", "--format=%H", "refs/heads/"+p.local, "--")
	return err == nil && slices.Contains(strings.Fields(was), p.Head)
}

// hasGate reports whether HEAD has a gate to run (ship.yaml). ls-tree exits 0 without the file, so a failure is git's
// own and must not read as "no gate".
func (l *lander) hasGate(ctx context.Context) (bool, error) {
	out, err := l.git(ctx, "ls-tree", "--full-tree", "HEAD", "--", "ship.yaml")
	return out != "", err
}

// ran refuses a head to merge without a push that no gate run is on record for: the hook may be younger than its push.
func (l *lander) ran(ctx context.Context, head string) error {
	if has, err := l.hasGate(ctx); err != nil || !has {
		return err
	}
	ok, err := turnfacts.GateRan(ctx, l.dir, head)
	if err == nil && !ok {
		err = errors.New(turnfacts.NoGateRun(head[:min(7, len(head))]))
	}
	return err
}

// gated refuses a repository that has a gate (ship.yaml) but no hook to run it: the push would pass unchecked.
func (l *lander) gated(ctx context.Context) error {
	if has, err := l.hasGate(ctx); err != nil || !has {
		return err
	}
	hook, err := l.git(ctx, "rev-parse", "--path-format=absolute", "--git-path", "hooks/pre-push")
	if err != nil {
		return err
	}
	// git skips a hook that is not executable, with a hint only.
	if fi, err := os.Stat(hook); err != nil || !fi.Mode().IsRegular() || fi.Mode().Perm()&0o111 == 0 {
		return errors.New("the repository has a gate (ship.yaml) but no pre-push hook git would run: run `make hooks` " +
			"(no Makefile: `go run github.com/trick77/ship@master hooks`)")
	}
	return nil
}

// wait returns once no landing ahead shares something with this one.
func (l *lander) wait(ctx context.Context, t *ticket) error {
	last := ""
	told := 0 // the landing last told to be old
	for {
		ahead, err := t.ahead()
		if err != nil {
			return err
		}
		if len(ahead) == 0 {
			if last != "" {
				l.flowd.started()
				l.say("#%d lands now", t.e.PR)
			}
			return nil
		}
		names := make([]string, len(ahead))
		for i, e := range ahead {
			names[i] = "#" + strconv.Itoa(e.PR)
		}
		if s := strings.Join(names, ", "); s != last {
			last = s
			l.flowd.queued(len(ahead))
			l.say("#%d waits at place %d, behind %s (same files)", t.e.PR, len(ahead), s)
		}
		// A ticket of an older flowd has no Since.
		if h := ahead[0]; !h.Since.IsZero() && h.PID != told && time.Since(h.Since) > staleAfter {
			told = h.PID
			l.say("#%d has been landing for %d min (pid %d); if it hangs, stop it: its place frees itself",
				h.PR, time.Since(h.Since)/time.Minute, h.PID)
		}
		if err := l.sleep(ctx, poll); err != nil {
			return err
		}
	}
}

// repoName is the clone's name as the load admission keys its commands: the directory that holds its .git.
func repoName(common string) string {
	if filepath.Base(common) == ".git" {
		common = filepath.Dir(common)
	}
	return filepath.Base(common)
}

// push rebases head onto the base branch and pushes it through the gate; the HEAD pushed.
func (l *lander) push(ctx context.Context, p pull, head, repo string) (string, error) {
	base := "origin/" + p.Base
	defer l.flowd.admit(ctx, repo)()
	deadline := time.Now().Add(l.gateTimeout)
	// It may have been held for minutes.
	if err := l.fetch(ctx, p.Base); err != nil {
		return "", err
	}
	if err := l.still(ctx, p.local, head); err != nil {
		return "", err
	}
	if _, err := l.git(ctx, "rebase", base); err != nil {
		if _, aerr := l.git(context.WithoutCancel(ctx), "rebase", "--abort"); aerr != nil {
			return "", fmt.Errorf("the rebase onto %s stopped and could not be taken back (%w): look at git status", base, aerr)
		}
		return "", fmt.Errorf("the rebase onto %s conflicts (taken back): rebase by hand, solve it, commit, then land again: %w",
			base, err)
	}
	if err := l.migrations(ctx, base); err != nil {
		return "", err
	}
	// The rebase may have brought the gate: ready saw the tree before it.
	if err := l.gated(ctx); err != nil {
		return "", err
	}
	head, err := l.git(ctx, "rev-parse", "HEAD")
	if err != nil {
		return "", err
	}
	l.say("pushing %.8s through the gate", head)
	ref := "refs/heads/" + p.Branch
	if err := l.gate(ctx, deadline, "push", "--force-with-lease="+ref+":"+p.Head, "origin", "HEAD:"+ref); err != nil {
		return "", err
	}
	return head, nil
}

// gate runs the git push that runs the gate, in a process group of its own: git's end does not end its hook, so a
// push that is stopped is stopped as the group.
func (l *lander) gate(ctx context.Context, deadline time.Time, push ...string) error {
	bound, cancel := context.WithDeadline(ctx, deadline)
	defer cancel()
	c := command(bound, l.dir, "git", push...)
	c.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	c.WaitDelay = l.killWait
	c.Stdout, c.Stderr = l.out, l.out
	var kill time.Time // zero: not told to stop
	c.Cancel = func() error {
		kill = time.Now().Add(l.killWait)
		if err := syscall.Kill(-c.Process.Pid, syscall.SIGTERM); errors.Is(err, syscall.ESRCH) {
			return os.ErrProcessDone
		} else if err != nil {
			return err
		}
		return nil
	}
	err := c.Run()
	if err == nil {
		return nil
	}
	if !kill.IsZero() {
		group := -c.Process.Pid
		for syscall.Kill(group, 0) == nil && time.Now().Before(kill) {
			_ = l.sleep(context.WithoutCancel(ctx), killPoll)
		}
		_ = syscall.Kill(group, syscall.SIGKILL)
	}
	if ctx.Err() == nil && bound.Err() != nil {
		return fmt.Errorf("the gate did not end within %s (stopped): run `make check` to see what hangs, then land again",
			minutes(l.gateTimeout))
	}
	return fmt.Errorf("the push did not pass (gate output above): %w", err)
}

// minutes is d for a message: "30 min", what is no whole number of them as Go writes it.
func minutes(d time.Duration) string {
	if d < time.Minute || d%time.Minute != 0 {
		return d.String()
	}
	return fmt.Sprintf("%d min", d/time.Minute)
}

func (l *lander) merge(ctx context.Context, p pull, method string) error {
	var err error
	for try := range mergeTries {
		if try > 0 {
			if err := l.sleep(ctx, mergeWait); err != nil {
				return err
			}
		}
		if err = l.hub.merge(ctx, p.Number, method, p.Head); err == nil {
			break
		}
		// The answer may have got lost, not the merge.
		if l.merged(ctx, p.Number) {
			err = nil
			break
		}
	}
	if err != nil {
		return err
	}
	if err := l.fetch(ctx, p.Base); err != nil {
		l.say("the fetch after the merge failed: %v", err)
	}
	l.say("merged #%d (%.8s)", p.Number, p.Head)
	return nil
}

// merged reports whether GitHub has the pull request as merged. A landing stopped while its merge was on the way asks
// once more, for lastLook: the merge may have gone through.
func (l *lander) merged(ctx context.Context, pr int) bool {
	p, err := l.hub.view(ctx, pr)
	if err != nil && ctx.Err() != nil {
		look, cancel := context.WithTimeout(context.WithoutCancel(ctx), lastLook)
		defer cancel()
		p, err = l.hub.view(look, pr)
	}
	return err == nil && p.State == "MERGED"
}

func (l *lander) fetch(ctx context.Context, base string) error {
	return l.retry(ctx, func() error {
		_, err := l.git(ctx, "fetch", "-q", "origin", "+refs/heads/"+base+":refs/remotes/origin/"+base)
		return err
	})
}

// retry asks the network a few times: a landing that gives up costs its gate and its place.
func (l *lander) retry(ctx context.Context, do func() error) error {
	var err error
	for try := range netTries {
		if try > 0 {
			if err := l.sleep(ctx, netWait); err != nil {
				return err
			}
		}
		if err = do(); err == nil {
			return nil
		}
	}
	return err
}

// changed are the files to changed since it left from. A renamed file counts under both names.
func (l *lander) changed(ctx context.Context, from, to string) ([]string, error) {
	out, err := l.git(ctx, "diff", "--name-only", "--no-renames", "-z", from+"..."+to)
	if err != nil {
		return nil, err
	}
	return strings.FieldsFunc(out, func(r rune) bool { return r == 0 }), nil
}

// migrationsDir is the directory of numbered migrations a file is in, "" for any other file.
func migrationsDir(file string) string {
	if d := path.Dir(file); path.Base(d) == "migrations" {
		return d
	}
	return ""
}

// shared is what two sets of files have in common: a file in both, or a directory of migrations both write to (their
// numbers clash though no file does). Everything else generated from a common source shows in that source.
func shared(a, b []string) []string {
	in := map[string]bool{}
	for _, f := range a {
		in[f] = true
		if d := migrationsDir(f); d != "" {
			in[d] = true
		}
	}
	var out []string
	for _, f := range b {
		if d := migrationsDir(f); d != "" && in[d] {
			f = d
		}
		if in[f] && !slices.Contains(out, f) {
			out = append(out, f)
		}
	}
	return out
}

var numbered = regexp.MustCompile(`^(\d+)[_-]`)

// migrations refuses a migration of this branch whose number the base took meanwhile: git merges the two files
// without a conflict, and only the gate, minutes later, would tell.
func (l *lander) migrations(ctx context.Context, base string) error {
	out, err := l.git(ctx, "diff", "--name-only", "--no-renames", "--diff-filter=A", "-z", base+"...HEAD")
	if err != nil {
		return err
	}
	added := strings.FieldsFunc(out, func(r rune) bool { return r == 0 })
	for _, f := range added {
		dir, n := migrationsDir(f), numbered.FindStringSubmatch(path.Base(f))
		if dir == "" || n == nil {
			continue
		}
		out, err := l.git(ctx, "ls-tree", "--full-tree", "--name-only", "-z", base, dir+"/")
		if err != nil {
			return err
		}
		for _, o := range strings.FieldsFunc(out, func(r rune) bool { return r == 0 }) {
			if m := numbered.FindStringSubmatch(path.Base(o)); m != nil && m[1] == n[1] {
				return fmt.Errorf("%s took migration number %s (%s) meanwhile: the branch is rebased, renumber %s, commit, "+
					"then land again", base, n[1], path.Base(o), f)
			}
		}
	}
	return nil
}

func list(files []string) string {
	const most = 5
	if n := len(files); n > most {
		return strings.Join(files[:most], ", ") + fmt.Sprintf(" and %d more", n-most)
	}
	return strings.Join(files, ", ")
}

// command is a child that is asked to stop when ctx ends.
func command(ctx context.Context, dir, name string, args ...string) *exec.Cmd {
	c := exec.CommandContext(ctx, name, args...) //nolint:gosec // git and gh with this package's own arguments
	c.Dir = dir
	c.Cancel = func() error { return c.Process.Signal(syscall.SIGTERM) }
	c.WaitDelay = killWait
	return c
}

// output runs a command for at most timeout; its standard output without the last line's end, its error with what it
// said.
func output(ctx context.Context, timeout time.Duration, dir, name string, args ...string) (string, error) {
	bound, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	var out, errs strings.Builder
	c := command(bound, dir, name, args...)
	c.Stdout, c.Stderr = &out, &errs
	if err := c.Run(); err != nil {
		if ctx.Err() == nil && bound.Err() != nil {
			err = fmt.Errorf("did not end within %s (stopped)", minutes(timeout))
		}
		said := strings.TrimSpace(errs.String() + "\n" + out.String())
		return "", fmt.Errorf("%s %s: %w: %s", name, args[0], err, said)
	}
	return strings.TrimRight(out.String(), "\n"), nil
}

func (l *lander) git(ctx context.Context, args ...string) (string, error) {
	return output(ctx, l.netTimeout, l.dir, "git", args...)
}
