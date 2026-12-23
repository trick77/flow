package course

import (
	"slices"
	"time"

	"github.com/trick77/flow/internal/event"
)

// maxEarlier bounds Fold.earlier: beyond it the oldest finished cycle goes.
const maxEarlier = 8

// maxEarlierSpans bounds the spans the newest finished cycle keeps: beyond it the oldest go.
const maxEarlierSpans = 32

// satisfied: a step in this state holds nothing up. none is a step the cycle does without (no plan this round).
func satisfied(s event.CourseState) bool {
	return s == event.CourseStateDone || s == event.CourseStateOff || s == event.CourseStateNone
}

// roundOver: the merge is done in some repository, every other one of the cycle with commits of its own merged too,
// and no unit runs or may still turn out one. A unit that starts now is the next round of work, not a fix of the
// merged one. A unit still open when the merge ran keeps the cycle; so does a repository still to merge.
func (f *Fold) roundOver() bool {
	return f.anyMerged() && !f.unitRuns() && len(f.runs) == 0 && !f.stillToMerge()
}

// nextRound opens a new cycle without a plan when a unit starts at m after the merge; true: it did.
func (f *Fold) nextRound(m mark) bool {
	if !f.roundOver() {
		return false
	}
	f.openCycle(m, false, "")
	return true
}

// openCycle begins a new cycle at m: through a new plan after an approval (planned), or through a unit started after
// the merge (not planned: no plan or plan check in it, the approval stands, no way back is counted: the course did
// not return to planning). A closing cycle whose merge is done is kept in Earlier first. turn is the one whose new
// commits open the cycle, "" when something else does (staleShells).
func (f *Fold) openCycle(m mark, planned bool, turn string) {
	f.closeCycle(m.seq)
	f.goW = nil // the owner's go was for the closing cycle's steps
	f.decisions = nil
	clear(f.refusals)
	// The gate the closing cycle kept sits in its Earlier entry now: the new one reads git as before.
	f.gateKept, f.pushedOk = nil, false
	f.cycleHeads = nil
	if f.git != nil {
		f.cycleHeads = make([]Git, 0, min(len(f.git), maxShipRepos))
		for _, g := range f.git[:min(len(f.git), maxShipRepos)] {
			f.cycleHeads = append(f.cycleHeads, Git{Repo: g.Repo, Head: g.Head})
		}
	}
	f.pushFailed, f.fixed = false, false
	f.planVersion, f.planWaiting = 0, false // a new cycle's plans count from 1
	if planned {
		f.approved = false
		for _, id := range []event.CourseStepId{event.CourseStepIdDeploy, event.CourseStepIdRelease,
			event.CourseStepIdMerge, event.CourseStepIdFixes, event.CourseStepIdCodeReview, event.CourseStepIdUnits} {
			if f.steps[id].state != event.CourseStatePending {
				f.back(id, event.CourseStepIdPlan)
				break
			}
		}
	}
	f.reset(event.CourseStepIdUnits, event.CourseStepIdCodeReview, event.CourseStepIdFixes,
		event.CourseStepIdMerge, event.CourseStepIdRelease, event.CourseStepIdDeploy)
	var kept []event.CourseStepId
	if planned {
		// The new plan has its own mock and check, or none: the old cycle's stamps say nothing about it. A mock or
		// check since the approval was made for this new plan (the orchestrator checks a plan before proposing it).
		for _, id := range []event.CourseStepId{event.CourseStepIdMock, event.CourseStepIdMockReview,
			event.CourseStepIdPlanCheck} {
			if s := f.steps[id]; !s.at.After(f.approvedAt) {
				f.reset(id)
				if id == event.CourseStepIdPlanCheck {
					f.checkTool, f.checkChild, f.checkOK, f.check = "", false, false, checkRead{}
				}
			} else {
				kept = append(kept, id)
			}
		}
	} else {
		// A round without a plan: the mock is still to come, if one comes; plan and check do not happen in it. A
		// plan proposed later in it leaves none and runs as usual.
		f.reset(event.CourseStepIdMock, event.CourseStepIdMockReview, event.CourseStepIdPlan,
			event.CourseStepIdPlanCheck)
		f.steps[event.CourseStepIdPlan].state = event.CourseStateNone
		f.steps[event.CourseStepIdPlanCheck].state = event.CourseStateNone
		f.checkTool, f.checkChild, f.checkOK, f.check = "", false, false, checkRead{}
		f.tried, f.tryCalls = false, nil
	}
	f.mockRan = slices.Contains(kept, event.CourseStepIdMock)
	f.newCycle(f.mockRan)
	f.reviewsNewCycle(slices.Contains(kept, event.CourseStepIdPlanCheck))
	f.acceptanceNewCycle()
	f.shipNewCycle()
	f.others = nil // a repository joins the new cycle with its next push, merge or release, or one going on (pushesGoOn)
	f.staleShells(turn, m.at)
	// A child of the old cycle that reports later counts for nothing here. A plan check kept above keeps its call or
	// session: its end still counts. An implementer stays one: a message hands it the new plan's units.
	f.unitsOpen, f.creates, f.children, f.review = map[string]bool{}, nil, map[string]bool{}, reviewRound{}
	clear(f.reviewers)
	f.sends = map[string]send{}
	// A message to a reviewer still out puts back no check of the old cycle's: its pass stands as counted.
	f.checkSends = map[string]checkWas{}
	f.forgetDeploys()
	f.runs, f.unitSeen = nil, false
	f.refusedFor = nil
	// The spans are the cycle's: those of a step kept above, begun since the approval, are the new plan's (an open
	// one too: a check still running ends later).
	approvedAt := f.approvedAt
	f.spans = slices.DeleteFunc(f.spans, func(s event.CourseSpan) bool {
		return !slices.Contains(kept, s.Step) || !s.At.After(approvedAt)
	})
	f.pushesGoOn()
}

// closeCycle keeps the closing cycle in Earlier when its merge is done; seq is where the next cycle begins. A cycle
// closed without a merge leaves nothing.
func (f *Fold) closeCycle(seq int) {
	if !f.anyMerged() {
		return
	}
	// Its summary is the first repository's, or the first other one's that merged when the first did not.
	mg, rel, pull, release := f.steps[event.CourseStepIdMerge], f.steps[event.CourseStepIdRelease], f.sh.pull, f.sh.release
	if mg.state != event.CourseStateDone {
		for _, o := range f.shown() {
			if o.merge.state == event.CourseStateDone {
				mg, rel, pull, release = &o.merge, &o.release, o.pull, o.rel
				break
			}
		}
	}
	e := event.CourseEarlier{Seq: seq, Pr: mg.pr}
	if pl := pull; pl != nil {
		if e.Pr == 0 {
			e.Pr = pl.Number
		}
		if pl.MergedAt != nil {
			e.MergedAt = timeAt(*pl.MergedAt)
		}
	}
	if e.MergedAt == nil && !mg.at.IsZero() {
		e.MergedAt = timeAt(mg.at)
	}
	if r := release; r != nil {
		e.Version = r.Version
		if rel.state == event.CourseStateDone {
			e.ReleasedAt = timeAt(r.At)
		}
	} else if rel.state == event.CourseStateDone && !rel.at.IsZero() {
		e.ReleasedAt = timeAt(rel.at)
	}
	// Its steps, as the strip showed them last (the gate as git last said), and where its passes began: only the
	// newest entry carries them, the ones before stay summaries.
	e.Steps = f.Steps(f.git)
	spans := f.Spans()
	e.Spans = spans[max(len(spans)-maxEarlierSpans, 0):]
	if len(e.Spans) == 0 {
		e.Spans = nil
	}
	if i := len(f.earlier) - 1; i >= 0 {
		f.earlier[i].Steps, f.earlier[i].Spans = nil, nil
	}
	f.earlier = append(f.earlier, e)
	if n := len(f.earlier) - maxEarlier; n > 0 {
		f.earlier = slices.Delete(f.earlier, 0, n)
	}
}

func timeAt(t time.Time) *time.Time { return &t }

// Earlier is the finished cycles before the current one, oldest first (nil: none).
func (f *Fold) Earlier() []event.CourseEarlier {
	if len(f.earlier) == 0 {
		return nil
	}
	out := slices.Clone(f.earlier) // the times are fresh copies, never written after
	last := &out[len(out)-1]
	last.Steps, last.Spans = slices.Clone(last.Steps), slices.Clone(last.Spans)
	return out
}
