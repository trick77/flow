package course

import (
	"cmp"
	"slices"
	"time"

	"github.com/trick77/flow/internal/event"
)

// The owner's go (CourseGo): "go through merge, release or deploy", carried by an owner's message. The course keeps
// it for the UI alone, which stamps the covered steps still open "next"; the note and the merge guard never read it.
// It holds only while it can still come true within the turn that carries it out: nothing in the host starts a turn
// when a tag arrives or a deploy ends, so once that turn is over nothing would carry the word on. Everything it
// reads is in the log, so a replay rebuilds it; git reads (f.git) are not, so where git alone shows HEAD moved off
// the go's head the host logs that as course.moved (GoMoved).

// goWord is the go in force.
type goWord struct {
	w    event.CourseGo
	seq  int               // its message.user's seq: a turn begun after it carries it out
	base map[goKey]goStamp // the covered steps' stamps when it came: only a newer one counts as done
}

// goKey is a step of a repository as goRepos names it ("": the course's first; the deploy is the session's).
type goKey struct {
	repo string
	id   event.CourseStepId
}

type goStamp struct {
	state event.CourseState
	at    time.Time
}

func (s goStamp) same(o goStamp) bool { return s.state == o.state && s.at.Equal(o.at) }

// goPre is what the go is held against across one event: the covered steps' stamps and the failed deploy runs before
// it.
type goPre struct {
	steps map[goKey]goStamp
	fails int
}

// goSteps are the steps a go covers, through its target; nil for a through the contract does not list.
func goSteps(through event.CourseGoThrough) []event.CourseStepId {
	switch through {
	case event.CourseGoThroughMerge:
		return []event.CourseStepId{event.CourseStepIdMerge}
	case event.CourseGoThroughRelease:
		return []event.CourseStepId{event.CourseStepIdMerge, event.CourseStepIdRelease}
	case event.CourseGoThroughDeploy:
		return []event.CourseStepId{event.CourseStepIdMerge, event.CourseStepIdRelease, event.CourseStepIdDeploy}
	}
	return nil
}

// Go is the owner's go in force, stamped with its message's time; nil when none.
func (f *Fold) Go() *event.CourseGo {
	if f.goW == nil {
		return nil
	}
	g := f.goW.w
	return &g
}

// goStampOf is a repository's step as the fold holds it now; a repository not in the cycle has it pending.
func (f *Fold) goStampOf(k goKey) goStamp {
	if k.id == event.CourseStepIdDeploy || k.repo == "" || k.repo == f.mainRepo() {
		s := f.steps[k.id]
		return goStamp{s.state, s.at}
	}
	if o := f.otherOf(k.repo); o != nil {
		if s := o.stepOf(k.id); s != nil {
			return goStamp{s.state, s.at}
		}
	}
	return goStamp{state: event.CourseStatePending}
}

// goRepos are the repositories a go's merge and release are read in: its own, else every one in the cycle (a
// repository joins it with its first push, merge or release).
func (f *Fold) goRepos() []string {
	if f.goW.w.Repo != "" {
		return []string{f.goW.w.Repo}
	}
	out := []string{""}
	for _, o := range f.others {
		out = append(out, o.repo)
	}
	return out
}

// goKeys are the steps a go is held against now: per repository for merge and release, the deploy once.
func (f *Fold) goKeys() []goKey {
	var out []goKey
	for _, id := range goSteps(f.goW.w.Through) {
		if id == event.CourseStepIdDeploy {
			out = append(out, goKey{"", id})
			continue
		}
		for _, r := range f.goRepos() {
			out = append(out, goKey{r, id})
		}
	}
	return out
}

// goSnap is what the go is held against now; empty while no go is in force.
func (f *Fold) goSnap() goPre {
	if f.goW == nil {
		return goPre{}
	}
	out := goPre{steps: map[goKey]goStamp{}, fails: f.deployFails}
	for _, k := range f.goKeys() {
		out.steps[k] = f.goStampOf(k)
	}
	return out
}

// goSet takes the go an owner's message carries; none (or a through the contract does not list) clears the one in
// force: the owner's newer word replaces it. One whose head the log already knows passed, before its merge, takes no
// force: a queued go is logged after the previous turn's end, whose commits.added may have moved HEAD on.
func (f *Fold) goSet(g *event.CourseGo, at time.Time) {
	f.goW = nil
	if g == nil || f.spec || goSteps(g.Through) == nil {
		return
	}
	w := *g
	w.At = &at
	f.goW = &goWord{w: w, seq: f.seq}
	f.goW.base = f.goSnap().steps
	if h := f.goLogHead(); h != "" && f.goHeadMoved(h) {
		f.goW = nil
		return
	}
	f.decided(event.CourseOwnerDecision{Kind: event.CourseOwnerDecisionKindGo, At: at, Through: g.Through, Repo: g.Repo})
}

// refusal is a merge the guard refused: where, and what it lacked.
type refusal struct {
	repo    string
	missing []event.CourseStepId
}

// decided keeps a decision of the owner's for the cycle, the oldest dropped beyond maxSpans.
func (f *Fold) decided(d event.CourseOwnerDecision) {
	if f.spec {
		return
	}
	f.decisions = append(f.decisions, d)
	if n := len(f.decisions) - maxSpans; n > 0 {
		f.decisions = slices.Delete(f.decisions, 0, n)
	}
}

// Decisions is the owner's gos and overrides in this cycle, oldest first (nil: none); a go stays when it ended.
func (f *Fold) Decisions() []event.CourseOwnerDecision {
	if len(f.decisions) == 0 {
		return nil
	}
	return slices.Clone(f.decisions) // a Missing is the fold's own copy, never written after
}

// goRepo is the repository the go's head is for: its own, else the course's first.
func (f *Fold) goRepo() string { return cmp.Or(f.goW.w.Repo, f.mainRepo()) }

// goLogHead is the go's repository's HEAD as the log knows it (commits.added); "" when none.
func (f *Fold) goLogHead() string {
	if r := f.goRepo(); r != "" {
		return f.heads[r]
	}
	return f.head()
}

// goHeadMoved: head is not the one the go names, and that repository's merge is not done yet: a merge would take a
// commit the owner did not let go. A go without a head binds none; after its merge new commits are the next cycle's.
func (f *Fold) goHeadMoved(head string) bool {
	return f.goW.w.Head != "" && head != f.goW.w.Head &&
		f.goStampOf(goKey{f.goW.w.Repo, event.CourseStepIdMerge}).state != event.CourseStateDone
}

// GoMoved is the course.moved the host logs when git, as it read it just now, has the go's repository's HEAD
// elsewhere than the go names before its merge (goHeadMoved): commits.added comes only with a turn's end, and the
// guard's let-through is in no event, so without it a go would stand on a commit the owner never saw until its
// turn is over. The head is read as the UI names it (Head; another repository's from its own worktree).
func (f *Fold) GoMoved(git []Git) (event.CourseMoved, bool) {
	if f.goW == nil || f.goW.w.Head == "" {
		return event.CourseMoved{}, false
	}
	r := f.goW.w.Repo
	if r == f.mainRepo() {
		r = ""
	}
	h := headOf(f.gitOf(git, r), "")
	if h == "" || !f.goHeadMoved(h) {
		return event.CourseMoved{}, false
	}
	return event.CourseMoved{Repo: f.goRepo(), Head: h}, true
}

// goAfter is what an event just applied means for the go: replaced by an owner's message, gone with the turn that
// carries it out, with HEAD moved off its head before the merge (commits.added, course.moved), a covered step failed
// or its target step done. pre is what it
// was held against before the event (goSnap).
func (f *Fold) goAfter(e event.Event, pre goPre) {
	if e.ParentTool != "" {
		return // a subagent's call is work inside a step; the stamps it moves are read with the main thread's next
	}
	switch e.Kind {
	case event.KindTurnStarted:
		f.turnSeq = f.seq
	case event.KindMessageUser:
		p, err := e.Payload()
		if m, ok := p.(*event.UserMessage); err == nil && ok && m.Origin == event.MessageOriginUser {
			f.goSet(m.Go, e.TS)
		}
		return
	}
	if f.goW == nil {
		return
	}
	switch e.Kind {
	case event.KindTurnEnded:
		// Only the turn that carries it out: a queued go's message is logged after the previous turn's end.
		if f.turnSeq > f.goW.seq {
			f.goW = nil
			return
		}
	case event.KindCommitsAdded:
		p, err := e.Payload()
		c, ok := p.(*event.CommitsAdded)
		if err != nil || !ok || f.goW.w.Head == "" || c.Head == f.goW.w.Head {
			break
		}
		// HEAD moved past what the owner let go, before its merge: not what the owner saw.
		if c.Repo == f.goRepo() && pre.steps[goKey{f.goW.w.Repo, event.CourseStepIdMerge}].state != event.CourseStateDone {
			f.goW = nil
			return
		}
	case event.KindCourseMoved:
		// What git said in the host (GoMoved), judged again here: a replay folds the same.
		p, err := e.Payload()
		if m, ok := p.(*event.CourseMoved); err == nil && ok && m.Repo == f.goRepo() && m.Head != "" &&
			f.goHeadMoved(m.Head) {
			f.goW = nil
			return
		}
	}
	// A covered merge this event refused, or a covered release whose run it found failed.
	for _, k := range f.goKeys() {
		now := f.goStampOf(k)
		refused := k.id == event.CourseStepIdMerge && now.state == event.CourseStateRefused
		failed := k.id == event.CourseStepIdRelease && now.state == event.CourseStateFailed
		if !refused && !failed {
			continue
		}
		if was, ok := pre.steps[k]; !ok || !was.same(now) {
			f.goW = nil
			return
		}
	}
	// A deploy run of the session's that this event found failed (a later answer on the same failed run is none).
	if f.goW.w.Through == event.CourseGoThroughDeploy && f.deployFails != pre.fails {
		f.goW = nil
		return
	}
	if f.goTargetDone() {
		f.goW = nil
	}
}

// goTargetDone: the go's target step got a done stamp it did not have when the go came, in its repository or, for
// none named, done in every repository of the cycle and new in one.
func (f *Fold) goTargetDone() bool {
	ids := goSteps(f.goW.w.Through)
	target := ids[len(ids)-1]
	repos := f.goRepos()
	if target == event.CourseStepIdDeploy {
		repos = []string{""}
	}
	fresh := false
	for _, r := range repos {
		k := goKey{r, target}
		now := f.goStampOf(k)
		if now.state != event.CourseStateDone {
			return false
		}
		if was, ok := f.goW.base[k]; !ok || !was.same(now) {
			fresh = true
		}
	}
	return fresh
}
