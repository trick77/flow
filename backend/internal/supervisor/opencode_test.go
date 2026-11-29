package supervisor

import (
	"context"
	"errors"
	"log/slog"
	"os"
	"regexp"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/trick77/flow/internal/event"
	"github.com/trick77/flow/internal/flowdproto"
	"github.com/trick77/flow/internal/layout"
)

func TestProviderEnv(t *testing.T) {
	for _, tc := range []struct {
		name    string
		keys    map[string]string
		want    string
		skipped []string
	}{
		{
			name: "sorted",
			keys: map[string]string{"OPENROUTER_API_KEY": "r", "ANTHROPIC_AUTH_TOKEN": "a", "DEEPSEEK_API_KEY": "d"},
			want: "ANTHROPIC_AUTH_TOKEN=\"a\"\nDEEPSEEK_API_KEY=\"d\"\nOPENROUTER_API_KEY=\"r\"\n",
		},
		{
			name: "quoted",
			keys: map[string]string{"MISTRAL_API_KEY": `sk-"$ quoted`},
			want: `MISTRAL_API_KEY="sk-\"\$ quoted"` + "\n",
		},
		{
			name: "skipped",
			keys: map[string]string{
				"lower_case": "x", "WITH=EQUALS": "x", "EMPTY_KEY": "",
				"ANTHROPIC_API_KEY": "x", "CLAUDE_CODE_OAUTH_TOKEN": "x", "OPENCODE_PASSWORD": "x", "BACKEND_ADDR": "x",
				"GROQ_API_KEY": "g",
			},
			want: "GROQ_API_KEY=\"g\"\n",
			skipped: []string{"ANTHROPIC_API_KEY", "BACKEND_ADDR", "CLAUDE_CODE_OAUTH_TOKEN", "EMPTY_KEY",
				"OPENCODE_PASSWORD", "WITH=EQUALS", "lower_case"},
		},
		{
			name:    "opencode's own provider key",
			keys:    map[string]string{"OPENCODE_API_KEY": "k", "OPENCODE_PASSWORD": "x", "OPENCODE_FOO": "x"},
			want:    "OPENCODE_API_KEY=\"k\"\n",
			skipped: []string{"OPENCODE_FOO", "OPENCODE_PASSWORD"},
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

// providers.env follows the set flowd holds: rewritten when the set renders something else, removed with the last
// key, untouched when the file already holds what the set renders.
func TestWriteProviders(t *testing.T) {
	s, _, logged := credSupervisor(t)
	path := s.p(layout.ProviderEnv)
	const one, two, withheld = "sk-or-one", "sk-ds-one", "sk-never-logged"

	setKeys(s, map[string]string{"OPENROUTER_API_KEY": one, "DEEPSEEK_API_KEY": two})
	changed, has, err := s.writeProviders()
	if err != nil || !changed || !has {
		t.Fatalf("first write: changed %v, has %v, err %v", changed, has, err)
	}
	b, err := os.ReadFile(path)
	want := "DEEPSEEK_API_KEY=\"" + two + "\"\nOPENROUTER_API_KEY=\"" + one + "\"\n"
	if err != nil || string(b) != want {
		t.Fatalf("providers.env %q, %v, want %q", b, err, want)
	}
	if fi, _ := os.Stat(path); fi.Mode().Perm() != 0o600 {
		t.Errorf("providers.env mode %v", fi.Mode())
	}

	// The same keys again: the file already holds them.
	setKeys(s, map[string]string{"DEEPSEEK_API_KEY": two, "OPENROUTER_API_KEY": one})
	if changed, has, err := s.writeProviders(); err != nil || changed || !has {
		t.Errorf("same keys: changed %v, has %v, err %v", changed, has, err)
	}

	// One value replaced.
	setKeys(s, map[string]string{"OPENROUTER_API_KEY": "sk-or-new", "DEEPSEEK_API_KEY": two})
	if changed, has, err := s.writeProviders(); err != nil || !changed || !has {
		t.Errorf("other value: changed %v, has %v, err %v", changed, has, err)
	}
	if b, _ := os.ReadFile(path); !strings.Contains(string(b), "sk-or-new") ||
		strings.Contains(string(b), one) {
		t.Errorf("replaced value: %q", b)
	}

	// A name that may not be a provider key never reaches the file; the log names it, and no value of any of these keys.
	setKeys(s, map[string]string{"lower_case": withheld, "OPENCODE_PASSWORD": withheld, "GROQ_API_KEY": "sk-groq-one"})
	if changed, has, err := s.writeProviders(); err != nil || !changed || !has {
		t.Errorf("with a skipped name: changed %v, has %v, err %v", changed, has, err)
	}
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

	// No keys left: the file goes, and stays gone.
	setKeys(s, nil)
	if changed, has, err := s.writeProviders(); err != nil || !changed || has {
		t.Errorf("no keys: changed %v, has %v, err %v", changed, has, err)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Errorf("providers.env left: %v", err)
	}
	if changed, has, err := s.writeProviders(); err != nil || changed || has {
		t.Errorf("no keys again: changed %v, has %v, err %v", changed, has, err)
	}
}

// opencode.env holds the password and the git identity, and a change to either is reported: the unit restarts then. The
// password is kept across calls and across a flowd restarted over the same tmpfs, and never replaced for a file that
// cannot be read.
func TestWriteOpenCodeEnv(t *testing.T) {
	s, _, _ := credSupervisor(t)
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

	if changed, err := s.writeOpenCodeEnv(); err != nil || !changed {
		t.Fatalf("first write: changed %v, err %v", changed, err)
	}
	first := password()
	if !hexOnly.MatchString(first) {
		t.Errorf("password %q", first)
	}
	if fi, _ := os.Stat(path); fi.Mode().Perm() != 0o600 {
		t.Errorf("opencode.env mode %v", fi.Mode())
	}
	if changed, err := s.writeOpenCodeEnv(); err != nil || changed {
		t.Errorf("second call: changed %v, err %v", changed, err)
	}

	// flowd restarted: a new supervisor over the same tmpfs finds the same password.
	restarted := New(Options{Root: s.o.Root, Run: ExecRunner{}, Log: slog.New(slog.DiscardHandler)})
	if changed, err := restarted.writeOpenCodeEnv(); err != nil || changed {
		t.Errorf("after a restart: changed %v, err %v", changed, err)
	}
	if password() != first {
		t.Error("a restarted flowd replaced the password")
	}

	// The git identity, in the lines a session host's EnvironmentFile carries, and quiet on a repeat.
	setEnv(s, flowdproto.Env{GitName: `Jan "J"`, GitEmail: "j@example.com"})
	if changed, err := s.writeOpenCodeEnv(); err != nil || !changed {
		t.Fatalf("identity: changed %v, err %v", changed, err)
	}
	for _, want := range []string{`GIT_AUTHOR_NAME="Jan \"J\""`, `GIT_COMMITTER_NAME="Jan \"J\""`,
		`GIT_AUTHOR_EMAIL="j@example.com"`, `GIT_COMMITTER_EMAIL="j@example.com"`} {
		if !strings.Contains(read(), want+"\n") {
			t.Errorf("%s missing from %q", want, read())
		}
	}
	if password() != first {
		t.Error("the identity replaced the password")
	}
	if changed, err := s.writeOpenCodeEnv(); err != nil || changed {
		t.Errorf("same identity: changed %v, err %v", changed, err)
	}

	// A changed identity alone is a change.
	setEnv(s, flowdproto.Env{GitName: "Jan", GitEmail: "j@example.com"})
	if changed, err := s.writeOpenCodeEnv(); err != nil || !changed {
		t.Errorf("other identity: changed %v, err %v", changed, err)
	}
	if !strings.Contains(read(), `GIT_AUTHOR_NAME="Jan"`+"\n") {
		t.Errorf("new identity missing from %q", read())
	}

	// A first line in no form flowd writes (a truncated write, a hand edit) gets a new password.
	if err := os.WriteFile(path, []byte("garbage\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if changed, err := s.writeOpenCodeEnv(); err != nil || !changed {
		t.Fatalf("after garbage: changed %v, err %v", changed, err)
	}
	if got := password(); !hexOnly.MatchString(got) || got == first {
		t.Errorf("password after garbage %q", got)
	}

	// A file that cannot be read is not one to replace: a directory at its place stays, and the call errs.
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(path, 0o700); err != nil {
		t.Fatal(err)
	}
	if changed, err := s.writeOpenCodeEnv(); err == nil || changed {
		t.Errorf("an unreadable opencode.env: changed %v, err %v", changed, err)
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

// The sandbox's opencode serve follows the set: started while there are provider keys, stopped without, restarted on
// changed keys only when no OpenCode session runs a turn.
func TestOpenCodeUnit(t *testing.T) {
	root, err := os.MkdirTemp("", "oc")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(root) })
	units := newUnits()
	t.Cleanup(units.stopAll)
	s := New(Options{Root: root, Units: units, Run: ExecRunner{}, Exe: "flowd",
		Log: slog.New(slog.NewTextHandler(&lockedBuffer{}, nil))})
	s.ocRetry = 10 * time.Millisecond
	var busy atomic.Bool
	s.ocBusy = func(context.Context) bool { return busy.Load() }
	ctx := context.Background()

	starts := func() int { return openCodeStarts(units) }
	active := func() bool { return openCodeActive(units) }
	providers, password := s.p(layout.ProviderEnv), s.p(layout.OpenCodeEnv)

	// Without keys OpenCode has no model to run: no unit, no key file.
	_ = s.PutEnv(ctx, flowdproto.Env{Revision: 1})
	if n := starts(); n != 0 || active() {
		t.Fatalf("without keys: %d starts, active %v", n, active())
	}
	if _, err := os.Stat(providers); !os.IsNotExist(err) {
		t.Errorf("providers.env without keys: %v", err)
	}

	// A key starts the unit, on localhost's port, with both files it reads its environment from.
	_ = s.PutEnv(ctx, flowdproto.Env{Revision: 2, ProviderKeys: map[string]string{"OPENROUTER_API_KEY": "sk-or-one"}})
	if n := starts(); n != 1 || !active() {
		t.Fatalf("first key: %d starts, active %v", n, active())
	}
	units.mu.Lock()
	argv, props := units.argv[layout.OpenCodeUnit], units.props[layout.OpenCodeUnit]
	units.mu.Unlock()
	if !slices.Equal(argv, openCodeArgv()) {
		t.Errorf("argv %q", argv)
	}
	if !slices.Equal(props, s.openCodeProps()) {
		t.Errorf("props %q", props)
	}
	for _, f := range []string{providers, password} {
		if _, err := os.Stat(f); err != nil {
			t.Errorf("%s: %v", f, err)
		}
	}

	// The same key again, and a push that changes only a GitHub field: the unit runs on.
	_ = s.PutEnv(ctx, flowdproto.Env{Revision: 3, ProviderKeys: map[string]string{"OPENROUTER_API_KEY": "sk-or-one"}})
	_ = s.PutEnv(ctx, flowdproto.Env{Revision: 4, ProviderKeys: map[string]string{"OPENROUTER_API_KEY": "sk-or-one"},
		GitHubLogin: "octo"})
	if n := starts(); n != 1 || !active() {
		t.Errorf("unchanged keys: %d starts, active %v", n, active())
	}

	// Another value: restarted while no turn runs.
	_ = s.PutEnv(ctx, flowdproto.Env{Revision: 5, ProviderKeys: map[string]string{"OPENROUTER_API_KEY": "sk-or-two"}})
	if n := starts(); n != 2 || !active() {
		t.Fatalf("other value: %d starts, active %v", n, active())
	}

	// A turn running holds the restart back: the key file is already current, the unit is not restarted under the
	// answer, and the owed restart follows once the turn ended.
	busy.Store(true)
	_ = s.PutEnv(ctx, flowdproto.Env{Revision: 6, ProviderKeys: map[string]string{"OPENROUTER_API_KEY": "sk-or-three"}})
	time.Sleep(50 * time.Millisecond)
	if n := starts(); n != 2 {
		t.Errorf("turn running: %d starts", n)
	}
	if b, _ := os.ReadFile(providers); !strings.Contains(string(b), "sk-or-three") {
		t.Errorf("providers.env during the turn: %q", b)
	}
	busy.Store(false)
	deadline := time.Now().Add(2 * time.Second)
	for starts() != 3 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if n := starts(); n != 3 || !active() {
		t.Fatalf("after the turn: %d starts, active %v", n, active())
	}

	// Keys gone: the unit goes, the password stays (a new one would be a new login for every client).
	kept, err := os.ReadFile(password)
	if err != nil {
		t.Fatal(err)
	}
	_ = s.PutEnv(ctx, flowdproto.Env{Revision: 7})
	if active() {
		t.Error("the unit runs without keys")
	}
	if _, err := os.Stat(providers); !os.IsNotExist(err) {
		t.Errorf("providers.env without keys: %v", err)
	}

	// And back again: the same unit, the password it had.
	_ = s.PutEnv(ctx, flowdproto.Env{Revision: 8, ProviderKeys: map[string]string{"OPENROUTER_API_KEY": "sk-or-four"}})
	if n := starts(); n != 4 || !active() {
		t.Fatalf("keys back: %d starts, active %v", n, active())
	}
	if b, _ := os.ReadFile(password); string(b) != string(kept) {
		t.Errorf("password replaced: %q, want %q", b, kept)
	}
}

// A turn of an OpenCode session is what holds a restart back; a Claude session's turn never counts, and a listing that
// fails counts as busy.
func TestOpenCodeBusy(t *testing.T) {
	r := newRig(t)
	ctx := context.Background()
	s := New(Options{Root: r.root, Units: r.units, Run: ExecRunner{}, Log: slog.New(slog.DiscardHandler)})

	// A listing that fails says nothing about turns: the unit is not restarted on a guess.
	failing := New(Options{Root: r.root, Units: listFails{r.units}, Run: ExecRunner{},
		Log: slog.New(slog.DiscardHandler)})
	if !failing.openCodeBusy(ctx) {
		t.Error("a failing listing counted as no turn")
	}

	for _, spec := range []flowdproto.SessionSpec{
		{ID: "s-cl", Name: "s-cl", Provider: event.ProviderClaude, Model: "m", Mode: event.PermissionModeAsk,
			Replay: true},
		{ID: "s-oc", Name: "s-oc", Provider: event.ProviderOpencode, Model: "m", Mode: event.PermissionModeAsk,
			Replay: true},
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

// A restart of opencode serve held back by a running turn is owed in a file, not in flowd's memory: the flowd that
// takes over after a restart of its own finds the marker and carries the restart out once the turn ended.
func TestOpenCodeRestartOwedSurvivesFlowd(t *testing.T) {
	root, err := os.MkdirTemp("", "oc")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(root) })
	units := newUnits()
	t.Cleanup(units.stopAll)
	ctx := context.Background()
	discard := slog.New(slog.DiscardHandler)
	keys := func(value string) map[string]string { return map[string]string{"OPENROUTER_API_KEY": value} }

	// A holds the restart back for the whole test and never carries it out itself: were it to run, it would put the
	// marker back the moment B cleared it. Its retry goroutine is parked and ends with the test binary.
	a := New(Options{Root: root, Units: units, Run: ExecRunner{}, Exe: "flowd", Log: discard})
	a.ocRetry = time.Hour
	a.ocBusy = func(context.Context) bool { return true }
	_ = a.PutEnv(ctx, flowdproto.Env{Revision: 1, ProviderKeys: keys("sk-or-one")})
	_ = a.PutEnv(ctx, flowdproto.Env{Revision: 2, ProviderKeys: keys("sk-or-two")})
	marker := root + layout.OpenCodeRestart
	if n := openCodeStarts(units); n != 1 || !openCodeActive(units) {
		t.Fatalf("held back: %d starts, active %v", n, openCodeActive(units))
	}
	if _, err := os.Stat(marker); err != nil {
		t.Fatalf("no marker for the owed restart: %v", err)
	}

	// flowd restarted: the unit still runs, and the push brings the same keys the held-back restart was owed for.
	var busy atomic.Bool
	b := New(Options{Root: root, Units: units, Run: ExecRunner{}, Exe: "flowd", Log: discard})
	b.ocRetry = 10 * time.Millisecond
	b.ocBusy = func(context.Context) bool { return busy.Load() }
	busy.Store(true)
	_ = b.PutEnv(ctx, flowdproto.Env{Revision: 1, ProviderKeys: keys("sk-or-two")})
	if n := openCodeStarts(units); n != 1 {
		t.Errorf("while the turn runs: %d starts", n)
	}
	if _, err := os.Stat(marker); err != nil {
		t.Errorf("marker gone during the turn: %v", err)
	}

	busy.Store(false)
	deadline := time.Now().Add(2 * time.Second)
	for openCodeStarts(units) != 2 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if n := openCodeStarts(units); n != 2 || !openCodeActive(units) {
		t.Fatalf("after the turn: %d starts, active %v", n, openCodeActive(units))
	}
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Errorf("marker left after the restart: %v", err)
	}
	// The parked flowd reaches no unit of its own.
	time.Sleep(50 * time.Millisecond)
	if n := openCodeStarts(units); n != 2 {
		t.Errorf("a start by the parked flowd: %d starts", n)
	}
}

// ocSandbox is a supervisor over a temporary root with in-process units, its log kept, and the sandbox's opencode
// serve handled by it: a fast retry, and an ocBusy the test drives.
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
	o.Supervisor = New(Options{Root: root, Units: o.units, Run: ExecRunner{}, Exe: "flowd",
		Log: slog.New(slog.NewTextHandler(o.log, nil))})
	o.ocRetry = 10 * time.Millisecond
	o.ocBusy = func(context.Context) bool { return o.busy.Load() }
	return o
}

// waitOpenCode polls until the unit was started n times, or the tests gave up on it.
func waitOpenCode(t *testing.T, units *procUnits, n int) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for openCodeStarts(units) != n && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
}

// A changed git identity alone changes opencode.env, so the unit restarts: the commands OpenCode runs commit as the
// owner from then on.
func TestOpenCodeGitIdentityRestarts(t *testing.T) {
	o := newOCSandbox(t)
	ctx := context.Background()
	keys := map[string]string{"OPENROUTER_API_KEY": "sk-or-one"}
	_ = o.PutEnv(ctx, flowdproto.Env{Revision: 1, ProviderKeys: keys})
	if n := openCodeStarts(o.units); n != 1 {
		t.Fatalf("first key: %d starts", n)
	}
	_ = o.PutEnv(ctx, flowdproto.Env{Revision: 2, ProviderKeys: keys, GitName: "Jan", GitEmail: "j@example.com"})
	if n := openCodeStarts(o.units); n != 2 || !openCodeActive(o.units) {
		t.Fatalf("identity change: %d starts, active %v", n, openCodeActive(o.units))
	}
	if b, _ := os.ReadFile(o.p(layout.OpenCodeEnv)); !strings.Contains(string(b),
		`GIT_AUTHOR_EMAIL="j@example.com"`+"\n") {
		t.Errorf("identity not in opencode.env: %q", b)
	}
}

// A stop or a start that fails leaves the restart owed in the marker, and the retry carries it out: the push that
// failed need not come again.
func TestOpenCodeFailedRestartRetried(t *testing.T) {
	for _, op := range []string{"stop", "start"} {
		t.Run(op, func(t *testing.T) {
			o := newOCSandbox(t)
			ctx := context.Background()
			_ = o.PutEnv(ctx, flowdproto.Env{Revision: 1, ProviderKeys: map[string]string{"OPENROUTER_API_KEY": "sk-or-one"}})
			if n := openCodeStarts(o.units); n != 1 {
				t.Fatalf("first key: %d starts", n)
			}
			o.units.failOnce(op, errors.New("systemctl "+op+": exit status 1"))
			_ = o.PutEnv(ctx, flowdproto.Env{Revision: 2, ProviderKeys: map[string]string{"OPENROUTER_API_KEY": "sk-or-two"}})
			marker := o.p(layout.OpenCodeRestart)
			if _, err := os.Stat(marker); err != nil {
				t.Fatalf("no marker after the failed %s: %v", op, err)
			}
			waitOpenCode(t, o.units, 2)
			if n := openCodeStarts(o.units); n != 2 || !openCodeActive(o.units) {
				t.Fatalf("after the retry: %d starts, active %v", n, openCodeActive(o.units))
			}
			if _, err := os.Stat(marker); !os.IsNotExist(err) {
				t.Errorf("marker left after the retry: %v", err)
			}
			if out := o.log.String(); !strings.Contains(out, "bringing opencode serve in line") {
				t.Errorf("the failure was not logged: %q", out)
			}
		})
	}
}

// The last key gone is Flow switching OpenCode off: with a turn running the stop waits like a restart does, and the
// unit keeps serving that turn.
func TestOpenCodeStopHeldBackByTurn(t *testing.T) {
	o := newOCSandbox(t)
	ctx := context.Background()
	_ = o.PutEnv(ctx, flowdproto.Env{Revision: 1, ProviderKeys: map[string]string{"OPENROUTER_API_KEY": "sk-or-one"}})
	if n := openCodeStarts(o.units); n != 1 {
		t.Fatalf("first key: %d starts", n)
	}
	o.busy.Store(true)
	_ = o.PutEnv(ctx, flowdproto.Env{Revision: 2})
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
	deadline := time.Now().Add(2 * time.Second)
	for openCodeActive(o.units) && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if openCodeActive(o.units) {
		t.Fatal("the unit still runs without keys")
	}
	if _, err := os.Stat(o.p(layout.OpenCodeRestart)); !os.IsNotExist(err) {
		t.Errorf("marker left: %v", err)
	}
}

// A hold ends: a revoked key must not stay in use because a session sits at a prompt, so past ocHold the unit restarts
// over the running turn, with one Warn.
func TestOpenCodeHoldEnds(t *testing.T) {
	o := newOCSandbox(t)
	o.ocHold = 30 * time.Millisecond
	o.busy.Store(true) // the turn never ends
	ctx := context.Background()
	_ = o.PutEnv(ctx, flowdproto.Env{Revision: 1, ProviderKeys: map[string]string{"OPENROUTER_API_KEY": "sk-or-one"}})
	if n := openCodeStarts(o.units); n != 1 {
		t.Fatalf("first key: %d starts", n)
	}
	_ = o.PutEnv(ctx, flowdproto.Env{Revision: 2, ProviderKeys: map[string]string{"OPENROUTER_API_KEY": "sk-or-two"}})
	waitOpenCode(t, o.units, 2)
	if n := openCodeStarts(o.units); n != 2 || !openCodeActive(o.units) {
		t.Fatalf("over the turn: %d starts, active %v", n, openCodeActive(o.units))
	}
	out := o.log.String()
	if !strings.Contains(out, "restart held back by a running turn") {
		t.Errorf("no held-back line: %q", out)
	}
	if n := strings.Count(out, "restarted over a running turn"); n != 1 {
		t.Errorf("%d warns over the turn, want 1: %q", n, out)
	}
}

// A hold says so once, not once per retry: a session that sits at a prompt for hours must not fill flowd's log.
func TestOpenCodeHoldIsQuiet(t *testing.T) {
	o := newOCSandbox(t)
	o.ocRetry = 5 * time.Millisecond
	o.ocHold = 100 * time.Millisecond
	o.busy.Store(true)
	ctx := context.Background()
	_ = o.PutEnv(ctx, flowdproto.Env{Revision: 1, ProviderKeys: map[string]string{"OPENROUTER_API_KEY": "sk-or-one"}})
	_ = o.PutEnv(ctx, flowdproto.Env{Revision: 2, ProviderKeys: map[string]string{"OPENROUTER_API_KEY": "sk-or-two"}})
	time.Sleep(60 * time.Millisecond) // about ten retries of the hold
	if n := strings.Count(o.log.String(), "held back by a running turn"); n != 1 {
		t.Errorf("%d held-back lines, want 1: %q", n, o.log.String())
	}
	if n := openCodeStarts(o.units); n != 1 {
		t.Errorf("%d starts during the hold", n)
	}
	// The hold ends, which also ends the retry goroutine instead of leaving it behind.
	waitOpenCode(t, o.units, 2)
}

// listFails is the units with a listing that fails, as systemctl's does when the machine is out of memory.
type listFails struct{ Units }

func (listFails) List(context.Context, string) ([]string, error) {
	return nil, errors.New("systemctl list-units: exit status 1")
}
