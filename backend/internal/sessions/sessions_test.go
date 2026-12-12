package sessions

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/fstest"
	"time"
	"unicode/utf8"

	kitmigrate "github.com/trick77/ship/kit/migrate"
	"github.com/trick77/ship/kit/sqlitex"
	"github.com/trick77/ship/kit/sse"
	"github.com/trick77/ship/kit/waittest"

	"github.com/trick77/flow/internal/apitypes"
	"github.com/trick77/flow/internal/event"
	"github.com/trick77/flow/internal/flowdproto"
	"github.com/trick77/flow/internal/flowdproto/flowdfake"
	"github.com/trick77/flow/internal/layout"
	"github.com/trick77/flow/internal/projects"
	"github.com/trick77/flow/internal/sandboxes"
	"github.com/trick77/flow/internal/store"
)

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
	hub *sse.Hub[apitypes.AppEvent]
}

func newRig(t *testing.T) *rig {
	t.Helper()
	db, err := store.Open(t.Context(), filepath.Join(t.TempDir(), "flow.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	ps := projects.SQL{DB: db}
	if err := ps.Create(t.Context(), projects.Project{ID: "p1", Name: "demo", Dir: "demo-p1"}, []projects.Repo{
		{ID: "r1", FullName: "trick77/toolkit", DefaultBranch: "master"},
		{ID: "r2", FullName: "trick77/ship", DefaultBranch: "main"}}); err != nil {
		t.Fatal(err)
	}
	hub := sse.NewHub[apitypes.AppEvent](sse.HubOptions{})
	t.Cleanup(hub.Close)
	sb := &fakeSandboxes{api: flowdfake.New()}
	return &rig{svc: &Service{Store: SQL{DB: db}, Projects: ps, Sandboxes: sb, Hub: hub, Log: slog.New(slog.DiscardHandler),
		Retry: 10 * time.Millisecond}, sb: sb, hub: hub}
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

// flakyGet fails Get a few times, as a busy or briefly unavailable database does.
type flakyGet struct {
	SQL
	mu    sync.Mutex
	fails int
}

func (f *flakyGet) Get(ctx context.Context, id string) (Session, error) {
	f.mu.Lock()
	if f.fails > 0 {
		f.fails--
		f.mu.Unlock()
		return Session{}, errors.New("database is locked")
	}
	f.mu.Unlock()
	return f.SQL.Get(ctx, id)
}

// A transient store error does not stop following a session: the sidebar status keeps being mirrored. A follower
// that ends frees its place, so Follow can start one again.
func TestFollow_survivesTransientStoreErrors(t *testing.T) {
	r := newRig(t)
	w := create(t, r, `{"projectId":"p1","repoIds":["r1"],"provider":"claude","model":"m","mode":"auto","title":"t"}`)
	var s apitypes.Session
	_ = json.Unmarshal(w.Body.Bytes(), &s)
	flaky := &flakyGet{SQL: r.svc.Store.(SQL), fails: 2}
	r.svc.Store = flaky
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	if err := r.svc.Start(ctx); err != nil {
		t.Fatal(err)
	}
	c, _ := event.NewCommand("m1", s.Summary.ID, event.CmdMessageSend, event.MessageSend{MessageID: "m1", Text: "hi",
		Origin: event.MessageOriginUser})
	if _, err := r.sb.api.Command(ctx, c); err != nil {
		t.Fatal(err)
	}
	waittest.For(t, "status mirrored after transient errors", func() bool {
		se, _ := flaky.SQL.Get(ctx, s.Summary.ID)
		return se.Status == "done"
	})
	cancel() // the follower ends
	waittest.For(t, "the ended follower drops its entry", func() bool {
		r.svc.mu.Lock()
		defer r.svc.mu.Unlock()
		return r.svc.follows[s.Summary.ID] == nil
	})
}

// A follower whose sandbox does not run asks ever more rarely (each look takes the project's lock and asks Incus).
func TestFollow_backsOffWhileTheSandboxIsDown(t *testing.T) {
	r := newRig(t)
	r.svc.Retry = 40 * time.Millisecond
	r.svc.MaxRetry = time.Hour
	if err := r.svc.Store.Create(t.Context(), Session{ID: "s1", ProjectID: "p1", Name: "s1", Provider: "claude",
		Model: "m", Mode: "auto", Branch: "b"}, nil); err != nil {
		t.Fatal(err)
	}
	r.sb.warmErr = sandboxes.ErrNotWarm
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	start := time.Now()
	if err := r.svc.Start(ctx); err != nil {
		t.Fatal(err)
	}
	// Waits of 40, 80, 160, 320, 640, 1280 ms: the seventh look comes after about 2.5 s (a fixed 40 ms: about 250 ms).
	// A lower bound only: slowness cannot fail it.
	waittest.For(t, "seven looks", func() bool { return r.sb.warms.Load() >= 7 })
	if el := time.Since(start); el < 1600*time.Millisecond {
		t.Errorf("seven looks within %s: no backoff", el)
	}
}

// A follower waiting for its sandbox asks at once when the sandbox changes; another app event does not wake it. With an
// hour's wait no later look can be the timer's, so no wall-time bound decides the outcome.
func TestFollow_sandboxChangeWakesTheFollower(t *testing.T) {
	r := newRig(t)
	r.svc.Retry = time.Hour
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
	waittest.For(t, "the first look", func() bool { return r.sb.warms.Load() >= 1 })
	n := r.sb.warms.Load()
	r.hub.Publish(apitypes.AppEvent{Kind: apitypes.AppEventKindProjectUpdated, ProjectID: "p1"})
	time.Sleep(400 * time.Millisecond) // a window for a wrong wake-up, not a sync
	if got := r.sb.warms.Load(); got != n {
		t.Errorf("a project change woke the follower: %d looks, want %d", got, n)
	}
	r.hub.Publish(apitypes.AppEvent{Kind: apitypes.AppEventKindSandboxUpdated, Sandbox: &apitypes.Sandbox{}})
	waittest.For(t, "the sandbox change wakes the follower", func() bool { return r.sb.warms.Load() > n })
}

// A sandbox stopped mid-turn ends every unit without a turn.ended in the log: the follower, finding it stopped,
// ends the mirrored turn (failed, as the host logs it lost on its next start) and announces it. A sandbox that may
// still run (ErrMayRun) proves nothing and changes nothing.
func TestFollow_stoppedSandboxEndsTheTurn(t *testing.T) {
	for _, tc := range []struct {
		warmErr error
		want    string
	}{{sandboxes.ErrNotWarm, "failed"}, {fmt.Errorf("%w (recorded failed)", sandboxes.ErrMayRun), "working"}} {
		r := newRig(t)
		w := create(t, r, `{"projectId":"p1","repoIds":["r1"],"provider":"claude","model":"m","mode":"auto","title":"t"}`)
		var s apitypes.Session
		_ = json.Unmarshal(w.Body.Bytes(), &s)
		id := s.Summary.ID
		if err := r.svc.Store.ApplyMirror(t.Context(), id, Mirror{Status: "working", TurnStarted: true}); err != nil {
			t.Fatal(err)
		}
		r.sb.warmErr = tc.warmErr
		updates, unsub, _ := r.hub.Subscribe("")
		ctx, cancel := context.WithCancel(t.Context())
		if err := r.svc.Start(ctx); err != nil {
			t.Fatal(err)
		}
		var announced *apitypes.SessionSummary
		if tc.want == "failed" {
			announced = waittest.Recv(t, "the ended turn's announcement", updates).Session
		} else {
			select { // nothing to announce: a short look only
			case e := <-updates:
				announced = e.Session
			case <-time.After(300 * time.Millisecond):
			}
		}
		cancel()
		unsub()
		se, _ := r.svc.Store.Get(t.Context(), id)
		if se.Status != tc.want {
			t.Errorf("%v: status %s, want %s", tc.warmErr, se.Status, tc.want)
		}
		if tc.want == "failed" {
			// The row keeps the turn open, as the log is, for CloseLostTurns; the summary shows none running.
			if se.TurnStartedAt == nil || !se.Unseen {
				t.Errorf("turn not kept open or not unseen: %+v", se)
			}
			if announced == nil || announced.Status != apitypes.SessionStatusFailed || announced.TurnStartedAt != nil {
				t.Errorf("announced %+v", announced)
			}
		} else if announced != nil || se.TurnStartedAt == nil {
			t.Errorf("changed on ErrMayRun: %+v, announced %+v", se, announced)
		}
	}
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

// blindList does not see a concurrent creation that has not committed when the name is chosen.
type blindList struct{ SQL }

func (blindList) List(context.Context, ListFilter) ([]Session, error) { return nil, nil }

// Two creations with the same title at once: the one that loses the insert takes the next name, not a 500.
func TestCreate_concurrentSameTitle(t *testing.T) {
	r := newRig(t)
	sq := r.svc.Store.(SQL)
	if err := sq.Create(t.Context(), Session{ID: "other", ProjectID: "p1", Name: "same-title", Provider: "claude",
		Model: "m", Mode: "auto", Branch: "flow/same-title"}, nil); err != nil {
		t.Fatal(err)
	}
	r.svc.Store = blindList{sq}
	w := create(t, r, `{"projectId":"p1","repoIds":["r1"],"provider":"claude","model":"m","mode":"auto","title":"Same title"}`)
	var s apitypes.Session
	_ = json.Unmarshal(w.Body.Bytes(), &s)
	if w.Code != 201 || s.Summary.Branch != "flow/same-title-2" {
		t.Errorf("create racing on a name: %d %s", w.Code, w.Body)
	}
}

// hiding does not see one name, as a concurrent creation that took it after the names were listed.
type hiding struct {
	SQL
	name string
}

func (h hiding) List(ctx context.Context, f ListFilter) ([]Session, error) {
	list, err := h.SQL.List(ctx, f)
	return slices.DeleteFunc(list, func(se Session) bool { return se.Name == h.name }), err
}

// The retry after losing a name continues after the chosen suffix instead of walking the taken names from -2 again.
func TestCreate_raceRetryContinuesAfterTheChosenName(t *testing.T) {
	r := newRig(t)
	sq := r.svc.Store.(SQL)
	for i := 1; i <= 13; i++ {
		name := "fix"
		if i > 1 {
			name = fmt.Sprintf("fix-%d", i)
		}
		if err := sq.Create(t.Context(), Session{ID: "s" + strconv.Itoa(i), ProjectID: "p1", Name: name,
			Provider: "claude", Model: "m", Mode: "auto", Branch: "flow/" + name}, nil); err != nil {
			t.Fatal(err)
		}
	}
	r.svc.Store = hiding{SQL: sq, name: "fix-13"}
	w := create(t, r, `{"projectId":"p1","repoIds":["r1"],"provider":"claude","model":"m","mode":"auto","title":"fix"}`)
	var s apitypes.Session
	_ = json.Unmarshal(w.Body.Bytes(), &s)
	if w.Code != 201 || s.Summary.Branch != "flow/fix-14" {
		t.Errorf("create after losing fix-13: %d %s", w.Code, w.Body)
	}
}

// A session without a repository has no worktree and no branch; its name is unique in its project all the same.
func TestCreate_noRepos(t *testing.T) {
	for name, tc := range map[string]struct {
		project string
		repoIDs []string
	}{
		"nil, project with repositories":      {"p1", nil},
		"empty, project with repositories":    {"p1", []string{}},
		"nil, project without repositories":   {"p2", nil},
		"empty, project without repositories": {"p2", []string{}},
	} {
		t.Run(name, func(t *testing.T) {
			r := newRig(t)
			if err := r.svc.Projects.(projects.SQL).Create(t.Context(),
				projects.Project{ID: "p2", Name: "empty", Dir: "empty-p2"}, nil); err != nil {
				t.Fatal(err)
			}
			for _, want := range []string{"same-title", "same-title-2"} {
				s, err := r.svc.Create(t.Context(), apitypes.SessionCreate{ProjectID: tc.project, RepoIds: tc.repoIDs,
					Provider: "claude", Model: "m", Mode: "auto", Title: "Same title"})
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
				if wts, err := r.svc.Store.Worktrees(t.Context(), se.ID); err != nil || len(wts) != 0 {
					t.Errorf("worktrees %+v %v", wts, err)
				}
				p, err := r.svc.Projects.Get(t.Context(), tc.project)
				if err != nil {
					t.Fatal(err)
				}
				if spec, err := r.svc.Spec(t.Context(), se); err != nil || len(spec.Worktrees) != 0 ||
					spec.ProjectDir != p.Dir {
					t.Errorf("spec %+v %v", spec, err)
				}
			}
		})
	}
}

// A repository the project does not have, or one named twice, is refused.
func TestCreate_invalidRepos(t *testing.T) {
	r := newRig(t)
	for _, ids := range []string{`["rx"]`, `["r1","rx"]`, `["r1","r1"]`} {
		w := create(t, r, `{"projectId":"p1","repoIds":`+ids+`,"provider":"claude","model":"m","mode":"auto"}`)
		if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), `"field":"repoIds"`) {
			t.Errorf("%s: %d %s", ids, w.Code, w.Body)
		}
	}
}

func TestCreate_refusals(t *testing.T) {
	r := newRig(t)
	for body, code := range map[string]int{
		`{"projectId":"p1","repoIds":["r1"],"provider":"x","model":"m","mode":"auto"}`:                                400,
		`{"projectId":"p1","repoIds":["r1"],"provider":"claude","model":"m","mode":"x"}`:                              400,
		`{"projectId":"p1","repoIds":["r1"],"provider":"claude","model":"m","mode":"ask"}`:                            400,
		`{"projectId":"p1","repoIds":["r1"],"provider":"claude","model":"m","mode":"auto","claudeAuth":"apikey"}`:     400,
		`{"projectId":"p1","repoIds":["r1"],"provider":"claude","model":" ","mode":"auto"}`:                           400,
		`{"projectId":"px","repoIds":["r1"],"provider":"claude","model":"m","mode":"auto"}`:                           400,
		`{"projectId":"p1","repoIds":["r1"],"provider":"claude","model":"m","mode":"auto","message":{"clientId":""}}`: 400,
		// Images go with a later message, after their upload.
		`{"projectId":"p1","repoIds":["r1"],"provider":"claude","model":"m","mode":"auto","message":{"clientId":"a","text":"x",
			"attachments":[{"id":"a1","name":"x.png","mediaType":"image/png","size":10}]}}`: 400,
		`nope`: 400,
	} {
		if w := create(t, r, body); w.Code != code {
			t.Errorf("%s: %d %s", body, w.Code, w.Body)
		}
	}
	big, _ := json.Marshal(strings.Repeat(">", 60_000))
	if w := create(t, r, `{"projectId":"p1","repoIds":["r1"],"provider":"claude","model":"m","mode":"auto",
		"message":{"clientId":"c","text":`+string(big)+`}}`); w.Code != 400 {
		t.Errorf("first message over the encoded limit: %d", w.Code)
	}
	// The removed modes are refused like any unknown one, on the field.
	for _, mode := range []string{"accept_edits", "full_access"} {
		w := create(t, r, `{"projectId":"p1","repoIds":["r1"],"provider":"claude","model":"m","mode":"`+mode+`"}`)
		if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), `"code":"invalid_request"`) ||
			!strings.Contains(w.Body.String(), `"field":"mode"`) {
			t.Errorf("mode %s: %d %s", mode, w.Code, w.Body)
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
	r.sb.err = nil
	if w := create(t, r, `{"projectId":"p1","repoIds":["r1"],"provider":"claude","model":"m","mode":"auto","title":"t",
		"message":{"clientId":"c","text":"x"}}`); w.Code != 201 {
		t.Errorf("after recovery: %d", w.Code)
	}
}

func TestCreate_failedFirstMessageRemovesTheSession(t *testing.T) {
	r := newRig(t)
	f := &failingCommand{Fake: r.sb.api}
	r.svc.Sandboxes = &fakeSandboxesAPI{api: f}
	if w := create(t, r, `{"projectId":"p1","repoIds":["r1"],"provider":"claude","model":"m","mode":"auto",
		"message":{"clientId":"c","text":"x"}}`); w.Code != 503 {
		t.Errorf("failing first message: %d %s", w.Code, w.Body)
	}
	if list, _ := r.svc.Store.List(t.Context(), ListFilter{}); len(list) != 0 {
		t.Errorf("failed first message left %d sessions", len(list))
	}
	if f.stopped != 1 {
		t.Errorf("host stopped %d times, want once", f.stopped)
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

// A sandbox that answers the session cannot start for lack of a provider key is not a sandbox that is down: the
// browser gets provider_unavailable, and the half-made session is undone as after any other failed start.
func TestCreate_providerUnavailableIsNotASandboxFailure(t *testing.T) {
	r := newRig(t)
	f := &unavailableEnsure{failingCommand: failingCommand{Fake: r.sb.api}}
	r.svc.Sandboxes = &fakeSandboxesAPI{api: f}
	w := create(t, r, `{"projectId":"p1","repoIds":["r1"],"provider":"opencode","model":"m","mode":"auto"}`)
	var e apitypes.Error
	_ = json.Unmarshal(w.Body.Bytes(), &e)
	if e.Code != apitypes.ErrorCodeProviderUnavailable || w.Code != e.Code.Status() {
		t.Errorf("no provider key: %d %s, want provider_unavailable", w.Code, w.Body)
	}
	if list, _ := r.svc.Store.List(t.Context(), ListFilter{}); len(list) != 0 {
		t.Errorf("failed provider start left %d sessions", len(list))
	}
	if f.stopped != 1 || !f.removed {
		t.Errorf("session stopped %d times (remove %v), want once with remove", f.stopped, f.removed)
	}
}

// A command the host refuses as invalid (an event it cannot write) reaches the client as invalid_request, not as an
// unavailable sandbox.
func TestCommand_hostRefusalIsInvalid(t *testing.T) {
	r := newRig(t)
	w := create(t, r, `{"projectId":"p1","repoIds":["r1"],"provider":"claude","model":"m","mode":"auto","title":"t"}`)
	var s apitypes.Session
	_ = json.Unmarshal(w.Body.Bytes(), &s)
	r.svc.Sandboxes = &fakeSandboxesAPI{api: refusing{r.sb.api}}
	_, err := r.svc.Command(t.Context(), s.Summary.ID, "c", event.CmdTurnInterrupt, event.TurnInterrupt{})
	var ae *apitypes.Error
	if !errors.As(err, &ae) || ae.Code != apitypes.ErrorCodeInvalidRequest {
		t.Errorf("refused command: %v", err)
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
	// 5 at the limit fit MaxAttachmentsTotal, 6 do not.
	sized := func(atts []apitypes.Attachment, size int64) []apitypes.Attachment {
		for i := range atts {
			atts[i].Size = size
		}
		return atts
	}
	for name, c := range map[string]struct {
		atts []apitypes.Attachment
		want bool
	}{
		"none":         {nil, true},
		"one":          {[]apitypes.Attachment{ok}, true},
		"no name":      {with(func(a *apitypes.Attachment) { a.Name = "" }), true},
		"ten":          {many(flowdproto.MaxAttachments), true},
		"eleven":       {many(flowdproto.MaxAttachments + 1), false},
		"duplicate":    {[]apitypes.Attachment{ok, ok}, false},
		"bad id":       {with(func(a *apitypes.Attachment) { a.ID = "../x" }), false},
		"empty id":     {with(func(a *apitypes.Attachment) { a.ID = "" }), false},
		"long name":    {with(func(a *apitypes.Attachment) { a.Name = strings.Repeat("a", 256) }), false},
		"bad utf-8":    {with(func(a *apitypes.Attachment) { a.Name = "\xff.png" }), false},
		"control":      {with(func(a *apitypes.Attachment) { a.Name = "a\x00.png" }), false},
		"svg":          {with(func(a *apitypes.Attachment) { a.MediaType = "image/svg+xml" }), false},
		"empty":        {with(func(a *apitypes.Attachment) { a.Size = 0 }), false},
		"too large":    {with(func(a *apitypes.Attachment) { a.Size = flowdproto.MaxAttachment + 1 }), false},
		"largest":      {with(func(a *apitypes.Attachment) { a.Size = flowdproto.MaxAttachment }), true},
		"webp":         {with(func(a *apitypes.Attachment) { a.MediaType = "image/webp" }), true},
		"type casing":  {with(func(a *apitypes.Attachment) { a.MediaType = "image/PNG" }), false},
		"name 255 max": {with(func(a *apitypes.Attachment) { a.Name = strings.Repeat("a", 255) }), true},
		"total max":    {sized(many(5), flowdproto.MaxAttachment), true},
		"total over":   {sized(many(6), flowdproto.MaxAttachment), false},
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
	flaky.fails = 3
	_, err = r.svc.PutAttachment(t.Context(), s.Summary.ID, "a3", png)
	if !errors.As(err, &ae) || ae.Code != apitypes.ErrorCodeSandboxUnavailable {
		t.Errorf("unavailable twice: %v", err)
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

type refusing struct{ *flowdfake.Fake }

func (refusing) Command(context.Context, event.Command) (flowdproto.CommandResult, error) {
	return flowdproto.CommandResult{}, flowdproto.ErrInvalid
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

// unavailableEnsure is a host that made the session's worktrees and then refused it for a provider it cannot run.
type unavailableEnsure struct {
	failingCommand
	removed bool
}

func (f *unavailableEnsure) EnsureSession(ctx context.Context, s flowdproto.SessionSpec) (flowdproto.SessionState, error) {
	_, _ = f.Fake.EnsureSession(ctx, s)
	return flowdproto.SessionState{}, flowdproto.ErrProviderUnavailable
}

func (f *unavailableEnsure) StopSession(ctx context.Context, id string, remove bool) error {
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
	if n := f.sends.Load(); n != 0 {
		t.Errorf("held create sent %d messages", n)
	}
	// A repeat with the same clientId answers the same session, still without a send.
	w = create(t, r, held)
	var again apitypes.Session
	_ = json.Unmarshal(w.Body.Bytes(), &again)
	if w.Code != http.StatusCreated || again.Summary.ID != s.Summary.ID {
		t.Errorf("repeat: %d %s, want %s", w.Code, again.Summary.ID, s.Summary.ID)
	}
	if n := f.sends.Load(); n != 0 {
		t.Errorf("repeated held create sent %d messages", n)
	}
	// holdMessage names a message to hold: without one it is refused.
	if w := create(t, r, `{"projectId":"p1","repoIds":["r1"],"provider":"claude","model":"m","mode":"auto","title":"t",
		"holdMessage":true}`); w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), "holdMessage") {
		t.Errorf("holdMessage without message: %d %s", w.Code, w.Body)
	}
	// Without the flag the first message is sent as before.
	if w := create(t, r, `{"projectId":"p1","repoIds":["r1"],"provider":"claude","model":"m","mode":"auto",
		"message":{"clientId":"s1","text":"Send this"}}`); w.Code != http.StatusCreated {
		t.Fatalf("create: %d %s", w.Code, w.Body)
	}
	if n := f.sends.Load(); n != 1 {
		t.Errorf("create without holdMessage sent %d messages, want 1", n)
	}
	if list, _ := r.svc.Store.List(t.Context(), ListFilter{}); len(list) != 2 {
		t.Errorf("%d sessions, want 2", len(list))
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

func TestCreate_titleCutOnARune(t *testing.T) {
	r := newRig(t)
	title := strings.Repeat("a", 79) + "äöü and more"
	w := create(t, r, `{"projectId":"p1","repoIds":["r1"],"provider":"claude","model":"m","mode":"auto","title":"`+title+`"}`)
	var s apitypes.Session
	_ = json.Unmarshal(w.Body.Bytes(), &s)
	if !utf8.ValidString(s.Summary.Title) || len(s.Summary.Title) > 80 || !strings.HasPrefix(title, s.Summary.Title) {
		t.Errorf("title %q (%d bytes, valid %v)", s.Summary.Title, len(s.Summary.Title), utf8.ValidString(s.Summary.Title))
	}
}

// The orchestrated composition in place of a model: the session runs on the orchestrator's model and effort under
// the role orchestrator, and the host's spec carries the resolved model, never the composition's id. A plain session
// is standard; an effort with the composition, or the composition on OpenCode, is refused.
func TestCreate_orchestrated(t *testing.T) {
	r := newRig(t)
	w := create(t, r, `{"projectId":"p1","repoIds":["r1"],"provider":"claude","model":"orchestrated","mode":"auto","title":"o"}`)
	if w.Code != http.StatusCreated {
		t.Fatalf("create: %d %s", w.Code, w.Body)
	}
	var s apitypes.Session
	_ = json.Unmarshal(w.Body.Bytes(), &s)
	if s.Summary.Model != "claude-fable-5-2" || s.Summary.Effort != apitypes.EffortMedium ||
		s.Summary.Role != apitypes.SessionRoleOrchestrator {
		t.Errorf("summary %+v", s.Summary)
	}
	if se, _ := r.svc.Store.Get(t.Context(), s.Summary.ID); se.Model != "claude-fable-5-2" || se.Effort != "medium" ||
		se.Role != "orchestrator" {
		t.Errorf("row %+v", se)
	}
	spec, ok := r.sb.api.Spec(s.Summary.ID)
	if !ok || spec.Model != "claude-fable-5-2" || spec.Effort != event.EffortMedium {
		t.Errorf("spec %+v (found %v)", spec, ok)
	}

	w = create(t, r, `{"projectId":"p1","repoIds":["r1"],"provider":"claude","model":"m","mode":"auto","title":"plain"}`)
	_ = json.Unmarshal(w.Body.Bytes(), &s)
	if w.Code != http.StatusCreated || s.Summary.Role != apitypes.SessionRoleStandard {
		t.Errorf("plain session: %d %+v", w.Code, s.Summary)
	}

	// An orchestrator starts in plan whatever mode was asked for; a plain session keeps its own.
	w = create(t, r, `{"projectId":"p1","repoIds":["r1"],"provider":"claude","model":"orchestrated","mode":"auto",
		"title":"o-mode"}`)
	_ = json.Unmarshal(w.Body.Bytes(), &s)
	if w.Code != http.StatusCreated || s.Summary.Mode != apitypes.PermissionModePlan {
		t.Errorf("orchestrator mode: %d %+v", w.Code, s.Summary)
	}
	if spec, ok := r.sb.api.Spec(s.Summary.ID); !ok || spec.Mode != event.PermissionModePlan {
		t.Errorf("orchestrator spec mode %+v (found %v)", spec, ok)
	}
	w = create(t, r, `{"projectId":"p1","repoIds":["r1"],"provider":"claude","model":"m","mode":"auto",
		"title":"plain-mode"}`)
	_ = json.Unmarshal(w.Body.Bytes(), &s)
	if w.Code != http.StatusCreated || s.Summary.Mode != apitypes.PermissionModeAuto {
		t.Errorf("plain mode: %d %+v", w.Code, s.Summary)
	}
	if spec, ok := r.sb.api.Spec(s.Summary.ID); !ok || spec.Mode != event.PermissionModeAuto {
		t.Errorf("plain spec mode %+v (found %v)", spec, ok)
	}

	// An effort that asks for no other one: default (a picker's "nothing chosen") or the composition's own.
	for _, effort := range []string{"default", "medium"} {
		w := create(t, r, `{"projectId":"p1","repoIds":["r1"],"provider":"claude","model":"orchestrated","mode":"auto",
			"title":"o-`+effort+`","effort":"`+effort+`"}`)
		_ = json.Unmarshal(w.Body.Bytes(), &s)
		if w.Code != http.StatusCreated || s.Summary.Effort != apitypes.EffortMedium ||
			s.Summary.Role != apitypes.SessionRoleOrchestrator {
			t.Errorf("effort %s: %d %+v", effort, w.Code, s.Summary)
		}
	}

	for body, field := range map[string]string{
		`{"projectId":"p1","repoIds":["r1"],"provider":"claude","model":"orchestrated","mode":"auto","effort":"high"}`: "effort",
		`{"projectId":"p1","repoIds":["r1"],"provider":"opencode","model":"orchestrated","mode":"auto"}`:               "model",
	} {
		if w := create(t, r, body); w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), `"field":"`+field+`"`) {
			t.Errorf("%s: %d %s", body, w.Code, w.Body)
		}
	}
}

func TestCommandAndHost(t *testing.T) {
	r := newRig(t)
	w := create(t, r, `{"projectId":"p1","repoIds":["r1"],"provider":"claude","model":"m","mode":"auto","title":"t"}`)
	var s apitypes.Session
	_ = json.Unmarshal(w.Body.Bytes(), &s)
	ctx := t.Context()
	if _, err := r.svc.Command(ctx, s.Summary.ID, "r1", event.CmdPermissionReply,
		event.PermissionReply{RequestID: "x", Decision: "allow_once"}); err != nil {
		t.Errorf("reply on the fake (it ignores unknown requests): %v", err)
	}
	if _, err := r.svc.Command(ctx, "nope", "c", event.CmdTurnInterrupt, event.TurnInterrupt{}); !errors.Is(err, ErrNotFound) {
		t.Errorf("unknown session: %v", err)
	}
	if err := r.svc.Store.Archive(ctx, s.Summary.ID, false); err != nil {
		t.Fatal(err)
	}
	var ae *apitypes.Error
	if _, err := r.svc.Host(ctx, s.Summary.ID); !errors.As(err, &ae) || ae.Code != apitypes.ErrorCodeSessionArchived {
		t.Errorf("archived: %v", err)
	}
}

// BeforeHost runs once when a session's host starts (its create), with the session's provider, and not for a
// message to the running host.
func TestBeforeHost_onlyForAHostNotRunning(t *testing.T) {
	r := newRig(t)
	var calls []string
	r.svc.BeforeHost = func(_ context.Context, api flowdproto.API, provider string) {
		if api == nil {
			t.Error("BeforeHost without a flowd")
		}
		calls = append(calls, provider)
	}
	w := create(t, r, `{"projectId":"p1","repoIds":["r1"],"provider":"claude","model":"m","mode":"auto","title":"t"}`)
	if w.Code != http.StatusCreated {
		t.Fatalf("create: %d %s", w.Code, w.Body)
	}
	if !slices.Equal(calls, []string{"claude"}) {
		t.Fatalf("after create: %q", calls)
	}
	var s apitypes.Session
	_ = json.Unmarshal(w.Body.Bytes(), &s)
	if _, err := r.svc.Command(t.Context(), s.Summary.ID, "m1", event.CmdMessageSend,
		event.MessageSend{MessageID: "m1", Text: "again", Origin: event.MessageOriginUser}); err != nil {
		t.Fatal(err)
	}
	if len(calls) != 1 {
		t.Errorf("a message to the running host ran BeforeHost again: %q", calls)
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
// a second): they only both get past that when they run side by side. ProjectReady answers projectErr; BeforeHost
// lingers a moment after that, so a caller not waiting for it returns first. done counts the hooks that ended.
func overlapHooks(t *testing.T, svc *Service, projectErr error) (calls, done *atomic.Int32) {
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
		return projectErr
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
	calls, done := overlapHooks(t, r.svc, nil)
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

// A start logs one line with each step's time; a message to the running host logs none.
func TestEnsureHost_logsAStartsSteps(t *testing.T) {
	r := newRig(t)
	buf := &lockedBuffer{}
	r.svc.Log = slog.New(slog.NewTextHandler(buf, nil))
	overlapHooks(t, r.svc, nil)
	w := create(t, r, `{"projectId":"p1","repoIds":["r1"],"provider":"claude","model":"m","mode":"auto","title":"t"}`)
	if w.Code != http.StatusCreated {
		t.Fatalf("create: %d %s", w.Code, w.Body)
	}
	var s apitypes.Session
	_ = json.Unmarshal(w.Body.Bytes(), &s)
	var lines []string
	for l := range strings.Lines(buf.String()) {
		if strings.Contains(l, `msg="host started"`) {
			lines = append(lines, l)
		}
	}
	if len(lines) != 1 {
		t.Fatalf("%d host started lines after create:\n%s", len(lines), buf)
	}
	if !strings.Contains(lines[0], " session="+s.Summary.ID+" ") || !strings.Contains(lines[0], " reason=") {
		t.Errorf("line without session or reason: %s", lines[0])
	}
	for _, k := range []string{"sandbox_ms", "spec_ms", "project_ms", "config_ms", "session_ms", "total_ms"} {
		v, ok := attr(lines[0], k)
		if _, err := strconv.Atoi(v); !ok || err != nil {
			t.Errorf("%s: %q in %s", k, v, lines[0])
		}
	}
	if v, _ := attr(lines[0], "config_ms"); v == "0" {
		t.Errorf("config_ms 0, BeforeHost lingers 50ms: %s", lines[0])
	}
	if _, err := r.svc.Command(t.Context(), s.Summary.ID, "m1", event.CmdMessageSend,
		event.MessageSend{MessageID: "m1", Text: "again", Origin: event.MessageOriginUser}); err != nil {
		t.Fatal(err)
	}
	if n := strings.Count(buf.String(), `msg="host started"`); n != 1 {
		t.Errorf("a message to the running host logged a start: %d lines", n)
	}
}

// attr is the value of key in a text log line.
func attr(line, key string) (string, bool) {
	for f := range strings.FieldsSeq(line) {
		if v, ok := strings.CutPrefix(f, key+"="); ok {
			return v, true
		}
	}
	return "", false
}

// A failed ProjectReady fails the start with its error, after BeforeHost ended too, and EnsureSession never runs.
func TestProjectReady_failureWaitsForBeforeHost(t *testing.T) {
	r := newRig(t)
	var ensures atomic.Int32
	_, done := overlapHooks(t, r.svc, apitypes.Fail(apitypes.ErrorCodeProjectSetupFailed, "setup.sh exited 1"))
	r.svc.Sandboxes = &fakeSandboxesAPI{api: ensureWatch{Fake: r.sb.api, ensured: func() { ensures.Add(1) }}}
	w := create(t, r, `{"projectId":"p1","repoIds":["r1"],"provider":"claude","model":"m","mode":"auto","title":"t"}`)
	if w.Code == http.StatusCreated || !strings.Contains(w.Body.String(), string(apitypes.ErrorCodeProjectSetupFailed)) {
		t.Fatalf("create: %d %s", w.Code, w.Body)
	}
	if done.Load() != 2 {
		t.Errorf("the start failed with %d of 2 hooks ended", done.Load())
	}
	if ensures.Load() != 0 {
		t.Errorf("EnsureSession ran %d times after ProjectReady failed", ensures.Load())
	}
}

// A failed ProjectReady cancels BeforeHost's context: the start fails without waiting out the config sync, and
// BeforeHost has returned by then.
func TestProjectReady_failureCancelsBeforeHost(t *testing.T) {
	r := newRig(t)
	var returned atomic.Bool
	started := make(chan struct{})
	r.svc.BeforeHost = func(ctx context.Context, _ flowdproto.API, _ string) {
		defer returned.Store(true)
		close(started)
		select {
		case <-ctx.Done():
		case <-time.After(waittest.HangGuard):
			t.Error("BeforeHost's context was not cancelled")
		}
	}
	r.svc.ProjectReady = func(context.Context, flowdproto.API, string, bool) error {
		<-started
		return apitypes.Fail(apitypes.ErrorCodeProjectSetupFailed, "setup.sh exited 1")
	}
	t0 := time.Now()
	w := create(t, r, `{"projectId":"p1","repoIds":["r1"],"provider":"claude","model":"m","mode":"auto","title":"t"}`)
	if w.Code == http.StatusCreated || !strings.Contains(w.Body.String(), string(apitypes.ErrorCodeProjectSetupFailed)) {
		t.Fatalf("create: %d %s", w.Code, w.Body)
	}
	if d := time.Since(t0); d > 30*time.Second {
		t.Errorf("the failed start took %s", d)
	}
	if !returned.Load() {
		t.Error("the start failed before BeforeHost returned")
	}
}

// ProjectReady hears a first start as none and a later start of the same session, once its worktrees exist, as a
// resume.
func TestProjectReady_resume(t *testing.T) {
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
	if err := r.sb.api.StopSession(t.Context(), s.Summary.ID, false); err != nil {
		t.Fatal(err)
	}
	if _, err := r.svc.Host(t.Context(), s.Summary.ID); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	defer mu.Unlock()
	if !slices.Equal(resumes, []bool{false, true}) {
		t.Errorf("resume flags %v, want [false true]", resumes)
	}
}

// unreachable is a flowd that stopped behind Flow's back.
type unreachable struct{ *flowdfake.Fake }

func (unreachable) Session(context.Context, string) (flowdproto.SessionState, error) {
	return flowdproto.SessionState{}, flowdproto.ErrUnavailable
}

func (unreachable) EnsureSession(context.Context, flowdproto.SessionSpec) (flowdproto.SessionState, error) {
	return flowdproto.SessionState{}, flowdproto.ErrUnavailable
}

// staleSandboxes hands out the unreachable flowd until it is forgotten, then the live one.
type staleSandboxes struct {
	*fakeSandboxes
	dead   flowdproto.API
	forgot bool
}

func (f *staleSandboxes) Ensure(ctx context.Context) (flowdproto.API, error) {
	if !f.forgot {
		return f.dead, nil
	}
	return f.fakeSandboxes.Ensure(ctx)
}

func (f *staleSandboxes) Forget() {
	f.forgot = true
	f.fakeSandboxes.Forget()
}

// A cached flowd that does not answer gets no BeforeHost (whose sync would wait out its bound there): it runs once,
// on the fresh flowd the retry gets.
func TestBeforeHost_skipsAnUnreachableFlowd(t *testing.T) {
	r := newRig(t)
	r.svc.Sandboxes = &staleSandboxes{fakeSandboxes: r.sb, dead: unreachable{r.sb.api}}
	var got []flowdproto.API
	r.svc.BeforeHost = func(_ context.Context, api flowdproto.API, _ string) { got = append(got, api) }
	t0 := time.Now()
	w := create(t, r, `{"projectId":"p1","repoIds":["r1"],"provider":"claude","model":"m","mode":"auto","title":"t"}`)
	if w.Code != http.StatusCreated {
		t.Fatalf("create: %d %s", w.Code, w.Body)
	}
	if len(got) != 1 || got[0] != flowdproto.API(r.sb.api) {
		t.Errorf("BeforeHost ran on %v, want once on the fresh flowd", got)
	}
	if d := time.Since(t0); d > 30*time.Second {
		t.Errorf("create took %s", d)
	}
}

func TestSlug(t *testing.T) {
	for in, want := range map[string]string{"": "session", "Fix: the flaky test!": "fix-the-flaky-test",
		strings.Repeat("word ", 20):                  "word-word-word-word-word-word-word-word",
		strings.Repeat("x", 50):                      strings.Repeat("x", 40),
		"Der Branchname im Sidebar ist überflüssig":  "der-branchname-im-sidebar-ist",
		"Überflüssige Grösse, Straße":                "ueberfluessige-groesse-strasse",
		"ÄÖÜ äöü":                                    "aeoeue-aeoeue",
		"Café crème à la façon Łódź":                 "cafe-creme-a-la-facon-lodz",
		"Ein sehr langer Titel über Schlüsselwörter": "ein-sehr-langer-titel-ueber",
		"日本語":                                 "session",
		"U\u0308berflu\u0308ssig, cafe\u0301": "ueberfluessig-cafe"} {
		if got := Slug(in); got != want {
			t.Errorf("Slug(%q) = %q", in, got)
		}
	}
}

// status_at is the time of the event that changed the status, not of the mirror: a follower catching up after a
// restart must not date every status to its catch-up. The same status again keeps the first time.
func TestSQL_statusAtIsTheEventsTime(t *testing.T) {
	r := newRig(t)
	s := r.svc.Store.(SQL)
	ctx := t.Context()
	if err := s.Create(ctx, Session{ID: "s", ProjectID: "p1", Name: "s", Provider: "claude", Model: "m", Mode: "auto",
		Branch: "b"}, nil); err != nil {
		t.Fatal(err)
	}
	at := time.Date(2026, 11, 20, 9, 30, 0, 0, time.UTC)
	if err := s.ApplyMirror(ctx, "s", Mirror{LastSeq: 4, Status: "working", At: at}); err != nil {
		t.Fatal(err)
	}
	if err := s.ApplyMirror(ctx, "s", Mirror{LastSeq: 5, Status: "working", At: at.Add(time.Minute)}); err != nil {
		t.Fatal(err)
	}
	se, _ := s.Get(ctx, "s")
	if !se.StatusAt.Equal(at) || se.Status != "working" {
		t.Errorf("status %s at %s, want working at %s", se.Status, se.StatusAt, at)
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
		s.Archive(ctx, "x", false), s.CleanedUp(ctx, "x"), s.UpdateWorktree(ctx, Worktree{ID: "x"})} {
		if !errors.Is(err, ErrNotFound) {
			t.Errorf("missing row: %v", err)
		}
	}
	if err := s.Archive(ctx, "c", true); err != nil {
		t.Fatal(err)
	}
	if list, _ := s.List(ctx, ListFilter{Archived: true}); len(list) != 1 {
		t.Errorf("archived list %d", len(list))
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

// turn_end_seq follows the mirrored turn.ended and never moves back; a turn cut off by a stop (no seq) leaves it.
func TestSQL_turnEndSeq(t *testing.T) {
	r := newRig(t)
	s := r.svc.Store.(SQL)
	ctx := t.Context()
	if err := s.Create(ctx, Session{ID: "s", ProjectID: "p1", Name: "s", Provider: "claude", Model: "m", Mode: "auto",
		Branch: "b"}, nil); err != nil {
		t.Fatal(err)
	}
	for _, step := range []struct {
		name string
		m    Mirror
		want int64
	}{
		{"turn ended", Mirror{LastSeq: 7, TurnEnded: true}, 7},
		{"older turn end", Mirror{LastSeq: 5, TurnEnded: true}, 7},
		{"stopped turn", Mirror{Status: "failed", TurnEnded: true, Unseen: true}, 7},
		{"no turn end", Mirror{LastSeq: 9, Status: "working"}, 7},
	} {
		if err := s.ApplyMirror(ctx, "s", step.m); err != nil {
			t.Fatal(err)
		}
		if se, _ := s.Get(ctx, "s"); se.TurnEndSeq != step.want {
			t.Errorf("%s: turn_end_seq %d, want %d", step.name, se.TurnEndSeq, step.want)
		}
	}
}

// Archive opens the final recap pass and moves the cursor back to 0 only for a row without a recap (which has no
// entries); the row is due until CloseRecap, then never. A late mirror on the archived row leaves turn_end_seq.
func TestSQL_archiveRecap(t *testing.T) {
	r := newRig(t)
	s := r.svc.Store.(SQL)
	ctx := t.Context()
	for _, id := range []string{"recapped", "short"} {
		if err := s.Create(ctx, Session{ID: id, ProjectID: "p1", Name: id, Provider: "claude", Model: "m",
			Mode: "auto", Branch: "b"}, nil); err != nil {
			t.Fatal(err)
		}
		if err := s.ApplyMirror(ctx, id, Mirror{LastSeq: 5, Status: "idle", TurnEnded: true}); err != nil {
			t.Fatal(err)
		}
	}
	if ok, err := s.AddRecap(ctx, "recapped", false, 0, 5, 5, "entry", "recap", time.Now()); !ok || err != nil {
		t.Fatal(ok, err)
	}
	// A stage too short for an entry: the cursor moved, nothing stored.
	if ok, err := s.AddRecap(ctx, "short", false, 0, 5, 5, "", "", time.Now()); !ok || err != nil {
		t.Fatal(ok, err)
	}
	if es, err := s.RecapEntries(ctx, "short"); err != nil || len(es) != 0 {
		t.Fatalf("a row without a recap holds entries: %v %v", es, err)
	}
	for _, id := range []string{"recapped", "short"} {
		if err := s.Archive(ctx, id, false); err != nil {
			t.Fatal(err)
		}
	}
	for id, want := range map[string]int64{"recapped": 5, "short": 0} {
		if se, _ := s.Get(ctx, id); se.RecapSeq != want || se.RecapClosed || se.TurnEndSeq != 5 {
			t.Errorf("%s: cursor %d (want %d), closed %v, turn_end_seq %d", id, se.RecapSeq, want, se.RecapClosed,
				se.TurnEndSeq)
		}
	}
	dueIDs := func() []string {
		t.Helper()
		due, err := s.RecapDue(ctx, time.Now().Add(-time.Hour), time.Now().Add(-time.Hour))
		if err != nil {
			t.Fatal(err)
		}
		var ids []string
		for _, se := range due {
			ids = append(ids, se.ID)
		}
		slices.Sort(ids)
		return ids
	}
	if ids := dueIDs(); !slices.Equal(ids, []string{"recapped", "short"}) {
		t.Errorf("due after the archive %v", ids)
	}
	if err := s.CloseRecap(ctx, "recapped"); err != nil {
		t.Fatal(err)
	}
	if err := s.ApplyMirror(ctx, "recapped", Mirror{LastSeq: 9, Status: "idle", TurnEnded: true}); err != nil {
		t.Fatal(err)
	}
	if se, _ := s.Get(ctx, "recapped"); !se.RecapClosed || se.TurnEndSeq != 5 || se.LastSeq != 9 {
		t.Errorf("closed %v, turn_end_seq %d, last_seq %d", se.RecapClosed, se.TurnEndSeq, se.LastSeq)
	}
	if ids := dueIDs(); !slices.Equal(ids, []string{"short"}) {
		t.Errorf("due after the close %v", ids)
	}
	if err := s.CloseRecap(ctx, "nope"); !errors.Is(err, ErrNotFound) {
		t.Errorf("close of an unknown session: %v", err)
	}
	// A run that saw the row live writes nothing once it is archived; one that saw it archived does.
	for _, entry := range []string{"", "entry"} {
		if ok, err := s.AddRecap(ctx, "short", false, 0, 5, 5, entry, entry, time.Now()); ok || err != nil {
			t.Errorf("live run after the archive, entry %q: applied %v %v", entry, ok, err)
		}
	}
	if se, _ := s.Get(ctx, "short"); se.RecapSeq != 0 || se.Recap != "" {
		t.Errorf("live run moved the cursor to %d, recap %q", se.RecapSeq, se.Recap)
	}
	if ok, err := s.AddRecap(ctx, "short", true, 0, 5, 5, "entry", "recap", time.Now()); !ok || err != nil {
		t.Errorf("final pass: applied %v %v", ok, err)
	}
}

// Migration 0031 closes the final pass of every session archived before it with nothing left due: those are never
// recapped. One archived while its turns were still due keeps it open, and so does a live row.
func TestMigration0031_closesArchivedRows(t *testing.T) {
	path := filepath.Join(t.TempDir(), "flow.db")
	db, err := sql.Open("sqlite3", sqlitex.DSN(path, "_txlock=immediate"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	names, err := fs.Glob(store.Migrations(), "*.sql")
	if err != nil {
		t.Fatal(err)
	}
	before := fstest.MapFS{}
	for _, name := range names {
		if name < "0031" {
			data, err := fs.ReadFile(store.Migrations(), name)
			if err != nil {
				t.Fatal(err)
			}
			before[name] = &fstest.MapFile{Data: data}
		}
	}
	ctx := t.Context()
	if _, err := kitmigrate.Up(ctx, db, before,
		kitmigrate.Options{Dialect: kitmigrate.SQLite, Log: slog.New(slog.DiscardHandler)}); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx,
		`INSERT INTO projects (id, name, dir) VALUES ('p1', 'demo', 'demo-p1')`); err != nil {
		t.Fatal(err)
	}
	// Rows as the schema before 0031 takes them: Create writes columns of later migrations.
	for _, id := range []string{"live", "archived", "pending"} {
		if _, err := db.ExecContext(ctx, `INSERT INTO sessions (id, project_id, name, provider, model, mode, branch)
			VALUES (?, 'p1', ?, 'claude', 'm', 'auto', 'b')`, id, id); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := db.ExecContext(ctx, `UPDATE sessions SET archived_at = ?, turn_end_seq = 5, recap_seq = 5
		WHERE id = 'archived'`, store.Format(time.Now())); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, `UPDATE sessions SET archived_at = ?, turn_end_seq = 7, recap_seq = 5
		WHERE id = 'pending'`, store.Format(time.Now())); err != nil {
		t.Fatal(err)
	}
	_ = db.Close()
	migrated, err := store.Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = migrated.Close() }()
	for id, want := range map[string]bool{"live": false, "archived": true, "pending": false} {
		if se, err := (SQL{DB: migrated}).Get(ctx, id); err != nil || se.RecapClosed != want {
			t.Errorf("%s: closed %v, want %v (%v)", id, se.RecapClosed, want, err)
		}
	}
}

func TestSQL_recapDue(t *testing.T) {
	r := newRig(t)
	s := r.svc.Store.(SQL)
	ctx := t.Context()
	quiet := time.Date(2026, 11, 20, 9, 0, 0, 0, time.UTC)
	for _, c := range []struct {
		id      string
		at      time.Duration // last activity relative to quiet
		end     int64         // seq of the turn.ended, 0: none
		start   bool          // a turn runs again
		recap   bool          // recapped up to the turn's end
		archive bool
		close   bool // the archived row's final pass is done
	}{
		{id: "quiet", at: -2 * time.Hour, end: 5},
		{id: "edge", at: 0, end: 4},
		{id: "active", at: time.Minute, end: 5},
		{id: "running", at: -3 * time.Hour, end: 5, start: true},
		{id: "recapped", at: -time.Hour, end: 5, recap: true},
		{id: "never", at: -5 * time.Hour},
		// Archived: due by the open final pass, its activity not counted.
		{id: "archived", at: time.Hour, end: 5, archive: true},
		{id: "oldest", at: -4 * time.Hour, end: 3},
		// A turn a sandbox stop cut off keeps turn_started_at; the archive leaves it, the open final pass is due.
		{id: "cut off", at: 2 * time.Hour, end: 5, start: true, archive: true},
		// An archived row is due by its open final pass alone, whatever its seqs.
		{id: "archived empty", at: 3 * time.Hour, archive: true},
		{id: "archived recapped", at: 4 * time.Hour, end: 5, recap: true, archive: true},
		{id: "closed", at: 5 * time.Hour, end: 5, archive: true, close: true},
	} {
		if err := s.Create(ctx, Session{ID: c.id, ProjectID: "p1", Name: c.id, Provider: "claude", Model: "m",
			Mode: "auto", Branch: "b"}, nil); err != nil {
			t.Fatal(err)
		}
		m := Mirror{LastSeq: c.end, At: quiet.Add(c.at), Status: "working"}
		if c.end > 0 {
			m = Mirror{LastSeq: c.end, At: quiet.Add(c.at), Status: "idle", TurnEnded: true}
		}
		if err := s.ApplyMirror(ctx, c.id, m); err != nil {
			t.Fatal(err)
		}
		if c.start {
			if err := s.ApplyMirror(ctx, c.id, Mirror{LastSeq: c.end + 1, At: quiet.Add(c.at), Status: "working",
				TurnStarted: true}); err != nil {
				t.Fatal(err)
			}
		}
		if c.recap {
			if ok, err := s.AddRecap(ctx, c.id, false, 0, c.end, c.end, "entry", "recap", quiet); !ok || err != nil {
				t.Fatalf("recap %s: %v %v", c.id, ok, err)
			}
		}
		if c.archive {
			if err := s.Archive(ctx, c.id, false); err != nil {
				t.Fatal(err)
			}
		}
		if c.close {
			if err := s.CloseRecap(ctx, c.id); err != nil {
				t.Fatal(err)
			}
		}
	}
	// Only the quiet trigger decides here: pendingBefore lies before every row's stamp.
	due, err := s.RecapDue(ctx, quiet, quiet.Add(-10*time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	var ids []string
	for _, se := range due {
		ids = append(ids, se.ID)
	}
	want := []string{"oldest", "quiet", "edge", "archived", "cut off", "archived empty", "archived recapped"}
	if !slices.Equal(ids, want) {
		t.Errorf("due %v, want %v", ids, want)
	}
}

// recap_pending_at holds the first uncovered turn end until a recap covers it; a covered turn end stamps nothing. A
// child, a closed archived row and a row without a stamp whose turn runs are never due through the time branch.
func TestSQL_recapPending(t *testing.T) {
	r := newRig(t)
	s := r.svc.Store.(SQL)
	ctx := t.Context()
	first := time.Date(2026, 11, 20, 9, 0, 0, 0, time.UTC)
	second := first.Add(10 * time.Minute)
	mk := func(id string) {
		t.Helper()
		if err := s.Create(ctx, Session{ID: id, ProjectID: "p1", Name: id, Provider: "claude", Model: "m",
			Mode: "auto", Branch: "b"}, nil); err != nil {
			t.Fatal(err)
		}
	}
	mk("kept")
	if err := s.ApplyMirror(ctx, "kept", Mirror{LastSeq: 3, At: first, TurnEnded: true}); err != nil {
		t.Fatal(err)
	}
	if se, _ := s.Get(ctx, "kept"); se.RecapPendingAt == nil || !se.RecapPendingAt.Equal(first) {
		t.Fatalf("first turn end: pending %v", se.RecapPendingAt)
	}
	if err := s.ApplyMirror(ctx, "kept", Mirror{LastSeq: 6, At: second, TurnEnded: true}); err != nil {
		t.Fatal(err)
	}
	if se, _ := s.Get(ctx, "kept"); se.RecapPendingAt == nil || !se.RecapPendingAt.Equal(first) {
		t.Errorf("second turn end moved pending to %v, want %v", se.RecapPendingAt, first)
	}

	mk("covered")
	if err := s.ApplyMirror(ctx, "covered", Mirror{LastSeq: 5, At: first, TurnEnded: true}); err != nil {
		t.Fatal(err)
	}
	if ok, err := s.AddRecap(ctx, "covered", false, 0, 5, 5, "entry", "recap", first); err != nil || !ok {
		t.Fatal(ok, err)
	}
	if err := s.ApplyMirror(ctx, "covered", Mirror{LastSeq: 5, At: second, TurnEnded: true}); err != nil {
		t.Fatal(err)
	}
	if se, _ := s.Get(ctx, "covered"); se.RecapPendingAt != nil {
		t.Errorf("a covered turn end stamped %v", se.RecapPendingAt)
	}

	mk("parent")
	mk("child")
	childOf(t, r, "parent", "child")
	if err := s.ApplyMirror(ctx, "child", Mirror{LastSeq: 3, At: first, TurnEnded: true}); err != nil {
		t.Fatal(err)
	}
	if err := s.ApplyMirror(ctx, "child", Mirror{LastSeq: 4, At: second, TurnStarted: true}); err != nil {
		t.Fatal(err)
	}
	mk("closed")
	if err := s.ApplyMirror(ctx, "closed", Mirror{LastSeq: 3, At: first, TurnEnded: true}); err != nil {
		t.Fatal(err)
	}
	if err := s.Archive(ctx, "closed", false); err != nil {
		t.Fatal(err)
	}
	if err := s.CloseRecap(ctx, "closed"); err != nil {
		t.Fatal(err)
	}
	mk("running")
	if err := s.ApplyMirror(ctx, "running", Mirror{LastSeq: 3, At: second, TurnStarted: true}); err != nil {
		t.Fatal(err)
	}

	due, err := s.RecapDue(ctx, first, first)
	if err != nil {
		t.Fatal(err)
	}
	var ids []string
	for _, se := range due {
		ids = append(ids, se.ID)
	}
	if !slices.Equal(ids, []string{"kept"}) {
		t.Errorf("due %v, want [kept]", ids)
	}

	// A run that read up to its turn end and a turn ended meanwhile restamps; one that stopped below the read end
	// keeps the old stamp for the next pass.
	third := second.Add(10 * time.Minute)
	mk("inflight")
	if err := s.ApplyMirror(ctx, "inflight", Mirror{LastSeq: 5, At: first, TurnEnded: true}); err != nil {
		t.Fatal(err)
	}
	if err := s.ApplyMirror(ctx, "inflight", Mirror{LastSeq: 9, At: second, TurnEnded: true}); err != nil {
		t.Fatal(err)
	}
	if ok, err := s.AddRecap(ctx, "inflight", false, 0, 5, 5, "entry", "recap", third); err != nil || !ok {
		t.Fatal(ok, err)
	}
	if se, _ := s.Get(ctx, "inflight"); se.RecapPendingAt == nil || !se.RecapPendingAt.Equal(third) {
		t.Errorf("turn ended during the run: pending %v, want %v", se.RecapPendingAt, third)
	}

	mk("leftover")
	if err := s.ApplyMirror(ctx, "leftover", Mirror{LastSeq: 9, At: first, TurnEnded: true}); err != nil {
		t.Fatal(err)
	}
	if ok, err := s.AddRecap(ctx, "leftover", false, 0, 5, 9, "entry", "recap", third); err != nil || !ok {
		t.Fatal(ok, err)
	}
	if se, _ := s.Get(ctx, "leftover"); se.RecapPendingAt == nil || !se.RecapPendingAt.Equal(first) {
		t.Errorf("run stopped below the read end: pending %v, want %v", se.RecapPendingAt, first)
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
		// A run that read the row before the archive: refused, entry or not.
		{name: "live run after the archive", after: 11, to: 12, entry: "late", recap: "R4", stale: true, wantSeq: 11,
			wantRecap: "R3", wantEntries: 3},
		{name: "live cursor move after the archive", after: 11, to: 12, stale: true, wantSeq: 11, wantRecap: "R3",
			wantEntries: 3},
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
	for _, c := range [][2]int64{{11, 11}, {11, 9}} {
		if applied, err := s.AddRecap(ctx, "s", false, c[0], c[1], c[1], "x", "y", time.Now()); err == nil || applied {
			t.Errorf("recap %d..%d: applied %v, err %v", c[0], c[1], applied, err)
		}
	}
	if applied, err := s.AddRecap(ctx, "x", false, 0, 1, 1, "x", "y", time.Now()); applied || err != nil {
		t.Errorf("unknown session: applied %v, err %v", applied, err)
	}
	if err := s.Delete(ctx, "s"); err != nil {
		t.Fatal(err)
	}
	if entries, err := s.RecapEntries(ctx, "s"); err != nil || entries == nil || len(entries) != 0 {
		t.Errorf("entries after delete %v, %v", entries, err)
	}
}
