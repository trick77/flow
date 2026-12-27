package course

// PlanChecked reports whether a spec session's plan reviewer session call ended in the current cycle, whatever its
// outcome: a create_session with role plan-reviewer or a send_message to its review session, ended ok or not, or
// still open when its turn ended. The agent tried the check and the try is over; whether it checked anything the
// plan check step shows (missing, unread), and the role text governs a retry or asking the owner. A call in flight
// counts not yet, an Agent plan-reviewer call never (a spec session defines no such subagent). The plan's approval
// resets it: the next proposal needs an attempt of its own; a rejection keeps it. Always false outside a spec
// course. A fact for the spec guard's ExitPlanMode hook (host op plan_check), not a judgement of the check.
func (f *Fold) PlanChecked() bool { return f.tried }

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
