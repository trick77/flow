package e2e

import (
	"testing"

	"github.com/trick77/flow/internal/event"
)

// One message, one scripted answer: the parts start, talk and end the turn.
func TestTurn(t *testing.T) {
	fixedOnly(t)
	const answer = "The scripted answer."
	m := newModel(t, func(r request) ([]block, bool) {
		return text(answer), r.has("Bash") && r.said("Say something.")
	})
	r := newRig(t, m.URL, nil)
	r.start()
	r.say("Say something.")
	r.wait("the turn's end", func() bool { return r.count(event.KindTurnEnded) == 1 })
	var end event.TurnEnded
	r.last(event.KindTurnEnded, &end)
	var got event.AssistantText
	r.last(event.KindAssistantText, &got)
	if end.Outcome != event.TurnOutcomeCompleted || got.Text != answer {
		r.dump()
		t.Errorf("turn %+v, answer %q", end, got.Text)
	}
	for _, u := range m.unanswered() {
		t.Errorf("no scripted answer for: %s", u)
	}
	for _, s := range m.requests() {
		t.Log(s)
	}
}
