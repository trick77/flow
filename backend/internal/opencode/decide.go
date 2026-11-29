package opencode

import "github.com/trick77/flow/internal/event"

// evidence is what the adapter knows about a turn with background subagents at one moment.
type evidence struct {
	executing  bool              // the session itself executes
	running    bool              // some owned session (a subagent at any depth) executes
	reportOpen bool              // a report for the session is queued or being answered
	reportOwed bool              // a subagent that reports ended and its report has not been queued (and was not given up)
	stopped    bool              // the owner stopped the turn
	ended      bool              // an execution end of this turn was seen (a frame or the record)
	outcome    event.TurnOutcome // the last such end's outcome
	code       string            // and its error code
}

// verdict is what decide says about a turn with background subagents.
type verdict int // hold, end, notRun

const (
	// hold: something of the turn runs or still waits for a report, so the turn stays open.
	hold verdict = iota
	// end: nothing holds it and an execution of it ended, so it ends with that end's outcome.
	end
	// notRun: nothing holds it and no end of it was ever seen, so it ends as one whose execution ran unseen.
	notRun
)

// decide says whether the turn is over. Nothing else ends a turn with subagents: the frames that arrive, the waits
// that run out and the checks against the server all ask it, so a turn the server is about to answer and a turn it
// restarted over are weighed alike. A turn outlives an execution of it, so no execution's end is the turn's on its own:
// what holds it is what it started, what it is still owed for that, and the owner's stop.
func decide(e evidence) (v verdict, outcome event.TurnOutcome, code string) {
	if e.executing || e.running || e.reportOpen || e.reportOwed {
		return hold, "", ""
	}
	if e.stopped {
		// The owner's stop is what the turn ends as, whatever the last execution's own end said.
		return end, event.TurnOutcomeInterrupted, ""
	}
	if e.ended {
		return end, e.outcome, e.code
	}
	return notRun, "", ""
}
