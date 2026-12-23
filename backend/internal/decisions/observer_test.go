package decisions

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/trick77/ship/kit/waittest"

	"github.com/trick77/flow/internal/decide"
	"github.com/trick77/flow/internal/event"
	"github.com/trick77/flow/internal/metering"
)

// key is what makes a row unique.
type key struct {
	session string
	seq     int64
}

// memStore is a Store in memory.
type memStore struct {
	mu   sync.Mutex
	rows map[int64]*Decision
	keys map[key]int64
	next int64
	// forgot is the cutoffs Forget was called with.
	forgot []time.Time
}

func newMem() *memStore { return &memStore{rows: map[int64]*Decision{}, keys: map[key]int64{}} }

func (m *memStore) Ask(_ context.Context, d Decision) (int64, bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	k := key{d.SessionID, d.Seq}
	if _, ok := m.keys[k]; ok {
		return 0, false, nil
	}
	m.next++
	d.ID, d.State = m.next, StatePending
	m.rows[d.ID], m.keys[k] = &d, d.ID
	return d.ID, true, nil
}

func (m *memStore) Answer(_ context.Context, d Decision) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if r := m.rows[d.ID]; r.State == StatePending {
		r.State, r.Probability, r.Refused = StateAnswered, d.Probability, d.Refused
	}
	return nil
}

func (m *memStore) Fail(_ context.Context, id int64, class string, _ time.Time) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if r := m.rows[id]; r.State == StatePending {
		r.State, r.ErrorClass = StateFailed, class
	}
	return nil
}

func (m *memStore) List(context.Context, int) ([]Decision, error) { return nil, nil }

func (m *memStore) Forget(_ context.Context, before time.Time) (int64, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.forgot = append(m.forgot, before)
	return 0, nil
}

func (m *memStore) Interrupt(context.Context, time.Time) (int64, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var n int64
	for _, r := range m.rows {
		if r.State == StatePending {
			r.State, r.ErrorClass, n = StateFailed, "interrupted", n+1
		}
	}
	return n, nil
}

// forgotten is the cutoffs Forget was called with.
func (m *memStore) forgotten() []time.Time {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]time.Time(nil), m.forgot...)
}

// get is the row the event at seq asked, a copy; ok false when none.
func (m *memStore) get(seq int64) (Decision, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, r := range m.rows {
		if r.Seq == seq {
			return *r, true
		}
	}
	return Decision{}, false
}

func (m *memStore) count() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.rows)
}

// asker gives every question the same answer; block, when set, holds every call until it is closed.
type asker struct {
	answer decide.Answer
	err    error
	block  chan struct{}

	mu sync.Mutex
	// task and last are the last question's.
	task, last string
}

func (a *asker) Ask(ctx context.Context, task, _, _ string, _ decide.Question, input string) (decide.Answer, error) {
	if a.block != nil {
		select {
		case <-a.block:
		case <-ctx.Done():
			return decide.Answer{}, ctx.Err()
		}
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	a.task, a.last = task, input
	return a.answer, a.err
}

// asked is the last question's task and text.
func (a *asker) asked() (task, input string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.task, a.last
}

type fixture struct {
	t     *testing.T
	o     *Observer
	store *memStore
	ask   *asker
	se    metering.Session
	seq   int64
}

// fixtureNow is the observer's clock in the fixture.
var fixtureNow = time.Date(2026, 12, 14, 9, 0, 0, 0, time.UTC)

func newFixture(t *testing.T, info Info, a *asker) *fixture {
	t.Helper()
	m := newMem()
	o := &Observer{Store: m, Asker: a, Lookup: func(context.Context, string) (Info, error) { return info, nil },
		Now: func() time.Time { return fixtureNow }}
	run(t, o)
	return &fixture{t: t, o: o, store: m, ask: a, se: metering.Session{ID: "s1", ProjectID: "p1"}}
}

// run runs o until the test ends.
func run(t *testing.T, o *Observer) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { o.Run(ctx); close(done) }()
	t.Cleanup(func() { cancel(); waittest.Done(t, "observer stops", done) })
}

// send logs one event and returns its seq.
func (f *fixture) send(kind event.EventKind, payload any) int64 {
	f.t.Helper()
	return f.sendIn("", kind, payload)
}

// sendIn sends an event of the subagent run parent ("" for the lead's own).
func (f *fixture) sendIn(parent string, kind event.EventKind, payload any) int64 {
	f.t.Helper()
	f.seq++
	f.observe(f.seq, parent, kind, payload)
	return f.seq
}

// observe hands on the event at seq.
func (f *fixture) observe(seq int64, parent string, kind event.EventKind, payload any) {
	f.t.Helper()
	e, err := event.New(f.se.ID, kind, time.Unix(seq, 0), payload)
	if err != nil {
		f.t.Fatal(err)
	}
	e.Seq, e.ParentTool = seq, parent
	if err := f.o.Observe(context.Background(), f.se, e); err != nil {
		f.t.Fatalf("Observe: %v", err)
	}
}

// turn logs a turn whose final reply is text and returns its turn.ended's seq.
func (f *fixture) turn(text string) int64 {
	f.t.Helper()
	f.send(event.KindTurnStarted, event.TurnStarted{})
	f.send(event.KindAssistantText, event.AssistantText{Text: text})
	return f.send(event.KindTurnEnded, event.TurnEnded{})
}

// answered waits for the question seq asked to be answered or failed.
func (f *fixture) answered(seq int64) Decision {
	f.t.Helper()
	var d Decision
	waittest.For(f.t, "the question answered", func() bool {
		var ok bool
		d, ok = f.store.get(seq)
		return ok && d.State != StatePending
	})
	return d
}

// A turn's end asks about its last text, and nothing else in the log asks.
func TestAsksAboutTheFinalReply(t *testing.T) {
	f := newFixture(t, Info{Kind: "spec"}, &asker{answer: decide.Answer{Probability: 0.9}})
	f.send(event.KindMessageUser, event.UserMessage{Origin: event.MessageOriginUser, Text: "also add an export to CSV"})
	f.send(event.KindTurnStarted, event.TurnStarted{})
	f.send(event.KindAssistantText, event.AssistantText{BlockID: "b1", Text: "Thinking."})
	f.send(event.KindToolStarted, event.ToolStarted{ToolID: "t1", Kind: event.ToolKindSubagent, AgentType: "implementer"})
	f.send(event.KindToolFinished, event.ToolFinished{ToolID: "t1", Output: "all done"})
	f.send(event.KindAssistantText, event.AssistantText{BlockID: "b2", Text: "  CSV export is outside the spec. Revise it?  "})
	end := f.send(event.KindTurnEnded, event.TurnEnded{})
	d := f.answered(end)
	if d.State != StateAnswered || d.Probability == nil || *d.Probability != 0.9 || d.Kind != "spec" ||
		d.ProjectID != "p1" || d.SessionID != "s1" || d.Input != "CSV export is outside the spec. Revise it?" {
		t.Errorf("decision = %+v", d)
	}
	if task, in := f.ask.asked(); task != "open_decision" || in != "CSV export is outside the spec. Revise it?" {
		t.Errorf("asked %q about %q, want the final reply", task, in)
	}
	if n := f.store.count(); n != 1 {
		t.Errorf("%d questions, want the final reply's alone", n)
	}
}

// A turn without a text of its own asks nothing: the reply before it is another turn's.
func TestTurnWithoutTextAsksNothing(t *testing.T) {
	f := newFixture(t, Info{}, &asker{})
	first := f.turn("Shall I go on?")
	f.send(event.KindTurnEnded, event.TurnEnded{})
	f.send(event.KindAssistantText, event.AssistantText{Text: "left over"})
	f.send(event.KindTurnStarted, event.TurnStarted{})
	f.send(event.KindTurnEnded, event.TurnEnded{})
	if d, ok := f.store.get(first); !ok || d.Kind != "build" {
		t.Errorf("first turn's question = %+v, %t", d, ok)
	}
	if n := f.store.count(); n != 1 {
		t.Errorf("%d questions, want the first turn's alone", n)
	}
}

// A worker's reply reaches its parent, not the owner.
func TestWorkerNotAsked(t *testing.T) {
	f := newFixture(t, Info{Kind: "build", Worker: true}, &asker{})
	f.turn("Which one?")
	if n := f.store.count(); n != 0 {
		t.Errorf("%d questions", n)
	}
}

// Only a sure yes tells that a reply asks the owner: a no, an undecided answer, a refusal and a failure do not.
func TestAsksOwner(t *testing.T) {
	for name, c := range map[string]struct {
		a    decide.Answer
		err  error
		want bool
	}{
		"yes":       {a: decide.Answer{Probability: threshold}, want: true},
		"undecided": {a: decide.Answer{Probability: threshold - 0.01}},
		"no":        {a: decide.Answer{Probability: 0.1}},
		"refused":   {a: decide.Answer{Probability: 0.9, Refused: true}},
		"failed":    {a: decide.Answer{Probability: 0.9}, err: errors.New("503")},
	} {
		m := newMem()
		o := &Observer{Store: m, Asker: &asker{answer: c.a, err: c.err}}
		id, _, _ := m.Ask(t.Context(), Decision{SessionID: "s1", Seq: 7})
		var got []int64
		o.AsksOwner = func(_ context.Context, sessionID string, seq int64) {
			if sessionID != "s1" {
				t.Errorf("%s: session %q", name, sessionID)
			}
			got = append(got, seq)
		}
		o.ask(t.Context(), job{id: id, sessionID: "s1", seq: 7, input: "x"})
		if c.want != (len(got) == 1 && got[0] == 7) || !c.want && len(got) != 0 {
			t.Errorf("%s: told %v, want %v", name, got, c.want)
		}
		if d, _ := m.get(7); c.a.Refused && (!d.Refused || d.Probability != nil) {
			t.Errorf("%s: row %+v, want a refusal without a probability", name, d)
		}
	}
}

// The final reply is the lead's: a subagent's text logged after it is not.
func TestIgnoresSubagentText(t *testing.T) {
	f := newFixture(t, Info{Kind: "build"}, &asker{answer: decide.Answer{Probability: 0.1}})
	f.send(event.KindTurnStarted, event.TurnStarted{})
	f.send(event.KindAssistantText, event.AssistantText{Text: "Shall I use A or B?"})
	f.sendIn("t1", event.KindAssistantText, event.AssistantText{Text: "Done, tests green"})
	f.answered(f.send(event.KindTurnEnded, event.TurnEnded{}))
	if _, in := f.ask.asked(); in != "Shall I use A or B?" {
		t.Errorf("asked about %q", in)
	}
}

// Pending rows when the observer starts are an earlier process's: closed as interrupted before anything is asked.
func TestEarlierPendingInterrupted(t *testing.T) {
	m := newMem()
	id, _, _ := m.Ask(context.Background(), Decision{SessionID: "old", Seq: 1})
	o := &Observer{Store: m, Asker: &asker{}}
	o.init()
	if r := m.rows[id]; r.State != StateFailed || r.ErrorClass != "interrupted" {
		t.Errorf("row = %+v", r)
	}
}

// Without an Asker the rows there are still get closed and lose their old texts.
func TestRunWithoutAsker(t *testing.T) {
	m := newMem()
	_, _, _ = m.Ask(context.Background(), Decision{SessionID: "old", Seq: 1, Input: "A or B?"})
	run(t, &Observer{Store: m, Now: func() time.Time { return fixtureNow }})
	waittest.For(t, "old texts forgotten", func() bool { return len(m.forgotten()) > 0 })
	if got, want := m.forgotten()[0], fixtureNow.AddDate(0, 0, -TextDays); !got.Equal(want) {
		t.Errorf("forgot before %v, want %v", got, want)
	}
	if d, _ := m.get(1); d.State != StateFailed || d.ErrorClass != "interrupted" {
		t.Errorf("row = %+v", d)
	}
}

// A replayed event asks nothing twice and leaves the open turn's text alone.
func TestReplay(t *testing.T) {
	f := newFixture(t, Info{Kind: "build"}, &asker{})
	first := f.turn("Shall I go on?")
	f.send(event.KindTurnStarted, event.TurnStarted{})
	f.send(event.KindAssistantText, event.AssistantText{Text: "A or B?"})
	f.observe(first-1, "", event.KindAssistantText, event.AssistantText{Text: "Shall I go on?"})
	f.observe(first, "", event.KindTurnEnded, event.TurnEnded{})
	second := f.send(event.KindTurnEnded, event.TurnEnded{})
	if d, _ := f.store.get(second); d.Input != "A or B?" {
		t.Errorf("second turn's input = %q", d.Input)
	}
	if n := f.store.count(); n != 2 {
		t.Errorf("%d rows, want one per turn", n)
	}
}

// Observe never waits on the model, and a question past the queue's bound is recorded dropped.
func TestObserveNeverWaits(t *testing.T) {
	a := &asker{block: make(chan struct{})}
	f := newFixture(t, Info{Kind: "build"}, a)
	n := queueLen + workers + 5
	for range n {
		f.turn("and this?")
	}
	if c := f.store.count(); c != n {
		t.Fatalf("%d rows, want %d", c, n)
	}
	dropped := 0
	f.store.mu.Lock()
	for _, r := range f.store.rows {
		if r.State == StateFailed && r.ErrorClass == "dropped" {
			dropped++
		}
	}
	f.store.mu.Unlock()
	if dropped < 5 {
		t.Errorf("%d dropped, want at least 5", dropped)
	}
	close(a.block)
}

func TestFailedQuestion(t *testing.T) {
	f := newFixture(t, Info{Kind: "build"}, &asker{err: errors.New("503")})
	if d := f.answered(f.turn("x?")); d.State != StateFailed || d.ErrorClass != "error" {
		t.Errorf("decision = %+v", d)
	}
}

func TestForget(t *testing.T) {
	f := newFixture(t, Info{Kind: "spec"}, &asker{})
	f.send(event.KindTurnStarted, event.TurnStarted{})
	f.o.Forget("s1")
	f.o.mu.Lock()
	_, ok := f.o.live["s1"]
	f.o.mu.Unlock()
	if ok {
		t.Error("state kept after Forget")
	}
}
