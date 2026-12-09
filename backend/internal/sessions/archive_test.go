package sessions

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/trick77/ship/kit/waittest"

	"github.com/trick77/flow/internal/apitypes"
	"github.com/trick77/flow/internal/event"
	"github.com/trick77/flow/internal/flowdproto"
	"github.com/trick77/flow/internal/metering"
	"github.com/trick77/flow/internal/sandboxes"
)

// The spec carries the server's session limits and the replay switch to every host start.
func TestSpec_limitsAndReplay(t *testing.T) {
	r := newRig(t)
	limits := flowdproto.Limits{MemoryMaxBytes: 5 << 30, CPUQuotaPercent: 300, TasksMax: 4096}
	r.svc.Limits = func() flowdproto.Limits { return limits }
	r.svc.Replay = true
	w := create(t, r, `{"projectId":"p1","repoIds":["r1"],"provider":"claude","model":"m","mode":"plan",
		"claudeAuth":"api_key"}`)
	if w.Code != http.StatusCreated {
		t.Fatalf("create: %d %s", w.Code, w.Body)
	}
	var s apitypes.Session
	_ = json.Unmarshal(w.Body.Bytes(), &s)
	spec, ok := r.sb.api.Spec(s.Summary.ID)
	if !ok || spec.Limits != limits || !spec.Replay || spec.ClaudeAuth != "api_key" || spec.Model != "m" ||
		spec.Mode != "plan" || spec.Provider != "claude" {
		t.Errorf("spec %+v", spec)
	}
}

// Archiving stops the host with its worktrees and closes the session's terminal, which would otherwise keep a shell
// with the session's credential running.
func TestArchive_closesTheTerminal(t *testing.T) {
	r := newRig(t)
	var closed []string
	r.svc.CloseTerminals = func(ctx context.Context, api flowdproto.API, id string) error {
		closed = append(closed, id)
		return api.CloseTerminal(ctx, "s-"+id+"-1")
	}
	w := create(t, r, `{"projectId":"p1","repoIds":["r1"],"provider":"claude","model":"m","mode":"auto"}`)
	var s apitypes.Session
	_ = json.Unmarshal(w.Body.Bytes(), &s)
	id := s.Summary.ID
	ctx := t.Context()
	if _, err := r.sb.api.EnsureTerminal(ctx, flowdproto.TerminalSpec{ID: "s-" + id + "-1", Session: id, Dir: s.Dir,
		Cols: 80, Rows: 24}); err != nil {
		t.Fatal(err)
	}
	archive := func(id string) int {
		req := httptest.NewRequest("DELETE", "/", nil)
		req.SetPathValue("sessionId", id)
		w := httptest.NewRecorder()
		(&API{Service: r.svc}).ArchiveSession(w, req)
		return w.Code
	}
	if c := archive(id); c != http.StatusNoContent {
		t.Fatalf("archive: %d", c)
	}
	if ts := r.sb.api.TerminalStates(); len(ts) != 0 || len(closed) != 1 {
		t.Errorf("terminal left: %+v (closed %v)", ts, closed)
	}
	// Recaps are off: the log went with the archive, which flowd refuses while the host runs or the cleanup is left.
	if st, err := r.sb.api.Session(ctx, id); !errors.Is(err, flowdproto.ErrNotFound) ||
		!slices.Equal(r.sb.api.SessionLogDrops(), []string{id}) {
		t.Errorf("host %+v %v, log drops %v", st, err, r.sb.api.SessionLogDrops())
	}
	if se, _ := r.svc.Store.Get(ctx, id); se.ArchivedAt == nil || !se.LogDropped {
		t.Errorf("row archived %v, log dropped %v", se.ArchivedAt != nil, se.LogDropped)
	}
	if c := archive(id); c != http.StatusNoContent || len(closed) != 1 {
		t.Errorf("second archive: %d, closed %v", c, closed)
	}
	if c := archive("nope"); c != http.StatusNotFound {
		t.Errorf("unknown session: %d", c)
	}
	// A sandbox that cannot be reached leaves the session as it is.
	w = create(t, r, `{"projectId":"p1","repoIds":["r2"],"provider":"claude","model":"m","mode":"auto"}`)
	_ = json.Unmarshal(w.Body.Bytes(), &s)
	r.svc.CloseTerminals = func(context.Context, flowdproto.API, string) error { return errors.New("flowd gone") }
	if c := archive(s.Summary.ID); c != http.StatusServiceUnavailable && c/100 != 5 {
		t.Errorf("archive with flowd failing: %d", c)
	}
	if se, _ := r.svc.Store.Get(ctx, s.Summary.ID); se.ArchivedAt != nil {
		t.Error("archived although its terminal was not closed")
	}
	// The terminal's failure does not keep the host running: it is stopped all the same.
	if st, _ := r.sb.api.Session(ctx, s.Summary.ID); st.Unit != flowdproto.UnitInactive {
		t.Errorf("host after a failed terminal close: %+v", st)
	}
}

// A create whose host fails removes the row and tells Archived too, so the previews area drops what a request in the
// meantime left of the session; a create that succeeds tells nobody.
func TestCreate_failedTellsArchived(t *testing.T) {
	r := newRig(t)
	var told []string
	r.svc.Archived = func(id string) { told = append(told, id) }
	if w := create(t, r, `{"projectId":"p1","repoIds":["r1"],"provider":"claude","model":"m","mode":"auto"}`); w.Code != 201 {
		t.Fatalf("create: %d %s", w.Code, w.Body)
	}
	if len(told) != 0 {
		t.Fatalf("a created session told Archived: %v", told)
	}
	f := &failingEnsure{failingCommand: failingCommand{Fake: r.sb.api}}
	r.svc.Sandboxes = &fakeSandboxesAPI{api: f}
	if w := create(t, r, `{"projectId":"p1","repoIds":["r2"],"provider":"claude","model":"m","mode":"auto"}`); w.Code != 503 {
		t.Fatalf("failing host: %d %s", w.Code, w.Body)
	}
	if len(told) != 1 || told[0] == "" {
		t.Errorf("told %v", told)
	} else if _, err := r.svc.Store.Get(t.Context(), told[0]); !errors.Is(err, ErrNotFound) {
		t.Errorf("told %s, row still there: %v", told[0], err)
	}
}

// meterLog is a Meter that records whose follow ended.
type meterLog struct{ forgot chan string }

func (m meterLog) Observe(context.Context, metering.Session, event.Event) error { return nil }
func (m meterLog) Forget(id string)                                             { m.forgot <- id }

// Archiving takes the session out of every sidebar (session.removed, not an update the UI upserts) and ends its
// follower, which would otherwise keep a stream to flowd open for as long as the sandbox runs.
func TestArchive_removesAndUnfollows(t *testing.T) {
	r := newRig(t)
	meter := meterLog{forgot: make(chan string, 4)}
	r.svc.Meter = meter
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	if err := r.svc.Start(ctx); err != nil {
		t.Fatal(err)
	}
	w := create(t, r, `{"projectId":"p1","repoIds":["r1"],"provider":"claude","model":"m","mode":"auto"}`)
	var s apitypes.Session
	_ = json.Unmarshal(w.Body.Bytes(), &s)
	id := s.Summary.ID
	events, unsub, _ := r.hub.Subscribe("")
	defer unsub()
	if err := r.svc.Archive(t.Context(), id); err != nil {
		t.Fatal(err)
	}
	timeout := time.After(waittest.HangGuard)
	for removed := false; !removed; {
		select {
		case e := <-events: // updates from before the archive may come first
			removed = e.Kind == apitypes.AppEventKindSessionRemoved && e.SessionID == id
		case <-timeout:
			t.Fatal("no session.removed")
		}
	}
	select {
	case got := <-meter.forgot:
		if got != id {
			t.Errorf("forgot %s", got)
		}
	case <-timeout:
		t.Fatal("the follower of the archived session still runs")
	}
	// The ending follower frees its place after the meter's Forget, so the place may still be taken a moment longer.
	for {
		r.svc.mu.Lock()
		left := r.svc.follows[id]
		r.svc.mu.Unlock()
		if left == nil {
			break
		}
		select {
		case <-timeout:
			t.Fatal("the follower's place is still taken")
		case <-time.After(5 * time.Millisecond):
		}
	}
	// Nothing re-adds it: a publish for an archived row is a removal too.
	r.svc.Publish(t.Context(), id)
	for {
		select {
		case e := <-events:
			if e.SessionID == id && e.Kind != apitypes.AppEventKindSessionRemoved {
				t.Fatalf("archived session published as %s", e.Kind)
			}
		case <-time.After(50 * time.Millisecond):
			return
		}
	}
}

// Archiving never starts a stopped sandbox: nothing of the session runs there, so it is marked archived with its
// cleanup pending, and the sandbox's next bring-up removes host and worktrees (Sweep). A failure that proves nothing
// (not "not warm") still fails the archive: a host with the session's credential may be running.
func TestArchive_stoppedSandbox(t *testing.T) {
	r := newRig(t)
	w := create(t, r, `{"projectId":"p1","repoIds":["r1"],"provider":"claude","model":"m","mode":"auto"}`)
	var s apitypes.Session
	_ = json.Unmarshal(w.Body.Bytes(), &s)
	id := s.Summary.ID
	ctx := t.Context()
	r.sb.warmErr = errors.New("store locked")
	if err := r.svc.Archive(ctx, id); err == nil {
		t.Fatal("archived on an error that proves nothing")
	}
	if se, _ := r.svc.Store.Get(ctx, id); se.ArchivedAt != nil {
		t.Fatal("archived on an error that proves nothing")
	}
	// Not warm by the records (failed) while the instance runs: no proof either, told as sandbox_unavailable.
	r.sb.warmErr = fmt.Errorf("%w (recorded failed)", sandboxes.ErrMayRun)
	var ae *apitypes.Error
	if err := r.svc.Archive(ctx, id); !errors.As(err, &ae) || ae.Code != apitypes.ErrorCodeSandboxUnavailable {
		t.Fatalf("archive on a failed, running sandbox: %v", err)
	}
	if se, _ := r.svc.Store.Get(ctx, id); se.ArchivedAt != nil {
		t.Fatal("archived while the sandbox may run")
	}
	r.sb.warmErr = sandboxes.ErrNotWarm
	ensures := r.sb.ensures.Load()
	if err := r.svc.Archive(ctx, id); err != nil {
		t.Fatal(err)
	}
	if n := r.sb.ensures.Load(); n != ensures {
		t.Errorf("archive started the sandbox (%d ensures)", n-ensures)
	}
	se, _ := r.svc.Store.Get(ctx, id)
	if se.ArchivedAt == nil || !se.CleanupPending || se.LogDropped || len(r.sb.api.SessionLogDrops()) != 0 {
		t.Fatalf("row %+v, log drops %v", se, r.sb.api.SessionLogDrops())
	}
	// The sandbox is up again: the sweep finishes the cleanup, then drops the log (recaps are off).
	r.sb.warmErr = nil
	r.svc.Sweep(ctx, r.sb.api)
	if st, err := r.sb.api.Session(ctx, id); !errors.Is(err, flowdproto.ErrNotFound) ||
		!slices.Equal(r.sb.api.SessionLogDrops(), []string{id}) {
		t.Errorf("host after the sweep %+v %v, log drops %v", st, err, r.sb.api.SessionLogDrops())
	}
	if se, _ := r.svc.Store.Get(ctx, id); se.CleanupPending || !se.LogDropped {
		t.Errorf("after the sweep: pending %v, log dropped %v", se.CleanupPending, se.LogDropped)
	}
}

// The per-session lock excludes as before, and its entry goes with the last holder: archived sessions and ids that
// named nothing leave no lock behind.
func TestLock_entriesDoNotPileUp(t *testing.T) {
	r := newRig(t)
	var wg sync.WaitGroup
	inside := atomic.Int32{}
	for range 50 {
		wg.Go(func() {
			unlock := r.svc.Lock("s1")
			if inside.Add(1) != 1 {
				t.Error("two holders of one session's lock")
			}
			time.Sleep(100 * time.Microsecond)
			inside.Add(-1)
			unlock()
		})
	}
	wg.Wait()
	w := create(t, r, `{"projectId":"p1","repoIds":["r1"],"provider":"claude","model":"m","mode":"auto"}`)
	var s apitypes.Session
	_ = json.Unmarshal(w.Body.Bytes(), &s)
	if err := r.svc.Archive(t.Context(), s.Summary.ID); err != nil {
		t.Fatal(err)
	}
	r.svc.mu.Lock()
	n := len(r.svc.locks)
	r.svc.mu.Unlock()
	if n != 0 {
		t.Errorf("%d lock entries left", n)
	}
}

// A host start in flight (waiting for the sandbox) and an archive are serialized: the archive waits for it and then
// stops what it started, instead of marking the session archived while the start recreates host and worktrees.
func TestArchive_waitsForAHostStart(t *testing.T) {
	r := newRig(t)
	w := create(t, r, `{"projectId":"p1","repoIds":["r1"],"provider":"claude","model":"m","mode":"auto"}`)
	var s apitypes.Session
	_ = json.Unmarshal(w.Body.Bytes(), &s)
	id := s.Summary.ID
	ctx := t.Context()
	if err := r.sb.api.StopSession(ctx, id, false); err != nil { // idle and stopped: the next message starts it
		t.Fatal(err)
	}
	r.sb.ensuring, r.sb.proceed = make(chan struct{}), make(chan struct{})
	hosted := make(chan error, 1)
	go func() { _, err := r.svc.Host(ctx, id); hosted <- err }()
	<-r.sb.ensuring // the send waits for its sandbox
	archived := make(chan error, 1)
	go func() { archived <- r.svc.Archive(ctx, id) }()
	early := false
	select {
	case err := <-archived: // without the lock the archive runs right through
		early = true
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(100 * time.Millisecond):
	}
	close(r.sb.proceed)
	if err := <-hosted; err != nil {
		t.Fatal(err)
	}
	if !early {
		if err := <-archived; err != nil {
			t.Fatal(err)
		}
	}
	if st, _ := r.sb.api.Session(ctx, id); st.Unit == flowdproto.UnitActive || len(st.Worktrees) != 0 {
		t.Errorf("an archived session's host runs: %+v", st)
	}
}

// archiveHTTP archives through the API, with drop=true when drop, and returns the status and the error body.
func archiveHTTP(t *testing.T, r *rig, id string, drop bool) (int, apitypes.Error) {
	t.Helper()
	target := "/"
	if drop {
		target = "/?drop=true"
	}
	req := httptest.NewRequest("DELETE", target, nil)
	req.SetPathValue("sessionId", id)
	w := httptest.NewRecorder()
	(&API{Service: r.svc}).ArchiveSession(w, req)
	var e apitypes.Error
	if w.Code != http.StatusNoContent {
		_ = json.Unmarshal(w.Body.Bytes(), &e)
	}
	return w.Code, e
}

// Without drop an archive that would lose work is refused with what it would lose, and the session stays; with drop
// it goes. A clean session needs no drop.
func TestArchive_refusedWhenWorkWouldBeLost(t *testing.T) {
	r := newRig(t)
	ctx := t.Context()
	w := create(t, r, `{"projectId":"p1","repoIds":["r1"],"provider":"claude","model":"m","mode":"auto"}`)
	var s apitypes.Session
	_ = json.Unmarshal(w.Body.Bytes(), &s)
	id := s.Summary.ID
	r.sb.api.SetArchiveLoss(id, flowdproto.ArchiveLoss{Stray: 4, Repos: []flowdproto.RepoLoss{
		{Repo: "trick77/flow", ChangedFiles: 3, UnpushedCommits: 2}, {Repo: "trick77/clean"}}})
	code, e := archiveHTTP(t, r, id, false)
	want := apitypes.ArchiveCheck{Reachable: true, StrayFiles: 4,
		Repos: []apitypes.RepoLoss{{Repo: "trick77/flow", ChangedFiles: 3, UnpushedCommits: 2}}}
	if code != http.StatusConflict || e.Code != apitypes.ErrorCodeWorkWouldBeLost || e.ArchiveCheck == nil ||
		fmt.Sprint(*e.ArchiveCheck) != fmt.Sprint(want) {
		t.Fatalf("archive with work: %d %+v %+v", code, e, e.ArchiveCheck)
	}
	if se, _ := r.svc.Store.Get(ctx, id); se.ArchivedAt != nil {
		t.Fatal("archived although work would be lost")
	}
	// Checked with the host stopped (nothing wrote after the check), and left stopped: the next message starts it.
	if st, _ := r.sb.api.Session(ctx, id); len(st.Worktrees) == 0 || st.Unit != flowdproto.UnitInactive {
		t.Fatalf("after the refused archive: %+v", st)
	}
	// The route reports the same.
	req := httptest.NewRequest("GET", "/", nil)
	req.SetPathValue("sessionId", id)
	rec := httptest.NewRecorder()
	(&API{Service: r.svc}).CheckArchive(rec, req)
	var got apitypes.ArchiveCheck
	_ = json.Unmarshal(rec.Body.Bytes(), &got)
	if rec.Code != http.StatusOK || fmt.Sprint(got) != fmt.Sprint(want) {
		t.Errorf("check: %d %+v", rec.Code, got)
	}
	if code, _ := archiveHTTP(t, r, id, true); code != http.StatusNoContent {
		t.Fatalf("archive with drop: %d", code)
	}
	if se, _ := r.svc.Store.Get(ctx, id); se.ArchivedAt == nil {
		t.Fatal("not archived with drop")
	}
	// An archived session has nothing to check.
	rec = httptest.NewRecorder()
	(&API{Service: r.svc}).CheckArchive(rec, req)
	if rec.Code != http.StatusConflict {
		t.Errorf("check of an archived session: %d", rec.Code)
	}
	// A clean session is archived without drop.
	w = create(t, r, `{"projectId":"p1","repoIds":["r2"],"provider":"claude","model":"m","mode":"auto"}`)
	_ = json.Unmarshal(w.Body.Bytes(), &s)
	if code, e := archiveHTTP(t, r, s.Summary.ID, false); code != http.StatusNoContent {
		t.Fatalf("clean archive: %d %+v", code, e)
	}
	if code, _ := archiveHTTP(t, r, "nope", false); code != http.StatusNotFound {
		t.Errorf("unknown session: %d", code)
	}
}

// archiveStarted archives a started session as Flow itself does.
func archiveStarted(t *testing.T, r *rig, id string) {
	t.Helper()
	defer r.svc.Lock(id)()
	if err := r.svc.archiveLocked(t.Context(), id, nil, true); err != nil {
		t.Fatal(err)
	}
}

// Archiving a standard session takes the sessions it started with worktrees of their own along: stopped first, then
// archived and removed.
func TestArchive_startedGoAlong(t *testing.T) {
	for name, archive := range map[string]func(*Service, context.Context, string) error{
		"drop": (*Service).Archive, "unless loss": (*Service).ArchiveUnlessLoss} {
		r, main := leadRig(t, "m")
		a, b := worker(t, r, "a", main), worker(t, r, "b", main)
		if a.WorksIn != nil || b.WorksIn != nil {
			t.Fatal("the started sessions have no worktrees of their own")
		}
		other := worker(t, r, "c", row(t, r, newSession(t, r)))
		var stops []string
		r.svc.Sandboxes = &fakeSandboxesAPI{api: stopLog{API: r.sb.api, stops: &stops}}
		if err := archive(r.svc, t.Context(), main.ID); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		removed := slices.DeleteFunc(slices.Clone(stops), func(s string) bool { return s[0] != '-' })
		if want := []string{"-" + main.ID, "-" + a.ID, "-" + b.ID}; !slices.Equal(stops[:2], []string{a.ID, b.ID}) ||
			!slices.Equal(removed, want) {
			t.Errorf("%s: stops %v", name, stops)
		}
		for _, id := range []string{main.ID, a.ID, b.ID} {
			if se := row(t, r, id); se.ArchivedAt == nil || se.CleanupPending {
				t.Errorf("%s: %+v", name, se)
			}
		}
		if row(t, r, other.ID).ArchivedAt != nil {
			t.Errorf("%s: another session's went along", name)
		}
	}
}

// Work only in a started session refuses the main session's archive without drop, with the sum of all of them; nothing
// is archived. CheckArchive answers the same.
func TestArchive_startedWorkWouldBeLost(t *testing.T) {
	r, main := leadRig(t, "m")
	ctx := t.Context()
	a, b := worker(t, r, "a", main), worker(t, r, "b", main)
	r.sb.api.SetArchiveLoss(a.ID, flowdproto.ArchiveLoss{Stray: 1, Repos: []flowdproto.RepoLoss{
		{Repo: "o/x", ChangedFiles: 2, UnpushedCommits: 1}}})
	lost := func(want apitypes.ArchiveCheck) {
		t.Helper()
		got, err := r.svc.CheckArchive(ctx, main.ID)
		if err != nil || fmt.Sprint(got) != fmt.Sprint(want) {
			t.Errorf("check %+v, %v, want %+v", got, err, want)
		}
		var ae *apitypes.Error
		if err := r.svc.ArchiveUnlessLoss(ctx, main.ID); !errors.As(err, &ae) ||
			ae.Code != apitypes.ErrorCodeWorkWouldBeLost || ae.ArchiveCheck == nil ||
			fmt.Sprint(*ae.ArchiveCheck) != fmt.Sprint(want) {
			t.Errorf("archive: %v", err)
		}
		for _, id := range []string{main.ID, a.ID, b.ID} {
			if row(t, r, id).ArchivedAt != nil || hostUnit(t, r, id) != flowdproto.UnitInactive {
				t.Errorf("%s archived or running", id)
			}
		}
	}
	lost(apitypes.ArchiveCheck{Reachable: true, StrayFiles: 1,
		Repos: []apitypes.RepoLoss{{Repo: "o/x", ChangedFiles: 2, UnpushedCommits: 1}}})
	r.sb.api.SetArchiveLoss(main.ID, flowdproto.ArchiveLoss{Stray: 4, Repos: []flowdproto.RepoLoss{
		{Repo: "o/x", ChangedFiles: 1, UnpushedCommits: 5}}})
	r.sb.api.SetArchiveLoss(b.ID, flowdproto.ArchiveLoss{Repos: []flowdproto.RepoLoss{{Repo: "o/y", ChangedFiles: 7}}})
	lost(apitypes.ArchiveCheck{Reachable: true, StrayFiles: 5, Repos: []apitypes.RepoLoss{
		{Repo: "o/x", ChangedFiles: 3, UnpushedCommits: 6}, {Repo: "o/y", ChangedFiles: 7}}})
}

// checkFailsFor is a flowd whose archive check fails for one session.
type checkFailsFor struct {
	flowdproto.API
	id string
}

func (f checkFailsFor) ArchiveCheck(ctx context.Context, id string) (flowdproto.ArchiveLoss, error) {
	if id == f.id {
		return flowdproto.ArchiveLoss{}, flowdproto.ErrUnavailable
	}
	return f.API.ArchiveCheck(ctx, id)
}

// A started session whose check fails fails the main session's check and archive without drop.
func TestArchive_startedCheckFails(t *testing.T) {
	r, main := leadRig(t, "m")
	c := worker(t, r, "c", main)
	r.svc.Sandboxes = &fakeSandboxesAPI{api: checkFailsFor{API: r.sb.api, id: c.ID}}
	_, err := r.svc.CheckArchive(t.Context(), main.ID)
	failsWith(t, "check", err, apitypes.ErrorCodeSandboxUnavailable)
	failsWith(t, "archive", r.svc.ArchiveUnlessLoss(t.Context(), main.ID), apitypes.ErrorCodeSandboxUnavailable)
	if row(t, r, main.ID).ArchivedAt != nil || row(t, r, c.ID).ArchivedAt != nil {
		t.Error("archived")
	}
}

// A session working in the main session's worktrees is not checked beside it: its work is there.
func TestCheckArchive_workerNotCountedTwice(t *testing.T) {
	r, lead := leadRig(t, apitypes.OrchestratedOpencode)
	c := worker(t, r, "c", lead)
	for _, id := range []string{lead.ID, c.ID} {
		r.sb.api.SetArchiveLoss(id, flowdproto.ArchiveLoss{Stray: 1, Repos: []flowdproto.RepoLoss{
			{Repo: "o/x", ChangedFiles: 2}}})
	}
	want := apitypes.ArchiveCheck{Reachable: true, StrayFiles: 1, Repos: []apitypes.RepoLoss{{Repo: "o/x", ChangedFiles: 2}}}
	if got, err := r.svc.CheckArchive(t.Context(), lead.ID); err != nil || fmt.Sprint(got) != fmt.Sprint(want) {
		t.Errorf("check %+v, %v", got, err)
	}
}

// The owner does not archive a started session, in its own worktrees or not: conflict before any lock, nothing stopped.
// One archived already is what any other is.
func TestArchive_childRefused(t *testing.T) {
	for _, model := range []string{"m", apitypes.OrchestratedOpencode} {
		r, main := leadRig(t, model)
		c := worker(t, r, "c", main)
		ctx := t.Context()
		var stops []string
		r.svc.Sandboxes = &fakeSandboxesAPI{api: stopLog{API: r.sb.api, stops: &stops}}
		unlock := []func(){r.svc.Lock("children-" + main.ID), r.svc.Lock("children-" + c.ID), r.svc.Lock(c.ID)}
		failsWith(t, "archive", r.svc.Archive(ctx, c.ID), apitypes.ErrorCodeConflict)
		failsWith(t, "archive unless loss", r.svc.ArchiveUnlessLoss(ctx, c.ID), apitypes.ErrorCodeConflict)
		_, err := r.svc.CheckArchive(ctx, c.ID)
		failsWith(t, "check", err, apitypes.ErrorCodeConflict)
		for _, f := range unlock {
			f()
		}
		if len(stops) != 0 || row(t, r, c.ID).ArchivedAt != nil || hostUnit(t, r, c.ID) != flowdproto.UnitActive {
			t.Errorf("%s: stops %v, row %+v", model, stops, row(t, r, c.ID))
		}
		archiveStarted(t, r, c.ID)
		if err := r.svc.Archive(ctx, c.ID); err != nil {
			t.Errorf("archived again: %v", err)
		}
		_, err = r.svc.CheckArchive(ctx, c.ID)
		failsWith(t, "check of an archived one", err, apitypes.ErrorCodeSessionArchived)
	}
}

// A child whose parent is archived is the owner's to archive, checked as a main session. The parent's row gone, it has
// no parent.
func TestArchive_orphan(t *testing.T) {
	r, main := leadRig(t, "m")
	ctx := t.Context()
	a, b, c := worker(t, r, "a", main), worker(t, r, "b", main), worker(t, r, "c", main)
	if err := r.svc.Store.Archive(ctx, main.ID, false); err != nil {
		t.Fatal(err)
	}
	r.sb.api.SetArchiveLoss(a.ID, flowdproto.ArchiveLoss{Stray: 2})
	if check, err := r.svc.CheckArchive(ctx, a.ID); err != nil || check.StrayFiles != 2 {
		t.Errorf("check %+v, %v", check, err)
	}
	failsWith(t, "with work", r.svc.ArchiveUnlessLoss(ctx, a.ID), apitypes.ErrorCodeWorkWouldBeLost)
	if err := r.svc.Archive(ctx, a.ID); err != nil {
		t.Error(err)
	}
	if err := r.svc.ArchiveUnlessLoss(ctx, b.ID); err != nil {
		t.Error(err)
	}
	if err := r.svc.Store.Delete(ctx, main.ID); err != nil {
		t.Fatal(err)
	}
	if err := r.svc.Archive(ctx, c.ID); err != nil {
		t.Error(err)
	}
	for _, se := range []Session{a, b, c} {
		if row(t, r, se.ID).ArchivedAt == nil {
			t.Errorf("%s not archived", se.Title)
		}
	}
}

// A refused archive, and a failed one, leaves the hosts stopped: the turn its stop cut off in a started session is not
// reported, neither during the archive nor when its end is mirrored after it. Another session's report goes out in the
// same passes, and the next turn of the started one is reported again.
func TestArchive_refusedReportsNoCutOffTurn(t *testing.T) {
	for _, name := range []string{"refused", "failed"} {
		t.Run(name, func(t *testing.T) {
			r, main := leadRig(t, "m")
			beside := row(t, r, newSession(t, r))
			c, other := worker(t, r, "c1", main), worker(t, r, "c2", beside)
			ctx := t.Context()
			pass := func() { r.svc.reportPass(ctx, map[string]reportBackoff{}) }
			move(t, r, c.ID, "working", 100, "x")
			var api flowdproto.API = hookedStop{API: endedLog{API: r.sb.api, id: c.ID, seq: 102}, id: c.ID,
				first: func() {
					move(t, r, c.ID, "failed", 101, "cut off")
					move(t, r, other.ID, "failed", 101, "x")
					pass()
				}}
			want := apitypes.ErrorCodeWorkWouldBeLost
			if name == "failed" {
				api, want = checkFailsFor{API: api, id: main.ID}, apitypes.ErrorCodeSandboxUnavailable
			} else {
				r.sb.api.SetArchiveLoss(c.ID, flowdproto.ArchiveLoss{Stray: 1})
			}
			r.svc.Sandboxes = &fakeSandboxesAPI{api: api}
			failsWith(t, "archive", r.svc.ArchiveUnlessLoss(ctx, main.ID), want)
			if n := len(reportsIn(t, r, beside.ID)); n != 1 {
				t.Errorf("the other session's reports during the archive: %d", n)
			}
			noHolds(t, r)
			move(t, r, c.ID, "question", 102, "late")
			move(t, r, other.ID, "question", 102, "which?")
			pass()
			if n := len(reportsIn(t, r, beside.ID)); n != 2 {
				t.Errorf("the other session's reports after the archive: %d", n)
			}
			if got := reportsIn(t, r, main.ID); len(got) != 0 {
				t.Errorf("reports %+v", got)
			}
			for _, id := range []string{main.ID, c.ID} {
				if u := hostUnit(t, r, id); u != flowdproto.UnitInactive {
					t.Errorf("%s: host %s", id, u)
				}
			}
			move(t, r, c.ID, "failed", 103, "next")
			pass()
			if got := reportsIn(t, r, main.ID); len(got) != 1 {
				t.Errorf("reports of the next turn %+v", got)
			}
		})
	}
}

// Only the cut-off turn's report is swallowed by a refused archive: one that stood before it goes out, and so does that
// of a turn that ended by itself right before the stop, mirrored only later.
func TestArchive_refusedKeepsStandingReports(t *testing.T) {
	ended := func(o event.TurnOutcome) []event.Event {
		return []event.Event{turnEnded(t, 101, o), status(t, 102, event.SessionStatusDone),
			ev(t, 0, 0, event.KindStreamCaughtUp, event.StreamCaughtUp{})}
	}
	for name, tc := range map[string]struct {
		status string
		log    []event.Event
		told   bool
	}{
		"stood before":       {status: "failed"},
		"ended by itself":    {status: "working", log: ended(event.TurnOutcomeCompleted)},
		"interrupted":        {status: "working", log: ended(event.TurnOutcomeInterrupted), told: true},
		"killed without end": {status: "working", told: true},
	} {
		t.Run(name, func(t *testing.T) {
			r, main := leadRig(t, "m")
			c := worker(t, r, "c1", main)
			move(t, r, c.ID, tc.status, 100, "x")
			api := endedLog{API: r.sb.api, id: c.ID, seq: 100}
			if tc.log != nil {
				api = endedLog{API: scripted{API: r.sb.api, evs: tc.log}, id: c.ID, seq: 102}
			}
			r.svc.Sandboxes = &fakeSandboxesAPI{api: api}
			r.sb.api.SetArchiveLoss(c.ID, flowdproto.ArchiveLoss{Stray: 1})
			failsWith(t, "archive", r.svc.ArchiveUnlessLoss(t.Context(), main.ID), apitypes.ErrorCodeWorkWouldBeLost)
			if _, reported := seqs(t, r, c.ID); (reported >= 100) != tc.told {
				t.Errorf("reported up to %d", reported)
			}
			if tc.status == "failed" {
				r.svc.reportPass(t.Context(), map[string]reportBackoff{})
				if got := reportsIn(t, r, main.ID); len(got) != 1 {
					t.Errorf("reports %+v", got)
				}
			}
			noHolds(t, r)
		})
	}
}

// A stopped sandbox cannot be checked and is never started for it: without drop the archive is refused as
// unreachable, with drop it is archived with its cleanup pending.
func TestArchive_stoppedSandboxNeedsDrop(t *testing.T) {
	r := newRig(t)
	ctx := t.Context()
	w := create(t, r, `{"projectId":"p1","repoIds":["r1"],"provider":"claude","model":"m","mode":"auto"}`)
	var s apitypes.Session
	_ = json.Unmarshal(w.Body.Bytes(), &s)
	id := s.Summary.ID
	r.sb.warmErr = sandboxes.ErrNotWarm
	ensures := r.sb.ensures.Load()
	code, e := archiveHTTP(t, r, id, false)
	if code != http.StatusConflict || e.Code != apitypes.ErrorCodeWorkWouldBeLost || e.ArchiveCheck == nil ||
		e.ArchiveCheck.Reachable {
		t.Fatalf("archive in a stopped sandbox: %d %+v", code, e)
	}
	check, err := r.svc.CheckArchive(ctx, id)
	if err != nil || check.Reachable || len(check.Repos) != 0 {
		t.Errorf("check in a stopped sandbox: %+v %v", check, err)
	}
	if code, _ := archiveHTTP(t, r, id, true); code != http.StatusNoContent {
		t.Fatalf("archive with drop: %d", code)
	}
	if n := r.sb.ensures.Load(); n != ensures {
		t.Errorf("the sandbox was started (%d ensures)", n-ensures)
	}
	if se, _ := r.svc.Store.Get(ctx, id); se.ArchivedAt == nil || !se.CleanupPending {
		t.Errorf("row %+v", se)
	}
}

// checkFails is a flowd whose archive check fails.
type checkFails struct{ flowdproto.API }

func (checkFails) ArchiveCheck(context.Context, string) (flowdproto.ArchiveLoss, error) {
	return flowdproto.ArchiveLoss{}, flowdproto.ErrUnavailable
}

// A check that fails while the sandbox runs is a sandbox failure, never "stopped, nothing checked": the owner gets
// the error, the session is not archived.
func TestArchive_checkFailsWhileWarm(t *testing.T) {
	r := newRig(t)
	ctx := t.Context()
	w := create(t, r, `{"projectId":"p1","repoIds":["r1"],"provider":"claude","model":"m","mode":"auto"}`)
	var s apitypes.Session
	_ = json.Unmarshal(w.Body.Bytes(), &s)
	id := s.Summary.ID
	r.svc.Sandboxes = &fakeSandboxesAPI{api: checkFails{r.sb.api}}
	code, e := archiveHTTP(t, r, id, false)
	if code != http.StatusServiceUnavailable || e.Code != apitypes.ErrorCodeSandboxUnavailable || e.ArchiveCheck != nil {
		t.Fatalf("archive with a failing check: %d %+v", code, e)
	}
	if se, _ := r.svc.Store.Get(ctx, id); se.ArchivedAt != nil {
		t.Fatal("archived although the check failed")
	}
	var ae *apitypes.Error
	if _, err := r.svc.CheckArchive(ctx, id); !errors.As(err, &ae) || ae.Code != apitypes.ErrorCodeSandboxUnavailable {
		t.Errorf("check failing while warm: %v", err)
	}
	// Not warm by the records while the instance may run: no proof it is stopped either.
	r.svc.Sandboxes = r.sb
	r.sb.warmErr = fmt.Errorf("%w (recorded failed)", sandboxes.ErrMayRun)
	if _, err := r.svc.CheckArchive(ctx, id); !errors.As(err, &ae) || ae.Code != apitypes.ErrorCodeSandboxUnavailable {
		t.Errorf("check while the sandbox may run: %v", err)
	}
}

// removeFails is a flowd whose StopSession with remove stops the host and then answers err.
type removeFails struct {
	flowdproto.API
	err error
}

func (f removeFails) StopSession(ctx context.Context, id string, remove bool) error {
	if err := f.API.StopSession(ctx, id, remove); err != nil || !remove {
		return err
	}
	return f.err
}

// A remove that stopped the host but left leftovers (and failed with nothing else) archives the session with its
// cleanup pending, for the next bring-up's Sweep; the archive is told on. Any other failure, alone or joined with
// it, leaves the session unarchived as before.
func TestArchive_cleanupIncomplete(t *testing.T) {
	newSession := func(t *testing.T, r *rig, repo string) string {
		t.Helper()
		w := create(t, r, `{"projectId":"p1","repoIds":["`+repo+`"],"provider":"claude","model":"m","mode":"auto"}`)
		var s apitypes.Session
		_ = json.Unmarshal(w.Body.Bytes(), &s)
		return s.Summary.ID
	}
	for _, drop := range []bool{true, false} {
		t.Run(fmt.Sprintf("drop=%v", drop), func(t *testing.T) {
			r := newRig(t)
			ctx := t.Context()
			var told []string
			r.svc.Archived = func(id string) { told = append(told, id) }

			id := newSession(t, r, "r1")
			r.sb.api.SetCleanupFails(id, true)
			if code, e := archiveHTTP(t, r, id, drop); code != http.StatusNoContent {
				t.Fatalf("archive with cleanup incomplete: %d %+v", code, e)
			}
			if se, _ := r.svc.Store.Get(ctx, id); se.ArchivedAt == nil || !se.CleanupPending {
				t.Fatalf("row %+v", se)
			}
			if st, _ := r.sb.api.Session(ctx, id); st.Unit != flowdproto.UnitInactive {
				t.Errorf("host %+v", st)
			}
			if len(told) != 1 || told[0] != id {
				t.Errorf("told %v", told)
			}
			// The next bring-up's sweep fails the same way: the row stays pending.
			r.svc.Sweep(ctx, r.sb.api)
			if se, _ := r.svc.Store.Get(ctx, id); !se.CleanupPending {
				t.Error("no longer pending after a failing sweep")
			}
			r.sb.api.SetCleanupFails(id, false)
			r.svc.Sweep(ctx, r.sb.api)
			if se, _ := r.svc.Store.Get(ctx, id); se.CleanupPending {
				t.Error("still pending after the sweep")
			}

			other := errors.New("flowd gone")
			for _, err := range []error{other, errors.Join(other, flowdproto.ErrCleanupIncomplete)} {
				id := newSession(t, r, "r2")
				r.svc.Sandboxes = &fakeSandboxesAPI{api: removeFails{API: r.sb.api, err: err}}
				if code, _ := archiveHTTP(t, r, id, drop); code != http.StatusServiceUnavailable {
					t.Errorf("archive failing with %v: %d", err, code)
				}
				if se, _ := r.svc.Store.Get(ctx, id); se.ArchivedAt != nil {
					t.Errorf("archived although the remove failed with %v", err)
				}
				r.svc.Sandboxes = r.sb
			}
			if len(told) != 1 {
				t.Errorf("told %v", told)
			}
		})
	}
	// A terminal that failed to close joined with an incomplete cleanup is no archive either.
	r := newRig(t)
	id := newSession(t, r, "r1")
	r.sb.api.SetCleanupFails(id, true)
	r.svc.CloseTerminals = func(context.Context, flowdproto.API, string) error { return errors.New("flowd gone") }
	if code, _ := archiveHTTP(t, r, id, true); code != http.StatusServiceUnavailable {
		t.Errorf("archive with a terminal failure: %d", code)
	}
	if se, _ := r.svc.Store.Get(t.Context(), id); se.ArchivedAt != nil {
		t.Error("archived although its terminal was not closed")
	}
}

// A cleanup that failed in a warm sandbox is retried every SweepEvery while it stays warm, never by starting a
// stopped one, and not before SweepEvery passed.
func TestSweepPending_whileWarm(t *testing.T) {
	r := newRig(t)
	ctx := t.Context()
	now := time.Now()
	r.svc.Now = func() time.Time { return now }
	w := create(t, r, `{"projectId":"p1","repoIds":["r1"],"provider":"claude","model":"m","mode":"auto"}`)
	var s apitypes.Session
	_ = json.Unmarshal(w.Body.Bytes(), &s)
	id := s.Summary.ID
	r.sb.api.SetCleanupFails(id, true)
	if err := r.svc.Archive(ctx, id); err != nil {
		t.Fatal(err)
	}
	r.sb.api.SetCleanupFails(id, false)
	pending := func() bool {
		se, _ := r.svc.Store.Get(ctx, id)
		return se.CleanupPending
	}
	r.svc.sweepPending(ctx) // starts the clock
	now = now.Add(SweepEvery - time.Second)
	r.svc.sweepPending(ctx)
	if !pending() {
		t.Fatal("swept before SweepEvery")
	}
	// Stopped meanwhile: nothing is started for it.
	r.sb.warmErr = sandboxes.ErrNotWarm
	ensures := r.sb.ensures.Load()
	now = now.Add(time.Second)
	r.svc.sweepPending(ctx)
	if !pending() || r.sb.ensures.Load() != ensures {
		t.Fatalf("swept a stopped sandbox: pending %v, %d ensures", pending(), r.sb.ensures.Load()-ensures)
	}
	r.sb.warmErr = nil
	now = now.Add(SweepEvery)
	r.svc.sweepPending(ctx)
	if pending() {
		t.Error("still pending after a warm sweep")
	}
}
