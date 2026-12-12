package supervisor

import (
	"context"
	"errors"
	"log/slog"
	"net/http/httptest"
	"os"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/trick77/ship/kit/waittest"

	"github.com/trick77/flow/internal/event"
	"github.com/trick77/flow/internal/flowdclient"
	"github.com/trick77/flow/internal/flowdproto"
	"github.com/trick77/flow/internal/layout"
	"github.com/trick77/flow/internal/opencode"
)

func TestProviderEnv(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		keys    map[string]string
		want    string
		skipped []string
	}{
		{
			name: "quoted",
			keys: map[string]string{"MISTRAL_API_KEY": `sk-"$ quoted`},
			want: `MISTRAL_API_KEY="sk-\"\$ quoted"` + "\n",
		},
		{
			// Claude's credentials and OpenCode's own password never pass as a provider key.
			name: "skipped",
			keys: map[string]string{"WITH=EQUALS": "x", "ANTHROPIC_API_KEY": "x", "CLAUDE_CODE_OAUTH_TOKEN": "x",
				"OPENCODE_PASSWORD": "x", "GROQ_API_KEY": "g"},
			want:    "GROQ_API_KEY=\"g\"\n",
			skipped: []string{"ANTHROPIC_API_KEY", "CLAUDE_CODE_OAUTH_TOKEN", "OPENCODE_PASSWORD", "WITH=EQUALS"},
		},
	} {
		content, skipped := providerEnv(tc.keys)
		if content != tc.want {
			t.Errorf("%s: content %q, want %q", tc.name, content, tc.want)
		}
		if !slices.Equal(skipped, tc.skipped) {
			t.Errorf("%s: skipped %v, want %v", tc.name, skipped, tc.skipped)
		}
	}
}

// opencode.env holds the password; it is kept across calls and across a flowd restarted over the same tmpfs, and
// never replaced for a file that cannot be read.
func TestOpenCodeEnvPlan(t *testing.T) {
	t.Parallel()
	s, _, _ := credSupervisor(t)
	if _, err := s.rootDir(layout.Credentials, 0o711); err != nil {
		t.Fatal(err)
	}
	path := s.p(layout.OpenCodeEnv)
	hexOnly := regexp.MustCompile(`^[0-9a-f]{64}$`)
	password := func() string {
		b, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		line, _, _ := strings.Cut(string(b), "\n")
		if !strings.HasPrefix(line, "OPENCODE_PASSWORD=") {
			t.Fatalf("no password line in %q", b)
		}
		return strings.TrimPrefix(line, "OPENCODE_PASSWORD=")
	}
	// write plans and applies, as the sync does, and reports whether the file changed.
	write := func(s *Supervisor) bool {
		t.Helper()
		plan, err := s.openCodeEnvPlan(path)
		if err != nil {
			t.Fatal(err)
		}
		if plan.differs {
			if err := applyFile(path, plan.content); err != nil {
				t.Fatal(err)
			}
		}
		return plan.differs
	}

	if !write(s) {
		t.Fatal("the first write changed nothing")
	}
	first := password()
	if !hexOnly.MatchString(first) {
		t.Errorf("password %q", first)
	}
	if fi, _ := os.Stat(path); fi.Mode().Perm() != 0o600 {
		t.Errorf("opencode.env mode %v", fi.Mode())
	}
	restarted := New(Options{Root: s.o.Root, Run: ExecRunner{}, Log: slog.New(slog.DiscardHandler)})
	if write(restarted) || password() != first {
		t.Error("a restarted flowd changed the file")
	}
}

// syncNow runs one sync as the worker would: the tests set ocNoWorker and drive it themselves.
func syncNow(t *testing.T, s *Supervisor) error {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), s.ocSyncTimeout)
	defer cancel()
	return s.syncOpenCode(ctx)
}

// openCodeStarts counts how often the sandbox's opencode serve unit was started in this process.
func openCodeStarts(units *procUnits) (n int) {
	units.mu.Lock()
	defer units.mu.Unlock()
	for _, u := range units.started {
		if u == layout.OpenCodeUnit {
			n++
		}
	}
	return n
}

// openCodeActive reports whether the sandbox's opencode serve unit runs.
func openCodeActive(units *procUnits) bool {
	st, err := units.State(context.Background(), layout.OpenCodeUnit)
	return err == nil && st == flowdproto.UnitActive
}

// newOCSupervisor is a supervisor over root with in-process units and no worker: the tests bring the unit in line
// themselves, and its retries are fast enough to wait out.
func newOCSupervisor(t *testing.T, root string, units *procUnits, log *slog.Logger) *Supervisor {
	t.Helper()
	s := New(Options{Root: root, Units: units, Run: ExecRunner{}, Exe: "flowd", Log: log})
	s.ocNoWorker = true
	s.ocRetry, s.ocRetryMax = 10*time.Millisecond, 100*time.Millisecond
	return s
}

// ocSandbox is a supervisor over a temporary root with in-process units, its log kept, and the sandbox's opencode
// serve handled by it: no worker, and an ocBusy the test drives.
type ocSandbox struct {
	*Supervisor
	units *procUnits
	log   *lockedBuffer
	busy  *atomic.Bool
}

func newOCSandbox(t *testing.T) *ocSandbox {
	t.Helper()
	root, err := os.MkdirTemp("", "oc")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(root) })
	o := &ocSandbox{units: newUnits(), log: &lockedBuffer{}, busy: &atomic.Bool{}}
	t.Cleanup(o.units.stopAll)
	o.Supervisor = newOCSupervisor(t, root, o.units, slog.New(slog.NewTextHandler(o.log, nil)))
	o.ocBusy = func(context.Context) bool { return o.busy.Load() }
	return o
}

// push keeps a newer set as a push does, without the worker.
func (o *ocSandbox) push(t *testing.T, e flowdproto.Env) {
	t.Helper()
	if err := o.PutEnv(context.Background(), e); err != nil {
		t.Fatal(err)
	}
}

// sync brings the unit in line as the worker does, failing the test on its error.
func (o *ocSandbox) sync(t *testing.T) {
	t.Helper()
	if err := syncNow(t, o.Supervisor); err != nil {
		t.Fatal(err)
	}
}

// The sandbox's opencode serve follows the set: started while there are provider keys, stopped without, restarted on
// changed keys only when no OpenCode session runs a turn.
func TestOpenCodeUnit(t *testing.T) {
	t.Parallel()
	o := newOCSandbox(t)
	keys := func(v string) map[string]string { return map[string]string{"OPENROUTER_API_KEY": v} }

	// A key starts the unit, at localhost's port, with both files it reads its environment from.
	o.push(t, flowdproto.Env{Revision: 2, ProviderKeys: keys("sk-or-one")})
	o.sync(t)
	if n := openCodeStarts(o.units); n != 1 || !openCodeActive(o.units) {
		t.Fatalf("first key: %d starts, active %v", n, openCodeActive(o.units))
	}
	o.units.mu.Lock()
	argv, props := o.units.argv[layout.OpenCodeUnit], o.units.props[layout.OpenCodeUnit]
	o.units.mu.Unlock()
	if !slices.Equal(argv, openCodeArgv()) {
		t.Errorf("argv %q", argv)
	}
	if !slices.Equal(props, o.openCodeProps()) {
		t.Errorf("props %q", props)
	}

	// A push that changes only a GitHub field: the unit runs on.
	o.push(t, flowdproto.Env{Revision: 4, ProviderKeys: keys("sk-or-one"), GitHubLogin: "octo"})
	o.sync(t)
	if n := openCodeStarts(o.units); n != 1 || !openCodeActive(o.units) {
		t.Errorf("unchanged keys: %d starts, active %v", n, openCodeActive(o.units))
	}

	// A turn running holds the restart back: the key file is already current, the unit is not restarted under the
	// answer, and the owed restart follows once the turn ended.
	o.busy.Store(true)
	o.push(t, flowdproto.Env{Revision: 6, ProviderKeys: keys("sk-or-three")})
	o.sync(t)
	if n := openCodeStarts(o.units); n != 1 {
		t.Errorf("turn running: %d starts", n)
	}
	if b, _ := os.ReadFile(o.p(layout.ProviderEnv)); !strings.Contains(string(b), "sk-or-three") {
		t.Errorf("providers.env during the turn: %q", b)
	}
	o.busy.Store(false)
	o.sync(t)
	if n := openCodeStarts(o.units); n != 2 || !openCodeActive(o.units) {
		t.Fatalf("after the turn: %d starts, active %v", n, openCodeActive(o.units))
	}

	// Keys gone: the unit goes, the password stays (a new one would be a new login for every client).
	kept, err := os.ReadFile(o.p(layout.OpenCodeEnv))
	if err != nil {
		t.Fatal(err)
	}
	o.push(t, flowdproto.Env{Revision: 7})
	o.sync(t)
	if openCodeActive(o.units) {
		t.Error("the unit runs without keys")
	}
	if _, err := os.Stat(o.p(layout.ProviderEnv)); !os.IsNotExist(err) {
		t.Errorf("providers.env without keys: %v", err)
	}
	if b, _ := os.ReadFile(o.p(layout.OpenCodeEnv)); string(b) != string(kept) {
		t.Errorf("password replaced: %q, want %q", b, kept)
	}
}

// A push never waits: the worker brings the unit in line right after it, and retries a start that failed without
// another push.
func TestOpenCodeWorker(t *testing.T) {
	t.Parallel()
	root, err := os.MkdirTemp("", "oc")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(root) })
	units := newUnits()
	t.Cleanup(units.stopAll)
	s := New(Options{Root: root, Units: units, Run: ExecRunner{}, Exe: "flowd", Log: slog.New(slog.DiscardHandler)})
	s.ocRetry, s.ocRetryMax = 10*time.Millisecond, 100*time.Millisecond
	ctx := context.Background()
	keys := func(v string) map[string]string { return map[string]string{"OPENROUTER_API_KEY": v} }

	_ = s.PutEnv(ctx, flowdproto.Env{Revision: 1, ProviderKeys: keys("sk-or-one")})
	waitOpenCodeStarts(t, units, 1)
	if !openCodeActive(units) {
		t.Fatal("the worker started no unit")
	}

	// A start that fails once is retried by the worker: no second push.
	units.failOnce("start", errors.New("systemctl start: exit status 1"))
	_ = s.PutEnv(ctx, flowdproto.Env{Revision: 2, ProviderKeys: keys("sk-or-two")})
	waitOpenCodeStarts(t, units, 2)
	if !openCodeActive(units) {
		t.Fatal("the retry started no unit")
	}
}

// waitOpenCodeStarts polls until the unit was started n times: the one place a test waits on the clock, since the
// worker runs on its own.
func waitOpenCodeStarts(t *testing.T, units *procUnits, n int) {
	t.Helper()
	waittest.For(t, "the OpenCode unit started", func() bool { return openCodeStarts(units) >= n })
	if got := openCodeStarts(units); got != n {
		t.Fatalf("%d starts, want %d", got, n)
	}
}

// A turn of an OpenCode session is what holds a restart back; a Claude session's turn never counts.
func TestOpenCodeBusy(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	ctx := context.Background()
	s := New(Options{Root: r.root, Units: r.units, Run: ExecRunner{}, Log: slog.New(slog.DiscardHandler)})
	for _, spec := range []flowdproto.SessionSpec{
		{ProjectDir: testPD, ID: "s-cl", Name: "s-cl", Provider: event.ProviderClaude, Model: "m",
			Mode: event.PermissionModeAuto, Replay: true},
		{ProjectDir: testPD, ID: "s-oc", Name: "s-oc", Provider: event.ProviderOpencode, Model: "m",
			Mode: event.PermissionModeAuto, Replay: true},
	} {
		if _, err := r.api.EnsureSession(ctx, spec); err != nil {
			t.Fatal(err)
		}
	}
	if s.openCodeBusy(ctx) {
		t.Error("busy with both sessions idle")
	}

	// A turn of the replay host ends in the permission it asks, and waits there.
	turn := func(id string) {
		t.Helper()
		c, err := event.NewCommand("m-"+id, id, event.CmdMessageSend, event.MessageSend{MessageID: "m-" + id,
			Text: "go", Origin: event.MessageOriginUser})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := r.api.Command(ctx, c); err != nil {
			t.Fatalf("%s: %v", id, err)
		}
		waittest.For(t, id+": a turn waiting for an answer", func() bool {
			st, err := r.api.Session(ctx, id)
			return err == nil && st.Status == event.SessionStatusApproval
		})
	}
	turn("s-cl")
	if s.openCodeBusy(ctx) {
		t.Error("a Claude session's turn counts as an OpenCode turn")
	}
	turn("s-oc")
	if !s.openCodeBusy(ctx) {
		t.Error("an OpenCode session's turn does not count")
	}
}

// A hold ends: a revoked key must not stay in use because a session sits at a prompt, so a marker older than ocHold
// lets the unit restart over the running turn.
func TestOpenCodeHoldEnds(t *testing.T) {
	t.Parallel()
	o := newOCSandbox(t)
	o.ocHold = time.Hour
	o.busy.Store(true) // the turn never ends
	o.push(t, flowdproto.Env{Revision: 1, ProviderKeys: map[string]string{"OPENROUTER_API_KEY": "sk-or-one"}})
	o.sync(t)
	o.push(t, flowdproto.Env{Revision: 2, ProviderKeys: map[string]string{"OPENROUTER_API_KEY": "sk-or-two"}})
	o.sync(t)
	if n := openCodeStarts(o.units); n != 1 || !openCodeActive(o.units) {
		t.Fatalf("the hold let the restart through: %d starts", n)
	}
	old := time.Now().Add(-2 * time.Hour)
	marker := o.p(layout.OpenCodeRestart)
	if err := os.Chtimes(marker, old, old); err != nil {
		t.Fatal(err)
	}
	o.sync(t)
	if n := openCodeStarts(o.units); n != 2 || !openCodeActive(o.units) {
		t.Fatalf("over the turn: %d starts, active %v", n, openCodeActive(o.units))
	}
}

// A restarted flowd holds no set until Flow pushes: a sync before that (egress settling kicks one) must not read the
// empty set as keys removed. It did, owed the running unit a stop, the push turned it into a restart, and ocHold later
// that restart cut a running turn short, keys unchanged.
func TestOpenCodeRestartedFlowd(t *testing.T) {
	t.Parallel()
	for _, busy := range []bool{true, false} {
		o := newOCSandbox(t)
		keys := map[string]string{"OPENROUTER_API_KEY": "sk-or-one"}
		o.push(t, flowdproto.Env{Revision: 1, ProviderKeys: keys})
		o.sync(t)
		files, err := os.ReadFile(o.p(layout.ProviderEnv))
		if err != nil {
			t.Fatal(err)
		}

		// The new flowd over the same sandbox, the unit running on.
		r := &ocSandbox{units: o.units, log: o.log, busy: o.busy}
		r.Supervisor = newOCSupervisor(t, o.o.Root, o.units, slog.New(slog.NewTextHandler(o.log, nil)))
		r.ocBusy = func(context.Context) bool { return r.busy.Load() }
		r.busy.Store(busy)
		r.sync(t)
		if _, err := os.Lstat(r.p(layout.OpenCodeRestart)); !os.IsNotExist(err) {
			t.Errorf("busy %v: a restart owed before the first push (%v)", busy, err)
		}
		if b, _ := os.ReadFile(r.p(layout.ProviderEnv)); string(b) != string(files) {
			t.Errorf("busy %v: providers.env before the first push: %q", busy, b)
		}

		r.push(t, flowdproto.Env{Revision: 2, ProviderKeys: keys})
		r.sync(t)
		if n := openCodeStarts(o.units); n != 1 || !openCodeActive(o.units) {
			t.Errorf("busy %v: same keys pushed again: %d starts, active %v", busy, n, openCodeActive(o.units))
		}
		if _, err := os.Lstat(r.p(layout.OpenCodeRestart)); !os.IsNotExist(err) {
			t.Errorf("busy %v: a restart owed after the push (%v)", busy, err)
		}
	}
}

// startOnlyUnits records what was started and runs nothing: an OpenCode host would connect to the sandbox's opencode
// serve at once, which a test sandbox has no real one of. opencode serve itself stays on procUnits, so the sync can
// start and stop it as the worker would.
type startOnlyUnits struct {
	*procUnits
	mu    sync.Mutex
	props map[string][]string
}

func newStartOnlyUnits() *startOnlyUnits {
	return &startOnlyUnits{procUnits: newUnits(), props: map[string][]string{}}
}

func (u *startOnlyUnits) Start(ctx context.Context, unit string, argv, props []string) error {
	if unit == layout.OpenCodeUnit {
		return u.procUnits.Start(ctx, unit, argv, props)
	}
	u.mu.Lock()
	defer u.mu.Unlock()
	u.props[unit] = props
	return nil
}

// The host properties a unit was started with, and whether it was started at all.
func (u *startOnlyUnits) started(unit string) (props []string, ok bool) {
	u.mu.Lock()
	defer u.mu.Unlock()
	props, ok = u.props[unit]
	return props, ok
}

// An OpenCode session starts only where its provider can run: without a stored provider key flowd refuses it before
// anything is written, and with one it starts opencode serve first, whose password the host gets.
func TestEnsureSessionOpenCode(t *testing.T) {
	t.Parallel()
	root, err := os.MkdirTemp("", "oc") // unix socket paths are short
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(root) })
	units := newStartOnlyUnits()
	t.Cleanup(units.stopAll)
	s := New(Options{Version: "test", Root: root, Units: units, Run: ExecRunner{}, Exe: "flowd",
		HostWait: 20 * time.Millisecond, Log: slog.New(slog.DiscardHandler)})
	s.ocNoWorker = true
	s.ocStartWait = 50 * time.Millisecond
	srv := httptest.NewServer(s.Handler("tok"))
	t.Cleanup(srv.Close)
	api := flowdclient.NewDialer().Dial(flowdproto.Endpoint{Address: strings.TrimPrefix(srv.URL, "http://"), Token: "tok"})
	ctx := context.Background()
	spec := func(id string) flowdproto.SessionSpec {
		return flowdproto.SessionSpec{ProjectDir: testPD, ID: id, Name: id, Provider: event.ProviderOpencode, Model: "m",
			Mode: event.PermissionModeAuto}
	}
	var fe *flowdclient.Error

	// No provider key: OpenCode has no model to run and the session is refused, with nothing written for it.
	if err := api.PutEnv(ctx, flowdproto.Env{Revision: 1}); err != nil {
		t.Fatal(err)
	}
	_, err = api.EnsureSession(ctx, spec("s-nokey"))
	if !errors.As(err, &fe) || fe.Body.Code != flowdproto.CodeProviderUnavailable {
		t.Errorf("without a key: %v", err)
	}
	if _, err := os.Stat(s.p(layout.SessionSpecFile("s-nokey"))); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("a refused session left a spec: %v", err)
	}

	// A key, and the unit running as the sync started it: the host's EnvironmentFile carries opencode serve's
	// password. The host itself answers no socket here, so the start gives up after HostWait; the files are the point.
	if err := api.PutEnv(ctx, flowdproto.Env{Revision: 2,
		ProviderKeys: map[string]string{"OPENROUTER_API_KEY": "sk-or-one"}}); err != nil {
		t.Fatal(err)
	}
	if err := syncNow(t, s); err != nil {
		t.Fatal(err)
	}
	if !openCodeActive(units.procUnits) {
		t.Fatal("opencode serve does not run after the sync")
	}
	_, err = api.EnsureSession(ctx, spec("s-key"))
	if err == nil || !strings.Contains(err.Error(), "did not come up") {
		t.Fatalf("host start: %v", err)
	}
	pw, err := s.openCodePassword()
	if err != nil {
		t.Fatal(err)
	}
	envPath := s.p(layout.SessionEnvFile("s-key"))
	if b, err := os.ReadFile(envPath); err != nil {
		t.Fatal(err)
	} else if !strings.Contains(string(b), opencode.PasswordVar+`="`+pw+`"`) {
		t.Errorf("no password of opencode serve in the host's environment: %q", b)
	}
	props, started := units.started(layout.HostUnit("s-key"))
	if !started || !slices.Contains(props, "EnvironmentFile="+envPath) {
		t.Errorf("host start %v, props %v", started, props)
	}
}

// A host started only to close a turn a sandbox stop cut is not refused as provider-unavailable without a provider
// key, starts no opencode serve, and its environment carries the password flowd makes itself.
func TestEnsureSessionSandboxStart(t *testing.T) {
	t.Parallel()
	root, err := os.MkdirTemp("", "oc") // unix socket paths are short
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(root) })
	units := newStartOnlyUnits()
	t.Cleanup(units.stopAll)
	s := New(Options{Version: "test", Root: root, Units: units, Run: ExecRunner{}, Exe: "flowd",
		HostWait: 20 * time.Millisecond, Log: slog.New(slog.DiscardHandler)})
	s.ocNoWorker = true
	srv := httptest.NewServer(s.Handler("tok"))
	t.Cleanup(srv.Close)
	api := flowdclient.NewDialer().Dial(flowdproto.Endpoint{Address: strings.TrimPrefix(srv.URL, "http://"), Token: "tok"})
	ctx := context.Background()
	if err := api.PutEnv(ctx, flowdproto.Env{Revision: 1}); err != nil {
		t.Fatal(err)
	}
	_, err = api.EnsureSession(ctx, flowdproto.SessionSpec{ProjectDir: testPD, ID: "s-lost", Name: "s-lost",
		Provider: event.ProviderOpencode, Model: "m", Mode: event.PermissionModeAuto,
		ResumeReason: event.ResumeReasonSandboxStart})
	var fe *flowdclient.Error
	if errors.As(err, &fe) && fe.Body.Code == flowdproto.CodeProviderUnavailable {
		t.Errorf("a sandbox start refused as provider-unavailable: %v", err)
	}
	// startOnlyUnits runs no host, so the start gives up after HostWait; the unit and its environment are the point.
	if err == nil || !strings.Contains(err.Error(), "did not come up") {
		t.Fatalf("host start: %v", err)
	}
	if openCodeActive(units.procUnits) {
		t.Error("opencode serve was started for a sandbox start")
	}
	ocEnv, err := os.ReadFile(s.p(layout.OpenCodeEnv))
	if err != nil {
		t.Fatal(err)
	}
	first, _, _ := strings.Cut(string(ocEnv), "\n")
	m := passwordLineRE.FindStringSubmatch(first)
	if m == nil {
		t.Fatalf("no password line in opencode.env: %q", ocEnv)
	}
	envPath := s.p(layout.SessionEnvFile("s-lost"))
	if b, err := os.ReadFile(envPath); err != nil {
		t.Fatal(err)
	} else if !strings.Contains(string(b), opencode.PasswordVar+`="`+m[1]+`"`) {
		t.Errorf("no password of opencode serve in the host's environment: %q", b)
	}
}
