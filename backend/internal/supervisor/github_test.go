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
	"sync"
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
	// A token about to end is not handed out: the helper waits for the push of the renewed one.
	_ = s.PutEnv(ctx, flowdproto.Env{Revision: 2, GitHubState: flowdproto.GitHubConnected, GitHubToken: "ghu_old",
		GitHubTokenExpiresAt: time.Now().Add(20 * time.Second), GitHubLogin: "octo"})
	go func() {
		time.Sleep(100 * time.Millisecond)
		_ = s.PutEnv(ctx, flowdproto.Env{Revision: 3, GitHubState: flowdproto.GitHubConnected, GitHubToken: "ghu_new",
			GitHubTokenExpiresAt: exp, GitHubLogin: "octo"})
	}()
	if out, _ := helper(t, sock, []string{"get"}, githubGet); !strings.Contains(out, "password=ghu_new\n") {
		t.Errorf("after the renewal push: %q", out)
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
	// Renewed: replaced, never a leftover temporary file.
	_ = s.PutEnv(ctx, flowdproto.Env{Revision: 6, GitHubState: flowdproto.GitHubConnected, GitHubToken: "ghu_def",
		GitHubLogin: "octo"})
	if b, _ := os.ReadFile(hosts); !strings.Contains(string(b), "oauth_token: ghu_def\n") ||
		strings.Contains(string(b), "ghu_abc") {
		t.Errorf("renewed %q", b)
	}
	// An older push changes nothing.
	_ = s.PutEnv(ctx, flowdproto.Env{Revision: 4, GitHubState: flowdproto.GitHubConnected, GitHubToken: "ghu_old"})
	if b, _ := os.ReadFile(hosts); !strings.Contains(string(b), "ghu_def") {
		t.Errorf("older push applied: %q", b)
	}
	// A token that is not a plain word never reaches the YAML.
	_ = s.PutEnv(ctx, flowdproto.Env{Revision: 7, GitHubState: flowdproto.GitHubConnected,
		GitHubToken: "ghu_x\n  evil: 1", GitHubLogin: "octo"})
	if _, err := os.Stat(hosts); !os.IsNotExist(err) {
		t.Errorf("odd token written: %v", err)
	}
	_ = s.PutEnv(ctx, flowdproto.Env{Revision: 8, GitHubState: flowdproto.GitHubConnected, GitHubToken: "ghu_ghi"})
	if b, _ := os.ReadFile(hosts); string(b) != "github.com:\n    oauth_token: ghu_ghi\n    git_protocol: https\n" {
		t.Errorf("without a login %q", b)
	}
	// Disconnected: no hosts.yml, gh says it is not logged in.
	_ = s.PutEnv(ctx, flowdproto.Env{Revision: 9, GitHubState: flowdproto.GitHubDisconnected})
	if _, err := os.Stat(hosts); !os.IsNotExist(err) {
		t.Errorf("hosts.yml left: %v", err)
	}
	entries, _ := os.ReadDir(filepath.Dir(hosts))
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), ".tmp-") {
			t.Errorf("temporary file left: %s", e.Name())
		}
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
	select {
	case req := <-got:
		t.Errorf("repeated notice %+v", req.Notice)
	case <-time.After(100 * time.Millisecond):
	}
	if strings.Join(codes, ",") != NoticeGitHubDisconnected+","+NoticeGitHubTokenExpired {
		t.Errorf("codes %v", codes)
	}
	// A removed session's times go.
	s.forgetNotices(id)
	s.mu.Lock()
	left := len(s.notices)
	s.mu.Unlock()
	if left != 0 {
		t.Errorf("notice times left after the session went: %d", left)
	}
}

// A notice the host did not take (not running yet, restarting) silences nothing: the next one is sent.
func TestRaiseNotice_notDelivered(t *testing.T) {
	t.Parallel()
	s, _, _ := credSupervisor(t)
	id := "s2"
	ctx := context.Background()
	s.raiseNotice(ctx, id, NoticeGitHubDisconnected) // no host listening
	got := noticeHost(t, s, id)
	s.raiseNotice(ctx, id, NoticeGitHubDisconnected)
	select {
	case req := <-got:
		if req.Notice == nil || req.Notice.Code != NoticeGitHubDisconnected {
			t.Errorf("request %+v", req)
		}
	case <-time.After(waittest.HangGuard):
		t.Fatal("the notice after an undelivered one was silenced")
	}
}

// Every git this package's tests run sees no configuration but what the test gives it: none of the machine's
// credential helpers, keychain or global settings. The listing itself is never printed.
func TestGitIsolated(t *testing.T) {
	t.Parallel()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("no git")
	}
	cmd := exec.Command("git", "config", "--list", "--show-origin")
	cmd.Dir = t.TempDir()
	out, err := cmd.Output()
	if n := len(strings.TrimSpace(string(out))); n != 0 {
		t.Errorf("git in tests reads configuration (%d bytes, not shown): %v", n, err)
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
		"0::/system.slice/flow-session-0193a8f2-9000-7000-8000-0000000000d1.service\n": "0193a8f2-9000-7000-8000-0000000000d1",
		"0::/system.slice/flow-session-abc.service/sub\n":                              "abc",
		"0::/system.slice/flow-term-s-abc-1.service\n":                                 "",
		"0::/system.slice/flowd.service\n":                                             "",
		"0::/system.slice/flow-session-../x.service\n":                                 "",
		"0::/system.slice/flow-session-Abc.service\n":                                  "",
		"": "",
		"0::/system.slice/flow-opencode.service\n":           "",
		"0::/system.slice/docker.service\n":                  "",
		"0::" + agentManager + "/app.slice/docker.service\n": "",
		// A user unit the agent names like a session's host unit is not that session's.
		"0::" + agentManager + "/app.slice/flow-session-abc.service\n":     "",
		"0::" + agentManager + "/app.slice/flow-session-abc.service/sub\n": "",
		"0::/system.slice/other.service/flow-session-abc.service\n":        "",
		"0::/flow-session-abc.service\n":                                   "",
		"/system.slice/flow-session-abc.service\n":                         "",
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
	// Written again (every flowd start): still one helper line.
	_ = s.writeGitConfig(context.Background())
	if b, _ := os.ReadFile(cfgPath); strings.Count(string(b), "helper =") != 1 {
		t.Errorf("helper repeated:\n%s", b)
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
	// A branch that tracks origin/main (made by hand): still its own name, main untouched.
	wt2 := filepath.Join(work, "wt2")
	git(checkout, "worktree", "add", "--quiet", "--track", "-b", "flow/calm-heron", wt2, "origin/main")
	git(wt2, "commit", "--quiet", "--allow-empty", "-m", "more")
	git(wt2, "push", "--quiet")
	if git(bare, "rev-parse", "flow/calm-heron") != git(wt2, "rev-parse", "HEAD") {
		t.Error("tracking branch not pushed under its name")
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
	kept := func(when string) {
		t.Helper()
		if get("credential.https://github.com.helper") != layout.GitCredentialHelper ||
			get("push.default") != "current" || get("push.autoSetupRemote") != "true" {
			b, _ := os.ReadFile(cfgPath)
			t.Errorf("%s: flowd's keys lost:\n%s", when, b)
		}
		if fi, err := os.Stat(cfgPath); err != nil || fi.Mode().Perm() != 0o644 {
			t.Errorf("%s: mode %v %v", when, fi, err)
		}
	}

	name := `Jan "J" $HOME; rm -rf /`
	if err := s.PutEnv(ctx, flowdproto.Env{Revision: 2, GitName: name, GitEmail: "j@example.com"}); err != nil {
		t.Fatal(err)
	}
	if get("user.name") != name || get("user.email") != "j@example.com" {
		t.Errorf("identity %q <%q>", get("user.name"), get("user.email"))
	}
	kept("identity set")

	// A newer push with another identity replaces it: one value per key.
	_ = s.PutEnv(ctx, flowdproto.Env{Revision: 3, GitName: "Jan", GitEmail: "jan@example.com"})
	if get("user.name") != "Jan" || get("user.email") != "jan@example.com" {
		t.Errorf("changed identity %q <%q>", get("user.name"), get("user.email"))
	}

	// An older revision changes nothing.
	_ = s.PutEnv(ctx, flowdproto.Env{Revision: 1, GitName: "Old", GitEmail: "old@example.com"})
	if get("user.name") != "Jan" || get("user.email") != "jan@example.com" {
		t.Errorf("an older push changed the identity: %q <%q>", get("user.name"), get("user.email"))
	}

	// A newer push without an identity removes both; again, with nothing left to remove, is no error.
	for rev := int64(4); rev <= 5; rev++ {
		logged := &lockedBuffer{}
		s.o.Log = slog.New(slog.NewTextHandler(logged, nil))
		_ = s.PutEnv(ctx, flowdproto.Env{Revision: rev})
		if get("user.name") != "" || get("user.email") != "" {
			t.Errorf("rev %d: identity left %q <%q>", rev, get("user.name"), get("user.email"))
		}
		if strings.Contains(logged.String(), "git identity") {
			t.Errorf("rev %d: %s", rev, logged.String())
		}
		kept("identity removed")
	}
}

// gitGet reads a key of one config file; "" when it is not set.
func gitGet(t *testing.T, file, key string) string {
	t.Helper()
	out, err := exec.Command("git", "config", "--file", file, "--get-all", key).CombinedOutput()
	var ee *exec.ExitError
	if errors.As(err, &ee) && ee.ExitCode() == 1 {
		return ""
	}
	if err != nil {
		t.Fatalf("git config %s %s: %v\n%s", file, key, err, out)
	}
	return strings.TrimSpace(string(out))
}

// An identity an agent wrote with `git config --global` (into ~/.gitconfig or the XDG one) would outrank the system
// config: a push with an identity removes user.* there and keeps every other key; one without leaves them alone.
func TestGitIdentity_clearsAgentGlobals(t *testing.T) {
	t.Parallel()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("no git")
	}
	root := t.TempDir()
	s := New(Options{Root: root, Run: ExecRunner{}, Log: slog.New(slog.DiscardHandler)})
	s.ocNoWorker = true
	ctx := context.Background()
	globals := []string{s.p(layout.Home + "/.gitconfig"), s.p(layout.XDGConfig + "/git/config")}
	for _, f := range globals {
		if err := os.MkdirAll(filepath.Dir(f), 0o755); err != nil {
			t.Fatal(err)
		}
		for _, kv := range [][]string{{"user.name", "Made Up"}, {"user.email", "agent@invented.example"},
			{"core.editor", "vi"}} {
			if out, err := exec.Command("git", "config", "--file", f, kv[0], kv[1]).CombinedOutput(); err != nil {
				t.Fatalf("%v\n%s", err, out)
			}
		}
	}

	_ = s.PutEnv(ctx, flowdproto.Env{Revision: 1})
	for _, f := range globals {
		if gitGet(t, f, "user.email") != "agent@invented.example" || gitGet(t, f, "user.name") != "Made Up" {
			t.Errorf("%s: an empty identity touched the agent's user.*", f)
		}
	}

	_ = s.PutEnv(ctx, flowdproto.Env{Revision: 2, GitName: "Jan", GitEmail: "jan@example.com"})
	for _, f := range globals {
		if gitGet(t, f, "user.email") != "" || gitGet(t, f, "user.name") != "" {
			t.Errorf("%s: user.* left", f)
		}
		if gitGet(t, f, "core.editor") != "vi" {
			t.Errorf("%s: another key lost", f)
		}
	}
	if gitGet(t, s.p(layout.SystemGitConfig), "user.email") != "jan@example.com" {
		t.Error("no identity in the system config")
	}
	// Missing files are no error: nothing to clear there.
	for _, f := range globals {
		if err := os.Remove(f); err != nil {
			t.Fatal(err)
		}
	}
	logged := &lockedBuffer{}
	s.o.Log = slog.New(slog.NewTextHandler(logged, nil))
	_ = s.PutEnv(ctx, flowdproto.Env{Revision: 3, GitName: "Jan", GitEmail: "j@example.com"})
	if strings.Contains(logged.String(), "git identity") {
		t.Errorf("missing global files: %s", logged.String())
	}
	for _, f := range globals {
		if _, err := os.Stat(f); err == nil {
			t.Errorf("%s made", f)
		}
	}
}

// failFirst fails the first git call whose arguments contain fail, then runs every call for real; calls counts them.
type failFirst struct {
	mu     sync.Mutex
	fail   string
	failed bool
	calls  int
}

func (f *failFirst) Run(ctx context.Context, c Cmd) ([]byte, error) {
	f.mu.Lock()
	f.calls++
	hit := !f.failed && strings.Contains(strings.Join(c.Args, " "), f.fail)
	f.failed = f.failed || hit
	f.mu.Unlock()
	if hit {
		return nil, errors.New("signal: killed")
	}
	return ExecRunner{}.Run(ctx, c)
}

func (f *failFirst) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.calls
}

// A write that failed stays owed: the next push retries it even with the same revision; once written, a repeat of
// that revision runs no git.
func TestGitIdentity_owedRetried(t *testing.T) {
	t.Parallel()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("no git")
	}
	root := t.TempDir()
	run := &failFirst{fail: "user.email"}
	logged := &lockedBuffer{}
	s := New(Options{Root: root, Run: run, Log: slog.New(slog.NewTextHandler(logged, nil))})
	s.ocNoWorker = true
	ctx := context.Background()
	cfg := s.p(layout.SystemGitConfig)
	e := flowdproto.Env{Revision: 1, GitName: "Jan", GitEmail: "jan@example.com"}

	_ = s.PutEnv(ctx, e)
	if !strings.Contains(logged.String(), "writing git identity") || gitGet(t, cfg, "user.email") != "" {
		t.Fatalf("the failure went unnoticed: %q, log %s", gitGet(t, cfg, "user.email"), logged.String())
	}
	_ = s.PutEnv(ctx, e)
	if gitGet(t, cfg, "user.name") != "Jan" || gitGet(t, cfg, "user.email") != "jan@example.com" {
		t.Errorf("not retried: %q <%q>", gitGet(t, cfg, "user.name"), gitGet(t, cfg, "user.email"))
	}
	n := run.count()
	_ = s.PutEnv(ctx, e)
	if run.count() != n {
		t.Errorf("a repeat of a written revision ran git %d more times", run.count()-n)
	}
}

// A cancelled request does not cut the identity's git runs short.
func TestGitIdentity_requestCancelled(t *testing.T) {
	t.Parallel()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("no git")
	}
	s := New(Options{Root: t.TempDir(), Run: ExecRunner{}, Log: slog.New(slog.DiscardHandler)})
	s.ocNoWorker = true
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_ = s.PutEnv(ctx, flowdproto.Env{Revision: 1, GitName: "Jan", GitEmail: "jan@example.com"})
	if gitGet(t, s.p(layout.SystemGitConfig), "user.email") != "jan@example.com" {
		t.Error("a cancelled request left no identity")
	}
}
