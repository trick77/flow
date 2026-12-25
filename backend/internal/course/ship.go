package course

import (
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/trick77/flow/internal/adapterkit"
	"github.com/trick77/flow/internal/event"
)

// Bounds of what the fold keeps of the gate, the pull request and the release.
const (
	maxGateLine  = 200 // bytes of the gate's closing line
	maxPullTitle = 200 // bytes of a pull request's title
	maxOpened    = 32  // pull requests kept in opened
	maxShipRepos = 16  //repositories whose latest worktree is kept: beyond it the one seen longest ago goes
)

// ship is what the fold keeps for GateLine, Pull and Release: what the push, the pull request and the release printed
// or named. Nothing here changes a step.
type ship struct {
	line     string               // the last line of the last foreground push that ended ok as its command's last part
	repos    []shipRepo           // the latest worktree per repository, the one seen last at the end
	pull     *event.CoursePull    // the cycle's pull request
	pullRepo string               // its repository (owner/name; "": not known)
	release  *event.CourseRelease // the cycle's release
	// opened is every pull request the session created, kept past its cycle: pull holds one per repository.
	opened []event.PullRequestRef
}

// shipRepo is a repository's latest worktree: its branch, the branch it was cut from, and its commits ahead of that
// base as last read (commits.added or git).
type shipRepo struct {
	repo, branch, base string
	ahead              int
}

// ansi is an ANSI escape sequence a hook prints for colour or cursor moves.
var ansi = regexp.MustCompile(`\x1b\[[0-9;]*[A-Za-z]`)

// runURL is the address of a GitHub Actions run, as gh prints it after a dispatch or a release.
var runURL = regexp.MustCompile(`https://github\.com/[A-Za-z0-9._-]+/[A-Za-z0-9._-]+/actions/runs/[0-9]+`)

// gitProgress are the starts of the lines git itself prints while it sends the objects.
var gitProgress = []string{"Enumerating objects", "Counting objects", "Delta compression", "Compressing objects",
	"Writing objects", "Total ", "remote:", "Everything up-to-date", "branch '"}

// gitOwn: a line of a push's output that git printed itself, not the pre-push hook. raw is the line before trimming:
// a ref update ("   a..b  x -> y", " * [new branch] …", " + …") stands indented.
func gitOwn(raw, l string) bool {
	for _, p := range gitProgress {
		if strings.HasPrefix(l, p) {
			return true
		}
	}
	return (strings.HasPrefix(raw, " ") || strings.HasPrefix(raw, "\t")) && strings.Contains(l, " -> ")
}

// gateLine is the hook's last non-empty line of a push's output, escapes stripped and cut: the pre-push hook prints
// before git's own report, which begins at the remote's "To <url>" line and is cut off with git's progress lines. Of
// a line a progress meter rewrote with carriage returns, what stood last. "": the hook printed nothing.
func gateLine(out string) string {
	last := ""
	for _, raw := range strings.Split(ansi.ReplaceAllString(out, ""), "\n") {
		raw = strings.TrimRight(raw, " \t\r")
		if j := strings.LastIndexByte(raw, '\r'); j >= 0 {
			raw = raw[j+1:]
		}
		l := strings.TrimSpace(raw)
		if rest, ok := strings.CutPrefix(l, "To "); ok && rest != "" && !strings.ContainsAny(rest, " \t") {
			break
		}
		if l != "" && !gitOwn(raw, l) {
			last = l
		}
	}
	return cutTitle(last, maxGateLine)
}

// pushLast: the command's last part runs the gated push, so its output ends with what the push printed. A redirect
// of one stream into another (2>&1) joins no command.
func pushLast(command string) bool {
	command = strings.ReplaceAll(strings.ReplaceAll(command, ">&", "> "), "<&", "< ")
	segs := segments(command)
	return len(segs) > 0 && pushes(segs[len(segs)-1])
}

// pushEnded takes the end of a foreground push: one that passed leaves its closing line, when the push ended the
// command; any other end leaves none.
func (f *Fold) pushEnded(cmd string, p *event.ToolFinished) {
	f.sh.line = ""
	if p.Status == event.ToolStatusOk && pushLast(cmd) {
		f.sh.line = gateLine(p.Output)
	}
}

// pushElsewhere forgets the gate's line: a push in the background, or a unit that may push itself, passes the gate
// with output this log never shows.
func (f *Fold) pushElsewhere() { f.sh.line = "" }

// shipRepoOf is the kept entry of a repository, nil when none.
func (f *Fold) shipRepoOf(repo string) *shipRepo {
	if i := slices.IndexFunc(f.sh.repos, func(r shipRepo) bool { return r.repo == repo }); repo != "" && i >= 0 {
		return &f.sh.repos[i]
	}
	return nil
}

// shipRepoSeen is the entry of a repository, made the one seen last; a new one beyond maxShipRepos drops the one seen
// longest ago.
func (f *Fold) shipRepoSeen(repo string) *shipRepo {
	r := shipRepo{repo: repo}
	if i := slices.IndexFunc(f.sh.repos, func(r shipRepo) bool { return r.repo == repo }); i >= 0 {
		r = f.sh.repos[i]
		f.sh.repos = slices.Delete(f.sh.repos, i, i+1)
	}
	f.sh.repos = append(f.sh.repos, r)
	if n := len(f.sh.repos) - maxShipRepos; n > 0 {
		f.sh.repos = slices.Delete(f.sh.repos, 0, n)
	}
	return &f.sh.repos[len(f.sh.repos)-1]
}

// baseBranch is the branch a worktree's base ref names: origin/<b>, refs/heads/<b>, refs/remotes/origin/<b>, or a
// plain name; "" for a commit id or nothing.
func baseBranch(ref string) string {
	for _, p := range []string{"refs/remotes/origin/", "refs/heads/", "origin/"} {
		if b, ok := strings.CutPrefix(ref, p); ok {
			return b
		}
	}
	if commitID.MatchString(ref) {
		return ""
	}
	return ref
}

// commitID is a full or abbreviated commit id.
var commitID = regexp.MustCompile(`^[0-9a-f]{7,64}$`)

// worktreeAdded keeps a repository's latest worktree: a rename comes as another worktree.added with the new branch.
func (f *Fold) worktreeAdded(p *event.WorktreeAdded) {
	if p.Repo == "" {
		return
	}
	r := f.shipRepoSeen(p.Repo)
	r.branch = p.Branch
	if b := baseBranch(p.BaseRef); b != "" {
		r.base = b
	}
}

// aheadSeen takes a repository's commits ahead of its base: the open pull request of that repository follows them
// until it is merged.
func (f *Fold) aheadSeen(repo string, n int) {
	if repo != "" {
		f.shipRepoSeen(repo).ahead = n
	}
	if pl := f.sh.pull; pl != nil && pl.MergedAt == nil && f.sh.pullRepo != "" && f.sh.pullRepo == repo {
		pl.Commits = n
	}
	if o := f.otherOf(repo); o != nil && o.pull != nil && o.pull.MergedAt == nil {
		o.pull.Commits = n
	}
}

// pullSaw takes a git read's commits ahead per worktree.
func (f *Fold) pullSaw(git []Git) {
	for _, g := range git {
		f.aheadSeen(g.Repo, g.Ahead)
	}
}

// prCreateCall is the command from its gh pr create on, false when it runs none.
func prCreateCall(command string) (string, bool) {
	command = adapterkit.JoinLines(withoutText(command)) // the segments are looked up in it
	for _, seg := range adapterkit.Segments(command) {
		if rest, ok := strings.CutPrefix(seg, "gh pr create"); ok && (rest == "" || rest[0] == ' ' || rest[0] == '\t') {
			if i := strings.Index(command, seg); i >= 0 {
				return command[i:], true
			}
		}
	}
	return "", false
}

// pullCreated takes a call's end that names the pull request it created: the cycle's pull request from now on.
func (f *Fold) pullCreated(p *event.ToolFinished) {
	if p.Result == nil || p.Result.PullRequest == nil || p.Result.PullRequest.Number <= 0 {
		return
	}
	ref := p.Result.PullRequest
	if ref.Repo != "" && !slices.Contains(f.sh.opened, *ref) {
		f.sh.opened = append(f.sh.opened, *ref)
		f.sh.opened = f.sh.opened[max(0, len(f.sh.opened)-maxOpened):]
	}
	pl := &event.CoursePull{Number: ref.Number}
	if r := f.shipRepoOf(ref.Repo); r != nil {
		pl.Branch, pl.Base, pl.Commits = r.branch, r.base, r.ahead
	}
	if call, ok := prCreateCall(f.bash[p.ToolID]); ok {
		if t, ok := flagValue(call, "--title", "-t"); ok {
			pl.Title = cutTitle(strings.TrimSpace(t), maxPullTitle)
		}
		if b, ok := flagValue(call, "--base", "-B"); ok && strings.TrimSpace(b) != "" {
			pl.Base = strings.TrimSpace(b)
		}
	}
	// One of another repository of the session's own (a worktree or clone beside the first) is that one's.
	if f.known(ref.Repo) {
		if o := f.join(ref.Repo); o != nil {
			o.pull = pl
			return
		}
	}
	f.sh.pull, f.sh.pullRepo = pl, ref.Repo
}

// known: a worktree or clone of the session holds repo.
func (f *Fold) known(repo string) bool {
	return slices.ContainsFunc(f.trees, func(t tree) bool { return t.repo == repo }) ||
		slices.ContainsFunc(f.clones, func(c clone) bool { return c.repo == repo })
}

// pullMerged takes a gh pr merge that ended ok: the pull request it names, or the cycle's when it names none, is
// merged now. One it names that this log never created stands with its number alone.
func (f *Fold) pullMerged(m Merge, at time.Time) {
	if !m.PRMerge || m.Auto {
		return
	}
	pl := f.sh.pull
	if pl == nil || (m.PR != 0 && m.PR != pl.Number) {
		if m.PR == 0 {
			return
		}
		pl = &event.CoursePull{Number: m.PR}
		f.sh.pull, f.sh.pullRepo = pl, ""
	}
	end := at
	pl.MergedAt, pl.Method = &end, event.CourseMergeMethod(m.Method)
}

// dispatchedRun is the run a dispatching command's output names: the last address in it. gh workflow run prints its
// run, and what a call prints before it (gh run view of an earlier, failed run) is another's; "" when it names none.
func dispatchedRun(output string) string {
	all := runURL.FindAllString(output, -1)
	if len(all) == 0 {
		return ""
	}
	return all[len(all)-1]
}

// onlyRun reports whether a dispatching command's output can mean no other run than the one it dispatched: it
// dispatched one workflow and printed one run's address. A list of runs beside it may end with another session's.
func onlyRun(cmd, output string) bool {
	all := runURL.FindAllString(output, -1)
	slices.Sort(all)
	return len(slices.Compact(all)) == 1 && strings.Count(cmd, "workflow run") == 1
}

// released takes a release command that ended ok: when it began, the run it printed, the tag it named.
func (f *Fold) released(cmd, output string, at time.Time) {
	f.sh.release = &event.CourseRelease{At: at, Run: runURL.FindString(output), Version: releaseTag(cmd)}
}

// unrelease forgets the release once its step is back to pending (a new merge after it).
func (f *Fold) unrelease() {
	if f.steps[event.CourseStepIdRelease].state == event.CourseStatePending {
		f.sh.release = nil
	}
}

// shipNewCycle forgets the old cycle's pull request and release; the worktrees stay.
func (f *Fold) shipNewCycle() { f.sh.pull, f.sh.pullRepo, f.sh.release = nil, "", nil }

// GateLine is the last line the push that passed the gate printed, while the gate is done given what git says now
// ("": none).
func (f *Fold) GateLine(git []Git) string {
	if f.sh.line == "" {
		return ""
	}
	if g, ok := stepOfID(f.Steps(git), event.CourseStepIdGate); !ok || g.State != event.CourseStateDone {
		return ""
	}
	return f.sh.line
}

// stepOfID is the step of id in a step list.
func stepOfID(steps []event.CourseStep, id event.CourseStepId) (event.CourseStep, bool) {
	if i := slices.IndexFunc(steps, func(s event.CourseStep) bool { return s.ID == id }); i >= 0 {
		return steps[i], true
	}
	return event.CourseStep{}, false
}

// Opened is every pull request the session created, oldest first, merged or not (nil: none).
func (f *Fold) Opened() []event.PullRequestRef { return slices.Clone(f.sh.opened) }

// Pull is the cycle's pull request (nil: none).
func (f *Fold) Pull() *event.CoursePull {
	if f.sh.pull == nil {
		return nil
	}
	pl := *f.sh.pull
	if pl.MergedAt != nil {
		at := *pl.MergedAt
		pl.MergedAt = &at
	}
	return &pl
}

// Release is the cycle's release (nil: none).
func (f *Fold) Release() *event.CourseRelease {
	if f.sh.release == nil {
		return nil
	}
	r := *f.sh.release
	return &r
}
