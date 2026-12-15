package host

import (
	"bytes"
	"cmp"
	"encoding/json"
	"path/filepath"
	"slices"
	"strings"

	"github.com/trick77/flow/internal/course"
	"github.com/trick77/flow/internal/event"
)

// The work of a session without a course: where each worktree stands (commits ahead, pushed), the pull request the
// session created in it, whether the session merged it, and whether the last gate run on HEAD failed. The sidebar
// shows it in place of a course; the host logs work.updated whenever it changes. Built from git, the session's own
// gh and git calls and its gate runs: a merge or close on GitHub is not seen.

// workOn reports whether the session keeps a work state: an owner's session without a course, not a replay. One
// another session started is shown inside its parent's row.
func workOn(spec Spec) bool {
	s := spec.Session
	return !courseOn(spec) && !s.Replay && s.ParentID == ""
}

// work is the fold of a session's work state.
type work struct {
	repos map[string]*workRepo
	// bash: the shell calls running, their command by tool id; git: what git said last (nil: not read yet).
	bash map[string]string
	git  []course.Git
	last []byte
}

// workRepo is what the log says about one repository.
type workRepo struct {
	pull       int
	merged     bool
	mergedHead string // HEAD the first git read after the merge saw; "" until then
	gateHead   string
	gateFailed bool
	gateStep   string
}

func newWork() *work { return &work{repos: map[string]*workRepo{}, bash: map[string]string{}} }

func (w *work) repo(name string) *workRepo {
	r := w.repos[name]
	if r == nil {
		r = &workRepo{}
		w.repos[name] = r
	}
	return r
}

// workApply folds one event: moved when git may have moved and is read again, changed when the state may differ.
// work.updated is the fold's own output; replayed, it restores the merges and pull requests as they stood (a
// merge's HEAD is not in it). wts are the worktrees the work is read in, cwd the agent's directory. Callers hold mu (or run before the host
// serves, during recovery).
func (h *Host) workApply(e event.Event, wts []event.WorktreeAdded, cwd string) (moved, changed bool) {
	w := h.work
	if w == nil {
		return false, false
	}
	switch e.Kind {
	case event.KindWorkUpdated:
		w.last = bytes.Clone(e.Data)
		var u event.WorkUpdated
		if json.Unmarshal(e.Data, &u) == nil {
			for _, l := range u.Repos {
				r := w.repo(l.Repo)
				if r.merged != l.Merged {
					r.merged, r.mergedHead = l.Merged, ""
				}
				r.pull = l.Pull
			}
		}
	case event.KindCommitsAdded:
		p, err := e.Payload()
		if c, ok := p.(*event.CommitsAdded); err == nil && ok {
			// New commits after a merge are new work, its pull request done; the merged commit itself, reported at
			// the turn's end, is not.
			if r := w.repos[c.Repo]; r != nil && r.merged && r.mergedHead != "" && c.Head != r.mergedHead {
				r.merged, r.mergedHead, r.pull = false, "", 0
			}
		}
		return true, true
	case event.KindTurnEnded:
		clear(w.bash) // a call the turn left open never ends
		return true, false
	case event.KindWorktreeAdded:
		return true, false
	case event.KindToolStarted:
		p, err := e.Payload()
		if s, ok := p.(*event.ToolStarted); err == nil && ok && s.Kind == event.ToolKindBash && s.Command != "" {
			w.bash[s.ToolID] = s.Command
		}
	case event.KindToolFinished:
		p, err := e.Payload()
		f, ok := p.(*event.ToolFinished)
		if err != nil || !ok {
			return false, false
		}
		cmd, ran := w.bash[f.ToolID]
		delete(w.bash, f.ToolID)
		if f.Result != nil && f.Result.PullRequest != nil && f.Result.PullRequest.Number > 0 {
			r := w.repo(f.Result.PullRequest.Repo)
			r.pull, r.merged, r.mergedHead = f.Result.PullRequest.Number, false, ""
			changed = true
		}
		if !ran {
			return false, changed
		}
		if f.Status == event.ToolStatusOk && w.merge(cmd, cmp.Or(f.Cwd, cwd), wts) {
			changed = true
		}
		return course.MovesGit(cmd), changed
	case event.KindCheckRan:
		p, err := e.Payload()
		c, ok := p.(*event.CheckRan)
		if err != nil || !ok {
			return false, false
		}
		r := w.repo(c.Repo)
		r.gateHead, r.gateFailed, r.gateStep = c.Head, c.Result == event.CheckResultFail, ""
		for _, s := range c.Steps {
			if s.Status == event.CheckStatusFail {
				r.gateStep = s.Name
			}
		}
		return false, true
	}
	return false, false
}

// merge takes a shell call that ended ok; true when it merged. A gh pr merge (not --auto) merges the pull request it
// names, else the one of the repository it runs in (cd segments and gh -R count, as for the course), else the only
// one the session created; a push to a worktree's default branch merges the repository it runs in, or the only one.
// The merge's HEAD is the next git read's: the command may have committed first.
func (w *work) merge(cmd, cwd string, wts []event.WorktreeAdded) bool {
	defaults := make([]string, 0, len(wts))
	for _, wt := range wts {
		defaults = append(defaults, strings.TrimPrefix(wt.BaseRef, "origin/"))
	}
	m, found := course.Merging(cmd, defaults)
	if !found || (!m.DefaultPush && (!m.PRMerge || m.Auto)) {
		return false
	}
	// The repository the merging segment runs in: gh -R names it, else its directory's worktree.
	in := ""
	if t, ok := course.TargetOf(cwd, cmd, func(seg string) bool { _, ok := course.Merging(seg, defaults); return ok }); ok {
		in = t.Repo
		for _, wt := range wts {
			if p := filepath.Clean(wt.Path); in == "" && t.Dir != "" &&
				(t.Dir == p || strings.HasPrefix(t.Dir, p+string(filepath.Separator))) {
				in = wt.Repo
			}
		}
	}
	repo := in
	if m.PRMerge && !m.Auto && repo == "" {
		var pulled []string
		for name, r := range w.repos {
			if r.pull > 0 && (m.PR == 0 || r.pull == m.PR) {
				pulled = append(pulled, name)
			}
		}
		if len(pulled) == 1 {
			repo = pulled[0]
		}
	}
	if repo == "" && len(wts) == 1 {
		repo = wts[0].Repo
	}
	if repo == "" {
		return false
	}
	r := w.repo(repo)
	if m.PRMerge && m.PR != 0 && r.pull != 0 && m.PR != r.pull {
		return false // another pull request than the session's
	}
	r.merged, r.mergedHead = true, ""
	return true
}

// sawGit takes a read of the worktrees; the first after a merge gives it its HEAD. Only new commits undo a merge
// (commits.added): a rebase, checkout or pull after it does not.
func (w *work) sawGit(git []course.Git) {
	w.git = git
	for _, g := range git {
		if r := w.repos[g.Repo]; r != nil && r.merged && r.mergedHead == "" {
			r.mergedHead = g.Head
		}
	}
}

// state is the work as work.updated logs it, one entry per worktree git was read in; false before git was read.
func (w *work) state() (event.WorkUpdated, bool) {
	if w.git == nil {
		return event.WorkUpdated{}, false
	}
	out := event.WorkUpdated{Repos: make([]event.WorkRepo, 0, len(w.git))}
	for _, g := range w.git {
		e := event.WorkRepo{Repo: g.Repo, Ahead: g.Ahead, Pushed: g.Head != "" && g.Pushed == g.Head}
		if r := w.repos[g.Repo]; r != nil {
			e.Pull, e.Merged = r.pull, r.merged
			if r.gateFailed && r.gateHead != "" && r.gateHead == g.Head {
				e.GateFailed, e.GateStep = true, r.gateStep
			}
		}
		out.Repos = append(out.Repos, e)
	}
	return out, true
}

// workWrite logs work.updated when the state differs from the last one logged. Callers hold mu.
func (h *Host) workWrite() {
	if h.work == nil || h.stopped || !h.courseLive {
		return
	}
	s, ok := h.work.state()
	if !ok {
		return
	}
	b, err := json.Marshal(s)
	if err != nil || bytes.Equal(b, h.work.last) {
		return
	}
	h.work.last = b
	h.append(event.KindWorkUpdated, "", s)
}

// workAfter is what a logged event means for the work beyond its fold: git to read again, a new state to log.
// Callers hold mu.
func (h *Host) workAfter(e event.Event, moved, changed bool) {
	if h.work == nil || e.Kind == event.KindWorkUpdated {
		return
	}
	if moved {
		h.courseReadGit()
	}
	if changed {
		h.workWrite()
	}
}

// workDirs are the worktrees the work is read in: the turn facts' (the shared ones for a build forked from its spec).
func (h *Host) workDirs() []event.WorktreeAdded {
	return slices.Clone(h.factSource())
}
