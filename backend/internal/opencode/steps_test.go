package opencode

import (
	"slices"
	"testing"

	"github.com/trick77/flow/internal/event"
)

// ids is the ledger's step ids in order.
func (l *stepLedger) ids() []string {
	ids := make([]string, 0, len(l.steps))
	for _, s := range l.steps {
		ids = append(ids, s.id)
	}
	return ids
}

// A known step is replaced where it stands, a new one goes to the end, and one without an id is always new.
func TestStepLedger_put(t *testing.T) {
	t.Parallel()
	var l stepLedger
	if l.has("a") || l.has("") {
		t.Error("an empty ledger holds a step")
	}
	quarter, one := 0.25, 1.0
	for i, c := range []struct {
		id    string
		model string
		input int64
		cost  *float64
		isNew bool
	}{
		{"a", "p/x", 1, &quarter, true},
		{"b", "p/y", 2, nil, true},
		{"a", "p/z", 4, &one, false},
		{"", "p/y", 8, nil, true},
		{"", "p/y", 8, nil, true},
	} {
		if got := l.put(c.id, c.model, Tokens{Input: c.input}, c.cost); got != c.isNew {
			t.Errorf("put %d (%q): new %v, want %v", i, c.id, got, c.isNew)
		}
	}
	if want := []string{"a", "b", "", ""}; !slices.Equal(l.ids(), want) {
		t.Errorf("steps %q, want %q", l.ids(), want)
	}
	if !l.has("a") || !l.has("b") || l.has("") || l.has("c") {
		t.Error("has does not tell the ledger's ids")
	}
	sum := l.totals()
	if sum.steps != 4 || sum.usage.InputTokens != 22 || sum.cost != 1 {
		t.Errorf("totals %+v, want 4 steps, input 22, cost 1", sum)
	}
	want := []modelTotal{{model: "p/z", usage: event.Usage{InputTokens: 4}, cost: 1, costed: true},
		{model: "p/y", usage: event.Usage{InputTokens: 18}}}
	if !slices.Equal(sum.models, want) {
		t.Errorf("models %+v, want %+v", sum.models, want)
	}
}

// The totals add up over the steps and per model, in the order the models first appeared. A model without any reported
// cost is told from one that cost nothing.
func TestStepLedger_totals(t *testing.T) {
	t.Parallel()
	var l stepLedger
	if sum := l.totals(); sum.steps != 0 || sum.usage != (event.Usage{}) || sum.cost != 0 || len(sum.models) != 0 {
		t.Errorf("an empty ledger's totals %+v", sum)
	}
	var tokens Tokens
	tokens.Input, tokens.Output, tokens.Reasoning, tokens.Cache.Read, tokens.Cache.Write = 1, 2, 3, 4, 5
	zero, half := 0.0, 0.5
	l.put("a", "p/none", tokens, nil)
	l.put("b", "p/free", tokens, &zero)
	l.put("c", "p/paid", tokens, nil)
	l.put("d", "p/none", tokens, nil)
	l.put("e", "p/paid", tokens, &half)
	once := event.Usage{InputTokens: 1, OutputTokens: 5, CacheReadTokens: 4, CacheWriteTokens: 5}
	twice := event.Usage{InputTokens: 2, OutputTokens: 10, CacheReadTokens: 8, CacheWriteTokens: 10}
	sum := l.totals()
	all := event.Usage{InputTokens: 5, OutputTokens: 25, CacheReadTokens: 20, CacheWriteTokens: 25}
	if sum.steps != 5 || sum.usage != all || sum.cost != 0.5 {
		t.Errorf("totals %+v, want 5 steps, usage %+v, cost 0.5", sum, all)
	}
	want := []modelTotal{{model: "p/none", usage: twice}, {model: "p/free", usage: once, costed: true},
		{model: "p/paid", usage: twice, cost: 0.5, costed: true}}
	if !slices.Equal(sum.models, want) {
		t.Errorf("models %+v, want %+v", sum.models, want)
	}
}

// Only the steps new since the last move are handed on, and a step another ledger brings too counts once.
func TestStepLedger_moveNew(t *testing.T) {
	t.Parallel()
	var from, other, to stepLedger
	from.put("a", "p/x", Tokens{Input: 1}, nil)
	from.put("b", "p/x", Tokens{Input: 2}, nil)
	other.put("b", "p/x", Tokens{Input: 2}, nil)
	if !from.hasNew() {
		t.Error("nothing new before the first move")
	}
	from.moveNew(&to)
	from.moveNew(&to)
	other.moveNew(&to)
	if sum := to.totals(); sum.steps != 2 || sum.usage.InputTokens != 3 {
		t.Errorf("totals %+v, want 2 steps, input 3", sum)
	}

	// The steps handed on stay known: the same one again brings nothing new, not even into an empty ledger.
	from.put("a", "p/x", Tokens{Input: 1}, nil)
	if from.hasNew() {
		t.Error("a known step is new again")
	}
	from.put("c", "p/x", Tokens{Input: 4}, nil)
	var next stepLedger
	from.moveNew(&next)
	if !slices.Equal(next.ids(), []string{"c"}) {
		t.Errorf("handed on %q, want only the new step", next.ids())
	}
}
