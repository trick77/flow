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
	w := create(t, r, `{"projectId":"p1","repoIds":["r1"],"provider":"claude","model":"m","mode":"ask"}`)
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
	w = create(t, r, `{"projectId":"p1","repoIds":["r2"],"provider":"claude","model":"m","mode":"ask"}`)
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
	if w := create(t, r, `{"projectId":"p1","repoIds":["r1"],"provider":"claude","model":"m","mode":"ask"}`); w.Code != 201 {
		t.Fatalf("create: %d %s", w.Code, w.Body)
	}
	if len(told) != 0 {
		t.Fatalf("a created session told Archived: %v", told)
	}
	f := &failingEnsure{failingCommand: failingCommand{Fake: r.sb.api}}
	r.svc.Sandboxes = &fakeSandboxesAPI{api: f}
	if w := create(t, r, `{"projectId":"p1","repoIds":["r2"],"provider":"claude","model":"m","mode":"ask"}`); w.Code != 503 {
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
	w := create(t, r, `{"projectId":"p1","repoIds":["r1"],"provider":"claude","model":"m","mode":"ask"}`)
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
	w := create(t, r, `{"projectId":"p1","repoIds":["r1"],"provider":"claude","model":"m","mode":"ask"}`)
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
	w := create(t, r, `{"projectId":"p1","repoIds":["r1"],"provider":"claude","model":"m","mode":"ask"}`)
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
	w := create(t, r, `{"projectId":"p1","repoIds":["r1"],"provider":"claude","model":"m","mode":"ask"}`)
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
	w := create(t, r, `{"projectId":"p1","repoIds":["r1"],"provider":"claude","model":"m","mode":"ask"}`)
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
	w = create(t, r, `{"projectId":"p1","repoIds":["r2"],"provider":"claude","model":"m","mode":"ask"}`)
	_ = json.Unmarshal(w.Body.Bytes(), &s)
	if code, e := archiveHTTP(t, r, s.Summary.ID, false); code != http.StatusNoContent {
		t.Fatalf("clean archive: %d %+v", code, e)
	}
	if code, _ := archiveHTTP(t, r, "nope", false); code != http.StatusNotFound {
		t.Errorf("unknown session: %d", code)
	}
}

// A stopped sandbox cannot be checked and is never started for it: without drop the archive is refused as
// unreachable, with drop it is archived with its cleanup pending.
func TestArchive_stoppedSandboxNeedsDrop(t *testing.T) {
	r := newRig(t)
	ctx := t.Context()
	w := create(t, r, `{"projectId":"p1","repoIds":["r1"],"provider":"claude","model":"m","mode":"ask"}`)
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
	w := create(t, r, `{"projectId":"p1","repoIds":["r1"],"provider":"claude","model":"m","mode":"ask"}`)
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
		w := create(t, r, `{"projectId":"p1","repoIds":["`+repo+`"],"provider":"claude","model":"m","mode":"ask"}`)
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
	w := create(t, r, `{"projectId":"p1","repoIds":["r1"],"provider":"claude","model":"m","mode":"ask"}`)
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
