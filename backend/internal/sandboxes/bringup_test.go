package sandboxes

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/trick77/ship/kit/waittest"

	"github.com/trick77/flow/internal/apitypes"
	"github.com/trick77/flow/internal/credentials"
	"github.com/trick77/flow/internal/flowdclient"
	"github.com/trick77/flow/internal/flowdproto"
	"github.com/trick77/flow/internal/layout"
	"github.com/trick77/flow/internal/sandbox"
	"github.com/trick77/flow/internal/supervisor"
)

var testTime = time.Unix(1_000_000, 0)

// The release names the build, not only its version: a rebuild with the same version string but other bytes (an
// unstamped dev-<commit>-dirty) gets its own release directory and is delivered.
func TestRelease_namesTheBuild(t *testing.T) {
	r := newRig(t)
	bin, bundle := "bin-a", "bundle-a"
	r.m.Flowd = func(string) ([]byte, error) { return []byte(bin), nil }
	r.m.Sidecar = func() ([]byte, error) { return []byte(bundle), nil }
	first := r.release(t)
	if again := r.release(t); again != first || !strings.HasPrefix(first, "fake-") {
		t.Errorf("release %s then %s", first, again)
	}
	bin = "bin-b"
	second := r.release(t)
	bin, bundle = "bin-a", "bundle-b"
	third := r.release(t)
	if second == first || third == first || second == third {
		t.Errorf("releases %s %s %s: a different build kept a release", first, second, third)
	}
	if _, err := r.m.Ensure(t.Context()); err != nil {
		t.Fatal(err)
	}
	in, _ := r.rt.Instance("flow-sandbox")
	archive := in.Files[layout.Release(third)+"/"+layout.SidecarArchive]
	if string(archive.Content) != "bundle-b" || archive.Mode != 0o600 {
		t.Errorf("sidecar bundle not delivered into the release: %+v", archive)
	}
}

// The home and work volumes are made and attached, also to an instance made before them; a rebuild attaches the
// same volumes to the new instance.
func TestEnsure_volumes(t *testing.T) {
	r := newRig(t)
	ctx := t.Context()
	if _, err := r.m.Ensure(ctx); err != nil {
		t.Fatal(err)
	}
	r.m.Forget()
	r.m.HomeVolume, r.m.WorkVolume = "flow-home", "flow-work"
	if _, err := r.m.Ensure(ctx); err != nil {
		t.Fatal(err)
	}
	if _, ok := r.rt.Volume("flow-work"); !ok {
		t.Error("work volume not made")
	}
	want := []sandbox.Mount{{Volume: "flow-home", Path: layout.HomeVolume}, {Volume: "flow-work", Path: layout.WorkVolume}}
	if in, _ := r.rt.Instance("flow-sandbox"); !slices.Equal(in.Mounts, want) {
		t.Errorf("mounts %v", in.Mounts)
	}
	if err := r.m.Rebuild(ctx); err != nil {
		t.Fatal(err)
	}
	waitState(t, r, apitypes.SandboxStateWarm)
	if in, _ := r.rt.Instance("flow-sandbox"); !slices.Equal(in.Mounts, want) {
		t.Errorf("mounts after a rebuild %v", in.Mounts)
	}
}

// Limits are set at create and before every start: memory the host's RAM less the reserve, so a changed reserve or
// host reaches a stopped sandbox; the process limit from the settings likewise.
func TestStart_setsLimits(t *testing.T) {
	r := newRig(t)
	ctx := t.Context()
	r.m.Processes = 32768
	if _, err := r.m.Ensure(ctx); err != nil {
		t.Fatal(err)
	}
	if in, _ := r.rt.Instance("flow-sandbox"); in.Spec.Limits.Processes != 32768 {
		t.Errorf("create: processes %d, want 32768", in.Spec.Limits.Processes)
	}
	if err := r.m.Stop(ctx); err != nil {
		t.Fatal(err)
	}
	r.rt.HostRAM = 16816517120 // flow-dev
	r.m.MemoryReserveMiB, r.m.CPUs, r.m.Processes = 4096, 4, 8192
	if _, err := r.m.Ensure(ctx); err != nil {
		t.Fatal(err)
	}
	want := sandbox.Limits{MemoryBytes: 16816517120 - 4<<30, CPUs: 4, Processes: 8192}
	if in, _ := r.rt.Instance("flow-sandbox"); in.Limits != want {
		t.Errorf("limits %+v, want %+v", in.Limits, want)
	}
}

// A changed process limit reaches a running sandbox only when its processes fit below it: one below their count would
// fail every fork there. With the count unknown, only a limit not below the one it has is set.
func TestEnsure_liveProcessLimit(t *testing.T) {
	for _, c := range []struct {
		name                   string
		processes, limit, want int
	}{
		{"below the running count", 100, 50, 8192},
		{"above the running count", 100, 200, 200},
		{"count unknown, lower", 0, 4096, 8192},
		{"count unknown, higher", 0, 16384, 16384},
		{"lifted", 100, 0, 0},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := newRig(t)
			ctx := t.Context()
			r.m.Processes = 8192
			if _, err := r.m.Ensure(ctx); err != nil {
				t.Fatal(err)
			}
			r.rt.StateFunc = func(s sandbox.State) sandbox.State { s.Processes = c.processes; return s }
			r.m.Forget()
			r.m.Processes = c.limit
			if _, err := r.m.Ensure(ctx); err != nil {
				t.Fatal(err)
			}
			if in, _ := r.rt.Instance(instance); in.Limits.Processes != c.want || r.rt.Starts != 1 {
				t.Errorf("process limit %d after %d starts, want %d live", in.Limits.Processes, r.rt.Starts, c.want)
			}
		})
	}
}

// A reserve that leaves the sandbox less than 2048 MiB, or a host whose RAM cannot be read, fails the bring-up
// before anything is created: never a sandbox without a limit.
func TestEnsure_memoryReserveTooBig(t *testing.T) {
	r := newRig(t)
	ctx := t.Context()
	r.m.MemoryReserveMiB = 15 << 10 // 16 GiB host: 1 GiB left
	_, err := r.m.Ensure(ctx)
	if err == nil || !strings.Contains(err.Error(), "BACKEND_SANDBOX_MEMORY_RESERVE_MIB") {
		t.Fatalf("Ensure: %v", err)
	}
	if _, ok := r.rt.Instance("flow-sandbox"); ok {
		t.Error("instance created without a limit")
	}
	if d := r.m.Describe(ctx); d.State != "failed" || d.ErrorCode != "sandbox_unavailable" {
		t.Errorf("Describe = %+v", d)
	}
}

// Every bring-up pushes the current set; PushEnv reaches the warm sandbox and starts no stopped one.
func TestPushEnv(t *testing.T) {
	r := newRig(t)
	ctx := t.Context()
	rev := int64(0)
	r.m.Env = func(context.Context) (flowdproto.Env, error) {
		rev++
		return flowdproto.Env{Revision: rev, ClaudeOAuthToken: "fake-token"}, nil
	}
	r.m.PushEnv(ctx) // never brought up: nothing to push to, nothing made
	if _, err := r.m.Store.Get(ctx); !errors.Is(err, ErrNotFound) || r.d.fake.EnvPushes() != 0 {
		t.Errorf("PushEnv before a bring-up: row %v, pushes %d", err, r.d.fake.EnvPushes())
	}
	if _, err := r.m.Ensure(ctx); err != nil {
		t.Fatal(err)
	}
	e := r.d.fake.Env()
	if e.Revision != 1 || e.ClaudeOAuthToken != "fake-token" {
		t.Errorf("env after bring-up %+v", e)
	}
	pushes := r.d.fake.EnvPushes()
	r.m.PushEnv(ctx)
	if r.d.fake.EnvPushes() != pushes+1 {
		t.Errorf("warm: pushes %d → %d", pushes, r.d.fake.EnvPushes())
	}
	if err := r.m.Stop(ctx); err != nil {
		t.Fatal(err)
	}
	starts := r.rt.Starts
	pushes = r.d.fake.EnvPushes()
	r.m.PushEnv(ctx)
	if r.d.fake.EnvPushes() != pushes || r.rt.Starts != starts {
		t.Errorf("stopped: pushes %d → %d, starts %d → %d", pushes, r.d.fake.EnvPushes(), starts, r.rt.Starts)
	}
}

// A flowd that restarted behind the cached connection holds no set: WarmEnv pushes it again, once.
func TestWarmEnv_pushesAfterAFlowdRestart(t *testing.T) {
	r := newRig(t)
	ctx := t.Context()
	rev := int64(0)
	r.m.Env = func(context.Context) (flowdproto.Env, error) {
		rev++
		return flowdproto.Env{Revision: rev}, nil
	}
	if _, err := r.m.Ensure(ctx); err != nil {
		t.Fatal(err)
	}
	r.d.fake.Restart()
	api, err := r.m.WarmEnv(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if h, err := api.Hello(ctx); err != nil || h.EnvRevision == 0 {
		t.Errorf("after the restart: env revision %d, %v", h.EnvRevision, err)
	}
	pushes := r.d.fake.EnvPushes()
	if _, err := r.m.WarmEnv(ctx); err != nil {
		t.Fatal(err)
	}
	if n := r.d.fake.EnvPushes(); n != pushes {
		t.Errorf("a flowd that holds the set: pushes %d → %d", pushes, n)
	}
}

// A push that fails while flowd runs on with the older set is tried again by PushEnv itself; one still owed after it
// goes with the next WarmEnv, which hands flowd out all the same while it cannot be pushed.
func TestPushEnv_failedPushIsSentAgain(t *testing.T) {
	r := newRig(t)
	ctx := t.Context()
	rev, fails := int64(1), 0
	r.m.Env = func(context.Context) (flowdproto.Env, error) {
		if fails > 0 {
			fails--
			return flowdproto.Env{}, errors.New("database is locked")
		}
		return flowdproto.Env{Revision: rev}, nil
	}
	if _, err := r.m.Ensure(ctx); err != nil {
		t.Fatal(err)
	}
	rev, fails = 2, 1
	r.m.PushEnv(ctx)
	if got := r.d.fake.Env().Revision; got != 2 {
		t.Errorf("after PushEnv: flowd holds revision %d, want 2", got)
	}
	rev, fails = 3, 2
	if r.m.pushWarm(ctx) { // PushEnv's last try
		t.Fatal("the push did not fail")
	}
	for _, want := range []int64{2, 3} {
		if _, err := r.m.WarmEnv(ctx); err != nil {
			t.Fatal(err)
		}
		if got := r.d.fake.Env().Revision; got != want {
			t.Errorf("after WarmEnv: flowd holds revision %d, want %d", got, want)
		}
	}
}

// Warmed (which finishes archives made while the sandbox was stopped) hears of every bring-up that greeted flowd,
// with that flowd, and not of a call served from the cached connection.
func TestWarmed_afterEveryBringUp(t *testing.T) {
	r := newRig(t)
	ctx := t.Context()
	warmed := make(chan flowdproto.API, 4)
	r.m.Warmed = func(api flowdproto.API) { warmed <- api }
	next := func(what string) flowdproto.API {
		t.Helper()
		select {
		case api := <-warmed:
			return api
		case <-time.After(waittest.HangGuard):
			t.Fatalf("no Warmed after %s", what)
			return nil
		}
	}
	api, err := r.m.Ensure(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if got := next("the first start"); got != api {
		t.Error("Warmed got another flowd than Ensure returned")
	}
	if _, err := r.m.Warm(ctx); err != nil { // cached
		t.Fatal(err)
	}
	r.m.Forget() // as after Flow's restart: the next call greets again
	if _, err := r.m.Warm(ctx); err != nil {
		t.Fatal(err)
	}
	next("the reconnect")
}

// A sealed flowd token that no longer opens (another seal key, as dev mode makes per start) is made again and
// delivered, instead of failing every bring-up.
func TestToken_rotatesWhenUnreadable(t *testing.T) {
	r := newRig(t)
	ctx := t.Context()
	if _, err := r.m.Ensure(ctx); err != nil {
		t.Fatal(err)
	}
	old := r.d.endpoints[0].Token
	r.m.Sealer, _ = credentials.NewAESSealer(bytes.Repeat([]byte{2}, 32))
	r.m.Forget()
	r.m.Dialer = tokenDialer{d: r.d} // flowd refuses the new token until its config carries it
	if _, err := r.m.Ensure(ctx); err != nil {
		t.Fatal(err)
	}
	last := r.d.endpoints[len(r.d.endpoints)-1].Token
	in, _ := r.rt.Instance("flow-sandbox")
	if last == old || !strings.Contains(string(in.Files[layout.Config].Content), last) {
		t.Errorf("token not rotated and delivered (old %s, new %s)", old, last)
	}
}

// tokenFlowd answers only the token in the config last pushed into its instance, as flowd does.
type tokenFlowd struct {
	reachable
	token string
}

func (f tokenFlowd) Hello(ctx context.Context) (flowdproto.Hello, error) {
	if in, _ := f.rt.Instance(f.name); !strings.Contains(string(in.Files[layout.Config].Content), f.token) {
		return flowdproto.Hello{}, flowdproto.ErrUnauthorized
	}
	return f.reachable.Hello(ctx)
}

type tokenDialer struct{ d *dialer }

func (td tokenDialer) Dial(e flowdproto.Endpoint) flowdproto.API {
	return tokenFlowd{reachable: td.d.Dial(e).(reachable), token: e.Token}
}

// Bundle packs a directory the same way every time: the same files give the same release.
func TestBundle(t *testing.T) {
	dir := t.TempDir()
	for p, body := range map[string]string{"package.json": `{"type":"module"}`, "dist/main.js": "x",
		"node_modules/a/cli.js": "y"} {
		_ = os.MkdirAll(filepath.Join(dir, filepath.Dir(p)), 0o755)
		_ = os.WriteFile(filepath.Join(dir, p), []byte(body), 0o644) //nolint:gosec // test files
	}
	_ = os.MkdirAll(filepath.Join(dir, "node_modules", ".bin"), 0o755)
	_ = os.Symlink("../a/cli.js", filepath.Join(dir, "node_modules", ".bin", "cli"))
	a, err := Bundle(dir)
	if err != nil || len(a) == 0 {
		t.Fatal(err)
	}
	_ = os.Chtimes(filepath.Join(dir, "dist/main.js"), testTime, testTime)
	b, _ := Bundle(dir)
	if !bytes.Equal(a, b) {
		t.Error("the same files packed differently")
	}
}

// fakeUnits is a sandbox without session or terminal units, for flowd's Hello.
type fakeUnits struct{}

func (fakeUnits) Start(context.Context, string, []string, []string) error {
	return errors.New("no units")
}
func (fakeUnits) StartRoot(context.Context, string, []string, []string) error {
	return errors.New("no units")
}
func (fakeUnits) State(context.Context, string) (flowdproto.UnitState, error) {
	return flowdproto.UnitMissing, nil
}
func (fakeUnits) List(context.Context, string) ([]string, error) { return nil, nil }
func (fakeUnits) Stop(context.Context, string) error             { return nil }

// realDialer reaches one real flowd (the supervisor's HTTP server) whatever the endpoint's address.
type realDialer struct {
	url string
	d   *flowdclient.Dialer
}

func (r realDialer) Dial(e flowdproto.Endpoint) flowdproto.API {
	e.Address = strings.TrimPrefix(r.url, "http://")
	return r.d.Dial(e)
}

// lockedBuffer is a log destination shared by goroutines.
type lockedBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *lockedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// A secret stored through the API travels sealed, then over flowd's API into flowd, and appears in no log on the
// way: Flow's, the credentials service's, flowd's, the default logger's (where unhandled API errors go), neither
// when the push works nor when flowd refuses it.
func TestCredentialPush_logsNoSecret(t *testing.T) {
	const secret = "fake-subscription-token-FAKE-0000"
	logged := &lockedBuffer{}
	log := slog.New(slog.NewTextHandler(logged, &slog.HandlerOptions{Level: slog.LevelDebug}))
	prev := slog.Default()
	slog.SetDefault(log)
	t.Cleanup(func() { slog.SetDefault(prev) })

	r := newRig(t)
	ctx := t.Context()
	flowd := r.installedFlowd(t, log)
	var refuseEnv atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		// flowd's real handler, under whichever token Flow made for the sandbox.
		tok := strings.TrimPrefix(req.Header.Get("Authorization"), "Bearer ")
		if refuseEnv.Load() && req.URL.Path == "/v1/env" {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = w.Write([]byte(`{"code":"internal","detail":"cannot apply the set"}`))
			return
		}
		if req.URL.Path == "/v1/repos" { // no clone from GitHub in a unit test
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"repo":"trick77/toolkit","path":"/home/flow/work/demo-b3324e/toolkit","headSha":"abc"}`))
			return
		}
		flowd.Handler(tok).ServeHTTP(w, req)
	}))
	t.Cleanup(srv.Close)
	r.m.Dialer, r.m.Log = realDialer{url: srv.URL, d: flowdclient.NewDialer()}, log
	creds := &credentials.Service{Store: credentials.SQL{DB: r.db}, Sealer: r.m.Sealer, Log: log}
	r.m.Env = creds.Env
	creds.Changed = func() { r.m.PushEnv(ctx) }
	api := &credentials.API{Service: creds}
	// flowd runs this build's release: the bring-up finds it answering and pushes the set.
	if _, err := r.m.Ensure(ctx); err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest("POST", "/api/connections/api-keys",
		strings.NewReader(`{"kind":"claude_token","value":"  `+secret+`\n"}`))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	api.CreateAPIKey(w, req)
	if w.Code != 201 || strings.Contains(w.Body.String(), secret) {
		t.Fatalf("create: %d %s", w.Code, w.Body)
	}
	h, err := flowd.Hello(ctx)
	if err != nil || h.EnvRevision == 0 {
		t.Fatalf("flowd has no set: %+v %v", h, err)
	}
	rows, _ := creds.Store.List(ctx)
	if len(rows) != 1 || bytes.Contains(rows[0].Sealed, []byte(secret)) || rows[0].EnvName != "CLAUDE_CODE_OAUTH_TOKEN" {
		t.Errorf("stored %+v", rows)
	}
	w = httptest.NewRecorder()
	api.GetConnections(w, httptest.NewRequest("GET", "/api/connections", nil))
	if w.Code != 200 || strings.Contains(w.Body.String(), secret) || !strings.Contains(w.Body.String(), `"claude_token"`) {
		t.Errorf("status: %d %s", w.Code, w.Body)
	}
	// A push flowd refuses is logged without the set.
	refuseEnv.Store(true)
	r.m.pushWarm(ctx) // one try of PushEnv
	if out := logged.String(); strings.Contains(out, secret) || strings.Contains(out, "FAKE-0000") {
		t.Errorf("a log holds the secret:\n%s", out)
	} else if !strings.Contains(out, "credential stored") || !strings.Contains(out, "cannot apply the set") {
		t.Errorf("the refused push was not logged: %s", out)
	}
}

// A delivery after which the old flowd still answers (its release switch failed in the instance) fails the
// bring-up instead of recording the old release.
func TestDeliver_oldReleaseStillAnswers(t *testing.T) {
	r := newRig(t)
	ctx := t.Context()
	if _, err := r.m.Ensure(ctx); err != nil {
		t.Fatal(err)
	}
	r.m.Forget()
	r.d.fake.SetRelease("old")
	r.rt.ExecFunc = nil // the activation exits 0, the switch never happens
	_, err := r.m.Ensure(ctx)
	if err == nil || !strings.Contains(err.Error(), `"old" answers`) {
		t.Fatalf("Ensure: %v", err)
	}
	sb, _ := r.m.Store.Get(ctx)
	if sb.FlowdVersion == "old" {
		t.Errorf("old release recorded: %+v", sb)
	}
}

// installedFlowd is a real flowd running from this build's release, as one delivered before does.
func (r *rig) installedFlowd(t *testing.T, log *slog.Logger) *supervisor.Supervisor {
	t.Helper()
	root := t.TempDir()
	return supervisor.New(supervisor.Options{Version: "test", Root: root,
		Exe: filepath.Join(root, layout.Release(r.release(t)), "flowd"), Units: fakeUnits{}, Run: supervisor.ExecRunner{},
		Log: log})
}
