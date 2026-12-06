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
	deadline := time.Now().Add(5 * time.Second)
	for !ok() {
		if time.Now().After(deadline) {
			t.Fatal(what)
		}
		time.Sleep(10 * time.Millisecond)
	}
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
	r, par := childRig(t, parentAuto)
	shortReports(r.svc)
	r.svc.doneQuiet = 2 * time.Second // the question's report cannot be the quiet time's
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
	start := time.Now()
	child := startChild(t, r, "c1", par, flowdproto.ChildCreate{Title: "t", Prompt: "ask"})
	got := waitReports(t, r, par, 1)
	if got[0].Outcome != event.ReportOutcomeNeedsUser || got[0].Summary != "which one?" {
		t.Errorf("first report %+v", got[0])
	}
	if el := time.Since(start); el > 1500*time.Millisecond {
		t.Errorf("needs_user reported after %s", el)
	}
	if _, err := r.svc.Command(t.Context(), child.ID, "a1", event.CmdQuestionReply,
		event.QuestionReply{RequestID: "q1", Text: "the first"}); err != nil {
		t.Fatal(err)
	}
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
	r, par := reportRig(t, "c1")
	move(t, r, "c1", "done", 3, "first")
	time.Sleep(50 * time.Millisecond)
	move(t, r, "c1", "working", 5, "")
	time.Sleep(400 * time.Millisecond)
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

// failingReports fails the first fails child.report commands and records every one's id.
type failingReports struct {
	*flowdfake.Fake
	mu    sync.Mutex
	fails int
	ids   []string
}

func (f *failingReports) Command(ctx context.Context, c event.Command) (flowdproto.CommandResult, error) {
	if c.Kind == event.CmdChildReport {
		f.mu.Lock()
		f.ids = append(f.ids, c.ID)
		fail := f.fails > 0
		f.fails--
		f.mu.Unlock()
		if fail {
			return flowdproto.CommandResult{}, errors.New("host gone")
		}
	}
	return f.Fake.Command(ctx, c)
}

// A failed send leaves the row due; the next pass sends the same command id again.
func TestReport_failedSendRetried(t *testing.T) {
	r, par := reportRows(t, "c1")
	api := &failingReports{Fake: r.sb.api, fails: 2}
	r.svc.Sandboxes = &fakeSandboxesAPI{api: api}
	move(t, r, "c1", "failed", 3, "x")
	goReports(t, r.svc)
	waitReports(t, r, par, 1)
	api.mu.Lock()
	ids := append([]string(nil), api.ids...)
	api.mu.Unlock()
	if len(ids) < 3 {
		t.Fatalf("sent %v", ids)
	}
	for _, id := range ids {
		if id != "report-c1-3" {
			t.Errorf("sent %v", ids)
			break
		}
	}
	if _, rep := seqs(t, r, "c1"); rep != 3 {
		t.Errorf("reported_seq %d", rep)
	}
}

// A row left due by an earlier run is reported by a fresh service after its first tick, not before.
func TestReport_afterRestart(t *testing.T) {
	r, par := reportRows(t, "c1")
	move(t, r, "c1", "failed", 3, "x")
	fresh := &Service{Store: r.svc.Store, Projects: r.svc.Projects, Sandboxes: r.svc.Sandboxes, Hub: r.svc.Hub,
		Log: r.svc.Log, Retry: r.svc.Retry}
	shortReports(fresh)
	fresh.reportTick = 300 * time.Millisecond
	start := time.Now()
	goReports(t, fresh)
	r.svc.Publish(t.Context(), "c1") // a wake before the first tick sends nothing
	time.Sleep(100 * time.Millisecond)
	if n := len(reportsIn(t, r, par)); n != 0 {
		t.Fatalf("%d reports before the first tick", n)
	}
	waitReports(t, r, par, 1)
	if el := time.Since(start); el < 300*time.Millisecond {
		t.Errorf("reported after %s", el)
	}
}

// A wait that answers a done session tells the parent its state: no report follows, the status counts as told.
func TestReport_waitAnswered(t *testing.T) {
	r, par := reportRig(t, "c1")
	ch := askAsync(t, r, "w1", par, flowdproto.ControlChildWait, flowdproto.ChildWait{Sessions: []string{"c1"},
		TimeoutSeconds: 30})
	time.Sleep(50 * time.Millisecond)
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
	time.Sleep(50 * time.Millisecond)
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
	time.Sleep(50 * time.Millisecond)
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
	time.Sleep(50 * time.Millisecond)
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
	if cut.Status != "failed" || cut.StatusSeq != 2 || cut.ReportedSeq != 2 {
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
