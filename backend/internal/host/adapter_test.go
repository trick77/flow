package host

import (
	"encoding/json"
	"log/slog"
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

// The spec picks the adapter: replay on request, the sidecar for claude, the bridge for opencode.
func TestNewAdapter_selection(t *testing.T) {
	logPath := filepath.Join(t.TempDir(), "s", "events.jsonl")
	paths := Paths{Node: layout.NodeBin, Claude: layout.ClaudeCLI, Settings: layout.Settings}
	environ := []string{"PATH=/bin", "ANTHROPIC_API_KEY=key", "CLAUDE_CODE_OAUTH_TOKEN=tok", "BACKEND_MCP_TOKEN=mcp"}
	stateCalls := 0
	state := func() AgentState {
		stateCalls++
		return AgentState{Model: "m", Effort: event.EffortXhigh}
	}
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
	// opencode takes its password from flowd, which writes it into the host unit's environment; building the
	// adapter must not ask for the state, since the host it would ask does not exist yet.
	before := stateCalls
	oa, err := mkIn(append(slices.Clone(environ), opencode.PasswordVar+"=x"),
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
	// Without a token in the host's environment the registration carries none.
	if oa, err := mkIn([]string{"PATH=/bin", opencode.PasswordVar + "=x"},
		func(s *Spec) { s.Session.Provider = event.ProviderOpencode }); err != nil {
		t.Fatalf("opencode without a token: %v", err)
	} else if o, ok := oa.(*opencode.Adapter); !ok {
		t.Errorf("opencode spec got %T", oa)
	} else if env, want := o.Config().MCPEnv, map[string]string{"BACKEND_SESSION_ID": sid,
		"BACKEND_MCP_PLAN": "1"}; !reflect.DeepEqual(env, want) {
		t.Errorf("opencode tool server environment without a token %v, want %v", env, want)
	}
	// A session a schedule started gets the report switch, under either provider.
	if oa, err := mkIn([]string{"PATH=/bin", opencode.PasswordVar + "=x"},
		func(s *Spec) { s.Session.Provider = event.ProviderOpencode; s.Session.ScheduleRun = true }); err != nil {
		t.Fatalf("opencode for a schedule: %v", err)
	} else if env, want := oa.(*opencode.Adapter).Config().MCPEnv, map[string]string{"BACKEND_SESSION_ID": sid,
		"BACKEND_MCP_PLAN": "1", "BACKEND_MCP_REPORT": "1"}; !reflect.DeepEqual(env, want) {
		t.Errorf("opencode tool server environment for a schedule %v, want %v", env, want)
	}
	if ca, err := mk(func(s *Spec) { s.Session.ScheduleRun = true }); err != nil {
		t.Fatalf("claude for a schedule: %v", err)
	} else if !ca.(*claude.Adapter).Config().Session.ScheduleRun {
		t.Error("claude session for a schedule has no report switch")
	}
	if n := stateCalls - before; n != 0 {
		t.Errorf("building the opencode adapter read the state %d times", n)
	}
	if _, err := mk(func(s *Spec) { s.Session.Provider = event.ProviderOpencode }); err == nil ||
		!strings.Contains(err.Error(), opencode.PasswordVar) {
		t.Errorf("opencode without the password: %v, want an error naming %s", err, opencode.PasswordVar)
	}
	if _, err := mk(func(s *Spec) { s.Session.Provider = "other" }); err == nil {
		t.Error("an unknown provider got an adapter")
	}

	a, err := mk(func(s *Spec) {
		s.Session.Record = true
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
	if cfg.RecordPath != filepath.Join(filepath.Dir(logPath), layout.SDKRecording) {
		t.Errorf("record path %q", cfg.RecordPath)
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
	if cfg.Dir != spec().Dir || cfg.Session.Cwd != spec().Dir || cfg.Session.ID != sid || cfg.Session.MCPToken != "mcp" ||
		cfg.Session.MCPCommand != exe || cfg.Session.ClaudeExecutable != layout.ClaudeCLI || cfg.Session.Version != "1.2.3" {
		t.Errorf("session %+v", cfg.Session)
	}
	if !slices.Contains(cfg.Env, "ANTHROPIC_API_KEY=key") || slices.Contains(cfg.Env, "CLAUDE_CODE_OAUTH_TOKEN=tok") {
		t.Errorf("env %v", cfg.Env)
	}
	a, _ = mk(func(*Spec) {})
	if a.(*claude.Adapter).Config().RecordPath != "" {
		t.Error("recording without the switch")
	}
	// The agent works where the spec's Cwd says (the session's one worktree), the sidecar too.
	wt := spec().Worktrees[0].Path
	a, _ = mk(func(s *Spec) { s.Cwd = wt })
	if cfg := a.(*claude.Adapter).Config(); cfg.Dir != wt || cfg.Session.Cwd != wt {
		t.Errorf("cwd %q: dir %q, session cwd %q", wt, cfg.Dir, cfg.Session.Cwd)
	}
	// The kept preferences reach the agent, never Flow's current ones in the spec's session part.
	if a.(*claude.Adapter).Config().Session.Attribution {
		t.Error("attribution on without kept preferences")
	}
	a, _ = mk(func(s *Spec) {
		s.Session.Preferences = flowdproto.Preferences{Attribution: true}
		s.Preferences = &flowdproto.Preferences{}
	})
	if a.(*claude.Adapter).Config().Session.Attribution {
		t.Error("Flow's current preferences won over the kept ones")
	}
	a, _ = mk(func(s *Spec) { s.Preferences = &flowdproto.Preferences{Attribution: true} })
	if !a.(*claude.Adapter).Config().Session.Attribution {
		t.Error("kept attribution did not reach the session")
	}
	// The OpenCode session gets the same kept preferences as its owner text, not Flow's current ones either.
	keptPrefs := flowdproto.Preferences{Language: flowdproto.LanguageGerman, Instructions: "Commit in small steps."}
	oa, err = mkIn(append(slices.Clone(environ), opencode.PasswordVar+"=x"), func(s *Spec) {
		s.Session.Provider = event.ProviderOpencode
		s.Session.Preferences = flowdproto.Preferences{Language: flowdproto.LanguageEnglish, Attribution: true}
		s.Preferences = &keptPrefs
	})
	if err != nil {
		t.Fatal(err)
	}
	if got := oa.(*opencode.Adapter).Config().OwnerPrompt; got != OwnerPrompt(keptPrefs) || got == "" {
		t.Errorf("owner text %q, want the kept preferences %q", got, OwnerPrompt(keptPrefs))
	}
	// The tool server runs from the current release's symlink: serve outlives this host and its release.
	if got := oa.(*opencode.Adapter).Config().MCPCommand; !slices.Equal(got, []string{"/opt/flow/bin/flowd", "mcp"}) {
		t.Errorf("mcp command %v", got)
	}
	// A session that works in another's worktree is that session's implementer, without the tool server.
	if oa.(*opencode.Adapter).Config().Implementer {
		t.Error("a session of its own is an implementer")
	}
	oa, err = mkIn(append(slices.Clone(environ), opencode.PasswordVar+"=x"), func(s *Spec) {
		s.Session.Provider = event.ProviderOpencode
		s.Session.WorkIn = "lead"
	})
	if err != nil {
		t.Fatal(err)
	}
	if cfg := oa.(*opencode.Adapter).Config(); !cfg.Implementer || cfg.Reviewer != "" || cfg.MCPCommand != nil ||
		cfg.MCPEnv != nil {
		t.Errorf("implementer %v, reviewer %q, tool server %v with %v, want an implementer without one", cfg.Implementer,
			cfg.Reviewer, cfg.MCPCommand, cfg.MCPEnv)
	}
	// One with a review role is its reviewer instead.
	oa, err = mkIn(append(slices.Clone(environ), opencode.PasswordVar+"=x"), func(s *Spec) {
		s.Session.Provider = event.ProviderOpencode
		s.Session.WorkIn = "lead"
		s.Session.ReviewRole = flowdproto.ReviewRolePlan
	})
	if err != nil {
		t.Fatal(err)
	}
	if cfg := oa.(*opencode.Adapter).Config(); cfg.Implementer || cfg.Reviewer != flowdproto.ReviewRolePlan ||
		cfg.MCPCommand != nil || cfg.MCPEnv != nil {
		t.Errorf("implementer %v, reviewer %q, tool server %v with %v, want only the plan reviewer without one",
			cfg.Implementer, cfg.Reviewer, cfg.MCPCommand, cfg.MCPEnv)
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

// The agent language reaches the agent once, as Flow's own instruction in the owner text: the settings layer
// carries no language key (Claude Code's would ask for code comments in that language too).
func TestNewAdapter_languageOnlyInTheOwnersText(t *testing.T) {
	paths := Paths{Node: layout.NodeBin, Claude: layout.ClaudeCLI, Settings: layout.Settings}
	s := spec()
	s.Session.Replay = false
	s.Preferences = &flowdproto.Preferences{Language: flowdproto.LanguageSwissGerman}
	a, err := newAdapter(s, Pace{}, paths, filepath.Join(t.TempDir(), "events.jsonl"), "1.2.3", nil,
		func() AgentState { return AgentState{} }, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	st := claude.NewStartSpec(a.(*claude.Adapter).Config().Session, AgentState{})
	var layer map[string]any
	if err := json.Unmarshal(st.Settings, &layer); err != nil {
		t.Fatal(err)
	}
	if _, ok := layer["language"]; ok || len(layer) != 4 || layer["sandbox"] == nil || layer["attribution"] == nil ||
		layer["crossSessionInbound"] != "refuse" || layer["remoteControlAtStartup"] != false {
		t.Errorf("settings %s, want the base keys and the attribution-off object only", st.Settings)
	}
	if !strings.Contains(st.OwnerPrompt, "Answer in Swiss Standard German") ||
		!strings.Contains(st.OwnerPrompt, "keeps the repository's language") {
		t.Errorf("owner text %q", st.OwnerPrompt)
	}
}

// The spec's role, composition and agents reach the Claude session as sent; a standard session has none of them.
func TestNewAdapter_roleAndAgents(t *testing.T) {
	paths := Paths{Node: layout.NodeBin, Claude: layout.ClaudeCLI, Settings: layout.Settings}
	mk := func(role, composition string, agents []flowdproto.AgentSpec) claude.Session {
		t.Helper()
		s := spec()
		s.Session.Replay = false
		s.Session.Role, s.Session.Composition, s.Session.Agents = role, composition, agents
		a, err := newAdapter(s, Pace{}, paths, filepath.Join(t.TempDir(), "events.jsonl"), "1.2.3", nil,
			func() AgentState { return AgentState{} }, slog.New(slog.DiscardHandler))
		if err != nil {
			t.Fatal(err)
		}
		return a.(*claude.Adapter).Config().Session
	}
	agents := []flowdproto.AgentSpec{{Name: "Explore", Model: "claude-sonnet-5-5", Effort: event.EffortMedium},
		{Name: "implementer", Model: "claude-opus-5-5", Effort: event.EffortMedium}}
	if got := mk(claude.RoleOrchestrator, "orchestrated-opencode", agents); got.Role != claude.RoleOrchestrator ||
		got.Composition != "orchestrated-opencode" || !slices.Equal(got.Agents, agents) {
		t.Errorf("orchestrator: role %q, composition %q, agents %+v", got.Role, got.Composition, got.Agents)
	}
	if got := mk("", "", nil); got.Role != "" || got.Composition != "" || got.Agents != nil {
		t.Errorf("standard: role %q, composition %q, agents %+v", got.Role, got.Composition, got.Agents)
	}
}

// A session from before the preferences were kept (flowd gave it the zero value) resumes with exactly one change:
// the settings layer turns the attribution off. No owner text is appended, whatever Flow's current preferences say.
func TestNewAdapter_sessionFromBefore(t *testing.T) {
	paths := Paths{Node: layout.NodeBin, Claude: layout.ClaudeCLI, Settings: layout.Settings}
	s := spec()
	s.Session.Replay = false
	s.Session.Preferences = flowdproto.Preferences{Attribution: true, Language: flowdproto.LanguageGerman,
		Instructions: "Commit in small steps."}
	s.Preferences = &flowdproto.Preferences{}
	a, err := newAdapter(s, Pace{}, paths, filepath.Join(t.TempDir(), "events.jsonl"), "1.2.3", nil,
		func() AgentState { return AgentState{} }, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	st := claude.NewStartSpec(a.(*claude.Adapter).Config().Session, AgentState{Resume: true})
	want := `{"attribution":{"commit":"","pr":"","sessionUrl":false},"crossSessionInbound":"refuse",` +
		`"remoteControlAtStartup":false,"sandbox":{"enabled":false}}`
	if string(st.Settings) != want {
		t.Errorf("settings %s, want %s", st.Settings, want)
	}
	if st.OwnerPrompt != "" {
		t.Errorf("owner text %q, want none", st.OwnerPrompt)
	}
}
