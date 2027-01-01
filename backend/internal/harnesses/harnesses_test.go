package harnesses

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/trick77/ship/kit/waittest"

	"github.com/trick77/flow/internal/apitypes"
	"github.com/trick77/flow/internal/harness"
	"github.com/trick77/flow/internal/sandboxes"
)

// fakeUpstream serves npm and GitHub; fail makes that side answer 500.
type fakeUpstream struct {
	npm, gh       *httptest.Server
	npmHits       atomic.Int32
	failGH        atomic.Bool
	claude, opcod atomic.Value // string
}

func newFake(t *testing.T) *fakeUpstream {
	f := &fakeUpstream{}
	f.claude.Store("2.1.400")
	f.opcod.Store("2.5.0")
	f.npm = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.npmHits.Add(1)
		if r.URL.Path != "/@anthropic-ai/claude-agent-sdk/latest" {
			http.Error(w, "no", http.StatusInternalServerError)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]string{"version": "0.3.0", "claudeCodeVersion": f.claude.Load().(string)})
	}))
	f.gh = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if f.failGH.Load() || r.URL.Path != "/repos/anomalyco/opencode/releases/latest" ||
			r.Header.Get("Authorization") != "" {
			http.Error(w, "no", http.StatusInternalServerError)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]string{"tag_name": "v" + f.opcod.Load().(string)})
	}))
	t.Cleanup(f.npm.Close)
	t.Cleanup(f.gh.Close)
	return f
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
	return &Upstream{Client: &http.Client{Timeout: waittest.HangGuard}, NPM: f.npm.URL, GitHub: f.gh.URL,
		TTL: 6 * time.Hour, ErrorTTL: 15 * time.Minute, Now: c.now, Log: slog.New(slog.DiscardHandler)}
}

func TestLatest_cached(t *testing.T) {
	f := newFake(t)
	c := newClock()
	u := f.upstream(c)
	t0 := c.now()
	got := u.Latest(t.Context())
	if got[harness.Claude] != (Version{"2.1.400", t0}) || got[harness.OpenCode] != (Version{"2.5.0", t0}) {
		t.Fatalf("Latest = %v", got)
	}
	c.add(5 * time.Hour)
	f.claude.Store("2.1.401")
	if got := u.Latest(t.Context()); got[harness.Claude].Version != "2.1.400" || f.npmHits.Load() != 1 {
		t.Errorf("within TTL: %v, hits %d", got, f.npmHits.Load())
	}
	// Past the TTL: fetched again; a side that fails keeps its last version and when it was fetched.
	f.failGH.Store(true)
	t1 := c.add(2 * time.Hour)
	if got := u.Latest(t.Context()); got[harness.Claude] != (Version{"2.1.401", t1}) || f.npmHits.Load() != 2 ||
		got[harness.OpenCode] != (Version{"2.5.0", t0}) {
		t.Errorf("after TTL: %v, hits %d", got, f.npmHits.Load())
	}
}

// rows holds the sandbox row, none when empty.
type rows []sandboxes.Sandbox

func (r rows) Get(context.Context) (sandboxes.Sandbox, error) {
	if len(r) == 0 {
		return sandboxes.Sandbox{}, sandboxes.ErrNotFound
	}
	return r[0], nil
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
	if cl.ID != harness.Claude || cl.Pinned != pins[harness.Claude] || cl.Latest != "2.1.400" || !cl.UpdateAvailable ||
		!cl.Outdated || cl.SdkVersion != "0.3.0" {
		t.Errorf("claude = %+v", cl)
	}
	if oc.ID != harness.OpenCode || oc.Latest != "" || oc.UpdateAvailable || oc.Outdated {
		t.Errorf("opencode = %+v", oc)
	}
}
