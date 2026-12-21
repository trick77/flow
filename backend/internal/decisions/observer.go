// Package decisions is the course's shadow phase (docs/architecture.md, "Course decisions"): at the transitions free
// text decides, Flow asks the decision model (internal/decide), records the transition it would take
// (internal/coursemachine) and what the agent did, and steers nothing. The pairs calibrate the thresholds before
// Flow takes the transitions itself. One answer shows already: a reply that leaves something to the owner (AsksOwner).
package decisions

import (
	"context"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/trick77/flow/internal/adapterkit"
	"github.com/trick77/flow/internal/coursemachine"
	"github.com/trick77/flow/internal/decide"
	"github.com/trick77/flow/internal/event"
	"github.com/trick77/flow/internal/metering"
)

// Info is what the observer needs of a session's row.
type Info struct {
	// Kind is spec or build ("" reads as build).
	Kind string
	// FromSpec: a build started from an approved spec session.
	FromSpec bool
	// Worker: started by another session (a parent): its reports reach its parent, its course is none.
	Worker bool
	// Course is the last course.updated's data as stored on the row, "" for none.
	Course string
	// RevisionOf is the build session whose spec this spec session revises, "" for none.
	RevisionOf string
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

// maxPending bounds the decisions a session keeps waiting for an act: one whose act never shows (a unit report the
// course never answers) must not pile up for the session's life.
const maxPending = 32

// askTimeout bounds one question.
const askTimeout = 60 * time.Second

// Observer is a sessions.Meter: it reads each event of a session's log and asks at the transitions. Observe never
// fails and never waits on the model. Run asks the queued questions.
type Observer struct {
	Store  Store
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
	q         coursemachine.Question
	input     string
	facts     coursemachine.Facts
}

// state is what the observer keeps of a followed session, from Observe until Forget; a server restart rebuilds it
// from the row and the events that follow (decisions pending then never learn their act).
type state struct {
	info   Info
	course *event.CourseUpdated
	// text is the turn's last assistant text, the final reply once the turn ends.
	text string
	// implementers are the open implementer runs, by tool id.
	implementers map[string]*run
	pending      []pend
	// asked is the latest question dialog, for the words its answer stands for.
	asked *event.QuestionAsked
	// mockAnswered is the latest mock round the owner has answered: a later dialog in it is about something else.
	mockAnswered int
	// seq is the last event taken in: the follower hands an event on again after a failed pass, and one taken twice
	// would act on the decision it asked itself.
	seq int64
}

// pend is an asked decision waiting for what the agent does.
type pend struct {
	id   int64
	q    coursemachine.Question
	base snapshot
}

// snapshot is the course at the ask, to tell what moved since.
type snapshot struct {
	// units are the course's unit ids: a new one is a unit started (the list keeps 64 and a cycle clears it, so its
	// length says nothing).
	units     map[string]bool
	mockRound int
	planState event.CourseState
	planRound int
	// reviewRound counts the code review's passes begun: a round up, or a pending one begun, is a review started.
	reviewRound int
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

// Run asks the queued questions until ctx ends.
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
	wg.Wait()
}

// Wait returns once Start's Run has returned: no question is asked or recorded after it.
func (o *Observer) Wait() { o.runs.Wait() }

// ask puts j to the model and records the answer and the expected transition.
func (o *Observer) ask(ctx context.Context, j job) {
	actx, cancel := context.WithTimeout(ctx, askTimeout)
	defer cancel()
	q := decide.Question{Name: string(j.q), Instructions: instructions[j.q], Choices: coursemachine.Choices[j.q]}
	a, err := o.Asker.Ask(actx, string(j.q), j.sessionID, j.projectID, q, j.input)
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
	d := Decision{ID: j.id, Choice: a.Choice, Probabilities: a.Probabilities, Refused: a.Refused, AnsweredAt: &at,
		Expected: string(coursemachine.Expect(j.q, a, j.facts))}
	if !a.Refused {
		if j.q == coursemachine.OpenDecision {
			d.Probability = &a.Probability
		} else {
			d.Confidence = &a.Confidence
		}
	}
	if err := o.Store.Answer(ctx, d); err != nil {
		o.logger().Warn("decisions: recording an answer", "id", j.id, "err", err)
	}
	// Only a sure yes: an undecided answer reads as the owner's in Expect, which here would call them for nothing.
	if j.q == coursemachine.OpenDecision && !a.Refused && a.Probability >= coursemachine.Threshold && o.AsksOwner != nil {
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
	p, err := e.Payload()
	if err != nil {
		return nil //nolint:nilerr // an unknown or broken payload asks nothing
	}
	o.init()
	st := o.state(ctx, se.ID)
	if st == nil {
		return nil
	}
	o.mu.Lock()
	if e.Seq <= st.seq {
		o.mu.Unlock()
		return nil
	}
	st.seq = e.Seq
	if e.Seq == 1 && st.info.RevisionOf != "" {
		// A revision of the build's spec began (its first event, seen once): the build's open scope question was a
		// change of scope.
		if b := o.live[st.info.RevisionOf]; b != nil {
			o.act(b, e, coursemachine.ScopeChange, coursemachine.Revision)
		}
	}
	asks := o.apply(st, e, p)
	o.mu.Unlock()
	for _, a := range asks {
		o.begin(ctx, st, se, e, a)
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
	st = &state{info: info, implementers: map[string]*run{}}
	if info.Course != "" {
		var cu event.CourseUpdated
		if err := jsonUnmarshal(info.Course, &cu); err == nil {
			st.course = &cu
		}
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	if cur, ok := o.live[id]; ok {
		return cur
	}
	o.live[id] = st
	return st
}

// run is an open implementer run.
type run struct {
	// background: launched to run on; its tool.finished only says it began.
	background bool
	// told: its handback came (asked there).
	told bool
}

// steered reports whether the session's course is one the course's questions are about. open_decision is asked of
// every session the owner talks to.
func (st *state) steered() bool { return st.info.Kind == "spec" || st.info.FromSpec }

// askNow is a question an event raised.
type askNow struct {
	q     coursemachine.Question
	input string
	facts coursemachine.Facts
}

// apply takes e into st, records the acts it shows, and returns the questions it raises. Under o.mu.
func (o *Observer) apply(st *state, e event.Event, p any) []askNow {
	if st.info.Worker {
		return nil
	}
	switch p.(type) {
	case *event.TurnStarted, *event.AssistantText, *event.TurnEnded:
	default:
		if !st.steered() {
			return nil
		}
	}
	var asks []askNow
	switch p := p.(type) {
	case *event.CourseUpdated:
		st.course = p
		o.actCourse(st, e)
	case *event.TurnStarted:
		st.text = ""
	case *event.AssistantText:
		// A subagent's text (parentTool set) is not the session's reply.
		if t := strings.TrimSpace(p.Text); t != "" && e.ParentTool == "" {
			st.text = t
		}
	case *event.CommitsAdded:
		o.act(st, e, coursemachine.ScopeChange, coursemachine.Build)
	case *event.UserMessage:
		// open_decision gets no act: after a turn ends the owner nearly always writes next, whatever the text left
		// open, so who wrote next tells nothing. Its rows are labelled by hand.
		if p.Origin == event.MessageOriginUser {
			o.act(st, e, coursemachine.MockReviewReply, coursemachine.Stay)
		}
		// A go is a button's message: what it means is known, and the model took it for a change of scope.
		if p.Origin != event.MessageOriginUser || p.Spec != nil || p.Go != nil || strings.TrimSpace(p.Text) == "" {
			break
		}
		switch {
		case st.info.Kind == "spec" && st.stepState(event.CourseStepIdMockReview) == event.CourseStateRunning:
			st.mockAnswered = st.mockRound()
			asks = append(asks, askNow{q: coursemachine.MockReviewReply, input: p.Text})
		case st.info.Kind != "spec" && st.info.FromSpec:
			asks = append(asks, askNow{q: coursemachine.ScopeChange, input: p.Text})
		}
	case *event.QuestionAsked:
		st.asked = p
	case *event.QuestionResolved:
		// The dialog about a mock is the usual way the owner answers it. The review runs on until the plan, so only
		// the round's first answer is the mock's: the dialogs after it ask about the plan to come.
		if p.Outcome != event.QuestionOutcomeAnswered || st.info.Kind != "spec" ||
			st.stepState(event.CourseStepIdMockReview) != event.CourseStateRunning || st.mockAnswered == st.mockRound() {
			break
		}
		if text := answerText(st.asked, p); text != "" {
			st.mockAnswered = st.mockRound()
			asks = append(asks, askNow{q: coursemachine.MockReviewReply, input: text})
		}
	case *event.ToolStarted:
		switch {
		case p.Kind == event.ToolKindSubagent && p.AgentType == "implementer" && st.info.Kind != "spec":
			// In a build from a spec every implementer run is a unit (docs/events.md "Course").
			st.implementers[p.ToolID] = &run{background: p.Background}
			o.act(st, e, coursemachine.ScopeChange, coursemachine.Build)
		case p.Name == adapterkit.HandbackTool && e.ParentTool != "":
			// The run's report: its tool.finished only points here, and a background run's says only that it began.
			r := st.implementers[e.ParentTool]
			if r == nil || r.told {
				break
			}
			r.told = true
			if r.background {
				delete(st.implementers, e.ParentTool)
			}
			if msg := adapterkit.HandbackMessage(p); msg != "" {
				asks = append(asks, askNow{q: coursemachine.UnitReport, input: msg,
					facts: coursemachine.Facts{OpenUnits: st.openUnits(e.ParentTool)}})
			}
		}
	case *event.ToolFinished:
		r := st.implementers[p.ToolID]
		if r == nil || r.background {
			break // a background run's tool.finished says only that it began; its handback ends it
		}
		delete(st.implementers, p.ToolID)
		// A run that handed back nothing (an older agent): its output is the report unless it points elsewhere.
		if out := strings.TrimSpace(p.Output); !r.told && out != "" && !strings.Contains(out, adapterkit.HandbackTool) {
			asks = append(asks, askNow{q: coursemachine.UnitReport, input: out,
				facts: coursemachine.Facts{OpenUnits: st.openUnits(p.ToolID)}})
		}
	case *event.ChildReported:
		// Only a unit's report: a review session's verdict is no unit, and the course counts no unit for it.
		if !p.Peer && strings.TrimSpace(p.Summary) != "" && st.info.Kind != "spec" && st.sessionUnit(p.Session) {
			asks = append(asks, askNow{q: coursemachine.UnitReport,
				input: "Outcome Flow read from the session's status: " + string(p.Outcome) + "\n\n" + p.Summary,
				facts: coursemachine.Facts{OpenUnits: st.openUnits(p.Session)}})
		}
	case *event.SessionStatusChanged:
		switch p.Status {
		case event.SessionStatusQuestion, event.SessionStatusPlan, event.SessionStatusApproval:
			o.act(st, e, coursemachine.UnitReport, coursemachine.ToOwner)
		}
	case *event.TurnEnded:
		if st.text != "" {
			asks = append(asks, askNow{q: coursemachine.OpenDecision, input: st.text})
		}
		st.text = ""
	}
	return asks
}

// answerText is the owner's answer to a question dialog in words: per question its text and the chosen labels and
// free text, then what was typed in the composer. asked nil or another dialog's (its event was not seen): the free
// text alone.
func answerText(asked *event.QuestionAsked, r *event.QuestionResolved) string {
	var lines []string
	for _, a := range r.Answers {
		var parts []string
		question := ""
		if asked != nil && asked.RequestID == r.RequestID {
			for _, q := range asked.Questions {
				if q.ID != a.QuestionID {
					continue
				}
				question = q.Text + "\n"
				for _, opt := range q.Options {
					if slices.Contains(a.OptionIds, opt.ID) {
						parts = append(parts, opt.Label)
					}
				}
			}
		}
		if t := strings.TrimSpace(a.Text); t != "" {
			parts = append(parts, t)
		}
		if len(parts) > 0 {
			lines = append(lines, question+"Answer: "+strings.Join(parts, ", "))
		}
	}
	if t := strings.TrimSpace(r.Text); t != "" {
		lines = append(lines, t)
	}
	return strings.Join(lines, "\n\n")
}

// begin records a question as pending and queues it; a question the event already asked (a replay) is not asked
// again.
func (o *Observer) begin(ctx context.Context, st *state, se metering.Session, e event.Event, a askNow) {
	kind := "build"
	if st.info.Kind == "spec" {
		kind = "spec"
	}
	id, added, err := o.Store.Ask(ctx, Decision{ProjectID: se.ProjectID, SessionID: se.ID, Seq: e.Seq,
		Question: string(a.q), Kind: kind, Input: decide.Text(a.input), AskedAt: e.TS})
	if err != nil {
		if ctx.Err() == nil {
			o.logger().Warn("decisions: recording a question", "session", se.ID, "seq", e.Seq, "err", err)
		}
		return
	}
	if !added {
		return
	}
	o.mu.Lock()
	st.pending = append(st.pending, pend{id: id, q: a.q, base: st.snapshot()})
	if over := len(st.pending) - maxPending; over > 0 {
		st.pending = st.pending[over:] // the oldest never learn their act
	}
	o.mu.Unlock()
	select {
	case o.queue <- job{id: id, sessionID: se.ID, projectID: se.ProjectID, seq: e.Seq, q: a.q,
		input: a.input, facts: a.facts}:
	default:
		if err := o.Store.Fail(ctx, id, "dropped", o.now()); err != nil && ctx.Err() == nil {
			o.logger().Warn("decisions: recording a dropped question", "id", id, "err", err)
		}
	}
}

// act records actual for the session's pending decisions of q and drops them. Under o.mu.
func (o *Observer) act(st *state, e event.Event, q coursemachine.Question, actual coursemachine.Transition) {
	o.actIf(st, e, func(p pend) (coursemachine.Transition, bool) { return actual, p.q == q })
}

// actCourse records the acts a course change shows. Under o.mu.
func (o *Observer) actCourse(st *state, e event.Event) {
	now := st.snapshot()
	o.actIf(st, e, func(p pend) (coursemachine.Transition, bool) {
		switch p.q {
		case coursemachine.MockReviewReply:
			switch {
			case now.mockRound > p.base.mockRound:
				return coursemachine.ToMock, true
			case now.planRound > p.base.planRound || now.planState != p.base.planState:
				return coursemachine.ToPlan, true
			}
		case coursemachine.UnitReport:
			switch {
			case now.reviewRound > p.base.reviewRound:
				return coursemachine.ToCodeReview, true
			case newUnit(p.base.units, now.units):
				return coursemachine.ToUnits, true
			}
		}
		return "", false
	})
}

// newUnit reports whether now holds a unit id before did not.
func newUnit(before, now map[string]bool) bool {
	for id := range now {
		if !before[id] {
			return true
		}
	}
	return false
}

// actIf records the act match finds for each pending decision and keeps the rest. Under o.mu: the store calls are
// quick single-row updates, done here so the order of acts is the log's.
func (o *Observer) actIf(st *state, e event.Event, match func(pend) (coursemachine.Transition, bool)) {
	keep := st.pending[:0]
	for _, p := range st.pending {
		actual, ok := match(p)
		if !ok {
			keep = append(keep, p)
			continue
		}
		if err := o.Store.Act(context.WithoutCancel(context.Background()), p.id, string(actual), e.TS); err != nil {
			o.logger().Warn("decisions: recording an act", "id", p.id, "err", err)
		}
	}
	st.pending = keep
}

func (st *state) step(id event.CourseStepId) *event.CourseStep {
	if st.course == nil {
		return nil
	}
	for i := range st.course.Steps {
		if st.course.Steps[i].ID == id {
			return &st.course.Steps[i]
		}
	}
	return nil
}

// mockRound is the mock's round (0: none).
func (st *state) mockRound() int {
	if m := st.step(event.CourseStepIdMock); m != nil {
		return m.Round
	}
	return 0
}

func (st *state) stepState(id event.CourseStepId) event.CourseState {
	if s := st.step(id); s != nil {
		return s.State
	}
	return ""
}

// openUnits is the units of the course still running but the one with id except (the one reporting).
func (st *state) openUnits(except string) int {
	if st.course == nil {
		return 0
	}
	n := 0
	for _, u := range st.course.Units {
		if u.State == event.CourseUnitStateRunning && u.ID != except {
			n++
		}
	}
	return n
}

// sessionUnit reports whether the started session id is one of the course's units.
func (st *state) sessionUnit(id string) bool {
	if st.course == nil {
		return false
	}
	for _, u := range st.course.Units {
		if u.Session && u.ID == id {
			return true
		}
	}
	return false
}

func (st *state) snapshot() snapshot {
	var s snapshot
	if st.course == nil {
		return s
	}
	s.units = make(map[string]bool, len(st.course.Units))
	for _, u := range st.course.Units {
		s.units[u.ID] = true
	}
	if m := st.step(event.CourseStepIdMock); m != nil {
		s.mockRound = m.Round
	}
	if p := st.step(event.CourseStepIdPlan); p != nil {
		s.planState, s.planRound = p.State, p.Round
	}
	if r := st.step(event.CourseStepIdCodeReview); r != nil && r.State != event.CourseStatePending {
		s.reviewRound = r.Round
	}
	return s
}
