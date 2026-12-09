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
	slow   time.Duration // before stream.caught_up
	reads  int
	handed int
}

func (l *recapLog) Events(ctx context.Context, id string, after int64) iter.Seq2[event.Event, error] {
	return func(yield func(event.Event, error) bool) {
		l.mu.Lock()
		l.reads++
		evs, err, hang, slow := l.logs[id], l.err, l.hang, l.slow
		l.mu.Unlock()
		if err != nil {
			yield(event.Event{}, err)
			return
		}
		for _, e := range evs {
			if e.Seq > 0 && e.Seq <= after { // a frame without a seq is live, handed out whatever the cursor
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
		if slow > 0 {
			select {
			case <-ctx.Done():
				yield(event.Event{}, ctx.Err())
				return
			case <-time.After(slow):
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

// A finished turn that ended less than fifteen minutes ago waits while the next turn runs.
func TestRecap_busyNotYet(t *testing.T) {
	r, now, rc, lg := recapRig(t)
	evs := []event.Event{owner(t, 1, long(300)), agentText(t, 2, "ok"), turnEnd(t, 3), owner(t, 4, "next")}
	id := dueSession(t, r, lg, evs, 3, now.Add(-5*time.Minute))
	if err := r.svc.Store.ApplyMirror(t.Context(), id,
		Mirror{LastSeq: 4, At: *now, TurnStarted: true}); err != nil {
		t.Fatal(err)
	}
	if n := recapPass(t, r); n != 0 || len(rc.inputs()) != 0 {
		t.Fatalf("stored %d, calls %d", n, len(rc.inputs()))
	}
	*now = now.Add(15 * time.Minute)
	if n := recapPass(t, r); n != 1 || row(t, r, id).RecapSeq != 3 {
		t.Errorf("after the interval stored %d", n)
	}
}

// A turn ending after a recap stamps the pending time afresh: the next pass does not take it before its interval.
func TestRecap_busyClockRestarts(t *testing.T) {
	r, now, _, lg := recapRig(t)
	evs, ends := turns(t, 3, long(300))
	id := dueSession(t, r, lg, evs, ends[0], now.Add(-20*time.Minute))
	if err := r.svc.Store.ApplyMirror(t.Context(), id,
		Mirror{LastSeq: ends[0] + 1, At: *now, TurnStarted: true}); err != nil {
		t.Fatal(err)
	}
	if n := recapPass(t, r); n != 1 || row(t, r, id).RecapSeq != ends[0] {
		t.Fatalf("first pass stored %d", n)
	}
	ctx := t.Context()
	if err := r.svc.Store.ApplyMirror(ctx, id, Mirror{LastSeq: ends[1], At: *now, TurnEnded: true}); err != nil {
		t.Fatal(err)
	}
	if err := r.svc.Store.ApplyMirror(ctx, id,
		Mirror{LastSeq: ends[1] + 1, At: *now, TurnStarted: true}); err != nil {
		t.Fatal(err)
	}
	if n := recapPass(t, r); n != 0 {
		t.Fatalf("stored %d right after the turn end", n)
	}
	*now = now.Add(15 * time.Minute)
	if n := recapPass(t, r); n != 1 || row(t, r, id).RecapSeq != ends[1] {
		t.Errorf("after the interval stored %d", n)
	}
}

// More finished turns than one run's chunks wait mid-turn: the next pass takes the rest at once.
func TestRecap_busyLeftover(t *testing.T) {
	r, now, rc, lg := recapRig(t)
	text := long(helper.RecapItemRunes)
	evs, ends := turns(t, recapMaxChunks+2, text, text, text, text, text)
	id := dueSession(t, r, lg, evs, ends[len(ends)-1], now.Add(-20*time.Minute))
	if err := r.svc.Store.ApplyMirror(t.Context(), id,
		Mirror{LastSeq: ends[len(ends)-1] + 1, At: *now, TurnStarted: true}); err != nil {
		t.Fatal(err)
	}
	if n := recapPass(t, r); n != recapMaxChunks || row(t, r, id).RecapSeq != ends[recapMaxChunks-1] {
		t.Fatalf("first pass stored %d", n)
	}
	if n := recapPass(t, r); n != 2 || row(t, r, id).RecapSeq != ends[len(ends)-1] {
		t.Fatalf("next pass stored %d", n)
	}
	if n := recapPass(t, r); n != 0 || len(rc.inputs()) != recapMaxChunks+2 {
		t.Errorf("third pass stored %d, calls %d", n, len(rc.inputs()))
	}
}

// A small finished turn waits mid-work instead of moving the cursor alone, so a later turn packs it into an entry.
func TestRecap_busySmallWaits(t *testing.T) {
	r, now, rc, lg := recapRig(t)
	evs := []event.Event{owner(t, 1, "Add a retry to the uploader"), agentText(t, 2, "Which backoff?"),
		turnEnd(t, 3), owner(t, 4, long(300)), agentText(t, 5, "done"), turnEnd(t, 6)}
	id := dueSession(t, r, lg, evs, 3, now.Add(-20*time.Minute))
	if err := r.svc.Store.ApplyMirror(t.Context(), id,
		Mirror{LastSeq: 4, At: *now, TurnStarted: true}); err != nil {
		t.Fatal(err)
	}
	if n := recapPass(t, r); n != 0 || len(rc.inputs()) != 0 || row(t, r, id).RecapSeq != 0 {
		t.Fatalf("single small turn: stored %d, calls %d, cursor %d", n, len(rc.inputs()), row(t, r, id).RecapSeq)
	}
	ctx := t.Context()
	if err := r.svc.Store.ApplyMirror(ctx, id, Mirror{LastSeq: 6, At: *now, TurnEnded: true}); err != nil {
		t.Fatal(err)
	}
	if err := r.svc.Store.ApplyMirror(ctx, id,
		Mirror{LastSeq: 7, At: *now, TurnStarted: true}); err != nil {
		t.Fatal(err)
	}
	*now = now.Add(15 * time.Minute)
	if n := recapPass(t, r); n != 1 {
		t.Fatalf("after the interval stored %d", n)
	}
	in := rc.inputs()
	if len(in) != 1 || !slices.ContainsFunc(in[0].Delta, func(it helper.RecapItem) bool {
		return it.Text == "Add a retry to the uploader"
	}) {
		t.Errorf("input %+v", in)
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
	if ok, err := r.svc.Store.AddRecap(t.Context(), old, false, 0, 1, 1, "old entry", "old recap.", *now); err != nil || !ok {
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
	// The owner works on: a new turn runs, the session is not due (nothing pending: only the quiet trigger takes it).
	ctx := t.Context()
	if _, err := r.svc.Store.(SQL).DB.ExecContext(ctx, `UPDATE sessions SET recap_pending_at = NULL WHERE id = ?`,
		id); err != nil {
		t.Fatal(err)
	}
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
	if ok, err := r.svc.Store.AddRecap(t.Context(), id, false, 0, ends[0], ends[0], "", "", *now); err != nil || !ok {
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
	// idle has nothing pending: only the quiet trigger takes it, so its running turn keeps it out.
	if _, err := r.svc.Store.(SQL).DB.ExecContext(ctx, `UPDATE sessions SET recap_pending_at = NULL WHERE id = ?`,
		idle); err != nil {
		t.Fatal(err)
	}
	if ok, err := r.svc.Store.AddRecap(ctx, moved, false, 0, ends[0], ends[0], "", "", *now); err != nil || !ok {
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
	recapReadWait = time.Second // fires at the hang, not before the turns ahead of it are read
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
	if ok, err := r.svc.Store.AddRecap(t.Context(), id, false, 0, 1, 1, "old entry", full, *now); err != nil || !ok {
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
	if sum, ok := nextUpdate(t, updates, id, waittest.HangGuard); !ok || sum.RecapAt == nil || !sum.RecapAt.Equal(*se.RecapAt) {
		t.Errorf("published %v %+v", ok, sum)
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

// A turn.ended past turn_end_seq and last_seq, never mirrored before the archive, is recapped by the final pass; a
// mirror landing after the archive leaves turn_end_seq.
func TestRecap_archivedNeverMirrored(t *testing.T) {
	r, now, rc, lg := recapRig(t)
	evs := []event.Event{owner(t, 1, long(300)), agentText(t, 2, "ok"), turnEnd(t, 3),
		owner(t, 4, "and now this"), agentText(t, 5, long(300)), turnEnd(t, 6)}
	id := archivedSession(t, r, lg, evs, Mirror{LastSeq: 3, At: *now, TurnEnded: true})
	if err := r.svc.Store.ApplyMirror(t.Context(), id, Mirror{LastSeq: 6, At: *now, TurnEnded: true}); err != nil {
		t.Fatal(err)
	}
	if se := row(t, r, id); se.TurnEndSeq != 3 || se.LastSeq != 6 {
		t.Fatalf("late mirror: turn_end_seq %d, last_seq %d", se.TurnEndSeq, se.LastSeq)
	}
	if n := recapPass(t, r); n != 1 {
		t.Fatalf("stored %d", n)
	}
	if in := rc.inputs(); len(in) != 1 || len(in[0].Delta) != 4 || in[0].Delta[3].Text != long(300) {
		t.Errorf("input %+v", in)
	}
	if se := row(t, r, id); se.RecapSeq != 6 || !se.RecapClosed || !slices.Equal(entryEnds(t, r, id), []int64{6}) {
		t.Errorf("cursor %d, closed %v, entries %v", se.RecapSeq, se.RecapClosed, entryEnds(t, r, id))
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

// An archived log without owner or agent text closes without a call or a Warn: a finished turn without text moves
// the cursor alone, a cut-off one is dropped, an empty log has nothing to read.
func TestRecap_archivedNoText(t *testing.T) {
	r, now, rc, lg := recapRig(t)
	warns := &warnings{}
	r.svc.Log = slog.New(warns)
	tool := func(seq int64) event.Event {
		return recapEv(t, seq, event.KindToolStarted, []byte(`{}`))
	}
	sub := agentText(t, 2, "subagent musings")
	sub.ParentTool = "tool-1"
	finished := archivedSession(t, r, lg, []event.Event{tool(1), turnEnd(t, 2)},
		Mirror{LastSeq: 2, At: *now, TurnEnded: true})
	cutOff := archivedSession(t, r, lg, []event.Event{tool(1), sub}, Mirror{LastSeq: 2, At: *now, TurnStarted: true})
	empty := archivedSession(t, r, lg, nil, Mirror{At: *now})
	if n := recapPass(t, r); n != 0 || len(rc.inputs()) != 0 {
		t.Fatalf("stored %d, calls %d", n, len(rc.inputs()))
	}
	for id, cursor := range map[string]int64{finished: 2, cutOff: 0, empty: 0} {
		if se := row(t, r, id); !se.RecapClosed || se.RecapSeq != cursor || len(entryTexts(t, r, id)) != 0 {
			t.Errorf("%s: closed %v, cursor %d (want %d)", id, se.RecapClosed, se.RecapSeq, cursor)
		}
	}
	if warns.count() != 0 || len(r.svc.recapFails) != 0 {
		t.Errorf("warnings %v, failures %v", warns.msgs, r.svc.recapFails)
	}
	if due, err := r.svc.Store.RecapDue(t.Context(), *now, now.Add(-DefaultRecapEvery)); err != nil || len(due) != 0 {
		t.Errorf("due %v %v", due, err)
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

// An archived log of more than recapMaxChunks stages stays open after the first run and closes after the last.
func TestRecap_archivedChunkCap(t *testing.T) {
	r, now, rc, lg := recapRig(t)
	text := long(helper.RecapItemRunes)
	var evs []event.Event
	seq := int64(0)
	for range recapMaxChunks + 2 {
		for range 5 { // 7500 runes a turn: a chunk each
			seq++
			evs = append(evs, owner(t, seq, text))
		}
		seq++
		evs = append(evs, turnEnd(t, seq))
	}
	id := archivedSession(t, r, lg, evs, Mirror{LastSeq: seq, At: *now, TurnEnded: true})
	if n := recapPass(t, r); n != recapMaxChunks || row(t, r, id).RecapClosed {
		t.Fatalf("first run: stored %d, closed %v", n, row(t, r, id).RecapClosed)
	}
	if n := recapPass(t, r); n != 2 || !row(t, r, id).RecapClosed || row(t, r, id).RecapSeq != seq {
		t.Errorf("second run: stored %d, closed %v, cursor %d", n, row(t, r, id).RecapClosed, row(t, r, id).RecapSeq)
	}
	if len(rc.inputs()) != recapMaxChunks+2 {
		t.Errorf("calls %d", len(rc.inputs()))
	}
}

// A helper failure leaves the final pass open and is counted like a live session's; the next run closes it.
func TestRecap_archivedHelperFails(t *testing.T) {
	r, now, rc, lg := recapRig(t)
	fail := true
	rc.answer = func(int, helper.RecapInput) (helper.RecapResult, bool) {
		if fail {
			return helper.RecapResult{}, false
		}
		return helper.RecapResult{Entry: "entry", Recap: "recap"}, true
	}
	id := archivedSession(t, r, lg, []event.Event{owner(t, 1, long(300)), turnEnd(t, 2)},
		Mirror{LastSeq: 2, At: *now, TurnEnded: true})
	recapPass(t, r)
	if se := row(t, r, id); se.RecapClosed || se.RecapSeq != 0 || r.svc.recapFails[id].helper != 1 {
		t.Fatalf("closed %v, cursor %d, failures %+v", se.RecapClosed, se.RecapSeq, r.svc.recapFails[id])
	}
	fail = false
	recapPass(t, r)
	if se := row(t, r, id); !se.RecapClosed || se.RecapSeq != 2 || len(r.svc.recapFails) != 0 {
		t.Errorf("closed %v, cursor %d, failures %v", se.RecapClosed, se.RecapSeq, r.svc.recapFails)
	}
}

// An archived session's log flowd does not know closes the final pass with one Warn.
func TestRecap_archivedLogNotFound(t *testing.T) {
	r, now, rc, lg := recapRig(t)
	warns := &warnings{}
	r.svc.Log = slog.New(warns)
	lg.err = fmt.Errorf("events: %w", flowdproto.ErrNotFound)
	id := archivedSession(t, r, lg, nil, Mirror{LastSeq: 7, At: *now, TurnEnded: true})
	recapPass(t, r)
	if se := row(t, r, id); !se.RecapClosed || len(rc.inputs()) != 0 || warns.count() != 1 ||
		len(r.svc.recapFails) != 0 {
		t.Errorf("closed %v, calls %d, warnings %v", se.RecapClosed, len(rc.inputs()), warns.msgs)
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

// A log the final pass cannot read, for another reason than not-found, closes it once the reads went through every
// pause, with one Warn; a live row's stays paused at the last step.
func TestRecap_archivedReadFailsForGood(t *testing.T) {
	r, now, rc, lg := recapRig(t)
	warns := &warnings{}
	r.svc.Log = slog.New(warns)
	lg.err = flowdproto.ErrUnavailable
	evs := []event.Event{owner(t, 1, long(300)), turnEnd(t, 2)}
	live := dueSession(t, r, lg, evs, 2, now.Add(-time.Hour))
	archived := archivedSession(t, r, lg, evs, Mirror{LastSeq: 2, At: *now, TurnEnded: true})
	const closeMsg = "session recap: log unreadable through every pause, final pass closed"
	closes := func() int {
		warns.mu.Lock()
		defer warns.mu.Unlock()
		n := 0
		for _, m := range warns.msgs {
			if m == closeMsg {
				n++
			}
		}
		return n
	}
	for i := range recapCloseAfterReads {
		if row(t, r, archived).RecapClosed {
			t.Fatalf("closed after %d reads", i)
		}
		recapPass(t, r)
		*now = now.Add(recapPauses[len(recapPauses)-1])
	}
	if se := row(t, r, archived); !se.RecapClosed || closes() != 1 || len(rc.inputs()) != 0 {
		t.Errorf("archived: closed %v, close warnings %d, calls %d", se.RecapClosed, closes(), len(rc.inputs()))
	}
	if _, ok := r.svc.recapFails[archived]; ok {
		t.Error("a closed pass kept its failure state")
	}
	recapPass(t, r)
	f := r.svc.recapFails[live]
	if se := row(t, r, live); se.RecapSeq != 0 || f.reads != recapCloseAfterReads+1 ||
		f.until.Sub(*now) != recapPauses[len(recapPauses)-1] || closes() != 1 {
		t.Errorf("live: cursor %d, failures %+v, close warnings %d", se.RecapSeq, f, closes())
	}
}

// The final pass reads with recapFinalReadWait: a log that reaches stream.caught_up only after recapReadWait is still
// read to its end, its cut-off turn recapped and the pass closed.
func TestRecap_archivedReadBound(t *testing.T) {
	r, now, rc, lg := recapRig(t)
	defer func(d, f time.Duration) { recapReadWait, recapFinalReadWait = d, f }(recapReadWait, recapFinalReadWait)
	recapReadWait, recapFinalReadWait = 20*time.Millisecond, 30*time.Second
	lg.slow = 200 * time.Millisecond
	id := archivedSession(t, r, lg, []event.Event{owner(t, 1, long(300))}, Mirror{LastSeq: 1, At: *now})
	if n := recapPass(t, r); n != 1 || len(rc.inputs()) != 1 {
		t.Fatalf("stored %d, calls %d", n, len(rc.inputs()))
	}
	if se := row(t, r, id); !se.RecapClosed || se.RecapSeq != 1 {
		t.Errorf("closed %v, cursor %d", se.RecapClosed, se.RecapSeq)
	}
}

// A frame without a seq before stream.caught_up is in no stage: the cut-off turn ends at the last real seq.
func TestRecap_seqLessFrame(t *testing.T) {
	r, now, rc, lg := recapRig(t)
	id := archivedSession(t, r, lg, []event.Event{owner(t, 1, long(300)), agentText(t, 2, "working"),
		agentText(t, 0, "a live frame")}, Mirror{LastSeq: 2, At: *now})
	if n := recapPass(t, r); n != 1 {
		t.Fatalf("stored %d", n)
	}
	if in := rc.inputs(); len(in) != 1 || in[0].Delta[len(in[0].Delta)-1].Text != "working" {
		t.Errorf("input %+v", in)
	}
	if se := row(t, r, id); !se.RecapClosed || se.RecapSeq != 2 || !slices.Equal(entryEnds(t, r, id), []int64{2}) {
		t.Errorf("closed %v, cursor %d, entries up to %v", se.RecapClosed, se.RecapSeq, entryEnds(t, r, id))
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
