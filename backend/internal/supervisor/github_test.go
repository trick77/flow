package supervisor

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/trick77/ship/kit/waittest"

	"github.com/trick77/flow/internal/event"
	"github.com/trick77/flow/internal/flowdclient"
	"github.com/trick77/flow/internal/flowdproto"
	"github.com/trick77/flow/internal/hostproto"
	"github.com/trick77/flow/internal/layout"
)

// helperSocketEnv makes the test binary act as "flowd git-credential" against that socket, so git itself can run
// the helper in TestGitCredential_throughGit.
const helperSocketEnv = "FLOW_TEST_HELPER_SOCKET"

func TestMain(m *testing.M) {
	if sock := os.Getenv(helperSocketEnv); sock != "" && len(os.Args) > 1 && os.Args[1] == "git-credential" {
		gitCredential(os.Args[2:], os.Stdin, os.Stdout, os.Stderr, sock, waittest.HangGuard)
		os.Exit(0)
	}
	dir, err := isolateGit()
	if err != nil {
		fmt.Fprintln(os.Stderr, "isolating git:", err)
		os.Exit(1)
	}
	// Inside a sandbox on a rootless image the environment already points at the agent's Docker daemon: tests that
	// check what flowd sets would see it already there.
	_ = os.Unsetenv("XDG_RUNTIME_DIR")
	_ = os.Unsetenv("DOCKER_HOST")
	if os.Geteuid() == 0 {
		// Test dirs are root's and 0700: the agent user cannot enter them, so tests take the unprivileged path.
		unprivileged.Store(true)
	}
	code := m.Run()
	_ = os.RemoveAll(dir)
	os.Exit(code)
}

// isolateGit keeps every git the tests run (ExecRunner, exec.Command, git running the helper) away from the
// machine's own configuration, credential helpers and keychain: HOME and XDG_CONFIG_HOME in a temporary directory,
// global and system config empty, no prompt, no askpass, no inherited GIT_* (a hook's GIT_DIR, say). A test that
// needs a system config (flowd's) sets GIT_CONFIG_SYSTEM and GIT_CONFIG_NOSYSTEM=0 on its own command.
func isolateGit() (string, error) {
	dir, err := os.MkdirTemp("", "flow-git-test")
	if err != nil {
		return "", err
	}
	empty := filepath.Join(dir, "empty-gitconfig")
	if err := os.WriteFile(empty, nil, 0o600); err != nil {
		return dir, err
	}
	for _, kv := range os.Environ() {
		if name, _, _ := strings.Cut(kv, "="); strings.HasPrefix(name, "GIT_") {
			_ = os.Unsetenv(name)
		}
	}
	_ = os.Unsetenv("SSH_ASKPASS")
	for k, v := range map[string]string{"HOME": dir, "XDG_CONFIG_HOME": filepath.Join(dir, ".config"),
		"GIT_CONFIG_GLOBAL": empty, "GIT_CONFIG_SYSTEM": empty, "GIT_CONFIG_NOSYSTEM": "1",
		"GIT_TERMINAL_PROMPT": "0"} {
		if err := os.Setenv(k, v); err != nil {
			return dir, err
		}
	}
	return dir, nil
}

// credSupervisor is a flowd serving FlowdSocket under a short temporary root (unix socket paths are short).
func credSupervisor(t *testing.T) (*Supervisor, string, *lockedBuffer) {
	t.Helper()
	return credSupervisorWait(t, 3*time.Second)
}

// credSupervisorWait is credSupervisor with the HelperWait given.
func credSupervisorWait(t *testing.T, wait time.Duration) (*Supervisor, string, *lockedBuffer) {
	t.Helper()
	root, err := os.MkdirTemp("", "gh")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(root) })
	logged := &lockedBuffer{}
	s := New(Options{Root: root, Run: ExecRunner{}, HelperWait: wait,
		Log: slog.New(slog.NewTextHandler(logged, nil))})
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	if err := s.serveCredentials(ctx); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if strings.Contains(logged.String(), "ghu_") {
			t.Errorf("token in flowd's log: %s", logged.String())
		}
	})
	return s, s.p(layout.FlowdSocket), logged
}

func helper(t *testing.T, sock string, args []string, in string) (stdout, stderr string) {
	t.Helper()
	var out, errw bytes.Buffer
	gitCredential(args, strings.NewReader(in), &out, &errw, sock, waittest.HangGuard)
	return out.String(), errw.String()
}

// failsOnce is a listener whose first accept finds no file descriptor; it then accepts conn and is closed.
type failsOnce struct {
	net.Listener
	conn    net.Conn
	accepts int
}

func (l *failsOnce) Accept() (net.Conn, error) {
	l.accepts++
	switch l.accepts {
	case 1:
		return nil, &net.OpError{Op: "accept", Net: "unix", Err: syscall.EMFILE}
	case 2:
		return l.conn, nil
	}
	return nil, net.ErrClosed
}

func TestAcceptSocket_acceptErrorPasses(t *testing.T) {
	s, _, logged := credSupervisor(t)
	client, conn := net.Pipe()
	defer func() { _ = client.Close() }()
	l := &failsOnce{conn: conn}
	s.acceptSocket(context.Background(), l)
	if l.accepts != 3 {
		t.Fatalf("one failed accept: flowd's socket ended after %d accepts", l.accepts)
	}
	if !strings.Contains(logged.String(), syscall.EMFILE.Error()) {
		t.Errorf("failed accept not logged: %q", logged.String())
	}
	_ = client.SetDeadline(time.Now().Add(waittest.HangGuard))
	if _, err := client.Write([]byte("nonsense\n")); err != nil {
		t.Fatal(err)
	}
	var a credAnswer
	if err := json.NewDecoder(client).Decode(&a); err != nil || a.Code != "invalid" {
		t.Errorf("request after the failed accept: %+v, %v", a, err)
	}
}

const githubGet = "protocol=https\nhost=github.com\npath=octo/private.git\n\n"

// No usable token and no push that brings one: the helper waits HelperWait, then says why it has nothing. The wait
// runs out in every case here, so it is short.
func TestGitCredential_noPush(t *testing.T) {
	s, sock, _ := credSupervisorWait(t, 100*time.Millisecond)
	ctx := context.Background()
	if out, errw := helper(t, sock, []string{"get"}, githubGet); out != "" || !strings.Contains(errw, credentialsPending) {
		t.Errorf("before a push: %q %q", out, errw)
	}
	_ = s.PutEnv(ctx, flowdproto.Env{Revision: 1, GitHubState: flowdproto.GitHubConnected, GitHubToken: "ghu_old",
		GitHubTokenExpiresAt: time.Now().Add(-time.Minute)})
	if out, errw := helper(t, sock, []string{"get"}, githubGet); out != "" ||
		!strings.Contains(errw, NoticeGitHubTokenExpired) {
		t.Errorf("expired: %q %q", out, errw)
	}
	_ = s.PutEnv(ctx, flowdproto.Env{Revision: 2, GitHubState: flowdproto.GitHubExpired})
	if out, errw := helper(t, sock, []string{"get"}, githubGet); out != "" ||
		!strings.Contains(errw, NoticeGitHubTokenExpired) {
		t.Errorf("renewal failing: %q %q", out, errw)
	}
}

func TestGitCredential(t *testing.T) {
	// Long, but below the helper's own limit: it runs out in no case here, also under load.
	s, sock, _ := credSupervisorWait(t, 20*time.Second)
	ctx := context.Background()
	exp := time.Now().Add(8 * time.Hour).Truncate(time.Second)
	// Through Flow's client and flowd's API, as a push arrives.
	srv := httptest.NewServer(s.Handler("tok"))
	t.Cleanup(srv.Close)
	api := flowdclient.NewDialer().Dial(flowdproto.Endpoint{Address: strings.TrimPrefix(srv.URL, "http://"), Token: "tok"})
	if err := api.PutEnv(ctx, flowdproto.Env{Revision: 1, GitHubState: flowdproto.GitHubConnected,
		GitHubToken: "ghu_one", GitHubTokenExpiresAt: exp, GitHubLogin: "octo"}); err != nil {
		t.Fatal(err)
	}
	out, errw := helper(t, sock, []string{"get"}, githubGet)
	want := "username=octo\npassword=ghu_one\npassword_expiry_utc=" + strconv.FormatInt(exp.Unix(), 10) + "\n"
	if out != want || errw != "" {
		t.Errorf("get: %q %q, want %q", out, errw, want)
	}
	// Only github.com over https; store and erase do nothing.
	for name, c := range map[string]struct {
		args []string
		in   string
	}{
		"other host": {[]string{"get"}, "protocol=https\nhost=gitlab.com\n\n"},
		"http":       {[]string{"get"}, "protocol=http\nhost=github.com\n\n"},
		"store":      {[]string{"store"}, githubGet},
		"erase":      {[]string{"erase"}, githubGet},
		"no op":      {nil, githubGet},
	} {
		if out, errw := helper(t, sock, c.args, c.in); out != "" || errw != "" {
			t.Errorf("%s: %q %q", name, out, errw)
		}
	}
	// Not connected: at once, no wait.
	_ = s.PutEnv(ctx, flowdproto.Env{Revision: 4, GitHubState: flowdproto.GitHubDisconnected})
	t0 := time.Now()
	if out, errw := helper(t, sock, []string{"get"}, githubGet); out != "" ||
		!strings.Contains(errw, NoticeGitHubDisconnected) || time.Since(t0) > s.o.HelperWait/2 {
		t.Errorf("disconnected: %q %q after %s", out, errw, time.Since(t0))
	}
	// flowd away: the helper says so and gives git nothing.
	if out, errw := helper(t, sock+".gone", []string{"get"}, githubGet); out != "" ||
		!strings.Contains(errw, "flowd_unreachable") {
		t.Errorf("no flowd: %q %q", out, errw)
	}
}

// git itself runs the helper from its config and gets the token (git credential fill: what clone, fetch and push
// do when github.com asks for credentials). A non-GitHub host gets nothing from it.
func TestGitCredential_throughGit(t *testing.T) {
	t.Parallel()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("no git")
	}
	s, sock, _ := credSupervisor(t)
	_ = s.PutEnv(context.Background(), flowdproto.Env{Revision: 1, GitHubState: flowdproto.GitHubConnected,
		GitHubToken: "ghu_viagit", GitHubTokenExpiresAt: time.Now().Add(8 * time.Hour), GitHubLogin: "octo"})
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	work := t.TempDir()
	cfg := filepath.Join(work, "gitconfig")
	// The empty helper first drops any helper git brings along (a desktop git's keychain helper must never be asked
	// by a test).
	if err := os.WriteFile(cfg, []byte("[credential]\n\thelper =\n[credential \"https://github.com\"]\n\thelper = "+
		exe+" git-credential\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	fill := func(in string) (string, error) {
		cmd := exec.Command("git", "credential", "fill")
		// Outside any repository (no repository config), on the isolated environment TestMain set up.
		cmd.Dir = work
		cmd.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL="+cfg, helperSocketEnv+"="+sock)
		cmd.Stdin = strings.NewReader(in)
		out, err := cmd.CombinedOutput()
		return string(out), err
	}
	out, err := fill("protocol=https\nhost=github.com\npath=octo/private.git\n\n")
	// Answers are never printed: on a machine with a real credential helper they could hold a real token.
	if err != nil || !strings.Contains(out, "username=octo\n") || !strings.Contains(out, "password=ghu_viagit\n") {
		t.Errorf("fill: %v, our token in the answer: %v", err, strings.Contains(out, "ghu_viagit"))
	}
	if out, err := fill("protocol=https\nhost=example.com\n\n"); err == nil || strings.Contains(out, "password=") {
		t.Errorf("other host got a password: %v", err)
	}
}

func TestWriteGitHub(t *testing.T) {
	t.Parallel()
	s, _, _ := credSupervisor(t)
	ctx := context.Background()
	hosts, config := s.p(layout.GHHosts), s.p(layout.GHConfig)
	_ = s.PutEnv(ctx, flowdproto.Env{Revision: 5, GitHubState: flowdproto.GitHubConnected, GitHubToken: "ghu_abc",
		GitHubTokenExpiresAt: time.Now().Add(time.Hour), GitHubLogin: "octo"})
	b, err := os.ReadFile(hosts)
	want := "github.com:\n    users:\n        octo:\n            oauth_token: ghu_abc\n    oauth_token: ghu_abc\n" +
		"    user: octo\n    git_protocol: https\n"
	if err != nil || string(b) != want {
		t.Fatalf("hosts.yml %q %v", b, err)
	}
	if fi, _ := os.Stat(hosts); fi.Mode().Perm() != 0o644 {
		t.Errorf("hosts.yml mode %v", fi.Mode())
	}
	if fi, _ := os.Stat(filepath.Dir(hosts)); fi.Mode().Perm() != 0o755 {
		t.Errorf("gh dir mode %v", fi.Mode())
	}
	if b, _ := os.ReadFile(config); string(b) != ghConfig {
		t.Errorf("config.yml %q", b)
	}
	// A token that is not a plain word never reaches the YAML.
	_ = s.PutEnv(ctx, flowdproto.Env{Revision: 7, GitHubState: flowdproto.GitHubConnected,
		GitHubToken: "ghu_x\n  evil: 1", GitHubLogin: "octo"})
	if _, err := os.Stat(hosts); !os.IsNotExist(err) {
		t.Errorf("odd token written: %v", err)
	}
	// Disconnected: no hosts.yml, gh says it is not logged in.
	_ = s.PutEnv(ctx, flowdproto.Env{Revision: 8, GitHubState: flowdproto.GitHubConnected, GitHubToken: "ghu_ghi"})
	_ = s.PutEnv(ctx, flowdproto.Env{Revision: 9, GitHubState: flowdproto.GitHubDisconnected})
	if _, err := os.Stat(hosts); !os.IsNotExist(err) {
		t.Errorf("hosts.yml left: %v", err)
	}
	// A failed write is made up for by the next push, newer or not. A non-empty directory where the file should be:
	// the rename over it fails.
	if err := os.MkdirAll(filepath.Join(hosts, "x"), 0o755); err != nil {
		t.Fatal(err)
	}
	again := flowdproto.Env{Revision: 10, GitHubState: flowdproto.GitHubConnected, GitHubToken: "ghu_abc", GitHubLogin: "octo"}
	_ = s.PutEnv(ctx, again)
	if err := os.RemoveAll(hosts); err != nil {
		t.Fatal(err)
	}
	_ = s.PutEnv(ctx, again)
	if b, err := os.ReadFile(hosts); err != nil || string(b) != want {
		t.Errorf("same push after a failed write: hosts.yml %q %v", b, err)
	}
}

// A session whose git met no token gets one notice per code in its log (through its host), not one per retry.
func TestRaiseNotice(t *testing.T) {
	s, _, _ := credSupervisor(t)
	id := "s1"
	got := noticeHost(t, s, id)
	ctx := context.Background()
	s.raiseNotice(ctx, id, NoticeGitHubDisconnected)
	s.raiseNotice(ctx, id, NoticeGitHubDisconnected)
	s.raiseNotice(ctx, id, NoticeGitHubTokenExpired)
	var codes []string
	for len(codes) < 2 {
		select {
		case req := <-got:
			if req.Op != hostproto.OpNotice || req.Notice == nil || req.Notice.Level != event.NoticeLevelError {
				t.Fatalf("request %+v", req)
			}
			codes = append(codes, req.Notice.Code)
		case <-time.After(waittest.HangGuard):
			t.Fatalf("notices %v", codes)
		}
	}
	// The repeat raised between the two never reached the host: the second notice is the other code.
	if strings.Join(codes, ",") != NoticeGitHubDisconnected+","+NoticeGitHubTokenExpired {
		t.Errorf("codes %v", codes)
	}
}

// noticeHost listens as the session's host and hands over each request it gets, answering it accepted.
func noticeHost(t *testing.T, s *Supervisor, id string) chan hostproto.Request {
	t.Helper()
	sock := s.p(layout.HostSocket(id))
	if err := os.MkdirAll(filepath.Dir(sock), 0o700); err != nil {
		t.Fatal(err)
	}
	l, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = l.Close() })
	got := make(chan hostproto.Request, 10)
	go func() {
		for {
			conn, err := l.Accept()
			if err != nil {
				return
			}
			var req hostproto.Request
			if json.NewDecoder(conn).Decode(&req) == nil {
				got <- req
				_ = json.NewEncoder(conn).Encode(hostproto.Response{ID: req.ID})
			}
			_ = conn.Close()
		}
	}()
	return got
}

func TestSessionFromCgroup(t *testing.T) {
	t.Parallel()
	for in, want := range map[string]string{
		"0::/system.slice/flow-session-abc.service/sub\n": "abc",
		// A user unit the agent names like a session's host unit is not that session's.
		"0::" + agentManager + "/app.slice/flow-session-abc.service\n": "",
	} {
		if got := sessionFromCgroup(in); got != want {
			t.Errorf("%q: %q, want %q", in, got, want)
		}
	}
}

// The config flowd writes makes a bare git push publish the session branch under its own name, also when the
// branch tracks the default branch, and never move the default branch; a branch made as flowd makes worktrees
// (--no-track) gets its upstream on that first push.
func TestGitConfig_push(t *testing.T) {
	t.Parallel()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("no git")
	}
	root := t.TempDir()
	s := New(Options{Root: root, Run: ExecRunner{}, Log: slog.New(slog.DiscardHandler)})
	if err := s.writeGitConfig(context.Background()); err != nil {
		t.Fatal(err)
	}
	cfgPath := s.p(layout.SystemGitConfig)
	b, _ := os.ReadFile(cfgPath)
	for _, want := range []string{"helper = " + layout.GitCredentialHelper, "default = current", "autoSetupRemote = true"} {
		if !strings.Contains(string(b), want) {
			t.Errorf("gitconfig lacks %q:\n%s", want, b)
		}
	}
	work := t.TempDir()
	git := func(dir string, args ...string) string {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(), "GIT_CONFIG_NOSYSTEM=0", "GIT_CONFIG_SYSTEM="+cfgPath,
			"GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@example.com", "GIT_COMMITTER_NAME=t",
			"GIT_COMMITTER_EMAIL=t@example.com")
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	bare := filepath.Join(work, "remote.git")
	git(work, "init", "--quiet", "--bare", "-b", "main", bare)
	seed := filepath.Join(work, "seed")
	git(work, "clone", "--quiet", bare, seed)
	git(seed, "commit", "--quiet", "--allow-empty", "-m", "base")
	git(seed, "push", "--quiet", "origin", "HEAD:main")
	mainBefore := git(bare, "rev-parse", "main")

	checkout := filepath.Join(work, "checkout")
	git(work, "clone", "--quiet", bare, checkout)
	// As flowd makes a session worktree.
	wt := filepath.Join(work, "wt")
	git(checkout, "worktree", "add", "--quiet", "--no-track", "-b", "flow/brave-otter", wt, "origin/main")
	git(wt, "commit", "--quiet", "--allow-empty", "-m", "work")
	git(wt, "push", "--quiet")
	if got, want := git(bare, "rev-parse", "flow/brave-otter"), git(wt, "rev-parse", "HEAD"); got != want {
		t.Errorf("session branch on the remote %s, want %s", got, want)
	}
	if git(wt, "rev-parse", "--abbrev-ref", "@{upstream}") != "origin/flow/brave-otter" {
		t.Error("no upstream after the first push")
	}
	if git(bare, "rev-parse", "main") != mainBefore {
		t.Error("the default branch moved")
	}
}

// The profile's git identity lands in the system config as user.name/user.email on every newer push, so every
// git in the sandbox (running sessions included) answers it; an empty identity removes both, an older push changes
// nothing, and flowd's own keys stay throughout.
func TestGitIdentity_systemConfig(t *testing.T) {
	t.Parallel()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("no git")
	}
	root := t.TempDir()
	s := New(Options{Root: root, Run: ExecRunner{}, Log: slog.New(slog.DiscardHandler)})
	s.ocNoWorker = true
	ctx := context.Background()
	if err := s.writeGitConfig(ctx); err != nil {
		t.Fatal(err)
	}
	cfgPath := s.p(layout.SystemGitConfig)
	get := func(key string) string {
		t.Helper()
		out, err := exec.Command("git", "config", "--file", cfgPath, "--get-all", key).CombinedOutput()
		var ee *exec.ExitError
		if errors.As(err, &ee) && ee.ExitCode() == 1 {
			return "" // not set
		}
		if err != nil {
			t.Fatalf("git config %s: %v\n%s", key, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	name := `Jan "J" $HOME; rm -rf /`
	if err := s.PutEnv(ctx, flowdproto.Env{Revision: 2, GitName: name, GitEmail: "j@example.com"}); err != nil {
		t.Fatal(err)
	}
	if get("user.name") != name || get("user.email") != "j@example.com" {
		t.Errorf("identity %q <%q>", get("user.name"), get("user.email"))
	}
	if get("credential.https://github.com.helper") != layout.GitCredentialHelper {
		b, _ := os.ReadFile(cfgPath)
		t.Errorf("flowd's keys lost:\n%s", b)
	}
}
