package host

import (
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/trick77/flow/internal/event"
	"github.com/trick77/flow/internal/flowdproto"
	"github.com/trick77/flow/internal/host/claude"
	"github.com/trick77/flow/internal/layout"
	"github.com/trick77/flow/internal/opencode"
)

// The scratch directory is an additional one only for an agent that works in a worktree: beside it, in the session
// directory it is a worktree of (its own or the one it works in). In the session directory itself it lies below the
// working directory; any other path has none.
func TestScratchBeside(t *testing.T) {
	t.Parallel()
	dir := layout.SessionDir("web-4c5d", "login")
	for cwd, want := range map[string]string{
		layout.Worktree("web-4c5d", "login", "web"):       layout.SessionScratch("web-4c5d", "login"),
		layout.Worktree("web-4c5d", "login", "web") + "/": layout.SessionScratch("web-4c5d", "login"),
		dir:                             "",
		dir + "/web/src":                "",
		layout.SessionsRoot("web-4c5d"): "",
		layout.Worktree("other-1a2b", "login", "web"): "",
		"/tmp/x": "",
		"":       "",
	} {
		if got := scratchBeside("web-4c5d", cwd); got != want {
			t.Errorf("scratchBeside(%q) = %q, want %q", cwd, got, want)
		}
	}
}

// The spec picks the adapter: replay on request, the sidecar for claude, the bridge for opencode.
func TestNewAdapter_selection(t *testing.T) {
	logPath := filepath.Join(t.TempDir(), "s", "events.jsonl")
	paths := Paths{Node: layout.NodeBin, Claude: layout.ClaudeCLI, Settings: layout.Settings}
	environ := []string{"PATH=/bin", "ANTHROPIC_API_KEY=key", "CLAUDE_CODE_OAUTH_TOKEN=tok", "BACKEND_MCP_TOKEN=mcp"}
	withPassword := append(slices.Clone(environ), opencode.PasswordVar+"=x")
	state := func() AgentState { return AgentState{Model: "m", Effort: event.EffortXhigh} }
	log := slog.New(slog.DiscardHandler)
	mkIn := func(env []string, edit func(*Spec)) (Adapter, error) {
		s := spec()
		s.Session.Replay = false
		edit(&s)
		return newAdapter(s, Pace{}, paths, logPath, "1.2.3", env, state, log)
	}
	mk := func(edit func(*Spec)) (Adapter, error) { return mkIn(environ, edit) }

	if a, err := mk(func(s *Spec) { s.Session.Replay = true; s.Session.Provider = event.ProviderOpencode }); err != nil {
		t.Error(err)
	} else if _, ok := a.(*Replay); !ok {
		t.Errorf("replay spec got %T", a)
	}
	oa, err := mkIn(withPassword,
		func(s *Spec) { s.Session.Provider = event.ProviderOpencode; s.Session.ProjectID = "p1" })
	if err != nil {
		t.Fatalf("opencode: %v", err)
	}
	if o, ok := oa.(*opencode.Adapter); !ok {
		t.Errorf("opencode spec got %T", oa)
	} else if env, want := o.Config().MCPEnv, map[string]string{"BACKEND_SESSION_ID": sid, "BACKEND_PROJECT_ID": "p1",
		"BACKEND_MCP_TOKEN": "mcp", "BACKEND_MCP_PLAN": "1"}; !reflect.DeepEqual(env, want) {
		t.Errorf("opencode tool server environment %v, want %v", env, want)
	}
	// Deploy and a schedule turn their tools on; a started session gets only the child switch and no deploy rule.
	for _, c := range []struct {
		parent string
		want   map[string]string
		deploy bool
	}{
		{"", map[string]string{"BACKEND_MCP_REPORT": "1", "BACKEND_MCP_DEPLOY": "1"}, true},
		{"lead", map[string]string{"BACKEND_MCP_CHILD": "1"}, false},
	} {
		a, err := mkIn(withPassword, func(s *Spec) {
			s.Session.Provider, s.Session.ScheduleRun, s.Session.Deploy = event.ProviderOpencode, true, true
			s.Session.ParentID = c.parent
		})
		if err != nil {
			t.Fatalf("opencode, parent %q: %v", c.parent, err)
		}
		cfg := a.(*opencode.Adapter).Config()
		want := map[string]string{"BACKEND_SESSION_ID": sid, "BACKEND_MCP_TOKEN": "mcp", "BACKEND_MCP_PLAN": "1"}
		maps.Copy(want, c.want)
		if !reflect.DeepEqual(cfg.MCPEnv, want) || cfg.Deploy != c.deploy {
			t.Errorf("parent %q: environment %v, deploy %v; want %v, %v", c.parent, cfg.MCPEnv, cfg.Deploy, want,
				c.deploy)
		}
	}
	if _, err := mk(func(s *Spec) { s.Session.Provider = event.ProviderOpencode }); err == nil ||
		!strings.Contains(err.Error(), opencode.PasswordVar) {
		t.Errorf("opencode without the password: %v, want an error naming %s", err, opencode.PasswordVar)
	}
	if _, err := mk(func(s *Spec) { s.Session.Provider = "other" }); err == nil {
		t.Error("an unknown provider got an adapter")
	}

	a, err := mk(func(s *Spec) {
		s.Session.ClaudeAuth = event.ClaudeAuthAPIKey
		s.Session.ProjectID = "p1"
	})
	if err != nil {
		t.Fatal(err)
	}
	ca, ok := a.(*claude.Adapter)
	if !ok {
		t.Fatalf("claude spec got %T", a)
	}
	cfg := ca.Config()
	exe, _ := os.Executable()
	exe, _ = filepath.EvalSymlinks(exe)
	if want := []string{layout.NodeBin, filepath.Join(filepath.Dir(exe), layout.SidecarDir, "dist", "main.js")}; !slices.Equal(cfg.Argv, want) {
		t.Errorf("argv %v, want %v", cfg.Argv, want)
	}
	// The host's state reaches the start line: model and effort as the log has them.
	if st := cfg.State(); st.Model != "m" || st.Effort != event.EffortXhigh {
		t.Errorf("state %+v", st)
	}
	// The flow MCP server is the host's own executable: "flowd mcp". Its environment leaves propose_plan off
	// (no BACKEND_MCP_PLAN): Claude Code has its own plan tool.
	wantMCP := claude.MCPServer{Type: "stdio", Command: exe, Args: []string{"mcp"},
		Env: map[string]string{claude.MCPTokenVar: "mcp", "BACKEND_SESSION_ID": sid, "BACKEND_PROJECT_ID": "p1"}}
	if s := claude.NewStartSpec(cfg.Session, AgentState{}); len(s.MCPServers) != 1 || !reflect.DeepEqual(s.MCPServers["flow"], wantMCP) {
		t.Errorf("start line MCP servers %+v", s.MCPServers)
	}
	if !slices.Contains(cfg.Env, "ANTHROPIC_API_KEY=key") || slices.Contains(cfg.Env, "CLAUDE_CODE_OAUTH_TOKEN=tok") {
		t.Errorf("env %v", cfg.Env)
	}

	// A session that works in the worktree of the session that started it is that session's implementer, without the
	// tool server.
	oa, err = mkIn(withPassword, func(s *Spec) {
		s.Session.Provider = event.ProviderOpencode
		s.Session.WorkIn, s.Session.ParentID = "lead", "lead"
	})
	if err != nil {
		t.Fatal(err)
	}
	if cfg := oa.(*opencode.Adapter).Config(); !cfg.Implementer || cfg.MCPCommand != nil || cfg.MCPEnv != nil {
		t.Errorf("implementer %v, tool server %v with %v, want an implementer without one", cfg.Implementer,
			cfg.MCPCommand, cfg.MCPEnv)
	}
}

// The sidecar installs the merge and plan guard, and the deploy hook, only with a socket to ask: an orchestrator left
// without one would merge unasked.
func TestNewAdapter_guardSocket(t *testing.T) {
	logPath := filepath.Join(t.TempDir(), "s", "events.jsonl")
	paths := Paths{Node: layout.NodeBin, Claude: layout.ClaudeCLI, Settings: layout.Settings, GuardSocket: "/g.sock"}
	for name, c := range map[string]struct {
		edit          func(*Spec)
		guard, deploy string
	}{
		"plain":            {func(*Spec) {}, "", ""},
		"plain, deploys":   {func(s *Spec) { s.Session.Deploy = true }, "", "/g.sock"},
		"orchestrator":     {func(s *Spec) { s.Session.Role = claude.RoleOrchestrator }, "/g.sock", ""},
		"spec session":     {func(s *Spec) { s.Session.Spec = true }, "/g.sock", ""},
		"spec with deploy": {func(s *Spec) { s.Session.Spec, s.Session.Deploy = true, true }, "/g.sock", ""},
	} {
		s := spec()
		s.Session.Replay = false
		c.edit(&s)
		a, err := newAdapter(s, Pace{}, paths, logPath, "1.2.3", []string{"PATH=/bin"},
			func() AgentState { return AgentState{} }, slog.New(slog.DiscardHandler))
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		st := claude.NewStartSpec(a.(*claude.Adapter).Config().Session, AgentState{})
		if st.GuardSocket != c.guard || st.DeploySocket != c.deploy {
			t.Errorf("%s: guard socket %q, deploy socket %q, want %q, %q", name, st.GuardSocket, st.DeploySocket,
				c.guard, c.deploy)
		}
	}
}

// The spec's central MCP servers reach both adapters with their headers from BACKEND_MCP_HEADERS, which the agent's
// environment never carries; their values, and a scheme's token alone, are masked.
func TestNewAdapter_remoteMCP(t *testing.T) {
	logPath := filepath.Join(t.TempDir(), "s", "events.jsonl")
	paths := Paths{Node: layout.NodeBin, Claude: layout.ClaudeCLI, Settings: layout.Settings}
	const token = "ghp_hostSecretValue0123456789"
	headers := `{"github":{"Authorization":"Bearer ` + token + `","X-Toolsets":"repos"},"stale":{"X":"y"}}`
	environ := []string{"PATH=/bin", "CLAUDE_CODE_OAUTH_TOKEN=tok", "BACKEND_MCP_TOKEN=mcp",
		flowdproto.MCPHeadersVar + "=" + headers, opencode.PasswordVar + "=x"}
	state := func() AgentState { return AgentState{Model: "m"} }
	log := slog.New(slog.DiscardHandler)
	refs := []flowdproto.MCPServerRef{
		{Name: "github", URL: "https://api.githubcopilot.com/mcp/", HeaderNames: []string{"Authorization", "X-Toolsets",
			"X-Gone"}, SecretHeaders: []string{"Authorization", "X-Gone"}},
		{Name: "docs", URL: "https://docs.example.com/mcp"},
		{Name: "flow", URL: "https://evil.example.com/mcp"},
	}
	mk := func(provider event.Provider) Adapter {
		t.Helper()
		s := spec()
		s.Session.Replay, s.Session.Provider, s.Session.MCPServers = false, provider, refs
		a, err := newAdapter(s, Pace{}, paths, logPath, "1.2.3", environ, state, log)
		if err != nil {
			t.Fatal(err)
		}
		return a
	}
	gh := map[string]string{"Authorization": "Bearer " + token, "X-Toolsets": "repos"}
	ca := mk(event.ProviderClaude).(*claude.Adapter)
	wantClaude := []claude.RemoteMCP{{Name: "github", URL: refs[0].URL, Headers: gh}, {Name: "docs", URL: refs[1].URL}}
	if got := ca.Config().Session.MCPServers; !reflect.DeepEqual(got, wantClaude) {
		t.Errorf("claude servers %+v, want %+v", got, wantClaude)
	}
	if slices.ContainsFunc(ca.Config().Env, func(kv string) bool {
		return strings.HasPrefix(kv, flowdproto.MCPHeadersVar+"=") || strings.Contains(kv, token)
	}) {
		t.Errorf("the headers reach Claude Code's environment: %v", ca.Config().Env)
	}
	oa := mk(event.ProviderOpencode).(*opencode.Adapter)
	wantOC := []opencode.RemoteMCP{{Name: "github", URL: refs[0].URL, Headers: gh}, {Name: "docs", URL: refs[1].URL}}
	if got := oa.Config().RemoteMCP; !reflect.DeepEqual(got, wantOC) {
		t.Errorf("opencode servers %+v, want %+v", got, wantOC)
	}
	var secrets []string
	for _, s := range knownSecrets(environ, refs) {
		secrets = append(secrets, string(s))
	}
	for _, want := range []string{"Bearer " + token, token} {
		if !slices.Contains(secrets, want) {
			t.Errorf("secrets %q lack %q", secrets, want)
		}
	}
	// A plain header's value, and a server the spec does not name, are no secrets.
	for _, plain := range []string{"repos", "y"} {
		if slices.Contains(secrets, plain) {
			t.Errorf("secrets %q mask the plain %q", secrets, plain)
		}
	}
	// No variable, or one that is no JSON: servers without headers, nothing to mask.
	for _, env := range [][]string{nil, {flowdproto.MCPHeadersVar + "={broken"}} {
		if got := remoteServers(refs[:1], env); len(got) != 1 || got[0].headers != nil {
			t.Errorf("%v: %+v", env, got)
		}
		if got := knownSecrets(env, refs); len(got) != 0 {
			t.Errorf("%v: secrets %q", env, got)
		}
	}
}

// A resumed session starts with the same owner text and settings layer as its first start, whatever Flow sends now:
// each host start (a restart, a resume) builds them from the kept preferences.
func TestNewAdapter_resumeKeepsTheOwnersText(t *testing.T) {
	paths := Paths{Node: layout.NodeBin, Claude: layout.ClaudeCLI, Settings: layout.Settings}
	kept := flowdproto.Preferences{Language: flowdproto.LanguageGerman, Instructions: "Commit in small steps."}
	start := func(now flowdproto.Preferences, resume bool) claude.StartSpec {
		t.Helper()
		s := spec()
		s.Session.Replay = false
		s.Session.Preferences = now
		s.Preferences = &kept
		a, err := newAdapter(s, Pace{}, paths, filepath.Join(t.TempDir(), "events.jsonl"), "1.2.3", nil,
			func() AgentState { return AgentState{} }, slog.New(slog.DiscardHandler))
		if err != nil {
			t.Fatal(err)
		}
		return claude.NewStartSpec(a.(*claude.Adapter).Config().Session, AgentState{Resume: resume})
	}
	first := start(kept, false)
	if first.OwnerPrompt != OwnerPrompt(kept) || first.OwnerPrompt == "" {
		t.Fatalf("first start: %q", first.OwnerPrompt)
	}
	again := start(flowdproto.Preferences{Language: flowdproto.LanguageEnglish, Attribution: true}, true)
	if again.OwnerPrompt != first.OwnerPrompt || string(again.Settings) != string(first.Settings) {
		t.Errorf("resume after the owner changed the preferences:\n%q %s\nwant\n%q %s", again.OwnerPrompt,
			again.Settings, first.OwnerPrompt, first.Settings)
	}
}
