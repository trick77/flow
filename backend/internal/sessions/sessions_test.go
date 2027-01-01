package sessions

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/trick77/ship/kit/waittest"

	"github.com/trick77/flow/internal/apitypes"
	"github.com/trick77/flow/internal/apphub"
	"github.com/trick77/flow/internal/event"
	"github.com/trick77/flow/internal/flowdproto"
	"github.com/trick77/flow/internal/flowdproto/flowdfake"
	"github.com/trick77/flow/internal/layout"
	"github.com/trick77/flow/internal/projects"
	"github.com/trick77/flow/internal/sandboxes"
	"github.com/trick77/flow/internal/store"
	"github.com/trick77/flow/internal/store/storetest"
)

// mirror is one mirrorPass with notes of its own, as a fresh follower's.
func (s *Service) mirror(ctx context.Context, api flowdproto.API, se Session, unknown map[string]bool,
	tools map[string]toolInfo) {
	s.mirrorPass(ctx, api, se, unknown, tools, &noteState{})
}

type fakeSandboxes struct {
	api *flowdfake.Fake
	err error
	// warmErr, when set, is Warm's answer instead of err (a stopped sandbox: sandboxes.ErrNotWarm).
	warmErr error
	forgets int
	ensures atomic.Int32
	warms   atomic.Int32
	// ensuring, when set, is told on every Ensure, which then waits for proceed (a bring-up in progress).
	ensuring chan struct{}
	proceed  chan struct{}
}

func (f *fakeSandboxes) Ensure(context.Context) (flowdproto.API, error) {
	f.ensures.Add(1)
	if f.ensuring != nil {
		f.ensuring <- struct{}{}
		<-f.proceed
	}
	return f.api, f.err
}

func (f *fakeSandboxes) Warm(context.Context) (flowdproto.API, error) {
	f.warms.Add(1)
	if f.warmErr != nil {
		return nil, f.warmErr
	}
	return f.api, f.err
}
func (f *fakeSandboxes) Forget() { f.forgets++ }

type rig struct {
	svc *Service
	sb  *fakeSandboxes
	hub *apphub.Hub[apitypes.AppEvent]
}

func newRig(t *testing.T) *rig {
	t.Helper()
	db := storetest.Open(t)
	ps := projects.SQL{DB: db}
	if err := ps.Create(t.Context(), projects.Project{ID: "p1", Name: "demo", Dir: "demo-p1"}, []projects.Repo{
		{ID: "r1", FullName: "trick77/toolkit", DefaultBranch: "master"},
		{ID: "r2", FullName: "trick77/ship", DefaultBranch: "main"}}); err != nil {
		t.Fatal(err)
	}
	hub := apphub.New[apitypes.AppEvent](apphub.Options{})
	t.Cleanup(hub.Close)
	sb := &fakeSandboxes{api: flowdfake.New()}
	return &rig{svc: &Service{Store: SQL{DB: db}, Projects: ps, Sandboxes: sb, Hub: hub, Log: slog.New(slog.DiscardHandler),
		Retry: 10 * time.Millisecond}, sb: sb, hub: hub}
}

// newBubbleRig is newRig for a test in a synctest bubble that runs followers: its database has one connection. Two that
// meet make SQLite sleep and try again, in a bubble on the fake clock, which stands still while any goroutine waits for
// a mutex: a caller asleep under one the followers want never wakes, and the test hangs to its timeout, about once in
// several thousand runs. One connection meets nobody, its callers queue in the pool. Not for storetest.Open: code that
// reads through the pool inside a transaction (signals' Ingest) needs the second.
func newBubbleRig(t *testing.T) *rig {
	t.Helper()
	r := newRig(t)
	r.svc.Store.(SQL).DB.SetMaxOpenConns(1)
	return r
}

func create(t *testing.T, r *rig, body string) *httptest.ResponseRecorder {
	t.Helper()
	w := httptest.NewRecorder()
	req := httptest.NewRequest("POST", "/api/sessions", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	(&API{Service: r.svc}).CreateSession(w, req)
	return w
}

func TestCreateFollowAndList(t *testing.T) {
	r := newRig(t)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	if err := r.svc.Start(ctx); err != nil {
		t.Fatal(err)
	}
	updates, unsub, _ := r.hub.Subscribe("")
	defer unsub()
	w := create(t, r, `{"projectId":"p1","repoIds":["r1","r2"],"provider":"claude","model":"m","mode":"auto",
		"message":{"clientId":"c1","text":"Persist the sidebar width\nper user"}}`)
	if w.Code != http.StatusCreated {
		t.Fatalf("create: %d %s", w.Code, w.Body)
	}
	var s apitypes.Session
	_ = json.Unmarshal(w.Body.Bytes(), &s)
	if s.Summary.Title != "Persist the sidebar width" || s.Summary.Branch != "flow/persist-the-sidebar-width" ||
		s.Dir != layout.SessionDir("demo-p1", "persist-the-sidebar-width") || len(s.Worktrees) != 2 ||
		s.Worktrees[0].Path != layout.Worktree("demo-p1", "persist-the-sidebar-width", "toolkit") ||
		s.Worktrees[1].BaseRef != "origin/main" || s.Summary.ClaudeAuth != "subscription_token" {
		t.Fatalf("session %+v", s)
	}
	// The follower mirrors the host's status and announces it.
	deadline := time.After(waittest.HangGuard)
	for {
		select {
		case e := <-updates:
			if e.Session != nil && e.Session.Status == apitypes.SessionStatusDone {
				goto done
			}
		case <-deadline:
			t.Fatal("no session.updated with status done")
		}
	}
done:
	se, _ := r.svc.Store.Get(t.Context(), s.Summary.ID)
	if se.LastSeq == 0 || se.Status != "done" || !se.Unseen || se.ProviderSessionID != s.Summary.ID {
		t.Errorf("row %+v", se)
	}
	// A second session with the same title gets its own directory.
	w = create(t, r, `{"projectId":"p1","repoIds":["r1"],"provider":"opencode","model":"m","mode":"auto","title":"Persist the sidebar width"}`)
	s = apitypes.Session{}
	_ = json.Unmarshal(w.Body.Bytes(), &s)
	if s.Summary.Branch != "flow/persist-the-sidebar-width-2" || s.Summary.ClaudeAuth != "" {
		t.Errorf("second session %+v", s.Summary)
	}
	lw := httptest.NewRecorder()
	(&API{Service: r.svc}).ListSessions(lw, httptest.NewRequest("GET", "/api/sessions?projectId=p1", nil))
	var list apitypes.SessionList
	_ = json.Unmarshal(lw.Body.Bytes(), &list)
	if len(list.Items) != 2 {
		t.Errorf("list %d", len(list.Items))
	}
	gw := httptest.NewRecorder()
	req := httptest.NewRequest("GET", "/", nil)
	req.SetPathValue("sessionId", "nope")
	(&API{Service: r.svc}).GetSession(gw, req)
	if gw.Code != 404 {
		t.Errorf("get missing: %d", gw.Code)
	}
	req.SetPathValue("sessionId", s.Summary.ID)
	gw = httptest.NewRecorder()
	(&API{Service: r.svc}).GetSession(gw, req)
	if gw.Code != 200 {
		t.Errorf("get: %d", gw.Code)
	}
}

// A follower whose sandbox does not run asks ever more rarely (each look takes the project's lock and asks Incus),
// and at once when the sandbox changes; another app event does not wake it. In a bubble: each wait is checked to
// the step, and synctest.Wait proves an event was taken before its effect is asserted.
func TestFollow_backsOffWhileTheSandboxIsDown(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newBubbleRig(t)
		r.svc.Retry = 40 * time.Millisecond
		r.svc.MaxRetry = time.Hour
		if err := r.svc.Store.Create(t.Context(), Session{ID: "s1", ProjectID: "p1", Name: "s1", Provider: "claude",
			Model: "m", Mode: "auto", Branch: "b"}, nil); err != nil {
			t.Fatal(err)
		}
		r.sb.warmErr = sandboxes.ErrNotWarm
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		if err := r.svc.Start(ctx); err != nil {
			t.Fatal(err)
		}
		synctest.Wait()
		looks := func() int32 { synctest.Wait(); return r.sb.warms.Load() }
		if n := looks(); n != 1 {
			t.Fatalf("%d looks at the start, want 1", n)
		}
		for i, wait := range []time.Duration{40, 80, 160, 320, 640, 1280} {
			wait *= time.Millisecond
			time.Sleep(wait - time.Millisecond)
			if n := looks(); n != int32(i+1) {
				t.Fatalf("look %d before its %s wait ran out", n, wait)
			}
			time.Sleep(time.Millisecond)
			if n := looks(); n != int32(i+2) {
				t.Fatalf("%d looks after a %s wait, want %d", n, wait, i+2)
			}
		}
		n := looks() // the next wait is 2.56 s
		r.hub.Publish(apitypes.AppEvent{Kind: apitypes.AppEventKindProjectUpdated, ProjectID: "p1"})
		if got := looks(); got != n {
			t.Errorf("a project change woke the follower: %d looks, want %d", got, n)
		}
		r.hub.Publish(apitypes.AppEvent{Kind: apitypes.AppEventKindSandboxUpdated, Sandbox: &apitypes.Sandbox{}})
		if got := looks(); got != n+1 {
			t.Errorf("after a sandbox change %d looks, want %d", got, n+1)
		}
	})
}

// A sandbox that is not warm but may run cuts no turn off, however often the follower looks: the turn and its
// background tasks may be at work. Only the proven stop ends them.
func TestFollow_mayRunCutsNoTurnOff(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t)
		r.svc.Retry = 40 * time.Millisecond
		if err := r.svc.Store.Create(t.Context(), Session{ID: "s1", ProjectID: "p1", Name: "s1", Provider: "claude",
			Model: "m", Mode: "auto", Branch: "b"}, nil); err != nil {
			t.Fatal(err)
		}
		tasks := 2
		if err := r.svc.Store.ApplyMirror(t.Context(), "s1", Mirror{Status: "working", TurnStarted: true,
			Background: &tasks}); err != nil {
			t.Fatal(err)
		}
		r.sb.warmErr = fmt.Errorf("%w (recorded failed)", sandboxes.ErrMayRun)
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		if err := r.svc.Start(ctx); err != nil {
			t.Fatal(err)
		}
		for look := int32(1); look <= 2; look++ {
			synctest.Wait()
			if n := r.sb.warms.Load(); n != look {
				t.Fatalf("%d looks, want %d", n, look)
			}
			if se := row(t, r, "s1"); se.Status != "working" || se.BackgroundTasks != tasks {
				t.Fatalf("look %d: %s with %d background tasks, want working with %d", look, se.Status,
					se.BackgroundTasks, tasks)
			}
			if look == 1 {
				time.Sleep(r.svc.Retry)
			}
		}
		r.sb.warmErr = sandboxes.ErrNotWarm
		r.hub.Publish(apitypes.AppEvent{Kind: apitypes.AppEventKindSandboxUpdated, Sandbox: &apitypes.Sandbox{}})
		synctest.Wait()
		if se := row(t, r, "s1"); se.Status != "failed" || se.BackgroundTasks != 0 {
			t.Errorf("after the stop: %s with %d background tasks, want failed with none", se.Status, se.BackgroundTasks)
		}
	})
}

// ensureCounter records the sessions whose host EnsureSession was asked to start, with the reason, and those
// StopSession stopped.
type ensureCounter struct {
	flowdproto.API
	mu      sync.Mutex
	ids     []string
	reasons []event.ResumeReason
	stopped []string
}

func (e *ensureCounter) EnsureSession(ctx context.Context, s flowdproto.SessionSpec) (flowdproto.SessionState, error) {
	e.mu.Lock()
	e.ids = append(e.ids, s.ID)
	e.reasons = append(e.reasons, s.ResumeReason)
	e.mu.Unlock()
	return e.API.EnsureSession(ctx, s)
}

func (e *ensureCounter) StopSession(ctx context.Context, id string, remove bool) error {
	e.mu.Lock()
	e.stopped = append(e.stopped, id)
	e.mu.Unlock()
	return e.API.StopSession(ctx, id, remove)
}

// After a bring-up only the hosts of sessions whose log ends in a turn a sandbox stop cut off are started: not an
// idle one, not one whose turn failed in its log, not an archived one.
func TestCloseLostTurns(t *testing.T) {
	r := newRig(t)
	ctx := t.Context()
	ids := map[string]string{}
	for _, name := range []string{"cut", "idle", "failed", "archived"} {
		w := create(t, r, `{"projectId":"p1","repoIds":["r1"],"provider":"claude","model":"m","mode":"auto","title":"`+name+`"}`)
		var s apitypes.Session
		_ = json.Unmarshal(w.Body.Bytes(), &s)
		ids[name] = s.Summary.ID
	}
	for _, name := range []string{"cut", "failed", "archived"} {
		if err := r.svc.Store.ApplyMirror(ctx, ids[name], Mirror{Status: "working", TurnStarted: true}); err != nil {
			t.Fatal(err)
		}
	}
	if err := r.svc.Store.ApplyMirror(ctx, ids["failed"], Mirror{Status: "failed", TurnEnded: true}); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"cut", "archived"} {
		se, _ := r.svc.Store.Get(ctx, ids[name])
		r.svc.turnCutOff(ctx, se)
	}
	if err := r.svc.Store.Archive(ctx, ids["archived"], true); err != nil {
		t.Fatal(err)
	}
	se, _ := r.svc.Store.Get(ctx, ids["cut"])
	if sum, err := r.svc.Summary(ctx, se); err != nil || sum.Status != apitypes.SessionStatusFailed || sum.TurnStartedAt != nil {
		t.Errorf("cut-off summary %+v, %v", sum, err)
	}
	// The sandbox stop ended every host.
	for _, id := range ids {
		_ = r.sb.api.StopSession(ctx, id, false)
	}
	api := &ensureCounter{API: r.sb.api}
	r.svc.CloseLostTurns(ctx, api)
	if !slices.Equal(api.ids, []string{ids["cut"]}) {
		t.Errorf("hosts started for %v, want only %s", api.ids, ids["cut"])
	}
	// Started for the sandbox start (no queued message runs), then stopped: no idle host stays.
	if !slices.Equal(api.reasons, []event.ResumeReason{event.ResumeReasonSandboxStart}) ||
		!slices.Equal(api.stopped, []string{ids["cut"]}) {
		t.Errorf("reasons %v, stopped %v", api.reasons, api.stopped)
	}
	if st, _ := r.sb.api.Session(ctx, ids["cut"]); st.Unit == flowdproto.UnitActive {
		t.Error("the host that closed the lost turn still runs")
	}
	// Recorded as every stop of Flow's: a schedule that host logged died with it.
	r.svc.mu.Lock()
	cut := r.svc.peekState(ids["cut"])
	stopped, sched, known := cut.stoppedSeq > 0, cut.scheduled, cut.scheduleKnown
	r.svc.mu.Unlock()
	if !stopped || !known || sched.pending {
		t.Errorf("stop not recorded: stoppedSeq %v, scheduled %+v (known %v)", stopped, sched, known)
	}
	// A reconnect: the host runs (a message started it), so it is neither stopped nor counted as started.
	if _, err := r.sb.api.EnsureSession(ctx, flowdproto.SessionSpec{ID: ids["cut"]}); err != nil {
		t.Fatal(err)
	}
	api = &ensureCounter{API: r.sb.api}
	r.svc.CloseLostTurns(ctx, api)
	if len(api.stopped) != 0 {
		t.Errorf("a running host was stopped: %v", api.stopped)
	}
	if st, _ := r.sb.api.Session(ctx, ids["cut"]); st.Unit != flowdproto.UnitActive {
		t.Error("the running host is gone")
	}
}

// A session without a repository has no worktree and no branch; its name is unique in its project all the same.
func TestCreate_noRepos(t *testing.T) {
	r := newRig(t)
	if err := r.svc.Projects.(projects.SQL).Create(t.Context(),
		projects.Project{ID: "p2", Name: "empty", Dir: "empty-p2"}, nil); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"same-title", "same-title-2"} {
		s, err := r.svc.Create(t.Context(), apitypes.SessionCreate{ProjectID: "p2", Provider: "claude", Model: "m",
			Mode: "auto", Title: "Same title"})
		if err != nil {
			t.Fatal(err)
		}
		if s.Summary.Branch != "" || s.Summary.Repos == nil || len(s.Summary.Repos) != 0 || len(s.Worktrees) != 0 {
			t.Errorf("session %+v", s)
		}
		se, err := r.svc.Store.Get(t.Context(), s.Summary.ID)
		if err != nil || se.Name != want || se.Branch != "" {
			t.Errorf("row %+v %v, want name %s", se, err, want)
		}
		if spec, err := r.svc.Spec(t.Context(), se); err != nil || len(spec.Worktrees) != 0 || spec.ProjectDir != "empty-p2" {
			t.Errorf("spec %+v %v", spec, err)
		}
	}
}

func TestCreate_refusals(t *testing.T) {
	r := newRig(t)
	for _, body := range []string{
		`{"projectId":"p1","repoIds":["r1","r1"],"provider":"claude","model":"m","mode":"auto"}`,
		`{"projectId":"px","repoIds":["r1"],"provider":"claude","model":"m","mode":"auto"}`,
		`nope`,
	} {
		if w := create(t, r, body); w.Code != http.StatusBadRequest {
			t.Errorf("%s: %d %s", body, w.Code, w.Body)
		}
	}
	r.sb.err = apitypes.Fail(apitypes.ErrorCodeSandboxUnavailable, "down")
	if w := create(t, r, `{"projectId":"p1","repoIds":["r1"],"provider":"claude","model":"m","mode":"auto"}`); w.Code != 503 {
		t.Errorf("sandbox down: %d", w.Code)
	}
	// A failed creation leaves nothing behind: a retry must not find a half-made session.
	if list, _ := r.svc.Store.List(t.Context(), ListFilter{}); len(list) != 0 {
		t.Errorf("failed creation left %d sessions", len(list))
	}
}

// The host never comes up (EnsureSession fails after flowd made worktrees): the undo still stops and removes the
// session in the sandbox, through the no-start path, before it deletes the row.
func TestCreate_failedHostRemovesTheSessionInTheSandbox(t *testing.T) {
	r := newRig(t)
	f := &failingEnsure{failingCommand: failingCommand{Fake: r.sb.api}}
	r.svc.Sandboxes = &fakeSandboxesAPI{api: f}
	if w := create(t, r, `{"projectId":"p1","repoIds":["r1"],"provider":"claude","model":"m","mode":"auto"}`); w.Code != 503 {
		t.Errorf("failing host: %d %s", w.Code, w.Body)
	}
	if list, _ := r.svc.Store.List(t.Context(), ListFilter{}); len(list) != 0 {
		t.Errorf("failed host left %d sessions", len(list))
	}
	if f.stopped != 1 || !f.removed {
		t.Errorf("session stopped %d times (remove %v), want once with remove", f.stopped, f.removed)
	}
}

// A creation whose first message fails is taken back after its host ran: what the host's start, the message and
// the undo's stop left in memory goes with the row, as no follower ever ran to drop it.
func TestCreate_failedMessageLeavesNothingInMemory(t *testing.T) {
	r := newRig(t)
	r.svc.Sandboxes = &fakeSandboxesAPI{api: &failingCommand{Fake: r.sb.api}}
	w := create(t, r, `{"projectId":"p1","repoIds":["r1"],"provider":"claude","model":"m","mode":"auto",
		"message":{"clientId":"c1","text":"go"}}`)
	if w.Code < 500 {
		t.Fatalf("failing message: %d %s", w.Code, w.Body)
	}
	if list, _ := r.svc.Store.List(t.Context(), ListFilter{}); len(list) != 0 {
		t.Fatalf("failed creation left %d sessions", len(list))
	}
	r.svc.mu.Lock()
	defer r.svc.mu.Unlock()
	r.svc.idle.mu.Lock()
	defer r.svc.idle.mu.Unlock()
	if len(r.svc.state) != 0 || len(r.svc.idle.lastActive) != 0 {
		t.Errorf("state %v, lastActive %v", r.svc.state, r.svc.idle.lastActive)
	}
}

// lettingGoAPI is a flowd that keeps a directory's claim until its session's remove worked (supervisor.claim), and
// fails what the test says.
type lettingGoAPI struct {
	*flowdfake.Fake
	claims     map[string]string // session id by directory
	failStart  bool              // EnsureSession fails once it has the claim
	loseAnswer bool              // the next message is taken, its answer and everything after it lost
	down       bool              // flowd cannot be reached
	failRemove bool              // a remove ends in cleanup_incomplete
}

func (a *lettingGoAPI) reach() error {
	if a.down {
		return fmt.Errorf("%w: connection refused", flowdproto.ErrUnavailable)
	}
	return nil
}

func (a *lettingGoAPI) EnsureSession(ctx context.Context, sp flowdproto.SessionSpec) (flowdproto.SessionState, error) {
	if err := a.reach(); err != nil {
		return flowdproto.SessionState{}, err
	}
	if o := a.claims[sp.Name]; o != "" && o != sp.ID {
		return flowdproto.SessionState{}, fmt.Errorf("%w: directory %s belongs to %s", flowdproto.ErrInvalid, sp.Name, o)
	}
	a.claims[sp.Name] = sp.ID
	if a.failStart {
		return flowdproto.SessionState{}, errors.New("host did not come up")
	}
	return a.Fake.EnsureSession(ctx, sp)
}

func (a *lettingGoAPI) Command(ctx context.Context, c event.Command) (flowdproto.CommandResult, error) {
	if err := a.reach(); err != nil {
		return flowdproto.CommandResult{}, err
	}
	res, err := a.Fake.Command(ctx, c)
	if a.loseAnswer && c.Kind == event.CmdMessageSend {
		a.down = true
		return flowdproto.CommandResult{}, a.reach()
	}
	return res, err
}

func (a *lettingGoAPI) StopSession(ctx context.Context, id string, remove bool) error {
	if err := a.reach(); err != nil {
		return err
	}
	if remove && a.failRemove {
		return fmt.Errorf("%w: docker is starting", flowdproto.ErrCleanupIncomplete)
	}
	for name, o := range a.claims {
		if remove && o == id {
			delete(a.claims, name)
		}
	}
	err := a.Fake.StopSession(ctx, id, remove)
	if errors.Is(err, flowdproto.ErrNotFound) {
		return nil // claimed, never started
	}
	return err
}

// A failed create the sandbox may still hold keeps its row: the same create again finishes that session, its message
// run once, and one nobody repeats is undone once the sandbox lets go, its name free again.
func TestCreate_failedKeepsItsRow(t *testing.T) {
	const (
		fields  = `{"projectId":"p1","repoIds":["r1"],"provider":"claude","model":"m","mode":"auto",`
		message = fields + `"message":{"clientId":"c1","text":"do the work"}}`
		held    = fields + `"holdMessage":true,"message":{"clientId":"c1","text":"do the work"}}`
		untold  = fields + `"title":"do the work"}`
	)
	for _, c := range []struct {
		name, body string
		fails      lettingGoAPI
		archived   bool // the row it keeps
		messages   int  // in the session's log once repeated
	}{
		{"the message's answer lost", message, lettingGoAPI{loseAnswer: true}, false, 1},
		{"its remove incomplete", message, lettingGoAPI{failStart: true, failRemove: true}, false, 1},
		{"a held message", held, lettingGoAPI{failStart: true, failRemove: true}, false, 0},
		{"no message", untold, lettingGoAPI{failStart: true, failRemove: true}, true, 0},
	} {
		// failed is the session the failed create kept, its sandbox healthy again.
		failed := func(t *testing.T) (*rig, *lettingGoAPI, Session) {
			r := newRig(t)
			api := c.fails
			api.Fake, api.claims = r.sb.api, map[string]string{}
			r.svc.Sandboxes = &fakeSandboxesAPI{api: &api}
			if w := create(t, r, c.body); w.Code < 400 {
				t.Fatalf("create: %d %s", w.Code, w.Body)
			}
			list, err := r.svc.Store.List(t.Context(), ListFilter{Archived: c.archived, CleanupPending: c.archived})
			if err != nil || len(list) != 1 {
				t.Fatalf("the failed create left %d rows, %v, want its own", len(list), err)
			}
			api.failStart, api.loseAnswer, api.down, api.failRemove = false, false, false, false
			return r, &api, list[0]
		}
		t.Run(c.name+", repeated", func(t *testing.T) {
			r, _, se := failed(t)
			w := create(t, r, c.body)
			var got apitypes.Session
			_ = json.Unmarshal(w.Body.Bytes(), &got)
			if w.Code != http.StatusCreated || (got.Summary.ID == se.ID) == c.archived {
				t.Fatalf("repeat: %d %s, the first was %s", w.Code, w.Body, se.ID)
			}
			n := 0
			for _, e := range logOf(t, r, got.Summary.ID) {
				if e.Kind == event.KindMessageUser {
					n++
				}
			}
			if hosts := len(r.sb.api.SessionStates()); hosts != 1 || n != c.messages {
				t.Errorf("%d hosts, %d messages, want 1 and %d", hosts, n, c.messages)
			}
			if row(t, r, got.Summary.ID).CreatePending {
				t.Error("the finished create is still pending")
			}
		})
		if c.fails.loseAnswer {
			continue // its message is out: never undone
		}
		t.Run(c.name+", left", func(t *testing.T) {
			r, api, se := failed(t)
			r.svc.Now = func() time.Time { return time.Now().Add(createPendingKeep + time.Minute) }
			r.svc.dropHalfMade(t.Context())
			r.svc.Sweep(t.Context(), api)
			if cur, err := r.svc.Store.Get(t.Context(), se.ID); len(api.claims) != 0 ||
				!errors.Is(err, ErrNotFound) && (!c.archived || cur.CleanupPending) {
				t.Errorf("claims %v, row %+v, %v", api.claims, cur, err)
			}
		})
	}
}

// Once followers run, a touch of a session nothing follows (archived, or an id that names nothing) keeps no clock.
func TestTouch_unfollowedKeepsNoClock(t *testing.T) {
	r := newRig(t)
	ctx, cancel := context.WithCancel(t.Context())
	t.Cleanup(func() {
		cancel()
		r.svc.WaitFollowers()
	})
	if err := r.svc.Start(ctx); err != nil {
		t.Fatal(err)
	}
	r.svc.Touch("nope")
	if _, err := r.svc.Command(ctx, "nope", "c1", event.CmdMessageSend, event.MessageSend{Text: "hi"}); err == nil {
		t.Fatal("a command to no session went out")
	}
	r.svc.idle.mu.Lock()
	defer r.svc.idle.mu.Unlock()
	if len(r.svc.idle.lastActive) != 0 {
		t.Errorf("lastActive %v", r.svc.idle.lastActive)
	}
}

// At shutdown WaitFollowers returns once every follower ended (each may still write the row), and none starts after.
func TestWaitFollowers(t *testing.T) {
	r := newRig(t)
	ctx, cancel := context.WithCancel(t.Context())
	if err := r.svc.Start(ctx); err != nil {
		t.Fatal(err)
	}
	w := create(t, r, `{"projectId":"p1","repoIds":["r1"],"provider":"claude","model":"m","mode":"auto","title":"t"}`)
	var s apitypes.Session
	_ = json.Unmarshal(w.Body.Bytes(), &s)
	r.svc.mu.Lock()
	followed := r.svc.follows[s.Summary.ID] != nil
	r.svc.mu.Unlock()
	if !followed {
		t.Fatal("the new session is not followed")
	}
	cancel()
	r.svc.WaitFollowers()
	r.svc.Follow(s.Summary.ID)
	r.svc.mu.Lock()
	defer r.svc.mu.Unlock()
	if len(r.svc.follows) != 0 {
		t.Errorf("followers left: %v", r.svc.follows)
	}
}

func TestValidAttachments(t *testing.T) {
	ok := apitypes.Attachment{ID: "a1", Name: "shot ü.png", MediaType: "image/png", Size: 10}
	with := func(f func(*apitypes.Attachment)) []apitypes.Attachment {
		a := ok
		f(&a)
		return []apitypes.Attachment{a}
	}
	many := func(n int) []apitypes.Attachment {
		out := make([]apitypes.Attachment, n)
		for i := range out {
			out[i] = ok
			out[i].ID = "a" + strconv.Itoa(i)
		}
		return out
	}
	for name, c := range map[string]struct {
		atts []apitypes.Attachment
		want bool
	}{
		"none":      {nil, true},
		"ten":       {many(flowdproto.MaxAttachments), true},
		"eleven":    {many(flowdproto.MaxAttachments + 1), false},
		"duplicate": {[]apitypes.Attachment{ok, ok}, false},
		"bad id":    {with(func(a *apitypes.Attachment) { a.ID = "../x" }), false},
		"bad utf-8": {with(func(a *apitypes.Attachment) { a.Name = "\xff.png" }), false},
		"svg":       {with(func(a *apitypes.Attachment) { a.MediaType = "image/svg+xml" }), false},
		"too large": {with(func(a *apitypes.Attachment) { a.Size = flowdproto.MaxAttachment + 1 }), false},
		"pdf past the image limit": {with(func(a *apitypes.Attachment) {
			a.MediaType = "application/pdf"
			a.Size = flowdproto.MaxAttachment + 1
		}), true},
		"pdf too large": {with(func(a *apitypes.Attachment) {
			a.MediaType = "application/pdf"
			a.Size = flowdproto.MaxAttachmentPDF + 1
		}), false},
	} {
		if got := ValidAttachments(c.atts); got != c.want {
			t.Errorf("%s: %v, want %v", name, got, c.want)
		}
	}
}

// An upload goes to the session's host like a command: once more when flowd was unavailable, flowd's refusal as
// invalid_request.
func TestPutAttachment(t *testing.T) {
	r := newRig(t)
	w := create(t, r, `{"projectId":"p1","repoIds":["r1"],"provider":"claude","model":"m","mode":"auto","title":"t"}`)
	var s apitypes.Session
	_ = json.Unmarshal(w.Body.Bytes(), &s)
	png := append([]byte("\x89PNG\r\n\x1a\n"), make([]byte, 24)...)
	flaky := &unavailablePut{Fake: r.sb.api, fails: 1}
	r.svc.Sandboxes = &fakeSandboxesAPI{api: flaky}
	info, err := r.svc.PutAttachment(t.Context(), s.Summary.ID, "a1", png)
	if err != nil || info.MediaType != "image/png" || info.Size != int64(len(png)) {
		t.Fatalf("put: %+v %v", info, err)
	}
	if flaky.calls != 2 {
		t.Errorf("%d puts, want a retry after unavailable", flaky.calls)
	}
	_, err = r.svc.PutAttachment(t.Context(), s.Summary.ID, "a2", []byte("<svg/>"))
	var ae *apitypes.Error
	if !errors.As(err, &ae) || ae.Code != apitypes.ErrorCodeInvalidRequest {
		t.Errorf("refused put: %v", err)
	}
}

// A held command whose answer is lost goes out once more, as every command does, and the host takes it once: no error,
// one change in the log, and the host started for it stopped again.
func TestCommandHeld_lostReply(t *testing.T) {
	r := newRig(t)
	id := newSession(t, r)
	if err := r.sb.api.StopSession(t.Context(), id, false); err != nil {
		t.Fatal(err)
	}
	r.sb.api.LoseReply("set1")
	res, ran, err := r.svc.CommandHeld(t.Context(), id, "set1", event.CmdSettingsSet, event.SettingsSet{Model: "m2"}, true, true)
	if err != nil || !ran || !res.Duplicate {
		t.Errorf("held command: %+v, ran %v, %v", res, ran, err)
	}
	if got := settingsOf(t, r, id); len(got) != 1 || got[0].Model != "m2" {
		t.Errorf("settings logged %+v, want one change", got)
	}
	if u := hostUnit(t, r, id); u != flowdproto.UnitInactive {
		t.Errorf("host %s, want it stopped again", u)
	}
}

// unavailablePut answers its first fails PutAttachment calls as a restarting flowd does.
type unavailablePut struct {
	*flowdfake.Fake
	fails, calls int
}

func (u *unavailablePut) PutAttachment(ctx context.Context, sessionID, attachmentID string,
	data []byte) (flowdproto.AttachmentInfo, error) {
	u.calls++
	if u.fails > 0 {
		u.fails--
		return flowdproto.AttachmentInfo{}, flowdproto.ErrUnavailable
	}
	return u.Fake.PutAttachment(ctx, sessionID, attachmentID, data)
}

type failingEnsure struct {
	failingCommand
	removed bool
}

func (f *failingEnsure) EnsureSession(ctx context.Context, s flowdproto.SessionSpec) (flowdproto.SessionState, error) {
	_, _ = f.Fake.EnsureSession(ctx, s)
	return flowdproto.SessionState{}, errors.New("host did not come up")
}

func (f *failingEnsure) StopSession(ctx context.Context, id string, remove bool) error {
	f.removed = remove
	return f.failingCommand.StopSession(ctx, id, remove)
}

// countingCommand counts the message.send commands that reach the host.
type countingCommand struct {
	*flowdfake.Fake
	sends atomic.Int32
}

func (f *countingCommand) Command(ctx context.Context, c event.Command) (flowdproto.CommandResult, error) {
	if c.Kind == event.CmdMessageSend {
		f.sends.Add(1)
	}
	return f.Fake.Command(ctx, c)
}

// A held first message makes the session from it (title, clientId) but leaves the send to the browser.
func TestCreate_holdMessage(t *testing.T) {
	r := newRig(t)
	f := &countingCommand{Fake: r.sb.api}
	r.svc.Sandboxes = &fakeSandboxesAPI{api: f}
	held := `{"projectId":"p1","repoIds":["r1"],"provider":"claude","model":"m","mode":"auto","holdMessage":true,
		"message":{"clientId":"h1","text":"Look at this screenshot\nplease"}}`
	w := create(t, r, held)
	if w.Code != http.StatusCreated {
		t.Fatalf("held create: %d %s", w.Code, w.Body)
	}
	var s apitypes.Session
	_ = json.Unmarshal(w.Body.Bytes(), &s)
	if s.Summary.Title != "Look at this screenshot" || s.Summary.Branch != "flow/look-at-this-screenshot" {
		t.Errorf("held session %+v", s.Summary)
	}
	// A repeat with the same clientId answers the same session, still without a send.
	w = create(t, r, held)
	var again apitypes.Session
	_ = json.Unmarshal(w.Body.Bytes(), &again)
	if w.Code != http.StatusCreated || again.Summary.ID != s.Summary.ID {
		t.Errorf("repeat: %d %s, want %s", w.Code, again.Summary.ID, s.Summary.ID)
	}
	if n := f.sends.Load(); n != 0 {
		t.Errorf("held create sent %d messages", n)
	}
}

type failingCommand struct {
	*flowdfake.Fake
	stopped int
}

func (f *failingCommand) Command(context.Context, event.Command) (flowdproto.CommandResult, error) {
	return flowdproto.CommandResult{}, errors.New("boom")
}

func (f *failingCommand) StopSession(ctx context.Context, id string, remove bool) error {
	f.stopped++
	return f.Fake.StopSession(ctx, id, remove)
}

type fakeSandboxesAPI struct{ api flowdproto.API }

func (f *fakeSandboxesAPI) Ensure(context.Context) (flowdproto.API, error) { return f.api, nil }
func (f *fakeSandboxesAPI) Warm(context.Context) (flowdproto.API, error)   { return f.api, nil }
func (f *fakeSandboxesAPI) Forget()                                        {}

// The orchestrated composition in place of a model: the session runs on the orchestrator's model and effort under
// the role orchestrator, from an approved spec, in the mode asked for, and the host's spec carries the resolved model,
// never the composition's id. Without a spec it is refused.
func TestCreate_orchestrated(t *testing.T) {
	r := newRig(t)
	const body = `{"projectId":"p1","repoIds":["r1"],"provider":"claude","model":"orchestrated","mode":"auto","title":"o"}`
	if w := create(t, r, body); w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), `"spec_required"`) {
		t.Errorf("without a spec: %d %s", w.Code, w.Body)
	}
	w := create(t, r, fromSpec(t, r, "p1", body))
	if w.Code != http.StatusCreated {
		t.Fatalf("create: %d %s", w.Code, w.Body)
	}
	var s apitypes.Session
	_ = json.Unmarshal(w.Body.Bytes(), &s)
	if s.Summary.Model != "fable" || s.Summary.Effort != apitypes.EffortDefault ||
		s.Summary.Role != apitypes.SessionRoleOrchestrator || s.Summary.Mode != apitypes.PermissionModeAuto ||
		s.Summary.SpecID == "" {
		t.Errorf("summary %+v", s.Summary)
	}
	if se, _ := r.svc.Store.Get(t.Context(), s.Summary.ID); se.Model != "fable" || se.Effort != "default" ||
		se.Role != "orchestrator" || se.SpecID == nil || *se.SpecID != s.Summary.SpecID {
		t.Errorf("row %+v", se)
	}
	spec, ok := r.sb.api.Spec(s.Summary.ID)
	if !ok || spec.Model != "fable" || spec.Effort != event.EffortDefault ||
		spec.Mode != event.PermissionModeAuto || !spec.FromSpec || spec.SpecID != s.Summary.SpecID || spec.Spec {
		t.Errorf("spec %+v (found %v)", spec, ok)
	}

	// The spec deleted (its project's archived sessions): the reference goes, the fact stays, so every later start
	// keeps the orchestrator's shape from a spec.
	if err := r.svc.Store.Delete(t.Context(), s.Summary.SpecID); err != nil {
		t.Fatal(err)
	}
	se, err := r.svc.Store.Get(t.Context(), s.Summary.ID)
	if err != nil {
		t.Fatal(err)
	}
	if se.SpecID != nil || !se.FromSpec {
		t.Errorf("row after the spec's delete: spec_id %v, from_spec %v", se.SpecID, se.FromSpec)
	}
	next, err := r.svc.Spec(t.Context(), se)
	if err != nil {
		t.Fatal(err)
	}
	if !next.FromSpec || next.SpecID != "" {
		t.Errorf("spec after the spec's delete: fromSpec %v, specId %q", next.FromSpec, next.SpecID)
	}
	if out, err := r.svc.Describe(t.Context(), se); err != nil || out.Summary.SpecID != "" {
		t.Errorf("summary after the spec's delete: specId %q (%v)", out.Summary.SpecID, err)
	}
}

// A spec session runs on one model that writes specs, in plan and capped at plan whatever mode was asked for, under
// the role standard; a composition, Haiku, an unknown kind and a model whose reviewer has no key are refused, and
// neither a started session nor a schedule's is ever one.
func TestCreate_spec(t *testing.T) {
	r := newRig(t)
	r.svc.Keys = keyList{{kind: apitypes.ApiKeyKindOpencodeProvider, provider: "deepseek"}}
	w := create(t, r, `{"projectId":"p1","repoIds":["r1"],"provider":"claude","model":"opus","mode":"auto",
		"kind":"spec","title":"s"}`)
	if w.Code != http.StatusCreated {
		t.Fatalf("create: %d %s", w.Code, w.Body)
	}
	var s apitypes.Session
	_ = json.Unmarshal(w.Body.Bytes(), &s)
	if s.Summary.Kind != apitypes.SessionKindSpec || s.Summary.Mode != apitypes.PermissionModePlan ||
		s.Summary.ModeCap != apitypes.PermissionModePlan || s.Summary.Role != apitypes.SessionRoleStandard ||
		s.Summary.SpecApprovedAt != nil {
		t.Errorf("summary %+v", s.Summary)
	}
	se, err := r.svc.Store.Get(t.Context(), s.Summary.ID)
	if err != nil || se.Kind != "spec" || se.Mode != "plan" || se.ModeCap != "plan" || se.Role != "standard" ||
		se.Model != "opus" || se.SpecApprovedAt != nil {
		t.Errorf("row %+v, %v", se, err)
	}
	if spec, ok := r.sb.api.Spec(s.Summary.ID); !ok || spec.Mode != event.PermissionModePlan ||
		spec.ModeCap != event.PermissionModePlan {
		t.Errorf("host spec %+v (found %v)", spec, ok)
	}
	// A create without a kind builds.
	if se, _ := r.svc.Store.Get(t.Context(), newSession(t, r)); se.Kind != "build" {
		t.Errorf("default kind %q", se.Kind)
	}

	for _, tc := range []struct{ what, body, field string }{
		{"composition", `"provider":"claude","model":"orchestrated","mode":"plan","kind":"spec"`, "model"},
		{"haiku", `"provider":"claude","model":"haiku","mode":"plan","kind":"spec"`, "model"},
		{"unlisted model", `"provider":"claude","model":"m","mode":"plan","kind":"spec"`, "model"},
		{"opencode", `"provider":"opencode","model":"` + opencodeDefaultModel + `","mode":"plan","kind":"spec"`, "model"},
		{"opencode mimo", `"provider":"opencode","model":"` + opencodeMimoModel + `","mode":"plan","kind":"spec"`, "model"},
		{"unknown kind", `"provider":"claude","model":"opus","mode":"plan","kind":"draft"`, "kind"},
	} {
		w := create(t, r, `{"projectId":"p1","repoIds":["r1"],`+tc.body+`}`)
		if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), `"field":"`+tc.field+`"`) {
			t.Errorf("%s: %d %s", tc.what, w.Code, w.Body)
		}
	}
	// OpenCode reads the spec: without a key of its models nobody can.
	r.svc.Keys = keyList{}
	_, err = r.svc.Create(t.Context(), apitypes.SessionCreate{ProjectID: "p1", Provider: "claude",
		Model: "opus", Mode: "plan", Kind: apitypes.SessionKindSpec})
	failsWith(t, "no OpenCode key", err, apitypes.ErrorCodeProviderUnavailable)

	_, err = r.svc.create(t.Context(), apitypes.SessionCreate{ProjectID: "p1", Provider: "claude",
		Model: "opus", Mode: "plan", Kind: apitypes.SessionKindSpec},
		&parentLink{ID: s.Summary.ID, ModeCap: "plan"})
	var ae *apitypes.Error
	if !errors.As(err, &ae) || ae.Code != apitypes.ErrorCodeInvalidRequest || ae.Field != "kind" {
		t.Errorf("started spec session: %v", err)
	}
	if _, err := r.svc.createFor(t.Context(), apitypes.SessionCreate{ProjectID: "p1", Provider: "claude",
		Model: "opus", Mode: "plan", Kind: apitypes.SessionKindSpec}, nil,
		runTarget{schedule: "target"}); !errors.As(err, &ae) ||
		ae.Field != "kind" {
		t.Errorf("schedule's spec session: %v", err)
	}
	if list, _ := r.svc.Store.List(t.Context(), ListFilter{}); len(list) != 2 {
		t.Errorf("%d sessions, want the spec and the build one", len(list))
	}
}

func TestCommandAndHost(t *testing.T) {
	r := newRig(t)
	w := create(t, r, `{"projectId":"p1","repoIds":["r1"],"provider":"claude","model":"m","mode":"auto","title":"t"}`)
	var s apitypes.Session
	_ = json.Unmarshal(w.Body.Bytes(), &s)
	ctx := t.Context()
	if _, err := r.svc.Command(ctx, "nope", "c", event.CmdTurnInterrupt, event.TurnInterrupt{}); !errors.Is(err, ErrNotFound) {
		t.Errorf("unknown session: %v", err)
	}
	breakAPI(r, flowdproto.ErrWorkFull, "EnsureSession")
	_, err := r.svc.Host(ctx, s.Summary.ID)
	failsWith(t, "full work volume", err, apitypes.ErrorCodeWorkVolumeFull)
	if err := r.svc.Store.Archive(ctx, s.Summary.ID, false); err != nil {
		t.Fatal(err)
	}
	var ae *apitypes.Error
	if _, err := r.svc.Host(ctx, s.Summary.ID); !errors.As(err, &ae) || ae.Code != apitypes.ErrorCodeSessionArchived {
		t.Errorf("archived: %v", err)
	}
}

func TestSlug(t *testing.T) {
	for in, want := range map[string]string{"": "session", "Fix: the flaky test!": "fix-the-flaky-test",
		strings.Repeat("x", 50):       strings.Repeat("x", 40),
		"Überflüssige Grösse, Straße": "ueberfluessige-groesse-strasse",
		"日本語":                         "session"} {
		if got := Slug(in); got != want {
			t.Errorf("Slug(%q) = %q", in, got)
		}
	}
}

func TestSQL(t *testing.T) {
	r := newRig(t)
	s := r.svc.Store.(SQL)
	ctx := t.Context()
	parent := "p"
	if err := s.Create(ctx, Session{ID: "p", ProjectID: "p1", Name: "p", Provider: "claude", Model: "m", Mode: "auto", Branch: "b"}, nil); err != nil {
		t.Fatal(err)
	}
	if err := s.Create(ctx, Session{ID: "c", ProjectID: "p1", ParentID: &parent, Name: "c", Provider: "claude", Model: "m",
		Mode: "auto", Branch: "b"}, nil); err != nil {
		t.Fatal(err)
	}
	if se, _ := s.Get(ctx, "c"); se.ParentID == nil || *se.ParentID != "p" {
		t.Errorf("child %+v", se)
	}
	if err := s.Update(ctx, "c", Patch{Title: "new"}); err != nil {
		t.Fatal(err)
	}
	if err := s.ApplyMirror(ctx, "c", Mirror{LastSeq: 9, Status: "done", TurnStarted: true, Unseen: true}); err != nil {
		t.Fatal(err)
	}
	if err := s.ApplyMirror(ctx, "c", Mirror{LastSeq: 3, TurnEnded: true}); err != nil {
		t.Fatal(err)
	}
	if err := s.MarkSeen(ctx, "c", 9); err != nil {
		t.Fatal(err)
	}
	se, _ := s.Get(ctx, "c")
	if se.Title != "new" || se.LastSeq != 9 || se.Unseen || se.SeenSeq != 9 || se.TurnStartedAt != nil {
		t.Errorf("row %+v", se)
	}
	// A turn's end the owner saw already (the session stream's mark ahead of the mirror) stays seen; a later one and a
	// turn cut off by a stop (no seq) do not.
	if err := s.MarkSeen(ctx, "p", 9); err != nil {
		t.Fatal(err)
	}
	if err := s.ApplyMirror(ctx, "p", Mirror{LastSeq: 9, TurnEnded: true, Unseen: true}); err != nil {
		t.Fatal(err)
	}
	if se, _ := s.Get(ctx, "p"); se.Unseen {
		t.Error("a turn's end seen already marked unseen")
	}
	if err := s.ApplyMirror(ctx, "p", Mirror{LastSeq: 10, TurnEnded: true, Unseen: true}); err != nil {
		t.Fatal(err)
	}
	if se, _ := s.Get(ctx, "p"); !se.Unseen {
		t.Error("a turn's end after the seen seq not marked unseen")
	}
	if err := s.MarkSeen(ctx, "p", 10); err != nil {
		t.Fatal(err)
	}
	if err := s.ApplyMirror(ctx, "p", Mirror{Status: "failed", Unseen: true}); err != nil {
		t.Fatal(err)
	}
	if se, _ := s.Get(ctx, "p"); !se.Unseen {
		t.Error("a turn cut off by a stop not marked unseen")
	}
	for _, err := range []error{s.Update(ctx, "x", Patch{}), s.ApplyMirror(ctx, "x", Mirror{}), s.MarkSeen(ctx, "x", 1),
		s.Archive(ctx, "x", false), s.CleanedUp(ctx, "x"), s.SetBaseSHA(ctx, "x", "abc")} {
		if !errors.Is(err, ErrNotFound) {
			t.Errorf("missing row: %v", err)
		}
	}
	if err := s.Archive(ctx, "c", true); err != nil {
		t.Fatal(err)
	}
	pending := ListFilter{ProjectID: "p1", Archived: true, CleanupPending: true}
	if list, _ := s.List(ctx, pending); len(list) != 1 || !list[0].CleanupPending {
		t.Errorf("pending cleanup %+v", list)
	}
	if err := s.CleanedUp(ctx, "c"); err != nil {
		t.Fatal(err)
	}
	if list, _ := s.List(ctx, pending); len(list) != 0 {
		t.Errorf("still pending after CleanedUp: %+v", list)
	}
}

// An archive whose remove step failed leaves the session unarchived with its worktrees maybe gone: its next start is
// no resume (flowd would cut a missing worktree from a fresh fetch). Once that start worked, later ones resume again.
func TestProjectReady_noResumeAfterAFailedArchive(t *testing.T) {
	r := newRig(t)
	var mu sync.Mutex
	var resumes []bool
	r.svc.ProjectReady = func(_ context.Context, _ flowdproto.API, _ string, resume bool) error {
		mu.Lock()
		defer mu.Unlock()
		resumes = append(resumes, resume)
		return nil
	}
	w := create(t, r, `{"projectId":"p1","repoIds":["r1"],"provider":"claude","model":"m","mode":"auto","title":"t"}`)
	if w.Code != http.StatusCreated {
		t.Fatalf("create: %d %s", w.Code, w.Body)
	}
	var s apitypes.Session
	_ = json.Unmarshal(w.Body.Bytes(), &s)
	id := s.Summary.ID
	ctx := t.Context()
	// The remove ran (the worktrees went), then the connection broke: the session stays unarchived.
	r.svc.Sandboxes = &fakeSandboxesAPI{api: removeFails{API: r.sb.api, err: errors.New("connection reset")}}
	var ae *apitypes.Error
	if err := r.svc.Archive(ctx, id); !errors.As(err, &ae) || ae.Code != apitypes.ErrorCodeSandboxUnavailable {
		t.Fatalf("archive with a failing remove: %v", err)
	}
	if se, err := r.svc.Store.Get(ctx, id); err != nil || se.ArchivedAt != nil {
		t.Fatalf("session after the failed archive %+v, %v", se, err)
	}
	r.svc.Sandboxes = &fakeSandboxesAPI{api: r.sb.api}
	if _, err := r.svc.Host(ctx, id); err != nil {
		t.Fatal(err)
	}
	if err := r.sb.api.StopSession(ctx, id, false); err != nil {
		t.Fatal(err)
	}
	if _, err := r.svc.Host(ctx, id); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	defer mu.Unlock()
	if !slices.Equal(resumes, []bool{false, false, true}) {
		t.Errorf("resume flags %v, want [false false true]", resumes)
	}
}

func TestSQL_addRecap(t *testing.T) {
	r := newRig(t)
	s := r.svc.Store.(SQL)
	ctx := t.Context()
	if err := s.Create(ctx, Session{ID: "s", ProjectID: "p1", Name: "s", Provider: "claude", Model: "m", Mode: "auto",
		Branch: "b"}, nil); err != nil {
		t.Fatal(err)
	}
	before, _ := s.Get(ctx, "s")
	// recap_at is set to an old time before each step: stored times have millisecond precision, two steps may share one.
	old := time.Date(2000, 1, 1, 0, 0, 0, 0, time.UTC)
	archived := false
	for _, step := range []struct {
		name         string
		after, to    int64
		entry, recap string
		applied      bool
		wantSeq      int64
		wantRecap    string
		wantEntries  int
		archive      bool
		stale        bool // the run saw the row live
	}{
		{name: "entry and recap", after: 0, to: 5, entry: "first", recap: "R1", applied: true, wantSeq: 5,
			wantRecap: "R1", wantEntries: 1},
		{name: "entry only", after: 5, to: 8, entry: "second", applied: true, wantSeq: 8, wantRecap: "R1",
			wantEntries: 2},
		{name: "cursor only", after: 8, to: 10, applied: true, wantSeq: 10, wantRecap: "R1", wantEntries: 2},
		{name: "stale cursor", after: 5, to: 12, entry: "stale", recap: "R2", wantSeq: 10, wantRecap: "R1",
			wantEntries: 2},
		{name: "archived", after: 10, to: 11, entry: "third", recap: "R3", applied: true, wantSeq: 11,
			wantRecap: "R3", wantEntries: 3, archive: true},
		// A run that read the row before the archive: refused.
		{name: "live run after the archive", after: 11, to: 12, entry: "late", recap: "R4", stale: true, wantSeq: 11,
			wantRecap: "R3", wantEntries: 3},
	} {
		if step.archive {
			if err := s.Archive(ctx, "s", false); err != nil {
				t.Fatal(err)
			}
			archived = true
		}
		if _, err := s.DB.ExecContext(ctx, `UPDATE sessions SET recap_at = ? WHERE id = 's'`,
			store.Format(old)); err != nil {
			t.Fatal(err)
		}
		applied, err := s.AddRecap(ctx, "s", archived && !step.stale, step.after, step.to, step.to, step.entry,
			step.recap, time.Now())
		if err != nil || applied != step.applied {
			t.Errorf("%s: applied %v, %v; want %v", step.name, applied, err, step.applied)
		}
		se, _ := s.Get(ctx, "s")
		entries, _ := s.RecapEntries(ctx, "s")
		if se.RecapSeq != step.wantSeq || se.Recap != step.wantRecap || len(entries) != step.wantEntries {
			t.Errorf("%s: recap_seq %d recap %q entries %d", step.name, se.RecapSeq, se.Recap, len(entries))
		}
		if se.RecapAt == nil {
			t.Fatalf("%s: no recap_at", step.name)
		}
		// recap_at moves with every stored entry or recap (the UI reloads the entries on it), never for the cursor alone.
		moves := step.applied && (step.entry != "" || step.recap != "")
		if moved := !se.RecapAt.Equal(old); moved != moves {
			t.Errorf("%s: recap_at moved %v, want %v", step.name, moved, moves)
		}
		if !se.UpdatedAt.Equal(before.UpdatedAt) || !se.LastActivityAt.Equal(before.LastActivityAt) {
			t.Errorf("%s: a recap touched updated_at or last_activity_at", step.name)
		}
	}
	entries, err := s.RecapEntries(ctx, "s")
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, e := range entries {
		got = append(got, fmt.Sprintf("%d-%d %s", e.FromSeq, e.ToSeq, e.Text))
	}
	if want := []string{"1-5 first", "6-8 second", "11-11 third"}; !slices.Equal(got, want) {
		t.Errorf("entries %v, want %v", got, want)
	}
	if err := s.Delete(ctx, "s"); err != nil {
		t.Fatal(err)
	}
	if entries, err := s.RecapEntries(ctx, "s"); err != nil || entries == nil || len(entries) != 0 {
		t.Errorf("entries after delete %v, %v", entries, err)
	}
}

// ensureWatch is the fake flowd telling ensured on every EnsureSession.
type ensureWatch struct {
	*flowdfake.Fake
	ensured func()
}

func (e ensureWatch) EnsureSession(ctx context.Context, spec flowdproto.SessionSpec) (flowdproto.SessionState, error) {
	e.ensured()
	return e.Fake.EnsureSession(ctx, spec)
}

// overlapHooks sets ProjectReady and BeforeHost so each waits until the other started (the test fails when one waits
// a second): they only both get past that when they run side by side. BeforeHost lingers a moment after that, so a
// caller not waiting for it returns first. done counts the hooks that ended.
func overlapHooks(t *testing.T, svc *Service) (calls, done *atomic.Int32) {
	t.Helper()
	calls, done = &atomic.Int32{}, &atomic.Int32{}
	project, config := make(chan struct{}), make(chan struct{})
	wait := func(other chan struct{}, who string) {
		select {
		case <-other:
		case <-time.After(waittest.HangGuard):
			t.Errorf("%s: the other hook did not start alongside", who)
		}
	}
	svc.ProjectReady = func(_ context.Context, api flowdproto.API, projectID string, _ bool) error {
		defer done.Add(1)
		calls.Add(1)
		if api == nil || projectID != "p1" {
			t.Errorf("ProjectReady(%v, %q)", api, projectID)
		}
		close(project)
		wait(config, "ProjectReady")
		return nil
	}
	svc.BeforeHost = func(_ context.Context, api flowdproto.API, provider string) {
		defer done.Add(1)
		calls.Add(1)
		if api == nil || provider != "claude" {
			t.Errorf("BeforeHost(%v, %q)", api, provider)
		}
		close(config)
		wait(project, "BeforeHost")
		time.Sleep(50 * time.Millisecond)
	}
	return calls, done
}

// A host about to start gets ProjectReady and BeforeHost side by side, both ended before EnsureSession; a message to
// the running host runs neither.
func TestBeforeHost_besideProjectReady(t *testing.T) {
	r := newRig(t)
	var ensures, early atomic.Int32
	calls, done := overlapHooks(t, r.svc)
	r.svc.Sandboxes = &fakeSandboxesAPI{api: ensureWatch{Fake: r.sb.api, ensured: func() {
		ensures.Add(1)
		if done.Load() != 2 {
			early.Add(1)
		}
	}}}
	w := create(t, r, `{"projectId":"p1","repoIds":["r1"],"provider":"claude","model":"m","mode":"auto","title":"t"}`)
	if w.Code != http.StatusCreated {
		t.Fatalf("create: %d %s", w.Code, w.Body)
	}
	if calls.Load() != 2 || done.Load() != 2 {
		t.Fatalf("after create: %d hooks called, %d ended", calls.Load(), done.Load())
	}
	if ensures.Load() == 0 || early.Load() != 0 {
		t.Errorf("EnsureSession %d times, %d of them before both hooks ended", ensures.Load(), early.Load())
	}
	var s apitypes.Session
	_ = json.Unmarshal(w.Body.Bytes(), &s)
	if _, err := r.svc.Command(t.Context(), s.Summary.ID, "m1", event.CmdMessageSend,
		event.MessageSend{MessageID: "m1", Text: "again", Origin: event.MessageOriginUser}); err != nil {
		t.Fatal(err)
	}
	if calls.Load() != 2 {
		t.Errorf("a message to the running host ran the hooks again: %d calls", calls.Load())
	}
}
