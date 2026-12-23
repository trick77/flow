// Package e2e plays an orchestrated task through the real parts: the flowd host process, the sidecar, Claude Code and
// git. Every other test replaces the part next to the one it checks, and what broke most often sat between two of them.
//
// BACKEND_E2E=fixed answers Claude Code from a script (no model, no cost); BACKEND_E2E=real runs a small task on Opus
// and costs money. Unset: skipped. gate.sh runs the fixed mode in the push gate when Claude Code
// or the Agent SDK moves; docs/processes.md says when to run which.
package e2e

import (
	"bytes"
	"encoding/json"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/trick77/ship/kit/waittest"

	"github.com/trick77/flow/internal/event"
	"github.com/trick77/flow/internal/eventlog"
	"github.com/trick77/flow/internal/flowdproto"
	"github.com/trick77/flow/internal/harness"
	"github.com/trick77/flow/internal/host"
	"github.com/trick77/flow/internal/host/claude"
	"github.com/trick77/flow/internal/hostproto"
)

const (
	sessionID = "0193a8f2-9000-7000-8000-0000000000e2"
	// apiKey is no credential: the scripted model takes any.
	apiKey = "e2e-no-key"
)

// modeVar chooses the run.
const modeVar = "BACKEND_E2E"

func fixedOnly(t *testing.T) {
	t.Helper()
	if os.Getenv(modeVar) != "fixed" {
		t.Skipf("%s is not fixed", modeVar)
	}
}

// rig is one session: its directories, the host process and the connection to it.
type rig struct {
	t       *testing.T
	dir     string // everything of the run lives below it
	claude  string // the wrapper the host starts as Claude Code
	flowd   string
	sidecar string
	node    string
	log     string
	spec    host.Spec
	// credential is the variable a real run signs in with ("": the scripted model, which takes any).
	credential string

	cmd    *exec.Cmd
	exited chan error
	conn   net.Conn
	dec    *json.Decoder
	stderr *os.File
	sent   int
}

func repoRoot(t *testing.T) string {
	t.Helper()
	root, err := filepath.Abs("../../..")
	if err != nil {
		t.Fatal(err)
	}
	return root
}

// run runs a command to its end and returns its output.
func run(t *testing.T, dir string, env []string, name string, args ...string) string {
	t.Helper()
	c := exec.CommandContext(t.Context(), name, args...) //nolint:gosec // the test's own commands
	c.Dir, c.Env = dir, env
	out, err := c.CombinedOutput()
	if err != nil {
		t.Fatalf("%s %s: %v\n%s", name, strings.Join(args, " "), err, out)
	}
	return strings.TrimSpace(string(out))
}

// bundledClaude is the Claude Code the sidecar's SDK installs with itself. Its version must be the one Flow pins: the
// run says nothing about another.
func bundledClaude(t *testing.T, sidecar string) string {
	t.Helper()
	arch := map[string]string{"amd64": "x64"}[runtime.GOARCH]
	if arch == "" {
		arch = runtime.GOARCH
	}
	bin := filepath.Join(sidecar, "node_modules", "@anthropic-ai", "claude-agent-sdk-"+runtime.GOOS+"-"+arch, "claude")
	if _, err := os.Stat(bin); err != nil {
		t.Fatalf("no Claude Code beside the SDK, run npm ci in sidecar/: %v", err)
	}
	if got := run(t, "", os.Environ(), bin, "--version"); !strings.HasPrefix(got, harness.Pins[harness.Claude]+" ") {
		t.Fatalf("Claude Code is %q, Flow pins %s", got, harness.Pins[harness.Claude])
	}
	return bin
}

// init prepares a session on the scripted model at url ("": real ones); nothing runs yet. set changes its spec.
func (r *rig) init(t *testing.T, url string, set func(*rig)) {
	t.Helper()
	// Not t.TempDir: its path is too long for a unix socket on macOS.
	dir, err := os.MkdirTemp("", "e2e")
	if err != nil {
		t.Fatal(err)
	}
	if dir, err = filepath.EvalSymlinks(dir); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	root := repoRoot(t)
	*r = rig{t: t, dir: dir, sidecar: filepath.Join(root, "sidecar"), flowd: filepath.Join(dir, "flowd"),
		claude: filepath.Join(dir, "claude"), log: filepath.Join(dir, "events.jsonl")}
	if r.node, err = exec.LookPath("node"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(r.sidecar, "dist", "main.js")); err != nil {
		t.Fatalf("no sidecar bundle, run npm run build in sidecar/: %v", err)
	}
	for _, d := range []string{"home", "work", "tmp", "config"} {
		if err := os.Mkdir(filepath.Join(dir, d), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	run(t, filepath.Join(root, "backend"), os.Environ(), "go", "build", "-o", r.flowd, "./cmd/flowd")
	// The host drops ANTHROPIC_BASE_URL on purpose (claude.Env) and names the sandbox's own directories: the wrapper
	// sets both behind it, so nothing in Flow opens for the test.
	base, rules := "", "{}"
	if url != "" {
		base = "export ANTHROPIC_BASE_URL='" + url + "'\n"
		// Auto mode's safety check runs on Anthropic's servers and never for another address: Claude Code then refuses
		// what needs it. The scripts' own commands are allowed by rule instead, so a fixed run says nothing about the
		// check.
		rules = `{"permissions": {"allow": ["Bash(git add:*)", "Bash(git commit:*)", "Bash(git push:*)",` +
			`"Bash(git tag:*)", "Bash(git fetch:*)", "Bash(git rebase:*)", "Bash(git -C:*)", "Skill(code-review)"]}}`
	}
	r.write("claude", "#!/bin/sh\n"+
		base+"export CLAUDE_CONFIG_DIR='"+filepath.Join(dir, "config")+"'\n"+
		"export CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC=1\n"+
		"exec '"+bundledClaude(t, r.sidecar)+"' \"$@\"\n", 0o700)
	r.write("config/settings.json", rules, 0o600)
	r.write("settings.json", "{}", 0o600)
	r.spec = host.Spec{Session: flowdproto.SessionSpec{ID: sessionID, Name: "e2e", Provider: event.ProviderClaude,
		ClaudeAuth: event.ClaudeAuthAPIKey, Model: "opus", Mode: event.PermissionModeAuto},
		Dir: filepath.Join(dir, "work")}
	if set != nil {
		set(r)
	}
}

func (r *rig) write(name, content string, perm os.FileMode) {
	r.t.Helper()
	if err := os.WriteFile(filepath.Join(r.dir, name), []byte(content), perm); err != nil {
		r.t.Fatal(err)
	}
}

// env is the whole environment of what the test runs itself, git and the agent's scripts: nothing of the developer's
// leaks in, and no credential.
func (r *rig) env() []string {
	return []string{"PATH=" + os.Getenv("PATH"), "HOME=" + filepath.Join(r.dir, "home"),
		"TMPDIR=" + filepath.Join(r.dir, "tmp"), "LANG=C.UTF-8", "SHELL=/bin/sh"}
}

// hostEnv is the host's: env, the credential and, in a real run, the proxy it goes through.
func (r *rig) hostEnv() []string {
	env := r.env()
	if r.credential == "" {
		return append(env, claude.APIKeyVar+"="+apiKey, "NO_PROXY=127.0.0.1")
	}
	for _, k := range []string{r.credential, "HTTP_PROXY", "HTTPS_PROXY", "NO_PROXY", "GIT_HTTP_PROXY_AUTHMETHOD", "NODE_USE_ENV_PROXY"} {
		if v := os.Getenv(k); v != "" {
			env = append(env, k+"="+v)
		}
	}
	return env
}

// start starts the host on the session's log and connects to it.
func (r *rig) start() {
	r.t.Helper()
	b, err := json.Marshal(r.spec)
	if err != nil {
		r.t.Fatal(err)
	}
	r.write("spec.json", string(b), 0o600)
	sock := filepath.Join(r.dir, "h.sock")
	r.stderr, err = os.OpenFile(filepath.Join(r.dir, "host.log"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		r.t.Fatal(err)
	}
	r.cmd = exec.Command(r.flowd, "host", "--session", sessionID, "--spec", filepath.Join(r.dir, "spec.json"), //nolint:gosec,noctx // stopped by stop, which lets it end its children
		"--log", r.log, "--socket", sock, "--node", r.node, "--sidecar", r.sidecar, "--claude", r.claude,
		"--settings", filepath.Join(r.dir, "settings.json"),
		// No flowd listens there, so commands run at once. The real one, in a Flow sandbox, would queue the scripted
		// pushes behind the push whose gate runs this.
		"--admit-socket", filepath.Join(r.dir, "flowd.sock"))
	r.cmd.Env, r.cmd.Dir = r.hostEnv(), r.dir
	r.cmd.Stdout, r.cmd.Stderr = r.stderr, r.stderr
	if err := r.cmd.Start(); err != nil {
		r.t.Fatal(err)
	}
	r.exited = make(chan error, 1)
	go func(c *exec.Cmd, done chan<- error) { done <- c.Wait() }(r.cmd, r.exited)
	r.t.Cleanup(r.stop)
	r.wait("the host's socket", func() bool {
		r.conn, err = net.Dial("unix", sock)
		return err == nil
	})
	r.dec = json.NewDecoder(r.conn)
}

// stop shuts the host down and waits for its end; a host already stopped stays so.
func (r *rig) stop() {
	if r.cmd == nil {
		return
	}
	if r.conn != nil {
		r.command(event.CmdHostShutdown, event.HostShutdown{Reason: event.ShutdownReasonStop})
		_ = r.conn.Close()
	} else {
		_ = r.cmd.Process.Kill()
	}
	<-r.exited
	_ = r.stderr.Close()
	r.cmd, r.conn = nil, nil
}

// restart stops the host and starts it again on the same log.
func (r *rig) restart() {
	r.t.Helper()
	r.stop()
	r.start()
}

// command sends the host a command and waits until it took it.
func (r *rig) command(kind event.CommandKind, payload any) {
	r.t.Helper()
	r.sent++
	id := "e2e-" + string(kind) + "-" + itoa(len(r.events())) + "-" + itoa(r.sent)
	c, err := event.NewCommand(id, sessionID, kind, payload)
	if err != nil {
		r.t.Fatal(err)
	}
	if err := json.NewEncoder(r.conn).Encode(hostproto.Request{ID: id, Op: hostproto.OpCommand, Command: &c}); err != nil {
		r.t.Errorf("%s: %v", kind, err)
		return
	}
	var resp hostproto.Response
	if err := r.dec.Decode(&resp); err != nil || resp.Error != "" {
		r.t.Errorf("%s: %v %s", kind, err, resp.Error)
	}
}

func itoa(n int) string {
	b, _ := json.Marshal(n)
	return string(b)
}

// say sends an owner's message.
func (r *rig) say(s string) {
	r.t.Helper()
	r.command(event.CmdMessageSend, event.MessageSend{MessageID: "m" + itoa(r.sent), Text: s,
		Origin: event.MessageOriginUser})
}

func (r *rig) events() []event.Event {
	if _, err := os.Stat(r.log); err != nil {
		return nil
	}
	evs, err := eventlog.NewReader(r.log).Read(0, 0)
	if err != nil {
		r.t.Fatal(err)
	}
	return evs
}

// wait waits for cond; a run that stalls shows its log. The guard starts anew with every event: a whole course may take
// longer than it on a busy machine.
func (r *rig) wait(what string, cond func() bool) {
	r.t.Helper()
	ok := false
	defer func() {
		if !ok {
			r.dump()
		}
	}()
	for met := false; !met; {
		n := len(r.events())
		waittest.For(r.t, what, func() bool {
			met = cond()
			return met || len(r.events()) > n
		})
	}
	ok = true
}

// count is how many events of kind the log holds.
func (r *rig) count(kind event.EventKind) int {
	n := 0
	for _, e := range r.events() {
		if e.Kind == kind {
			n++
		}
	}
	return n
}

// last is the newest event of kind, read into v.
func (r *rig) last(kind event.EventKind, v any) {
	r.t.Helper()
	evs := r.events()
	for i := len(evs) - 1; i >= 0; i-- {
		if evs[i].Kind == kind {
			if err := json.Unmarshal(evs[i].Data, v); err != nil {
				r.t.Fatal(err)
			}
			return
		}
	}
	r.t.Fatalf("no %s in the log", kind)
}

func (r *rig) dump() {
	for _, e := range r.events() {
		r.t.Logf("%d %s %s", e.Seq, e.Kind, clip(string(e.Data), 700))
	}
	if b, err := os.ReadFile(filepath.Join(r.dir, "host.log")); err == nil {
		r.t.Logf("host:\n%s", bytes.TrimSpace(b))
	}
}
