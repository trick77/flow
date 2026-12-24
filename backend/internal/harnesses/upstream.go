package harnesses

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/trick77/ship/kit/logging"

	"github.com/trick77/flow/internal/harness"
)

// Upstream fetches the newest versions, on request, cached. Never through the github package's client: that one
// always sends the owner's token, these are anonymous reads.
type Upstream struct {
	Client   *http.Client // nil: one with defaultTimeout
	NPM      string       // "https://registry.npmjs.org"; tests point it at httptest
	GitHub   string       // "https://api.github.com"
	TTL      time.Duration
	ErrorTTL time.Duration // after a fetch where either side failed
	Now      func() time.Time
	Log      *slog.Logger

	mu       sync.Mutex
	cached   map[string]Version
	until    time.Time
	inflight chan struct{} // closed when the running fetch has stored its result; nil when none runs
}

// Version is a harness's newest upstream version and when it was fetched.
type Version struct {
	Version   string
	CheckedAt time.Time
}

// defaultTimeout bounds one upstream request when Client is nil.
const defaultTimeout = 10 * time.Second

// maxBody bounds an upstream answer; npm's per-version document is a few kB.
const maxBody = 1 << 20

// Latest returns harness id → newest version; ids no fetch has succeeded for are absent. A failed side keeps its last
// version. Within the TTL it answers from the cache; past it, it starts a fetch (or joins the running one) and waits
// for it as long as ctx allows, then answers the cache as it is. The fetch runs on, detached from every caller.
func (u *Upstream) Latest(ctx context.Context) map[string]Version {
	u.mu.Lock()
	if u.now().Before(u.until) {
		defer u.mu.Unlock()
		return maps.Clone(u.cached)
	}
	done := u.inflight
	if done == nil {
		done = make(chan struct{})
		u.inflight = done
		go u.fetch(done)
	}
	u.mu.Unlock()
	select {
	case <-done:
	case <-ctx.Done():
	}
	u.mu.Lock()
	defer u.mu.Unlock()
	return maps.Clone(u.cached)
}

// fetch asks both upstreams, stores what succeeded and closes done.
func (u *Upstream) fetch(done chan struct{}) {
	fetches := map[string]func(context.Context) (string, error){harness.Claude: u.claude, harness.OpenCode: u.openCode}
	type result struct {
		id, v string
		err   error
	}
	results := make(chan result, len(fetches))
	for id, f := range fetches {
		go func() {
			v, err := f(context.Background())
			results <- result{id, v, err}
		}()
	}
	got, failed := map[string]string{}, false
	for range fetches {
		r := <-results
		if r.err != nil {
			u.log().Warn("upstream version check failed", "harness", r.id, logging.Err(r.err))
			failed = true
			continue
		}
		got[r.id] = r.v
	}
	now := u.now()
	ttl := u.TTL
	if failed {
		ttl = u.ErrorTTL
	}
	u.mu.Lock()
	defer u.mu.Unlock()
	if u.cached == nil {
		u.cached = map[string]Version{}
	}
	for id, v := range got {
		u.cached[id] = Version{Version: v, CheckedAt: now}
	}
	u.until, u.inflight = now.Add(ttl), nil
	close(done)
}

// claude is the Claude Code version the newest Claude Agent SDK names: the SDK and the CLI move together.
func (u *Upstream) claude(ctx context.Context) (string, error) {
	var doc struct {
		ClaudeCodeVersion string `json:"claudeCodeVersion"`
	}
	if err := u.get(ctx, u.NPM+"/@anthropic-ai/claude-agent-sdk/latest", "application/json", &doc); err != nil {
		return "", err
	}
	if doc.ClaudeCodeVersion == "" {
		return "", fmt.Errorf("npm: no claudeCodeVersion")
	}
	return doc.ClaudeCodeVersion, nil
}

// openCode is the newest OpenCode release's tag.
func (u *Upstream) openCode(ctx context.Context) (string, error) {
	var doc struct {
		TagName string `json:"tag_name"`
	}
	if err := u.get(ctx, u.GitHub+"/repos/anomalyco/opencode/releases/latest", "application/vnd.github+json",
		&doc); err != nil {
		return "", err
	}
	if v := strings.TrimPrefix(doc.TagName, "v"); v != "" {
		return v, nil
	}
	return "", fmt.Errorf("github: no tag_name")
}

func (u *Upstream) get(ctx context.Context, url, accept string, into any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Accept", accept)
	resp, err := u.client().Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("GET %s: %s", url, resp.Status)
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, maxBody)).Decode(into); err != nil {
		return fmt.Errorf("GET %s: %w", url, err)
	}
	return nil
}

// fallbackClient is the client of an Upstream without one: never http.DefaultClient, which has no timeout and a
// hung upstream would hold the fetch for good.
var fallbackClient = &http.Client{Timeout: defaultTimeout}

func (u *Upstream) client() *http.Client {
	if u.Client != nil {
		return u.Client
	}
	return fallbackClient
}

func (u *Upstream) now() time.Time {
	if u.Now != nil {
		return u.Now()
	}
	return time.Now()
}

func (u *Upstream) log() *slog.Logger {
	if u.Log != nil {
		return u.Log
	}
	return slog.Default()
}
