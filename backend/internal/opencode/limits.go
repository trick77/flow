package opencode

import (
	"context"
	"log/slog"
	"maps"

	"github.com/trick77/ship/kit/logging"
)

// modelLimits is what a run knows of the server's model limits, and what it still asks for. The run's loop owns it:
// only the read itself runs off the loop, and its answer comes back through answers, which the loop hands to answered.
// The zero value knows no limit and must not be asked.
type modelLimits struct {
	ctx  context.Context
	log  *slog.Logger
	read func(context.Context) (map[string]int64, error)
	// known is the context limit of each model the server lists (Client.ModelLimits), by "<providerID>/<modelID>"; nil
	// until the first answer.
	known map[string]int64
	// answers brings each read's answer back into the loop; busy is a read in flight.
	answers chan limitsAnswer
	busy    bool
	// asked are the models a step of the open turn named that known lacked, asked for once each per turn. wanted are
	// those named while a read was in flight: the ones a good answer still lacks are asked for together with one read,
	// dropped on a failed answer. newTurn clears both.
	asked  map[string]bool
	wanted map[string]bool
	// logged: a failed read was logged; the limit just stays unknown.
	logged bool
}

// limitsAnswer is how a read of the limits returned; model is the model it was asked for, "" for the run's first.
type limitsAnswer struct {
	model  string
	limits map[string]int64
	err    error
}

// newModelLimits returns the limits read reads; ctx is the run's, whose end ends a read in flight.
func newModelLimits(ctx context.Context, log *slog.Logger,
	read func(context.Context) (map[string]int64, error)) modelLimits {
	return modelLimits{ctx: ctx, log: log, read: read, answers: make(chan limitsAnswer, 1)}
}

// ask reads the limits in the background, for model ("" for the run's first read): the answer comes back into the loop
// (answered), which never waits for it.
func (l *modelLimits) ask(model string) {
	l.busy = true
	ctx, read, answers := l.ctx, l.read, l.answers
	go func() {
		limits, err := read(ctx)
		select {
		case answers <- limitsAnswer{model: model, limits: limits, err: err}:
		case <-ctx.Done(): // the host stops: the loop reads no more
		}
	}()
}

// answered takes a read's answer in and reports whether it was a good one, after which a context value that went out
// without its limit may have one (run.lateLimit). A failure is logged once a run and leaves the limits unknown: the
// context window is then reported without one. The models steps named while the read was in flight (wanted) that the
// answer still lacks are all asked for with one read, whose answer is the whole list: each counts as asked for the
// turn. A failure drops them and asks nothing, so the server is not called again at once: the next step on such a
// model asks.
func (l *modelLimits) answered(a limitsAnswer) bool {
	l.busy = false
	if a.err != nil {
		if !l.logged && l.ctx.Err() == nil {
			l.log.Warn("opencode model limits not read", logging.Err(a.err))
			l.logged = true
		}
		l.wanted = nil
		return false
	}
	if l.known == nil {
		l.known = map[string]int64{}
	}
	maps.Copy(l.known, a.limits)
	ask := ""
	for model := range l.wanted {
		if _, ok := l.known[model]; ok || l.asked[model] {
			continue
		}
		l.markAsked(model)
		ask = model
	}
	l.wanted = nil
	if ask != "" {
		l.ask(ask)
	}
	return true
}

// want asks for the limits again when a step (a frame or the record) runs on a model they lack (the server may have
// learned it since): at most once per model and turn, whatever the answer (newTurn clears the asks), and not while a
// read is in flight, whose answer may hold it: a good answer that does not asks for it then (wanted).
func (l *modelLimits) want(model string) {
	if model == "" || l.asked[model] {
		return
	}
	if _, ok := l.known[model]; ok {
		return
	}
	if l.busy {
		if l.wanted == nil {
			l.wanted = map[string]bool{}
		}
		l.wanted[model] = true
		return
	}
	l.markAsked(model)
	l.ask(model)
}

func (l *modelLimits) markAsked(model string) {
	if l.asked == nil {
		l.asked = map[string]bool{}
	}
	l.asked[model] = true
}

// of is the context limit of model, 0 when unknown.
func (l *modelLimits) of(model string) int64 { return l.known[model] }

// newTurn forgets what the last turn asked for: a model that was missing, or whose ask failed, is asked for once more
// in the new turn.
func (l *modelLimits) newTurn() {
	l.asked = nil
	l.wanted = nil
}
