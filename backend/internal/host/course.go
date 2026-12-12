package host

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"strings"
	"time"

	"github.com/trick77/flow/internal/course"
	"github.com/trick77/flow/internal/event"
	"github.com/trick77/flow/internal/flowdproto"
	"github.com/trick77/flow/internal/host/claude"
	"github.com/trick77/flow/internal/hostproto"
	"github.com/trick77/flow/internal/layout"
	"github.com/trick77/flow/internal/turnfacts"
)

// The course of an orchestrator session (internal/course): the host folds every event it logs or recovers, keeps
// what git says about the worktrees, writes course.updated when a stamp changes and answers the merge guard's
// course_check. Only an orchestrator session has one; every other session's log never carries a course event.

// PushReader reads a worktree's HEAD, remote-tracking ref, pre-push hook and commits ahead of base (turnfacts.Push);
// nil reads no git, as Config.Facts nil runs none.
type PushReader func(ctx context.Context, dir, base string) (turnfacts.PushState, error)

// courseGitWait bounds one read of every worktree's push state: the guard holds the agent's command meanwhile.
var courseGitWait = 5 * time.Second

// courseGuardEvery is how often courseWrite reads the owner's merge guard switch again.
const courseGuardEvery = 2 * time.Second

// pushFor is the host's push reader: none for a replay session, git for every other.
func pushFor(spec Spec) PushReader {
	if spec.Session.Replay {
		return nil
	}
	return turnfacts.Push
}

// courseOn reports whether the session keeps a course: an orchestrator session's host does.
func courseOn(spec Spec) bool { return spec.Session.Role == claude.RoleOrchestrator }

// courseApply folds one event; course.updated is the fold's own output and changes nothing. Callers hold mu (or run
// before the host serves, during recovery).
func (h *Host) courseApply(e event.Event) {
	if h.course == nil {
		return
	}
	if e.Kind == event.KindCourseUpdated {
		h.courseLast = bytes.Clone(e.Data)
		return
	}
	h.course.Apply(e)
}

// courseWrite logs course.updated when the steps differ from the last one logged. Callers hold mu.
func (h *Host) courseWrite() {
	if h.course == nil || h.stopped {
		return
	}
	// The owner's switch reaches only projects.json, no event: read it again here, at most every courseGuardEvery,
	// so the strip follows a switch without waiting for the next git read or merge.
	if now := time.Now(); now.Sub(h.guardReadAt) >= courseGuardEvery {
		h.guardReadAt, h.guardOff = now, h.readGuardOff()
	}
	c := event.CourseUpdated{Steps: h.course.Steps(h.courseGit), Backs: h.course.Backs(h.courseGit), Guard: !h.guardOff,
		Head: h.course.Head(h.courseGit), Spans: h.course.Spans(), Units: h.course.Units(), Mocks: h.course.Mocks(),
		Objections: h.course.Objections(), Passes: h.course.Passes(), GateLine: h.course.GateLine(h.courseGit),
		Pull: h.course.Pull(), Release: h.course.Release(), Earlier: h.course.Earlier()}
	b, err := json.Marshal(c)
	if err != nil || bytes.Equal(b, h.courseLast) {
		return
	}
	h.courseLast = b
	h.append(event.KindCourseUpdated, "", c)
}

// courseAfter is what a logged event means for the course beyond its fold: a new stamp to log, and git to read again
// when the event may have moved HEAD or the remote-tracking ref. Callers hold mu.
func (h *Host) courseAfter(e event.Event) {
	if h.course == nil || e.Kind == event.KindCourseUpdated {
		return
	}
	switch e.Kind {
	case event.KindCommitsAdded, event.KindWorktreeAdded, event.KindCourseOverridden:
		h.courseReadGit()
	default:
		if h.course.GitMoved() { // a push, a merge, a unit's end, a review waiting for its commit
			h.courseReadGit()
		}
	}
	h.courseWrite()
}

// courseReadGit reads the worktrees' push state off the lock and logs the course again with it. One read at a time;
// a trigger while one runs reads again after it. Callers hold mu.
func (h *Host) courseReadGit() {
	if h.course == nil || h.cfg.Push == nil || h.stopped {
		return
	}
	if h.courseReading {
		h.courseAgain = true
		return
	}
	h.courseReading = true
	wts := append([]event.WorktreeAdded(nil), h.worktrees...)
	go func() {
		for {
			began := time.Now()
			git := h.readGit(wts)
			h.mu.Lock()
			h.guardOff = h.readGuardOff()
			switch {
			case h.course == nil:
			case git != nil:
				h.courseGit = git
				h.course.SawGit(git, began)
			case len(wts) > 0:
				h.course.GitUnread()
			}
			h.courseWrite()
			again := h.courseAgain && !h.stopped
			h.courseAgain = false
			wts = append(wts[:0], h.worktrees...)
			if !again {
				h.courseReading = false
				h.mu.Unlock()
				return
			}
			h.mu.Unlock()
		}
	}()
}

// readGit reads every worktree's push state, bounded by courseGitWait in all. A worktree whose directory is gone
// (removed, its repo dropped) has nothing to merge and is left out; nil when any other read failed: the course keeps
// what it had, and the guard refuses rather than judge on old git.
func (h *Host) readGit(wts []event.WorktreeAdded) []course.Git {
	if h.cfg.Push == nil || len(wts) == 0 {
		return nil
	}
	ctx, cancel := context.WithTimeout(h.jobsCtx, courseGitWait)
	defer cancel()
	out := make([]course.Git, 0, len(wts))
	for _, wt := range wts {
		s, err := h.cfg.Push(ctx, wt.Path, wt.BaseRef)
		if err != nil {
			if _, serr := os.Stat(wt.Path); errors.Is(serr, fs.ErrNotExist) {
				continue
			}
			h.cfg.Log.Warn("course: git not read", "repo", wt.Repo, "err", err)
			return nil
		}
		out = append(out, course.Git{Repo: wt.Repo, Head: s.Head, Pushed: s.Pushed, Hook: s.Hook, Ahead: s.Ahead})
	}
	return out
}

// readGuardOff reads the owner's merge guard switch for the session's project from the project list flowd keeps
// (layout.ProjectsFile), fresh: a switch takes effect at the next check, no restart. No list, no project in it: on.
func (h *Host) readGuardOff() bool {
	b, err := os.ReadFile(h.path(layout.ProjectsFile))
	if err != nil {
		return false
	}
	var doc struct {
		Projects []flowdproto.ProjectRef `json:"projects"`
	}
	if json.Unmarshal(b, &doc) != nil {
		return false
	}
	for _, p := range doc.Projects {
		if p.ID == h.cfg.Spec.Session.ProjectID {
			return p.MergeGuardOff
		}
	}
	return false
}

// CourseCheck is the merge guard: whether the agent may run command now. A command that merges nothing, a session
// without a course and a project with the guard off pass at once; a merge reads git fresh and is refused while a
// stamp is missing for HEAD, logging course.refused. The owner's override for HEAD lets it through.
func (h *Host) CourseCheck(command string) hostproto.CourseVerdict {
	h.mu.Lock()
	if h.course == nil {
		h.mu.Unlock()
		return hostproto.CourseVerdict{}
	}
	if _, merge := course.Merging(command, h.course.Defaults); !merge {
		h.mu.Unlock()
		return hostproto.CourseVerdict{}
	}
	wts := append([]event.WorktreeAdded(nil), h.worktrees...)
	h.mu.Unlock()

	off := h.readGuardOff()
	began := time.Now()
	git := h.readGit(wts)
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.course == nil { // closed meanwhile: the host goes, so does its agent
		return hostproto.CourseVerdict{Deny: true, Reason: "Flow's session host is stopping; run the command again."}
	}
	h.guardOff = off
	if off {
		h.courseWrite()
		return hostproto.CourseVerdict{}
	}
	if git == nil && h.cfg.Push != nil && len(wts) > 0 {
		// What git said before may be a commit behind: a merge is judged on HEAD as it is, or not at all.
		return hostproto.CourseVerdict{Deny: true,
			Reason: "Flow's merge guard could not read git in the session's worktrees just now. Run the command again."}
	}
	if git != nil {
		h.courseGit = git
		h.course.SawGit(git, began)
	}
	missing, head, _ := h.course.Check(command, h.courseGit)
	if len(missing) == 0 {
		h.courseWrite()
		return hostproto.CourseVerdict{}
	}
	h.append(event.KindCourseRefused, "", event.CourseRefused{Command: command, Missing: missing, Head: head})
	// The gate holds on every worktree with commits of its own whose HEAD is not pushed: name those, not head (the
	// first such worktree, which may be pushed), so the agent pushes the branch that lacks it.
	var unpushed []string
	for _, g := range h.courseGit {
		if g.Ahead > 0 && g.Head != "" && g.Hook && g.Pushed != g.Head {
			unpushed = append(unpushed, short(g.Head)+" of "+g.Repo)
		}
	}
	return hostproto.CourseVerdict{Deny: true, Reason: refusal(missing, head, unpushed, command)}
}

// refusal is the sentence the agent gets for a refused command: what is missing, what to do about it, and that the
// owner decides otherwise. unpushed are the HEADs ("<sha> of <repo>") the gate waits on, empty when git did not say:
// a merge in one repo may be held by another one's gate.
func refusal(missing []event.CourseStepId, head string, unpushed []string, command string) string {
	m, _ := course.Merging(command, nil)
	var parts []string
	for _, id := range missing {
		switch id {
		case event.CourseStepIdCodeReview:
			parts = append(parts, "no code review ran after the last implementer unit (run the code-review skill first)")
		case event.CourseStepIdGate:
			if m.NoVerify {
				parts = append(parts, "git push --no-verify skips the pre-push gate (push without it)")
			} else {
				on := short(head)
				if len(unpushed) > 0 {
					on = strings.Join(unpushed, ", HEAD ")
				}
				parts = append(parts, "the gate has not passed on HEAD "+on+
					" (push that branch: the pre-push hook runs it)")
			}
		}
	}
	return "Flow's merge guard stopped this command: " + strings.Join(parts, "; ") +
		". Do what is missing and run it again, or tell the owner: they can let this commit through in Flow."
}

func short(sha string) string {
	if len(sha) > 7 {
		return sha[:7]
	}
	return sha
}
