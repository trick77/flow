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

	"github.com/trick77/flow/internal/event"
	"github.com/trick77/flow/internal/flowdproto"
	"github.com/trick77/flow/internal/flowdproto/flowdfake"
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

// reportPass is one pass of the report loop with its sends over and booked in backoff; it returns when the next is due.
func (s *Service) reportPass(ctx context.Context, backoff backoffs) time.Duration {
	out := newOutbox(s.kickReports)
	next := s.startReports(ctx, backoff, out)
	out.wg.Wait()
	now := s.now()
	out.settle(backoff, now)
	for id := range backoff {
		if d := backoff.wait(id, now); d > 0 && (next == 0 || d < next) {
			next = d
		}
	}
	return next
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
	ctl := controlOf(t, r.svc, nil)
	ctx, cancel := context.WithCancel(t.Context())
	t.Cleanup(func() {
		cancel()
		ctl.Wait()
	})
	ctl.Go(ctx)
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

// What falls due while a report or a reply to a slow session is under way goes out to another session meanwhile, a
// report as well as a reply.
func TestReport_slowParent(t *testing.T) {
	kinds := map[string]func(t *testing.T, r *rig, par, child string) string{
		"report": func(t *testing.T, r *rig, _, child string) string {
			move(t, r, child, "failed", 3, "x")
			return "report-" + child + "-3"
		},
		"reply": func(t *testing.T, r *rig, par, _ string) string {
			id := "to-" + par
			if _, err := r.svc.Store.AddRequest(t.Context(), Request{ID: id, FromSession: par, ToSession: "c1"}); err != nil {
				t.Fatal(err)
			}
			if _, err := r.svc.Store.AnswerRequest(t.Context(), id, "done", "x"); err != nil {
				t.Fatal(err)
			}
			return "reply-" + id
		},
	}
	for slow, slowDue := range kinds {
		for other, otherDue := range kinds {
			t.Run(other+" during a slow "+slow, func(t *testing.T) {
				r, api, _ := passRig(t)
				api.block["par"] = true
				api.release = make(chan struct{}) // closed once par2's is through
				goReports(t, r.svc)
				slowDue(t, r, "par", "c1")
				eventually(t, "par is being sent to", func() bool { return len(api.sentTo("par")) > 0 })
				want := otherDue(t, r, "par2", "d1")
				waittest.Done(t, "par2 told", api.release)
				api.mu.Lock()
				if api.stuck != 0 {
					t.Error("par2 told only once the send to par gave up")
				}
				api.mu.Unlock()
				if got := api.sentTo("par2"); len(got) != 1 || got[0] != want {
					t.Errorf("sent to par2 %v, want %s", got, want)
				}
			})
		}
	}
}

// A done or failed still due when the child's next turn begins is not told without its text, which that start cleared:
// the next turn's own end is.
func TestReport_nextTurnBegins(t *testing.T) {
	for _, status := range []string{"done", "failed"} {
		t.Run(status, func(t *testing.T) {
			r, api, now := passRig(t)
			*now = time.Now().Add(time.Hour) // past the quiet time
			ctx := t.Context()
			move(t, r, "c1", status, 3, "the result")
			// turn.started is mirrored, the status working after it not yet.
			if err := r.svc.Store.ApplyMirror(ctx, "c1", Mirror{LastSeq: 5, TurnStarted: true, SetLastText: true}); err != nil {
				t.Fatal(err)
			}
			r.svc.reportPass(ctx, backoffs{})
			if got := api.sentTo("par"); len(got) != 0 {
				t.Errorf("sent %v", got)
			}
			move(t, r, "c1", "working", 6, "")
			if err := r.svc.Store.ApplyMirror(ctx, "c1", Mirror{LastSeq: 8, TurnEnded: true}); err != nil {
				t.Fatal(err)
			}
			move(t, r, "c1", status, 9, "the next one")
			r.svc.reportPass(ctx, backoffs{})
			if got := api.sentTo("par"); len(got) != 1 || got[0] != "report-c1-9" {
				t.Errorf("after the turn: sent %v", got)
			}
		})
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

// A started session whose host died in its turn, the sandbox up, is closed by the idle pass once it was quiet for
// deadHostAfter and reported failed once; no host stays. One at work in a long silent tool call is left alone.
func TestReport_hostDied(t *testing.T) {
	start := time.Now()
	var ahead atomic.Int64 // the followers read the clock too
	r, par := childRig(t, parentAuto, func(s *Service) {
		s.Now = func() time.Time { return start.Add(time.Duration(ahead.Load())) }
	})
	r.sb.api.Script = func(string) []event.EventDraft { return []event.EventDraft{flowdfake.Hold()} }
	dead := startChild(t, r, "q1", par, flowdproto.ChildCreate{Title: "dies", Prompt: "go"})
	alive := startChild(t, r, "q2", par, flowdproto.ChildCreate{Title: "works", Prompt: "go"})
	for _, id := range []string{dead.ID, alive.ID} {
		waitRow(t, r, id, func(se Session) bool {
			st, err := r.sb.api.Session(t.Context(), id)
			return err == nil && se.Status == "working" && se.LastSeq == st.LastSeq
		})
	}
	r.sb.api.KillUnit(dead.ID)
	idlePass(t, r)
	if se := row(t, r, dead.ID); se.Status != "working" {
		t.Errorf("looked at too soon: %s", se.Status)
	}
	ahead.Store(int64(deadHostAfter))
	idlePass(t, r)
	waitRow(t, r, dead.ID, func(se Session) bool { return se.Status == "failed" && se.TurnStartedAt == nil })
	ahead.Store(int64(2 * deadHostAfter)) // past the report's quiet time
	r.svc.reportPass(t.Context(), backoffs{})
	r.svc.reportPass(t.Context(), backoffs{})
	got := reportsIn(t, r, par)
	if len(got) != 1 || got[0].Session != dead.ID || got[0].Outcome != event.ReportOutcomeFailed {
		t.Errorf("reports %+v", got)
	}
	if u := hostUnit(t, r, dead.ID); u == flowdproto.UnitActive {
		t.Error("the host that closed the turn still runs")
	}
	if se := row(t, r, alive.ID); se.Status != "working" || hostUnit(t, r, alive.ID) != flowdproto.UnitActive {
		t.Errorf("the working one is %s", se.Status)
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

// A summary over reportSummaryMax bytes is cut at a rune boundary with the cut line inside the limit.
func TestReportSummary_cut(t *testing.T) {
	line := "\n[Flow: cut here. get_status holds the session's last text in full.]"
	long := strings.Repeat("x", 3900) + strings.Repeat("é", 100)
	exact := strings.Repeat("y", reportSummaryMax)
	if got := cutSummary(exact); got != exact {
		t.Errorf("exact summary changed: %d bytes", len(got))
	}
	r := newRig(t)
	got := r.svc.reportSummary(t.Context(), nil, Session{Status: "done", LastText: long})
	if len(got) > reportSummaryMax || !utf8.ValidString(got) || !strings.HasSuffix(got, line) {
		t.Errorf("report summary: %d bytes, valid %v", len(got), utf8.ValidString(got))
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
	want := "Waits for the owner: plan approval.\n\n# Plan\n\nstep one"
	if sum := r.svc.reportSummary(ctx, api, row(t, r, "s1")); sum != want {
		t.Errorf("summary %q", sum)
	}
}
