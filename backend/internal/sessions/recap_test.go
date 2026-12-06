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

	"github.com/trick77/flow/internal/apitypes"
	"github.com/trick77/flow/internal/event"
	"github.com/trick77/flow/internal/flowdproto"
	"github.com/trick77/flow/internal/helper"
	"github.com/trick77/flow/internal/sandboxes"
	"github.com/trick77/flow/internal/store"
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
// like flowd's. err, when set, is the stream's only answer; hang leaves out stream.caught_up (a slow log). handed
// counts the events handed out.
type recapLog struct {
	flowdproto.API
	mu     sync.Mutex
	logs   map[string][]event.Event
	err    error
	hang   bool
	reads  int
	handed int
}

func (l *recapLog) Events(ctx context.Context, id string, after int64) iter.Seq2[event.Event, error] {
	return func(yield func(event.Event, error) bool) {
		l.mu.Lock()
		l.reads++
		evs, err, hang := l.logs[id], l.err, l.hang
		l.mu.Unlock()
		if err != nil {
			yield(event.Event{}, err)
			return
		}
		for _, e := range evs {
			if e.Seq <= after {
				continue
			}
			l.mu.Lock()
			l.handed++
			l.mu.Unlock()
			if !yield(e, nil) {
				return
			}
		}
		if hang {
			<-ctx.Done()
			yield(event.Event{}, ctx.Err())
			return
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
	if sum, ok := nextUpdate(t, updates, id, time.Second); !ok || sum.Recap != "recap 1" {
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

// A sandbox that does not run is never started for a recap.
func TestRecap_sandboxNotWarm(t *testing.T) {
	r, now, rc, lg := recapRig(t)
	evs := []event.Event{owner(t, 1, long(300)), turnEnd(t, 2)}
	id := dueSession(t, r, lg, evs, 2, now.Add(-time.Hour))
	r.sb.warmErr = sandboxes.ErrNotWarm
	r.svc.Sandboxes = r.sb
	if n, err := r.svc.RecapPass(t.Context()); n != 0 || err != nil {
		t.Fatalf("pass %d %v", n, err)
	}
	if len(rc.inputs()) != 0 || r.sb.ensures.Load() != 0 || row(t, r, id).RecapSeq != 0 {
		t.Errorf("calls %d ensures %d", len(rc.inputs()), r.sb.ensures.Load())
	}
}

// The next turn running past the row's turn end is not part of the run, and the cursor stops at that turn end.
func TestRecap_neverHalfATurn(t *testing.T) {
	r, now, rc, lg := recapRig(t)
	evs := []event.Event{owner(t, 1, long(300)), agentText(t, 2, "ok"), turnEnd(t, 3),
		owner(t, 4, "the next turn"), agentText(t, 5, "working on it")}
	id := dueSession(t, r, lg, evs, 3, now.Add(-time.Hour))
	recapPass(t, r)
	in := rc.inputs()
	if len(in) != 1 || len(in[0].Delta) != 2 || in[0].Delta[0].Text != long(300) || in[0].Delta[1].Text != "ok" {
		t.Fatalf("input %+v", in)
	}
	if se := row(t, r, id); se.RecapSeq != 3 {
		t.Errorf("cursor %d", se.RecapSeq)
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

// A child session's instruction comes from its parent and counts as the owner's.
func TestRecap_parentMessage(t *testing.T) {
	r, now, rc, lg := recapRig(t)
	evs := []event.Event{recapEv(t, 1, event.KindMessageUser, event.UserMessage{Text: long(250),
		Origin: event.MessageOriginParentSession, FromSession: "parent"}), turnEnd(t, 2)}
	dueSession(t, r, lg, evs, 2, now.Add(-time.Hour))
	recapPass(t, r)
	if in := rc.inputs(); len(in) != 1 || len(in[0].Delta) != 1 || in[0].Delta[0].Kind != helper.RecapOwner {
		t.Errorf("input %+v", in)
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

// A run makes at most five calls; the rest waits for the next pass.
func TestRecap_chunkCap(t *testing.T) {
	r, now, rc, lg := recapRig(t)
	text := long(helper.RecapItemRunes)
	evs, ends := turns(t, 7, text, text, text, text, text)
	id := dueSession(t, r, lg, evs, ends[6], now.Add(-time.Hour))
	if n := recapPass(t, r); n != 5 || len(rc.inputs()) != 5 {
		t.Fatalf("stored %d, calls %d", n, len(rc.inputs()))
	}
	if se := row(t, r, id); se.RecapSeq != ends[4] {
		t.Errorf("cursor %d, want %d", se.RecapSeq, ends[4])
	}
	if n := recapPass(t, r); n != 2 || row(t, r, id).RecapSeq != ends[6] {
		t.Errorf("next pass stored %d", n)
	}
}

// An answer without a recap: the first entry becomes the recap, a later one is appended to it.
func TestRecap_noRecapInAnswer(t *testing.T) {
	r, now, rc, lg := recapRig(t)
	rc.answer = func(int, helper.RecapInput) (helper.RecapResult, bool) {
		return helper.RecapResult{Entry: "the entry"}, true
	}
	evs := []event.Event{owner(t, 2, long(300)), turnEnd(t, 3)}
	fresh := dueSession(t, r, lg, evs, 3, now.Add(-time.Hour))
	old := dueSession(t, r, lg, evs, 3, now.Add(-time.Hour))
	if ok, err := r.svc.Store.AddRecap(t.Context(), old, 0, 1, "old entry", "old recap."); err != nil || !ok {
		t.Fatal(ok, err)
	}
	recapPass(t, r)
	var sent []string
	for _, in := range rc.inputs() {
		sent = append(sent, in.Recap)
	}
	slices.Sort(sent)
	if !slices.Equal(sent, []string{"", "old recap."}) {
		t.Errorf("recaps sent %q", sent)
	}
	if got := row(t, r, fresh).Recap; got != "the entry" {
		t.Errorf("fresh recap %q", got)
	}
	if got := row(t, r, old).Recap; got != "old recap. the entry" {
		t.Errorf("old recap %q", got)
	}
	if got := nextRecap(long(helper.RecapBytes-5), helper.RecapResult{Entry: "too long"}); got != "" {
		t.Errorf("over the cap: %q", got)
	}
}

// inputFault is a failed call whose input is at fault; helperDown one whose helper failed.
var (
	inputFault = func(int, helper.RecapInput) (helper.RecapResult, bool) {
		return helper.RecapResult{InputFault: true}, false
	}
	helperDown = func(int, helper.RecapInput) (helper.RecapResult, bool) { return helper.RecapResult{}, false }
)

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

// Input faults pause from ten minutes to six hours and then pause no more (the next run skips); helper failures and
// failed reads stay at six hours. A failure on another cursor counts from one.
func TestRecap_pauseSteps(t *testing.T) {
	r, now, _, _ := recapRig(t)
	for _, tc := range []struct {
		kind recapFailKind
		want []time.Duration
	}{
		{recapInputFault, []time.Duration{0, 0, 10 * time.Minute, time.Hour, 6 * time.Hour, 0}},
		{recapHelperFailed, []time.Duration{0, 0, 10 * time.Minute, time.Hour, 6 * time.Hour, 6 * time.Hour, 6 * time.Hour}},
		{recapReadFailed, []time.Duration{0, 0, 10 * time.Minute, time.Hour, 6 * time.Hour, 6 * time.Hour, 6 * time.Hour}},
	} {
		id := tc.kind.String()
		for i, w := range tc.want {
			r.svc.recapFailed(id, 4, tc.kind, errRecapNotUsed)
			f := r.svc.recapFails[id]
			if got := f.until.Sub(*now); (w == 0 && !f.until.IsZero()) || (w != 0 && got != w) {
				t.Errorf("%s failure %d: pause %v, want %v", id, i+1, got, w)
			}
		}
	}
	if f := r.svc.recapFailures("input", 4); f.input != recapSkipAfter {
		t.Errorf("input faults %+v", f)
	}
	if f := r.svc.recapFailures("input", 9); f.input != 0 {
		t.Errorf("failures on another cursor %+v", f)
	}
	r.svc.recapFailed("input", 9, recapInputFault, errRecapNotUsed)
	if f := r.svc.recapFails["input"]; f.input != 1 || f.seq != 9 || !f.until.IsZero() {
		t.Errorf("another cursor: %+v", f)
	}
}

// A helper outage fails through every pause and on without ever shrinking the input or skipping the stage; once the
// helper answers, the stage is recapped whole.
func TestRecap_helperDownNeverSkips(t *testing.T) {
	r, now, rc, lg := recapRig(t)
	rc.answer = helperDown
	text := long(helper.RecapItemRunes)
	evs, ends := turns(t, 2, text, text, text) // 4504 runes a turn: one chunk at the full budget only
	id := dueSession(t, r, lg, evs, ends[1], now.Add(-time.Hour))
	for i := range recapSkipAfter + 3 {
		recapPass(t, r)
		in := rc.inputs()
		if len(in) != i+1 || len(in[i].Delta) != 8 {
			t.Fatalf("failure %d: calls %d, delta %d", i+1, len(in), len(in[len(in)-1].Delta))
		}
		*now = now.Add(7 * time.Hour)
	}
	if se := row(t, r, id); se.RecapSeq != 0 {
		t.Fatalf("cursor moved during an outage: %d", se.RecapSeq)
	}
	rc.mu.Lock()
	rc.answer = nil
	rc.mu.Unlock()
	if n := recapPass(t, r); n != 1 || row(t, r, id).RecapSeq != ends[1] {
		t.Errorf("after the outage stored %d", n)
	}
	if _, failing := r.svc.recapFails[id]; failing {
		t.Error("failures kept after a success")
	}
}

// The count survives the session leaving the due list (the owner sends a message) and coming back on the same cursor.
func TestRecap_failuresSurviveActivity(t *testing.T) {
	r, now, rc, lg := recapRig(t)
	rc.answer = inputFault
	evs := []event.Event{owner(t, 1, long(300)), turnEnd(t, 2)}
	id := dueSession(t, r, lg, evs, 2, now.Add(-time.Hour))
	recapPass(t, r)
	recapPass(t, r)
	// The owner works on: a new turn runs, the session is not due.
	ctx := t.Context()
	if err := r.svc.Store.ApplyMirror(ctx, id, Mirror{LastSeq: 3, At: *now, TurnStarted: true}); err != nil {
		t.Fatal(err)
	}
	recapPass(t, r)
	if f := r.svc.recapFails[id]; f.input != 2 || len(rc.inputs()) != 2 {
		t.Fatalf("while active: %+v, calls %d", f, len(rc.inputs()))
	}
	// Its turn ends before the cursor moved: due again on the same cursor, the third fault pauses.
	if err := r.svc.Store.ApplyMirror(ctx, id, Mirror{LastSeq: 2, At: now.Add(-time.Hour), TurnEnded: true}); err != nil {
		t.Fatal(err)
	}
	recapPass(t, r)
	if f := r.svc.recapFails[id]; f.input != 3 || f.until.IsZero() {
		t.Errorf("after coming back: %+v", f)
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

// Failures counted on one cursor do not carry to another: a cursor moved meanwhile asks with the full budget.
func TestRecap_failuresPerCursor(t *testing.T) {
	r, now, rc, lg := recapRig(t)
	rc.answer = inputFault
	text := long(helper.RecapItemRunes)
	evs, ends := turns(t, 3, text, text) // 3004 runes a turn
	id := dueSession(t, r, lg, evs, ends[2], now.Add(-time.Hour))
	recapPass(t, r)
	recapPass(t, r)
	if f := r.svc.recapFailures(id, 0); f.input != 2 {
		t.Fatalf("failures %+v", f)
	}
	if ok, err := r.svc.Store.AddRecap(t.Context(), id, 0, ends[0], "", ""); err != nil || !ok {
		t.Fatal(ok, err)
	}
	recapPass(t, r)
	in := rc.inputs()
	if len(in) != 3 || len(in[2].Delta) != 6 { // both remaining turns: the full budget
		t.Fatalf("calls %d, delta %d", len(in), len(in[2].Delta))
	}
	if f := r.svc.recapFails[id]; f.input != 1 || f.seq != ends[0] {
		t.Errorf("failures %+v", f)
	}
}

// State on a cursor the session is no longer due on, and state untouched for a week, is dropped; a session merely
// not due keeps its own.
func TestRecap_prune(t *testing.T) {
	r, now, rc, lg := recapRig(t)
	rc.answer = inputFault
	evs, ends := turns(t, 2, long(300))
	moved := dueSession(t, r, lg, evs, ends[1], now.Add(-time.Hour))
	idle := dueSession(t, r, lg, evs, ends[1], now.Add(-time.Hour))
	recapPass(t, r)
	if r.svc.recapFails[moved].input != 1 || r.svc.recapFails[idle].input != 1 {
		t.Fatalf("failures %+v", r.svc.recapFails)
	}
	ctx := t.Context()
	if ok, err := r.svc.Store.AddRecap(ctx, moved, 0, ends[0], "", ""); err != nil || !ok {
		t.Fatal(ok, err)
	}
	if err := r.svc.Store.ApplyMirror(ctx, idle, Mirror{LastSeq: ends[1] + 1, At: *now, TurnStarted: true}); err != nil {
		t.Fatal(err)
	}
	rc.answer = nil
	recapPass(t, r) // moved: dropped, recapped on its new cursor; idle: not due, kept
	if _, ok := r.svc.recapFails[moved]; ok {
		t.Errorf("state of another cursor kept: %+v", r.svc.recapFails[moved])
	}
	if f, ok := r.svc.recapFails[idle]; !ok || f.input != 1 {
		t.Fatalf("state of a session not due dropped: %+v", r.svc.recapFails)
	}
	*now = now.Add(recapStateTTL + time.Minute)
	recapPass(t, r)
	if len(r.svc.recapFails) != 0 || len(r.svc.recapBusy) != 0 {
		t.Errorf("left behind: %v %v", r.svc.recapFails, r.svc.recapBusy)
	}
}

// Another writer moving the cursor between the read and the write wins: nothing is written twice.
func TestRecap_raced(t *testing.T) {
	r, now, rc, lg := recapRig(t)
	evs := []event.Event{owner(t, 1, long(300)), turnEnd(t, 2)}
	id := dueSession(t, r, lg, evs, 2, now.Add(-time.Hour))
	rc.before = func() {
		if ok, err := r.svc.Store.AddRecap(context.Background(), id, 0, 2, "theirs", "their recap"); err != nil || !ok {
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

// A log with no turn.ended up to the row's turn end can never be recapped: the cursor moves there without an entry,
// no call and no failure.
func TestRecap_noTurnInLog(t *testing.T) {
	r, now, rc, lg := recapRig(t)
	id := dueSession(t, r, lg, []event.Event{owner(t, 1, long(300))}, 2, now.Add(-time.Hour))
	if n := recapPass(t, r); n != 0 {
		t.Fatalf("stored %d", n)
	}
	if se := row(t, r, id); se.RecapSeq != 2 || len(rc.inputs()) != 0 || len(entryTexts(t, r, id)) != 0 ||
		len(r.svc.recapFails) != 0 {
		t.Errorf("cursor %d, calls %d, failures %v", se.RecapSeq, len(rc.inputs()), r.svc.recapFails)
	}
}

// A long log is folded as it is read and the read stops once the run's chunks are full: thousands of events no recap
// uses are passed over, and the turns past the fifth chunk's overflow are not even handed out.
func TestRecap_longLogReadsOnlyWhatFits(t *testing.T) {
	r, now, rc, lg := recapRig(t)
	text := long(helper.RecapItemRunes)
	var evs []event.Event
	var ends []int64
	seq := int64(0)
	for range 9 {
		for range 5 { // 7500 runes a turn: a chunk each
			seq++
			evs = append(evs, owner(t, seq, text))
		}
		for range 2000 {
			seq++
			evs = append(evs, event.Event{V: event.Version, Seq: seq, Kind: event.KindToolStarted, Data: []byte(`{}`)})
		}
		seq++
		evs = append(evs, turnEnd(t, seq))
		ends = append(ends, seq)
	}
	id := dueSession(t, r, lg, evs, seq, now.Add(-time.Hour))
	if n := recapPass(t, r); n != 5 {
		t.Fatalf("stored %d", n)
	}
	// Six turns are read: the sixth overflows the fifth chunk and ends the read.
	if lg.handed != int(ends[5]) {
		t.Errorf("handed out %d events, want %d of %d", lg.handed, ends[5], len(evs))
	}
	for i, in := range rc.inputs() {
		if len(in.Delta) != 5 {
			t.Errorf("call %d: %d items", i, len(in.Delta))
		}
	}
	if se := row(t, r, id); se.RecapSeq != ends[4] {
		t.Errorf("cursor %d, want %d", se.RecapSeq, ends[4])
	}
}

// A read cut off by its bound uses the finished turns it got; one that got none stores nothing and counts as a failed
// read.
func TestRecap_readBound(t *testing.T) {
	r, now, rc, lg := recapRig(t)
	defer func(d time.Duration) { recapReadWait = d }(recapReadWait)
	recapReadWait = 50 * time.Millisecond
	lg.hang = true
	part := dueSession(t, r, lg, []event.Event{owner(t, 1, long(300)), turnEnd(t, 2), owner(t, 3, "more")}, 9,
		now.Add(-time.Hour))
	none := dueSession(t, r, lg, []event.Event{owner(t, 1, long(300))}, 9, now.Add(-time.Hour))
	if n := recapPass(t, r); n != 1 || len(rc.inputs()) != 1 {
		t.Fatalf("stored %d, calls %d", n, len(rc.inputs()))
	}
	if got := row(t, r, part).RecapSeq; got != 2 {
		t.Errorf("cursor %d", got)
	}
	if got := row(t, r, none).RecapSeq; got != 0 || len(r.svc.recapFails) != 1 || r.svc.recapFails[none].reads != 1 {
		t.Errorf("nothing read: cursor %d, failures %v", got, r.svc.recapFails)
	}
}

// An entry stored with the recap text kept still moves recap_at and is published: the UI reloads the entries on it.
func TestRecap_entryPublished(t *testing.T) {
	r, now, rc, lg := recapRig(t)
	rc.answer = func(int, helper.RecapInput) (helper.RecapResult, bool) {
		return helper.RecapResult{Entry: "the entry"}, true
	}
	full := long(helper.RecapBytes - 3) // no room to append the entry: the recap stays
	evs := []event.Event{owner(t, 2, long(300)), turnEnd(t, 3)}
	id := dueSession(t, r, lg, evs, 3, now.Add(-time.Hour))
	if ok, err := r.svc.Store.AddRecap(t.Context(), id, 0, 1, "old entry", full); err != nil || !ok {
		t.Fatal(ok, err)
	}
	// An old recap_at: stored times have millisecond precision, the pass may land in the same one.
	before := time.Date(2000, 1, 1, 0, 0, 0, 0, time.UTC)
	if _, err := r.svc.Store.(SQL).DB.ExecContext(t.Context(), `UPDATE sessions SET recap_at = ? WHERE id = ?`,
		store.Format(before), id); err != nil {
		t.Fatal(err)
	}
	updates, unsub, _ := r.hub.Subscribe("")
	defer unsub()
	if n := recapPass(t, r); n != 1 {
		t.Fatalf("stored %d", n)
	}
	se := row(t, r, id)
	if se.Recap != full || se.RecapAt == nil || se.RecapAt.Equal(before) {
		t.Errorf("recap kept %v, recap_at %v (was %v)", se.Recap == full, se.RecapAt, before)
	}
	if sum, ok := nextUpdate(t, updates, id, time.Second); !ok || sum.RecapAt == nil || !sum.RecapAt.Equal(*se.RecapAt) {
		t.Errorf("published %v %+v", ok, sum)
	}
}

// An archived session whose last turn a sandbox stop cut off (turn_started_at kept) gets its finished turns recapped.
func TestRecap_archivedCutOff(t *testing.T) {
	r, now, rc, lg := recapRig(t)
	evs := []event.Event{owner(t, 1, long(300)), turnEnd(t, 2), owner(t, 3, "cut off")}
	id := dueSession(t, r, lg, evs, 2, *now)
	ctx := t.Context()
	if err := r.svc.Store.ApplyMirror(ctx, id, Mirror{LastSeq: 3, At: *now, TurnStarted: true}); err != nil {
		t.Fatal(err)
	}
	if err := r.svc.Store.Archive(ctx, id, false); err != nil {
		t.Fatal(err)
	}
	if n := recapPass(t, r); n != 1 || len(rc.inputs()) != 1 || row(t, r, id).RecapSeq != 2 {
		t.Errorf("stored %d, calls %d", n, len(rc.inputs()))
	}
}

// Without a recapper the log is never read.
func TestRecap_off(t *testing.T) {
	r, now, _, lg := recapRig(t)
	r.svc.Recaps = nil
	dueSession(t, r, lg, []event.Event{owner(t, 1, long(300)), turnEnd(t, 2)}, 2, now.Add(-time.Hour))
	if n, err := r.svc.RecapPass(t.Context()); n != 0 || err != nil || lg.readCount() != 0 {
		t.Errorf("pass %d %v, reads %d", n, err, lg.readCount())
	}
}
