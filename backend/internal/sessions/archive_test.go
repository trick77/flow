package sessions

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"iter"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/trick77/flow/internal/apitypes"
	"github.com/trick77/flow/internal/event"
	"github.com/trick77/flow/internal/flowdproto"
	"github.com/trick77/flow/internal/flowdproto/flowdfake"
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
	search := &fakeSearch{}
	r.svc.Search = search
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
	// The archive closed the recap pass itself: no pass comes that would kick the search.
	if n := search.kicked(); n != 1 {
		t.Errorf("search kicked %d times", n)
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
	// Unconfirmed it is refused: nothing could be checked.
	if err := r.svc.ArchiveUnlessLoss(ctx, id); !errors.As(err, &ae) ||
		ae.Code != apitypes.ErrorCodeWorkWouldBeLost || ae.ArchiveCheck == nil || ae.ArchiveCheck.Reachable {
		t.Errorf("unconfirmed archive on a stopped sandbox: %v", err)
	}
	if se, _ := r.svc.Store.Get(ctx, id); se.ArchivedAt != nil {
		t.Fatal("archived unconfirmed on a stopped sandbox")
	}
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

// cancelAtStop ends the caller's ctx at a stop of session id, at the remove or at the plain one before it, as a browser
// that reloads does, and answers as a call cut off when its own ctx ended with it.
type cancelAtStop struct {
	flowdproto.API
	id     string
	remove bool
	cancel context.CancelFunc
}

func (c cancelAtStop) StopSession(ctx context.Context, id string, remove bool) error {
	if id == c.id && remove == c.remove {
		c.cancel()
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	return c.API.StopSession(ctx, id, remove)
}

// A caller that goes away while the worktrees are removed does not stop the archive: every session of the group and
// those they started are archived, logs closed, previews told.
func TestArchive_callerGoneMidRemoval(t *testing.T) {
	for _, drop := range []bool{false, true} {
		t.Run(fmt.Sprint("drop ", drop), func(t *testing.T) {
			r, lead := leadRig(t, apitypes.OrchestratedOpencode)
			c := worker(t, r, "c1", lead)
			alone := newSession(t, r)
			var told []string
			r.svc.Archived = func(id string) { told = append(told, id) }
			for _, id := range []string{lead.ID, alone} {
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				r.svc.Sandboxes = &fakeSandboxesAPI{api: cancelAtStop{API: r.sb.api, id: id, remove: true, cancel: cancel}}
				if err := r.svc.archive(ctx, id, drop, nil); err != nil {
					t.Fatalf("archive of %s: %v", id, err)
				}
				if ctx.Err() == nil {
					t.Fatal("the caller never went away")
				}
			}
			for _, id := range []string{lead.ID, c.ID, *lead.SpecID, alone} {
				if se := row(t, r, id); se.ArchivedAt == nil || !se.RecapClosed || !slices.Contains(told, id) {
					t.Errorf("%s: archived %v, recap closed %v, told %v", id, se.ArchivedAt != nil, se.RecapClosed, told)
				}
			}
		})
	}
}

// A caller that goes away before that, while the session is only stopped, ends the archive with nothing removed.
func TestArchive_callerGoneBeforeRemoval(t *testing.T) {
	for _, drop := range []bool{false, true} {
		r, lead := leadRig(t, apitypes.OrchestratedOpencode)
		c := worker(t, r, "c1", lead)
		// Alone, without its spec: the single member's path.
		if err := r.svc.Store.Archive(t.Context(), *lead.SpecID, false); err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		r.svc.Sandboxes = &fakeSandboxesAPI{api: cancelAtStop{API: r.sb.api, id: c.ID, cancel: cancel}}
		if err := r.svc.archive(ctx, lead.ID, drop, nil); err == nil || ctx.Err() == nil {
			t.Errorf("drop %v: archived for a caller that went away: %v", drop, err)
		}
		st, err := r.sb.api.Session(t.Context(), lead.ID)
		if err != nil || len(st.Worktrees) == 0 || row(t, r, lead.ID).ArchivedAt != nil || row(t, r, c.ID).ArchivedAt != nil {
			t.Errorf("drop %v: worktrees %v, %v", drop, st.Worktrees, err)
		}
	}
}

// lateEnd is a stream that lags: a turn.ended comes a second late.
type lateEnd struct{ flowdproto.API }

func (l lateEnd) Events(ctx context.Context, id string, after int64) iter.Seq2[event.Event, error] {
	return func(yield func(event.Event, error) bool) {
		for e, err := range l.API.Events(ctx, id, after) {
			if err == nil && e.Kind == event.KindTurnEnded {
				select {
				case <-time.After(time.Second):
				case <-ctx.Done():
					return
				}
			}
			if !yield(e, err) {
				return
			}
		}
	}
}

// keptKinds is a Meter that keeps the kinds it was handed.
type keptKinds struct {
	mu    sync.Mutex
	kinds []event.EventKind
}

func (k *keptKinds) Observe(_ context.Context, _ metering.Session, e event.Event) error {
	k.mu.Lock()
	defer k.mu.Unlock()
	k.kinds = append(k.kinds, e.Kind)
	return nil
}

func (*keptKinds) Forget(string) {}

// The end of a turn the archive cuts off reaches the meter, however late the follower's stream brings it: the log goes
// with the archive.
func TestArchive_metersTheCutOffTurn(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t)
		meter := &keptKinds{}
		r.svc.Meter = meter
		r.sb.api.Script = func(string) []event.EventDraft { return []event.EventDraft{flowdfake.Hold()} }
		r.svc.Sandboxes = &fakeSandboxesAPI{api: lateEnd{r.sb.api}}
		ctx, cancel := context.WithCancel(t.Context())
		defer r.svc.WaitFollowers()
		defer cancel()
		if err := r.svc.Start(ctx); err != nil {
			t.Fatal(err)
		}
		id := newSession(t, r)
		say(t, r, id, "go", event.MessageOriginUser)
		waitRow(t, r, id, func(se Session) bool { return se.TurnStartedAt != nil })
		if err := r.svc.Archive(t.Context(), id); err != nil {
			t.Fatal(err)
		}
		cancel()
		r.svc.WaitFollowers()
		if !slices.Contains(meter.kinds, event.KindTurnEnded) {
			t.Errorf("metered %v", meter.kinds)
		}
	})
}

// The session's idle clock goes with its follower at the archive, not left behind for every session there ever was.
func TestArchive_dropsTheIdleClock(t *testing.T) {
	r := newRig(t)
	if err := r.svc.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	id := newSession(t, r)
	r.svc.Touch(id)
	if err := r.svc.Archive(t.Context(), id); err != nil {
		t.Fatal(err)
	}
	eventually(t, "the idle clock dropped", func() bool {
		r.svc.mu.Lock()
		defer r.svc.mu.Unlock()
		_, follows := r.svc.follows[id]
		_, clock := r.svc.stopper().activeAt(id)
		return !follows && !clock
	})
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
	// A clean session is archived without drop.
	w = create(t, r, `{"projectId":"p1","repoIds":["r2"],"provider":"claude","model":"m","mode":"auto"}`)
	_ = json.Unmarshal(w.Body.Bytes(), &s)
	if code, e := archiveHTTP(t, r, s.Summary.ID, false); code != http.StatusNoContent {
		t.Fatalf("clean archive: %d %+v", code, e)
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
	r, main := leadRig(t, "m")
	a, b := worker(t, r, "a", main), worker(t, r, "b", main)
	if a.WorksIn != nil || b.WorksIn != nil {
		t.Fatal("the started sessions have no worktrees of their own")
	}
	other := worker(t, r, "c", row(t, r, newSession(t, r)))
	var stops []string
	r.svc.Sandboxes = &fakeSandboxesAPI{api: stopLog{API: r.sb.api, stops: &stops}}
	if err := r.svc.ArchiveUnlessLoss(t.Context(), main.ID); err != nil {
		t.Fatal(err)
	}
	removed := slices.DeleteFunc(slices.Clone(stops), func(s string) bool { return s[0] != '-' })
	spec := *main.SpecID // its spec session goes with it, last
	if want := []string{"-" + main.ID, "-" + a.ID, "-" + b.ID, "-" + spec}; !slices.Equal(stops[:2], []string{a.ID, b.ID}) ||
		!slices.Equal(removed, want) {
		t.Errorf("stops %v", stops)
	}
	for _, id := range []string{main.ID, a.ID, b.ID, spec} {
		if se := row(t, r, id); se.ArchivedAt == nil || se.CleanupPending {
			t.Errorf("%+v", se)
		}
	}
	if row(t, r, other.ID).ArchivedAt != nil {
		t.Error("another session's went along")
	}
}

// Archiving the spec session of an orchestrator fork takes the fork and the workers it started along: the fork's
// directory and the workers' go before the spec session's, and all rows are archived.
func TestArchive_orchestratorFork(t *testing.T) {
	r := newRig(t)
	spec := ranSpec(t, r)
	fork := buildFrom(t, r, spec, "orchestrated-opencode")
	a, b := worker(t, r, "a", fork), worker(t, r, "b", fork)
	var stops []string
	r.svc.Sandboxes = &fakeSandboxesAPI{api: stopLog{API: r.sb.api, stops: &stops}}
	if err := r.svc.ArchiveUnlessLoss(t.Context(), spec); err != nil {
		t.Fatal(err)
	}
	removed := slices.DeleteFunc(slices.Clone(stops), func(s string) bool { return s[0] != '-' })
	if want := []string{"-" + fork.ID, "-" + a.ID, "-" + b.ID, "-" + spec}; !slices.Equal(removed, want) {
		t.Errorf("removed %v, want %v", removed, want)
	}
	if len(removed) == 0 || removed[len(removed)-1] != "-"+spec {
		t.Errorf("spec session not removed last: %v", removed)
	}
	for _, id := range []string{spec, fork.ID, a.ID, b.ID} {
		if se := row(t, r, id); se.ArchivedAt == nil || se.CleanupPending {
			t.Errorf("%+v", se)
		}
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

// Work only in a started session refuses the main session's archive without drop, with the sum of all of them; nothing
// is archived. CheckArchive answers the same.
func TestArchive_startedWorkWouldBeLost(t *testing.T) {
	r, main := leadRig(t, "m")
	ctx := t.Context()
	a, b := worker(t, r, "a", main), worker(t, r, "b", main)
	r.sb.api.SetArchiveLoss(a.ID, flowdproto.ArchiveLoss{Stray: 1, Repos: []flowdproto.RepoLoss{
		{Repo: "o/x", ChangedFiles: 2, UnpushedCommits: 1}}})
	r.sb.api.SetArchiveLoss(main.ID, flowdproto.ArchiveLoss{Stray: 4, Repos: []flowdproto.RepoLoss{
		{Repo: "o/x", ChangedFiles: 1, UnpushedCommits: 5}}})
	r.sb.api.SetArchiveLoss(b.ID, flowdproto.ArchiveLoss{Repos: []flowdproto.RepoLoss{{Repo: "o/y", ChangedFiles: 7}}})
	want := apitypes.ArchiveCheck{Reachable: true, StrayFiles: 5, Repos: []apitypes.RepoLoss{
		{Repo: "o/x", ChangedFiles: 3, UnpushedCommits: 6}, {Repo: "o/y", ChangedFiles: 7}}}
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

// checkFails is a flowd whose archive check fails.
type checkFails struct{ flowdproto.API }

func (checkFails) ArchiveCheck(context.Context, string) (flowdproto.ArchiveLoss, error) {
	return flowdproto.ArchiveLoss{}, flowdproto.ErrUnavailable
}

// A check that fails while the sandbox runs (or may run) is a sandbox failure, never "stopped, nothing checked": the
// owner gets the error, the session is not archived.
func TestArchive_checkFailsWhileWarm(t *testing.T) {
	r := newRig(t)
	ctx := t.Context()
	id := newArchiveSession(t, r, "r1")
	r.svc.Sandboxes = &fakeSandboxesAPI{api: checkFails{r.sb.api}}
	code, e := archiveHTTP(t, r, id, false)
	if code != http.StatusServiceUnavailable || e.Code != apitypes.ErrorCodeSandboxUnavailable || e.ArchiveCheck != nil {
		t.Fatalf("archive with a failing check: %d %+v", code, e)
	}
	if se, _ := r.svc.Store.Get(ctx, id); se.ArchivedAt != nil {
		t.Fatal("archived although the check failed")
	}
	// Not warm by the records while the instance may run: no proof it is stopped either.
	r.svc.Sandboxes = r.sb
	r.sb.warmErr = fmt.Errorf("%w (recorded failed)", sandboxes.ErrMayRun)
	var ae *apitypes.Error
	if _, err := r.svc.CheckArchive(ctx, id); !errors.As(err, &ae) || ae.Code != apitypes.ErrorCodeSandboxUnavailable {
		t.Errorf("check while the sandbox may run: %v", err)
	}
}

// newArchiveSession creates a running session on repo and answers its id.
func newArchiveSession(t *testing.T, r *rig, repo string) string {
	t.Helper()
	w := create(t, r, `{"projectId":"p1","repoIds":["`+repo+`"],"provider":"claude","model":"m","mode":"auto"}`)
	var s apitypes.Session
	_ = json.Unmarshal(w.Body.Bytes(), &s)
	return s.Summary.ID
}

// A remove that stopped the host but left leftovers (and failed with nothing else) archives the session with its
// cleanup pending, for the next bring-up's Sweep; the archive is told on. Any other failure, alone or joined with
// it, leaves the session unarchived as before.
func TestArchive_cleanupIncomplete(t *testing.T) {
	r := newRig(t)
	ctx := t.Context()
	var told []string
	r.svc.Archived = func(id string) { told = append(told, id) }

	id := newArchiveSession(t, r, "r1")
	r.sb.api.SetCleanupFails(id, true)
	if code, e := archiveHTTP(t, r, id, true); code != http.StatusNoContent {
		t.Fatalf("archive with cleanup incomplete: %d %+v", code, e)
	}
	if se, _ := r.svc.Store.Get(ctx, id); se.ArchivedAt == nil || !se.CleanupPending {
		t.Fatalf("row %+v", se)
	}
	if st, _ := r.sb.api.Session(ctx, id); st.Unit != flowdproto.UnitInactive {
		t.Errorf("host %+v", st)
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
		id := newArchiveSession(t, r, "r2")
		r.svc.Sandboxes = &fakeSandboxesAPI{api: removeFails{API: r.sb.api, err: err}}
		if code, _ := archiveHTTP(t, r, id, true); code != http.StatusServiceUnavailable {
			t.Errorf("archive failing with %v: %d", err, code)
		}
		if se, _ := r.svc.Store.Get(ctx, id); se.ArchivedAt != nil {
			t.Errorf("archived although the remove failed with %v", err)
		}
		r.svc.Sandboxes = r.sb
	}
	if len(told) != 1 || told[0] != id {
		t.Errorf("told %v", told)
	}
}
