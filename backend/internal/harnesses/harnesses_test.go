package harnesses

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/trick77/flow/internal/apitypes"
	"github.com/trick77/flow/internal/harness"
	"github.com/trick77/flow/internal/sandboxes"
)

// fakeUpstream serves npm and GitHub; fail makes that side answer 500, hold makes both wait until it is closed.
type fakeUpstream struct {
	npm, gh       *httptest.Server
	npmHits       atomic.Int32
	ghHits        atomic.Int32
	failNPM       atomic.Bool
	failGH        atomic.Bool
	claude, opcod atomic.Value // string
	hold          chan struct{}
}

func newFake(t *testing.T) *fakeUpstream {
	f, _ := newHeldFake(t, false)
	return f
}

// newHeldFake with held makes both sides hang until release runs; the test's cleanup runs it too, before the servers
// close (they wait for their handlers).
func newHeldFake(t *testing.T, held bool) (*fakeUpstream, func()) {
	f := &fakeUpstream{hold: make(chan struct{})}
	var once sync.Once
	release := func() { once.Do(func() { close(f.hold) }) }
	if !held {
		release()
	}
	f.claude.Store("2.1.400")
	f.opcod.Store("2.5.0")
	f.npm = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.npmHits.Add(1)
		<-f.hold
		if f.failNPM.Load() || r.URL.Path != "/@anthropic-ai/claude-agent-sdk/latest" {
			http.Error(w, "no", http.StatusInternalServerError)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]string{"version": "0.3.0", "claudeCodeVersion": f.claude.Load().(string)})
	}))
	f.gh = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.ghHits.Add(1)
		<-f.hold
		if f.failGH.Load() || r.URL.Path != "/repos/anomalyco/opencode/releases/latest" ||
			r.Header.Get("Authorization") != "" || r.Header.Get("Accept") != "application/vnd.github+json" {
			http.Error(w, "no", http.StatusInternalServerError)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]string{"tag_name": "v" + f.opcod.Load().(string)})
	}))
	t.Cleanup(f.npm.Close)
	t.Cleanup(f.gh.Close)
	t.Cleanup(release)
	return f, release
}

// clock is a settable Now, read by the detached fetch too.
type clock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *clock) now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *clock) add(d time.Duration) time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = c.t.Add(d)
	return c.t
}

func newClock() *clock { return &clock{t: time.Date(2026, 12, 4, 10, 0, 0, 0, time.UTC)} }

func (f *fakeUpstream) upstream(c *clock) *Upstream {
	return &Upstream{Client: &http.Client{Timeout: 5 * time.Second}, NPM: f.npm.URL, GitHub: f.gh.URL,
		TTL: 6 * time.Hour, ErrorTTL: 15 * time.Minute, Now: c.now, Log: slog.New(slog.DiscardHandler)}
}

func TestLatest_cached(t *testing.T) {
	f := newFake(t)
	c := newClock()
	u := f.upstream(c)
	t0 := c.now()
	got := u.Latest(t.Context())
	if want := (map[string]Version{harness.Claude: {"2.1.400", t0}, harness.OpenCode: {"2.5.0", t0}}); !equal(got, want) {
		t.Fatalf("Latest = %v, want %v", got, want)
	}
	c.add(5 * time.Hour)
	f.claude.Store("2.1.401")
	if got := u.Latest(t.Context()); got[harness.Claude].Version != "2.1.400" || f.npmHits.Load() != 1 ||
		f.ghHits.Load() != 1 {
		t.Errorf("within TTL: %v, hits %d/%d", got, f.npmHits.Load(), f.ghHits.Load())
	}
	t1 := c.add(2 * time.Hour)
	if got := u.Latest(t.Context()); got[harness.Claude] != (Version{"2.1.401", t1}) || f.npmHits.Load() != 2 {
		t.Errorf("after TTL: %v, hits %d", got, f.npmHits.Load())
	}
}

// A failed side keeps its last version and when it was fetched; the whole result holds only for ErrorTTL.
func TestLatest_partialFailure(t *testing.T) {
	f := newFake(t)
	c := newClock()
	u := f.upstream(c)
	t0 := c.now()
	u.Latest(t.Context())

	f.failGH.Store(true)
	f.claude.Store("2.1.401")
	t1 := c.add(7 * time.Hour)
	got := u.Latest(t.Context())
	if want := (map[string]Version{harness.Claude: {"2.1.401", t1}, harness.OpenCode: {"2.5.0", t0}}); !equal(got, want) {
		t.Fatalf("Latest = %v, want %v", got, want)
	}
	c.add(10 * time.Minute)
	if u.Latest(t.Context()); f.ghHits.Load() != 2 || f.npmHits.Load() != 2 {
		t.Errorf("within ErrorTTL fetched again: hits %d/%d", f.npmHits.Load(), f.ghHits.Load())
	}
	f.failGH.Store(false)
	f.opcod.Store("2.5.1")
	t2 := c.add(10 * time.Minute)
	if got := u.Latest(t.Context()); got[harness.OpenCode] != (Version{"2.5.1", t2}) || f.ghHits.Load() != 3 {
		t.Errorf("after ErrorTTL: %v, hits %d", got, f.ghHits.Load())
	}

	// Nothing ever fetched for a side: it is absent.
	f2 := newFake(t)
	f2.failNPM.Store(true)
	if got := f2.upstream(newClock()).Latest(t.Context()); len(got) != 1 || got[harness.OpenCode].Version != "2.5.0" {
		t.Errorf("first fetch with npm down = %v", got)
	}
}

// Callers past the TTL share one fetch.
func TestLatest_oneFetchAtATime(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		hold := make(chan struct{})
		var npmHits, ghHits atomic.Int32
		// No real network in the bubble: the transport itself answers, once hold is closed.
		answer := roundTrip(func(r *http.Request) (*http.Response, error) {
			rec := httptest.NewRecorder()
			switch r.URL.Host {
			case "npm.test":
				npmHits.Add(1)
				_, _ = rec.WriteString(`{"claudeCodeVersion":"2.1.400"}`)
			default:
				ghHits.Add(1)
				_, _ = rec.WriteString(`{"tag_name":"v2.5.0"}`)
			}
			<-hold
			return rec.Result(), nil
		})
		u := &Upstream{Client: &http.Client{Transport: answer}, NPM: "http://npm.test", GitHub: "http://gh.test",
			TTL: 6 * time.Hour, ErrorTTL: 15 * time.Minute, Now: newClock().now, Log: slog.New(slog.DiscardHandler)}
		var wg sync.WaitGroup
		results := make([]map[string]Version, 3)
		for i := range results {
			wg.Go(func() { results[i] = u.Latest(context.Background()) })
		}
		synctest.Wait() // every caller waits, and every fetch there is has reached its upstream
		if npmHits.Load() != 1 || ghHits.Load() != 1 {
			t.Errorf("hits %d/%d, want one fetch", npmHits.Load(), ghHits.Load())
		}
		close(hold)
		wg.Wait()
		for i, r := range results {
			if r[harness.Claude].Version != "2.1.400" || r[harness.OpenCode].Version != "2.5.0" {
				t.Errorf("caller %d got %v", i, r)
			}
		}
		if npmHits.Load() != 1 || ghHits.Load() != 1 {
			t.Errorf("hits %d/%d after the fetch, want one fetch", npmHits.Load(), ghHits.Load())
		}
	})
}

// roundTrip is an http.RoundTripper made of a function.
type roundTrip func(*http.Request) (*http.Response, error)

func (f roundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// A caller whose context ends returns at once with the cache as it is; the fetch runs on and fills it.
func TestLatest_waiterCancelled(t *testing.T) {
	f, release := newHeldFake(t, true)
	u := f.upstream(newClock())
	ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer cancel()
	t0 := time.Now()
	got := u.Latest(ctx)
	if d := time.Since(t0); d > 10*time.Second {
		t.Errorf("a cancelled caller waited %v", d)
	}
	if len(got) != 0 {
		t.Errorf("before any fetch finished: %v", got)
	}
	release()
	if got := u.Latest(t.Context()); got[harness.Claude].Version != "2.1.400" || f.npmHits.Load() != 1 {
		t.Errorf("after the detached fetch: %v, hits %d", got, f.npmHits.Load())
	}
}

func TestClient_fallback(t *testing.T) {
	if c := (&Upstream{}).client(); c == http.DefaultClient || c.Timeout != defaultTimeout {
		t.Errorf("fallback client %+v", c)
	}
}

func equal(a, b map[string]Version) bool {
	if len(a) != len(b) {
		return false
	}
	for k, v := range a {
		if w, ok := b[k]; !ok || w.Version != v.Version || !w.CheckedAt.Equal(v.CheckedAt) {
			return false
		}
	}
	return true
}

// rows holds the sandbox row, none when empty.
type rows []sandboxes.Sandbox

func (r rows) Get(context.Context) (sandboxes.Sandbox, error) {
	if len(r) == 0 {
		return sandboxes.Sandbox{}, sandboxes.ErrNotFound
	}
	return r[0], nil
}

type failing struct{}

func (failing) Get(context.Context) (sandboxes.Sandbox, error) {
	return sandboxes.Sandbox{}, errors.New("db down")
}

func TestListHarnesses(t *testing.T) {
	f := newFake(t)
	f.failGH.Store(true)
	pins := harness.Pins
	// The one sandbox runs an older Claude Code and the pinned OpenCode: outdated for Claude Code only.
	a := &API{Upstream: f.upstream(newClock()), SDKVersion: "0.3.0",
		Sandboxes: rows{{State: sandboxes.StateFailed, // its instance may still run
			Harnesses: map[string]string{harness.Claude: "2.1.1", harness.OpenCode: pins[harness.OpenCode]}}}}
	rec := httptest.NewRecorder()
	a.ListHarnesses(rec, httptest.NewRequest("GET", "/api/harnesses", nil))
	var out []apitypes.Harness
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil || rec.Code != http.StatusOK || len(out) != 2 {
		t.Fatalf("answer %d %s: %v", rec.Code, rec.Body, err)
	}
	cl, oc := out[0], out[1]
	if cl.ID != harness.Claude || cl.Name != "Claude Code" || cl.Pinned != pins[harness.Claude] ||
		cl.Latest != "2.1.400" || cl.CheckedAt == nil || !cl.UpdateAvailable ||
		!cl.Outdated || cl.SdkVersion != "0.3.0" {
		t.Errorf("claude = %+v", cl)
	}
	if oc.ID != harness.OpenCode || oc.Name != "OpenCode" || oc.Latest != "" || oc.CheckedAt != nil ||
		oc.UpdateAvailable || oc.Outdated || oc.SdkVersion != "" {
		t.Errorf("opencode = %+v", oc)
	}

	// A sandbox that never reported makes nothing outdated.
	a.Sandboxes = rows{{State: sandboxes.StateWarm}}
	rec = httptest.NewRecorder()
	a.ListHarnesses(rec, httptest.NewRequest("GET", "/api/harnesses", nil))
	if body := rec.Body.String(); !noneOutdated(body) {
		t.Errorf("warm sandbox: %s", body)
	}

	// No sandbox row yet: nothing outdated, and the field is sent as false.
	a.Sandboxes = rows{}
	rec = httptest.NewRecorder()
	a.ListHarnesses(rec, httptest.NewRequest("GET", "/api/harnesses", nil))
	if body := rec.Body.String(); !noneOutdated(body) {
		t.Errorf("no sandbox: %s", body)
	}

	a.Sandboxes = failing{}
	rec = httptest.NewRecorder()
	a.ListHarnesses(rec, httptest.NewRequest("GET", "/api/harnesses", nil))
	if rec.Code != http.StatusInternalServerError {
		t.Errorf("store error answered %d", rec.Code)
	}
}

func noneOutdated(body string) bool {
	var out []map[string]json.RawMessage
	if json.Unmarshal([]byte(body), &out) != nil || len(out) == 0 {
		return false
	}
	for _, h := range out {
		if string(h["outdated"]) != "false" {
			return false
		}
	}
	return true
}

func TestSDKVersion(t *testing.T) {
	dir := t.TempDir()
	if v := SDKVersion(dir); v != "" {
		t.Errorf("without a bundle: %q", v)
	}
	pkg := filepath.Join(dir, "node_modules", "@anthropic-ai", "claude-agent-sdk")
	if err := os.MkdirAll(pkg, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(pkg, "package.json"), []byte(`{"name":"x","version":"0.3.0"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if v := SDKVersion(dir); v != "0.3.0" {
		t.Errorf("SDKVersion = %q", v)
	}
}
