package opencode

import (
	"slices"

	"github.com/trick77/flow/internal/event"
)

// stepLedger is the steps a turn counts, each once by its id (the step's assistant message), in the order they first
// appeared. The stream and the message list bring the same steps, in any order and more than once, so the sums are
// computed from the steps (totals) and never kept beside them.
type stepLedger struct {
	steps []step
	// at is each id's place in steps.
	at map[string]int
	// moved is how many of the steps moveNew handed on already: a new step only ever goes to the end.
	moved int
}

// step is one model step: the model it ran on, empty when none was known, its tokens and its cost, nil when the
// provider reported none.
type step struct {
	id    string
	model string
	usage event.Usage
	cost  *float64
}

// put takes a step in and reports whether it is new: a known id's step is replaced where it stands. A step without an
// id is appended every time, as nothing tells it from another.
func (l *stepLedger) put(id, model string, tokens Tokens, cost *float64) (isNew bool) {
	return l.putStep(step{id: id, model: model, usage: stepUsage(tokens), cost: cost})
}

func (l *stepLedger) putStep(s step) (isNew bool) {
	if i, ok := l.at[s.id]; ok {
		l.steps[i] = s
		return false
	}
	if s.id != "" {
		if l.at == nil {
			l.at = map[string]int{}
		}
		l.at[s.id] = len(l.steps)
	}
	l.steps = append(l.steps, s)
	return true
}

// has reports whether the ledger holds the step with this id.
func (l *stepLedger) has(id string) bool {
	_, ok := l.at[id]
	return ok
}

// hasNew reports whether there are steps moveNew did not hand on yet.
func (l *stepLedger) hasNew() bool { return l.moved < len(l.steps) }

// moveNew hands the steps that are new since the last call on to dst. They stay known here, so one that comes again
// is not handed on a second time.
func (l *stepLedger) moveNew(dst *stepLedger) {
	for _, s := range l.steps[l.moved:] {
		dst.putStep(s)
	}
	l.moved = len(l.steps)
}

// stepTotals is the sums over a ledger's steps; models holds the same sums per model, in the order the models first
// appeared.
type stepTotals struct {
	usage  event.Usage
	cost   float64
	steps  int
	models []modelTotal
}

// modelTotal is one model's share of the totals: the tokens and cost of the steps that ran on it. A model no step
// named is the entry with an empty model, which the turn's final model takes over when it lists its models. costed is
// whether any of the model's steps reported a cost: a model the provider reported none for carries no cost at all, and
// that is not the same as a cost of zero.
type modelTotal struct {
	model  string
	usage  event.Usage
	cost   float64
	costed bool
}

// totals sums up every step the ledger holds. A step without a cost adds nothing to either cost.
func (l *stepLedger) totals() stepTotals {
	sum := stepTotals{steps: len(l.steps)}
	for _, s := range l.steps {
		i := slices.IndexFunc(sum.models, func(m modelTotal) bool { return m.model == s.model })
		if i < 0 {
			i = len(sum.models)
			sum.models = append(sum.models, modelTotal{model: s.model})
		}
		m := &sum.models[i]
		addUsage(&sum.usage, s.usage)
		addUsage(&m.usage, s.usage)
		if s.cost != nil {
			sum.cost += *s.cost
			m.cost += *s.cost
			m.costed = true
		}
	}
	return sum
}
