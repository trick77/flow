package adapterkit_test

import (
	"slices"
	"testing"

	"github.com/trick77/flow/internal/adapterkit"
	"github.com/trick77/flow/internal/event"
)

// Wake is readable after pushes; Take hands the commands in order.
func TestQueue(t *testing.T) {
	q := adapterkit.NewQueue()
	q.Push(event.Command{ID: "1"})
	q.Push(event.Command{ID: "2"})
	select {
	case <-q.Wake():
	default:
		t.Fatal("Wake not readable after a push")
	}
	var ids []string
	for _, c := range q.Take() {
		ids = append(ids, c.ID)
	}
	if !slices.Equal(ids, []string{"1", "2"}) {
		t.Fatalf("Take returned %v", ids)
	}
}

func TestTurnEndedKeepsTheCodeUnlessInterrupted(t *testing.T) {
	for _, tc := range []struct {
		outcome event.TurnOutcome
		want    string
	}{
		{event.TurnOutcomeError, adapterkit.CodeExited},
		{event.TurnOutcomeInterrupted, ""},
	} {
		d := adapterkit.TurnEnded(tc.outcome, adapterkit.CodeExited)
		p, err := event.Event{Kind: d.Kind, Data: d.Data}.Payload()
		if err != nil {
			t.Fatalf("payload does not decode as %s: %v", d.Kind, err)
		}
		te, ok := p.(*event.TurnEnded)
		if !ok || te.Outcome != tc.outcome || te.ErrorCode != tc.want {
			t.Fatalf("%s: payload %+v, want code %q", tc.outcome, p, tc.want)
		}
	}
}
