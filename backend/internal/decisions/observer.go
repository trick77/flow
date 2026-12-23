// Package decisions reads the agent's final reply at the end of a turn that ends with a question (closingQuestion)
// with the decision model (internal/decide): does it call for the owner (questions; docs/course.md, "Course
// decisions"). A sure yes marks the session
// as asking the owner (AsksOwner); every answer is kept, to check the model against the texts it read.
package decisions

import (
	"context"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/trick77/flow/internal/decide"
	"github.com/trick77/flow/internal/event"
	"github.com/trick77/flow/internal/metering"
)

// Info is what the observer needs of a session's row.
type Info struct {
	// Kind is spec or build ("" reads as build).
	Kind string
	// Worker: started by another session (a parent): its replies reach its parent, never the owner.
	Worker bool
}

// Asker puts a question to the decision model; *decide.Client is one.
type Asker interface {
	Ask(ctx context.Context, task, sessionID, projectID string, q decide.Question, input string) (decide.Answer, error)
}

// queueLen bounds the questions waiting for the model: a follower catching up on a backlog asks in a burst, and a
// question past the bound is dropped (recorded failed, "dropped") rather than holding the follower.
const queueLen = 64

// workers is how many questions are asked at once.
const workers = 2

// forgetEvery is how often the observer blanks inputs older than TextDays; also once at start.
const forgetEvery = 24 * time.Hour

// askTimeout bounds the reading of one reply, all its questions together.
const askTimeout = 60 * time.Second

// Observer is a sessions.Meter: it reads each event of a session's log and asks at the end of a turn. Observe never
// fails and never waits on the model. Run asks the queued questions.
type Observer struct {
	Store Store
	// Asker is nil without the decision model's key: Run then only looks after the rows there are, and the observer
	// belongs in no Meters, since nothing would take its questions off the queue.
	Asker  Asker
	Lookup func(ctx context.Context, id string) (Info, error)
	Log    *slog.Logger
	// AsksOwner is told that the reply a turn ended with leaves something to the owner; seq is that turn.ended's.
	// Optional, set before Start.
	AsksOwner func(ctx context.Context, sessionID string, seq int64)
	// Now is the clock; time.Now by default.
	Now func() time.Time

	once  sync.Once
	queue chan job
	runs  sync.WaitGroup

	mu   sync.Mutex
	live map[string]*state
}

// job is one question to ask.
type job struct {
	id        int64
	sessionID string
	projectID string
	seq       int64
	input     string
}

// state is what the observer keeps of a followed session, from Observe until Forget; a server restart rebuilds it
// from the row and the events that follow.
type state struct {
	info Info
	// text is the turn's last assistant text, the final reply once the turn ends.
	text string
	// seq is the last event taken in: the follower hands an event on again after a failed pass, and an earlier one
	// taken twice would overwrite the text of the turn now open.
	seq int64
}

func (o *Observer) now() time.Time {
	if o.Now != nil {
		return o.Now()
	}
	return time.Now()
}

func (o *Observer) logger() *slog.Logger {
	if o.Log != nil {
		return o.Log
	}
	return slog.Default()
}

func (o *Observer) init() {
	o.once.Do(func() {
		o.queue = make(chan job, queueLen)
		o.live = map[string]*state{}
		// Before this process asks anything, every pending row is an earlier one's: its queue and its calls ended
		// with it, so no answer will come.
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if n, err := o.Store.Interrupt(ctx, o.now()); err != nil {
			o.logger().Warn("decisions: closing an earlier run's pending questions", "err", err)
		} else if n > 0 {
			o.logger().Info("decisions: an earlier run's pending questions closed", "count", n)
		}
	})
}

// Start runs Run in the background; Wait waits for it to return.
func (o *Observer) Start(ctx context.Context) {
	o.runs.Go(func() { o.Run(ctx) })
}

// Run closes an earlier run's pending questions, blanks old inputs daily and, with an Asker, asks the queued
// questions, until ctx ends.
func (o *Observer) Run(ctx context.Context) {
	o.init()
	var wg sync.WaitGroup
	wg.Go(func() {
		t := time.NewTicker(forgetEvery)
		defer t.Stop()
		for {
			o.forget(ctx)
			select {
			case <-ctx.Done():
				return
			case <-t.C:
			}
		}
	})
	if o.Asker != nil {
		for range workers {
			wg.Go(func() {
				for {
					select {
					case <-ctx.Done():
						return
					case j := <-o.queue:
						o.ask(ctx, j)
					}
				}
			})
		}
	}
	wg.Wait()
}

// Wait returns once Start's Run has returned: no question is asked or recorded after it.
func (o *Observer) Wait() { o.runs.Wait() }

// forget blanks the inputs older than TextDays.
func (o *Observer) forget(ctx context.Context) {
	n, err := o.Store.Forget(ctx, o.now().AddDate(0, 0, -TextDays))
	switch {
	case err != nil && ctx.Err() == nil:
		o.logger().Warn("decisions: forgetting old texts", "err", err)
	case n > 0:
		o.logger().Info("decisions: old texts forgotten", "count", n)
	}
}

// ask puts j to the model, records the answer and tells AsksOwner of a sure yes.
func (o *Observer) ask(ctx context.Context, j job) {
	actx, cancel := context.WithTimeout(ctx, askTimeout)
	defer cancel()
	a, err := read(actx, o.Asker, j.sessionID, j.projectID, j.input)
	if ctx.Err() != nil {
		return
	}
	at := o.now()
	if err != nil {
		class := "error"
		if actx.Err() != nil {
			class = "timeout"
		}
		if ferr := o.Store.Fail(ctx, j.id, class, at); ferr != nil {
			o.logger().Warn("decisions: recording a failed question", "id", j.id, "err", ferr)
		}
		return
	}
	d := Decision{ID: j.id, Refused: a.Refused, AnsweredAt: &at}
	if !a.Refused {
		d.Probability = &a.Probability
	}
	if err := o.Store.Answer(ctx, d); err != nil {
		o.logger().Warn("decisions: recording an answer", "id", j.id, "err", err)
	}
	if !a.Refused && a.Probability >= threshold && o.AsksOwner != nil {
		o.AsksOwner(ctx, j.sessionID, j.seq)
	}
}

// Forget implements sessions.Meter.
func (o *Observer) Forget(sessionID string) {
	o.init()
	o.mu.Lock()
	defer o.mu.Unlock()
	delete(o.live, sessionID)
}

// Observe implements sessions.Meter. It never returns an error: a fault here must not hold the follower.
func (o *Observer) Observe(ctx context.Context, se metering.Session, e event.Event) error {
	if e.Seq <= 0 {
		return nil
	}
	switch e.Kind {
	case event.KindTurnStarted, event.KindAssistantText, event.KindTurnEnded:
	default:
		return nil
	}
	p, err := e.Payload()
	if err != nil {
		return nil //nolint:nilerr // a broken payload asks nothing
	}
	o.init()
	st := o.state(ctx, se.ID)
	if st == nil || st.info.Worker {
		return nil
	}
	if reply := o.apply(st, e, p); closingQuestion(reply) {
		o.begin(ctx, st.info, se, e, reply)
	}
	return nil
}

// state is the session's, looked up on its first event; nil when its row cannot be read now (asked again at its next
// event).
func (o *Observer) state(ctx context.Context, id string) *state {
	o.mu.Lock()
	st, ok := o.live[id]
	o.mu.Unlock()
	if ok {
		return st
	}
	info, err := o.Lookup(ctx, id)
	if err != nil {
		if ctx.Err() == nil {
			o.logger().Debug("decisions: reading the session", "session", id, "err", err)
		}
		return nil
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	if cur, ok := o.live[id]; ok {
		return cur
	}
	st = &state{info: info}
	o.live[id] = st
	return st
}

// apply takes e into st and returns the final reply of the turn e ends, "" when it ends none or one without a text.
func (o *Observer) apply(st *state, e event.Event, p any) string {
	o.mu.Lock()
	defer o.mu.Unlock()
	if e.Seq <= st.seq {
		return ""
	}
	st.seq = e.Seq
	var reply string
	switch p := p.(type) {
	case *event.TurnStarted:
		st.text = ""
	case *event.AssistantText:
		// A subagent's text (parentTool set) is not the session's reply.
		if t := strings.TrimSpace(p.Text); t != "" && e.ParentTool == "" {
			st.text = t
		}
	case *event.TurnEnded:
		reply, st.text = st.text, ""
	}
	return reply
}

// begin records the question about reply as pending and queues it; one the event already asked (a replay) is not
// asked again.
func (o *Observer) begin(ctx context.Context, info Info, se metering.Session, e event.Event, reply string) {
	kind := "build"
	if info.Kind == "spec" {
		kind = "spec"
	}
	id, added, err := o.Store.Ask(ctx, Decision{ProjectID: se.ProjectID, SessionID: se.ID, Seq: e.Seq, Kind: kind,
		Input: decide.Text(reply), AskedAt: e.TS})
	if err != nil {
		if ctx.Err() == nil {
			o.logger().Warn("decisions: recording a question", "session", se.ID, "seq", e.Seq, "err", err)
		}
		return
	}
	if !added {
		return
	}
	select {
	case o.queue <- job{id: id, sessionID: se.ID, projectID: se.ProjectID, seq: e.Seq, input: reply}:
	default:
		if err := o.Store.Fail(ctx, id, "dropped", o.now()); err != nil && ctx.Err() == nil {
			o.logger().Warn("decisions: recording a dropped question", "id", id, "err", err)
		}
	}
}
