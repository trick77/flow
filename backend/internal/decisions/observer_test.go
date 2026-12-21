package decisions

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/trick77/ship/kit/waittest"

	"github.com/trick77/flow/internal/adapterkit"
	"github.com/trick77/flow/internal/coursemachine"
	"github.com/trick77/flow/internal/decide"
	"github.com/trick77/flow/internal/event"
	"github.com/trick77/flow/internal/metering"
)

// memStore is a Store in memory.
type memStore struct {
	mu   sync.Mutex
	rows map[int64]*Decision
	keys map[[3]any]int64
	next int64
	// forgot is the cutoffs Forget was called with.
	forgot []time.Time
}

func newMem() *memStore { return &memStore{rows: map[int64]*Decision{}, keys: map[[3]any]int64{}} }

func (m *memStore) Ask(_ context.Context, d Decision) (int64, bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	k := [3]any{d.SessionID, d.Seq, d.Question}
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
	r := m.rows[d.ID]
	if r.State != StatePending {
		return nil
	}
	r.State, r.Choice, r.Confidence, r.Probability, r.Expected, r.Refused = StateAnswered, d.Choice, d.Confidence,
		d.Probability, d.Expected, d.Refused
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

func (m *memStore) Act(_ context.Context, id int64, actual string, _ time.Time) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if r := m.rows[id]; r.Actual == "" {
		r.Actual = actual
	}
	return nil
}

func (m *memStore) List(context.Context, string, int) ([]Decision, error) { return nil, nil }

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

// get is the row the event at seq asked q, a copy; ok false when none.
func (m *memStore) get(seq int64, q coursemachine.Question) (Decision, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, r := range m.rows {
		if r.Seq == seq && r.Question == string(q) {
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

// asker answers from a table; block, when set, holds every call until it is closed.
type asker struct {
	mu      sync.Mutex
	answers map[string]decide.Answer
	err     error
	block   chan struct{}
	inputs  map[string]string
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
	if a.inputs == nil {
		a.inputs = map[string]string{}
	}
	a.inputs[task] = input
	if a.err != nil {
		return decide.Answer{}, a.err
	}
	return a.answers[task], nil
}

// input is the text the last question of task was asked about.
func (a *asker) input(task string) string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.inputs[task]
}

type fixture struct {
	t     *testing.T
	o     *Observer
	store *memStore
	ask   *asker
	se    metering.Session
	seq   int64
	// others are the rows of sessions other than s1.
	others map[string]Info
}

// fixtureNow is the observer's clock in the fixture.
var fixtureNow = time.Date(2026, 12, 14, 9, 0, 0, 0, time.UTC)

func newFixture(t *testing.T, info Info, a *asker) *fixture {
	t.Helper()
	m := newMem()
	f := &fixture{others: map[string]Info{}}
	o := &Observer{Store: m, Asker: a, Lookup: func(_ context.Context, id string) (Info, error) {
		if i, ok := f.others[id]; ok {
			return i, nil
		}
		return info, nil
	}, Now: func() time.Time { return fixtureNow }}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { o.Run(ctx); close(done) }()
	t.Cleanup(func() { cancel(); waittest.Done(t, "observer stops", done) })
	f.t, f.o, f.store, f.ask, f.se = t, o, m, a, metering.Session{ID: "s1", ProjectID: "p1"}
	return f
}

// unitsCourse is a build's course with the given running units; session units are started sessions.
func unitsCourse(tools []string, sessions []string) *event.CourseUpdated {
	cu := &event.CourseUpdated{Steps: []event.CourseStep{
		{ID: event.CourseStepIdUnits, State: event.CourseStateRunning, Round: 1},
		{ID: event.CourseStepIdCodeReview, State: event.CourseStatePending, Round: 1}}}
	for _, id := range tools {
		cu.Units = append(cu.Units, event.CourseUnit{ID: id, State: event.CourseUnitStateRunning})
	}
	for _, id := range sessions {
		cu.Units = append(cu.Units, event.CourseUnit{ID: id, Session: true, State: event.CourseUnitStateRunning})
	}
	return cu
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
	e, err := event.New(f.se.ID, kind, time.Unix(f.seq, 0), payload)
	if err != nil {
		f.t.Fatal(err)
	}
	e.Seq, e.ParentTool = f.seq, parent
	if err := f.o.Observe(context.Background(), f.se, e); err != nil {
		f.t.Fatalf("Observe: %v", err)
	}
	return e.Seq
}

// answered waits for the question seq asked to be answered or failed.
func (f *fixture) answered(seq int64, q coursemachine.Question) Decision {
	f.t.Helper()
	var d Decision
	waittest.For(f.t, string(q)+" answered", func() bool {
		var ok bool
		d, ok = f.store.get(seq, q)
		return ok && d.State != StatePending
	})
	return d
}

func course(steps ...event.CourseStep) *event.CourseUpdated {
	return &event.CourseUpdated{Steps: steps}
}

func sure(choice string) decide.Answer { return decide.Answer{Choice: choice, Confidence: 0.95} }

func TestMockReviewReply(t *testing.T) {
	f := newFixture(t, Info{Kind: "spec"}, &asker{answers: map[string]decide.Answer{
		"mock_review_reply": sure("change")}})
	f.send(event.KindCourseUpdated, course(
		event.CourseStep{ID: event.CourseStepIdMock, State: event.CourseStateDone, Round: 1},
		event.CourseStep{ID: event.CourseStepIdMockReview, State: event.CourseStateRunning, Round: 1},
		event.CourseStep{ID: event.CourseStepIdPlan, State: event.CourseStatePending, Round: 1}))
	seq := f.send(event.KindMessageUser, event.UserMessage{MessageID: "m", Origin: event.MessageOriginUser,
		Text: "the button should be blue"})
	d := f.answered(seq, coursemachine.MockReviewReply)
	if d.Choice != "change" || d.Expected != string(coursemachine.ToMock) || d.Kind != "spec" {
		t.Errorf("decision = %+v", d)
	}
	// The follower hands the message on again (a failed pass): it must not act as the owner writing again.
	e, _ := event.New("s1", event.KindMessageUser, time.Unix(seq, 0), event.UserMessage{MessageID: "m",
		Origin: event.MessageOriginUser, Text: "the button should be blue"})
	e.Seq = seq
	_ = f.o.Observe(context.Background(), f.se, e)
	if d, _ := f.store.get(seq, coursemachine.MockReviewReply); d.Actual != "" {
		t.Fatalf("the replay acted %q on its own question", d.Actual)
	}
	// The agent builds the next mock round: the act is "mock", a later course change does not move it.
	f.send(event.KindCourseUpdated, course(
		event.CourseStep{ID: event.CourseStepIdMock, State: event.CourseStateRunning, Round: 2},
		event.CourseStep{ID: event.CourseStepIdPlan, State: event.CourseStatePending, Round: 1}))
	f.send(event.KindCourseUpdated, course(
		event.CourseStep{ID: event.CourseStepIdMock, State: event.CourseStateDone, Round: 2},
		event.CourseStep{ID: event.CourseStepIdPlan, State: event.CourseStateRunning, Round: 2}))
	if d, _ := f.store.get(seq, coursemachine.MockReviewReply); d.Actual != string(coursemachine.ToMock) {
		t.Errorf("actual = %q", d.Actual)
	}
}

// The owner answers the mock in the agent's dialog: the question's words and the answer's are the reply.
func TestMockReviewReply_inADialog(t *testing.T) {
	f := newFixture(t, Info{Kind: "spec"}, &asker{answers: map[string]decide.Answer{
		"mock_review_reply": sure("approve")}})
	f.send(event.KindQuestionAsked, event.QuestionAsked{RequestID: "r1", Questions: []event.Question{
		{ID: "q0", Text: "Does the mock fit?", Options: []event.QuestionOption{{ID: "o0", Label: "Yes"}, {ID: "o1", Label: "No"}}}}})
	f.send(event.KindCourseUpdated, course(
		event.CourseStep{ID: event.CourseStepIdMock, State: event.CourseStateDone, Round: 1},
		event.CourseStep{ID: event.CourseStepIdMockReview, State: event.CourseStateRunning, Round: 1}))
	declined := f.send(event.KindQuestionResolved, event.QuestionResolved{RequestID: "r0", Outcome: event.QuestionOutcomeDeclined})
	seq := f.send(event.KindQuestionResolved, event.QuestionResolved{RequestID: "r1",
		Outcome: event.QuestionOutcomeAnswered, Answers: []event.Answer{{QuestionID: "q0", OptionIds: []string{"o0"}, Text: "nice"}}})
	d := f.answered(seq, coursemachine.MockReviewReply)
	if d.Input != "Does the mock fit?\nAnswer: Yes, nice" || d.Expected != string(coursemachine.ToPlan) {
		t.Errorf("decision = %+v", d)
	}
	if _, ok := f.store.get(declined, coursemachine.MockReviewReply); ok {
		t.Error("a declined dialog counts as a reply")
	}
	// The next dialog of the round is about the plan to come: no reply to the mock, no act on the one given.
	later := f.send(event.KindQuestionResolved, event.QuestionResolved{RequestID: "r2",
		Outcome: event.QuestionOutcomeAnswered, Text: "Postgres"})
	if _, ok := f.store.get(later, coursemachine.MockReviewReply); ok {
		t.Error("a later dialog counts as a reply to the mock")
	}
	if d, _ := f.store.get(seq, coursemachine.MockReviewReply); d.Actual != "" {
		t.Errorf("a later dialog acted %q on the reply", d.Actual)
	}
}

func TestMockReplyOnlyWhileTheMockWaits(t *testing.T) {
	f := newFixture(t, Info{Kind: "spec"}, &asker{})
	f.send(event.KindCourseUpdated, course(event.CourseStep{ID: event.CourseStepIdPlan, State: event.CourseStateRunning,
		Round: 1}))
	f.send(event.KindMessageUser, event.UserMessage{Origin: event.MessageOriginUser, Text: "plan it"})
	if n := f.store.count(); n != 0 {
		t.Errorf("%d questions without a mock waiting", n)
	}
}

func TestScopeChangeAndOpenDecision(t *testing.T) {
	f := newFixture(t, Info{Kind: "build", FromSpec: true}, &asker{answers: map[string]decide.Answer{
		"scope_change":  sure("scope_change"),
		"open_decision": {Probability: 0.9},
	}})
	// The first message carries the spec: never a question.
	f.send(event.KindMessageUser, event.UserMessage{Origin: event.MessageOriginUser, Text: "",
		Spec: &event.MessageSpec{SessionID: "spec", Plan: "the plan"}})
	if n := f.store.count(); n != 0 {
		t.Fatalf("%d questions on the spec message", n)
	}
	seq := f.send(event.KindMessageUser, event.UserMessage{Origin: event.MessageOriginUser,
		Text: "also add an export to CSV"})
	f.send(event.KindTurnStarted, event.TurnStarted{})
	f.send(event.KindAssistantText, event.AssistantText{BlockID: "b1", Text: "Thinking."})
	f.send(event.KindAssistantText, event.AssistantText{BlockID: "b2", Text: "CSV export is outside the spec. Revise it?"})
	end := f.send(event.KindTurnEnded, event.TurnEnded{})
	d := f.answered(seq, coursemachine.ScopeChange)
	if d.Expected != string(coursemachine.Revision) || d.Actual != "" {
		t.Errorf("scope change = %+v, want no act before a revision began", d)
	}
	o := f.answered(end, coursemachine.OpenDecision)
	if o.Expected != string(coursemachine.ToOwner) || o.Probability == nil || *o.Probability != 0.9 {
		t.Errorf("open decision = %+v", o)
	}
	if got := f.ask.inputs["open_decision"]; got != "CSV export is outside the spec. Revise it?" {
		t.Errorf("open decision read %q, want the final reply", got)
	}
	f.send(event.KindMessageUser, event.UserMessage{Origin: event.MessageOriginUser, Text: "yes, revise"})
	if o, _ := f.store.get(end, coursemachine.OpenDecision); o.Actual != "" {
		t.Errorf("open decision actual = %q, want none: who writes next tells nothing", o.Actual)
	}
	// The owner starts a revision of the build's spec: its first event is the act.
	f.others["rev"] = Info{Kind: "spec", RevisionOf: "s1"}
	e, _ := event.New("rev", event.KindTurnStarted, time.Unix(100, 0), event.TurnStarted{})
	e.Seq = 1
	_ = f.o.Observe(context.Background(), metering.Session{ID: "rev", ProjectID: "p1"}, e)
	if d, _ := f.store.get(seq, coursemachine.ScopeChange); d.Actual != string(coursemachine.Revision) {
		t.Errorf("scope change actual = %q after the revision began", d.Actual)
	}
}

func TestScopeChangeBuilt(t *testing.T) {
	f := newFixture(t, Info{Kind: "build", FromSpec: true}, &asker{answers: map[string]decide.Answer{
		"scope_change": sure("correction")}})
	seq := f.send(event.KindMessageUser, event.UserMessage{Origin: event.MessageOriginUser, Text: "rename the button"})
	f.send(event.KindTurnStarted, event.TurnStarted{})
	f.send(event.KindTurnEnded, event.TurnEnded{}) // a turn that only answers acts nothing
	if d := f.answered(seq, coursemachine.ScopeChange); d.Actual != "" {
		t.Errorf("act %q after a turn without work", d.Actual)
	}
	// A later turn commits the correction: the act is build.
	f.send(event.KindTurnStarted, event.TurnStarted{})
	f.send(event.KindCommitsAdded, event.CommitsAdded{Repo: "o/r", Count: 1})
	if d, _ := f.store.get(seq, coursemachine.ScopeChange); d.Expected != string(coursemachine.Build) ||
		d.Actual != string(coursemachine.Build) {
		t.Errorf("decision = %+v", d)
	}
}

func TestUnitReport(t *testing.T) {
	f := newFixture(t, Info{Kind: "build", FromSpec: true}, &asker{answers: map[string]decide.Answer{
		"unit_report": sure("complete")}})
	f.send(event.KindToolStarted, event.ToolStarted{ToolID: "t1", Kind: event.ToolKindSubagent, AgentType: "implementer"})
	f.send(event.KindCourseUpdated, unitsCourse([]string{"t1"}, nil))
	// The run reports through its handback; its tool.finished only points there and asks nothing more.
	seq := f.sendIn("t1", event.KindToolStarted, event.ToolStarted{ToolID: "h1", Name: adapterkit.HandbackTool,
		Kind: event.ToolKindOther, Input: []byte(`{"message":"Done the parser; the gate is red on two tests."}`)})
	f.send(event.KindToolFinished, event.ToolFinished{ToolID: "t1", Status: event.ToolStatusOk,
		Output: `This agent's report was delivered to you as a message (its SubagentHandback call).`})
	// The reporting unit is the only one running: complete means the review is next.
	d := f.answered(seq, coursemachine.UnitReport)
	if d.Expected != string(coursemachine.ToCodeReview) {
		t.Errorf("decision = %+v", d)
	}
	if in := f.ask.input("unit_report"); in != "Done the parser; the gate is red on two tests." {
		t.Errorf("asked about %q, want the handback's message", in)
	}
	if n := f.store.count(); n != 1 {
		t.Errorf("%d questions, want the handback's alone", n)
	}
	// The orchestrator goes on to the review: the act says so.
	f.send(event.KindCourseUpdated, &event.CourseUpdated{
		Steps: []event.CourseStep{{ID: event.CourseStepIdUnits, State: event.CourseStateDone, Round: 1},
			{ID: event.CourseStepIdCodeReview, State: event.CourseStateRunning, Round: 1}},
		Units: []event.CourseUnit{{ID: "t1", State: event.CourseUnitStateDone}}})
	if d, _ := f.store.get(seq, coursemachine.UnitReport); d.Actual != string(coursemachine.ToCodeReview) {
		t.Errorf("actual = %q", d.Actual)
	}
}

func TestChildReport(t *testing.T) {
	f := newFixture(t, Info{Kind: "build", FromSpec: true}, &asker{answers: map[string]decide.Answer{
		"unit_report": sure("blocked")}})
	f.send(event.KindCourseUpdated, unitsCourse(nil, []string{"c"}))
	// A review session's verdict is no unit's report.
	f.send(event.KindChildReported, event.ChildReported{Session: "reviewer", Outcome: event.ReportOutcomeDone,
		Summary: "OBJECTIONS: none"})
	if n := f.store.count(); n != 0 {
		t.Fatalf("a reviewer's report asked: %d rows", n)
	}
	seq := f.send(event.KindChildReported, event.ChildReported{Session: "c", Outcome: event.ReportOutcomeDone,
		Summary: "I need to know which database to use."})
	if d := f.answered(seq, coursemachine.UnitReport); d.Expected != string(coursemachine.ToOwner) {
		t.Errorf("decision = %+v", d)
	}
	if got := f.ask.inputs["unit_report"]; got == "" || got[:len("Outcome Flow read")] != "Outcome Flow read" {
		t.Errorf("input = %q", got)
	}
	f.send(event.KindChildReported, event.ChildReported{Session: "peer", Peer: true, Summary: "my reply"})
	if n := f.store.count(); n != 1 {
		t.Errorf("a peer's reply asked: %d rows", n)
	}
}

// A background run's tool.finished says only that it began: its handback is the report. A run that hands back
// nothing (an older agent) is asked about its output.
func TestUnitReportBackgroundAndOutput(t *testing.T) {
	f := newFixture(t, Info{Kind: "build", FromSpec: true}, &asker{answers: map[string]decide.Answer{
		"unit_report": sure("complete")}})
	f.send(event.KindToolStarted, event.ToolStarted{ToolID: "bg", Kind: event.ToolKindSubagent,
		AgentType: "implementer", Background: true})
	f.send(event.KindToolFinished, event.ToolFinished{ToolID: "bg", Status: event.ToolStatusOk, Output: "launched"})
	if n := f.store.count(); n != 0 {
		t.Fatalf("the launch asked: %d rows", n)
	}
	// A cut input is the first part of its JSON as a string: taken as it is.
	seq := f.sendIn("bg", event.KindToolStarted, event.ToolStarted{ToolID: "h", Name: adapterkit.HandbackTool,
		Kind: event.ToolKindOther, InputTruncated: true, Input: []byte(`"{\"message\":\"Parser done, tests gr"`)})
	f.answered(seq, coursemachine.UnitReport)
	if in := f.ask.input("unit_report"); !strings.Contains(in, "Parser done") {
		t.Errorf("asked about %q", in)
	}
	f.send(event.KindToolStarted, event.ToolStarted{ToolID: "old", Kind: event.ToolKindSubagent, AgentType: "implementer"})
	seq = f.send(event.KindToolFinished, event.ToolFinished{ToolID: "old", Status: event.ToolStatusOk,
		Output: "Done, gate green."})
	f.answered(seq, coursemachine.UnitReport)
	if in := f.ask.input("unit_report"); in != "Done, gate green." {
		t.Errorf("asked about %q", in)
	}
}

// A spec session's implementer run (a mock round) is no unit.
func TestSpecImplementerNoUnit(t *testing.T) {
	f := newFixture(t, Info{Kind: "spec"}, &asker{})
	f.send(event.KindToolStarted, event.ToolStarted{ToolID: "t1", Kind: event.ToolKindSubagent, AgentType: "implementer"})
	f.send(event.KindToolFinished, event.ToolFinished{ToolID: "t1", Status: event.ToolStatusOk, Output: "mock written"})
	if n := f.store.count(); n != 0 {
		t.Errorf("%d questions", n)
	}
}

func TestNotObserved(t *testing.T) {
	for name, info := range map[string]Info{
		"worker":       {Kind: "build", FromSpec: true, Worker: true},
		"plain worker": {Kind: "build", Worker: true},
	} {
		f := newFixture(t, info, &asker{})
		f.send(event.KindMessageUser, event.UserMessage{Origin: event.MessageOriginUser, Text: "do more"})
		f.send(event.KindAssistantText, event.AssistantText{Text: "Which one?"})
		f.send(event.KindTurnEnded, event.TurnEnded{})
		if n := f.store.count(); n != 0 {
			t.Errorf("%s: %d questions", name, n)
		}
	}
}

// A build without a spec is asked about its final reply alone, never about its messages or units.
func TestPlainBuildAsksOpenDecisionOnly(t *testing.T) {
	f := newFixture(t, Info{Kind: "build"}, &asker{answers: map[string]decide.Answer{
		"open_decision": {Probability: 0.1}}})
	f.send(event.KindMessageUser, event.UserMessage{Origin: event.MessageOriginUser, Text: "do more"})
	f.send(event.KindTurnStarted, event.TurnStarted{})
	f.send(event.KindToolStarted, event.ToolStarted{ToolID: "t1", Kind: event.ToolKindSubagent, AgentType: "implementer"})
	f.send(event.KindToolFinished, event.ToolFinished{ToolID: "t1", Output: "all done"})
	f.send(event.KindAssistantText, event.AssistantText{Text: "Done."})
	end := f.send(event.KindTurnEnded, event.TurnEnded{})
	f.answered(end, coursemachine.OpenDecision)
	if n := f.store.count(); n != 1 {
		t.Errorf("%d questions, want the final reply's alone", n)
	}
}

// A go is no text to read: its button says what it means.
func TestGoAsksNothing(t *testing.T) {
	f := newFixture(t, Info{Kind: "build", FromSpec: true}, &asker{})
	f.send(event.KindMessageUser, event.UserMessage{Origin: event.MessageOriginUser, Text: "Merge #1, release and deploy.",
		Go: &event.CourseGo{Through: event.CourseGoThroughDeploy}})
	if n := f.store.count(); n != 0 {
		t.Errorf("%d questions about a go", n)
	}
}

// Only a sure yes tells that a reply asks the owner: a no, an undecided answer and a refusal do not.
func TestAsksOwner(t *testing.T) {
	for name, c := range map[string]struct {
		a    decide.Answer
		want bool
	}{
		"yes":       {decide.Answer{Probability: 0.8}, true},
		"undecided": {decide.Answer{Probability: 0.79}, false},
		"no":        {decide.Answer{Probability: 0.1}, false},
		"refused":   {decide.Answer{Probability: 0.9, Refused: true}, false},
	} {
		o := &Observer{Store: newMem(), Asker: &asker{answers: map[string]decide.Answer{"open_decision": c.a}}}
		id, _, _ := o.Store.Ask(t.Context(), Decision{SessionID: "s1", Seq: 7, Question: "open_decision"})
		var got []int64
		o.AsksOwner = func(_ context.Context, sessionID string, seq int64) {
			if sessionID != "s1" {
				t.Errorf("%s: session %q", name, sessionID)
			}
			got = append(got, seq)
		}
		o.ask(t.Context(), job{id: id, sessionID: "s1", seq: 7, q: coursemachine.OpenDecision, input: "x"})
		if c.want != (len(got) == 1 && got[0] == 7) || !c.want && len(got) != 0 {
			t.Errorf("%s: told %v, want %v", name, got, c.want)
		}
	}
}

// A replayed event asks nothing twice.
// The final reply is the lead's: a subagent's text logged after it is not.
func TestOpenDecisionIgnoresSubagentText(t *testing.T) {
	f := newFixture(t, Info{Kind: "build", FromSpec: true}, &asker{answers: map[string]decide.Answer{
		"open_decision": {Probability: 0.1}}})
	f.send(event.KindTurnStarted, event.TurnStarted{})
	f.send(event.KindAssistantText, event.AssistantText{Text: "Shall I use A or B?"})
	f.sendIn("t1", event.KindAssistantText, event.AssistantText{Text: "Done, tests green"})
	end := f.send(event.KindTurnEnded, event.TurnEnded{})
	f.answered(end, coursemachine.OpenDecision)
	if in := f.ask.input("open_decision"); in != "Shall I use A or B?" {
		t.Errorf("asked about %q", in)
	}
}

// A unit started when the course's list is full (its length stays) is still a unit started.
func TestUnitReportNewUnitByID(t *testing.T) {
	f := newFixture(t, Info{Kind: "build", FromSpec: true}, &asker{answers: map[string]decide.Answer{
		"unit_report": sure("partial")}})
	f.send(event.KindCourseUpdated, unitsCourse(nil, []string{"a", "c"}))
	seq := f.send(event.KindChildReported, event.ChildReported{Session: "c", Outcome: event.ReportOutcomeDone,
		Summary: "half of it"})
	f.answered(seq, coursemachine.UnitReport)
	f.send(event.KindCourseUpdated, unitsCourse(nil, []string{"c", "d"})) // a dropped, d added: same length
	if d, _ := f.store.get(seq, coursemachine.UnitReport); d.Actual != string(coursemachine.ToUnits) {
		t.Errorf("actual = %q", d.Actual)
	}
}

// A revision session's later event (seen first after a restart) is no revision beginning.
func TestRevisionOnlyAtItsStart(t *testing.T) {
	f := newFixture(t, Info{Kind: "build", FromSpec: true}, &asker{answers: map[string]decide.Answer{
		"scope_change": sure("correction")}})
	seq := f.send(event.KindMessageUser, event.UserMessage{Origin: event.MessageOriginUser, Text: "rename it"})
	f.answered(seq, coursemachine.ScopeChange)
	f.others["rev"] = Info{Kind: "spec", RevisionOf: "s1"}
	e, _ := event.New("rev", event.KindTurnStarted, time.Unix(100, 0), event.TurnStarted{})
	e.Seq = 40
	_ = f.o.Observe(context.Background(), metering.Session{ID: "rev", ProjectID: "p1"}, e)
	if d, _ := f.store.get(seq, coursemachine.ScopeChange); d.Actual != "" {
		t.Errorf("actual = %q", d.Actual)
	}
}

// Pending rows when the observer starts are an earlier process's: closed as interrupted before anything is asked.
func TestEarlierPendingInterrupted(t *testing.T) {
	m := newMem()
	id, _, _ := m.Ask(context.Background(), Decision{SessionID: "old", Seq: 1, Question: "unit_report"})
	o := &Observer{Store: m, Asker: &asker{}, Lookup: func(context.Context, string) (Info, error) { return Info{}, nil }}
	o.init()
	if r := m.rows[id]; r.State != StateFailed || r.ErrorClass != "interrupted" {
		t.Errorf("row = %+v", r)
	}
}

func TestReplay(t *testing.T) {
	f := newFixture(t, Info{Kind: "build", FromSpec: true}, &asker{answers: map[string]decide.Answer{
		"scope_change": sure("correction")}})
	e, _ := event.New("s1", event.KindMessageUser, time.Unix(1, 0), event.UserMessage{Origin: event.MessageOriginUser,
		Text: "fix the typo"})
	e.Seq = 7
	for range 2 {
		_ = f.o.Observe(context.Background(), f.se, e)
	}
	f.answered(7, coursemachine.ScopeChange)
	if n := f.store.count(); n != 1 {
		t.Errorf("%d rows", n)
	}
}

// Observe never waits on the model, and a question past the queue's bound is recorded dropped.
func TestObserveNeverWaits(t *testing.T) {
	a := &asker{block: make(chan struct{})}
	f := newFixture(t, Info{Kind: "build", FromSpec: true}, a)
	n := queueLen + workers + 5
	for range n {
		f.send(event.KindMessageUser, event.UserMessage{Origin: event.MessageOriginUser, Text: "and this"})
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

func TestPendingBounded(t *testing.T) {
	f := newFixture(t, Info{Kind: "build", FromSpec: true}, &asker{answers: map[string]decide.Answer{
		"unit_report": sure("complete")}})
	f.send(event.KindCourseUpdated, unitsCourse(nil, []string{"c"}))
	for i := range maxPending + 3 {
		f.send(event.KindChildReported, event.ChildReported{Session: "c", Summary: "done " + string(rune('a'+i))})
	}
	f.o.mu.Lock()
	n := len(f.o.live["s1"].pending)
	f.o.mu.Unlock()
	if n != maxPending {
		t.Errorf("%d pending, want %d", n, maxPending)
	}
}

func TestFailedQuestion(t *testing.T) {
	f := newFixture(t, Info{Kind: "build", FromSpec: true}, &asker{err: errors.New("503")})
	seq := f.send(event.KindMessageUser, event.UserMessage{Origin: event.MessageOriginUser, Text: "x"})
	if d := f.answered(seq, coursemachine.ScopeChange); d.State != StateFailed || d.ErrorClass != "error" {
		t.Errorf("decision = %+v", d)
	}
}

// A question keeps the text the model read; the observer blanks texts older than TextDays from its start on.
func TestInputKeptThenForgotten(t *testing.T) {
	f := newFixture(t, Info{Kind: "build", FromSpec: true}, &asker{})
	waittest.For(t, "forgotten at start", func() bool { return len(f.store.forgotten()) > 0 })
	if got, want := f.store.forgotten()[0], fixtureNow.AddDate(0, 0, -TextDays); !got.Equal(want) {
		t.Errorf("forgot before %v, want %v", got, want)
	}
	seq := f.send(event.KindMessageUser, event.UserMessage{Origin: event.MessageOriginUser, Text: "  add CSV export  "})
	if d, _ := f.store.get(seq, coursemachine.ScopeChange); d.Input != "add CSV export" {
		t.Errorf("input = %q", d.Input)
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
