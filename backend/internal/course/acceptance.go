package course

import (
	"path"
	"slices"
	"strings"
	"time"

	"github.com/trick77/flow/internal/adapterkit"
	"github.com/trick77/flow/internal/event"
)

// The acceptance step: an acceptance-reviewer run that checked what was built against the approved spec's criteria.
// A model's judgement: nothing here reaches the merge guard, and no state of it holds a later step.

// acceptance is the fold's state of it.
type acceptance struct {
	criteria []adapterkit.Criterion // the spec in force's; none: no step
	// due: this cycle builds the spec in force. The cycle after its merge does not, unless an approved revision came
	// since (revised).
	due, revised bool
	tool         string // the open acceptance-reviewer call
	background   bool   // it runs on past its tool.finished: its handback ends it
	answer       string // what it handed back, "" until it did
	was          step   // the step before it: back to it when the call fails
	moved        bool   // work began or the spec changed while it ran: its answer is stale on arrival
	result       *event.CourseAcceptance
}

// acceptanceSpec takes the criteria of the spec in force: the first one, or an approved revision's, which leaves an
// earlier check stale.
func (f *Fold) acceptanceSpec(plan string) {
	f.acc.criteria = adapterkit.AcceptanceCriteria(plan)
	f.acc.due, f.acc.revised = true, f.allMerged()
	f.acceptanceStale()
}

// acceptanceOn: the cycle has something to check, and an agent that checks it.
func (f *Fold) acceptanceOn() bool {
	return f.fromSpec && f.acc.due && len(f.acc.criteria) > 0 && f.AcceptanceReviewer != Model{}
}

func (f *Fold) acceptanceBegan(p *event.ToolStarted, at time.Time) {
	if !f.acceptanceOn() {
		return
	}
	s := f.steps[event.CourseStepIdAcceptance]
	if f.acc.tool == "" { // a second call beside an open one takes its place
		f.acc.was = *s
	}
	f.acc.tool, f.acc.background, f.acc.answer, f.acc.moved = p.ToolID, p.Background, "", false
	f.begin(event.CourseStepIdAcceptance, at).model = f.AcceptanceReviewer
}

// acceptanceHandback takes the open call's answer from the subagent's own handback: the call's output only points at
// it.
func (f *Fold) acceptanceHandback(e event.Event) {
	if f.acc.tool == "" || e.ParentTool != f.acc.tool || e.Kind != event.KindToolStarted {
		return
	}
	p, err := e.Payload()
	if err != nil {
		return
	}
	s, ok := p.(*event.ToolStarted)
	if !ok || s.Name != adapterkit.HandbackTool {
		return
	}
	f.acc.answer = adapterkit.HandbackMessage(s)
	if f.acc.background {
		f.acceptanceAnswered(e.TS, f.acc.answer)
	}
}

// acceptanceEnded ends the open call. A failed one leaves the step as it was before it. One that handed back nothing
// (an older agent) answers in its output.
func (f *Fold) acceptanceEnded(at time.Time, p *event.ToolFinished) {
	switch {
	case p.Status != event.ToolStatusOk:
		f.acceptanceGone()
	case f.acc.background: // it only began
	case f.acc.answer != "":
		f.acceptanceAnswered(at, f.acc.answer)
	default:
		f.acceptanceAnswered(at, p.Output)
	}
}

// acceptanceAnswered reads the open call's answer; one without a readable verdict stamps missing.
func (f *Fold) acceptanceAnswered(at time.Time, answer string) {
	f.acc.tool = ""
	f.finish(event.CourseStepIdAcceptance, at)
	list, extras, defects, ok := adapterkit.Acceptance(answer)
	if !ok {
		f.steps[event.CourseStepIdAcceptance].state, f.acc.result = event.CourseStateMissing, nil
		return
	}
	res := &event.CourseAcceptance{}
	for _, c := range f.acc.criteria {
		// Every criterion of the spec, in its words: one the answer leaves out was not checked.
		out := event.CourseCriterion{ID: c.ID, Text: cutTitle(c.Text, maxReviewText),
			Result: event.CourseAcceptanceResultNotChecked}
		if i := slices.IndexFunc(list, func(v adapterkit.Verdict) bool { return v.ID == c.ID }); i >= 0 {
			v := list[i]
			out.Result = event.CourseAcceptanceResult(v.Result)
			out.Note = cutTitle(f.fromTrees(v.Note), maxReviewText)
			out.Evidence = cutTitle(f.fromTrees(v.Evidence), maxFindingFile)
			out.To = f.screenshot(v.Evidence)
		}
		res.Criteria = append(res.Criteria, out)
	}
	for _, x := range extras {
		res.Extras = append(res.Extras, event.CourseExtra{What: cutTitle(x.What, maxReviewText),
			Where: cutTitle(f.fromTrees(x.Where), maxFindingFile)})
	}
	for _, d := range defects {
		res.Defects = append(res.Defects, event.CourseDefect{What: cutTitle(d.What, maxReviewText),
			Where: cutTitle(f.fromTrees(d.Where), maxFindingFile), To: f.screenshot(d.Where)})
	}
	f.acc.result = res
	if f.acc.moved {
		f.acceptanceStale()
	}
}

// screenshot is the preview path of a proof that names a picture ("": any other proof, or a file outside the session
// directory).
func (f *Fold) screenshot(proof string) string {
	p := strings.Trim(proof, "`*_ ")
	switch strings.ToLower(path.Ext(p)) {
	case ".png", ".jpg", ".jpeg", ".webp":
		return f.previewPath(p)
	}
	return ""
}

// fromTrees shortens the paths in s below a worktree to its part, the worktree's name in front where there are several:
// agents write them absolute whatever they are told.
func (f *Fold) fromTrees(s string) string {
	for _, t := range f.trees {
		short := ""
		if len(f.trees) > 1 {
			short = path.Base(t.path) + "/"
		}
		s = strings.ReplaceAll(s, t.path+"/", short)
	}
	return s
}

// acceptanceGone takes the open call back: it failed, was stopped, or its turn ended without its end. Its round still
// counts.
func (f *Fold) acceptanceGone() {
	if f.acc.tool == "" {
		return
	}
	f.acc.tool = ""
	s := f.steps[event.CourseStepIdAcceptance]
	rounds := s.rounds
	*s = f.acc.was
	s.rounds = rounds
	if f.acc.moved {
		f.acceptanceStale()
	}
}

// acceptanceStale: work began, a commit was made or the spec changed after the check. Told by these events, not by
// HEAD: a rebase before the push rewrites it and changes nothing that was checked. True when it took a done stamp.
func (f *Fold) acceptanceStale() bool {
	if f.acc.tool != "" {
		f.acc.moved = true
		return false
	}
	s := f.steps[event.CourseStepIdAcceptance]
	if s.state != event.CourseStateDone || f.allMerged() {
		return false
	}
	s.state = event.CourseStateStale
	return true
}

// acceptanceHolds puts a stamp back that a unit's start made stale: the unit never came about.
func (f *Fold) acceptanceHolds(b begun) {
	if s := f.steps[event.CourseStepIdAcceptance]; b.staled && s.state == event.CourseStateStale && !f.unitRuns() {
		s.state = event.CourseStateDone
	}
}

// allMerged: the cycle merged and no repository of it still has work to merge, so nothing the check says can change
// what lands any more.
func (f *Fold) allMerged() bool { return f.anyMerged() && !f.stillToMerge() }

// acceptanceShown: the step is listed. A cycle merged without any check (one from before the step existed too) shows
// none.
func (f *Fold) acceptanceShown() bool {
	return f.acceptanceOn() && (!f.allMerged() || f.steps[event.CourseStepIdAcceptance].state != event.CourseStatePending)
}

// acceptanceSkipped: the branch went on past the code review without a check: pushed (by whomever), in a pull request,
// its merge tried, or, in a repository without a gate, at rest. In any repository of the cycle: the step is one for
// all of them, and pending it would stand before each one's merge. Read anew each time, so a check that runs late is
// shown as it runs.
func (f *Fold) acceptanceSkipped(git []Git) bool {
	if f.steps[event.CourseStepIdAcceptance].state != event.CourseStatePending ||
		f.steps[event.CourseStepIdCodeReview].state != event.CourseStateDone || f.unitRuns() {
		return false
	}
	past := func(repo string, pull *event.CoursePull, pushing int, merge event.CourseState) bool {
		if pull != nil || pushing > 0 || merge != event.CourseStatePending {
			return true
		}
		switch gateStep(event.CourseStep{}, f.gitOf(git, repo)).State {
		case event.CourseStateDone:
			return true
		case event.CourseStateOff:
			return !f.turnOpen
		}
		return false
	}
	return past("", f.sh.pull, len(f.pushing), f.steps[event.CourseStepIdMerge].state) ||
		slices.ContainsFunc(f.others, func(o *other) bool { return past(o.repo, o.pull, len(o.pushing), o.merge.state) })
}

// acceptanceNewCycle forgets the old cycle's check; the new one has its own only for a revision approved since the
// merge.
func (f *Fold) acceptanceNewCycle() {
	f.reset(event.CourseStepIdAcceptance)
	f.acc = acceptance{criteria: f.acc.criteria, due: f.acc.revised}
}

// Acceptance is what the cycle's last check answered (nil: none).
func (f *Fold) Acceptance() *event.CourseAcceptance {
	if f.acc.result == nil || !f.acceptanceShown() {
		return nil
	}
	return &event.CourseAcceptance{Criteria: slices.Clone(f.acc.result.Criteria), Extras: slices.Clone(f.acc.result.Extras),
		Defects: slices.Clone(f.acc.result.Defects)}
}
