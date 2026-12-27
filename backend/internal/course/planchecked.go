package course

import (
	"slices"
	"strconv"

	"github.com/trick77/flow/internal/event"
)

// PlanChecked reports whether a spec session's plan reviewer session call ended in the current cycle, whatever its
// outcome: a create_session with role plan-reviewer or a send_message to its review session, ended ok or not, or
// still open when its turn ended. The agent tried the check and the try is over; whether it checked anything the
// plan check step shows (missing, unread), and the role text governs a retry or asking the owner. A call in flight
// counts not yet, an Agent plan-reviewer call never (a spec session defines no such subagent). The plan's approval
// resets it: the next proposal needs an attempt of its own; a rejection keeps it. Always false outside a spec
// course. A fact for the spec guard's ExitPlanMode hook (host op plan_check), not a judgement of the check.
func (f *Fold) PlanChecked() bool { return f.tried }

// Unrated names the objections of a spec session's plan check still without the plan writer's verdict, each as a
// VERDICTS line names it: "<review session> <k>", just "<k>" for a subagent's. Only those such a line can reach
// (judgedPass): one it cannot would hold the plan for good. None of a check from before the latest approval: a reviewer
// call that failed since puts that check back (checkUndone), but the owner approved the plan it read. Never nil: the
// host's answer says [], not null.
func (f *Fold) Unrated() []string {
	out := []string{}
	if !f.spec || f.approved && !f.steps[event.CourseStepIdPlanCheck].at.After(f.approvedAt) {
		return out
	}
	nth := map[string]int{} // per reviewer, its objections of that pass so far
	for _, o := range f.rv.objections {
		if pass, ok := f.judgedPass(o.by); !ok || o.Pass != pass {
			continue
		}
		nth[o.by]++
		if o.Verdict != "" {
			continue
		}
		ref := strconv.Itoa(nth[o.by])
		if o.by != "" {
			ref = o.by + " " + ref
		}
		out = append(out, ref)
	}
	return out
}

// Started reports whether main-thread tool call tool began and has not ended: what the agent wrote before it is folded.
func (f *Fold) Started(tool string) bool {
	return tool != "" && slices.ContainsFunc(f.starts, func(s started) bool { return s.tool == tool })
}

// tryCall notes a spec session's plan reviewer session call that began (PlanChecked counts it once it ends).
func (f *Fold) tryCall(tool string) {
	if !f.spec || tool == "" {
		return
	}
	if f.tryCalls == nil {
		f.tryCalls = map[string]bool{}
	}
	f.tryCalls[tool] = true
}
