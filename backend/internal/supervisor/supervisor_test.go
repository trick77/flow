package supervisor

import (
	"bytes"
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
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/trick77/ship/kit/waittest"

	"github.com/trick77/flow/internal/event"
	"github.com/trick77/flow/internal/eventlog"
	"github.com/trick77/flow/internal/flowdclient"
	"github.com/trick77/flow/internal/flowdproto"
	"github.com/trick77/flow/internal/host"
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
		HostArgs: []string{"--pace", "0"}, CloneBase: "file://" + r.base, Log: log})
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
	if err != nil || st.Path != layout.Checkout(testPD, "toolkit") || len(st.HeadSHA) != 40 {
		t.Fatalf("EnsureRepo = %+v, %v", st, err)
	}
	if _, err := r.api.EnsureRepo(ctx, flowdproto.RepoSpec{ProjectDir: testPD, Repo: "trick77/toolkit"}); err != nil {
		t.Fatalf("fetch of an existing checkout: %v", err)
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
	if _, err := r.api.Command(ctx, command(t, "bad", event.CmdPermissionReply, event.PermissionReply{RequestID: "x",
		Decision: "allow_once"})); !errors.Is(err, flowdproto.ErrNotPending) {
		t.Errorf("reply to an unknown request: %v", err)
	}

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
	if _, err := r.api.Command(ctx, command(t, "m2", event.CmdTurnInterrupt, event.TurnInterrupt{})); !errors.Is(err, flowdproto.ErrUnavailable) {
		t.Errorf("command to a stopped host: %v", err)
	}
	// The restarted flowd holds no set: it starts no host (one would run without its credential) until Flow
	// pushes again, which Flow does on the busy answer.
	if h, _ := r.api.Hello(ctx); h.EnvRevision != 0 {
		t.Errorf("env revision after restart %d", h.EnvRevision)
	}
	if _, err := r.api.EnsureSession(ctx, spec); !errors.Is(err, flowdproto.ErrUnavailable) ||
		len(r.units.started) != 1 {
		t.Fatalf("host start without a set: %v (starts %v)", err, r.units.started)
	}
	if err := r.api.PutEnv(ctx, flowdproto.Env{Revision: 3}); err != nil {
		t.Error(err)
	}
	if h, _ := r.api.Hello(ctx); h.EnvRevision != 3 {
		t.Errorf("env revision %d", h.EnvRevision)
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
			_, err := r.api.EnsureSession(ctx, flowdproto.SessionSpec{ProjectDir: testPD, ID: "A/B"})
			return err
		}(),
		"repo without a project dir": func() error {
			_, err := r.api.EnsureRepo(ctx, flowdproto.RepoSpec{Repo: "trick77/toolkit"})
			return err
		}(),
		"repo in a dotted project dir": func() error {
			_, err := r.api.EnsureRepo(ctx, flowdproto.RepoSpec{ProjectDir: "..", Repo: "trick77/toolkit"})
			return err
		}(),
		"session without a project dir": func() error {
			_, err := r.api.EnsureSession(ctx, flowdproto.SessionSpec{ID: "s1", Name: "demo"})
			return err
		}(),
		"unknown": func() error { _, err := r.api.Session(ctx, "nope"); return err }(),
		"stop":    r.api.StopSession(ctx, "nope", false),
		"missing repo": func() error {
			_, err := r.api.EnsureRepo(ctx, flowdproto.RepoSpec{ProjectDir: testPD, Repo: "trick77/missing"})
			return err
		}(),
	} {
		if err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	for e, err := range r.api.Events(ctx, "nope", 0) {
		if !errors.Is(err, flowdproto.ErrNotFound) {
			t.Errorf("events of an unknown session: %v %v", e, err)
		}
	}
	bad := flowdclient.NewDialer().Dial(flowdproto.Endpoint{Address: strings.TrimPrefix(r.srv.URL, "http://"), Token: "x"})
	if _, err := bad.Hello(ctx); !errors.Is(err, flowdproto.ErrUnauthorized) {
		t.Errorf("wrong token: %v", err)
	}
	for _, h := range []string{"0", "x"} {
		req, _ := http.NewRequest(http.MethodGet, r.srv.URL+"/v1/hello", nil)
		req.Header.Set("Authorization", "Bearer tok")
		req.Header.Set(flowdproto.HeaderProtocol, h)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusBadRequest {
			t.Errorf("protocol %s: %d", h, resp.StatusCode)
		}
	}
	for _, path := range []string{"/v1/sessions/s1/events?after=-1", "/v1/sessions/s1/events?after=x"} {
		_ = os.MkdirAll(filepath.Join(r.root, layout.Logs, "s1"), 0o755)
		_ = os.WriteFile(filepath.Join(r.root, layout.SessionSpecFile("s1")), []byte(`{}`), 0o644)
		req, _ := http.NewRequest(http.MethodGet, r.srv.URL+path, nil)
		req.Header.Set("Authorization", "Bearer tok")
		resp, _ := http.DefaultClient.Do(req)
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusBadRequest {
			t.Errorf("%s: %d", path, resp.StatusCode)
		}
	}
	for _, body := range []struct{ path, method, body string }{
		{"/v1/sessions/s1", http.MethodPut, `{"id":"s2"}`},
		{"/v1/sessions/s1/commands", http.MethodPost, `{"session":"s2"}`},
		{"/v1/env", http.MethodPut, `nope`},
	} {
		req, _ := http.NewRequest(body.method, r.srv.URL+body.path, strings.NewReader(body.body))
		req.Header.Set("Authorization", "Bearer tok")
		resp, _ := http.DefaultClient.Do(req)
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusBadRequest {
			t.Errorf("%s %s: %d", body.method, body.path, resp.StatusCode)
		}
	}
}

// A host that accepts a command and never answers (stuck holding its lock) holds Command only as long as the
// request lives: its end closes the connection.
func TestCommand_stuckHostEndsWithTheRequest(t *testing.T) {
	t.Parallel()
	root, err := os.MkdirTemp("", "sv") // unix socket paths are short
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(root) })
	s := New(Options{Root: root})
	sock := s.p(layout.HostSocket("s1"))
	_ = os.MkdirAll(filepath.Dir(sock), 0o700)
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	closed := make(chan struct{})
	go func() {
		c, err := ln.Accept()
		if err != nil {
			return
		}
		_, _ = io.Copy(io.Discard, c) // reads the command, answers nothing, until the peer closes
		close(closed)
	}()
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	done := make(chan error, 1)
	go func() {
		_, err := s.Command(ctx, command(t, "c1", event.CmdTurnInterrupt, event.TurnInterrupt{}))
		done <- err
	}()
	select {
	case err := <-done:
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("command to a stuck host: %v", err)
		}
	case <-time.After(waittest.HangGuard):
		t.Fatal("Command outlived its request")
	}
	select {
	case <-closed:
	case <-time.After(waittest.HangGuard):
		t.Error("the connection to the stuck host stayed open")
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
		{Session: flowdproto.SessionSpec{ProjectDir: testPD, ID: "s1", Name: "demo"}, Dir: layout.SessionDir(testPD, "demo"),
			Cwd: layout.SessionDir(testPD, "other") + "/x"},
		{Session: flowdproto.SessionSpec{ProjectDir: testPD, ID: "s1", Name: "demo"}, Dir: layout.SessionDir(testPD, "demo"),
			Cwd: layout.SessionDir(testPD, "demo") + "/a/b"},
		{Session: flowdproto.SessionSpec{ProjectDir: testPD, ID: "s1", Name: "demo"}, Dir: layout.SessionDir(testPD, "demo"),
			Cwd: layout.SessionDir(testPD, "demo") + "/.."},
		// The project directory is the agent's to write too: an invalid one, or a Dir of another project.
		{Session: flowdproto.SessionSpec{ID: "s1", Name: "demo"}, Dir: layout.SessionDir("", "demo")},
		{Session: flowdproto.SessionSpec{ProjectDir: "..", ID: "s1", Name: "demo"}, Dir: layout.SessionDir("..", "demo")},
		{Session: flowdproto.SessionSpec{ProjectDir: "a.b", ID: "s1", Name: "demo"}, Dir: layout.SessionDir("a.b", "demo")},
		{Session: flowdproto.SessionSpec{ProjectDir: "a/b", ID: "s1", Name: "demo"}, Dir: layout.SessionDir("a/b", "demo")},
		{Session: flowdproto.SessionSpec{ProjectDir: testPD, ID: "s1", Name: "demo"}, Dir: layout.SessionDir("other-abc123", "demo")},
		{Session: flowdproto.SessionSpec{ProjectDir: "other-abc123", ID: "s1", Name: "demo"}, Dir: layout.SessionDir(testPD, "demo")},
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

// An interrupted clone leaves .git without a HEAD; the next EnsureRepo must clone again, not fetch forever.
func TestEnsureRepo_recoversFromAnInterruptedClone(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	broken := filepath.Join(r.root, layout.Checkout(testPD, "toolkit"))
	_ = os.MkdirAll(broken, 0o755)
	gitRun(t, broken, "init", "--quiet")
	st, err := r.api.EnsureRepo(context.Background(), flowdproto.RepoSpec{ProjectDir: testPD, Repo: "trick77/toolkit", DefaultBranch: "master"})
	if err != nil || len(st.HeadSHA) != 40 {
		t.Fatalf("EnsureRepo over a broken checkout = %+v, %v", st, err)
	}
	if entries, _ := os.ReadDir(filepath.Dir(broken)); len(entries) != 1 {
		t.Errorf("work holds %d entries, want only the checkout (no temporary clone left)", len(entries))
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

// The agent's working directory is chosen once and kept in the spec: a session made with one repository works in
// its worktree (also after a repository is added), one made with several in the session directory, and a session
// whose spec predates the choice keeps the session directory its provider session was recorded under.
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
	if err := r.api.StopSession(ctx, "s1", false); err != nil {
		t.Fatal(err)
	}
	if _, err := r.api.EnsureSession(ctx, spec("s1", "one", "trick77/toolkit", "trick77/ship")); err != nil {
		t.Fatal(err)
	}
	if got := cwd("s1"); got != wt {
		t.Errorf("after a repository was added and a restart: cwd %q, want %q", got, wt)
	}

	if _, err := r.api.EnsureSession(ctx, spec("s2", "two", "trick77/toolkit", "trick77/ship")); err != nil {
		t.Fatal(err)
	}
	if got := cwd("s2"); got != layout.SessionDir(testPD, "two") || started("s2") != got {
		t.Errorf("two repositories: cwd %q, session.started cwd %q", got, started("s2"))
	}

	// A spec without cwd over an existing log (lost, or rewritten by an older flowd): the log's session.started
	// decides, the worktree here.
	if err := r.api.StopSession(ctx, "s1", false); err != nil {
		t.Fatal(err)
	}
	dropCwd := func(id string) {
		t.Helper()
		sp, err := sv.readSpec(id)
		if err != nil {
			t.Fatal(err)
		}
		sp.Cwd = ""
		if err := sv.writeSpec(sp); err != nil {
			t.Fatal(err)
		}
	}
	dropCwd("s1")
	if _, err := r.api.EnsureSession(ctx, spec("s1", "one", "trick77/toolkit")); err != nil {
		t.Fatal(err)
	}
	if got := cwd("s1"); got != wt {
		t.Errorf("spec without cwd over a log that started in the worktree: cwd %q, want %q", got, wt)
	}

	// A session from before: its log started in the session directory, and its spec has no cwd.
	sp3 := spec("s3", "old", "trick77/toolkit")
	if _, err := r.api.EnsureSession(ctx, sp3); err != nil {
		t.Fatal(err)
	}
	if err := r.api.StopSession(ctx, "s3", false); err != nil {
		t.Fatal(err)
	}
	logPath := filepath.Join(r.root, layout.EventLog("s3"))
	_ = os.Remove(logPath)
	w, _, err := eventlog.Open(logPath)
	if err != nil {
		t.Fatal(err)
	}
	e, _ := event.New("s3", event.KindSessionStarted, time.Now(), event.SessionStarted{Provider: event.ProviderClaude,
		Model: "m", Mode: "auto", Cwd: layout.SessionDir(testPD, "old")})
	if _, err := w.Append(e); err != nil {
		t.Fatal(err)
	}
	_ = w.Close()
	dropCwd("s3")
	if _, err := r.api.EnsureSession(ctx, sp3); err != nil {
		t.Fatal(err)
	}
	if got := cwd("s3"); got != layout.SessionDir(testPD, "old") {
		t.Errorf("existing session: cwd %q, want its session directory", got)
	}
}

// The owner's preferences are kept from a session's first start: a restart with other ones (the owner changed them
// meanwhile) keeps the first, and a session whose log exists without kept ones (from before) gets the defaults
// (attribution off, no language, no instructions), not the current ones.
func TestEnsureSession_keepsTheFirstPreferences(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	ctx := context.Background()
	sv := New(Options{Root: r.root})
	spec := func(id, name string, p flowdproto.Preferences) flowdproto.SessionSpec {
		return flowdproto.SessionSpec{ProjectDir: testPD, ID: id, Name: name, Provider: event.ProviderClaude, Model: "m", Mode: "auto",
			Replay: true, Preferences: p}
	}
	kept := func(id string) *flowdproto.Preferences {
		t.Helper()
		sp, err := sv.readSpec(id)
		if err != nil {
			t.Fatal(err)
		}
		return sp.Preferences
	}
	first := flowdproto.Preferences{Attribution: true, Language: flowdproto.LanguageSwissGerman,
		Instructions: "Commit in small steps."}
	if _, err := r.api.EnsureSession(ctx, spec("s1", "one", first)); err != nil {
		t.Fatal(err)
	}
	if got := kept("s1"); got == nil || *got != first {
		t.Fatalf("first start kept %+v, want %+v", got, first)
	}
	if err := r.api.StopSession(ctx, "s1", false); err != nil {
		t.Fatal(err)
	}
	if _, err := r.api.EnsureSession(ctx, spec("s1", "one", flowdproto.Preferences{Language: "en",
		Instructions: "changed"})); err != nil {
		t.Fatal(err)
	}
	if got := kept("s1"); got == nil || *got != first {
		t.Errorf("after a restart with changed preferences: %+v, want the first %+v", got, first)
	}

	// A session from before: a log, a spec without preferences.
	if err := r.api.StopSession(ctx, "s1", false); err != nil {
		t.Fatal(err)
	}
	sp, err := sv.readSpec("s1")
	if err != nil {
		t.Fatal(err)
	}
	sp.Preferences = nil
	if err := sv.writeSpec(sp); err != nil {
		t.Fatal(err)
	}
	if _, err := r.api.EnsureSession(ctx, spec("s1", "one", first)); err != nil {
		t.Fatal(err)
	}
	if got := kept("s1"); got == nil || *got != (flowdproto.Preferences{}) {
		t.Errorf("session from before: %+v, want the defaults", got)
	}
}

// Role and agents come with every start and are stored as sent: a restart with other ones has those, nothing is
// kept from the first start.
func TestEnsureSession_storesTheSentRoleAndAgents(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	ctx := context.Background()
	sv := New(Options{Root: r.root})
	spec := func(agents []flowdproto.AgentSpec) flowdproto.SessionSpec {
		return flowdproto.SessionSpec{ProjectDir: testPD, ID: "s1", Name: "one", Provider: event.ProviderClaude, Model: "m", Mode: "auto",
			Replay: true, Role: "orchestrator", Agents: agents}
	}
	if _, err := r.api.EnsureSession(ctx, spec([]flowdproto.AgentSpec{{Name: "Explore", Model: "a"}})); err != nil {
		t.Fatal(err)
	}
	if err := r.api.StopSession(ctx, "s1", false); err != nil {
		t.Fatal(err)
	}
	second := []flowdproto.AgentSpec{{Name: "Explore", Model: "b", Effort: event.EffortMedium},
		{Name: "implementer", Model: "c", Effort: event.EffortHigh}}
	if _, err := r.api.EnsureSession(ctx, spec(second)); err != nil {
		t.Fatal(err)
	}
	sp, err := sv.readSpec("s1")
	if err != nil {
		t.Fatal(err)
	}
	if sp.Session.Role != "orchestrator" || !slices.Equal(sp.Session.Agents, second) {
		t.Errorf("stored role %q, agents %+v; want orchestrator, %+v", sp.Session.Role, sp.Session.Agents, second)
	}
}

// A spec that exists but cannot be used is set aside, with a warning naming the session, and the session starts
// with a new one (the defaults over its log); no spec yet, or a spec from before the preferences were kept, is no
// such case: no warning, nothing set aside.
func TestEnsureSession_unreadableSpec(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	logs := &lockedBuffer{}
	r.log = slog.New(slog.NewTextHandler(logs, nil))
	r.flowd()
	if err := r.api.PutEnv(context.Background(), flowdproto.Env{Revision: 1}); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	sv := New(Options{Root: r.root})
	first := flowdproto.Preferences{Attribution: true, Instructions: "Commit in small steps."}
	spec := flowdproto.SessionSpec{ProjectDir: testPD, ID: "s1", Name: "one", Provider: event.ProviderClaude, Model: "m", Mode: "auto",
		Replay: true, Preferences: first}
	const warning = "session spec unreadable"
	asides := func() []string {
		t.Helper()
		m, err := filepath.Glob(sv.p(layout.SessionSpecFile("s1")) + ".unreadable-*")
		if err != nil {
			t.Fatal(err)
		}
		return m
	}
	restart := func() {
		t.Helper()
		if err := r.api.StopSession(ctx, "s1", false); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := r.api.EnsureSession(ctx, spec); err != nil {
		t.Fatal(err)
	}
	restart()

	// Not JSON (the agent's directory: anything can be there).
	const garbage = "{not json"
	if err := os.WriteFile(sv.p(layout.SessionSpecFile("s1")), []byte(garbage), 0o600); err != nil {
		t.Fatal(err)
	}
	spec.Preferences = flowdproto.Preferences{Language: "en"}
	if _, err := r.api.EnsureSession(ctx, spec); err != nil {
		t.Fatalf("start over an unreadable spec: %v", err)
	}
	got := asides()
	if len(got) != 1 {
		t.Fatalf("set aside: %v, want one file", got)
	}
	if b, err := os.ReadFile(got[0]); err != nil || string(b) != garbage {
		t.Errorf("the file set aside holds %q, %v; want the old content", b, err)
	}
	if sp, err := sv.readSpec("s1"); err != nil || sp.Preferences == nil || *sp.Preferences != (flowdproto.Preferences{}) {
		t.Errorf("new spec %+v, %v; want the defaults (a log exists)", sp.Preferences, err)
	}
	out := logs.String()
	if strings.Count(out, warning) != 1 || !strings.Contains(out, "session=s1") || strings.Contains(out, garbage) ||
		!strings.Contains(out, "not JSON") || strings.Contains(out, "invalid character") {
		t.Errorf("log:\n%s\nwant one warning naming s1 and the class, without the content", out)
	}

	// No spec stored, and a spec from before the preferences: no warning, nothing set aside.
	restart()
	if err := os.Remove(sv.p(layout.SessionSpecFile("s1"))); err != nil {
		t.Fatal(err)
	}
	if _, err := r.api.EnsureSession(ctx, spec); err != nil {
		t.Fatal(err)
	}
	restart()
	sp, err := sv.readSpec("s1")
	if err != nil {
		t.Fatal(err)
	}
	sp.Preferences = nil
	if err := sv.writeSpec(sp); err != nil {
		t.Fatal(err)
	}
	if _, err := r.api.EnsureSession(ctx, spec); err != nil {
		t.Fatal(err)
	}
	if n := strings.Count(logs.String(), warning); n != 1 || len(asides()) != 1 {
		t.Errorf("missing or old spec: %d warnings, %d set aside; want the one from before", n, len(asides()))
	}

	// JSON, but not flowd's: the warning names the class, never a field the agent wrote.
	restart()
	tampered, _ := json.Marshal(host.Spec{Session: flowdproto.SessionSpec{ProjectDir: testPD, ID: "s1", Name: "one"},
		Dir: "/etc/leak-marker", Cwd: "/leak-marker"})
	if err := os.WriteFile(sv.p(layout.SessionSpecFile("s1")), tampered, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := r.api.EnsureSession(ctx, spec); err != nil {
		t.Fatalf("start over a tampered spec: %v", err)
	}
	if out := logs.String(); strings.Count(out, warning) != 2 || len(asides()) != 2 ||
		!strings.Contains(out, "not this session's spec") || strings.Contains(out, "leak-marker") {
		t.Errorf("log:\n%s\nwant a second warning with the class, without the content", out)
	}

	// Planted where the spec goes, each in place of a valid spec (following it would be accepted): a link (to a file
	// root would read), a FIFO (a read would block the start), a hard link, a file past the cap. Not followed, not
	// waited on: set aside as writeSpec would replace them.
	specFile := sv.p(layout.SessionSpecFile("s1"))
	valid, err := os.ReadFile(specFile)
	if err != nil {
		t.Fatal(err)
	}
	victim := filepath.Join(r.root, "victim.json")
	if err := os.WriteFile(victim, valid, 0o600); err != nil {
		t.Fatal(err)
	}
	for name, plant := range map[string]func() error{
		"link":      func() error { return os.Symlink(victim, specFile) },
		"FIFO":      func() error { return syscall.Mkfifo(specFile, 0o600) },
		"hard link": func() error { return os.Link(victim, specFile) },
		"too large": func() error {
			return os.WriteFile(specFile, append(valid, bytes.Repeat([]byte(" "), 1<<20)...), 0o600)
		},
	} {
		restart()
		before := len(asides())
		if err := os.Remove(specFile); err != nil {
			t.Fatal(err)
		}
		if err := plant(); err != nil {
			t.Fatal(err)
		}
		if _, err := r.api.EnsureSession(ctx, spec); err != nil {
			t.Errorf("%s: start: %v", name, err)
		}
		if len(asides()) != before+1 {
			t.Errorf("%s: not set aside", name)
		}
		if fi, err := os.Lstat(specFile); err != nil || !fi.Mode().IsRegular() {
			t.Errorf("%s: new spec %v, %v", name, fi.Mode(), err)
		}
	}
	if b, err := os.ReadFile(victim); err != nil || !bytes.Equal(b, valid) {
		t.Errorf("the link's target changed: %v", err)
	}

	// A read that fails (EACCES here; EIO, EMFILE alike) may pass: the start fails, the spec stays where it is.
	if os.Geteuid() == 0 {
		return // root reads a mode 000 file
	}
	restart()
	warnings, before := strings.Count(logs.String(), warning), len(asides())
	if err := os.Chmod(specFile, 0); err != nil {
		t.Fatal(err)
	}
	if _, err := r.api.EnsureSession(ctx, spec); err == nil {
		t.Error("start over a spec that could not be read succeeded")
	}
	if n := strings.Count(logs.String(), warning); n != warnings || len(asides()) != before {
		t.Errorf("failed read: %d warnings, %d set aside; want the spec left in place", n, len(asides()))
	}
	if err := os.Chmod(specFile, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := r.api.EnsureSession(ctx, spec); err != nil {
		t.Errorf("retry once the spec reads: %v", err)
	}
}

// lingerUnits keeps an ending unit loaded (deactivating) until it is stopped, and refuses to start a loaded name,
// as systemd-run does.
type lingerUnits struct {
	*procUnits
	mu     sync.Mutex
	loaded map[string]flowdproto.UnitState
}

func (u *lingerUnits) State(ctx context.Context, unit string) (flowdproto.UnitState, error) {
	st, err := u.procUnits.State(ctx, unit)
	u.mu.Lock()
	defer u.mu.Unlock()
	if ls, ok := u.loaded[unit]; ok && st == flowdproto.UnitMissing {
		return ls, nil
	}
	return st, err
}

func (u *lingerUnits) Start(ctx context.Context, unit string, argv, props []string) error {
	u.mu.Lock()
	_, ok := u.loaded[unit]
	u.mu.Unlock()
	if ok {
		return errors.New("Failed to start transient service unit: Unit " + unit + " was already loaded or has a fragment file.")
	}
	return u.procUnits.Start(ctx, unit, argv, props)
}

func (u *lingerUnits) Stop(ctx context.Context, unit string) error {
	u.mu.Lock()
	delete(u.loaded, unit)
	u.mu.Unlock()
	return u.procUnits.Stop(ctx, unit)
}

// A host whose unit is still loaded while it ends (deactivating: State reads inactive) is stopped before the next
// start: systemd-run refuses a loaded name. (A failed one is collected at once under --collect.)
func TestEnsureSession_clearsADeactivatingUnit(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	u := &lingerUnits{procUnits: r.units, loaded: map[string]flowdproto.UnitState{}}
	r.over = u
	r.flowd()
	ctx := context.Background()
	if err := r.api.PutEnv(ctx, flowdproto.Env{Revision: 1}); err != nil {
		t.Fatal(err)
	}
	spec := flowdproto.SessionSpec{ProjectDir: testPD, ID: "s1", Name: "demo", Provider: event.ProviderClaude, Model: "m", Mode: "auto",
		Replay: true, Worktrees: []flowdproto.WorktreeSpec{}}
	unit := layout.HostUnit("s1")
	if _, err := r.api.EnsureSession(ctx, spec); err != nil {
		t.Fatal(err)
	}
	_ = r.units.Stop(ctx, unit) // the host is ending
	u.mu.Lock()
	u.loaded[unit] = flowdproto.UnitInactive
	u.mu.Unlock()
	st, err := r.api.EnsureSession(ctx, spec)
	if err != nil || st.Unit != flowdproto.UnitActive {
		t.Fatalf("start over a deactivating unit: %+v, %v", st, err)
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

// flakyGit fails every git call whose arguments contain fail, as an OOM-killed or interrupted git does.
type flakyGit struct {
	fail string
}

func (f flakyGit) Run(ctx context.Context, c Cmd) ([]byte, error) {
	if strings.Contains(strings.Join(c.Args, " "), f.fail) {
		return nil, errors.New("signal: killed")
	}
	return ExecRunner{}.Run(ctx, c)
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
	t.Run("transient rev-parse failure", func(t *testing.T) {
		if _, err := sv(flakyGit{fail: "rev-parse"}).EnsureRepo(context.Background(), spec); err == nil {
			t.Error("a failing check reported success")
		}
		survives(t, dir)
	})
	t.Run("transient ref listing failure", func(t *testing.T) {
		gitRun(t, dir, "symbolic-ref", "HEAD", "refs/heads/missing") // HEAD names no commit
		_, err := sv(flakyGit{fail: "for-each-ref"}).EnsureRepo(context.Background(), spec)
		if err == nil {
			t.Error("success although the refs could not be listed")
		}
		survives(t, dir)
	})
	t.Run("broken HEAD with local branches", func(t *testing.T) {
		_, err := sv(ExecRunner{}).EnsureRepo(context.Background(), spec)
		if !errors.Is(err, errRepoBroken) {
			t.Errorf("a broken checkout holding refs: %v, want errRepoBroken", err)
		}
		survives(t, dir)
		gitRun(t, dir, "checkout", "--quiet", "flow/work")
	})
	t.Run("a directory that is not a repository", func(t *testing.T) {
		other := filepath.Join(r.root, layout.Checkout(testPD, "ship"))
		_ = os.MkdirAll(other, 0o755)
		_ = os.WriteFile(filepath.Join(other, "keep.txt"), []byte("x"), 0o644)
		if _, err := sv(ExecRunner{}).EnsureRepo(context.Background(), flowdproto.RepoSpec{ProjectDir: testPD, Repo: "trick77/ship"}); !errors.Is(err, errRepoBroken) {
			t.Errorf("non-empty directory without .git: %v", err)
		}
		// Over the wire it is the same error.
		if _, err := r.api.EnsureRepo(context.Background(), flowdproto.RepoSpec{ProjectDir: testPD, Repo: "trick77/ship"}); !errors.Is(err, flowdproto.ErrRepoBroken) {
			t.Errorf("over HTTP: %v", err)
		}
		if _, err := os.Stat(filepath.Join(other, "keep.txt")); err != nil {
			t.Error("unknown files deleted")
		}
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
	waittest.For(t, "flowd listening", func() bool { return strings.Contains(logged.String(), "flowd listening") })
	cancel()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	for _, body := range []string{`nope`, `{}`} {
		_ = os.WriteFile(cfg, []byte(body), 0o600)
		if err := run(context.Background(), slog.New(slog.DiscardHandler), "1", cfg, &Options{}); err == nil {
			t.Errorf("config %s accepted", body)
		}
	}
	if err := Run(context.Background(), slog.New(slog.DiscardHandler), "1"); err == nil {
		t.Error("Run without /etc/flow/flowd.json succeeded")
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
		"ActiveState=activating\nLoadState=loaded\n":  flowdproto.UnitActivating,
		"ActiveState=failed\nLoadState=loaded\n":      flowdproto.UnitFailed,
		"ActiveState=inactive\nLoadState=loaded\n":    flowdproto.UnitInactive,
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
	if err := s.Stop(ctx, "u"); err != nil {
		t.Error(err)
	}
	f.err = errors.New("boom")
	if _, err := s.State(ctx, "u"); err == nil {
		t.Error("State hid an error")
	}
	if _, err := s.List(ctx, "x"); err == nil {
		t.Error("List hid an error")
	}
	if _, err := (ExecRunner{}).Run(ctx, Cmd{Name: "false"}); err == nil {
		t.Error("ExecRunner hid an exit code")
	}
}

// The spec's resume reason reaches the host's session.resumed; the answer says whether this call started the host.
// A reason outside the contract is refused.
func TestEnsureSession_resumeReasonAndStarted(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	ctx := context.Background()
	sp := sessionSpec("s1", "s1")
	st, err := r.api.EnsureSession(ctx, sp)
	if err != nil || !st.Started {
		t.Fatalf("first start: started %v, %v", st.Started, err)
	}
	if st, err := r.api.EnsureSession(ctx, sp); err != nil || st.Started {
		t.Errorf("running host: started %v, %v", st.Started, err)
	}
	if err := r.api.StopSession(ctx, "s1", false); err != nil {
		t.Fatal(err)
	}
	sp.ResumeReason = event.ResumeReasonSandboxStart
	if st, err := r.api.EnsureSession(ctx, sp); err != nil || !st.Started {
		t.Fatalf("restart: started %v, %v", st.Started, err)
	}
	evs := collect(t, r.api, 0, kindIs(event.KindSessionResumed))
	var res event.SessionResumed
	_ = json.Unmarshal(evs[len(evs)-1].Data, &res)
	if res.Reason != event.ResumeReasonSandboxStart {
		t.Errorf("session.resumed reason %q", res.Reason)
	}
	sp.ID, sp.Name, sp.ResumeReason = "s2", "s2", "whenever"
	if _, err := r.api.EnsureSession(ctx, sp); !errors.Is(err, flowdproto.ErrInvalid) {
		t.Errorf("unknown reason: %v", err)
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
