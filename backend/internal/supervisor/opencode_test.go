package supervisor

import (
	"context"
	"errors"
	"log/slog"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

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
			name: "sorted",
			keys: map[string]string{"OPENROUTER_API_KEY": "r", "GEMINI_API_KEY": "a", "DEEPSEEK_API_KEY": "d"},
			want: "DEEPSEEK_API_KEY=\"d\"\nGEMINI_API_KEY=\"a\"\nOPENROUTER_API_KEY=\"r\"\n",
		},
		{
			name: "quoted",
			keys: map[string]string{"MISTRAL_API_KEY": `sk-"$ quoted`},
			want: `MISTRAL_API_KEY="sk-\"\$ quoted"` + "\n",
		},
		{
			name: "skipped",
			keys: map[string]string{
				"lower_case": "x", "plain_name_key": "x", "WITH=EQUALS": "x", "EMPTY_KEY": "", "MISTRAL_API_KEY": "",
				"ANTHROPIC_API_KEY": "x", "CLAUDE_CODE_OAUTH_TOKEN": "x", "OPENCODE_PASSWORD": "x",
				"OPENCODE_SERVER_PASSWORD": "x", "FOO": "x", "GROQ_API_KEY": "g",
			},
			want: "GROQ_API_KEY=\"g\"\n",
			skipped: []string{"ANTHROPIC_API_KEY", "CLAUDE_CODE_OAUTH_TOKEN", "EMPTY_KEY", "FOO", "MISTRAL_API_KEY",
				"OPENCODE_PASSWORD", "OPENCODE_SERVER_PASSWORD", "WITH=EQUALS", "lower_case", "plain_name_key"},
		},
		{
			name: "flow's names",
			keys: map[string]string{"BACKEND_API_KEY": "b", "OPENCODE_ZEN_API_KEY": "z", "OPENROUTER_API_KEY": "r"},
			want: "BACKEND_API_KEY=\"b\"\nOPENCODE_ZEN_API_KEY=\"z\"\nOPENROUTER_API_KEY=\"r\"\n",
		},
		{name: "empty", keys: map[string]string{}},
		{name: "nil"},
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

// providers.env follows the set flowd holds: the plan says what the file should hold and whether it differs, and the
// file is written or removed only when it does.
func TestProvidersPlan(t *testing.T) {
	t.Parallel()
	s, _, logged := credSupervisor(t)
	if _, err := s.rootDir(layout.Credentials, 0o711); err != nil {
		t.Fatal(err)
	}
	path := s.p(layout.ProviderEnv)
	const one, two, withheld = "sk-or-one", "sk-ds-one", "sk-never-logged"
	plan := func() (content string, has, differs bool) {
		t.Helper()
		content, has, differs, err := s.providersPlan(path)
		if err != nil {
			t.Fatal(err)
		}
		return content, has, differs
	}
	apply := func(content string) {
		t.Helper()
		if err := applyFile(path, content); err != nil {
			t.Fatal(err)
		}
	}

	setKeys(s, map[string]string{"OPENROUTER_API_KEY": one, "DEEPSEEK_API_KEY": two})
	content, has, differs := plan()
	if !has || !differs {
		t.Fatalf("first plan: has %v, differs %v", has, differs)
	}
	apply(content)
	want := "DEEPSEEK_API_KEY=\"" + two + "\"\nOPENROUTER_API_KEY=\"" + one + "\"\n"
	if b, err := os.ReadFile(path); err != nil || string(b) != want {
		t.Fatalf("providers.env %q, %v, want %q", b, err, want)
	}
	if fi, _ := os.Stat(path); fi.Mode().Perm() != 0o600 {
		t.Errorf("providers.env mode %v", fi.Mode())
	}

	// The same keys again: the file already holds them.
	setKeys(s, map[string]string{"DEEPSEEK_API_KEY": two, "OPENROUTER_API_KEY": one})
	if _, _, differs := plan(); differs {
		t.Error("the same keys differ from the file")
	}

	// One value replaced.
	setKeys(s, map[string]string{"OPENROUTER_API_KEY": "sk-or-new", "DEEPSEEK_API_KEY": two})
	content, has, differs = plan()
	if !has || !differs {
		t.Fatalf("other value: has %v, differs %v", has, differs)
	}
	apply(content)
	if b, _ := os.ReadFile(path); !strings.Contains(string(b), "sk-or-new") ||
		strings.Contains(string(b), one) {
		t.Errorf("replaced value: %q", b)
	}

	// A name Flow would not have made a key's never reaches the file; the log names it, and no value of any of these.
	setKeys(s, map[string]string{"lower_case": withheld, "OPENCODE_PASSWORD": withheld, "GROQ_API_KEY": "sk-groq-one"})
	content, has, differs = plan()
	if !has || !differs {
		t.Fatalf("with a skipped name: has %v, differs %v", has, differs)
	}
	apply(content)
	if b, _ := os.ReadFile(path); string(b) != "GROQ_API_KEY=\"sk-groq-one\"\n" {
		t.Errorf("with a skipped name: %q", b)
	}
	out := logged.String()
	if !strings.Contains(out, "lower_case") || !strings.Contains(out, "OPENCODE_PASSWORD") {
		t.Errorf("log names no skipped key: %q", out)
	}
	for _, value := range []string{one, two, "sk-or-new", withheld, "sk-groq-one"} {
		if strings.Contains(out, value) {
			t.Errorf("log holds a key's value %q: %q", value, out)
		}
	}
	// The same list again is no news.
	_, _, _ = plan()
	if n := strings.Count(logged.String(), "provider keys left out"); n != 1 {
		t.Errorf("%d warnings for one list of skipped names: %q", n, logged.String())
	}

	// No keys left: the file goes, and stays gone.
	setKeys(s, nil)
	content, has, differs = plan()
	if has || !differs {
		t.Fatalf("no keys: has %v, differs %v", has, differs)
	}
	apply(content)
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Errorf("providers.env left: %v", err)
	}
	if _, _, differs := plan(); differs {
		t.Error("a file that is not there differs from nothing")
	}
}

// opencode.env holds the password and the git identity, and the plan reports a change to either: the unit restarts then.
// The password is kept across calls and across a flowd restarted over the same tmpfs, and never replaced for a file that
// cannot be read.
func TestOpenCodeEnvPlan(t *testing.T) {
	t.Parallel()
	s, _, _ := credSupervisor(t)
	if _, err := s.rootDir(layout.Credentials, 0o711); err != nil {
		t.Fatal(err)
	}
	path := s.p(layout.OpenCodeEnv)
	hexOnly := regexp.MustCompile(`^[0-9a-f]{64}$`)
	read := func() string {
		b, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	password := func() string {
		line, _, _ := strings.Cut(read(), "\n")
		if !strings.HasPrefix(line, "OPENCODE_PASSWORD=") {
			t.Fatalf("no password line in %q", read())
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
	if write(s) {
		t.Error("the second call changed the file")
	}

	// flowd restarted: a new supervisor over the same tmpfs finds the same password.
	restarted := New(Options{Root: s.o.Root, Run: ExecRunner{}, Log: slog.New(slog.DiscardHandler)})
	if write(restarted) {
		t.Error("a restarted flowd changed the file")
	}
	if password() != first {
		t.Error("a restarted flowd replaced the password")
	}

	// The git identity is not opencode.env's (the system config carries it): setting or changing it leaves the file.
	setEnv(s, flowdproto.Env{GitName: `Jan "J"`, GitEmail: "j@example.com"})
	if write(s) {
		t.Error("the identity changed the file")
	}
	setEnv(s, flowdproto.Env{GitName: "Jan", GitEmail: "j@example.com"})
	if write(s) {
		t.Error("another identity changed the file")
	}
	if strings.Contains(read(), "GIT_AUTHOR_") || strings.Contains(read(), "GIT_COMMITTER_") {
		t.Errorf("identity in %q", read())
	}
	if password() != first {
		t.Error("the identity replaced the password")
	}

	// A file an older flowd wrote with the identity in it differs: rewritten without it, password kept.
	if err := os.WriteFile(path, []byte(read()+`GIT_AUTHOR_NAME="Jan"`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if !write(s) {
		t.Error("stale identity lines changed nothing")
	}
	if strings.Contains(read(), "GIT_AUTHOR_") || password() != first {
		t.Errorf("after the rewrite %q", read())
	}

	// A first line in no form flowd writes (a truncated write, a hand edit) gets a new password.
	if err := os.WriteFile(path, []byte("garbage\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if !write(s) {
		t.Fatal("garbage changed nothing")
	}
	if got := password(); !hexOnly.MatchString(got) || got == first {
		t.Errorf("password after garbage %q", got)
	}

	// A file that cannot be read is not one to replace: a directory at its place stays, and the plan errs.
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(path, 0o700); err != nil {
		t.Fatal(err)
	}
	if plan, err := s.openCodeEnvPlan(path); err == nil || plan.differs {
		t.Errorf("an unreadable opencode.env: differs %v, err %v", plan.differs, err)
	}
	if fi, err := os.Stat(path); err != nil || !fi.IsDir() {
		t.Errorf("the directory was replaced: %v", err)
	}
}

// setKeys gives the supervisor provider keys without a push: the tests here watch what reaches the files and the
// unit, not the push that carries the keys.
func setKeys(s *Supervisor, keys map[string]string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.envSet.ProviderKeys = keys
}

// setEnv gives the supervisor the whole set, as a push would, without the push's side effects.
func setEnv(s *Supervisor, e flowdproto.Env) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.envSet = e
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

	// Without keys OpenCode has no model to run: no unit, no key file.
	o.push(t, flowdproto.Env{Revision: 1})
	o.sync(t)
	if n := openCodeStarts(o.units); n != 0 || openCodeActive(o.units) {
		t.Fatalf("without keys: %d starts, active %v", n, openCodeActive(o.units))
	}
	if _, err := os.Stat(o.p(layout.ProviderEnv)); !os.IsNotExist(err) {
		t.Errorf("providers.env without keys: %v", err)
	}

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
	if !slices.Contains(props, "Environment=OPENCODE_CONFIG=/etc/flow/opencode.json") {
		t.Errorf("props without Flow's OpenCode config: %q", props)
	}
	// The agent's shell commands are the unit's children: an OOM score of the unit's would be theirs too.
	for _, p := range props {
		if strings.HasPrefix(p, "OOMScoreAdjust=") {
			t.Errorf("props with an OOM score its children inherit: %q", props)
		}
	}
	for _, f := range []string{layout.ProviderEnv, layout.OpenCodeEnv} {
		if _, err := os.Stat(o.p(f)); err != nil {
			t.Errorf("%s: %v", f, err)
		}
	}

	// The same key again, and a push that changes only a GitHub field: the unit runs on.
	for _, e := range []flowdproto.Env{
		{Revision: 3, ProviderKeys: keys("sk-or-one")},
		{Revision: 4, ProviderKeys: keys("sk-or-one"), GitHubLogin: "octo"},
	} {
		o.push(t, e)
		o.sync(t)
	}
	if n := openCodeStarts(o.units); n != 1 || !openCodeActive(o.units) {
		t.Errorf("unchanged keys: %d starts, active %v", n, openCodeActive(o.units))
	}

	// Another value: restarted while no turn runs.
	o.push(t, flowdproto.Env{Revision: 5, ProviderKeys: keys("sk-or-two")})
	o.sync(t)
	if n := openCodeStarts(o.units); n != 2 || !openCodeActive(o.units) {
		t.Fatalf("other value: %d starts, active %v", n, openCodeActive(o.units))
	}

	// A turn running holds the restart back: the key file is already current, the unit is not restarted under the
	// answer, and the owed restart follows once the turn ended.
	o.busy.Store(true)
	o.push(t, flowdproto.Env{Revision: 6, ProviderKeys: keys("sk-or-three")})
	o.sync(t)
	if n := openCodeStarts(o.units); n != 2 {
		t.Errorf("turn running: %d starts", n)
	}
	if b, _ := os.ReadFile(o.p(layout.ProviderEnv)); !strings.Contains(string(b), "sk-or-three") {
		t.Errorf("providers.env during the turn: %q", b)
	}
	o.busy.Store(false)
	o.sync(t)
	if n := openCodeStarts(o.units); n != 3 || !openCodeActive(o.units) {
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

	// And back again: the same unit, the password it had.
	o.push(t, flowdproto.Env{Revision: 8, ProviderKeys: keys("sk-or-four")})
	o.sync(t)
	if n := openCodeStarts(o.units); n != 4 || !openCodeActive(o.units) {
		t.Fatalf("keys back: %d starts, active %v", n, openCodeActive(o.units))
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
	// The worker removes the marker after the start, so it may still be there a moment after the count moved.
	deadline := time.Now().Add(2 * time.Second)
	_, err = os.Stat(s.p(layout.OpenCodeRestart))
	for !os.IsNotExist(err) && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
		_, err = os.Stat(s.p(layout.OpenCodeRestart))
	}
	if !os.IsNotExist(err) {
		t.Errorf("marker left after the retry: %v", err)
	}
}

// waitOpenCodeStarts polls until the unit was started n times: the one place a test waits on the clock, since the
// worker runs on its own.
func waitOpenCodeStarts(t *testing.T, units *procUnits, n int) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for openCodeStarts(units) < n && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if got := openCodeStarts(units); got != n {
		t.Fatalf("%d starts, want %d", got, n)
	}
}

// The worker's wait doubles from the base up to the cap while a sync keeps failing.
func TestNextRetry(t *testing.T) {
	t.Parallel()
	const base, max = 2 * time.Second, time.Minute
	var got []time.Duration
	for wait := time.Duration(0); len(got) < 7; {
		wait = nextRetry(wait, base, max)
		got = append(got, wait)
	}
	want := []time.Duration{2 * time.Second, 4 * time.Second, 8 * time.Second, 16 * time.Second, 32 * time.Second,
		time.Minute, time.Minute}
	if !slices.Equal(got, want) {
		t.Errorf("waits %v, want %v", got, want)
	}
}

// listFails is the units with a listing that fails, as systemctl's does when the machine is out of memory.
type listFails struct{ Units }

func (listFails) List(context.Context, string) ([]string, error) {
	return nil, errors.New("systemctl list-units: exit status 1")
}

// listGhost is the units with a listing that names a session unit flowd has no spec for.
type listGhost struct{ Units }

func (listGhost) List(context.Context, string) ([]string, error) {
	return []string{"flow-session-ghost.service"}, nil
}

// listFirst lists unit before the units the wrapped ones run, whatever order they come in.
type listFirst struct {
	Units
	unit string
}

func (u listFirst) List(ctx context.Context, glob string) ([]string, error) {
	units, err := u.Units.List(ctx, glob)
	return append([]string{u.unit}, slices.DeleteFunc(units, func(x string) bool { return x == u.unit })...), err
}

// A turn of an OpenCode session is what holds a restart back; a Claude session's turn never counts, and what flowd
// cannot tell counts as busy.
func TestOpenCodeBusy(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	ctx := context.Background()
	discard := slog.New(slog.DiscardHandler)
	s := New(Options{Root: r.root, Units: r.units, Run: ExecRunner{}, Log: discard})

	// A listing that fails says nothing about turns: the unit is not restarted on a guess.
	failing := New(Options{Root: r.root, Units: listFails{r.units}, Run: ExecRunner{}, Log: discard})
	if !failing.openCodeBusy(ctx) {
		t.Error("a failing listing counted as no turn")
	}
	// A session unit without a spec names no provider, so no turn; nor does one whose spec is not flowd's (the agent
	// owns that directory and could hold every restart with it). One whose spec cannot be read may have one.
	ghost := New(Options{Root: r.root, Units: listGhost{}, Run: ExecRunner{}, Log: discard})
	if ghost.openCodeBusy(ctx) {
		t.Error("a unit without a spec counted as busy")
	}
	ghostSpec := filepath.Join(r.root, layout.SessionSpecFile("ghost"))
	if err := os.MkdirAll(ghostSpec, 0o700); err != nil {
		t.Fatal(err)
	}
	if ghost.openCodeBusy(ctx) {
		t.Error("a spec that is not flowd's counted as busy")
	}
	if err := os.Remove(ghostSpec); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("/dev/null", ghostSpec); err != nil {
		t.Fatal(err)
	}
	if ghost.openCodeBusy(ctx) {
		t.Error("a linked spec counted as busy")
	}
	if err := os.Remove(ghostSpec); err != nil {
		t.Fatal(err)
	}
	if os.Geteuid() != 0 { // root reads a file of mode 0 anyway
		if err := os.WriteFile(ghostSpec, []byte("{}"), 0o000); err != nil {
			t.Fatal(err)
		}
		if !ghost.openCodeBusy(ctx) {
			t.Error("a spec that cannot be read counted as no turn")
		}
		if err := os.Remove(ghostSpec); err != nil {
			t.Fatal(err)
		}
	}

	for _, spec := range []flowdproto.SessionSpec{
		{ProjectDir: testPD, ID: "s-cl", Name: "s-cl", Provider: event.ProviderClaude, Model: "m",
			Mode: event.PermissionModeAsk, Replay: true},
		{ProjectDir: testPD, ID: "s-oc", Name: "s-oc", Provider: event.ProviderOpencode, Model: "m",
			Mode: event.PermissionModeAsk, Replay: true},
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
		deadline := time.Now().Add(5 * time.Second)
		for {
			if st, err := r.api.Session(ctx, id); err == nil && st.Status == event.SessionStatusApproval {
				return
			}
			if time.Now().After(deadline) {
				t.Fatalf("%s: no turn waiting for an answer", id)
			}
			time.Sleep(10 * time.Millisecond)
		}
	}

	turn("s-cl")
	if s.openCodeBusy(ctx) {
		t.Error("a Claude session's turn counts as an OpenCode turn")
	}
	turn("s-oc")
	if !s.openCodeBusy(ctx) {
		t.Error("an OpenCode session's turn does not count")
	}

	// A host that no longer runs and so does not answer says nothing about the others: listed first, it must not end
	// the search before the busy one.
	gone := flowdproto.SessionSpec{ProjectDir: testPD, ID: "s-gone", Name: "s-gone",
		Provider: event.ProviderOpencode, Model: "m", Mode: event.PermissionModeAsk, Replay: true}
	if _, err := r.api.EnsureSession(ctx, gone); err != nil {
		t.Fatal(err)
	}
	if err := r.units.Stop(ctx, layout.HostUnit("s-gone")); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(r.root, layout.SessionSpecFile("s-gone"))); err != nil {
		t.Fatalf("the stopped host's spec: %v", err)
	}
	first := New(Options{Root: r.root, Units: listFirst{r.units, layout.HostUnit("s-gone")}, Run: ExecRunner{},
		Log: discard})
	if !first.openCodeBusy(ctx) {
		t.Error("a host that does not answer hid the turn of the next one")
	}

	// Stopped hosts run no turn.
	for _, id := range []string{"s-cl", "s-oc"} {
		if err := r.api.StopSession(ctx, id, false); err != nil {
			t.Fatal(err)
		}
	}
	if s.openCodeBusy(ctx) {
		t.Error("busy after the hosts stopped")
	}
}

// An owed restart is owed in a file, not in flowd's memory: the flowd that takes over after a restart of its own finds
// the marker and carries the restart out once the turn ended.
func TestOpenCodeRestartOwedSurvivesFlowd(t *testing.T) {
	t.Parallel()
	root, err := os.MkdirTemp("", "oc")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(root) })
	units := newUnits()
	t.Cleanup(units.stopAll)
	ctx := context.Background()
	discard := slog.New(slog.DiscardHandler)
	keys := func(v string) map[string]string { return map[string]string{"OPENROUTER_API_KEY": v} }

	// A stays busy for the whole test, so it never carries the restart out itself.
	a := newOCSupervisor(t, root, units, discard)
	a.ocBusy = func(context.Context) bool { return true }
	_ = a.PutEnv(ctx, flowdproto.Env{Revision: 1, ProviderKeys: keys("sk-or-one")})
	if err := syncNow(t, a); err != nil {
		t.Fatal(err)
	}
	_ = a.PutEnv(ctx, flowdproto.Env{Revision: 2, ProviderKeys: keys("sk-or-two")})
	if err := syncNow(t, a); err != nil {
		t.Fatal(err)
	}
	marker := root + layout.OpenCodeRestart
	if n := openCodeStarts(units); n != 1 || !openCodeActive(units) {
		t.Fatalf("held back: %d starts, active %v", n, openCodeActive(units))
	}
	if _, err := os.Stat(marker); err != nil {
		t.Fatalf("no marker for the owed restart: %v", err)
	}

	// flowd restarted: the unit still runs, and the push brings the same keys the held-back restart was owed for.
	var busy atomic.Bool
	b := newOCSupervisor(t, root, units, discard)
	b.ocBusy = func(context.Context) bool { return busy.Load() }
	busy.Store(true)
	_ = b.PutEnv(ctx, flowdproto.Env{Revision: 1, ProviderKeys: keys("sk-or-two")})
	if err := syncNow(t, b); err != nil {
		t.Fatal(err)
	}
	if n := openCodeStarts(units); n != 1 {
		t.Errorf("while the turn runs: %d starts", n)
	}
	if _, err := os.Stat(marker); err != nil {
		t.Errorf("marker gone during the turn: %v", err)
	}

	busy.Store(false)
	if err := syncNow(t, b); err != nil {
		t.Fatal(err)
	}
	if n := openCodeStarts(units); n != 2 || !openCodeActive(units) {
		t.Fatalf("after the turn: %d starts, active %v", n, openCodeActive(units))
	}
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Errorf("marker left after the restart: %v", err)
	}
}

// A changed git identity alone leaves opencode.env and the unit alone: the commands OpenCode runs read it from the
// system config, which the push rewrote.
func TestOpenCodeGitIdentityKeepsUnit(t *testing.T) {
	t.Parallel()
	o := newOCSandbox(t)
	keys := map[string]string{"OPENROUTER_API_KEY": "sk-or-one"}
	o.push(t, flowdproto.Env{Revision: 1, ProviderKeys: keys})
	o.sync(t)
	if n := openCodeStarts(o.units); n != 1 {
		t.Fatalf("first key: %d starts", n)
	}
	o.push(t, flowdproto.Env{Revision: 2, ProviderKeys: keys, GitName: "Jan", GitEmail: "j@example.com"})
	o.sync(t)
	if n := openCodeStarts(o.units); n != 1 || !openCodeActive(o.units) {
		t.Fatalf("identity change: %d starts, active %v", n, openCodeActive(o.units))
	}
	if b, _ := os.ReadFile(o.p(layout.OpenCodeEnv)); strings.Contains(string(b), "GIT_AUTHOR_") ||
		strings.Contains(string(b), "GIT_COMMITTER_") {
		t.Errorf("identity in opencode.env: %q", b)
	}
}

// The marker goes before the files: a sync that fails after the keys changed leaves it behind, and the next one carries
// the restart out without another push.
func TestOpenCodeMarkerBeforeFiles(t *testing.T) {
	t.Parallel()
	o := newOCSandbox(t)
	o.push(t, flowdproto.Env{Revision: 1, ProviderKeys: map[string]string{"OPENROUTER_API_KEY": "sk-or-one"}})
	o.sync(t)
	if n := openCodeStarts(o.units); n != 1 {
		t.Fatalf("first key: %d starts", n)
	}
	o.units.failOnce("state", errors.New("systemctl show: exit status 1"))
	o.push(t, flowdproto.Env{Revision: 2, ProviderKeys: map[string]string{"OPENROUTER_API_KEY": "sk-or-two"}})
	if err := syncNow(t, o.Supervisor); err == nil {
		t.Fatal("the failing state read passed")
	}
	marker := o.p(layout.OpenCodeRestart)
	if _, err := os.Stat(marker); err != nil {
		t.Fatalf("no marker after the failed sync: %v", err)
	}
	o.sync(t)
	if n := openCodeStarts(o.units); n != 2 || !openCodeActive(o.units) {
		t.Fatalf("after the failed sync: %d starts, active %v", n, openCodeActive(o.units))
	}
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Errorf("marker left after the restart: %v", err)
	}
}

// The last key gone is Flow switching OpenCode off: with a turn running the stop waits like a restart does, and the
// unit keeps serving that turn.
func TestOpenCodeStopHeldBackByTurn(t *testing.T) {
	t.Parallel()
	o := newOCSandbox(t)
	o.push(t, flowdproto.Env{Revision: 1, ProviderKeys: map[string]string{"OPENROUTER_API_KEY": "sk-or-one"}})
	o.sync(t)
	if n := openCodeStarts(o.units); n != 1 {
		t.Fatalf("first key: %d starts", n)
	}
	o.busy.Store(true)
	o.push(t, flowdproto.Env{Revision: 2})
	o.sync(t)
	if n := openCodeStarts(o.units); n != 1 || !openCodeActive(o.units) {
		t.Fatalf("stop held back: %d starts, active %v", n, openCodeActive(o.units))
	}
	if _, err := os.Stat(o.p(layout.ProviderEnv)); !os.IsNotExist(err) {
		t.Errorf("providers.env left: %v", err)
	}
	if out := o.log.String(); !strings.Contains(out, "stop held back by a running turn") {
		t.Errorf("no held-back line: %q", out)
	}

	o.busy.Store(false)
	o.sync(t)
	if openCodeActive(o.units) {
		t.Fatal("the unit still runs without keys")
	}
	if _, err := os.Stat(o.p(layout.OpenCodeRestart)); !os.IsNotExist(err) {
		t.Errorf("marker left: %v", err)
	}
}

// A hold ends: a revoked key must not stay in use because a session sits at a prompt, so a marker older than ocHold
// lets the unit restart over the running turn, with one Warn.
func TestOpenCodeHoldEnds(t *testing.T) {
	t.Parallel()
	o := newOCSandbox(t)
	o.ocHold = time.Hour
	o.busy.Store(true) // the turn never ends
	o.push(t, flowdproto.Env{Revision: 1, ProviderKeys: map[string]string{"OPENROUTER_API_KEY": "sk-or-one"}})
	o.sync(t)
	if n := openCodeStarts(o.units); n != 1 {
		t.Fatalf("first key: %d starts", n)
	}
	o.push(t, flowdproto.Env{Revision: 2, ProviderKeys: map[string]string{"OPENROUTER_API_KEY": "sk-or-two"}})
	o.sync(t)
	if n := openCodeStarts(o.units); n != 1 || !openCodeActive(o.units) {
		t.Fatalf("the hold let the restart through: %d starts", n)
	}
	if out := o.log.String(); !strings.Contains(out, "restart held back by a running turn") {
		t.Errorf("no held-back line: %q", out)
	}

	// The hold has run out: the marker is older than ocHold, and the restart goes over the turn.
	old := time.Now().Add(-2 * time.Hour)
	marker := o.p(layout.OpenCodeRestart)
	if err := os.Chtimes(marker, old, old); err != nil {
		t.Fatal(err)
	}
	o.sync(t)
	if n := openCodeStarts(o.units); n != 2 || !openCodeActive(o.units) {
		t.Fatalf("over the turn: %d starts, active %v", n, openCodeActive(o.units))
	}
	if n := strings.Count(o.log.String(), "restarted over a running turn"); n != 1 {
		t.Errorf("%d warns over the turn, want 1: %q", n, o.log.String())
	}
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Errorf("marker left: %v", err)
	}
}

// A hold says so once, not once per sync: a session that sits at a prompt for hours must not fill flowd's log.
func TestOpenCodeHoldIsQuiet(t *testing.T) {
	t.Parallel()
	o := newOCSandbox(t)
	o.ocHold = time.Hour
	o.busy.Store(true)
	o.push(t, flowdproto.Env{Revision: 1, ProviderKeys: map[string]string{"OPENROUTER_API_KEY": "sk-or-one"}})
	o.sync(t)
	o.push(t, flowdproto.Env{Revision: 2, ProviderKeys: map[string]string{"OPENROUTER_API_KEY": "sk-or-two"}})
	for range 10 {
		o.sync(t)
	}
	if n := strings.Count(o.log.String(), "held back by a running turn"); n != 1 {
		t.Errorf("%d held-back lines, want 1: %q", n, o.log.String())
	}
	if n := openCodeStarts(o.units); n != 1 {
		t.Errorf("%d starts during the hold", n)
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
// anything is written, and with one it starts opencode serve first, whose password the host gets. A server that does
// not come up is refused as provider-unavailable, since the sandbox itself is healthy.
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
			Mode: event.PermissionModeAsk}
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

	// A key, but a unit that never comes up (no worker here to start it): the sandbox is fine and opencode serve is
	// not, so the session is refused as provider-unavailable instead of busy, which would have Flow bring the
	// sandbox up again over a server that would not start anywhere.
	if err := units.Stop(ctx, layout.OpenCodeUnit); err != nil {
		t.Fatal(err)
	}
	_, err = api.EnsureSession(ctx, spec("s-down"))
	if !errors.As(err, &fe) || fe.Body.Code != flowdproto.CodeProviderUnavailable ||
		!strings.Contains(fe.Body.Detail, "did not come up") {
		t.Errorf("without opencode serve: %v", err)
	}
}

// A host started only to close a turn a sandbox stop cut closes it whatever state OpenCode is in: with no provider key
// stored and opencode serve not running, nothing refuses it as provider-unavailable, and its environment still carries
// a password flowd makes itself, before any sync ever wrote opencode.env.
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

	// No provider key: OpenCode has no model to run, which refuses a real start. Closing a cut-off turn runs no
	// agent, so it must not.
	if err := api.PutEnv(ctx, flowdproto.Env{Revision: 1}); err != nil {
		t.Fatal(err)
	}
	_, err = api.EnsureSession(ctx, flowdproto.SessionSpec{ProjectDir: testPD, ID: "s-lost", Name: "s-lost",
		Provider: event.ProviderOpencode, Model: "m", Mode: event.PermissionModeAsk,
		ResumeReason: event.ResumeReasonSandboxStart})
	var fe *flowdclient.Error
	if errors.As(err, &fe) && fe.Body.Code == flowdproto.CodeProviderUnavailable {
		t.Errorf("a sandbox start refused as provider-unavailable: %v", err)
	}
	// The host itself answers no socket here (startOnlyUnits runs none), so the start gives up after HostWait; the
	// unit and its environment are the point.
	if err == nil || !strings.Contains(err.Error(), "did not come up") {
		t.Fatalf("host start: %v", err)
	}
	if openCodeActive(units.procUnits) {
		t.Error("opencode serve was started for a sandbox start")
	}
	// The password is in opencode.env, which no sync wrote, and the host's environment carries that same one.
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
	if props, started := units.started(layout.HostUnit("s-lost")); !started ||
		!slices.Contains(props, "EnvironmentFile="+envPath) {
		t.Errorf("host start %v, props %v", started, props)
	}
}

// A sync holds ocMu for as long as systemctl and the hosts' hellos take: a host start that reads the password the
// file already holds, and a push that kicks the worker, do not wait for it.
func TestOpenCodeNoWaitBehindSync(t *testing.T) {
	t.Parallel()
	root, err := os.MkdirTemp("", "oc")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(root) })
	units := newUnits()
	t.Cleanup(units.stopAll)
	s := newOCSupervisor(t, root, units, slog.New(slog.DiscardHandler))
	pw, err := s.openCodePassword()
	if err != nil {
		t.Fatal(err)
	}
	s.ocNoWorker = false

	s.ocMu.Lock() // a sync that runs
	done := make(chan string, 1)
	go func() {
		got, _ := s.openCodePassword()
		s.kickOpenCode()
		done <- got
	}()
	select {
	case got := <-done:
		if got != pw {
			t.Errorf("password %q, want %q", got, pw)
		}
	case <-time.After(2 * time.Second):
		t.Error("the password read or the kick waited for the sync")
	}
	s.ocMu.Unlock()
}

// The password is flowd's own and needs no provider key: on a root where no sync wrote opencode.env yet, asking for it
// makes the file, and the next sync keeps that password, so opencode serve and a session host agree on it.
func TestOpenCodePasswordMade(t *testing.T) {
	t.Parallel()
	root, err := os.MkdirTemp("", "oc")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(root) })
	units := newUnits()
	t.Cleanup(units.stopAll)
	s := newOCSupervisor(t, root, units, slog.New(slog.DiscardHandler))

	pw, err := s.openCodePassword()
	if err != nil {
		t.Fatal(err)
	}
	path := s.p(layout.OpenCodeEnv)
	if fi, err := os.Stat(path); err != nil {
		t.Fatal(err)
	} else if fi.Mode().Perm() != 0o600 {
		t.Errorf("opencode.env mode %v", fi.Mode())
	}
	if again, err := s.openCodePassword(); err != nil || again != pw {
		t.Fatalf("second call: %q, %v", again, err)
	}

	// The sync that starts opencode serve reads the same file and keeps its password.
	setKeys(s, map[string]string{"OPENROUTER_API_KEY": "sk-or-one"})
	if err := syncNow(t, s); err != nil {
		t.Fatal(err)
	}
	if !openCodeActive(units) {
		t.Fatal("opencode serve does not run after the sync")
	}
	if got, err := s.openCodePassword(); err != nil || got != pw {
		t.Errorf("the sync replaced the password: %q, %v", got, err)
	}
	if s.restartOwed() {
		t.Fatal("a restart owed after the sync")
	}

	// A file that lost its password line while the unit runs gets a fresh one: the unit read the old file at its
	// start, so it owes a restart, or it would answer with a password no host has any more.
	if err := os.WriteFile(path, []byte("# edited by hand\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	fresh, err := s.openCodePassword()
	if err != nil || fresh == pw {
		t.Fatalf("fresh password %q, %v", fresh, err)
	}
	if !s.restartOwed() {
		t.Error("a fresh password owes opencode serve no restart")
	}
	if err := syncNow(t, s); err != nil {
		t.Fatal(err)
	}
	if s.restartOwed() || !openCodeActive(units) {
		t.Errorf("after the sync: owed %v, active %v", s.restartOwed(), openCodeActive(units))
	}
	if got, err := s.openCodePassword(); err != nil || got != fresh {
		t.Errorf("the restart replaced the fresh password: %q, %v", got, err)
	}
}
