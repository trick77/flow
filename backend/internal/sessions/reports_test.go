package sessions

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/trick77/ship/kit/waittest"

	"github.com/trick77/flow/internal/apitypes"
	"github.com/trick77/flow/internal/event"
	"github.com/trick77/flow/internal/flowdproto"
	"github.com/trick77/flow/internal/flowdproto/flowdfake"
	"github.com/trick77/flow/internal/sandboxes"
)

// shortReports shortens the report loop's clocks and the waits' tick.
func shortReports(svc *Service) {
	svc.reportTick = 50 * time.Millisecond
	svc.doneQuiet = 200 * time.Millisecond
	svc.childWaitTick = 20 * time.Millisecond
}

// goReports runs the report loop until the test ends.
func goReports(t *testing.T, svc *Service) {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	t.Cleanup(func() {
		cancel()
		svc.WaitReports()
	})
	svc.GoReports(ctx)
}

// reportRows is a rig with a parent par and started sessions as rows made directly (status working), short report
// clocks, nothing running yet.
func reportRows(t *testing.T, children ...string) (*rig, string) {
	t.Helper()
	r := newRig(t)
	shortReports(r.svc)
	par := "par"
	if err := r.svc.Store.Create(t.Context(), Session{ID: par, ProjectID: "p1", Name: "par", Provider: "claude",
		Model: "m", Mode: "auto", Branch: "b"}, nil); err != nil {
		t.Fatal(err)
	}
	for _, id := range children {
		if err := r.svc.Store.Create(t.Context(), Session{ID: id, ProjectID: "p1", ParentID: &par, Name: id,
			Title: "title " + id, Provider: "claude", Model: "m", Mode: "auto", Branch: "b-" + id,
			Status: "working"}, nil); err != nil {
			t.Fatal(err)
		}
	}
	return r, par
}

// reportRig is reportRows with the control loop and the report loop running.
func reportRig(t *testing.T, children ...string) (*rig, string) {
	t.Helper()
	r, par := reportRows(t, children...)
	ctx, cancel := context.WithCancel(t.Context())
	t.Cleanup(func() {
		cancel()
		r.svc.WaitControl()
	})
	r.svc.GoControl(ctx)
	goReports(t, r.svc)
	return r, par
}

// move writes a status as the mirror does from a session.status event at seq, with the text a parent is told.
func move(t *testing.T, r *rig, id, status string, seq int64, text string) {
	t.Helper()
	if err := r.svc.Store.ApplyMirror(t.Context(), id, Mirror{LastSeq: seq, Status: status, LastText: text,
		SetLastText: text != ""}); err != nil {
		t.Fatal(err)
	}
	r.svc.Publish(t.Context(), id)
}

// reported is a child.reported of a parent's log with its command id.
type reported struct {
	cmd string
	event.ChildReported
}

func reportsIn(t *testing.T, r *rig, par string) []reported {
	t.Helper()
	var out []reported
	for _, e := range logOf(t, r, par) {
		if e.Kind == event.KindChildReported {
			var cr event.ChildReported
			_ = json.Unmarshal(e.Data, &cr)
			out = append(out, reported{cmd: e.Cmd, ChildReported: cr})
		}
	}
	return out
}

// queuedIn counts the message.queued of a parent's log.
func queuedIn(t *testing.T, r *rig, par string) int {
	t.Helper()
	n := 0
	for _, e := range logOf(t, r, par) {
		if e.Kind == event.KindMessageQueued {
			n++
		}
	}
	return n
}

func eventually(t *testing.T, what string, ok func() bool) {
	t.Helper()
	waittest.For(t, what, ok)
}

// waitReports waits until the parent's log holds n reports.
func waitReports(t *testing.T, r *rig, par string, n int) []reported {
	t.Helper()
	var got []reported
	eventually(t, fmt.Sprintf("never %d reports in the parent's log", n), func() bool {
		got = reportsIn(t, r, par)
		return len(got) >= n
	})
	return got
}

// waitHeld waits until a child.wait holds the reports of every named session.
func waitHeld(t *testing.T, r *rig, ids ...string) {
	t.Helper()
	for _, id := range ids {
		eventually(t, "the wait holds the report of "+id, func() bool { return r.svc.reportHeld(id) })
	}
}

// reportClock is the service's clock: the real time plus what add moved it on, counting its reads.
type reportClock struct {
	ahead atomic.Int64
	reads atomic.Int64
}

func (c *reportClock) now() time.Time {
	c.reads.Add(1)
	return time.Now().Add(time.Duration(c.ahead.Load()))
}

func (c *reportClock) add(d time.Duration) { c.ahead.Add(int64(d)) }

// pass waits until the report loop made at least one whole pass: a pass reads the clock once after it read the rows
// and once at its end, so four reads cover one that began after the call; more allow for other readers.
func (c *reportClock) pass(t *testing.T) {
	t.Helper()
	n := c.reads.Load()
	eventually(t, "a pass of the report loop", func() bool { return c.reads.Load() >= n+8 })
}

func noHolds(t *testing.T, r *rig) {
	t.Helper()
	eventually(t, "a wait's hold stayed", func() bool {
		r.svc.mu.Lock()
		defer r.svc.mu.Unlock()
		return len(r.svc.waitHolds) == 0
	})
}

func seqs(t *testing.T, r *rig, id string) (status, reported int64) {
	t.Helper()
	se, err := r.svc.Store.Get(t.Context(), id)
	if err != nil {
		t.Fatal(err)
	}
	return se.StatusSeq, se.ReportedSeq
}

// A started session that is done reports to its parent once, after the quiet time: title, outcome, its last text,
// under report-<child>-<statusSeq>; its own log tells it reported; the row counts the status as told.
func TestReport_done(t *testing.T) {
	r, par := childRig(t, parentAuto)
	shortReports(r.svc)
	goReports(t, r.svc)
	child := startChild(t, r, "c1", par, flowdproto.ChildCreate{Title: "Fix the tests", Prompt: "hello"})
	got := waitReports(t, r, par, 1)
	statusSeq, _ := seqs(t, r, child.ID)
	if got[0].Session != child.ID || got[0].Title != "Fix the tests" || got[0].Outcome != event.ReportOutcomeDone ||
		got[0].Summary != "You said: hello" || got[0].cmd != fmt.Sprintf("report-%s-%d", child.ID, statusSeq) ||
		statusSeq == 0 {
		t.Errorf("report %+v (status seq %d)", got[0], statusSeq)
	}
	eventually(t, "no session.reported in the child's log", func() bool {
		for _, e := range logOf(t, r, child.ID) {
			var sr event.SessionReported
			if e.Kind == event.KindSessionReported && json.Unmarshal(e.Data, &sr) == nil {
				return sr.ParentSession == par && sr.Outcome == event.ReportOutcomeDone
			}
		}
		return false
	})
	if s, rep := seqs(t, r, child.ID); rep != s {
		t.Errorf("reported_seq %d, status_seq %d", rep, s)
	}
	time.Sleep(300 * time.Millisecond)
	if n := len(reportsIn(t, r, par)); n != 1 {
		t.Errorf("%d reports", n)
	}
}

// draft is a scripted event of the fake's agent.
func draft(t *testing.T, kind event.EventKind, payload any) event.EventDraft {
	t.Helper()
	b, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	return event.EventDraft{Kind: kind, Data: b}
}

// A session that stops for a question mid-turn reports needs_user at once; once the owner answered and the turn
// ended, it reports done.
func TestReport_questionThenDone(t *testing.T) {
	clock := &reportClock{}
	r, par := childRig(t, parentAuto, func(svc *Service) {
		shortReports(svc)
		svc.Now = clock.now
		svc.doneQuiet = time.Hour // the question's report cannot be the quiet time's
	})
	goReports(t, r.svc)
	r.sb.api.Script = func(text string) []event.EventDraft {
		if text != "ask" {
			return flowdfake.Echo(text)
		}
		return []event.EventDraft{
			draft(t, event.KindAssistantText, event.AssistantText{BlockID: "b1", Text: "which one?"}),
			draft(t, event.KindQuestionAsked, event.QuestionAsked{RequestID: "q1",
				Questions: []event.Question{{ID: "x", Text: "which one?", Options: []event.QuestionOption{}}}}),
			draft(t, event.KindAssistantText, event.AssistantText{BlockID: "b2", Text: "took the first"}),
		}
	}
	child := startChild(t, r, "c1", par, flowdproto.ChildCreate{Title: "t", Prompt: "ask"})
	got := waitReports(t, r, par, 1)
	if got[0].Outcome != event.ReportOutcomeNeedsUser || got[0].Summary != "which one?" {
		t.Errorf("first report %+v", got[0])
	}
	if _, err := r.svc.Command(t.Context(), child.ID, "a1", event.CmdQuestionReply,
		event.QuestionReply{RequestID: "q1", Text: "the first"}); err != nil {
		t.Fatal(err)
	}
	eventually(t, "the session done", func() bool {
		se, err := r.svc.Store.Get(t.Context(), child.ID)
		return err == nil && se.Status == "done"
	})
	clock.add(2 * time.Hour)
	got = waitReports(t, r, par, 2)
	if got[1].Outcome != event.ReportOutcomeDone || got[1].Summary != "took the first" || got[1].cmd == got[0].cmd {
		t.Errorf("second report %+v", got[1])
	}
}

// A failed session reports failed.
func TestReport_failed(t *testing.T) {
	r, par := reportRig(t, "c1")
	move(t, r, "c1", "failed", 3, "it broke")
	got := waitReports(t, r, par, 1)
	if got[0].Outcome != event.ReportOutcomeFailed || got[0].Summary != "it broke" || got[0].cmd != "report-c1-3" {
		t.Errorf("report %+v", got[0])
	}
}

// A summary above reportSummaryMax bytes is cut at a rune boundary.
func TestReport_summaryCut(t *testing.T) {
	r, par := reportRig(t, "c1")
	long := "a" + strings.Repeat("é", 2500) // 5001 bytes, byte 4000 inside an é
	move(t, r, "c1", "failed", 3, long)
	got := waitReports(t, r, par, 1)
	if s := got[0].Summary; len(s) != 3999 || !utf8.ValidString(s) || !strings.HasPrefix(long, s) {
		t.Errorf("summary of %d bytes", len(s))
	}
}

// A done that the next queued turn follows within the quiet time is no report; the session's final rest is one.
func TestReport_doneThenQueuedTurn(t *testing.T) {
	r, par := reportRows(t, "c1")
	// The quiet time passes only when the test moves the clock: the next turn follows the done within it also under
	// load.
	clock := &reportClock{}
	r.svc.Now, r.svc.doneQuiet = clock.now, time.Hour
	goReports(t, r.svc)
	move(t, r, "c1", "done", 3, "first")
	clock.pass(t)
	move(t, r, "c1", "working", 5, "")
	clock.add(2 * time.Hour)
	clock.pass(t)
	if n := len(reportsIn(t, r, par)); n != 0 {
		t.Fatalf("%d reports for a done the next turn followed", n)
	}
	move(t, r, "c1", "done", 8, "second")
	waitReports(t, r, par, 1)
	time.Sleep(300 * time.Millisecond)
	if got := reportsIn(t, r, par); len(got) != 1 || got[0].cmd != "report-c1-8" || got[0].Summary != "second" {
		t.Errorf("reports %+v", got)
	}
}

// A parent archived is told nothing; the status counts as told.
func TestReport_archivedParent(t *testing.T) {
	r, par := reportRig(t, "c1")
	if err := r.svc.Store.Archive(t.Context(), par, false); err != nil {
		t.Fatal(err)
	}
	move(t, r, "c1", "failed", 3, "x")
	eventually(t, "row never marked", func() bool {
		_, rep := seqs(t, r, "c1")
		return rep == 3
	})
	if n := len(reportsIn(t, r, par)); n != 0 {
		t.Errorf("%d reports to an archived parent", n)
	}
}

// coldSandboxes is the rig's sandboxes whose Warm says not warm while cold.
type coldSandboxes struct {
	*fakeSandboxes
	cold atomic.Bool
}

func (c *coldSandboxes) Warm(ctx context.Context) (flowdproto.API, error) {
	if c.cold.Load() {
		return nil, sandboxes.ErrNotWarm
	}
	return c.fakeSandboxes.Warm(ctx)
}

// A sandbox that is not warm gets no report and is not started for one; the row stays due until it is warm.
func TestReport_notWarm(t *testing.T) {
	r, par := reportRows(t, "c1")
	sb := &coldSandboxes{fakeSandboxes: r.sb}
	sb.cold.Store(true)
	r.svc.Sandboxes = sb
	move(t, r, "c1", "failed", 3, "x")
	goReports(t, r.svc)
	time.Sleep(300 * time.Millisecond)
	if _, rep := seqs(t, r, "c1"); rep != 0 || len(reportsIn(t, r, par)) != 0 || r.sb.ensures.Load() != 0 {
		t.Fatalf("cold sandbox: reported_seq %d, %d ensures", rep, r.sb.ensures.Load())
	}
	sb.cold.Store(false)
	if got := waitReports(t, r, par, 1); got[0].cmd != "report-c1-3" {
		t.Errorf("report %+v", got[0])
	}
}

// parentReports records every child.report command id per parent; a parent in fail has its sends fail, one in
// block has its sends wait until release closes (or fail after a bound, counted in stuck).
type parentReports struct {
	*flowdfake.Fake
	mu      sync.Mutex
	fail    map[string]bool
	block   map[string]bool
	release chan struct{}
	stuck   int
	sent    map[string][]string
}

func (f *parentReports) Command(ctx context.Context, c event.Command) (flowdproto.CommandResult, error) {
	if c.Kind != event.CmdChildReport {
		return f.Fake.Command(ctx, c)
	}
	f.mu.Lock()
	if f.sent == nil {
		f.sent = map[string][]string{}
	}
	f.sent[c.Session] = append(f.sent[c.Session], c.ID)
	fail, block := f.fail[c.Session], f.block[c.Session]
	f.mu.Unlock()
	if block {
		bound := time.NewTimer(waittest.HangGuard)
		defer bound.Stop()
		select {
		case <-f.release:
		case <-bound.C:
			f.mu.Lock()
			f.stuck++
			f.mu.Unlock()
			return flowdproto.CommandResult{}, errors.New("held up")
		}
	}
	if fail {
		return flowdproto.CommandResult{}, errors.New("host gone")
	}
	res, err := f.Fake.Command(ctx, c)
	if err == nil && f.release != nil {
		f.mu.Lock()
		if !f.block[c.Session] {
			select {
			case <-f.release:
			default:
				close(f.release)
			}
		}
		f.mu.Unlock()
	}
	return res, err
}

// sentTo is the child.report ids sent to a parent so far.
func (f *parentReports) sentTo(par string) []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.sent[par]...)
}

// passRig is reportRows with a second parent par2 and its child d1, reports sent through a parentReports, a fake
// clock at *now, and no loop running: the test drives reportPass itself.
func passRig(t *testing.T) (*rig, *parentReports, *time.Time) {
	t.Helper()
	r, _ := reportRows(t, "c1")
	par2 := "par2"
	for _, se := range []Session{
		{ID: par2, ProjectID: "p1", Name: par2, Provider: "claude", Model: "m", Mode: "auto", Branch: "b2"},
		{ID: "d1", ProjectID: "p1", ParentID: &par2, Name: "d1", Title: "title d1", Provider: "claude", Model: "m",
			Mode: "auto", Branch: "b-d1", Status: "working"},
	} {
		if err := r.svc.Store.Create(t.Context(), se, nil); err != nil {
			t.Fatal(err)
		}
	}
	api := &parentReports{Fake: r.sb.api, fail: map[string]bool{}, block: map[string]bool{}}
	r.svc.Sandboxes = &fakeSandboxesAPI{api: api}
	now := time.Date(2026, 12, 6, 10, 0, 0, 0, time.UTC)
	r.svc.Now = func() time.Time { return now }
	return r, api, &now
}

// A failed send backs its parent off (5 s, doubling, reset on success) and leaves the row due under the same
// command id; the other parent's report goes out in the same pass, not after the failing one's send.
func TestReport_backoff(t *testing.T) {
	r, api, now := passRig(t)
	ctx := t.Context()
	move(t, r, "c1", "failed", 3, "x")
	move(t, r, "d1", "failed", 4, "y")
	api.fail["par"], api.block["par"] = true, true
	api.release = make(chan struct{})
	backoff := map[string]reportBackoff{}
	if next := r.svc.reportPass(ctx, backoff); next != 5*time.Second {
		t.Errorf("next %s", next)
	}
	if api.stuck != 0 {
		t.Error("the failing parent's send held up the other parent's")
	}
	if got := api.sentTo("par2"); len(got) != 1 || got[0] != "report-d1-4" {
		t.Errorf("sent to par2 %v", got)
	}
	if b, ok := backoff["par"]; !ok || b.delay != 5*time.Second || len(backoff) != 1 {
		t.Errorf("back-off %+v", backoff)
	}
	api.block["par"] = false
	*now = now.Add(time.Second)
	if next := r.svc.reportPass(ctx, backoff); next != 4*time.Second || len(api.sentTo("par")) != 1 {
		t.Errorf("backed off: next %s, sent %v", next, api.sentTo("par"))
	}
	*now = now.Add(4 * time.Second)
	if next := r.svc.reportPass(ctx, backoff); next != 10*time.Second || len(api.sentTo("par")) != 2 {
		t.Errorf("second failure: next %s, sent %v", next, api.sentTo("par"))
	}
	*now = now.Add(10 * time.Second)
	api.fail["par"] = false
	if next := r.svc.reportPass(ctx, backoff); next != 0 || len(backoff) != 0 {
		t.Errorf("after success: next %s, back-off %+v", next, backoff)
	}
	got := api.sentTo("par")
	if len(got) != 3 || got[0] != "report-c1-3" || got[2] != "report-c1-3" {
		t.Errorf("sent to par %v", got)
	}
	if _, rep := seqs(t, r, "c1"); rep != 3 {
		t.Errorf("reported_seq %d", rep)
	}
	if got := api.sentTo("par2"); len(got) != 1 {
		t.Errorf("par2 told again: %v", got)
	}
}

// A parent's back-off goes once it has nothing due: here its child was archived.
func TestReport_backoffFreed(t *testing.T) {
	r, api, now := passRig(t)
	ctx := t.Context()
	move(t, r, "c1", "failed", 3, "x")
	api.fail["par"] = true
	backoff := map[string]reportBackoff{}
	r.svc.reportPass(ctx, backoff)
	if _, ok := backoff["par"]; !ok {
		t.Fatal("no back-off after a failed send")
	}
	if err := r.svc.Store.Archive(ctx, "c1", false); err != nil {
		t.Fatal(err)
	}
	*now = now.Add(time.Second)
	if next := r.svc.reportPass(ctx, backoff); next != 0 || len(backoff) != 0 {
		t.Errorf("next %s, back-off %+v", next, backoff)
	}
}

// A review session is marked reported in the pass that finds it, its parent backed off or the send before it failing;
// an implementer's report to that parent waits.
func TestReport_backoffNotForReviews(t *testing.T) {
	r, api, now := passRig(t)
	ctx := t.Context()
	par := "par"
	for _, id := range []string{"rev1", "rev2"} {
		if err := r.svc.Store.Create(ctx, Session{ID: id, ProjectID: "p1", ParentID: &par, WorksIn: &par, Name: id,
			ReviewRole: "plan-reviewer", Provider: "opencode", Model: "m", Mode: "plan", Status: "working"}, nil); err != nil {
			t.Fatal(err)
		}
	}
	api.fail[par] = true
	backoff := map[string]reportBackoff{}
	move(t, r, "c1", "failed", 3, "x")
	move(t, r, "rev1", "failed", 4, "y")
	r.svc.reportPass(ctx, backoff)
	if _, rep := seqs(t, r, "rev1"); rep != 4 || len(api.sentTo(par)) != 1 {
		t.Errorf("failed send: reported_seq %d, sent %v", rep, api.sentTo(par))
	}
	*now = now.Add(time.Second)
	move(t, r, "rev2", "question", 5, "z")
	if next := r.svc.reportPass(ctx, backoff); next != 4*time.Second || backoff[par].delay != reportBackoffMin {
		t.Errorf("next %s, back-off %+v", next, backoff)
	}
	if _, rep := seqs(t, r, "rev2"); rep != 5 {
		t.Errorf("backed off: reported_seq %d", rep)
	}
	if _, rep := seqs(t, r, "c1"); rep != 0 || len(api.sentTo(par)) != 1 {
		t.Errorf("implementer: reported_seq %d, sent %v", rep, api.sentTo(par))
	}
}

// A started session with its own worktrees whose turn was interrupted is told its parent as failed, with the reason; it
// is no finished worker, and a session nobody started stays done.
func TestReports_interruptedChild(t *testing.T) {
	r, par := reportRows(t, "c1")
	ctx := t.Context()
	for _, id := range []string{"c1", par} {
		if err := r.svc.Store.ApplyMirror(ctx, id, Mirror{LastSeq: 8, Status: "done", TurnEnded: true, Interrupted: true,
			LastText: "so far", SetLastText: true}); err != nil {
			t.Fatal(err)
		}
	}
	se := row(t, r, "c1")
	if !r.svc.report(ctx, r.sb.api, se) {
		t.Fatal("not reported")
	}
	if reps := reportsIn(t, r, par); len(reps) != 1 || reps[0].Outcome != event.ReportOutcomeFailed ||
		reps[0].Summary != interruptedText+"\n\nso far" {
		t.Errorf("reports %+v", reps)
	}
	if r.svc.finishedWorker(row(t, r, "c1")) {
		t.Error("a finished worker")
	}
	if got := childStatus(row(t, r, par)); got != "done" {
		t.Errorf("main session told as %s", got)
	}
}

// An interrupted review session waiting for the owner is archived as any stuck one.
func TestArchiveStuck_interrupted(t *testing.T) {
	r, lead := leadRig(t, apitypes.Orchestrated)
	id := reviewer(t, r, "c1", lead).ID
	settle(t, r, id, "question")
	interrupt(t, r, id)
	r.svc.archiveStuck(t.Context(), map[string]reportBackoff{})
	if row(t, r, id).ArchivedAt == nil {
		t.Error("stays")
	}
}

// A turn cut off by a sandbox stop is reported once the restarted host logs its failed, under that event's seq,
// exactly once.
func TestReport_cutOffConfirmed(t *testing.T) {
	r, api, _ := passRig(t)
	ctx := t.Context()
	if err := r.svc.Store.ApplyMirror(ctx, "c1", Mirror{LastSeq: 2, Status: "working", TurnStarted: true}); err != nil {
		t.Fatal(err)
	}
	r.svc.turnCutOff(ctx, row(t, r, "c1"))
	backoff := map[string]reportBackoff{}
	r.svc.reportPass(ctx, backoff)
	if got := api.sentTo("par"); len(got) != 0 {
		t.Fatalf("cut-off reported: %v", got)
	}
	if err := r.svc.Store.ApplyMirror(ctx, "c1", Mirror{LastSeq: 5, Status: "failed", TurnEnded: true}); err != nil {
		t.Fatal(err)
	}
	r.svc.reportPass(ctx, backoff)
	r.svc.reportPass(ctx, backoff)
	if got := api.sentTo("par"); len(got) != 1 || got[0] != "report-c1-5" {
		t.Errorf("sent %v", got)
	}
}

// A cut-off the restarted host never confirms (its next status is another) is not reported.
func TestReport_cutOffNotConfirmed(t *testing.T) {
	r, api, _ := passRig(t)
	ctx := t.Context()
	if err := r.svc.Store.ApplyMirror(ctx, "c1", Mirror{LastSeq: 2, Status: "working", TurnStarted: true}); err != nil {
		t.Fatal(err)
	}
	r.svc.turnCutOff(ctx, row(t, r, "c1"))
	for _, m := range []Mirror{{LastSeq: 4}, {LastSeq: 5, Status: "idle"}} {
		if err := r.svc.Store.ApplyMirror(ctx, "c1", m); err != nil {
			t.Fatal(err)
		}
		r.svc.reportPass(ctx, map[string]reportBackoff{})
	}
	if got := api.sentTo("par"); len(got) != 0 {
		t.Errorf("sent %v", got)
	}
}

// A turn that waits for the owner before it said anything reports what it waits for, never an earlier turn's text.
func TestReport_lastTextWaitingNoText(t *testing.T) {
	r, se, _ := noteRig(t)
	ctx := t.Context()
	r.svc.mirror(ctx, scripted{API: r.sb.api, evs: []event.Event{turnStarted(t, 1), text(t, 2, "turn one"),
		turnEnded(t, 3, event.TurnOutcomeCompleted), status(t, 4, event.SessionStatusDone), turnStarted(t, 5),
		status(t, 6, event.SessionStatusQuestion)}}, se, map[string]bool{}, map[string]toolInfo{})
	got := row(t, r, "s1")
	if got.LastText != "" {
		t.Errorf("last_text %q", got.LastText)
	}
	if sum := r.svc.reportSummary(ctx, r.sb.api, got); sum != "Waits for the owner: a question." {
		t.Errorf("summary %q", sum)
	}
}

// A plan's report carries the plan the turn proposed, not an earlier turn's.
func TestReport_lastTextPlan(t *testing.T) {
	r, se, _ := noteRig(t)
	ctx := t.Context()
	plan := func(seq int64, s string) event.Event {
		return ev(t, seq, 0, event.KindPlanProposed, event.PlanProposed{RequestID: "p", Plan: s})
	}
	evs := []event.Event{turnStarted(t, 1), plan(2, "old plan"), turnEnded(t, 3, event.TurnOutcomeCompleted),
		turnStarted(t, 4), plan(5, "# Plan\n\nstep one"), status(t, 6, event.SessionStatusPlan)}
	api := scripted{API: r.sb.api, evs: evs}
	r.svc.mirror(ctx, api, se, map[string]bool{}, map[string]toolInfo{})
	got := row(t, r, "s1")
	want := "Waits for the owner: plan approval.\n\n# Plan\n\nstep one"
	if sum := r.svc.reportSummary(ctx, api, got); sum != want {
		t.Errorf("summary %q", sum)
	}
}

// After a Flow restart mid-turn the follower knows no text of the turn: the turn's end takes it from the log, and
// a text the turn stored already (at a waiting status) is not blanked.
func TestMirror_lastTextAfterRestart(t *testing.T) {
	r, se, _ := noteRig(t)
	ctx := t.Context()
	log := []event.Event{turnStarted(t, 1), text(t, 2, "from before")}
	r.svc.mirror(ctx, scripted{API: r.sb.api, evs: log}, se, map[string]bool{}, map[string]toolInfo{})
	// A row mirrored before the open turn's text was stored has none: the turn's end reads the log.
	if err := r.svc.Store.ApplyMirror(ctx, "s1", Mirror{LastSeq: 2, SetLastText: true}); err != nil {
		t.Fatal(err)
	}
	log = append(log, turnEnded(t, 3, event.TurnOutcomeCompleted))
	r.svc.mirror(ctx, scripted{API: r.sb.api, evs: log}, row(t, r, "s1"), map[string]bool{}, map[string]toolInfo{})
	if got := row(t, r, "s1").LastText; got != "from before" {
		t.Errorf("recovered %q", got)
	}
	log = append(log, status(t, 4, event.SessionStatusDone), turnStarted(t, 5), text(t, 6, "which one?"),
		status(t, 7, event.SessionStatusQuestion))
	r.svc.mirror(ctx, scripted{API: r.sb.api, evs: log}, row(t, r, "s1"), map[string]bool{}, map[string]toolInfo{})
	log = append(log, turnEnded(t, 8, event.TurnOutcomeCompleted))
	r.svc.mirror(ctx, scripted{API: r.sb.api, evs: log}, row(t, r, "s1"), map[string]bool{}, map[string]toolInfo{})
	if got := row(t, r, "s1").LastText; got != "which one?" {
		t.Errorf("stored text blanked: %q", got)
	}
}

// A row left due by an earlier run is reported by a fresh service after its first tick, not before.
func TestReport_afterRestart(t *testing.T) {
	r, par := reportRows(t, "c1")
	move(t, r, "c1", "failed", 3, "x")
	fresh := &Service{Store: r.svc.Store, Projects: r.svc.Projects, Sandboxes: r.svc.Sandboxes, Hub: r.svc.Hub,
		Log: r.svc.Log, Retry: r.svc.Retry}
	shortReports(fresh)
	fresh.reportTick = 2 * time.Second
	start := time.Now()
	goReports(t, fresh)
	r.svc.Publish(t.Context(), "c1") // a wake before the first tick sends nothing
	time.Sleep(100 * time.Millisecond)
	if n := len(reportsIn(t, r, par)); n != 0 {
		t.Fatalf("%d reports before the first tick", n)
	}
	waitReports(t, r, par, 1)
	if el := time.Since(start); el < fresh.reportTick {
		t.Errorf("reported after %s", el)
	}
}

// A wait that answers a done session tells the parent its state: no report follows, the status counts as told.
func TestReport_waitAnswered(t *testing.T) {
	r, par := reportRig(t, "c1")
	ch := askAsync(t, r, "w1", par, flowdproto.ControlChildWait, flowdproto.ChildWait{Sessions: []string{"c1"},
		TimeoutSeconds: 30})
	waitHeld(t, r, "c1")
	move(t, r, "c1", "done", 3, "ok")
	if got := infos(t, <-ch); len(got) != 1 || got[0].Status != event.SessionStatusDone {
		t.Fatalf("wait %v", statuses(got))
	}
	noHolds(t, r)
	time.Sleep(300 * time.Millisecond)
	if n := len(reportsIn(t, r, par)); n != 0 {
		t.Errorf("%d reports after the wait answered", n)
	}
	if _, rep := seqs(t, r, "c1"); rep != 3 {
		t.Errorf("reported_seq %d", rep)
	}
}

// A wait that timed out while the session worked marks nothing: its done is reported.
func TestReport_waitTimedOut(t *testing.T) {
	r, par := reportRig(t, "c1")
	if got := infos(t, ask(t, r, "w1", par, flowdproto.ControlChildWait, flowdproto.ChildWait{
		Sessions: []string{"c1"}, TimeoutSeconds: 1})); got[0].Status != event.SessionStatusWorking {
		t.Fatalf("wait %v", statuses(got))
	}
	noHolds(t, r)
	move(t, r, "c1", "done", 3, "ok")
	if got := waitReports(t, r, par, 1); got[0].cmd != "report-c1-3" {
		t.Errorf("report %+v", got[0])
	}
}

// A wait for all holds the report of the one ready early: nothing reaches the parent while it runs; its answer with
// both ready tells both, so neither is reported.
func TestReport_waitAllHolds(t *testing.T) {
	r, par := reportRig(t, "c1", "c2")
	ch := askAsync(t, r, "w1", par, flowdproto.ControlChildWait, flowdproto.ChildWait{Sessions: []string{"c1", "c2"},
		TimeoutSeconds: 30})
	waitHeld(t, r, "c1", "c2")
	move(t, r, "c1", "failed", 3, "x")
	time.Sleep(300 * time.Millisecond)
	if n, q := len(reportsIn(t, r, par)), queuedIn(t, r, par); n != 0 || q != 0 {
		t.Fatalf("%d reports, %d queued while the wait ran", n, q)
	}
	move(t, r, "c2", "failed", 4, "y")
	if got := infos(t, <-ch); len(got) != 2 {
		t.Fatalf("wait %v", statuses(got))
	}
	noHolds(t, r)
	time.Sleep(300 * time.Millisecond)
	if n := len(reportsIn(t, r, par)); n != 0 {
		t.Errorf("%d reports after the wait answered", n)
	}
	if _, rep := seqs(t, r, "c1"); rep != 3 {
		t.Errorf("c1 reported_seq %d", rep)
	}
	if _, rep := seqs(t, r, "c2"); rep != 4 {
		t.Errorf("c2 reported_seq %d", rep)
	}
}

// dequeuedIn is the message ids the parent's log dequeued as removed, by their command.
func dequeuedIn(t *testing.T, r *rig, par string) map[string]string {
	t.Helper()
	out := map[string]string{}
	for _, e := range logOf(t, r, par) {
		var d event.MessageDequeued
		if e.Kind == event.KindMessageDequeued && json.Unmarshal(e.Data, &d) == nil &&
			d.Reason == event.DequeueReasonRemoved {
			out[d.MessageID] = e.Cmd
		}
	}
	return out
}

// busyParent opens a turn in par that waits for the owner, so a report queues behind it.
func busyParent(t *testing.T, r *rig, par string) {
	t.Helper()
	r.sb.api.Script = holdScript(t)
	say(t, r, par, "hold on", event.MessageOriginUser)
	eventually(t, "the parent's turn waits for the owner", func() bool {
		for _, e := range logOf(t, r, par) {
			if e.Kind == event.KindQuestionAsked {
				return true
			}
		}
		return false
	})
}

// A report queued behind the parent's open turn (no wait ran when it was decided) is withdrawn once a wait told the
// parent that state: it would start a turn about it again. Another session's queued report stays.
func TestReport_waitWithdrawsTheQueuedReport(t *testing.T) {
	r, par := reportRig(t, "c1", "c2")
	busyParent(t, r, par)
	move(t, r, "c1", "done", 3, "ok")
	move(t, r, "c2", "done", 4, "ok too")
	eventually(t, "both reports queued", func() bool { return queuedIn(t, r, par) >= 2 })
	if got := infos(t, ask(t, r, "w1", par, flowdproto.ControlChildWait, flowdproto.ChildWait{
		Sessions: []string{"c1"}, TimeoutSeconds: 30})); got[0].Status != event.SessionStatusDone {
		t.Fatalf("wait %v", statuses(got))
	}
	noHolds(t, r)
	var gone map[string]string
	eventually(t, "c1's report never left the queue", func() bool {
		gone = dequeuedIn(t, r, par)
		return len(gone) >= 1
	})
	if len(gone) != 1 || gone["report-c1-3"] != "withdraw-w1" {
		t.Errorf("dequeued %v", gone)
	}
	// The owner answers, the turn ends: only c2's report is delivered.
	release(t, r, par, "hold on")
	if got := waitReports(t, r, par, 1); len(got) != 1 || got[0].Session != "c2" {
		t.Errorf("delivered %+v", got)
	}
}

// A wait whose answer never reached the parent withdraws nothing: the queued report is all it has.
func TestReport_waitNotDeliveredKeepsTheQueuedReport(t *testing.T) {
	r, par := reportRig(t, "c1")
	busyParent(t, r, par)
	move(t, r, "c1", "done", 3, "ok")
	eventually(t, "the report queued", func() bool { return queuedIn(t, r, par) >= 1 })
	raw, _ := json.Marshal(flowdproto.ChildWait{Sessions: []string{"c1"}, TimeoutSeconds: 30})
	api := refusedReply{Fake: r.sb.api, replied: make(chan struct{}, 1)}
	r.svc.dispatch(t.Context(), api, flowdproto.ControlRequest{ID: "w1", Session: par,
		Kind: flowdproto.ControlChildWait, Data: raw})
	waittest.Recv(t, "the wait's answer", api.replied)
	noHolds(t, r) // the hold goes only after the refused answer's after(false), which would withdraw
	if gone := dequeuedIn(t, r, par); len(gone) != 0 {
		t.Errorf("dequeued %v", gone)
	}
}

// refusedReply is notPending that tells on replied when it refused a reply.
type refusedReply struct {
	*flowdfake.Fake
	replied chan struct{}
}

func (f refusedReply) ReplyControl(context.Context, flowdproto.ControlReply) error {
	f.replied <- struct{}{}
	return flowdproto.ErrNotPending
}

// notPending refuses every control reply: the caller left.
type notPending struct{ *flowdfake.Fake }

func (notPending) ReplyControl(context.Context, flowdproto.ControlReply) error {
	return flowdproto.ErrNotPending
}

// A wait whose answer was refused as not pending told the parent nothing: the hold goes and the report follows.
func TestReport_waitNotDelivered(t *testing.T) {
	r, par := reportRig(t, "c1")
	raw, _ := json.Marshal(flowdproto.ChildWait{Sessions: []string{"c1"}, TimeoutSeconds: 30})
	r.svc.dispatch(t.Context(), notPending{r.sb.api}, flowdproto.ControlRequest{ID: "w1", Session: par,
		Kind: flowdproto.ControlChildWait, Data: raw})
	waitHeld(t, r, "c1")
	move(t, r, "c1", "failed", 3, "x")
	if got := waitReports(t, r, par, 1); got[0].cmd != "report-c1-3" {
		t.Errorf("report %+v", got[0])
	}
	noHolds(t, r)
}

// any answered for A marks A only: B, not ready in the answer, is reported once it is.
func TestReport_waitAny(t *testing.T) {
	r, par := reportRig(t, "a", "b")
	ch := askAsync(t, r, "w1", par, flowdproto.ControlChildWait, flowdproto.ChildWait{Sessions: []string{"a", "b"},
		Any: true, TimeoutSeconds: 30})
	waitHeld(t, r, "a", "b")
	move(t, r, "a", "question", 3, "which?")
	if got := infos(t, <-ch); len(got) != 2 {
		t.Fatalf("wait %v", statuses(got))
	}
	noHolds(t, r)
	if _, rep := seqs(t, r, "a"); rep != 3 {
		t.Errorf("a reported_seq %d", rep)
	}
	move(t, r, "b", "failed", 4, "x")
	waitReports(t, r, par, 1)
	time.Sleep(300 * time.Millisecond)
	if got := reportsIn(t, r, par); len(got) != 1 || got[0].cmd != "report-b-4" {
		t.Errorf("reports %+v", got)
	}
}

// A turn cut off by a sandbox stop (failed, written without an event) is not reported.
func TestReport_turnCutOff(t *testing.T) {
	r, par := reportRig(t, "c1")
	// A status not reported moves status_seq: the cut-off must not be reported under that seq either.
	if err := r.svc.Store.ApplyMirror(t.Context(), "c1", Mirror{LastSeq: 2, Status: "queued",
		TurnStarted: true}); err != nil {
		t.Fatal(err)
	}
	se, err := r.svc.Store.Get(t.Context(), "c1")
	if err != nil {
		t.Fatal(err)
	}
	r.svc.turnCutOff(t.Context(), se)
	time.Sleep(300 * time.Millisecond)
	cut, _ := r.svc.Store.Get(t.Context(), "c1")
	if cut.Status != "failed" || cut.StatusSeq != 0 || cut.ReportedSeq != 2 {
		t.Errorf("row status %s seq %d reported %d", cut.Status, cut.StatusSeq, cut.ReportedSeq)
	}
	if n := len(reportsIn(t, r, par)); n != 0 {
		t.Errorf("%d reports of a cut-off", n)
	}
}

// status_seq moves only when the status changes; MarkReported never moves backwards; Unreported lists only started
// sessions not archived whose reportable status is not told.
func TestSQL_reportSeqs(t *testing.T) {
	r, _ := reportRows(t, "c1", "c2", "c3")
	ctx := t.Context()
	st := r.svc.Store
	for _, m := range []struct {
		id     string
		status string
		seq    int64
	}{{"c1", "done", 3}, {"c1", "done", 5}, {"c2", "working", 4}, {"c3", "plan", 6}, {"par", "failed", 2}} {
		if err := st.ApplyMirror(ctx, m.id, Mirror{LastSeq: m.seq, Status: m.status}); err != nil {
			t.Fatal(err)
		}
	}
	if s, _ := seqs(t, r, "c1"); s != 3 {
		t.Errorf("c1 status_seq %d", s)
	}
	list, err := st.Unreported(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if ids := idsOf(list); ids != "c1,c3" {
		t.Errorf("unreported %s", ids)
	}
	if err := st.MarkReported(ctx, "c1", 3); err != nil {
		t.Fatal(err)
	}
	if err := st.MarkReported(ctx, "c1", 1); err != nil {
		t.Fatal(err)
	}
	if err := st.Archive(ctx, "c3", false); err != nil {
		t.Fatal(err)
	}
	if _, rep := seqs(t, r, "c1"); rep != 3 {
		t.Errorf("c1 reported_seq %d", rep)
	}
	if list, _ = st.Unreported(ctx); len(list) != 0 {
		t.Errorf("unreported %s", idsOf(list))
	}
	if err := st.MarkReported(ctx, "nope", 1); !errors.Is(err, ErrNotFound) {
		t.Errorf("mark of no session: %v", err)
	}
}

func idsOf(list []Session) string {
	ids := make([]string, 0, len(list))
	for _, se := range list {
		ids = append(ids, se.ID)
	}
	return strings.Join(ids, ",")
}
