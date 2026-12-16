package course

import "github.com/trick77/flow/internal/event"

// PlanChecked reports whether a plan check pass began in the current cycle: a plan-reviewer subagent call, a
// create_session with role plan-reviewer or a delivered message to a review session. A pass counts as begun however
// it ended (failed, hung, objections); a call refused or not delivered counted none (checkUndone). After an approval
// the approved plan's passes count no more: until the next pass begins, the next proposal is unchecked (the step's
// count is reset lazily, by checkStarted or openCycle, so the approval time decides here). A fact for the spec guard's
// ExitPlanMode hook (host op plan_check), not a judgement of the check.
func (f *Fold) PlanChecked() bool {
	s := f.steps[event.CourseStepIdPlanCheck]
	if s == nil || s.count == 0 {
		return false
	}
	return !f.approved || s.at.After(f.approvedAt)
}
