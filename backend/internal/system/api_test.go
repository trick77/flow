package system

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/trick77/ship/kit/waittest"

	"github.com/trick77/flow/internal/apitypes"
	"github.com/trick77/flow/internal/flowdproto"
	"github.com/trick77/flow/internal/flowdproto/flowdfake"
	"github.com/trick77/flow/internal/projects"
	"github.com/trick77/flow/internal/sandbox"
	"github.com/trick77/flow/internal/sandboxes"
	"github.com/trick77/flow/internal/sessions"
	"github.com/trick77/flow/internal/store"
)

type fakeHost struct{ n int64 }

func (f *fakeHost) HostMemory(context.Context) (int64, error) { return f.n, nil }

type fakeProjects []projects.Project

func (f fakeProjects) List(context.Context) ([]projects.Project, error) { return f, nil }

type fakeSessions []sessions.Session

func (f fakeSessions) List(_ context.Context, filter sessions.ListFilter) ([]sessions.Session, error) {
	if filter != (sessions.ListFilter{}) {
		return nil, fmt.Errorf("filter %+v, want none", filter)
	}
	return f, nil
}

var (
	apiNow  = time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	started = time.Date(2026, 12, 1, 8, 30, 0, 0, time.UTC)
	sizedAt = time.Date(2026, 12, 1, 11, 55, 0, 0, time.UTC)
)

type apiRig struct {
	db      *sql.DB
	api     *API
	sandbox *fakeSandbox
}

func newAPIRig(t *testing.T) *apiRig {
	t.Helper()
	db := openDB(t)
	dbFile := filepath.Join(t.TempDir(), "size.db")
	if err := os.WriteFile(dbFile, make([]byte, 1234), 0o600); err != nil {
		t.Fatal(err)
	}
	f := flowdfake.New()
	at := sizedAt
	f.SetStats(flowdproto.Stats{CPUSomeAvg10: 2.5, CPUFullAvg10: 0.5, MemCurrent: 100 << 20, MemMax: 2 << 30,
		Disks: []flowdproto.Disk{{Mount: "/", Total: 100 << 30, Used: 40 << 30}},
		Sizes: []flowdproto.DirSize{{Kind: flowdproto.SizeProject, Name: "demo-abc123", Bytes: 300},
			{Kind: flowdproto.SizeCache, Name: "go", Bytes: 200},
			{Kind: flowdproto.SizeProject, Name: "gone-xyz789", Bytes: 100}},
		SizedAt: &at})
	r := &apiRig{db: db, sandbox: &fakeSandbox{api: f}}
	r.api = &API{Version: "1.2.3", Started: started, DBPath: dbFile, Sandbox: r.sandbox,
		States:   &fakeStates{st: sandbox.State{Processes: 7, ProcessLimit: 4096}},
		Host:     &fakeHost{n: 64 << 30},
		Projects: fakeProjects{{ID: "p1", Name: "Demo", Dir: "demo-abc123"}, {ID: "p2", Name: "Other", Dir: "other-1"}},
		Sessions: fakeSessions{{Status: "working"}, {Status: "queued"}, {Status: "approval"}, {Status: "plan"},
			{Status: "question"}, {Status: "idle"}, {Status: "done"}, {Status: "failed"}},
		Store: SQL{DB: db}, Ops: SQL{DB: db}, Now: func() time.Time { return apiNow }}
	return r
}

func serve(t *testing.T, h http.HandlerFunc, target string) *httptest.ResponseRecorder {
	t.Helper()
	w := httptest.NewRecorder()
	h(w, httptest.NewRequestWithContext(t.Context(), http.MethodGet, target, nil))
	return w
}

func decode[T any](t *testing.T, w *httptest.ResponseRecorder) T {
	t.Helper()
	var out T
	if w.Code != http.StatusOK {
		t.Fatalf("status %d: %s", w.Code, w.Body)
	}
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	return out
}

func same(t *testing.T, what string, got, want any) {
	t.Helper()
	if !reflect.DeepEqual(got, want) {
		t.Errorf("%s:\n got %+v\nwant %+v", what, got, want)
	}
}

// A warm sandbox's load is all there: project directories named by their project, an unknown one kept.
func TestGetSystem_warm(t *testing.T) {
	r := newAPIRig(t)
	got := decode[apitypes.SystemStatus](t, serve(t, r.api.GetSystem, "/api/system"))
	measured := sizedAt
	same(t, "status", got, apitypes.SystemStatus{Version: "1.2.3", StartedAt: started, DatabaseBytes: 1234,
		HostMemoryBytes: 64 << 30, Live: &apitypes.SystemLive{CPUSomeAvg10: 2.5,
			MemCurrent: 100 << 20, MemMax: 2 << 30, Processes: 7, ProcessLimit: 4096,
			Disks: []apitypes.SystemDisk{{Mount: "/", Total: 100 << 30, Used: 40 << 30}},
			Sizes: []apitypes.SystemSize{{Kind: apitypes.SystemSizeKindProject, Name: "Demo", Bytes: 300},
				{Kind: apitypes.SystemSizeKindCache, Name: "go", Bytes: 200},
				{Kind: apitypes.SystemSizeKindProject, Name: "gone-xyz789", Bytes: 100}},
			SizedAt: &measured}})
}

// Not warm: 200 without live, the server's own facts still there.
func TestGetSystem_notWarm(t *testing.T) {
	r := newAPIRig(t)
	r.sandbox.set(nil, fmt.Errorf("warm: %w", sandboxes.ErrNotWarm))
	w := serve(t, r.api.GetSystem, "/api/system")
	got := decode[apitypes.SystemStatus](t, w)
	if strings.Contains(w.Body.String(), `"live"`) || got.Version != "1.2.3" || got.DatabaseBytes != 1234 {
		t.Errorf("body %s, want version and database size without live", w.Body)
	}
}

// hangingHost tells of each call, which then answers with its context's end only.
type hangingHost struct{ calls chan struct{} }

func (h hangingHost) HostMemory(ctx context.Context) (int64, error) {
	h.calls <- struct{}{}
	<-ctx.Done()
	return 0, ctx.Err()
}

// hangingSandbox answers with its context's end only.
type hangingSandbox struct{}

func (hangingSandbox) Warm(ctx context.Context) (flowdproto.API, error) {
	<-ctx.Done()
	return nil, ctx.Err()
}

// A request that comes while another one asks a hanging host makes no call of its own and ends with its context.
func TestStatus_hangingHostIsAskedOnce(t *testing.T) {
	r := newAPIRig(t)
	host := hangingHost{calls: make(chan struct{}, 8)}
	r.api.Host = host
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	go r.api.Status(ctx)
	waittest.Recv(t, "the first request's call", host.calls)
	gone, leave := context.WithCancel(t.Context())
	leave()
	over := make(chan struct{})
	go func() {
		defer close(over)
		r.api.Status(gone)
	}()
	waittest.Done(t, "the second request", over)
	if n := len(host.calls); n != 0 {
		t.Errorf("%d more calls for the second request", n)
	}
}

// With host and sandbox both hanging the page is there after liveTimeout, not after one wait each.
func TestStatus_boundedWhileAllHangs(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		api := &API{Version: "1.2.3", Host: hangingHost{calls: make(chan struct{}, 8)}, Sandbox: hangingSandbox{},
			Log: slog.New(slog.DiscardHandler)}
		start := time.Now()
		got := api.Status(t.Context())
		if took := time.Since(start); took != liveTimeout || got.Version != "1.2.3" || got.Live != nil {
			t.Errorf("after %v: %+v", took, got)
		}
	})
}

// Samples in buckets make one point each; samples outside the window are left out; an unknown range is refused.
func TestGetSystemHistory(t *testing.T) {
	r := newAPIRig(t)
	if w := serve(t, r.api.GetSystemHistory, "/api/system/history?range=2h"); w.Code != http.StatusBadRequest {
		t.Errorf("range=2h: status %d, want 400", w.Code)
	}
	for _, x := range []Sample{
		{At: apiNow.Add(-24*time.Hour - time.Minute), CPUSomeAvg10: 99, MemCurrent: 99},
		{At: apiNow.Add(-60 * time.Minute), CPUSomeAvg10: 1, MemCurrent: 100, MemMax: 1000, Processes: 3,
			ProcessLimit: 50},
		{At: apiNow.Add(-58 * time.Minute), CPUSomeAvg10: 4, MemCurrent: 201, MemMax: 2000, Processes: 4,
			ProcessLimit: 60},
		{At: apiNow, CPUSomeAvg10: 3, MemCurrent: 7},
		{At: apiNow.Add(6 * time.Minute), CPUSomeAvg10: 99, MemCurrent: 99},
	} {
		insert(t, r.api.Store, x)
	}
	got := decode[apitypes.SystemHistory](t, serve(t, r.api.GetSystemHistory, "/api/system/history"))
	if got.StepSeconds != 360 {
		t.Errorf("step %d, want 360", got.StepSeconds)
	}
	same(t, "points", got.Points, []apitypes.SystemPoint{
		{At: apiNow.Add(-60 * time.Minute), CPUAvg: 2.5, CPUMax: 4, MemAvg: 151, MemMax: 201, MemLimit: 2000,
			ProcessesAvg: 4, ProcessesMax: 4, ProcessLimit: 60},
		{At: apiNow, CPUAvg: 3, CPUMax: 3, MemAvg: 7, MemMax: 7},
	})
}

func (r *apiRig) exec(t *testing.T, q string, args ...any) {
	t.Helper()
	if _, err := r.db.ExecContext(t.Context(), q, args...); err != nil {
		t.Fatal(err)
	}
}

// Sessions by status now; turns, counters and waits only inside the window, zero-filled and in order.
func TestGetSystemOperations(t *testing.T) {
	r := newAPIRig(t)
	from := apiNow.Add(-24 * time.Hour)
	ms := time.Millisecond
	for i, c := range []struct {
		ended   time.Time
		outcome string
	}{{from.Add(-ms), "error"}, {from, "completed"}, {from.Add(time.Hour), "error"}, {apiNow.Add(-ms), "lost"},
		{apiNow, "lost"}} {
		r.exec(t, `INSERT INTO metering_turns (id, session_id, project_id, seq, provider, started_at, ended_at,
			duration_ms, outcome) VALUES (?, 's1', 'p1', ?, 'claude', ?, ?, 1, ?)`,
			fmt.Sprint("t", i), i, store.Format(c.ended), store.Format(c.ended), c.outcome)
	}
	for i, c := range []struct {
		counter string
		at      time.Time
		count   int64
	}{{"turn_lost", from.Add(-ms), 5}, {"turn_lost", from, 1}, {"reconnect", from.Add(time.Hour), 4},
		{"flow_restart", apiNow, 1}} {
		r.exec(t, `INSERT INTO metering_counters (id, counter, at, count) VALUES (?, ?, ?, ?)`, fmt.Sprint("c", i),
			c.counter, store.Format(c.at), c.count)
	}
	for i, c := range []struct {
		reason  string
		started time.Time
		ms      int64
	}{{"owner_plan", from.Add(-ms), 9999}, {"owner_plan", from, 100}, {"rate_limit", from.Add(time.Hour), 500}} {
		r.exec(t, `INSERT INTO metering_waits (id, reason, started_at, ended_at, duration_ms) VALUES (?, ?, ?, ?, ?)`,
			fmt.Sprint("w", i), c.reason, store.Format(c.started),
			store.Format(c.started.Add(time.Duration(c.ms)*ms)), c.ms)
	}

	got := decode[apitypes.SystemOperations](t, serve(t, r.api.GetSystemOperations, "/api/system/operations"))
	same(t, "operations", got, apitypes.SystemOperations{From: from, To: apiNow,
		SessionsRunning: 2, SessionsWaiting: 3, SessionsIdle: 3, Turns: 3, TurnErrors: 2,
		Counters: []apitypes.SystemCounter{{Counter: "turn_error"}, {Counter: "turn_lost", Count: 1},
			{Counter: "provider_error"}, {Counter: "flow_restart"}},
		Waits: []apitypes.SystemWait{{Reason: "rate_limit", TotalMs: 500, Count: 1},
			{Reason: "owner_plan", TotalMs: 100, Count: 1}, {Reason: "check_queue"},
			{Reason: "owner_approval"}, {Reason: "owner_question"}}})
}

// A range key outside Operations' window set is invalid on range.
func TestOperations_rangeKey(t *testing.T) {
	r := newAPIRig(t)
	_, err := r.api.Operations(t.Context(), "2h")
	var e *apitypes.Error
	if !errors.As(err, &e) || e.Field != "range" {
		t.Errorf("2h: %v, want invalid_request on range", err)
	}
}

// A range key outside History's window set is invalid on range.
func TestHistory_rangeKey(t *testing.T) {
	r := newAPIRig(t)
	_, err := r.api.History(t.Context(), "2h")
	var e *apitypes.Error
	if !errors.As(err, &e) || e.Field != "range" {
		t.Errorf("2h: %v, want invalid_request on range", err)
	}
}
