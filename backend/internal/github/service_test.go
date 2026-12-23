package github

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/trick77/ship/kit/waittest"

	"github.com/trick77/flow/internal/apitypes"
	"github.com/trick77/flow/internal/credentials"
	"github.com/trick77/flow/internal/flowdproto"
	"github.com/trick77/flow/internal/projects"
	"github.com/trick77/flow/internal/store"
)

// fakeGitHub is GitHub's OAuth and REST endpoints as Flow uses them, with rotating refresh tokens: a refresh
// invalidates the refresh token it used and the access token it replaces.
type fakeGitHub struct {
	t   *testing.T
	srv *httptest.Server

	mu sync.Mutex
	// polls answers device-token polls in order: an OAuth error code, or "ok".
	polls       []string
	pollCalls   int
	deviceCalls int
	access      string
	refresh     string
	gen         int
	// refreshError answers every refresh with this OAuth error; refreshStatus with a bare status.
	refreshError  string
	refreshStatus int
	refreshCalls  atomic.Int32
	refreshDelay  time.Duration
	// private repositories the installations hold, by installation; public repositories only the anonymous
	// lookup knows.
	installations map[int64][]Repo
	// installs is GET /user/installations' list (app_slug, permissions, account per installation); nil answers
	// installations 1 and 2 with ids only. installsStatus answers it with a bare status.
	installs       []map[string]any
	installsStatus int
	// userStatus answers every GET /user with this status; userFails answers that many with 502.
	userStatus int
	userFails  int
}

func newFake(t *testing.T) *fakeGitHub {
	f := &fakeGitHub{t: t, installations: map[int64][]Repo{
		1: {{FullName: "octo/zeta", DefaultBranch: "main", Private: true},
			{FullName: "octo/Alpha", DefaultBranch: "trunk", Private: true, Description: "first"}},
		2: {{FullName: "org/mid", DefaultBranch: "develop"}, {FullName: "octo/zeta", DefaultBranch: "main", Private: true}},
	}}
	f.srv = httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fakeGitHub) client() *Client {
	return &Client{ClientID: "Iv23test", Web: f.srv.URL, API: f.srv.URL, HTTP: f.srv.Client()}
}

func (f *fakeGitHub) oauth(w http.ResponseWriter, code string, extra map[string]any) {
	body := map[string]any{"error": code}
	for k, v := range extra {
		body[k] = v
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(body) // status 200, as GitHub answers OAuth errors
}

// issue makes a new pair; callers hold mu.
func (f *fakeGitHub) issue(w http.ResponseWriter) {
	f.gen++
	f.access, f.refresh = fmt.Sprintf("ghu_access%d", f.gen), fmt.Sprintf("ghr_refresh%d", f.gen)
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{"access_token": f.access, "expires_in": 28800,
		"refresh_token": f.refresh, "refresh_token_expires_in": 15897600, "scope": "", "token_type": "bearer"})
}

func (f *fakeGitHub) serve(w http.ResponseWriter, r *http.Request) {
	if r.URL.RawQuery != "" && strings.Contains(r.URL.RawQuery, "gh") {
		f.t.Errorf("a token in a URL: %s", r.URL)
	}
	if r.Method == http.MethodPost {
		if r.Header.Get("Accept") != "application/json" {
			f.t.Errorf("%s without Accept: application/json", r.URL.Path)
		}
		_ = r.ParseForm()
		if r.PostForm.Get("client_id") != "Iv23test" || r.PostForm.Has("client_secret") {
			f.t.Errorf("%s: form %v", r.URL.Path, r.PostForm.Get("client_id"))
		}
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	switch {
	case r.Method == http.MethodPost && r.URL.Path == "/login/device/code":
		f.deviceCalls++
		_ = json.NewEncoder(w).Encode(map[string]any{"device_code": fmt.Sprintf("dc-%d", f.deviceCalls),
			"user_code": "WDJB-MJHT", "verification_uri": "https://github.com/login/device", "expires_in": 900,
			"interval": 5})
	case r.Method == http.MethodPost && r.URL.Path == "/login/oauth/access_token":
		switch r.PostForm.Get("grant_type") {
		case deviceGrant:
			f.pollCalls++
			if len(f.polls) == 0 {
				f.oauth(w, "authorization_pending", nil)
				return
			}
			a := f.polls[0]
			f.polls = f.polls[1:]
			switch a {
			case "ok":
				f.issue(w)
			case "slow_down":
				f.oauth(w, a, map[string]any{"interval": 10})
			default:
				f.oauth(w, a, nil)
			}
		case "refresh_token":
			f.refreshCalls.Add(1)
			if f.refreshDelay > 0 {
				time.Sleep(f.refreshDelay)
			}
			switch {
			case f.refreshStatus != 0:
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(f.refreshStatus)
			case f.refreshError != "":
				f.oauth(w, f.refreshError, nil)
			case r.PostForm.Get("refresh_token") != f.refresh:
				f.oauth(w, "bad_refresh_token", nil)
			default:
				f.issue(w)
			}
		default:
			f.oauth(w, "unsupported_grant_type", nil)
		}
	default:
		if r.Header.Get("Authorization") != "Bearer "+f.access || f.access == "" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		f.rest(w, r)
	}
}

func (f *fakeGitHub) rest(w http.ResponseWriter, r *http.Request) {
	switch {
	case r.URL.Path == "/user":
		if f.userStatus != 0 {
			w.WriteHeader(f.userStatus)
			return
		}
		if f.userFails > 0 {
			f.userFails--
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"login": "octo", "id": 42})
	case r.URL.Path == "/user/installations":
		if f.installsStatus != 0 {
			w.WriteHeader(f.installsStatus)
			return
		}
		list := f.installs
		if list == nil {
			list = []map[string]any{{"id": 1}, {"id": 2}}
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"total_count": len(list), "installations": list})
	case strings.HasPrefix(r.URL.Path, "/user/installations/"):
		id, _ := strconv.ParseInt(strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/user/installations/"),
			"/repositories"), 10, 64)
		for _, in := range f.installs {
			if in["id"] == id && in["suspended_at"] != nil {
				w.WriteHeader(http.StatusForbidden)
				return
			}
		}
		list := f.installations[id] // f.mu is held by serve
		_ = json.NewEncoder(w).Encode(map[string]any{"total_count": len(list), "repositories": list})
	case r.URL.Path == "/repos/octo/Alpha/releases/latest":
		_ = json.NewEncoder(w).Encode(map[string]any{"tag_name": "v1.2.3", "published_at": "2026-12-05T10:20:00Z"})
	case r.URL.Path == "/repos/octo/broken/releases/latest":
		w.WriteHeader(http.StatusBadGateway)
	case r.URL.Path == "/repos/octo/Alpha/pulls/1":
		_ = json.NewEncoder(w).Encode(map[string]any{"state": "open"})
	case r.URL.Path == "/repos/octo/Alpha/pulls/2":
		_ = json.NewEncoder(w).Encode(map[string]any{"state": "open", "draft": true})
	case r.URL.Path == "/repos/octo/Alpha/pulls/3":
		_ = json.NewEncoder(w).Encode(map[string]any{"state": "closed", "merged": true})
	case r.URL.Path == "/repos/octo/Alpha/pulls/5":
		_ = json.NewEncoder(w).Encode(map[string]any{"state": "open", "auto_merge": map[string]any{"merge_method": "rebase"}})
	case r.URL.Path == "/repos/octo/Alpha/releases":
		_ = json.NewEncoder(w).Encode([]map[string]any{
			{"tag_name": "v1.4.0", "draft": true, "published_at": nil},
			{"tag_name": "v1.3.0-rc1", "prerelease": true, "published_at": "2026-12-05T10:20:00Z"},
			{"tag_name": "v1.2.3", "published_at": "2026-12-01T10:20:00Z"}})
	case r.URL.Path == "/repos/octo/Alpha/actions/runs/1":
		_ = json.NewEncoder(w).Encode(map[string]any{"status": "completed", "conclusion": "failure"})
	case r.URL.Path == "/repos/octo/Alpha/actions/runs/2":
		_ = json.NewEncoder(w).Encode(map[string]any{"status": "completed", "conclusion": "success"})
	case r.URL.Path == "/repos/octo/Alpha/actions/runs/3":
		_ = json.NewEncoder(w).Encode(map[string]any{"status": "in_progress", "conclusion": nil})
	case strings.HasPrefix(r.URL.Path, "/repos/"):
		name := strings.TrimPrefix(r.URL.Path, "/repos/")
		for _, list := range f.installations {
			for _, rp := range list {
				if rp.FullName == name {
					_ = json.NewEncoder(w).Encode(rp)
					return
				}
			}
		}
		w.WriteHeader(http.StatusNotFound)
	default:
		w.WriteHeader(http.StatusNotFound)
	}
}

// clock is a settable time.
type clock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *clock) now() time.Time { c.mu.Lock(); defer c.mu.Unlock(); return c.t }
func (c *clock) add(d time.Duration) {
	c.mu.Lock()
	c.t = c.t.Add(d)
	c.mu.Unlock()
}

type harness struct {
	f       *fakeGitHub
	s       *Service
	clock   *clock
	store   credentials.Store
	sealer  credentials.Sealer
	changed *atomic.Int32
	logs    *syncBuffer
}

type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.b.Write(p)
}
func (b *syncBuffer) String() string { b.mu.Lock(); defer b.mu.Unlock(); return b.b.String() }

func newHarness(t *testing.T) *harness {
	t.Helper()
	db, err := store.Open(t.Context(), filepath.Join(t.TempDir(), "flow.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	sealer, _ := credentials.NewAESSealer(bytes.Repeat([]byte{5}, 32))
	h := &harness{f: newFake(t), clock: &clock{t: time.Date(2026, 11, 27, 9, 0, 0, 0, time.UTC)},
		store: credentials.SQL{DB: db}, sealer: sealer, changed: &atomic.Int32{}, logs: &syncBuffer{}}
	h.s = h.service()
	t.Cleanup(func() {
		if out := h.logs.String(); strings.Contains(out, "ghu_") || strings.Contains(out, "ghr_") ||
			strings.Contains(out, "dc-") {
			t.Errorf("a token or device code in the log:\n%s", out)
		}
	})
	return h
}

// service is a Service on the harness's store, fake and clock: a second one is Flow after a restart.
func (h *harness) service() *Service {
	return &Service{Client: h.f.client(), Store: h.store, Sealer: h.sealer, Now: h.clock.now,
		Log: slog.New(slog.NewTextHandler(h.logs, nil)), Changed: func() { h.changed.Add(1) },
		Anonymous: func(_ context.Context, name string) (string, error) {
			if name == "public/repo" {
				return "master", nil
			}
			return "", &projects.StatusError{Repo: name, Status: http.StatusUnauthorized}
		}}
}

func call(t *testing.T, fn http.HandlerFunc, method string) *httptest.ResponseRecorder {
	t.Helper()
	w := httptest.NewRecorder()
	fn(w, httptest.NewRequest(method, "/", nil))
	return w
}

func pollState(t *testing.T, s *Service) apitypes.GitHubConnection {
	t.Helper()
	w := call(t, s.PollDeviceFlow, http.MethodPost)
	if w.Code != http.StatusOK {
		t.Fatalf("poll: %d %s", w.Code, w.Body)
	}
	var c apitypes.GitHubConnection
	if err := json.Unmarshal(w.Body.Bytes(), &c); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(w.Body.String(), "dc-") || strings.Contains(w.Body.String(), "gh") {
		t.Errorf("poll answer carries a code or token: %s", w.Body)
	}
	return c
}

// connect runs the device flow to its end.
func (h *harness) connect(t *testing.T) {
	t.Helper()
	h.f.mu.Lock()
	h.f.polls = []string{"ok"}
	h.f.mu.Unlock()
	if w := call(t, h.s.StartDeviceFlow, http.MethodPost); w.Code != http.StatusOK {
		t.Fatalf("start: %d %s", w.Code, w.Body)
	}
	h.clock.add(5 * time.Second)
	if c := pollState(t, h.s); c.State != apitypes.GitHubStateConnected {
		t.Fatalf("connect: %+v", c)
	}
}

func TestDeviceFlow(t *testing.T) {
	h := newHarness(t)
	s, f := h.s, h.f
	published := 0
	s.Publish = func() { published++ }
	f.polls = []string{"authorization_pending", "slow_down", "ok"}
	w := call(t, s.StartDeviceFlow, http.MethodPost)
	var df apitypes.DeviceFlow
	if err := json.Unmarshal(w.Body.Bytes(), &df); err != nil || w.Code != 200 || df.UserCode != "WDJB-MJHT" ||
		df.IntervalSeconds != 5 || !df.ExpiresAt.Equal(h.clock.now().Add(15*time.Minute)) || df.ExpiresInSeconds != 900 ||
		df.VerificationURI != "https://github.com/login/device" || strings.Contains(w.Body.String(), "dc-") {
		t.Fatalf("start: %d %s", w.Code, w.Body)
	}
	if c := s.Connection(t.Context()); c.State != apitypes.GitHubStatePending || !c.Available {
		t.Errorf("connection while a code is out: %+v", c)
	}
	// One flow at a time: a second start hands out the same code, with the seconds it has left.
	h.clock.add(time.Second)
	w = call(t, s.StartDeviceFlow, http.MethodPost)
	_ = json.Unmarshal(w.Body.Bytes(), &df)
	if f.deviceCalls != 1 || df.ExpiresInSeconds != 899 {
		t.Errorf("device codes requested: %d, seconds left %d", f.deviceCalls, df.ExpiresInSeconds)
	}
	// Polls faster than GitHub's interval are answered from memory.
	pollState(t, s)
	if f.pollCalls != 0 {
		t.Errorf("GitHub polled %d times before the interval", f.pollCalls)
	}
	h.clock.add(5 * time.Second)
	if c := pollState(t, s); c.State != apitypes.GitHubStatePending || c.IntervalSeconds != 0 {
		t.Errorf("pending: %+v", c)
	}
	h.clock.add(5 * time.Second)
	if c := pollState(t, s); c.State != apitypes.GitHubStatePending || c.IntervalSeconds != 10 {
		t.Errorf("slow_down: %+v", c)
	}
	h.clock.add(5 * time.Second) // within the lengthened interval
	pollState(t, s)
	if f.pollCalls != 2 {
		t.Errorf("GitHub polled %d times, want 2 (slow_down respected)", f.pollCalls)
	}
	h.clock.add(5 * time.Second)
	c := pollState(t, s)
	if c.State != apitypes.GitHubStateConnected || c.Login != "octo" || c.TokenExpiresAt == nil ||
		!c.TokenExpiresAt.Equal(h.clock.now().Add(8*time.Hour)) || c.RefreshExpiresAt == nil || c.ConnectedAt == nil {
		t.Fatalf("connected: %+v", c)
	}
	if h.changed.Load() != 1 || published < 2 {
		t.Errorf("changed %d, published %d", h.changed.Load(), published)
	}
	// Stored sealed: the row holds no token in the clear, opens to both tokens and the account.
	row, err := h.store.Get(t.Context(), credentials.KindGitHub, "")
	if err != nil || row.Login != "octo" || bytes.Contains(row.Sealed, []byte("ghr_")) ||
		bytes.Contains(row.Sealed, []byte("ghu_")) {
		t.Fatalf("row %+v %v", row, err)
	}
	plain, _ := h.sealer.Open(row.Sealed)
	var tok credentials.GitHubTokens
	_ = json.Unmarshal(plain, &tok)
	if tok.RefreshToken != "ghr_refresh1" || tok.AccessToken != "ghu_access1" || tok.AccountID != 42 {
		t.Errorf("sealed %+v", tok)
	}
	if got := s.Token(t.Context()); got.State != flowdproto.GitHubConnected || got.Token != "ghu_access1" ||
		got.Login != "octo" {
		t.Errorf("token %+v", got)
	}
	// After a restart the stored connection is read back as it was, nothing renewed.
	if got := h.service().Token(t.Context()); got.Token != "ghu_access1" || f.refreshCalls.Load() != 0 {
		t.Errorf("after restart: %+v, refreshes %d", got, f.refreshCalls.Load())
	}
}

func TestDeviceFlow_errors(t *testing.T) {
	for answer, want := range map[string]apitypes.GitHubState{
		"access_denied": apitypes.GitHubStateDisconnected,
		"expired_token": apitypes.GitHubStateExpired,
	} {
		t.Run(answer, func(t *testing.T) {
			h := newHarness(t)
			h.f.polls = []string{answer}
			call(t, h.s.StartDeviceFlow, http.MethodPost)
			h.clock.add(5 * time.Second)
			if c := pollState(t, h.s); c.State != want {
				t.Errorf("poll: %+v", c)
			}
			if h.changed.Load() != 0 || h.s.Token(t.Context()).State != flowdproto.GitHubDisconnected {
				t.Error("an unconfirmed flow connected")
			}
		})
	}
}

func TestToken_renewal(t *testing.T) {
	h := newHarness(t)
	h.connect(t)
	h.changed.Store(0)
	// Not due yet: the token as it is, GitHub not asked.
	h.clock.add(7*time.Hour + 40*time.Minute)
	if got := h.s.Token(t.Context()); got.Token != "ghu_access1" || h.f.refreshCalls.Load() != 0 {
		t.Fatalf("before due: %+v", got)
	}
	// Due (15 minutes before the end): renewed once, the rotated refresh token stored, the change pushed.
	h.clock.add(10 * time.Minute)
	got := h.s.Token(t.Context())
	if got.State != flowdproto.GitHubConnected || got.Token != "ghu_access2" ||
		!got.ExpiresAt.Equal(h.clock.now().Add(8*time.Hour)) || h.f.refreshCalls.Load() != 1 || h.changed.Load() != 1 {
		t.Fatalf("renewed: %+v (refreshes %d, changed %d)", got, h.f.refreshCalls.Load(), h.changed.Load())
	}
	row, _ := h.store.Get(t.Context(), credentials.KindGitHub, "")
	plain, _ := h.sealer.Open(row.Sealed)
	var tok credentials.GitHubTokens
	_ = json.Unmarshal(plain, &tok)
	if tok.RefreshToken != "ghr_refresh2" || row.ExpiresAt == nil || !row.ExpiresAt.Equal(got.ExpiresAt) {
		t.Errorf("stored %+v %+v", tok, row)
	}
	// The Run loop renews by itself.
	h.clock.add(7*time.Hour + 50*time.Minute)
	ctx, cancel := context.WithCancel(t.Context())
	h.s.Tick = time.Millisecond
	done := make(chan struct{})
	go func() { h.s.Run(ctx); close(done) }()
	waittest.For(t, "Run's renewal", func() bool { return h.f.refreshCalls.Load() >= 2 })
	cancel()
	<-done
	if h.f.refreshCalls.Load() != 2 || h.changed.Load() != 2 {
		t.Errorf("Run: refreshes %d, changed %d", h.f.refreshCalls.Load(), h.changed.Load())
	}
}

// Two renewals at once would burn each other's refresh token: one goes to GitHub, the rest wait for its result.
func TestToken_concurrent(t *testing.T) {
	h := newHarness(t)
	h.connect(t)
	h.clock.add(7*time.Hour + 50*time.Minute)
	h.f.mu.Lock()
	h.f.refreshDelay = 50 * time.Millisecond
	h.f.mu.Unlock()
	var wg sync.WaitGroup
	tokens := make(chan string, 20)
	for range 20 {
		wg.Go(func() { tokens <- h.s.Token(t.Context()).Token })
	}
	wg.Wait()
	close(tokens)
	for tok := range tokens {
		if tok != "ghu_access2" {
			t.Errorf("token %q", tok)
		}
	}
	if n := h.f.refreshCalls.Load(); n != 1 {
		t.Errorf("refreshes %d, want 1", n)
	}
}

// GitHub refuses the refresh token (revoked by the owner on GitHub, say): reconnect needed, published and pushed,
// never tried again. Connecting again replaces the lost connection.
func TestToken_rejected(t *testing.T) {
	h := newHarness(t)
	h.connect(t)
	published := 0
	h.s.Publish = func() { published++ }
	h.changed.Store(0)
	h.f.mu.Lock()
	h.f.refreshError = "bad_refresh_token"
	h.f.mu.Unlock()
	h.clock.add(7*time.Hour + 50*time.Minute)
	if got := h.s.Token(t.Context()); got.State != flowdproto.GitHubDisconnected || got.Token != "" {
		t.Errorf("refused: %+v", got)
	}
	if c := h.s.Connection(t.Context()); c.State != apitypes.GitHubStateExpired {
		t.Errorf("connection %+v", c)
	}
	h.s.Token(t.Context())
	if n := h.f.refreshCalls.Load(); n != 1 || h.changed.Load() != 1 || published != 1 {
		t.Errorf("refreshes %d, changed %d, published %d", n, h.changed.Load(), published)
	}
	h.f.mu.Lock()
	h.f.refreshError = ""
	h.f.mu.Unlock()
	h.connect(t)
	if got := h.s.Token(t.Context()); got.State != flowdproto.GitHubConnected {
		t.Errorf("reconnected: %+v", got)
	}
}

// A passing failure keeps the authorization: the token is handed out while valid, and renewed once GitHub is back.
func TestToken_transient(t *testing.T) {
	h := newHarness(t)
	h.connect(t)
	h.f.mu.Lock()
	h.f.refreshStatus = http.StatusBadGateway
	h.f.mu.Unlock()
	h.changed.Store(0)
	h.clock.add(7*time.Hour + 50*time.Minute)
	if got := h.s.Token(t.Context()); got.State != flowdproto.GitHubConnected || got.Token != "ghu_access1" {
		t.Errorf("still valid: %+v", got)
	}
	h.clock.add(10 * time.Minute)
	if got := h.s.Token(t.Context()); got.State != flowdproto.GitHubExpired || got.Token != "" {
		t.Errorf("past its end: %+v", got)
	}
	if c := h.s.Connection(t.Context()); c.State != apitypes.GitHubStateConnected {
		t.Errorf("a passing failure lost the connection: %+v", c)
	}
	h.f.mu.Lock()
	h.f.refreshStatus = 0
	h.f.mu.Unlock()
	h.clock.add(DefaultTick)
	if got := h.s.Token(t.Context()); got.Token != "ghu_access2" || h.changed.Load() != 1 {
		t.Errorf("recovered: %+v", got)
	}
}

// failingStore refuses Put while fail is set.
type failingStore struct {
	credentials.Store
	fail atomic.Bool
}

func (f *failingStore) Put(ctx context.Context, c credentials.Credential) error {
	if f.fail.Load() {
		return errors.New("disk full")
	}
	return f.Store.Put(ctx, c)
}

// The new refresh token is written before the new access token is handed out; a failed write keeps the pair in
// memory and is tried again, GitHub is not asked again with the burned token.
func TestToken_writeFails(t *testing.T) {
	h := newHarness(t)
	fs := &failingStore{Store: h.store}
	h.s.Store = fs
	h.connect(t)
	h.clock.add(7*time.Hour + 50*time.Minute)
	fs.fail.Store(true)
	if got := h.s.Token(t.Context()); got.State != flowdproto.GitHubExpired || got.Token != "" {
		t.Fatalf("unstored: %+v", got)
	}
	fs.fail.Store(false)
	if got := h.s.Token(t.Context()); got.Token != "ghu_access2" || h.f.refreshCalls.Load() != 1 {
		t.Errorf("after the write: %+v, refreshes %d", got, h.f.refreshCalls.Load())
	}
	if got := h.service().Token(t.Context()); got.Token != "ghu_access2" {
		t.Errorf("stored: %+v", got)
	}
}

func TestDisconnect(t *testing.T) {
	h := newHarness(t)
	h.connect(t)
	h.changed.Store(0)
	if w := call(t, h.s.Disconnect, http.MethodDelete); w.Code != http.StatusNoContent {
		t.Fatalf("disconnect: %d %s", w.Code, w.Body)
	}
	if _, err := h.store.Get(t.Context(), credentials.KindGitHub, ""); !errors.Is(err, credentials.ErrNotFound) {
		t.Errorf("row left: %v", err)
	}
	if got := h.s.Token(t.Context()); got.State != flowdproto.GitHubDisconnected || got.Token != "" {
		t.Errorf("token %+v", got)
	}
	if c := h.s.Connection(t.Context()); c.State != apitypes.GitHubStateDisconnected || c.Login != "" {
		t.Errorf("connection %+v", c)
	}
	if h.changed.Load() != 1 {
		t.Errorf("changed %d", h.changed.Load())
	}
}

func TestListRepos(t *testing.T) {
	h := newHarness(t)
	list := func(q string) (int, []apitypes.GitHubRepo, string) {
		w := httptest.NewRecorder()
		h.s.ListRepos(w, httptest.NewRequest(http.MethodGet, "/api/github/repos?query="+q, nil))
		var out apitypes.GitHubRepoList
		_ = json.Unmarshal(w.Body.Bytes(), &out)
		return w.Code, out.Items, w.Body.String()
	}
	if code, _, body := list(""); code != http.StatusConflict || !strings.Contains(body, "github_not_connected") {
		t.Errorf("not connected: %d %s", code, body)
	}
	h.connect(t)
	code, items, body := list("")
	if code != 200 || len(items) != 3 || items[0].FullName != "octo/Alpha" || items[0].DefaultBranch != "trunk" ||
		!items[0].Private || items[0].Description != "first" || items[1].FullName != "octo/zeta" ||
		items[2].FullName != "org/mid" {
		t.Errorf("list: %d %s", code, body)
	}
	if _, items, _ := list("ALP"); len(items) != 1 || items[0].FullName != "octo/Alpha" {
		t.Errorf("query: %+v", items)
	}
	if strings.Contains(body, "ghu_") {
		t.Error("token in the answer")
	}
}

// A suspended installation, whose repositories GitHub refuses, is left out and does not fail the others' list.
func TestListRepos_skipsASuspendedInstallation(t *testing.T) {
	h := newHarness(t)
	h.connect(t)
	suspended := installation(2, "flow-app", "org", "Organization", allGranted())
	suspended["suspended_at"] = "2026-12-01T10:00:00Z"
	h.f.mu.Lock()
	h.f.installs = []map[string]any{suspended, installation(1, "flow-app", "octo", "User", allGranted())}
	h.f.mu.Unlock()
	for _, q := range []string{"", "o"} {
		w := httptest.NewRecorder()
		h.s.ListRepos(w, httptest.NewRequest(http.MethodGet, "/api/github/repos?query="+q, nil))
		var out apitypes.GitHubRepoList
		_ = json.Unmarshal(w.Body.Bytes(), &out)
		if w.Code != http.StatusOK || len(out.Items) == 0 {
			t.Errorf("query %q: %d %s", q, w.Code, w.Body)
		}
	}
}

// allGranted is every permission Flow needs at its level, plus one it does not need.
func allGranted() map[string]any {
	return map[string]any{"actions": "write", "contents": "write", "metadata": "read", "pull_requests": "write",
		"workflows": "write", "issues": "read"}
}

// GET /user failing right after the owner confirmed keeps the tokens with the flow: a brief outage is survived on the
// next poll; a 4xx ends the code at once, an outage past accountWait ends it too.
func TestDeviceFlow_userFails(t *testing.T) {
	h := newHarness(t)
	h.f.polls, h.f.userFails = []string{"ok"}, 1
	call(t, h.s.StartDeviceFlow, http.MethodPost)
	h.clock.add(5 * time.Second)
	if c := pollState(t, h.s); c.State != apitypes.GitHubStatePending {
		t.Fatalf("poll with /user failing: %+v", c)
	}
	h.clock.add(5 * time.Second)
	if c := pollState(t, h.s); c.State != apitypes.GitHubStateConnected || h.f.pollCalls != 1 {
		t.Fatalf("next poll: %+v (GitHub polled %d)", c, h.f.pollCalls)
	}

	h = newHarness(t)
	h.f.polls, h.f.userStatus = []string{"ok"}, http.StatusForbidden
	call(t, h.s.StartDeviceFlow, http.MethodPost)
	h.clock.add(5 * time.Second)
	if w := call(t, h.s.PollDeviceFlow, http.MethodPost); w.Code != http.StatusBadGateway {
		t.Errorf("4xx: %d %s", w.Code, w.Body)
	}

	h = newHarness(t)
	h.f.polls, h.f.userFails = []string{"ok"}, 1000
	call(t, h.s.StartDeviceFlow, http.MethodPost)
	h.clock.add(5 * time.Second)
	if c := pollState(t, h.s); c.State != apitypes.GitHubStatePending {
		t.Fatalf("outage: %+v", c)
	}
	h.clock.add(15 * time.Minute)
	if c := h.s.Connection(t.Context()); c.State != apitypes.GitHubStateDisconnected {
		t.Errorf("connection past accountWait: %+v", c)
	}
	if w := call(t, h.s.PollDeviceFlow, http.MethodPost); w.Code != http.StatusBadGateway {
		t.Errorf("poll past accountWait: %d %s", w.Code, w.Body)
	}
	if c := pollState(t, h.s); c.State != apitypes.GitHubStateDisconnected || !c.NoCode {
		t.Errorf("after: %+v", c)
	}
}

func installation(id int64, slug, login, kind string, perms map[string]any) map[string]any {
	return map[string]any{"id": id, "app_slug": slug, "permissions": perms, "suspended_at": nil,
		"account": map[string]any{"login": login, "type": kind}}
}

func TestListInstallations(t *testing.T) {
	h := newHarness(t)
	h.connect(t)
	actionsRead := allGranted()
	actionsRead["actions"] = "read"
	h.f.mu.Lock()
	h.f.installs = []map[string]any{
		installation(11, "flow-app", "octo", "User", allGranted()),
		installation(12, "flow-app", "acme", "Organization", actionsRead),
	}
	h.f.mu.Unlock()
	w := httptest.NewRecorder()
	h.s.ListInstallations(w, httptest.NewRequest(http.MethodGet, "/api/github/installations", nil))
	var out apitypes.GitHubInstallations
	_ = json.Unmarshal(w.Body.Bytes(), &out)
	body := w.Body.String()
	if w.Code != http.StatusOK || len(out.Installations) != 2 {
		t.Fatalf("list: %d %s", w.Code, body)
	}
	in := out.Installations
	if in[0].ID != 11 || in[0].Account != "octo" || len(in[0].Missing) != 0 ||
		in[0].InstallationURL != "https://github.com/settings/installations/11" ||
		in[0].AppSettingsURL != "https://github.com/settings/apps/flow-app/permissions" {
		t.Errorf("nothing missing: %+v", in[0])
	}
	want := apitypes.GitHubPermissionGap{Permission: "actions", Needed: "write", Granted: "read"}
	if len(in[1].Missing) != 1 || in[1].Missing[0] != want ||
		in[1].InstallationURL != "https://github.com/organizations/acme/settings/installations/12" {
		t.Errorf("actions read: %+v", in[1])
	}
	if strings.Contains(body, "ghu_") {
		t.Errorf("token in the answer: %s", body)
	}
	h.f.mu.Lock()
	h.f.installsStatus = http.StatusBadGateway
	h.f.mu.Unlock()
	w = httptest.NewRecorder()
	h.s.ListInstallations(w, httptest.NewRequest(http.MethodGet, "/api/github/installations", nil))
	if w.Code != http.StatusBadGateway || !strings.Contains(w.Body.String(), "upstream") {
		t.Errorf("GitHub 5xx: %d %s", w.Code, w.Body)
	}
	h = newHarness(t)
	w = httptest.NewRecorder()
	h.s.ListInstallations(w, httptest.NewRequest(http.MethodGet, "/api/github/installations", nil))
	if w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), "github_not_connected") {
		t.Errorf("not connected: %d %s", w.Code, w.Body)
	}
}

func TestDefaultBranch(t *testing.T) {
	h := newHarness(t)
	ctx := t.Context()
	var ae *apitypes.Error
	// Not connected: anonymous; a repository it cannot see may be private.
	if br, err := h.s.DefaultBranch(ctx, "public/repo"); br != "master" || err != nil {
		t.Errorf("public: %q %v", br, err)
	}
	if _, err := h.s.DefaultBranch(ctx, "octo/zeta"); !errors.As(err, &ae) ||
		ae.Code != apitypes.ErrorCodeGithubNotConnected {
		t.Errorf("private, not connected: %v", err)
	}
	h.connect(t)
	if br, err := h.s.DefaultBranch(ctx, "octo/Alpha"); br != "trunk" || err != nil {
		t.Errorf("private: %q %v", br, err)
	}
	// Outside the installation (404 to the token) but public: anonymous.
	if br, err := h.s.DefaultBranch(ctx, "public/repo"); br != "master" || err != nil {
		t.Errorf("public, connected: %q %v", br, err)
	}
}

func TestLatestRelease(t *testing.T) {
	h := newHarness(t)
	var ae *apitypes.Error
	if _, _, err := h.s.LatestRelease(t.Context(), "octo/Alpha"); !errors.As(err, &ae) ||
		ae.Code != apitypes.ErrorCodeGithubNotConnected {
		t.Errorf("not connected: %v", err)
	}
	h.connect(t)
	if tag, at, err := h.s.LatestRelease(t.Context(), "octo/Alpha"); tag != "v1.2.3" || at.IsZero() || err != nil {
		t.Errorf("release: %q %v %v", tag, at, err)
	}
	if tag, _, err := h.s.LatestRelease(t.Context(), "octo/zeta"); tag != "" || err != nil {
		t.Errorf("no release: %q %v", tag, err)
	}
	if _, _, err := h.s.LatestRelease(t.Context(), "octo/broken"); err == nil {
		t.Error("a failing GitHub reads as no release")
	}
}

// Only an open pull request that is no draft and that GitHub does not merge by itself waits for its merge; one GitHub
// does not show is an error, not a no.
func TestPullState(t *testing.T) {
	h := newHarness(t)
	if waits, _, err := h.s.PullState(t.Context(), "octo/Alpha", 1); waits || err == nil {
		t.Errorf("not connected: %t %v", waits, err)
	}
	h.connect(t)
	for number, want := range map[int][2]bool{1: {true, false}, 2: {}, 3: {false, true}, 5: {}} {
		waits, closed, err := h.s.PullState(t.Context(), "octo/Alpha", number)
		if [2]bool{waits, closed} != want || err != nil {
			t.Errorf("pull %d: waits %t, closed %t, %v; want %v", number, waits, closed, err, want)
		}
	}
	if waits, closed, err := h.s.PullState(t.Context(), "octo/Alpha", 4); waits || closed || err == nil {
		t.Errorf("unknown pull: %t %t %v", waits, closed, err)
	}
}

// A failed release run is past once it succeeded, while it runs again, or by a later release, even when the run itself
// is gone.
func TestRunPast(t *testing.T) {
	h := newHarness(t)
	released := time.Date(2026, 12, 5, 10, 20, 0, 0, time.UTC) // the fake's newest release, a pre-release
	const page = "https://github.com/octo/Alpha/actions/runs/"
	if _, _, err := h.s.RunPast(t.Context(), page+"2", released); err == nil {
		t.Error("not connected: no error")
	}
	h.connect(t)
	before, after := released.Add(-time.Hour), released.Add(time.Hour)
	for name, c := range map[string]struct {
		run              string
		failed           time.Time
		past, done, fail bool
	}{
		"succeeded":              {run: page + "2", failed: after, past: true, done: true},
		"runs again":             {run: page + "3", failed: after, past: true},
		"failed":                 {run: page + "1", failed: after},
		"failed, released since": {run: page + "1", failed: before, past: true, done: true},
		"gone":                   {run: page + "9", failed: after, fail: true},
		"gone, released since":   {run: page + "9", failed: before, past: true, done: true},
		"no run's page":          {run: "https://example.com/octo/Alpha/actions/runs/2", failed: after, fail: true},
	} {
		past, done, err := h.s.RunPast(t.Context(), c.run, c.failed)
		if past != c.past || done != c.done || (err != nil) != c.fail {
			t.Errorf("%s: past %t, done %t, %v; want %+v", name, past, done, err, c)
		}
	}
}

type noSandboxes struct{ setups []string }

func (n *noSandboxes) SetupProject(id string) { n.setups = append(n.setups, id) }
func (n *noSandboxes) Describe(context.Context) apitypes.Sandbox {
	return apitypes.Sandbox{State: apitypes.SandboxStateNone}
}
func (n *noSandboxes) Delete(context.Context, string, func(context.Context) error) error { return nil }
func (n *noSandboxes) RemoveRepo(context.Context, string, string, func(context.Context) error) error {
	return nil
}

// A project with a private repository: refused while GitHub is not connected (the UI offers to connect), created
// with the repository's default branch once connected. flowd clones it through the credential helper.
func TestCreateProject_private(t *testing.T) {
	h := newHarness(t)
	db, err := store.Open(t.Context(), filepath.Join(t.TempDir(), "p.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	sb := &noSandboxes{}
	a := &projects.API{Store: projects.SQL{DB: db}, Sandboxes: sb, DefaultBranch: h.s.DefaultBranch}
	create := func(name string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(http.MethodPost, "/api/projects",
			strings.NewReader(`{"name":"`+name+`","repos":["https://github.com/octo/Alpha.git"]}`))
		r.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		a.CreateProject(w, r)
		return w
	}
	if w := create("before"); w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), "github_not_connected") {
		t.Errorf("not connected: %d %s", w.Code, w.Body)
	}
	h.connect(t)
	w := create("demo")
	var p apitypes.Project
	_ = json.Unmarshal(w.Body.Bytes(), &p)
	if w.Code != http.StatusCreated || len(p.Repos) != 1 || p.Repos[0].FullName != "octo/Alpha" ||
		p.Repos[0].DefaultBranch != "trunk" || len(sb.setups) != 1 {
		t.Errorf("connected: %d %s", w.Code, w.Body)
	}
}

// The token in the set flowd gets: Env carries the user token and its account, never the refresh token.
func TestEnv(t *testing.T) {
	h := newHarness(t)
	creds := &credentials.Service{Store: h.store, Sealer: h.sealer, GitHub: h.s,
		Log: slog.New(slog.NewTextHandler(h.logs, nil))}
	h.connect(t)
	e, err := creds.Env(t.Context())
	if err != nil || e.GitHubState != flowdproto.GitHubConnected || e.GitHubToken != "ghu_access1" ||
		e.GitHubLogin != "octo" || !e.GitHubTokenExpiresAt.Equal(h.clock.now().Add(8*time.Hour)) {
		t.Errorf("connected: %+v %v", e, err)
	}
	if b, _ := json.Marshal(e); strings.Contains(string(b), "ghr_") {
		t.Errorf("refresh token in the set: %s", b)
	}
	// The GitHub row is not an API key.
	if keys, _ := creds.Keys(t.Context()); len(keys) != 0 {
		t.Errorf("keys %+v", keys)
	}
}
