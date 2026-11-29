package opencode

import (
	"testing"

	"github.com/trick77/flow/internal/event"
)

// decide is the one answer to whether a turn with background subagents is over: every trigger asks it, so the cases
// below are the moments the adapter used to weigh apart from each other.
func TestDecide(t *testing.T) {
	tests := []struct {
		scenario string
		e        evidence
		want     verdict
		outcome  event.TurnOutcome
		code     string
	}{
		{
			scenario: "the session itself executes",
			e:        evidence{executing: true},
			want:     hold,
		},
		{
			scenario: "the session executes again after the owner stopped the turn",
			e: evidence{executing: true, stopped: true, ended: true,
				outcome: event.TurnOutcomeCompleted},
			want: hold,
		},
		{
			scenario: "a direct child works",
			e:        evidence{running: true, ended: true, outcome: event.TurnOutcomeCompleted},
			want:     hold,
		},
		{
			scenario: "a grandchild works under a child that no longer does",
			e:        evidence{running: true, ended: true, outcome: event.TurnOutcomeInterrupted},
			want:     hold,
		},
		{
			scenario: "a report is queued and waits to be delivered",
			e:        evidence{reportOpen: true, ended: true, outcome: event.TurnOutcomeCompleted},
			want:     hold,
		},
		{
			scenario: "a report is being answered",
			e:        evidence{reportOpen: true},
			want:     hold,
		},
		{
			scenario: "a child ended and its report is not queued yet",
			e:        evidence{reportOwed: true, ended: true, outcome: event.TurnOutcomeCompleted},
			want:     hold,
		},
		{
			scenario: "a child ended and the server has not started the parent yet",
			e:        evidence{reportOwed: true},
			want:     hold,
		},
		{
			scenario: "the session ended and nothing else runs",
			e:        evidence{ended: true, outcome: event.TurnOutcomeCompleted},
			want:     end,
			outcome:  event.TurnOutcomeCompleted,
		},
		{
			scenario: "the session failed and nothing else runs",
			e:        evidence{ended: true, outcome: event.TurnOutcomeError, code: "provider_error"},
			want:     end,
			outcome:  event.TurnOutcomeError,
			code:     "provider_error",
		},
		{
			scenario: "nothing runs, an end was seen and a report was given up",
			e:        evidence{ended: true, outcome: event.TurnOutcomeCompleted},
			want:     end,
			outcome:  event.TurnOutcomeCompleted,
		},
		{
			scenario: "nothing runs, the last execution was interrupted and a report was given up",
			e:        evidence{ended: true, outcome: event.TurnOutcomeInterrupted},
			want:     end,
			outcome:  event.TurnOutcomeInterrupted,
		},
		{
			scenario: "the owner stopped the turn with a report queued",
			e: evidence{stopped: true, reportOpen: true, ended: true,
				outcome: event.TurnOutcomeCompleted},
			want: hold,
		},
		{
			scenario: "the owner stopped the turn, everything quiet, the last end said completed",
			e:        evidence{stopped: true, ended: true, outcome: event.TurnOutcomeCompleted},
			want:     end,
			outcome:  event.TurnOutcomeInterrupted,
		},
		{
			scenario: "the owner stopped a turn that never ended",
			e:        evidence{stopped: true},
			want:     end,
			outcome:  event.TurnOutcomeInterrupted,
		},
		{
			scenario: "the server restarted over a working parent and child: nothing runs and no end was seen",
			e:        evidence{},
			want:     notRun,
		},
	}
	for _, tc := range tests {
		t.Run(tc.scenario, func(t *testing.T) {
			v, outcome, code := decide(tc.e)
			if v != tc.want {
				t.Fatalf("decide(%+v) = %v, want %v", tc.e, v, tc.want)
			}
			if outcome != tc.outcome || code != tc.code {
				t.Errorf("decide(%+v) ended %s/%q, want %s/%q", tc.e, outcome, code, tc.outcome, tc.code)
			}
		})
	}
}
