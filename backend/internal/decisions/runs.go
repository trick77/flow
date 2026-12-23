package decisions

import (
	"context"

	"github.com/trick77/flow/internal/decide"
)

// runLeftOpen is the question about a scheduled run's report, and the task its calls are metered under.
var runLeftOpen = decide.Question{Name: "run_left_open", Instructions: "The text is the one sentence a coding agent " +
	"reported at the end of an unattended scheduled run. " +
	"Does it say that something the agent set out to do in this run stayed undone because it was blocked, refused, " +
	"failed or got no answer in time? " +
	"Yes: an update, merge, release, deploy or fix the agent tried or wanted to make did not happen, even if other " +
	"work of the run succeeded or the sentence starts by saying that nothing changed. " +
	"No: there was nothing to do, everything was already current, or the work was done. " +
	"No: what is still open belongs to someone else or to another automation that handles it, for example pull " +
	"requests left to a CI job or not assigned to the agent. " +
	"No: a check could not be made, or an unrelated failure was only noticed."}

// runThreshold is the probability from which a run counts as having left something undone.
const runThreshold = 0.85

// RunLeftOpen asks the decision model whether the sentence a scheduled run's agent reported leaves something of the run
// undone. A refusal is a no with probability 0.
func RunLeftOpen(ctx context.Context, m Asker, sessionID, projectID, summary string) (open bool, probability float64,
	err error) {
	a, err := m.Ask(ctx, runLeftOpen.Name, sessionID, projectID, runLeftOpen, summary)
	if err != nil || a.Refused {
		return false, 0, err
	}
	return a.Probability >= runThreshold, a.Probability, nil
}
