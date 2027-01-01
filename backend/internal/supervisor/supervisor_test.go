package supervisor

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"maps"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/trick77/ship/kit/waittest"

	"github.com/trick77/flow/internal/event"
	"github.com/trick77/flow/internal/eventlog"
	"github.com/trick77/flow/internal/flowdclient"
	"github.com/trick77/flow/internal/flowdproto"
	"github.com/trick77/flow/internal/host"
	"github.com/trick77/flow/internal/hostproto"
	"github.com/trick77/flow/internal/layout"
)

// procUnits runs hosts in this process: a unit is a goroutine running host.Run, which outlives the Supervisor
// that started it, as a systemd unit outlives flowd.
type procUnits struct {
	mu      sync.Mutex
	running map[string]context.CancelFunc
	done    map[string]chan struct{}
	started []string
	// props and argv are the systemd properties and the command line of each agent unit started, by unit.
	props map[string][]string
	argv  map[string][]string
	// fail makes the next call of an operation ("state", "stop", "start") on the opencode unit fail, once, as a
	// systemctl that fails does.
	fail map[string]error
	// rootProps are the systemd properties of each root unit started.
	rootProps map[string][]string
}

// rigHostWait is the HostWait of a flowd whose hosts run in this process: longer than procUnits retries a host start
// that meets a locked event log.
const rigHostWait = 2 * waittest.HangGuard

func newUnits() *procUnits {
	return &procUnits{running: map[string]context.CancelFunc{}, done: map[string]chan struct{}{},
		props: map[string][]string{}, argv: map[string][]string{}, fail: map[string]error{}}
}

// failOnce makes the next call of op on the opencode unit fail.
func (u *procUnits) failOnce(op string, err error) {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.fail[op] = err
}

// takeFail takes the error queued for this operation of the opencode unit, if any; u.mu is held.
func (u *procUnits) takeFail(unit, op string) error {
	if unit != layout.OpenCodeUnit {
		return nil
	}
	err := u.fail[op]
	delete(u.fail, op)
	return err
}

func (u *procUnits) Start(_ context.Context, unit string, argv, props []string) error {
	u.mu.Lock()
	defer u.mu.Unlock()
	// opencode serve runs nothing in this process: the unit is there while its context lives, which Stop ends.
	if unit == layout.OpenCodeUnit {
		if err := u.takeFail(unit, "start"); err != nil {
			return err
		}
		if _, ok := u.running[unit]; ok {
			return errors.New("unit " + unit + " already loaded")
		}
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan struct{})
		u.running[unit], u.done[unit] = cancel, done
		u.started = append(u.started, unit)
		u.props[unit], u.argv[unit] = props, argv
		go func() {
			defer close(done)
			<-ctx.Done()
			u.mu.Lock()
			delete(u.running, unit)
			u.mu.Unlock()
		}()
		return nil
	}
	if argv[1] != "host" {
		return errors.New("not a host")
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	u.running[unit], u.done[unit] = cancel, done
	u.started = append(u.started, unit)
	go func() {
		defer close(done)
		// A host here shares the test process's descriptors: a command a parallel test forks holds the previous
		// host's event log (and its lock) from fork to exec, which a host in its own process never meets. That
		// refusal is retried for a moment; any other end of the host is final.
		for deadline := time.Now().Add(waittest.HangGuard); ; {
			err := host.Run(ctx, argv[2:], "test", slog.New(slog.DiscardHandler))
			if !errors.Is(err, eventlog.ErrLocked) || ctx.Err() != nil || time.Now().After(deadline) {
				break
			}
			time.Sleep(10 * time.Millisecond)
		}
		u.mu.Lock()
		delete(u.running, unit)
		u.mu.Unlock()
	}()
	return nil
}

// StartRoot runs a job's runner in this process, as Start runs a host; its props are kept for the tests.
func (u *procUnits) StartRoot(_ context.Context, unit string, argv, props []string) error {
	u.mu.Lock()
	defer u.mu.Unlock()
	if argv[1] != "job" {
		return errors.New("not a job")
	}
	if _, ok := u.running[unit]; ok {
		return errors.New("unit " + unit + " already loaded")
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	u.running[unit], u.done[unit] = cancel, done
	u.started = append(u.started, unit)
	if u.rootProps == nil {
		u.rootProps = map[string][]string{}
	}
	u.rootProps[unit] = props
	go func() {
		defer close(done)
		_ = RunJob(ctx, argv[2:], slog.New(slog.DiscardHandler))
		u.mu.Lock()
		delete(u.running, unit)
		u.mu.Unlock()
	}()
	return nil
}

// rootPropsOf returns the systemd properties the root unit was started with, nil if it never was.
func (u *procUnits) rootPropsOf(unit string) []string {
	u.mu.Lock()
	defer u.mu.Unlock()
	return u.rootProps[unit]
}

func (u *procUnits) State(_ context.Context, unit string) (flowdproto.UnitState, error) {
	u.mu.Lock()
	defer u.mu.Unlock()
	if err := u.takeFail(unit, "state"); err != nil {
		return "", err
	}
	if _, ok := u.running[unit]; ok {
		return flowdproto.UnitActive, nil
	}
	return flowdproto.UnitMissing, nil
}

func (u *procUnits) List(_ context.Context, glob string) ([]string, error) {
	u.mu.Lock()
	defer u.mu.Unlock()
	var out []string
	for unit := range u.running {
		if strings.HasPrefix(unit, strings.TrimSuffix(glob, "*")) {
			out = append(out, unit)
		}
	}
	return out, nil
}

func (u *procUnits) Stop(_ context.Context, unit string) error {
	u.mu.Lock()
	if err := u.takeFail(unit, "stop"); err != nil {
		u.mu.Unlock()
		return err
	}
	cancel, ok := u.running[unit]
	done := u.done[unit]
	u.mu.Unlock()
	if ok {
		cancel()
		<-done
	}
	return nil
}

func (u *procUnits) stopAll() {
	u.mu.Lock()
	var units []string
	for unit := range u.running {
		units = append(units, unit)
	}
	u.mu.Unlock()
	for _, unit := range units {
		_ = u.Stop(context.Background(), unit)
	}
}

func gitRun(t *testing.T, dir string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@example.com", "GIT_COMMITTER_NAME=t",
		"GIT_COMMITTER_EMAIL=t@example.com")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
}

// remote makes a bare repository base/owner/name.git with one commit on master.
func remote(t *testing.T, base, full string) {
	t.Helper()
	bare := filepath.Join(base, full+".git")
	_ = os.MkdirAll(bare, 0o755)
	gitRun(t, bare, "init", "--quiet", "--bare", "--initial-branch=master")
	work := filepath.Join(t.TempDir(), "w")
	gitRun(t, "", "clone", "--quiet", bare, work)
	_ = os.WriteFile(filepath.Join(work, "README"), []byte(full), 0o644)
	gitRun(t, work, "add", ".")
	gitRun(t, work, "commit", "--quiet", "-m", "first")
	gitRun(t, work, "push", "--quiet", "origin", "HEAD:master")
}

type rig struct {
	t     *testing.T
	root  string
	base  string
	units *procUnits
	// over, when set, is the Units flowd uses instead of units (a wrapper around it).
	over Units
	// log, when set, is flowd's logger from its next start (flowd()); discarded otherwise.
	log *slog.Logger
	srv *httptest.Server
	api flowdproto.API
}

func newRig(t *testing.T) *rig {
	t.Helper()
	// macOS: $TMPDIR is /var/folders/…, a symlink into /private and long. git names worktrees by their resolved
	// path, and a unix socket path holds 103 bytes: the rig sits in /private/tmp there.
	tmp := ""
	if runtime.GOOS == "darwin" {
		tmp = "/private/tmp"
	}
	root, err := os.MkdirTemp(tmp, "sv") // unix socket paths are short
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(root) })
	base := filepath.Join(t.TempDir(), "remote") + "/"
	remote(t, base, "trick77/toolkit")
	remote(t, base, "trick77/ship")
	r := &rig{t: t, root: root, base: base, units: newUnits()}
	t.Cleanup(r.units.stopAll)
	r.flowd()
	// Flow's bring-up pushes the set before anything else; flowd starts no unit without one. A restart (flowd())
	// loses it, as a real one does.
	if err := r.api.PutEnv(context.Background(), flowdproto.Env{Revision: 1}); err != nil {
		t.Fatal(err)
	}
	return r
}

// flowd starts (or restarts) flowd: a new Supervisor over the same root and units.
func (r *rig) flowd() {
	if r.srv != nil {
		r.srv.CloseClientConnections()
		r.srv.Close()
	}
	var units Units = r.units
	if r.over != nil {
		units = r.over
	}
	log := r.log
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}
	s := New(Options{Version: "test", Root: r.root, Units: units, Run: ExecRunner{}, Exe: "flowd",
		HostArgs: []string{"--pace", "0"}, CloneBase: "file://" + r.base, Log: log, HostWait: rigHostWait})
	s.Reattach(context.Background())
	r.srv = httptest.NewServer(s.Handler("tok"))
	r.t.Cleanup(r.srv.Close)
	r.api = flowdclient.NewDialer().Dial(flowdproto.Endpoint{Address: strings.TrimPrefix(r.srv.URL, "http://"), Token: "tok"})
}

func command(t *testing.T, id string, kind event.CommandKind, payload any) event.Command {
	t.Helper()
	c, err := event.NewCommand(id, "s1", kind, payload)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

// collect follows the stream from after until an event matches stop, returning everything seen.
func collect(t *testing.T, api flowdproto.API, after int64, stop func(event.Event) bool) []event.Event {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), waittest.HangGuard)
	defer cancel()
	var out []event.Event
	for e, err := range api.Events(ctx, "s1", after) {
		if err != nil {
			t.Fatalf("stream: %v (after %d events)", err, len(out))
		}
		out = append(out, e)
		if stop(e) {
			return out
		}
	}
	t.Fatal("stream ended")
	return nil
}

func durable(evs []event.Event) []event.Event {
	var out []event.Event
	for _, e := range evs {
		if e.Seq > 0 {
			out = append(out, e)
		}
	}
	return out
}

func kindIs(k event.EventKind) func(event.Event) bool {
	return func(e event.Event) bool { return e.Kind == k }
}

func TestSessionLifecycle(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	ctx := context.Background()
	st, err := r.api.EnsureRepo(ctx, flowdproto.RepoSpec{ProjectDir: testPD, Repo: "trick77/toolkit", DefaultBranch: "master"})
	if err != nil || st.Path != layout.Checkout(testPD, "toolkit") {
		t.Fatalf("EnsureRepo = %+v, %v", st, err)
	}
	spec := flowdproto.SessionSpec{ProjectDir: testPD, ID: "s1", Name: "demo", Provider: event.ProviderClaude, Model: "m",
		Mode: event.PermissionModeAuto, Limits: flowdproto.Limits{MemoryMaxBytes: 1 << 30, CPUQuotaPercent: 200}, Replay: true,
		Worktrees: []flowdproto.WorktreeSpec{
			{Repo: "trick77/toolkit", Branch: "flow/demo", BaseRef: "origin/master"},
			{Repo: "trick77/ship", Branch: "flow/demo", BaseRef: "origin/master"}}}
	ss, err := r.api.EnsureSession(ctx, spec)
	if err != nil {
		t.Fatal(err)
	}
	if ss.Unit != flowdproto.UnitActive || len(ss.Worktrees) != 2 || ss.Dir != layout.SessionDir(testPD, "demo") {
		t.Fatalf("session %+v", ss)
	}
	for _, repo := range []string{"toolkit", "ship"} {
		if _, err := os.Stat(filepath.Join(r.root, layout.Worktree(testPD, "demo", repo), "README")); err != nil {
			t.Errorf("worktree %s: %v", repo, err)
		}
	}
	if again, err := r.api.EnsureSession(ctx, spec); err != nil || len(r.units.started) != 1 || again.LastSeq != ss.LastSeq {
		t.Errorf("second EnsureSession started another host: %v %v", r.units.started, err)
	}

	// The turn blocks on the permission request until the reply.
	if res, err := r.api.Command(ctx, command(t, "m1", event.CmdMessageSend, event.MessageSend{MessageID: "m1",
		Text: "go", Origin: event.MessageOriginUser})); err != nil || res.Duplicate {
		t.Fatalf("Command = %+v, %v", res, err)
	}
	evs := collect(t, r.api, 0, kindIs(event.KindPermissionRequested))
	var req event.PermissionRequested
	_ = json.Unmarshal(evs[len(evs)-1].Data, &req)

	// flowd restarts while the turn waits; the host keeps it.
	r.flowd()
	if st, err := r.api.Session(ctx, "s1"); err != nil || st.ID != "s1" || st.Status != event.SessionStatusApproval {
		t.Fatalf("Session after restart = %+v, %v", st, err)
	}
	if res, _ := r.api.Command(ctx, command(t, "m1", event.CmdMessageSend, event.MessageSend{MessageID: "m1",
		Text: "go", Origin: event.MessageOriginUser})); !res.Duplicate {
		t.Error("a retried message was not a duplicate")
	}
	if _, err := r.api.Command(ctx, command(t, "r1", event.CmdPermissionReply, event.PermissionReply{
		RequestID: req.RequestID, Decision: "allow_once"})); err != nil {
		t.Fatal(err)
	}
	last := durable(evs)[len(durable(evs))-1].Seq
	rest := collect(t, r.api, last, func(e event.Event) bool {
		return e.Kind == event.KindSessionStatus && string(e.Data) == `{"status":"done"}`
	})
	all := append(durable(evs), durable(rest)...)
	for i, e := range all {
		if e.Seq != int64(i+1) {
			t.Fatalf("seq %d at %d: lost or duplicated", e.Seq, i)
		}
	}
	// Live deltas are not asserted: at pace 0 they can all pass before the subscription opens (host tests cover them).

	st2, err := r.api.Session(ctx, "s1")
	if err != nil || st2.Status != event.SessionStatusDone || st2.LastSeq != all[len(all)-1].Seq {
		t.Errorf("Session = %+v, %v", st2, err)
	}
	if err := r.api.StopSession(ctx, "s1", false); err != nil {
		t.Fatal(err)
	}
	// With the host gone the log is still served, the state read from it.
	st3, err := r.api.Session(ctx, "s1")
	if err != nil || st3.Unit != flowdproto.UnitMissing || st3.Status != event.SessionStatusDone || st3.LastSeq != st2.LastSeq+0 {
		t.Errorf("stopped session = %+v, %v", st3, err)
	}
	// The read-back ends with stream.caught_up, after every replayed event, naming the last one.
	again := collect(t, r.api, 0, kindIs(event.KindStreamCaughtUp))
	if len(durable(again)) != int(st2.LastSeq) || again[len(again)-2].Seq != st2.LastSeq {
		t.Errorf("read back %d of %d events before caught up", len(durable(again)), st2.LastSeq)
	}
	if p, err := again[len(again)-1].Payload(); err != nil || p.(*event.StreamCaughtUp).Seq != st2.LastSeq ||
		again[len(again)-1].Seq != 0 {
		t.Errorf("caught up = %+v, %v, want seq %d", p, err, st2.LastSeq)
	}
	// The restarted flowd holds no set: it starts no host (one would run without its credential) until Flow
	// pushes again.
	if _, err := r.api.EnsureSession(ctx, spec); !errors.Is(err, flowdproto.ErrUnavailable) ||
		len(r.units.started) != 1 {
		t.Fatalf("host start without a set: %v (starts %v)", err, r.units.started)
	}
	if err := r.api.PutEnv(ctx, flowdproto.Env{Revision: 3}); err != nil {
		t.Error(err)
	}
	// The next start resumes.
	if _, err := r.api.EnsureSession(ctx, spec); err != nil {
		t.Fatal(err)
	}
	resumed := collect(t, r.api, st2.LastSeq, kindIs(event.KindSessionResumed))
	if len(durable(resumed)) != 1 {
		t.Errorf("after restart: %v", resumed)
	}
	if err := r.api.StopSession(ctx, "s1", true); err != nil {
		t.Errorf("stop and remove: %v", err)
	}
	if _, err := os.Stat(filepath.Join(r.root, layout.Worktree(testPD, "demo", "ship"))); err == nil {
		t.Error("worktree left after remove")
	}
}

// A stream open across a host restart subscribes to the new host: without that it gets no live frames from it.
func TestSubscribe_followsARestartedHost(t *testing.T) {
	t.Parallel()
	s, _, _ := credSupervisor(t)
	sock := s.p(layout.HostSocket("s1"))
	if err := os.MkdirAll(filepath.Dir(sock), 0o750); err != nil {
		t.Fatal(err)
	}
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	// The host: the first subscription ends at once, as with a host that stops; the second gets a live frame.
	go func() {
		for n := 1; ; n++ {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			defer func() { _ = conn.Close() }()
			var req hostproto.Request
			if json.NewDecoder(conn).Decode(&req) != nil || req.Op != hostproto.OpSubscribe {
				return
			}
			enc := json.NewEncoder(conn)
			_ = enc.Encode(hostproto.Response{ID: req.ID})
			if n == 1 {
				_ = conn.Close()
				continue
			}
			_ = enc.Encode(hostproto.Frame{Live: &event.Event{Kind: event.KindAssistantTextDelta}})
		}
	}()
	live := make(chan event.Event, 1)
	go s.subscribe(t.Context(), "s1", make(chan struct{}, 1), live)
	if e := waittest.Recv(t, "a live frame of the second host", live); e.Kind != event.KindAssistantTextDelta {
		t.Errorf("live frame %s", e.Kind)
	}
}

func TestRefusals(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	ctx := context.Background()
	for name, err := range map[string]error{
		"bad repo": func() error {
			_, err := r.api.EnsureRepo(ctx, flowdproto.RepoSpec{ProjectDir: testPD, Repo: "../x"})
			return err
		}(),
		"bad session": func() error {
			_, err := r.api.EnsureSession(ctx, sessionSpec("A/B", "demo"))
			return err
		}(),
		"repo in a dotted project dir": func() error {
			_, err := r.api.EnsureRepo(ctx, flowdproto.RepoSpec{ProjectDir: "..", Repo: "trick77/toolkit"})
			return err
		}(),
	} {
		if !errors.Is(err, flowdproto.ErrInvalid) {
			t.Errorf("%s: %v, want ErrInvalid", name, err)
		}
	}
	bad := flowdclient.NewDialer().Dial(flowdproto.Endpoint{Address: strings.TrimPrefix(r.srv.URL, "http://"), Token: "x"})
	if _, err := bad.Hello(ctx); !errors.Is(err, flowdproto.ErrUnauthorized) {
		t.Errorf("wrong token: %v", err)
	}
	// The body's session must be the path's.
	req, _ := http.NewRequest(http.MethodPost, r.srv.URL+"/v1/sessions/s1/commands", strings.NewReader(`{"session":"s2"}`))
	req.Header.Set("Authorization", "Bearer tok")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusBadRequest {
		t.Errorf("path/body mismatch: %d", resp.StatusCode)
	}
}

// The spec lies in a directory the agent owns: a link planted at its name is replaced, never written through, and
// a spec whose name or directory flowd did not write is refused, not acted on.
func TestSpec_plantedLinkAndTamperedFields(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	s := New(Options{Root: root})
	path := s.p(layout.SessionSpecFile("s1"))
	_ = os.MkdirAll(filepath.Dir(path), 0o700)
	victim := filepath.Join(root, "flowd.json")
	_ = os.WriteFile(victim, []byte("config"), 0o600)
	if err := os.Symlink(victim, path); err != nil {
		t.Fatal(err)
	}
	sp := host.Spec{Session: flowdproto.SessionSpec{ProjectDir: testPD, ID: "s1", Name: "demo"}, Dir: layout.SessionDir(testPD, "demo")}
	if err := s.writeSpec(sp); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(victim); string(b) != "config" {
		t.Errorf("written through the link: %q", b)
	}
	if fi, err := os.Lstat(path); err != nil || !fi.Mode().IsRegular() || fi.Mode().Perm() != 0o600 {
		t.Errorf("spec %v, %v", fi.Mode(), err)
	}
	if got, err := s.readSpec("s1"); err != nil || got.Dir != sp.Dir {
		t.Errorf("read back %+v, %v", got, err)
	}
	withCwd := sp
	withCwd.Cwd = layout.Worktree(testPD, "demo", "toolkit")
	if err := s.writeSpec(withCwd); err != nil {
		t.Fatal(err)
	}
	if got, err := s.readSpec("s1"); err != nil || got.Cwd != withCwd.Cwd {
		t.Errorf("spec with a worktree cwd: %+v, %v", got, err)
	}
	if left, _ := filepath.Glob(filepath.Join(filepath.Dir(path), ".tmp-*")); len(left) != 0 {
		t.Errorf("temporary files left: %v", left)
	}
	for _, bad := range []host.Spec{
		{Session: flowdproto.SessionSpec{ProjectDir: testPD, ID: "s1", Name: "demo"}, Dir: "/etc"},
		{Session: flowdproto.SessionSpec{ProjectDir: testPD, ID: "s1", Name: "../x"}, Dir: layout.SessionDir(testPD, "../x")},
		{Session: flowdproto.SessionSpec{ProjectDir: testPD, ID: "s2", Name: "demo"}, Dir: layout.SessionDir(testPD, "demo")},
		{Session: flowdproto.SessionSpec{ProjectDir: testPD, ID: "s1", Name: "demo"}, Dir: layout.SessionDir(testPD, "demo"), Cwd: "/etc"},
		// The project directory is the agent's to write too: an invalid one, or a Dir of another project.
		{Session: flowdproto.SessionSpec{ProjectDir: "..", ID: "s1", Name: "demo"}, Dir: layout.SessionDir("..", "demo")},
		{Session: flowdproto.SessionSpec{ProjectDir: testPD, ID: "s1", Name: "demo"}, Dir: layout.SessionDir("other-abc123", "demo")},
	} {
		b, _ := json.Marshal(bad)
		_ = os.WriteFile(path, b, 0o600)
		if _, err := s.readSpec("s1"); err == nil {
			t.Errorf("tampered spec accepted: %+v", bad)
		}
	}
}

// Parents flowd creates for an agent directory (/run/flow/sessions after a boot cleared the tmpfs) stay traversable
// for the agent user, or its host cannot bind its socket.
func TestMkdirAgent_parentsTraversable(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	s := New(Options{Root: root})
	dir := filepath.Join(root, "run", "flow", "sessions", "s1")
	if err := s.mkdirAgent(dir); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{filepath.Join(root, "run", "flow"), filepath.Join(root, "run", "flow", "sessions")} {
		if fi, err := os.Stat(p); err != nil || fi.Mode().Perm()&0o001 == 0 {
			t.Errorf("%s: mode %v, %v: others cannot traverse it", p, fi.Mode().Perm(), err)
		}
	}
	if fi, _ := os.Stat(dir); fi.Mode().Perm() != 0o750 {
		t.Errorf("agent dir mode %v", fi.Mode().Perm())
	}
}

// A session directory belongs to one session id: another session with the same name never adopts its worktrees;
// the same session after a crash (worktrees made, spec not written) does; stop-and-remove frees the name.
func TestEnsureSession_adoptsOnlyItsOwnWorktrees(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	ctx := context.Background()
	spec := func(id string) flowdproto.SessionSpec {
		return flowdproto.SessionSpec{ProjectDir: testPD, ID: id, Name: "same", Provider: event.ProviderClaude, Model: "m", Mode: "auto",
			Replay: true, Worktrees: []flowdproto.WorktreeSpec{{Repo: "trick77/toolkit", Branch: "flow/same", BaseRef: "origin/master"}}}
	}
	if _, err := r.api.EnsureSession(ctx, spec("s1")); err != nil {
		t.Fatal(err)
	}
	if err := r.api.StopSession(ctx, "s1", false); err != nil {
		t.Fatal(err)
	}
	_ = os.Remove(filepath.Join(r.root, layout.SessionSpecFile("s1"))) // as if flowd died before writing it
	if _, err := r.api.EnsureSession(ctx, spec("s1")); err != nil {
		t.Fatalf("the same session after a crash: %v", err)
	}
	if _, err := r.api.EnsureSession(ctx, spec("s2")); err == nil {
		t.Fatal("another session adopted the directory and worktree of s1")
	}
	if err := r.api.StopSession(ctx, "s1", true); err != nil {
		t.Fatal(err)
	}
	if _, err := r.api.EnsureSession(ctx, spec("s2")); err != nil {
		t.Errorf("name not freed by stop-and-remove: %v", err)
	}
}

// cutUnits ends the caller's request right after it started a unit, once: the call ends before the announcement.
type cutUnits struct {
	*procUnits
	cut atomic.Pointer[context.CancelFunc]
}

func (u *cutUnits) Start(ctx context.Context, unit string, argv, props []string) error {
	err := u.procUnits.Start(ctx, unit, argv, props)
	if cut := u.cut.Swap(nil); cut != nil {
		(*cut)()
		<-ctx.Done() // flowd sees the caller gone
	}
	return err
}

// A start cut off between the host's start and the announcement is made up for by the next call, though the host
// runs: the log names the worktree added and the branch renamed while no host ran.
func TestEnsureSession_announcesToARunningHost(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	units := &cutUnits{procUnits: r.units}
	r.over = units
	r.flowd()
	ctx := waittest.Context(t)
	if err := r.api.PutEnv(ctx, flowdproto.Env{Revision: 1}); err != nil {
		t.Fatal(err)
	}
	if _, err := r.api.EnsureSession(ctx, sessionSpec("s1", "demo", "trick77/toolkit")); err != nil {
		t.Fatal(err)
	}
	if err := r.api.StopSession(ctx, "s1", false); err != nil {
		t.Fatal(err)
	}
	if _, err := r.api.RenameBranch(ctx, "s1", flowdproto.BranchRename{From: "flow/demo", To: "flow/new"}); err != nil {
		t.Fatal(err)
	}
	spec := sessionSpec("s1", "demo", "trick77/toolkit", "trick77/ship")
	cutCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	units.cut.Store(&cancel)
	if _, err := r.api.EnsureSession(cutCtx, spec); !errors.Is(err, context.Canceled) {
		t.Fatalf("the cut start: %v", err)
	}
	waittest.For(t, "the host up", func() bool {
		st, err := r.api.Session(ctx, "s1")
		return err == nil && st.Hello
	})
	st, err := r.api.EnsureSession(ctx, spec)
	if err != nil || st.Started {
		t.Fatalf("the next call: started %v, %v; want the running host", st.Started, err)
	}
	want := map[string]string{"trick77/toolkit": "flow/new", "trick77/ship": "flow/demo"}
	if got := loggedBranches(t, r, "s1"); !maps.Equal(got, want) {
		t.Errorf("logged worktrees %v, want %v", got, want)
	}
}

// The agent's working directory is kept in the spec: a session made with one repository works in its worktree, one made
// with several in the session directory.
func TestEnsureSession_agentCwd(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	ctx := context.Background()
	spec := func(id, name string, repos ...string) flowdproto.SessionSpec {
		sp := flowdproto.SessionSpec{ProjectDir: testPD, ID: id, Name: name, Provider: event.ProviderClaude, Model: "m", Mode: "auto",
			Replay: true}
		for _, repo := range repos {
			sp.Worktrees = append(sp.Worktrees, flowdproto.WorktreeSpec{Repo: repo, Branch: "flow/" + name,
				BaseRef: "origin/master"})
		}
		return sp
	}
	sv := New(Options{Root: r.root})
	cwd := func(id string) string {
		t.Helper()
		sp, err := sv.readSpec(id)
		if err != nil {
			t.Fatal(err)
		}
		return sp.Cwd
	}
	started := func(id string) string {
		t.Helper()
		evs, err := eventlog.NewReader(filepath.Join(r.root, layout.EventLog(id))).Read(0, 0)
		if err != nil || len(evs) == 0 {
			t.Fatalf("log of %s: %v", id, err)
		}
		var s event.SessionStarted
		_ = json.Unmarshal(evs[0].Data, &s)
		return s.Cwd
	}

	if _, err := r.api.EnsureSession(ctx, spec("s1", "one", "trick77/toolkit")); err != nil {
		t.Fatal(err)
	}
	wt := layout.Worktree(testPD, "one", "toolkit")
	if got := cwd("s1"); got != wt || started("s1") != wt {
		t.Errorf("one repository: spec cwd %q, session.started cwd %q, want %q", got, started("s1"), wt)
	}

	if _, err := r.api.EnsureSession(ctx, spec("s2", "two", "trick77/toolkit", "trick77/ship")); err != nil {
		t.Fatal(err)
	}
	if got := cwd("s2"); got != layout.SessionDir(testPD, "two") || started("s2") != got {
		t.Errorf("two repositories: cwd %q, session.started cwd %q", got, started("s2"))
	}
}

// The larger of ?after and Last-Event-ID wins: a client reconnecting by itself keeps its old ?after.
func TestPosition(t *testing.T) {
	t.Parallel()
	r := httptest.NewRequest("GET", "/?after=3", nil)
	r.Header.Set("Last-Event-ID", "12")
	if n, err := position(r); err != nil || n != 12 {
		t.Errorf("position = %d, %v, want 12", n, err)
	}
	r.Header.Set("Last-Event-ID", "x")
	if _, err := position(r); err == nil {
		t.Error("a bad Last-Event-ID accepted")
	}
}

// checkoutWithWork clones toolkit as the main checkout and adds a local branch with an unpushed commit: what a
// session's work looks like.
func checkoutWithWork(t *testing.T, r *rig) string {
	t.Helper()
	dir := filepath.Join(r.root, layout.Checkout(testPD, "toolkit"))
	gitRun(t, "", "clone", "--quiet", r.base+"trick77/toolkit.git", dir)
	gitRun(t, dir, "checkout", "--quiet", "-b", "flow/work")
	_ = os.WriteFile(filepath.Join(dir, "work.txt"), []byte("unpushed"), 0o644)
	gitRun(t, dir, "add", ".")
	gitRun(t, dir, "commit", "--quiet", "-m", "unpushed work")
	return dir
}

func survives(t *testing.T, dir string) {
	t.Helper()
	if _, err := os.Stat(filepath.Join(dir, "work.txt")); err != nil {
		t.Fatalf("the checkout's unpushed work is gone: %v", err)
	}
	out, err := exec.Command("git", "-C", dir, "branch", "--list", "flow/work").Output()
	if err != nil || !strings.Contains(string(out), "flow/work") {
		t.Fatalf("local branch gone: %q %v", out, err)
	}
}

func TestEnsureRepo_neverDeletesWork(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	spec := flowdproto.RepoSpec{ProjectDir: testPD, Repo: "trick77/toolkit", DefaultBranch: "master"}
	sv := func(run Runner) *Supervisor {
		return New(Options{Root: r.root, Run: run, Units: r.units, CloneBase: "file://" + r.base,
			Log: slog.New(slog.DiscardHandler)})
	}
	dir := checkoutWithWork(t, r)

	t.Run("cancelled context", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		if _, err := sv(ExecRunner{}).EnsureRepo(ctx, spec); err == nil {
			t.Error("a cancelled EnsureRepo reported success")
		}
		survives(t, dir)
	})
	t.Run("broken HEAD with local branches", func(t *testing.T) {
		gitRun(t, dir, "symbolic-ref", "HEAD", "refs/heads/missing") // HEAD names no commit
		_, err := sv(ExecRunner{}).EnsureRepo(context.Background(), spec)
		if !errors.Is(err, errRepoBroken) {
			t.Errorf("a broken checkout holding refs: %v, want errRepoBroken", err)
		}
		survives(t, dir)
		gitRun(t, dir, "checkout", "--quiet", "flow/work")
	})
	if _, err := sv(ExecRunner{}).EnsureRepo(context.Background(), spec); err != nil {
		t.Errorf("healthy checkout: %v", err)
	}
	survives(t, dir)
}

func TestRun_servesUntilStopped(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	cfg := filepath.Join(dir, "flowd.json")
	_ = os.WriteFile(cfg, []byte(`{"token":"tok","sandbox":"sb","listen":"127.0.0.1:0"}`), 0o600)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	logged := &lockedBuffer{}
	go func() {
		done <- run(ctx, slog.New(slog.NewTextHandler(logged, nil)), "1.2.3", cfg, &Options{Root: dir,
			Units: newUnits(), Run: ExecRunner{}})
	}()
	waittest.For(t, "flowd started", func() bool { return strings.Contains(logged.String(), "msg=started") })
	cancel()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(logged.String()), "\n")
	if last := lines[len(lines)-1]; !strings.Contains(last, "msg=stopped") {
		t.Errorf("last line %q, want stopped", last)
	}
}

// heldClone holds git clone until released; everything else runs.
type heldClone struct {
	ExecRunner
	in, release chan struct{}
}

func (h *heldClone) Run(ctx context.Context, c Cmd) ([]byte, error) {
	if c.Name == "git" && len(c.Args) > 0 && c.Args[0] == "clone" {
		close(h.in)
		<-h.release
		return nil, errors.New("released")
	}
	return h.ExecRunner.Run(ctx, c)
}

// A stop waits for a request under way, but ends an open stream at once: the stream must not hold the stop up.
func TestRun_stopWaitsForRequests(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	cfg := filepath.Join(dir, "flowd.json")
	_ = os.WriteFile(cfg, []byte(`{"token":"tok","listen":"127.0.0.1:0"}`), 0o600)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	logged := &lockedBuffer{}
	git := &heldClone{in: make(chan struct{}), release: make(chan struct{})}
	done := make(chan error, 1)
	go func() {
		done <- run(ctx, slog.New(slog.NewTextHandler(logged, nil)), "1.2.3", cfg, &Options{Root: dir,
			Units: newUnits(), Run: git})
	}()
	waittest.For(t, "flowd started", func() bool { return strings.Contains(logged.String(), "msg=started") })
	_, addr, _ := strings.Cut(logged.String(), "msg=started addr=")
	addr, _, _ = strings.Cut(addr, "\n")
	call := func(method, path, body string) (*http.Response, error) {
		req, err := http.NewRequestWithContext(waittest.Context(t), method, "http://"+addr+path, strings.NewReader(body))
		if err != nil {
			return nil, err
		}
		req.Header.Set("Authorization", "Bearer tok")
		return http.DefaultClient.Do(req)
	}
	stream, err := call(http.MethodGet, "/v1/control", "")
	if err != nil || stream.StatusCode != http.StatusOK {
		t.Fatalf("control stream: %v, %v", stream, err)
	}
	defer func() { _ = stream.Body.Close() }()
	answered := make(chan error, 1)
	go func() {
		resp, err := call(http.MethodPost, "/v1/repos", `{"repo":"a/b","projectDir":"`+testPD+`"}`)
		if err == nil {
			_ = resp.Body.Close()
		}
		answered <- err
	}()
	waittest.Done(t, "the request under way", git.in)

	cancel()
	ended := make(chan error, 1)
	go func() {
		_, err := io.Copy(io.Discard, stream.Body)
		ended <- err
	}()
	select {
	case err := <-done:
		t.Errorf("flowd ended (%v) with a request under way", err)
	case err := <-ended:
		if err != nil {
			t.Errorf("the open stream: %v, want its end", err)
		}
	}
	close(git.release)
	if err := waittest.Recv(t, "the request answered", answered); err != nil {
		t.Errorf("the request under way: %v", err)
	}
	if t.Failed() {
		return
	}
	if err := waittest.Recv(t, "flowd ended", done); err != nil {
		t.Error(err)
	}
}

// fakeRun records commands and answers with canned output.
type fakeRun struct {
	cmds []Cmd
	out  string
	err  error
}

func (f *fakeRun) Run(_ context.Context, c Cmd) ([]byte, error) {
	f.cmds = append(f.cmds, c)
	return []byte(f.out), f.err
}

func TestSystemd(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := &fakeRun{}
	s := Systemd{Run: f}
	if err := s.Start(ctx, "flow-session-s1.service", []string{"/opt/flow/releases/1/flowd", "host"}, []string{"MemoryMax=1"}); err != nil {
		t.Fatal(err)
	}
	got := strings.Join(f.cmds[0].Args, " ")
	for _, want := range []string{"--unit=flow-session-s1.service", "--uid=65532", "--collect", "MemorySwapMax=0",
		"-p OOMPolicy=continue", "-p MemoryMax=1", "-- /opt/flow/releases/1/flowd host"} {
		if !strings.Contains(got, want) {
			t.Errorf("systemd-run %s lacks %q", got, want)
		}
	}
	for out, want := range map[string]flowdproto.UnitState{
		"ActiveState=active\nLoadState=loaded\n":      flowdproto.UnitActive,
		"ActiveState=inactive\nLoadState=not-found\n": flowdproto.UnitMissing,
	} {
		f.out = out
		if st, err := s.State(ctx, "u"); err != nil || st != want {
			t.Errorf("%q → %s, %v", out, st, err)
		}
	}
	f.out = "flow-session-a.service loaded active running x\nflow-session-b.service loaded failed failed y\n"
	if units, err := s.List(ctx, "flow-session-*"); err != nil || len(units) != 2 || units[1] != "flow-session-b.service" {
		t.Errorf("List = %v, %v", units, err)
	}
}

// Hello reports the agent CLIs' versions from the image's inventory, nothing without one.
func TestHello_harnesses(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	ctx := context.Background()
	if h, err := r.api.Hello(ctx); err != nil || h.Harnesses != nil {
		t.Fatalf("Hello without an inventory = %v, %v", h.Harnesses, err)
	}
	inv := filepath.Join(r.root, layout.Inventory)
	if err := os.MkdirAll(filepath.Dir(inv), 0o755); err != nil {
		t.Fatal(err)
	}
	rows := "tool\tpinned\treported\ngo\t1.27.4\t1.27.4\nclaude\t2.1.336\t2.1.336\n" +
		"opencode\t2.4.4\t2.4.4\ndebian\t13\t13.2\n"
	if err := os.WriteFile(inv, []byte(rows), 0o644); err != nil {
		t.Fatal(err)
	}
	h, err := r.api.Hello(ctx)
	if want := map[string]string{"claude": "2.1.336", "opencode": "2.4.4"}; err != nil ||
		!maps.Equal(h.Harnesses, want) {
		t.Errorf("Hello harnesses = %v, %v, want %v", h.Harnesses, err, want)
	}
}
