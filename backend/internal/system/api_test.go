package system

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/trick77/flow/internal/apitypes"
	"github.com/trick77/flow/internal/flowdclient"
	"github.com/trick77/flow/internal/flowdproto"
	"github.com/trick77/flow/internal/flowdproto/flowdfake"
	"github.com/trick77/flow/internal/httpapi"
	"github.com/trick77/flow/internal/projects"
	"github.com/trick77/flow/internal/sandbox"
	"github.com/trick77/flow/internal/sandboxes"
	"github.com/trick77/flow/internal/sessions"
	"github.com/trick77/flow/internal/store"
)

// fakeHost answers HostMemory with n, or err when set, and counts the calls.
type fakeHost struct {
	mu    sync.Mutex
	n     int64
	err   error
	calls int
}

func (f *fakeHost) HostMemory(context.Context) (int64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls++
	return f.n, f.err
}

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
	host    *fakeHost
	flowd   *statsAPI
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
	flowd := &statsAPI{Fake: f}
	r := &apiRig{db: db, sandbox: &fakeSandbox{api: flowd}, host: &fakeHost{n: 64 << 30}, flowd: flowd}
	r.api = &API{Version: "1.2.3", Started: started, DBPath: dbFile, Sandbox: r.sandbox,
		States:   &fakeStates{st: sandbox.State{Processes: 7, ProcessLimit: 4096}},
		Host:     r.host,
		Projects: fakeProjects{{ID: "p1", Name: "Demo", Dir: "demo-abc123"}, {ID: "p2", Name: "Other", Dir: "other-1"}},
		Sessions: fakeSessions{{Status: "working"}, {Status: "queued"}, {Status: "approval"}, {Status: "plan"},
			{Status: "question"}, {Status: "idle"}, {Status: "done"}, {Status: "failed"}},
		Store: SQL{DB: db}, Ops: SQL{DB: db}, Now: func() time.Time { return apiNow }}
	return r
}

// serve runs h on a GET of target, with a read-only API token when token.
func serve(t *testing.T, h http.HandlerFunc, target string, token bool) *httptest.ResponseRecorder {
	t.Helper()
	ctx := t.Context()
	if token {
		ctx = httpapi.WithToken(ctx)
	}
	w := httptest.NewRecorder()
	h(w, httptest.NewRequestWithContext(ctx, http.MethodGet, target, nil))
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

func invalidRange(t *testing.T, w *httptest.ResponseRecorder) {
	t.Helper()
	if w.Code != http.StatusBadRequest {
		t.Fatalf("status %d, want 400: %s", w.Code, w.Body)
	}
	var e apitypes.Error
	if err := json.Unmarshal(w.Body.Bytes(), &e); err != nil {
		t.Fatal(err)
	}
	if e.Code != apitypes.ErrorCodeInvalidRequest || e.Field != "range" {
		t.Errorf("error = %+v, want invalid_request on range", e)
	}
}

func countSamples(t *testing.T, db *sql.DB) int {
	t.Helper()
	var n int
	if err := db.QueryRowContext(t.Context(), `SELECT COUNT(*) FROM system_samples`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// A warm sandbox's load is all there: project directories named by their project, an unknown one kept, the
// measurement time passed through; only Warm was asked of the sandbox and nothing was written.
func TestGetSystem_warm(t *testing.T) {
	r := newAPIRig(t)
	insert(t, r.api.Store, Sample{At: at(-5), MemCurrent: 1})
	got := decode[apitypes.SystemStatus](t, serve(t, r.api.GetSystem, "/api/system", false))
	measured := sizedAt
	same(t, "status", got, apitypes.SystemStatus{Version: "1.2.3", StartedAt: started, DatabaseBytes: 1234,
		HostMemoryBytes: 64 << 30, Live: &apitypes.SystemLive{CPUSomeAvg10: 2.5, CPUFullAvg10: 0.5,
			MemCurrent: 100 << 20, MemMax: 2 << 30, Processes: 7, ProcessLimit: 4096,
			Disks: []apitypes.SystemDisk{{Mount: "/", Total: 100 << 30, Used: 40 << 30}},
			Sizes: []apitypes.SystemSize{{Kind: apitypes.SystemSizeKindProject, Name: "Demo", Bytes: 300},
				{Kind: apitypes.SystemSizeKindCache, Name: "go", Bytes: 200},
				{Kind: apitypes.SystemSizeKindProject, Name: "gone-xyz789", Bytes: 100}},
			SizedAt: &measured}})
	if n := r.sandbox.count(); n != 1 {
		t.Errorf("Warm called %d times, want 1", n)
	}
	if n := countSamples(t, r.db); n != 1 {
		t.Errorf("samples after the request = %d, want the 1 before", n)
	}
}

// Not warm, or a flowd that cannot say: 200 without live, the server's own facts still there.
func TestGetSystem_noLive(t *testing.T) {
	cases := map[string]func(r *apiRig){}
	for _, err := range []error{sandboxes.ErrNotWarm, sandboxes.ErrMayRun, sandboxes.ErrNotFound} {
		cases[err.Error()] = func(r *apiRig) { r.sandbox.set(nil, fmt.Errorf("warm: %w", err)) }
	}
	cases["unsupported"] = func(r *apiRig) { r.flowd.fail(flowdclient.ErrUnsupported) }
	cases["stats failed"] = func(r *apiRig) { r.flowd.fail(errors.New("boom")) }
	for name, setup := range cases {
		t.Run(name, func(t *testing.T) {
			r := newAPIRig(t)
			setup(r)
			w := serve(t, r.api.GetSystem, "/api/system", false)
			got := decode[apitypes.SystemStatus](t, w)
			if strings.Contains(w.Body.String(), `"live"`) || got.Live != nil {
				t.Errorf("body %s has live", w.Body)
			}
			if got.Version != "1.2.3" || !got.StartedAt.Equal(started) || got.DatabaseBytes != 1234 {
				t.Errorf("status = %+v, want version, start and database size", got)
			}
			if n := r.sandbox.count(); n != 1 {
				t.Errorf("Warm called %d times, want 1", n)
			}
		})
	}
}

// The database's size counts its write-ahead log; a wal without the main file is 0.
func TestGetSystem_databaseWAL(t *testing.T) {
	r := newAPIRig(t)
	if err := os.WriteFile(r.api.DBPath+"-wal", make([]byte, 566), 0o600); err != nil {
		t.Fatal(err)
	}
	got := decode[apitypes.SystemStatus](t, serve(t, r.api.GetSystem, "/api/system", false))
	if got.DatabaseBytes != 1234+566 {
		t.Errorf("databaseBytes = %d, want 1234 + 566", got.DatabaseBytes)
	}

	if err := os.Remove(r.api.DBPath); err != nil {
		t.Fatal(err)
	}
	if got := decode[apitypes.SystemStatus](t, serve(t, r.api.GetSystem, "/api/system", false)); got.DatabaseBytes != 0 {
		t.Errorf("databaseBytes without the main file = %d, want 0", got.DatabaseBytes)
	}
}

// stuckSandbox is a Warm that ignores its context and answers api once gate closes.
type stuckSandbox struct {
	gate  chan struct{}
	api   flowdproto.API
	mu    sync.Mutex
	calls int
}

func (f *stuckSandbox) Warm(context.Context) (flowdproto.API, error) {
	f.mu.Lock()
	f.calls++
	f.mu.Unlock()
	<-f.gate
	return f.api, nil
}

func (f *stuckSandbox) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.calls
}

// A Warm stuck past the caller's deadline (a bring-up holding the manager): the request answers without live after
// liveTimeout, a request during the stuck read does not start another, and once it ends the next read has live.
func TestGetSystem_stuckWarm(t *testing.T) {
	r := newAPIRig(t)
	synctest.Test(t, func(t *testing.T) {
		sb := &stuckSandbox{gate: make(chan struct{}), api: r.flowd}
		r.api.Sandbox = sb
		noLive := func(what string) {
			t.Helper()
			start := time.Now()
			w := serve(t, r.api.GetSystem, "/api/system", false)
			if got := decode[apitypes.SystemStatus](t, w); got.Live != nil || got.Version != "1.2.3" {
				t.Errorf("%s: status %s, want 200 without live", what, w.Body)
			}
			if d := time.Since(start); d != liveTimeout {
				t.Errorf("%s: answered after %v, want %v", what, d, liveTimeout)
			}
		}
		noLive("first")
		noLive("during the stuck read")
		if n := sb.count(); n != 1 {
			t.Errorf("Warm called %d times during the stuck read, want 1", n)
		}
		close(sb.gate)
		synctest.Wait()
		got := decode[apitypes.SystemStatus](t, serve(t, r.api.GetSystem, "/api/system", false))
		if got.Live == nil {
			t.Error("live missing after the read ended")
		}
		if n := sb.count(); n != 2 {
			t.Errorf("Warm called %d times, want 2", n)
		}
	})
}

// The host's memory is asked once and remembered; a failure leaves it out and is asked again.
func TestGetSystem_hostMemory(t *testing.T) {
	r := newAPIRig(t)
	for range 2 {
		got := decode[apitypes.SystemStatus](t, serve(t, r.api.GetSystem, "/api/system", false))
		if got.HostMemoryBytes != 64<<30 {
			t.Errorf("hostMemoryBytes = %d, want %d", got.HostMemoryBytes, int64(64<<30))
		}
	}
	if r.host.calls != 1 {
		t.Errorf("HostMemory asked %d times, want 1", r.host.calls)
	}

	r = newAPIRig(t)
	r.host.err = errors.New("incus down")
	for range 2 {
		w := serve(t, r.api.GetSystem, "/api/system", false)
		if decode[apitypes.SystemStatus](t, w); strings.Contains(w.Body.String(), "hostMemoryBytes") {
			t.Errorf("body %s has hostMemoryBytes", w.Body)
		}
	}
	if r.host.calls != 2 {
		t.Errorf("HostMemory asked %d times after failures, want 2", r.host.calls)
	}
}

// Each range has its step and window; anything else is invalid; none is 24h. The window ends with the epoch-aligned
// bucket holding now, also when now is not on a boundary.
func TestGetSystemHistory_ranges(t *testing.T) {
	r := newAPIRig(t)
	now := apiNow.Add(17*time.Minute + 30*time.Second + 500*time.Millisecond)
	r.api.Now = func() time.Time { return now }
	invalidRange(t, serve(t, r.api.GetSystemHistory, "/api/system/history?range=2h", false))
	for _, c := range []struct {
		query string
		rng   time.Duration
		step  int
		to    time.Time
	}{
		{"?range=1h", time.Hour, 60, apiNow.Add(18 * time.Minute)},
		{"?range=24h", 24 * time.Hour, 360, apiNow.Add(18 * time.Minute)},
		{"", 24 * time.Hour, 360, apiNow.Add(18 * time.Minute)},
		// 2026-12-01 12:00 UTC is 1796126400 s: whole 2520 s steps and 1440 s more; that bucket ends at 12:18.
		{"?range=7d", 7 * 24 * time.Hour, 2520, apiNow.Add(18 * time.Minute)},
		// Whole 5040 s steps and 1440 s more; that bucket ends at 13:00.
		{"?range=14d", 14 * 24 * time.Hour, 5040, apiNow.Add(time.Hour)},
	} {
		got := decode[apitypes.SystemHistory](t, serve(t, r.api.GetSystemHistory, "/api/system/history"+c.query,
			false))
		if got.StepSeconds != c.step || !got.From.Equal(c.to.Add(-c.rng)) || !got.To.Equal(c.to) {
			t.Errorf("%q: step %d, [%v, %v); want %d, [%v, %v)", c.query, got.StepSeconds, got.From, got.To,
				c.step, c.to.Add(-c.rng), c.to)
		}
		if got.Points == nil {
			t.Errorf("%q: points null", c.query)
		}
	}
}

// Samples in buckets with gaps between make one point each; samples outside the window are left out; the newest
// bucket, the one holding now, is the window's last.
func TestGetSystemHistory_buckets(t *testing.T) {
	r := newAPIRig(t)
	// 24h: 6-minute buckets; apiNow is on a bucket boundary, the window is [apiNow+6m-24h, apiNow+6m).
	for _, x := range []Sample{
		{At: apiNow.Add(-24*time.Hour - time.Minute), CPUSomeAvg10: 99, MemCurrent: 99},
		{At: apiNow.Add(-60 * time.Minute), CPUSomeAvg10: 1, MemCurrent: 100, MemMax: 1000, Processes: 3,
			ProcessLimit: 50},
		{At: apiNow.Add(-58 * time.Minute), CPUSomeAvg10: 4, MemCurrent: 201, MemMax: 2000, Processes: 4,
			ProcessLimit: 60},
		{At: apiNow.Add(-30 * time.Minute), CPUSomeAvg10: 2, MemCurrent: 50, MemMax: 3000, Processes: 9,
			ProcessLimit: 70},
		{At: apiNow, CPUSomeAvg10: 3, MemCurrent: 7},
		{At: apiNow.Add(6 * time.Minute), CPUSomeAvg10: 99, MemCurrent: 99},
	} {
		insert(t, r.api.Store, x)
	}
	got := decode[apitypes.SystemHistory](t, serve(t, r.api.GetSystemHistory, "/api/system/history", false))
	same(t, "points", got.Points, []apitypes.SystemPoint{
		{At: apiNow.Add(-60 * time.Minute), CPUAvg: 2.5, CPUMax: 4, MemAvg: 151, MemMax: 201, MemLimit: 2000,
			ProcessesAvg: 4, ProcessesMax: 4, ProcessLimit: 60},
		{At: apiNow.Add(-30 * time.Minute), CPUAvg: 2, CPUMax: 2, MemAvg: 50, MemMax: 50, MemLimit: 3000,
			ProcessesAvg: 9, ProcessesMax: 9, ProcessLimit: 70},
		{At: apiNow, CPUAvg: 3, CPUMax: 3, MemAvg: 7, MemMax: 7},
	})
	step := time.Duration(got.StepSeconds) * time.Second
	for _, p := range got.Points {
		if p.At.Before(got.From) || p.At.After(got.To.Add(-step)) {
			t.Errorf("point at %v outside [%v, %v]", p.At, got.From, got.To.Add(-step))
		}
	}
}

func (r *apiRig) exec(t *testing.T, q string, args ...any) {
	t.Helper()
	if _, err := r.db.ExecContext(t.Context(), q, args...); err != nil {
		t.Fatal(err)
	}
}

func (r *apiRig) turn(t *testing.T, id string, ended time.Time, outcome string) {
	t.Helper()
	r.exec(t, `INSERT INTO metering_turns (id, session_id, project_id, seq, provider, started_at, ended_at,
		duration_ms, outcome) VALUES (?, 's1', 'p1', (SELECT COUNT(*) FROM metering_turns), 'claude', ?, ?, 1, ?)`,
		id, store.Format(ended), store.Format(ended), outcome)
}

func (r *apiRig) counter(t *testing.T, id, counter string, at time.Time, count int64) {
	t.Helper()
	r.exec(t, `INSERT INTO metering_counters (id, counter, at, count) VALUES (?, ?, ?, ?)`, id, counter,
		store.Format(at), count)
}

func (r *apiRig) wait(t *testing.T, id, reason string, started time.Time, ms int64) {
	t.Helper()
	r.exec(t, `INSERT INTO metering_waits (id, reason, started_at, ended_at, duration_ms) VALUES (?, ?, ?, ?, ?)`,
		id, reason, store.Format(started), store.Format(started.Add(time.Duration(ms)*time.Millisecond)), ms)
}

// Sessions by status now; turns, counters and waits only inside the window, zero-filled and in order.
func TestGetSystemOperations(t *testing.T) {
	r := newAPIRig(t)
	invalidRange(t, serve(t, r.api.GetSystemOperations, "/api/system/operations?range=1h", false))
	from := apiNow.Add(-24 * time.Hour)
	ms := time.Millisecond
	r.turn(t, "before", from.Add(-ms), "error")
	r.turn(t, "first", from, "completed")
	r.turn(t, "err", from.Add(time.Hour), "error")
	r.turn(t, "lost", from.Add(2*time.Hour), "lost")
	r.turn(t, "stopped", from.Add(3*time.Hour), "interrupted")
	r.turn(t, "last", apiNow.Add(-ms), "completed")
	r.turn(t, "after", apiNow, "lost")
	r.counter(t, "c0", "turn_lost", from.Add(-ms), 5)
	r.counter(t, "c1", "turn_lost", from, 1)
	r.counter(t, "c2", "turn_lost", apiNow.Add(-ms), 2)
	r.counter(t, "c3", "flow_restart", from.Add(time.Hour), 1)
	r.counter(t, "c4", "reconnect", from.Add(time.Hour), 4)
	r.counter(t, "c5", "flow_restart", apiNow, 1)
	r.wait(t, "w0", "owner_plan", from.Add(-ms), 9999)
	r.wait(t, "w1", "owner_plan", from, 100)
	r.wait(t, "w2", "owner_plan", from.Add(time.Hour), 200)
	r.wait(t, "w3", "rate_limit", from.Add(time.Hour), 500)
	r.wait(t, "w4", "check_queue", apiNow.Add(-ms), 300)
	r.wait(t, "w5", "check_queue", apiNow, 9999)

	got := decode[apitypes.SystemOperations](t, serve(t, r.api.GetSystemOperations, "/api/system/operations", false))
	same(t, "operations", got, apitypes.SystemOperations{From: from, To: apiNow,
		SessionsRunning: 2, SessionsWaiting: 3, SessionsIdle: 3, Turns: 5, TurnErrors: 2,
		Counters: []apitypes.SystemCounter{{Counter: "turn_error"}, {Counter: "turn_lost", Count: 3},
			{Counter: "provider_error"}, {Counter: "flow_restart", Count: 1}},
		Waits: []apitypes.SystemWait{{Reason: "rate_limit", TotalMs: 500, Count: 1},
			{Reason: "check_queue", TotalMs: 300, Count: 1}, {Reason: "owner_plan", TotalMs: 300, Count: 2},
			{Reason: "owner_approval"}, {Reason: "owner_question"}}})

	week := decode[apitypes.SystemOperations](t, serve(t, r.api.GetSystemOperations,
		"/api/system/operations?range=7d", false))
	if week.Turns != 6 || !week.From.Equal(apiNow.Add(-7*24*time.Hour)) {
		t.Errorf("7d: turns %d from %v, want 6 from %v", week.Turns, week.From, apiNow.Add(-7*24*time.Hour))
	}
	if month := decode[apitypes.SystemOperations](t, serve(t, r.api.GetSystemOperations,
		"/api/system/operations?range=30d", false)); !month.From.Equal(apiNow.Add(-30 * 24 * time.Hour)) {
		t.Errorf("30d: from %v", month.From)
	}
}

// A read-only API token gets the same answers.
func TestSystem_token(t *testing.T) {
	r := newAPIRig(t)
	insert(t, r.api.Store, Sample{At: apiNow.Add(-time.Hour), MemCurrent: 1})
	r.turn(t, "t", apiNow.Add(-time.Hour), "completed")
	for _, c := range []struct {
		h      http.HandlerFunc
		target string
	}{
		{r.api.GetSystem, "/api/system"},
		{r.api.GetSystemHistory, "/api/system/history"},
		{r.api.GetSystemOperations, "/api/system/operations"},
	} {
		owner := serve(t, c.h, c.target, false)
		token := serve(t, c.h, c.target, true)
		if owner.Code != http.StatusOK || token.Code != owner.Code || token.Body.String() != owner.Body.String() {
			t.Errorf("%s: owner %d %s, token %d %s", c.target, owner.Code, owner.Body, token.Code, token.Body)
		}
	}
}
