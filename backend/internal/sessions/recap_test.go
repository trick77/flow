package sessions

import (
	"context"
	"fmt"
	"iter"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/trick77/ship/kit/waittest"

	"github.com/trick77/flow/internal/apitypes"
	"github.com/trick77/flow/internal/event"
	"github.com/trick77/flow/internal/flowdproto"
	"github.com/trick77/flow/internal/helper"
)

// fakeRecapper records each call's input; answer, when set, is its reply, else entry n and recap n for the n-th call.
// before, when set, runs inside each call (a race with another writer).
type fakeRecapper struct {
	mu     sync.Mutex
	calls  []helper.RecapInput
	answer func(n int, in helper.RecapInput) (helper.RecapResult, bool)
	before func()
}

func (f *fakeRecapper) Recap(_ context.Context, _, _ string, in helper.RecapInput) (helper.RecapResult, bool) {
	f.mu.Lock()
	f.calls = append(f.calls, in)
	n := len(f.calls)
	answer, before := f.answer, f.before
	f.mu.Unlock()
	if before != nil {
		before()
	}
	if answer != nil {
		return answer(n, in)
	}
	return helper.RecapResult{Entry: "entry " + string(rune('0'+n)), Recap: "recap " + string(rune('0'+n))}, true
}

func (f *fakeRecapper) inputs() []helper.RecapInput {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.calls)
}

// recapLog scripts each session's log: the events past the cursor, then stream.caught_up, and the stream stays open
// like flowd's. err, when set, is the stream's only answer.
type recapLog struct {
	flowdproto.API
	mu    sync.Mutex
	logs  map[string][]event.Event
	err   error
	reads int
}

func (l *recapLog) Events(ctx context.Context, id string, after int64) iter.Seq2[event.Event, error] {
	return func(yield func(event.Event, error) bool) {
		l.mu.Lock()
		l.reads++
		evs, err := l.logs[id], l.err
		l.mu.Unlock()
		if err != nil {
			yield(event.Event{}, err)
			return
		}
		for _, e := range evs {
			if e.Seq > 0 && e.Seq <= after { // a frame without a seq is live, handed out whatever the cursor
				continue
			}
			if !yield(e, nil) {
				return
			}
		}
		e, _ := event.New(id, event.KindStreamCaughtUp, time.Now(), event.StreamCaughtUp{})
		if !yield(e, nil) {
			return
		}
		<-ctx.Done()
	}
}

func (l *recapLog) readCount() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.reads
}

// recapRig is a rig with a movable clock, a fake recapper and a scripted log.
func recapRig(t *testing.T) (*rig, *time.Time, *fakeRecapper, *recapLog) {
	t.Helper()
	r := newRig(t)
	now := time.Now()
	r.svc.Now = func() time.Time { return now }
	rc := &fakeRecapper{}
	r.svc.Recaps = rc
	lg := &recapLog{API: r.sb.api, logs: map[string][]event.Event{}}
	r.svc.Sandboxes = &fakeSandboxesAPI{api: lg}
	return r, &now, rc, lg
}

// recapEv builds a log event with seq.
func recapEv(t *testing.T, seq int64, kind event.EventKind, payload any) event.Event {
	t.Helper()
	e, err := event.New("s", kind, time.Now(), payload)
	if err != nil {
		t.Fatal(err)
	}
	e.Seq = seq
	return e
}

func owner(t *testing.T, seq int64, text string) event.Event {
	return recapEv(t, seq, event.KindMessageUser, event.UserMessage{Text: text, Origin: event.MessageOriginUser})
}

func agentText(t *testing.T, seq int64, text string) event.Event {
	return recapEv(t, seq, event.KindAssistantText, event.AssistantText{BlockID: "b", Text: text})
}

func turnEnd(t *testing.T, seq int64) event.Event {
	return recapEv(t, seq, event.KindTurnEnded, event.TurnEnded{Outcome: event.TurnOutcome("completed")})
}

// turns builds n turns from seq 1 on, each with the owner texts and a reply; it returns the log and each turn's end.
func turns(t *testing.T, n int, texts ...string) ([]event.Event, []int64) {
	t.Helper()
	var evs []event.Event
	var ends []int64
	seq := int64(0)
	for range n {
		for _, x := range texts {
			seq++
			evs = append(evs, owner(t, seq, x))
		}
		seq++
		evs = append(evs, agentText(t, seq, "done"))
		seq++
		evs = append(evs, turnEnd(t, seq))
		ends = append(ends, seq)
	}
	return evs, ends
}

// dueSession makes a session whose log is evs, its last turn.ended at turnEnd, its last activity at.
func dueSession(t *testing.T, r *rig, lg *recapLog, evs []event.Event, turnEnd int64, at time.Time) string {
	t.Helper()
	id := newSession(t, r)
	lg.mu.Lock()
	lg.logs[id] = evs
	lg.mu.Unlock()
	if err := r.svc.Store.ApplyMirror(t.Context(), id, Mirror{LastSeq: turnEnd, TurnEnded: true, At: at}); err != nil {
		t.Fatal(err)
	}
	return id
}

func recapPass(t *testing.T, r *rig) int {
	t.Helper()
	n, err := r.svc.RecapPass(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	return n
}

func row(t *testing.T, r *rig, id string) Session {
	t.Helper()
	se, err := r.svc.Store.Get(t.Context(), id)
	if err != nil {
		t.Fatal(err)
	}
	return se
}

func entryTexts(t *testing.T, r *rig, id string) []string {
	t.Helper()
	es, err := r.svc.Store.RecapEntries(t.Context(), id)
	if err != nil {
		t.Fatal(err)
	}
	out := []string{}
	for _, e := range es {
		out = append(out, e.Text)
	}
	return out
}

func long(n int) string { return strings.Repeat("x", n) }

// A quiet session's finished turn is recapped once: the owner's message, the commits and the last pull request
// snapshot, and the turn's last top-level reply; no subagent text, no child's report. The entry and the recap are
// stored, the cursor stands at the turn's end, and the sidebar gets the recap.
func TestRecap_quietTurn(t *testing.T) {
	r, now, rc, lg := recapRig(t)
	sub := agentText(t, 3, "subagent musings")
	sub.ParentTool = "tool-1"
	evs := []event.Event{
		owner(t, 1, "Rename the project"),
		agentText(t, 2, "first reply"),
		sub,
		recapEv(t, 4, event.KindMessageUser, event.UserMessage{Text: "child report", Origin: event.MessageOriginChildReport}),
		recapEv(t, 5, event.KindCommitsAdded, event.CommitsAdded{Repo: "trick77/toolkit", Count: 2}),
		recapEv(t, 6, event.KindPullRequestsUpdated, event.PullRequestsUpdated{Items: []event.PullRequestItem{
			{Repo: "trick77/toolkit", Number: 6, Title: "Old", State: event.PullRequestStateDraft}}}),
		recapEv(t, 7, event.KindPullRequestsUpdated, event.PullRequestsUpdated{Items: []event.PullRequestItem{
			{Repo: "trick77/toolkit", Number: 7, Title: "Rename", State: event.PullRequestStateOpen},
			{Repo: "trick77/ship", State: event.PullRequestStateNotOpened}}}),
		recapEv(t, 8, event.KindAssistantText, []byte(`not an object`)),
		agentText(t, 9, "final reply"),
		turnEnd(t, 10),
	}
	id := dueSession(t, r, lg, evs, 10, now.Add(-20*time.Minute))
	updates, unsub, _ := r.hub.Subscribe("")
	defer unsub()
	if n := recapPass(t, r); n != 1 {
		t.Fatalf("stored %d, want 1", n)
	}
	in := rc.inputs()
	if len(in) != 1 {
		t.Fatalf("calls %d", len(in))
	}
	want := []helper.RecapItem{
		{Kind: helper.RecapOwner, Text: "Rename the project"},
		{Kind: helper.RecapCommit, Text: "2 commit(s) in trick77/toolkit"},
		{Kind: helper.RecapPullRequest, Text: "trick77/toolkit #7 Rename (open)"},
		{Kind: helper.RecapAgent, Text: "final reply"},
	}
	if in[0].Title != "t" || len(in[0].Entries) != 0 || !slices.Equal(in[0].Delta, want) {
		t.Errorf("input %+v", in[0])
	}
	se := row(t, r, id)
	if se.RecapSeq != 10 || se.Recap != "recap 1" || se.RecapAt == nil {
		t.Errorf("row seq %d recap %q", se.RecapSeq, se.Recap)
	}
	if got := entryTexts(t, r, id); !slices.Equal(got, []string{"entry 1"}) {
		t.Errorf("entries %v", got)
	}
	if sum, ok := nextUpdate(t, updates, id, waittest.HangGuard); !ok || sum.Recap != "recap 1" {
		t.Errorf("published %v %+v", ok, sum)
	}
	if n := recapPass(t, r); n != 0 || len(rc.inputs()) != 1 {
		t.Errorf("second pass stored %d, calls %d", n, len(rc.inputs()))
	}
}

// A session still active is left until it has been quiet for RecapQuiet; an archived one is recapped at once and not
// published (it is out of the sidebar).
func TestRecap_quietAndArchived(t *testing.T) {
	r, now, rc, lg := recapRig(t)
	evs := []event.Event{owner(t, 1, long(300)), agentText(t, 2, "ok"), turnEnd(t, 3)}
	active := dueSession(t, r, lg, evs, 3, now.Add(-5*time.Minute))
	if recapPass(t, r); len(rc.inputs()) != 0 {
		t.Fatalf("an active session was recapped")
	}
	*now = now.Add(10 * time.Minute)
	if recapPass(t, r); len(rc.inputs()) != 1 || row(t, r, active).RecapSeq != 3 {
		t.Fatalf("quiet: calls %d", len(rc.inputs()))
	}

	archived := dueSession(t, r, lg, evs, 3, *now)
	if err := r.svc.Store.Archive(t.Context(), archived, false); err != nil {
		t.Fatal(err)
	}
	updates, unsub, _ := r.hub.Subscribe("")
	defer unsub()
	if recapPass(t, r); len(rc.inputs()) != 2 || row(t, r, archived).Recap != "recap 2" {
		t.Fatalf("archived: calls %d", len(rc.inputs()))
	}
	// Out of the sidebar: session.removed again, on which the Archived page reloads its list.
	select {
	case e := <-updates:
		if e.Kind != apitypes.AppEventKindSessionRemoved || e.SessionID != archived {
			t.Errorf("published %+v", e)
		}
	default:
		t.Error("an archived session's entry was not announced")
	}
}

// A finished turn is recapped while the next turn still runs, once its pending time is fifteen minutes old; the
// running turn is never part of the entry.
func TestRecap_busySession(t *testing.T) {
	r, now, rc, lg := recapRig(t)
	evs := []event.Event{owner(t, 1, long(300)), agentText(t, 2, "ok"), turnEnd(t, 3),
		owner(t, 4, "the next turn"), agentText(t, 5, "working on it")}
	id := dueSession(t, r, lg, evs, 3, now.Add(-20*time.Minute))
	if err := r.svc.Store.ApplyMirror(t.Context(), id,
		Mirror{LastSeq: 5, At: *now, TurnStarted: true}); err != nil {
		t.Fatal(err)
	}
	if n := recapPass(t, r); n != 1 {
		t.Fatalf("stored %d", n)
	}
	if in := rc.inputs(); len(in) != 1 || len(in[0].Delta) != 2 || in[0].Delta[0].Text != long(300) {
		t.Errorf("input %+v", in)
	}
	if se := row(t, r, id); se.RecapSeq != 3 || se.RecapPendingAt != nil {
		t.Errorf("cursor %d, pending %v", se.RecapSeq, se.RecapPendingAt)
	}
}

// A short exchange moves the cursor without a call or an entry.
func TestRecap_smallDelta(t *testing.T) {
	r, now, rc, lg := recapRig(t)
	evs := []event.Event{owner(t, 1, "thanks"), agentText(t, 2, "you are welcome"), turnEnd(t, 3)}
	id := dueSession(t, r, lg, evs, 3, now.Add(-time.Hour))
	if n := recapPass(t, r); n != 0 || len(rc.inputs()) != 0 {
		t.Fatalf("stored %d, calls %d", n, len(rc.inputs()))
	}
	se := row(t, r, id)
	if se.RecapSeq != 3 || se.Recap != "" || len(entryTexts(t, r, id)) != 0 {
		t.Errorf("row %d %q", se.RecapSeq, se.Recap)
	}
}

// oneDelta recaps the quiet session whose log is evs, ending at end, and returns the one call's delta.
func oneDelta(t *testing.T, evs []event.Event, end int64) []helper.RecapItem {
	t.Helper()
	r, now, rc, lg := recapRig(t)
	dueSession(t, r, lg, evs, end, now.Add(-time.Hour))
	if n := recapPass(t, r); n != 1 || len(rc.inputs()) != 1 {
		t.Fatalf("stored %d, calls %d", n, len(rc.inputs()))
	}
	return rc.inputs()[0].Delta
}

func specMessage(t *testing.T, seq int64, text string, spec event.MessageSpec) event.Event {
	return recapEv(t, seq, event.KindMessageUser,
		event.UserMessage{Text: text, Origin: event.MessageOriginUser, Spec: &spec})
}

// A build from a spec is about the spec, whatever the owner typed with it: the first message's spec is an item of
// its own, title and plan, in front of the typed text, and alone makes the stage worth an entry. Without typed text
// no stand-in line repeats the title. A revision sent later is one again.
func TestRecap_spec(t *testing.T) {
	spec := event.MessageSpec{SessionID: "sp", Title: "Nested specs", Plan: "# Every build lists its specs"}
	want := []helper.RecapItem{
		{Kind: helper.RecapSpec, Text: "Nested specs\n# Every build lists its specs"},
		{Kind: helper.RecapOwner, Text: "ship it"},
		{Kind: helper.RecapAgent, Text: "ok"},
	}
	got := oneDelta(t, []event.Event{specMessage(t, 1, "ship it", spec), agentText(t, 2, "ok"), turnEnd(t, 3)}, 3)
	if !slices.Equal(got, want) {
		t.Errorf("with text %+v", got)
	}
	got = oneDelta(t, []event.Event{specMessage(t, 1, "", spec), agentText(t, 2, "ok"), turnEnd(t, 3)}, 3)
	if !slices.Equal(got, []helper.RecapItem{want[0], want[2]}) {
		t.Errorf("without text %+v", got)
	}
	revised := event.MessageSpec{SessionID: "sp2", Title: "Nested specs", Plan: "# Older specs fold",
		Revision: event.SpecRevisionApproved}
	got = oneDelta(t, []event.Event{owner(t, 1, long(300)), agentText(t, 2, "ok"), turnEnd(t, 3),
		specMessage(t, 4, "", revised), agentText(t, 5, "ok"), turnEnd(t, 6)}, 6)
	if len(got) != 4 || got[2] != (helper.RecapItem{Kind: helper.RecapSpec, Text: "Nested specs\n# Older specs fold"}) {
		t.Errorf("revision %+v", got)
	}
	// A revision's spec session starts on the plan in force, which it is to change: not its subject, so its own kind.
	base := spec
	base.Revision = event.SpecRevisionBase
	got = oneDelta(t, []event.Event{specMessage(t, 1, "fold older specs", base), agentText(t, 2, "ok"), turnEnd(t, 3)}, 3)
	if len(got) != 3 || got[0].Kind != helper.RecapSpecInForce || got[0].Text != want[0].Text {
		t.Errorf("base %+v", got)
	}
}

// A spec whose plan is not to be had (its spec session is gone) is no item: the message reads as before, and a stage
// of it alone stays small, with no call that would fail on an empty input.
func TestRecap_specWithoutPlan(t *testing.T) {
	r, now, rc, lg := recapRig(t)
	evs := []event.Event{specMessage(t, 1, "", event.MessageSpec{}), turnEnd(t, 2)}
	id := dueSession(t, r, lg, evs, 2, now.Add(-time.Hour))
	if n := recapPass(t, r); n != 0 || len(rc.inputs()) != 0 || row(t, r, id).RecapSeq != 2 {
		t.Fatalf("stored %d, calls %d, cursor %d", n, len(rc.inputs()), row(t, r, id).RecapSeq)
	}
}

// An archived build from a spec whose only turn was cut off before the agent said anything still gets its recap: the
// spec alone is text worth one.
func TestRecap_archivedSpecOnly(t *testing.T) {
	r, now, rc, lg := recapRig(t)
	spec := event.MessageSpec{SessionID: "sp", Title: "Nested specs", Plan: "# Every build lists its specs"}
	id := dueSession(t, r, lg, []event.Event{specMessage(t, 1, "", spec)}, 0, *now)
	if err := r.svc.Store.Archive(t.Context(), id, false); err != nil {
		t.Fatal(err)
	}
	if n := recapPass(t, r); n != 1 || len(rc.inputs()) != 1 || row(t, r, id).Recap != "recap 1" {
		t.Fatalf("stored %d, calls %d", n, len(rc.inputs()))
	}
}

// A plan the owner rejected is no item: it is not what the session is meant to achieve.
func TestRecap_planRejected(t *testing.T) {
	got := oneDelta(t, []event.Event{
		owner(t, 1, long(300)),
		recapEv(t, 2, event.KindPlanProposed, event.PlanProposed{RequestID: "a", Plan: "# First try"}),
		recapEv(t, 3, event.KindPlanResolved, event.PlanResolved{RequestID: "a", Decision: event.PlanDecisionRejected}),
		agentText(t, 4, "ok"),
		turnEnd(t, 5),
	}, 5)
	if len(got) != 2 || got[0].Kind != helper.RecapOwner || got[1].Kind != helper.RecapAgent {
		t.Errorf("delta %+v", got)
	}
}

// A spec session is about its plan: the plan proposed last in a turn is an item, and makes the stage worth an entry.
func TestRecap_plan(t *testing.T) {
	got := oneDelta(t, []event.Event{
		owner(t, 1, "plan it"),
		recapEv(t, 2, event.KindPlanProposed, event.PlanProposed{RequestID: "a", Plan: "# First try"}),
		recapEv(t, 3, event.KindPlanProposed, event.PlanProposed{RequestID: "b", Plan: "# Second try"}),
		agentText(t, 4, "ok"),
		turnEnd(t, 5),
	}, 5)
	want := []helper.RecapItem{
		{Kind: helper.RecapOwner, Text: "plan it"},
		{Kind: helper.RecapPlan, Text: "# Second try"},
		{Kind: helper.RecapAgent, Text: "ok"},
	}
	if !slices.Equal(got, want) {
		t.Errorf("delta %+v", got)
	}
}

// A long turn of short notes that ends in the provider's error line (an orchestrator's build cut by a rate limit) is
// no small stage: everything the agent said counts, and its item is the note before the error line, which the
// adapter's notice with the provider's error marks. A turn that failed any other way keeps its last reply, the
// agent's own word, and so does an error line that is the turn's only text.
func TestRecap_longTurnEndsInError(t *testing.T) {
	failed := func(seq int64, code string) event.Event {
		return recapEv(t, seq, event.KindTurnEnded, event.TurnEnded{Outcome: event.TurnOutcomeError, ErrorCode: code})
	}
	errNotice := func(seq int64) event.Event {
		return recapEv(t, seq, event.KindNotice, event.Notice{Code: "rate_limited", Level: event.NoticeLevel("warning"),
			Params: map[string]string{"error": "rate_limit"}})
	}
	evs := []event.Event{owner(t, 1, "ok go")}
	for seq := int64(2); seq <= 7; seq++ {
		evs = append(evs, agentText(t, seq, "note "+long(40)))
	}
	line := agentText(t, 8, "You've hit your limit")
	want := []helper.RecapItem{
		{Kind: helper.RecapOwner, Text: "ok go"},
		{Kind: helper.RecapAgent, Text: "note " + long(40)},
	}
	got := oneDelta(t, append(slices.Clone(evs), line, errNotice(9), failed(10, "rate_limit")), 10)
	if !slices.Equal(got, want) {
		t.Errorf("error line %+v", got)
	}
	got = oneDelta(t, append(slices.Clone(evs), agentText(t, 8, "the summary"), failed(9, "max_turns")), 9)
	if len(got) != 2 || got[1].Text != "the summary" {
		t.Errorf("failed without an error line %+v", got)
	}
	got = oneDelta(t, []event.Event{owner(t, 1, long(300)), line, errNotice(9), failed(10, "rate_limit")}, 10)
	if len(got) != 2 || got[1].Text != "You've hit your limit" {
		t.Errorf("error line alone %+v", got)
	}
}

// A delta over the budget is split at a turn's end into calls in log order; the second sees the first's entry.
func TestRecap_split(t *testing.T) {
	r, now, rc, lg := recapRig(t)
	text := long(helper.RecapItemRunes + 100) // counted at RecapItemRunes
	evs, ends := turns(t, 2, text, text, text, text, text)
	id := dueSession(t, r, lg, evs, ends[1], now.Add(-time.Hour))
	if n := recapPass(t, r); n != 2 {
		t.Fatalf("stored %d", n)
	}
	in := rc.inputs()
	if len(in) != 2 || len(in[0].Entries) != 0 || !slices.Equal(in[1].Entries, []string{"entry 1"}) ||
		len(in[0].Delta) != 6 || len(in[1].Delta) != 6 {
		t.Fatalf("inputs %+v", in)
	}
	es, err := r.svc.Store.RecapEntries(t.Context(), id)
	if err != nil || len(es) != 2 || es[0].ToSeq != ends[0] || es[1].ToSeq != ends[1] {
		t.Fatalf("entries %+v %v", es, err)
	}
	if se := row(t, r, id); se.RecapSeq != ends[1] || se.Recap != "recap 2" {
		t.Errorf("row %d %q", se.RecapSeq, se.Recap)
	}
}

// A call failing for its input stores nothing; the next asks with half the budget, the third failure pauses the
// session until the pause is over, and a success clears the failures.
func TestRecap_failures(t *testing.T) {
	r, now, rc, lg := recapRig(t)
	fail := true
	rc.answer = func(_ int, _ helper.RecapInput) (helper.RecapResult, bool) {
		if fail {
			return helper.RecapResult{InputFault: true}, false
		}
		return helper.RecapResult{Entry: "entry", Recap: "recap"}, true
	}
	text := long(helper.RecapItemRunes) // 3 items and a reply: 4504 runes a turn, both fit the full budget
	evs, ends := turns(t, 2, text, text, text)
	id := dueSession(t, r, lg, evs, ends[1], now.Add(-time.Hour))
	delta := func(i int) int { return len(rc.inputs()[i].Delta) }

	if n := recapPass(t, r); n != 0 || len(rc.inputs()) != 1 || delta(0) != 8 {
		t.Fatalf("first: stored %d, calls %d", n, len(rc.inputs()))
	}
	if se := row(t, r, id); se.RecapSeq != 0 || se.Recap != "" || len(entryTexts(t, r, id)) != 0 {
		t.Fatalf("stored after a failure: %d %q", se.RecapSeq, se.Recap)
	}
	recapPass(t, r) // half the budget: one turn a call
	if len(rc.inputs()) != 2 || delta(1) != 4 {
		t.Fatalf("second: calls %d", len(rc.inputs()))
	}
	recapPass(t, r) // the third failure pauses
	recapPass(t, r)
	if len(rc.inputs()) != 3 {
		t.Fatalf("paused session asked: calls %d", len(rc.inputs()))
	}
	*now = now.Add(9 * time.Minute)
	if recapPass(t, r); len(rc.inputs()) != 3 {
		t.Fatalf("asked before the pause is over")
	}
	*now = now.Add(2 * time.Minute)
	fail = false
	if n := recapPass(t, r); n != 2 || len(rc.inputs()) != 5 || row(t, r, id).RecapSeq != ends[1] {
		t.Fatalf("after the pause: stored %d, calls %d", n, len(rc.inputs()))
	}
	r.svc.mu.Lock()
	_, failing := r.svc.recapFails[id]
	r.svc.mu.Unlock()
	if failing {
		t.Error("failures kept after a success")
	}
}

// A stage the model fails on through every pause is skipped without an entry, and the next one is recapped in the
// same run.
func TestRecap_skipStuckStage(t *testing.T) {
	r, now, rc, lg := recapRig(t)
	rc.answer = func(_ int, in helper.RecapInput) (helper.RecapResult, bool) {
		for _, it := range in.Delta {
			if strings.HasPrefix(it.Text, "bad") {
				return helper.RecapResult{InputFault: true}, false
			}
		}
		return helper.RecapResult{Entry: "good entry", Recap: "good recap"}, true
	}
	// 1000 runes a turn: one chunk down to a quarter of the budget, a chunk each at an eighth.
	evs := []event.Event{owner(t, 1, "bad"+long(997)), turnEnd(t, 2), owner(t, 3, long(1000)), turnEnd(t, 4)}
	id := dueSession(t, r, lg, evs, 4, now.Add(-time.Hour))
	for i := range recapSkipAfter {
		recapPass(t, r)
		if len(rc.inputs()) != i+1 {
			t.Fatalf("failure %d: calls %d", i+1, len(rc.inputs()))
		}
		*now = now.Add(7 * time.Hour) // past any pause
	}
	if se := row(t, r, id); se.RecapSeq != 0 || len(entryTexts(t, r, id)) != 0 {
		t.Fatalf("stored while failing: %d", se.RecapSeq)
	}
	if n := recapPass(t, r); n != 1 {
		t.Fatalf("stored %d after the skip", n)
	}
	in := rc.inputs()
	if len(in) != recapSkipAfter+1 || len(in[recapSkipAfter].Delta) != 1 || in[recapSkipAfter].Delta[0].Text != long(1000) {
		t.Fatalf("calls %d, last %+v", len(in), in[len(in)-1])
	}
	es, err := r.svc.Store.RecapEntries(t.Context(), id)
	if err != nil || len(es) != 1 || es[0].FromSeq != 3 || es[0].ToSeq != 4 || row(t, r, id).RecapSeq != 4 {
		t.Errorf("entries %+v %v", es, err)
	}
	if _, failing := r.svc.recapFails[id]; failing {
		t.Error("failures kept after the skip")
	}
}

// Another writer moving the cursor between the read and the write wins: nothing is written twice.
func TestRecap_raced(t *testing.T) {
	r, now, rc, lg := recapRig(t)
	evs := []event.Event{owner(t, 1, long(300)), turnEnd(t, 2)}
	id := dueSession(t, r, lg, evs, 2, now.Add(-time.Hour))
	rc.before = func() {
		if ok, err := r.svc.Store.AddRecap(context.Background(), id, false, 0, 2, 2, "theirs",
			"their recap", *now); err != nil || !ok {
			t.Error(ok, err)
		}
	}
	if n := recapPass(t, r); n != 0 {
		t.Errorf("stored %d", n)
	}
	if got := entryTexts(t, r, id); !slices.Equal(got, []string{"theirs"}) || row(t, r, id).Recap != "their recap" {
		t.Errorf("entries %v", got)
	}
	r.svc.mu.Lock()
	_, failing := r.svc.recapFails[id]
	r.svc.mu.Unlock()
	if failing {
		t.Error("a lost race counted as a failure")
	}
}

// warnings counts the Warn lines logged.
type warnings struct {
	mu   sync.Mutex
	msgs []string
}

func (w *warnings) Enabled(_ context.Context, l slog.Level) bool { return l >= slog.LevelWarn }
func (w *warnings) Handle(_ context.Context, rec slog.Record) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.msgs = append(w.msgs, rec.Message)
	return nil
}
func (w *warnings) WithAttrs([]slog.Attr) slog.Handler { return w }
func (w *warnings) WithGroup(string) slog.Handler      { return w }

func (w *warnings) count() int {
	w.mu.Lock()
	defer w.mu.Unlock()
	return len(w.msgs)
}

// A log flowd cannot read stores nothing and never shrinks the input; from the third failed read in a row the session
// pauses, with one Warn. Once the log reads again the stage is asked with the full budget.
func TestRecap_streamError(t *testing.T) {
	r, now, rc, lg := recapRig(t)
	warns := &warnings{}
	r.svc.Log = slog.New(warns)
	lg.err = flowdproto.ErrUnavailable
	text := long(helper.RecapItemRunes)
	evs, ends := turns(t, 2, text, text, text) // 4504 runes a turn: one chunk at the full budget only
	id := dueSession(t, r, lg, evs, ends[1], now.Add(-time.Hour))
	for range 4 {
		recapPass(t, r)
	}
	f := r.svc.recapFails[id]
	if len(rc.inputs()) != 0 || row(t, r, id).RecapSeq != 0 || lg.readCount() != 3 || f.reads != 3 ||
		f.input != 0 || f.until.Sub(*now) != recapPauses[0] || warns.count() != 1 {
		t.Fatalf("calls %d, failures %+v, reads %d, warnings %v", len(rc.inputs()), f, lg.readCount(), warns.msgs)
	}
	lg.mu.Lock()
	lg.err = nil
	lg.mu.Unlock()
	*now = now.Add(recapPauses[0])
	recapPass(t, r)
	if in := rc.inputs(); len(in) != 1 || len(in[0].Delta) != 8 || row(t, r, id).RecapSeq != ends[1] {
		t.Errorf("after the reads recovered: %+v", in)
	}
}

// flowd knowing no such session or log: nothing can ever be read, the cursor moves to the turn end without an entry.
func TestRecap_logNotFound(t *testing.T) {
	r, now, rc, lg := recapRig(t)
	lg.err = fmt.Errorf("events: %w", flowdproto.ErrNotFound)
	id := dueSession(t, r, lg, nil, 7, now.Add(-time.Hour))
	recapPass(t, r)
	if se := row(t, r, id); se.RecapSeq != 7 || len(rc.inputs()) != 0 || len(entryTexts(t, r, id)) != 0 ||
		len(r.svc.recapFails) != 0 {
		t.Errorf("cursor %d, calls %d, failures %v", se.RecapSeq, len(rc.inputs()), r.svc.recapFails)
	}
}

// archivedSession makes a session whose log is evs, mirrored as m, and archives it: its host is stopped and removed,
// as an archive does, and the row marked archived.
func archivedSession(t *testing.T, r *rig, lg *recapLog, evs []event.Event, m Mirror) string {
	t.Helper()
	id := newSession(t, r)
	lg.mu.Lock()
	lg.logs[id] = evs
	lg.mu.Unlock()
	if err := r.svc.Store.ApplyMirror(t.Context(), id, m); err != nil {
		t.Fatal(err)
	}
	if err := r.sb.api.StopSession(t.Context(), id, true); err != nil {
		t.Fatal(err)
	}
	if err := r.svc.Store.Archive(t.Context(), id, false); err != nil {
		t.Fatal(err)
	}
	return id
}

// entryEnds is each recap entry's to_seq.
func entryEnds(t *testing.T, r *rig, id string) []int64 {
	t.Helper()
	es, err := r.svc.Store.RecapEntries(t.Context(), id)
	if err != nil {
		t.Fatal(err)
	}
	out := []int64{}
	for _, e := range es {
		out = append(out, e.ToSeq)
	}
	return out
}

// An archived session's cut-off last turn with owner text is a stage up to the last seq read; one without text is
// dropped. Both passes close, the rows are never read again, and nothing is logged as Warn.
func TestRecap_archivedCutOff(t *testing.T) {
	r, now, rc, lg := recapRig(t)
	warns := &warnings{}
	r.svc.Log = slog.New(warns)
	// The finished turn alone fills the budget: the cut-off turn is a stage of its own.
	big := long(helper.RecapItemRunes)
	var fin []event.Event
	for i := range helper.RecapDeltaRunes/helper.RecapItemRunes + 1 {
		fin = append(fin, owner(t, int64(i+1), big))
	}
	end := int64(len(fin) + 1)
	fin = append(fin, turnEnd(t, end))
	mirror := Mirror{LastSeq: end + 1, At: *now, TurnStarted: true}
	text := archivedSession(t, r, lg, append(slices.Clone(fin), owner(t, end+1, long(300)),
		agentText(t, end+2, "working"), recapEv(t, end+3, event.KindToolStarted, []byte(`{}`))), mirror)
	bare := archivedSession(t, r, lg, append(slices.Clone(fin), recapEv(t, end+1, event.KindCommitsAdded,
		event.CommitsAdded{Repo: "trick77/toolkit", Count: 1})), mirror)
	if n := recapPass(t, r); n != 3 || len(rc.inputs()) != 3 {
		t.Fatalf("stored %d, calls %d", n, len(rc.inputs()))
	}
	if got := entryEnds(t, r, text); !slices.Equal(got, []int64{end, end + 3}) {
		t.Errorf("with text: entries up to %v", got)
	}
	if got := entryEnds(t, r, bare); !slices.Equal(got, []int64{end}) {
		t.Errorf("without text: entries up to %v", got)
	}
	for _, id := range []string{text, bare} {
		if se := row(t, r, id); !se.RecapClosed {
			t.Errorf("%s: not closed", id)
		}
	}
	reads := lg.readCount()
	if recapPass(t, r); lg.readCount() != reads || len(rc.inputs()) != 3 || warns.count() != 0 {
		t.Errorf("read again %d, calls %d, warnings %v", lg.readCount()-reads, len(rc.inputs()), warns.msgs)
	}
}

// A short stage the live pass skipped gets an entry once the session is archived without a recap: the archive moves
// the cursor back and the first stage is recapped however short. A live session with the same exchange gets none,
// and neither does an archived one that has a recap already; both archived rows close.
func TestRecap_archivedShort(t *testing.T) {
	r, now, rc, lg := recapRig(t)
	ctx := t.Context()
	evs := []event.Event{owner(t, 2, "thanks"), agentText(t, 3, "you are welcome"), turnEnd(t, 4)}
	live := dueSession(t, r, lg, evs, 4, now.Add(-time.Hour))
	archived := dueSession(t, r, lg, evs, 4, now.Add(-time.Hour))
	recapped := dueSession(t, r, lg, evs, 4, now.Add(-time.Hour))
	if ok, err := r.svc.Store.AddRecap(ctx, recapped, false, 0, 1, 1, "old entry", "old recap", *now); err != nil || !ok {
		t.Fatal(ok, err)
	}
	if n := recapPass(t, r); n != 0 || len(rc.inputs()) != 0 {
		t.Fatalf("live pass: stored %d, calls %d", n, len(rc.inputs()))
	}
	for _, id := range []string{archived, recapped} {
		if row(t, r, id).RecapSeq != 4 {
			t.Fatalf("live pass left %s's cursor", id)
		}
		if err := r.svc.Store.Archive(ctx, id, false); err != nil {
			t.Fatal(err)
		}
	}
	if n := recapPass(t, r); n != 1 {
		t.Fatalf("stored %d", n)
	}
	if in := rc.inputs(); len(in) != 1 || len(in[0].Delta) != 2 || in[0].Delta[0].Text != "thanks" {
		t.Errorf("input %+v", in)
	}
	if se := row(t, r, archived); se.RecapSeq != 4 || se.Recap != "recap 1" || !se.RecapClosed ||
		!slices.Equal(entryTexts(t, r, archived), []string{"entry 1"}) {
		t.Errorf("archived: cursor %d recap %q closed %v", se.RecapSeq, se.Recap, se.RecapClosed)
	}
	if se := row(t, r, live); se.RecapSeq != 4 || se.Recap != "" || len(entryTexts(t, r, live)) != 0 {
		t.Errorf("live: cursor %d recap %q", se.RecapSeq, se.Recap)
	}
	if se := row(t, r, recapped); se.RecapSeq != 4 || se.Recap != "old recap" || !se.RecapClosed ||
		!slices.Equal(entryTexts(t, r, recapped), []string{"old entry"}) {
		t.Errorf("recapped: cursor %d recap %q closed %v", se.RecapSeq, se.Recap, se.RecapClosed)
	}
}

// A child is never due, live with a finished turn or archived with its final pass open; its parent is.
func TestRecapDue_noChild(t *testing.T) {
	r, now, _, _ := recapRig(t)
	ctx := t.Context()
	par := newSession(t, r)
	for _, archived := range []bool{false, true} {
		id := newSession(t, r)
		childOf(t, r, par, id)
		if err := r.svc.Store.ApplyMirror(ctx, id, Mirror{LastSeq: 1000, TurnEnded: true, At: *now}); err != nil {
			t.Fatal(err)
		}
		if archived {
			if err := r.svc.Store.Archive(ctx, id, false); err != nil {
				t.Fatal(err)
			}
			if !row(t, r, id).RecapClosed {
				t.Error("a child's archive left its recap open")
			}
			if _, err := r.svc.Store.(SQL).DB.ExecContext(ctx, `UPDATE sessions SET recap_closed = 0 WHERE id = ?`,
				id); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := r.svc.Store.ApplyMirror(ctx, par, Mirror{LastSeq: 1000, TurnEnded: true, At: *now}); err != nil {
		t.Fatal(err)
	}
	if due, err := r.svc.Store.RecapDue(ctx, *now, now.Add(-DefaultRecapEvery)); err != nil || len(due) != 1 || due[0].ID != par {
		t.Errorf("due live %v %v", due, err)
	}
	if err := r.svc.Store.Archive(ctx, par, false); err != nil {
		t.Fatal(err)
	}
	if due, err := r.svc.Store.RecapDue(ctx, *now, now.Add(-DefaultRecapEvery)); err != nil || len(due) != 1 || due[0].ID != par {
		t.Errorf("due archived %v %v", due, err)
	}
}

// A run that read a live row writes nothing once the owner archived it meanwhile: neither a short stage's cursor-only
// move nor an entry. The final pass then reads from the start and recaps the short stage.
func TestRecap_liveRunAtArchive(t *testing.T) {
	r, now, rc, lg := recapRig(t)
	ctx := t.Context()
	short := dueSession(t, r, lg, []event.Event{owner(t, 1, "thanks"), agentText(t, 2, "welcome"), turnEnd(t, 3)}, 3,
		now.Add(-time.Hour))
	big := dueSession(t, r, lg, []event.Event{owner(t, 1, long(300)), turnEnd(t, 2)}, 2, now.Add(-time.Hour))
	seen := []Session{row(t, r, short), row(t, r, big)}
	for _, se := range seen {
		if err := r.svc.Store.Archive(ctx, se.ID, false); err != nil {
			t.Fatal(err)
		}
	}
	for _, se := range seen {
		if n := r.svc.recapOne(ctx, lg, se); n != 0 {
			t.Errorf("%s: stored %d", se.ID, n)
		}
		if got := row(t, r, se.ID); got.RecapSeq != 0 || got.Recap != "" || got.RecapClosed ||
			len(entryTexts(t, r, se.ID)) != 0 {
			t.Errorf("%s: cursor %d, recap %q, closed %v", se.ID, got.RecapSeq, got.Recap, got.RecapClosed)
		}
	}
	if len(rc.inputs()) != 1 {
		t.Fatalf("live run calls %d", len(rc.inputs()))
	}
	if n := recapPass(t, r); n != 2 {
		t.Fatalf("final pass stored %d", n)
	}
	if se := row(t, r, short); se.RecapSeq != 3 || !se.RecapClosed || len(entryTexts(t, r, short)) != 1 {
		t.Errorf("short: cursor %d, closed %v, entries %v", se.RecapSeq, se.RecapClosed, entryTexts(t, r, short))
	}
}
