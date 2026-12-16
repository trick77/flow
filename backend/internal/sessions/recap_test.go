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

// runningSession makes a session whose turn started at started and whose log is evs, mirrored up to their last seq.
func runningSession(t *testing.T, r *rig, lg *recapLog, evs []event.Event, started time.Time) string {
	t.Helper()
	id := newSession(t, r)
	lg.mu.Lock()
	lg.logs[id] = evs
	lg.mu.Unlock()
	if err := r.svc.Store.ApplyMirror(t.Context(), id,
		Mirror{LastSeq: evs[len(evs)-1].Seq, At: started, TurnStarted: true}); err != nil {
		t.Fatal(err)
	}
	return id
}

// logMore appends evs to the session's log and mirrors them as the follower would: turnEnded when the last is the
// turn's end.
func logMore(t *testing.T, r *rig, lg *recapLog, id string, at time.Time, turnEnded bool, evs ...event.Event) {
	t.Helper()
	lg.mu.Lock()
	lg.logs[id] = append(lg.logs[id], evs...)
	lg.mu.Unlock()
	if err := r.svc.Store.ApplyMirror(t.Context(), id,
		Mirror{LastSeq: evs[len(evs)-1].Seq, At: at, TurnEnded: turnEnded}); err != nil {
		t.Fatal(err)
	}
}

// entryRanges is each recap entry's (from, to] as [from, to].
func entryRanges(t *testing.T, r *rig, id string) [][2]int64 {
	t.Helper()
	es, err := r.svc.Store.RecapEntries(t.Context(), id)
	if err != nil {
		t.Fatal(err)
	}
	out := [][2]int64{}
	for _, e := range es {
		out = append(out, [2]int64{e.FromSeq, e.ToSeq})
	}
	return out
}

// A turn still running is recapped once it is RecapEvery old, marked running for the helper, and again every
// RecapEvery from only what it logged since; once it ends, the ordinary rule recaps the rest. Every event lands in
// exactly one entry.
func TestRecap_runningTurn(t *testing.T) {
	r, now, rc, lg := recapRig(t)
	start := *now
	id := runningSession(t, r, lg, []event.Event{owner(t, 1, "build "+long(300)), agentText(t, 2, "starting "+long(250))},
		start)
	at := func(d time.Duration) { *now = start.Add(d) }

	at(14 * time.Minute)
	if recapPass(t, r); len(rc.inputs()) != 0 || lg.readCount() != 0 {
		t.Fatalf("14 min: calls %d, reads %d", len(rc.inputs()), lg.readCount())
	}
	at(15 * time.Minute)
	if n := recapPass(t, r); n != 1 {
		t.Fatalf("15 min: stored %d", n)
	}
	in := rc.inputs()
	want := []helper.RecapItem{{Kind: helper.RecapOwner, Text: "build " + long(300)},
		{Kind: helper.RecapAgent, Text: "starting " + long(250)}}
	if len(in) != 1 || !in[0].Running || !slices.Equal(in[0].Delta, want) {
		t.Fatalf("15 min: inputs %+v", in)
	}
	if se := row(t, r, id); se.RecapSeq != 2 || se.Recap != "recap 1" || se.RecapPendingAt == nil ||
		!se.RecapPendingAt.Equal(now.Truncate(time.Millisecond)) {
		t.Fatalf("15 min: cursor %d, recap %q, pending %v", se.RecapSeq, se.Recap, se.RecapPendingAt)
	}
	reads := lg.readCount()
	if recapPass(t, r); len(rc.inputs()) != 1 || lg.readCount() != reads {
		t.Fatalf("looked again at once: calls %d, reads %d", len(rc.inputs()), lg.readCount()-reads)
	}

	logMore(t, r, lg, id, start.Add(20*time.Minute), false, agentText(t, 3, "phase two "+long(250)),
		recapEv(t, 4, event.KindCommitsAdded, event.CommitsAdded{Repo: "trick77/toolkit", Count: 1}))
	at(29 * time.Minute)
	if recapPass(t, r); len(rc.inputs()) != 1 || lg.readCount() != reads {
		t.Fatalf("29 min: calls %d", len(rc.inputs()))
	}
	at(30 * time.Minute)
	if n := recapPass(t, r); n != 1 {
		t.Fatalf("30 min: stored %d", n)
	}
	in = rc.inputs()
	want = []helper.RecapItem{{Kind: helper.RecapCommit, Text: "1 commit(s) in trick77/toolkit"},
		{Kind: helper.RecapAgent, Text: "phase two " + long(250)}}
	if len(in) != 2 || !in[1].Running || !slices.Equal(in[1].Delta, want) || !slices.Equal(in[1].Entries, []string{"entry 1"}) {
		t.Fatalf("30 min: inputs %+v", in)
	}

	// The turn ends: the rest waits for the ordinary rule, from the last look on.
	logMore(t, r, lg, id, start.Add(31*time.Minute), true, agentText(t, 5, "all done "+long(250)), turnEnd(t, 6))
	at(44 * time.Minute)
	if recapPass(t, r); len(rc.inputs()) != 2 {
		t.Fatalf("44 min: calls %d", len(rc.inputs()))
	}
	at(45 * time.Minute)
	if n := recapPass(t, r); n != 1 {
		t.Fatalf("45 min: stored %d", n)
	}
	in = rc.inputs()
	if len(in) != 3 || in[2].Running || !slices.Equal(in[2].Delta,
		[]helper.RecapItem{{Kind: helper.RecapAgent, Text: "all done " + long(250)},
			{Kind: helper.RecapTurnEnd, Text: "the turn finished"}}) {
		t.Fatalf("45 min: inputs %+v", in)
	}
	if got := entryRanges(t, r, id); !slices.Equal(got, [][2]int64{{1, 2}, {3, 4}, {5, 6}}) {
		t.Errorf("entries %v", got)
	}
	if se := row(t, r, id); se.RecapSeq != 6 || se.RecapPendingAt != nil {
		t.Errorf("cursor %d, pending %v", se.RecapSeq, se.RecapPendingAt)
	}
	at(2 * time.Hour)
	if recapPass(t, r); len(rc.inputs()) != 3 {
		t.Errorf("recapped again: calls %d", len(rc.inputs()))
	}
}

// A running turn that said almost nothing costs no call and writes nothing: its cursor stays, the next look waits an
// interval, and the slice goes into the next recap with what followed it. So does one whose plan waits for the
// person's decision, until it is decided.
func TestRecap_runningTurnSmall(t *testing.T) {
	r, now, rc, lg := recapRig(t)
	start := *now
	at := func(d time.Duration) { *now = start.Add(d) }
	small := runningSession(t, r, lg, []event.Event{owner(t, 1, "go"), agentText(t, 2, "ok")}, start)
	plan := runningSession(t, r, lg, []event.Event{owner(t, 1, "plan it"),
		recapEv(t, 2, event.KindPlanProposed, event.PlanProposed{RequestID: "a", Plan: "# The plan"})}, start)

	at(15 * time.Minute)
	if n := recapPass(t, r); n != 0 || len(rc.inputs()) != 0 || lg.readCount() != 2 {
		t.Fatalf("15 min: stored %d, calls %d, reads %d", n, len(rc.inputs()), lg.readCount())
	}
	for _, id := range []string{small, plan} {
		if se := row(t, r, id); se.RecapSeq != 0 || se.RecapPendingAt == nil || len(entryTexts(t, r, id)) != 0 {
			t.Fatalf("%s: cursor %d, pending %v", id, se.RecapSeq, se.RecapPendingAt)
		}
	}
	at(16 * time.Minute)
	if recapPass(t, r); lg.readCount() != 2 {
		t.Fatalf("16 min: read again %d", lg.readCount()-2)
	}

	logMore(t, r, lg, small, start.Add(20*time.Minute), false, agentText(t, 3, long(300)))
	logMore(t, r, lg, plan, start.Add(20*time.Minute), false,
		recapEv(t, 3, event.KindPlanResolved, event.PlanResolved{RequestID: "a", Decision: event.PlanDecisionApproved}))
	at(30 * time.Minute)
	if n := recapPass(t, r); n != 2 {
		t.Fatalf("30 min: stored %d", n)
	}
	byDelta := map[string][]helper.RecapItem{}
	for _, in := range rc.inputs() {
		byDelta[in.Delta[0].Text] = in.Delta
	}
	if got := byDelta["go"]; !slices.Equal(got, []helper.RecapItem{{Kind: helper.RecapOwner, Text: "go"},
		{Kind: helper.RecapAgent, Text: long(300)}}) {
		t.Errorf("small: delta %+v", got)
	}
	if got := byDelta["plan it"]; !slices.Equal(got, []helper.RecapItem{{Kind: helper.RecapOwner, Text: "plan it"},
		{Kind: helper.RecapPlan, Text: "# The plan"}}) {
		t.Errorf("plan: delta %+v", got)
	}
	if got := entryRanges(t, r, small); !slices.Equal(got, [][2]int64{{1, 3}}) {
		t.Errorf("small: entries %v", got)
	}
	if got := entryRanges(t, r, plan); !slices.Equal(got, [][2]int64{{1, 3}}) {
		t.Errorf("plan: entries %v", got)
	}
}

// A helper failure on a running turn's slice, with the cursor already inside the turn, pauses as on a finished turn,
// and the slice is recapped whole once the pause is over.
func TestRecap_runningTurnFailure(t *testing.T) {
	r, now, rc, lg := recapRig(t)
	start := *now
	at := func(d time.Duration) { *now = start.Add(d) }
	fail := false
	rc.answer = func(n int, _ helper.RecapInput) (helper.RecapResult, bool) {
		if fail {
			return helper.RecapResult{}, false
		}
		return helper.RecapResult{Entry: fmt.Sprintf("entry %d", n), Recap: "recap"}, true
	}
	id := runningSession(t, r, lg, []event.Event{owner(t, 1, long(300))}, start)
	at(15 * time.Minute)
	if n := recapPass(t, r); n != 1 || row(t, r, id).RecapSeq != 1 {
		t.Fatalf("first slice: stored %d", n)
	}
	logMore(t, r, lg, id, start.Add(20*time.Minute), false, agentText(t, 2, long(300)))
	fail = true
	for i := range recapPauseAfter {
		at(30*time.Minute + time.Duration(i)*time.Minute)
		recapPass(t, r)
	}
	at(33 * time.Minute)
	recapPass(t, r)
	r.svc.mu.Lock()
	f := r.svc.recapFails[id]
	r.svc.mu.Unlock()
	if len(rc.inputs()) != 1+recapPauseAfter || f.seq != 1 || f.helper != recapPauseAfter || f.input != 0 ||
		!f.until.Equal(start.Add(32*time.Minute+recapPauses[0])) {
		t.Fatalf("calls %d, failures %+v", len(rc.inputs()), f)
	}
	if se := row(t, r, id); se.RecapSeq != 1 || len(entryTexts(t, r, id)) != 1 {
		t.Fatalf("stored while failing: cursor %d", se.RecapSeq)
	}
	fail = false
	at(32*time.Minute + recapPauses[0])
	if n := recapPass(t, r); n != 1 {
		t.Fatalf("after the pause: stored %d", n)
	}
	if got := entryRanges(t, r, id); !slices.Equal(got, [][2]int64{{1, 1}, {2, 2}}) {
		t.Errorf("entries %v", got)
	}
	r.svc.mu.Lock()
	_, failing := r.svc.recapFails[id]
	r.svc.mu.Unlock()
	if failing {
		t.Error("failures kept after a success")
	}
}

// A restart between two looks at a running turn (a new service over the same database) neither repeats the look nor
// recaps a slice twice: what is due and where the cursor stands are on the row.
func TestRecap_runningTurnRestart(t *testing.T) {
	r, now, rc, lg := recapRig(t)
	start := *now
	at := func(d time.Duration) { *now = start.Add(d) }
	id := runningSession(t, r, lg, []event.Event{owner(t, 1, long(300))}, start)
	at(15 * time.Minute)
	if n := recapPass(t, r); n != 1 {
		t.Fatalf("stored %d", n)
	}
	logMore(t, r, lg, id, start.Add(16*time.Minute), false, agentText(t, 2, long(300)))
	r.svc = &Service{Store: r.svc.Store, Projects: r.svc.Projects, Sandboxes: r.svc.Sandboxes, Hub: r.hub,
		Log: r.svc.Log, Now: r.svc.Now, Recaps: rc}
	at(20 * time.Minute)
	if recapPass(t, r); len(rc.inputs()) != 1 {
		t.Fatalf("after the restart: calls %d", len(rc.inputs()))
	}
	at(30 * time.Minute)
	if n := recapPass(t, r); n != 1 || len(rc.inputs()) != 2 {
		t.Fatalf("30 min: stored %d, calls %d", n, len(rc.inputs()))
	}
	if got := entryRanges(t, r, id); !slices.Equal(got, [][2]int64{{1, 1}, {2, 2}}) {
		t.Errorf("entries %v", got)
	}
}

// A finished turn waiting and the next turn running for RecapEvery meet in one pass: one call over both, marked
// running, the entry up to the last seq read, the next look an interval away.
func TestRecap_runningTurnAfterFinished(t *testing.T) {
	r, now, rc, lg := recapRig(t)
	start := *now
	id := dueSession(t, r, lg, []event.Event{owner(t, 1, "first "+long(300)), agentText(t, 2, "done"), turnEnd(t, 3)}, 3,
		start)
	logMore(t, r, lg, id, start, false, owner(t, 4, "second "+long(300)), agentText(t, 5, "working"))
	if err := r.svc.Store.ApplyMirror(t.Context(), id, Mirror{LastSeq: 5, At: start, TurnStarted: true}); err != nil {
		t.Fatal(err)
	}
	*now = start.Add(15 * time.Minute)
	if n := recapPass(t, r); n != 1 {
		t.Fatalf("stored %d", n)
	}
	in := rc.inputs()
	want := []helper.RecapItem{{Kind: helper.RecapOwner, Text: "first " + long(300)}, {Kind: helper.RecapAgent, Text: "done"},
		{Kind: helper.RecapOwner, Text: "second " + long(300)}, {Kind: helper.RecapAgent, Text: "working"}}
	if len(in) != 1 || !in[0].Running || !slices.Equal(in[0].Delta, want) {
		t.Fatalf("inputs %+v", in)
	}
	se := row(t, r, id)
	if se.RecapSeq != 5 || se.RecapPendingAt == nil || !se.RecapPendingAt.Equal(now.Truncate(time.Millisecond)) ||
		!slices.Equal(entryRanges(t, r, id), [][2]int64{{1, 5}}) {
		t.Errorf("cursor %d, pending %v, entries %v", se.RecapSeq, se.RecapPendingAt, entryRanges(t, r, id))
	}
}

// A look that read the turn's end before the mirror did leaves no stamp once the mirror has it: the next turn's end
// must not inherit it and be due at once. Neither does a turn a stop cut off after a look.
func TestRecap_runningTurnStampCleared(t *testing.T) {
	r, now, rc, lg := recapRig(t)
	start := *now
	ended := runningSession(t, r, lg, []event.Event{owner(t, 1, long(300)), agentText(t, 2, "working")}, start)
	lg.mu.Lock()
	lg.logs[ended] = append(lg.logs[ended], turnEnd(t, 3))
	lg.mu.Unlock()
	cut := runningSession(t, r, lg, []event.Event{owner(t, 1, long(300))}, start)
	*now = start.Add(15 * time.Minute)
	if n := recapPass(t, r); n != 2 {
		t.Fatalf("stored %d", n)
	}
	if got := entryRanges(t, r, ended); !slices.Equal(got, [][2]int64{{1, 3}}) {
		t.Errorf("ended: entries %v", got)
	}
	for _, in := range rc.inputs() {
		if in.Running != (len(in.Delta) == 1) { // the ended turn's slice holds its reply too, and is finished
			t.Errorf("input %+v", in)
		}
	}
	for _, id := range []string{ended, cut} {
		if se := row(t, r, id); se.RecapPendingAt == nil {
			t.Fatalf("%s: no stamp after the look", id)
		}
	}
	if err := r.svc.Store.ApplyMirror(t.Context(), ended, Mirror{LastSeq: 3, At: *now, TurnEnded: true}); err != nil {
		t.Fatal(err)
	}
	if err := r.svc.Store.ApplyMirror(t.Context(), cut, Mirror{At: *now, TurnEnded: true}); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{ended, cut} {
		if se := row(t, r, id); se.RecapPendingAt != nil {
			t.Errorf("%s: stamp %v kept past the turn", id, se.RecapPendingAt)
		}
	}
}

// An archived session whose cursor stands inside a turn its partial recap covered: the final pass recaps the rest of
// the turn from the cursor on, not as running, and closes.
func TestRecap_runningTurnArchived(t *testing.T) {
	r, now, rc, lg := recapRig(t)
	start := *now
	id := runningSession(t, r, lg, []event.Event{owner(t, 1, long(300))}, start)
	*now = start.Add(15 * time.Minute)
	if n := recapPass(t, r); n != 1 {
		t.Fatalf("stored %d", n)
	}
	logMore(t, r, lg, id, start.Add(16*time.Minute), false, agentText(t, 2, "the rest "+long(300)))
	if err := r.svc.Store.Archive(t.Context(), id, false); err != nil {
		t.Fatal(err)
	}
	if n := recapPass(t, r); n != 1 {
		t.Fatalf("final pass stored %d", n)
	}
	in := rc.inputs()
	if len(in) != 2 || in[1].Running || !slices.Equal(in[1].Delta,
		[]helper.RecapItem{{Kind: helper.RecapAgent, Text: "the rest " + long(300)},
			{Kind: helper.RecapTurnEnd, Text: "the session was archived before the turn ended"}}) {
		t.Fatalf("inputs %+v", in)
	}
	if se := row(t, r, id); se.RecapSeq != 2 || !se.RecapClosed ||
		!slices.Equal(entryRanges(t, r, id), [][2]int64{{1, 1}, {2, 2}}) {
		t.Errorf("cursor %d, closed %v, entries %v", se.RecapSeq, se.RecapClosed, entryRanges(t, r, id))
	}
}

func turnEndAs(t *testing.T, seq int64, o event.TurnOutcome) event.Event {
	return recapEv(t, seq, event.KindTurnEnded, event.TurnEnded{Outcome: o})
}

// recapFailsOf is the session's failure state.
func recapFailsOf(r *rig, id string) recapFail {
	r.svc.mu.Lock()
	defer r.svc.mu.Unlock()
	return r.svc.recapFails[id]
}

// The short rest of a turn an entry found running gets its own entry, with how the turn ended, also when the session
// went quiet (a small stage is skipped there) and while it stays busy (a small stage waits there): else the recap
// would say the turn is under way for good.
func TestRecap_runningTurnShortRest(t *testing.T) {
	r, now, rc, lg := recapRig(t)
	start := *now
	at := func(d time.Duration) { *now = start.Add(d) }
	quiet := runningSession(t, r, lg, []event.Event{owner(t, 1, "quiet "+long(300))}, start)
	busy := runningSession(t, r, lg, []event.Event{owner(t, 1, "busy "+long(300))}, start)
	at(15 * time.Minute)
	if n := recapPass(t, r); n != 2 {
		t.Fatalf("running looks stored %d", n)
	}
	logMore(t, r, lg, quiet, start.Add(16*time.Minute), true, agentText(t, 2, "Done, merged."), turnEnd(t, 3))
	logMore(t, r, lg, busy, start.Add(29*time.Minute), true, agentText(t, 2, "Done, merged."),
		turnEndAs(t, 3, event.TurnOutcomeInterrupted))
	at(31 * time.Minute)
	if n := recapPass(t, r); n != 2 {
		t.Fatalf("rest stored %d", n)
	}
	in := rc.inputs()
	if len(in) != 4 {
		t.Fatalf("calls %d", len(in))
	}
	got := map[string]helper.RecapItem{}
	for _, x := range in[2:] {
		if x.Running || len(x.Delta) != 2 || x.Delta[0] != (helper.RecapItem{Kind: helper.RecapAgent, Text: "Done, merged."}) {
			t.Fatalf("input %+v", x)
		}
		got[x.Delta[1].Text] = x.Delta[1]
	}
	if _, ok := got["the turn finished"]; !ok {
		t.Errorf("quiet: end items %+v", got)
	}
	if _, ok := got["the turn was interrupted"]; !ok {
		t.Errorf("busy: end items %+v", got)
	}
	for _, id := range []string{quiet, busy} {
		if se := row(t, r, id); se.RecapSeq != 3 || !slices.Equal(entryRanges(t, r, id), [][2]int64{{1, 1}, {2, 3}}) {
			t.Errorf("%s: cursor %d, entries %v", id, se.RecapSeq, entryRanges(t, r, id))
		}
	}
}

// The archived final pass does the same with the short rest of a turn an entry found running.
func TestRecap_runningTurnShortRestArchived(t *testing.T) {
	r, now, rc, lg := recapRig(t)
	start := *now
	id := runningSession(t, r, lg, []event.Event{owner(t, 1, long(300))}, start)
	*now = start.Add(15 * time.Minute)
	if n := recapPass(t, r); n != 1 {
		t.Fatalf("running look stored %d", n)
	}
	logMore(t, r, lg, id, start.Add(16*time.Minute), true, agentText(t, 2, "Done."), turnEnd(t, 3))
	if err := r.svc.Store.Archive(t.Context(), id, false); err != nil {
		t.Fatal(err)
	}
	if n := recapPass(t, r); n != 1 {
		t.Fatalf("final pass stored %d", n)
	}
	in := rc.inputs()
	if len(in) != 2 || in[1].Running || !slices.Equal(in[1].Delta, []helper.RecapItem{
		{Kind: helper.RecapAgent, Text: "Done."}, {Kind: helper.RecapTurnEnd, Text: "the turn finished"}}) {
		t.Fatalf("inputs %+v", in)
	}
	if se := row(t, r, id); se.RecapSeq != 3 || !se.RecapClosed ||
		!slices.Equal(entryRanges(t, r, id), [][2]int64{{1, 1}, {2, 3}}) {
		t.Errorf("cursor %d, closed %v, entries %v", se.RecapSeq, se.RecapClosed, entryRanges(t, r, id))
	}
}

// A cursor a skip moved into a turn no entry ends in forces nothing: the short rest is a small stage like any,
// skipped once the session is quiet.
func TestRecap_skipIntoTurnStaysSmall(t *testing.T) {
	r, now, rc, lg := recapRig(t)
	start := *now
	id := dueSession(t, r, lg, []event.Event{owner(t, 1, long(300)), agentText(t, 2, "done"), turnEnd(t, 3)}, 3,
		start.Add(-time.Hour))
	if n := recapPass(t, r); n != 1 {
		t.Fatalf("first turn stored %d", n)
	}
	logMore(t, r, lg, id, start, false, owner(t, 4, "go on"), agentText(t, 5, "stuck "+long(300)))
	// What the skip after failing through every pause writes: the cursor moves, no entry.
	if ok, err := r.svc.Store.AddRecap(t.Context(), id, false, 3, 5, 3, "", "", *now); err != nil || !ok {
		t.Fatalf("skip: %v, %v", ok, err)
	}
	logMore(t, r, lg, id, start.Add(time.Minute), true, agentText(t, 6, "Done."), turnEnd(t, 7))
	*now = start.Add(40 * time.Minute)
	recapPass(t, r)
	if se := row(t, r, id); len(rc.inputs()) != 1 || se.RecapSeq != 7 ||
		!slices.Equal(entryRanges(t, r, id), [][2]int64{{1, 3}}) {
		t.Errorf("calls %d, cursor %d, entries %v", len(rc.inputs()), se.RecapSeq, entryRanges(t, r, id))
	}
}

// A turn an entry found running stays forced after a skip moved the cursor on inside it: its short rest still gets
// an entry, so the recap stops saying the turn is under way.
func TestRecap_skipAfterRunningEntry(t *testing.T) {
	r, now, rc, lg := recapRig(t)
	start := *now
	id := runningSession(t, r, lg, []event.Event{owner(t, 1, long(300))}, start)
	*now = start.Add(15 * time.Minute)
	if n := recapPass(t, r); n != 1 {
		t.Fatalf("running look stored %d", n)
	}
	logMore(t, r, lg, id, start.Add(16*time.Minute), false, agentText(t, 2, "stuck "+long(300)))
	if ok, err := r.svc.Store.AddRecap(t.Context(), id, false, 1, 2, 0, "", "", *now); err != nil || !ok {
		t.Fatalf("skip: %v, %v", ok, err)
	}
	logMore(t, r, lg, id, start.Add(17*time.Minute), true, agentText(t, 3, "Done."), turnEnd(t, 4))
	*now = start.Add(40 * time.Minute)
	if n := recapPass(t, r); n != 1 {
		t.Fatalf("rest stored %d", n)
	}
	in := rc.inputs()
	if len(in) != 2 || in[1].Running || !slices.Equal(in[1].Delta, []helper.RecapItem{
		{Kind: helper.RecapAgent, Text: "Done."}, {Kind: helper.RecapTurnEnd, Text: "the turn finished"}}) {
		t.Fatalf("inputs %+v", in)
	}
	if got := entryRanges(t, r, id); !slices.Equal(got, [][2]int64{{1, 1}, {3, 4}}) {
		t.Errorf("entries %v", got)
	}
}

// A running look that read past a turn's end stores an entry ending between turns (a pull request snapshot after the
// turn.ended): the turn.started that follows says the next turn is no rest of a running one, its short reply stays a
// small stage.
func TestRecap_cursorBetweenTurns(t *testing.T) {
	r, now, rc, lg := recapRig(t)
	start := *now
	id := runningSession(t, r, lg, []event.Event{owner(t, 1, long(300)), agentText(t, 2, "done"), turnEnd(t, 3),
		recapEv(t, 4, event.KindPullRequestsUpdated, event.PullRequestsUpdated{Items: []event.PullRequestItem{
			{Repo: "trick77/flow", Number: 7, Title: "fix", State: event.PullRequestStateOpen}}})}, start)
	*now = start.Add(15 * time.Minute)
	if n := recapPass(t, r); n != 1 || row(t, r, id).RecapSeq != 4 {
		t.Fatalf("running look stored %d, cursor %d", n, row(t, r, id).RecapSeq)
	}
	logMore(t, r, lg, id, start.Add(16*time.Minute), true, owner(t, 5, "next"),
		recapEv(t, 6, event.KindTurnStarted, event.TurnStarted{}), agentText(t, 7, "ok"), turnEnd(t, 8))
	*now = start.Add(40 * time.Minute)
	recapPass(t, r)
	if se := row(t, r, id); len(rc.inputs()) != 1 || se.RecapSeq != 8 ||
		!slices.Equal(entryRanges(t, r, id), [][2]int64{{1, 4}}) {
		t.Errorf("calls %d, cursor %d, entries %v", len(rc.inputs()), se.RecapSeq, entryRanges(t, r, id))
	}
}

// A turn a sandbox stop cut off (status failed, turn_started_at kept) runs no more: it is not due as a running turn
// and gets no running call. Once the next bring-up logs its lost turn.ended, the ordinary rule recaps it.
func TestRecap_cutOffTurnNotRunning(t *testing.T) {
	r, now, rc, lg := recapRig(t)
	start := *now
	id := runningSession(t, r, lg, []event.Event{owner(t, 1, long(300))}, start)
	*now = start.Add(5 * time.Minute)
	r.svc.turnCutOff(t.Context(), row(t, r, id))
	if se := row(t, r, id); se.Status != string(event.SessionStatusFailed) || se.TurnStartedAt == nil {
		t.Fatalf("cut off: status %s, started %v", se.Status, se.TurnStartedAt)
	}
	*now = start.Add(20 * time.Minute)
	due, err := r.svc.Store.RecapDue(t.Context(), now.Add(-DefaultRecapQuiet), now.Add(-DefaultRecapEvery))
	if err != nil {
		t.Fatal(err)
	}
	if len(due) != 0 {
		t.Fatalf("due %v", due)
	}
	if recapInTurn(row(t, r, id), now.Add(-DefaultRecapEvery)) {
		t.Fatal("recapInTurn takes a cut-off turn")
	}
	if recapPass(t, r); len(rc.inputs()) != 0 || lg.readCount() != 0 {
		t.Fatalf("calls %d, reads %d", len(rc.inputs()), lg.readCount())
	}
	logMore(t, r, lg, id, start.Add(21*time.Minute), true, turnEndAs(t, 2, event.TurnOutcomeLost))
	*now = start.Add(36 * time.Minute)
	if n := recapPass(t, r); n != 1 {
		t.Fatalf("after the lost turn.ended: stored %d", n)
	}
	in := rc.inputs()
	if len(in) != 1 || in[0].Running || !slices.Equal(in[0].Delta, []helper.RecapItem{{Kind: helper.RecapOwner, Text: long(300)}}) {
		t.Fatalf("inputs %+v", in)
	}
	if got := entryRanges(t, r, id); !slices.Equal(got, [][2]int64{{1, 2}}) {
		t.Errorf("entries %v", got)
	}
}

// A turn an entry found running, then cut off by a stop: its lost turn.ended alone, nothing said, still ends in an
// entry that says so.
func TestRecap_cutOffAfterRunningEntry(t *testing.T) {
	r, now, rc, lg := recapRig(t)
	start := *now
	id := runningSession(t, r, lg, []event.Event{owner(t, 1, long(300))}, start)
	*now = start.Add(15 * time.Minute)
	if n := recapPass(t, r); n != 1 {
		t.Fatalf("running look stored %d", n)
	}
	*now = start.Add(20 * time.Minute)
	r.svc.turnCutOff(t.Context(), row(t, r, id))
	*now = start.Add(35 * time.Minute)
	if recapPass(t, r); len(rc.inputs()) != 1 {
		t.Fatalf("cut off: calls %d", len(rc.inputs()))
	}
	logMore(t, r, lg, id, start.Add(40*time.Minute), true, turnEndAs(t, 2, event.TurnOutcomeLost))
	*now = start.Add(56 * time.Minute)
	if n := recapPass(t, r); n != 1 {
		t.Fatalf("after the lost turn.ended: stored %d", n)
	}
	in := rc.inputs()
	if len(in) != 2 || in[1].Running || !slices.Equal(in[1].Delta,
		[]helper.RecapItem{{Kind: helper.RecapTurnEnd, Text: "the turn was cut off: its sandbox stopped"}}) {
		t.Fatalf("inputs %+v", in)
	}
	if got := entryRanges(t, r, id); !slices.Equal(got, [][2]int64{{1, 1}, {2, 2}}) {
		t.Errorf("entries %v", got)
	}
}

// A good read on a running turn with nothing worth an entry yet (postponed, the cursor stays) ends a row of failed
// reads: failures hours apart never add up to a pause. Three in a row still pause.
func TestRecap_runningTurnReadFailuresReset(t *testing.T) {
	r, now, _, lg := recapRig(t)
	start := *now
	at := func(d time.Duration) { *now = start.Add(d) }
	id := runningSession(t, r, lg, []event.Event{owner(t, 1, "go")}, start)
	setErr := func(err error) {
		lg.mu.Lock()
		lg.err = err
		lg.mu.Unlock()
	}
	for _, m := range []time.Duration{15, 31, 47} {
		setErr(flowdproto.ErrUnavailable)
		at(m * time.Minute)
		recapPass(t, r)
		if f := recapFailsOf(r, id); f.reads != 1 || !f.until.IsZero() {
			t.Fatalf("%d min: failures %+v", m, f)
		}
		if m == 47 {
			break
		}
		setErr(nil)
		at((m + 1) * time.Minute)
		recapPass(t, r)
		if f := recapFailsOf(r, id); f.reads != 0 {
			t.Fatalf("%d min: good read left failures %+v", m+1, f)
		}
		if se := row(t, r, id); se.RecapSeq != 0 || se.RecapPendingAt == nil || !se.RecapPendingAt.Equal(now.Truncate(time.Millisecond)) {
			t.Fatalf("%d min: not postponed: cursor %d, pending %v", m+1, se.RecapSeq, se.RecapPendingAt)
		}
	}
	at(48 * time.Minute)
	recapPass(t, r)
	at(49 * time.Minute)
	recapPass(t, r)
	if f := recapFailsOf(r, id); f.reads != recapPauseAfter || !f.until.Equal(now.Add(recapPauses[0])) {
		t.Errorf("three in a row: failures %+v", f)
	}
}
