package host

import (
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/trick77/flow/internal/event"
	"github.com/trick77/flow/internal/flowdproto"
	"github.com/trick77/flow/internal/host/claude"
	"github.com/trick77/flow/internal/layout"
	"github.com/trick77/flow/internal/mcp"
	"github.com/trick77/flow/internal/opencode"
)

// Paths are the files the Claude adapter needs; empty Sidecar means the release's bundle beside this binary.
// GuardSocket is this host's own socket, which an orchestrator or spec session's sidecar asks before a merge, and a
// spec session's before ExitPlanMode; one that is offered the deploy tool asks it before a deploy (course.go).
// AdmitSocket is flowd's, asked before a shell command runs.
type Paths struct {
	Node, Sidecar, Claude, Settings, GuardSocket, AdmitSocket string
}

// newAdapter picks the session's adapter: the replay when the spec asks for it, else by provider.
func newAdapter(spec Spec, pace Pace, paths Paths, logPath, version string, environ []string,
	state func() AgentState, log *slog.Logger) (Adapter, error) {
	s := spec.Session
	if s.Replay {
		return NewDemoReplay(pace)
	}
	switch s.Provider {
	case event.ProviderClaude:
		return newClaudeAdapter(spec, paths, logPath, version, environ, state, log)
	case event.ProviderOpencode:
		return newOpenCodeAdapter(spec, logPath, environ, state, log)
	default:
		return nil, fmt.Errorf("host: unknown provider %q", s.Provider)
	}
}

// newClaudeAdapter builds the sidecar adapter: Claude Code behind the Node process.
func newClaudeAdapter(spec Spec, paths Paths, logPath, version string, environ []string,
	state func() AgentState, log *slog.Logger) (Adapter, error) {
	s := spec.Session
	exe, err := os.Executable()
	if err == nil {
		exe, err = filepath.EvalSymlinks(exe)
	}
	if err != nil {
		return nil, err
	}
	if paths.Sidecar == "" {
		paths.Sidecar = filepath.Join(filepath.Dir(exe), layout.SidecarDir)
	}
	env, ok := claude.Env(environ, s.ClaudeAuth)
	if !ok {
		log.Warn("no credential for the session's Claude mode; Claude Code will report itself signed out",
			"claude_auth", s.ClaudeAuth, "variable", claude.CredentialVar(s.ClaudeAuth))
	}
	prefs := spec.AgentPreferences()
	cfg := claude.Config{
		Argv: []string{paths.Node, filepath.Join(paths.Sidecar, "dist", "main.js")},
		Dir:  spec.AgentDir(),
		Env:  env,
		Session: claude.Session{ID: s.ID, Cwd: spec.AgentDir(), ClaudeAuth: s.ClaudeAuth, ClaudeExecutable: paths.Claude,
			SettingsPath: paths.Settings, Version: version, MCPCommand: exe, MCPToken: lookup(environ, claude.MCPTokenVar),
			ProjectID: s.ProjectID, Attribution: prefs.Attribution, OwnerPrompt: OwnerPrompt(prefs), Role: s.Role,
			Agents: s.Agents, Spec: s.Spec, Chat: s.Chat, FromSpec: s.FromSpec,
			ScheduleRun: s.ScheduleRun, Deploy: s.Deploy, Child: s.ParentID != "", AttachmentsDir: attachmentsDir(logPath),
			AdmitSocket: paths.AdmitSocket, NoteDirs: noteDirs(s.ProjectDir, spec.AgentDir()), ForkOf: s.ForkOf,
			Shared: sharedWorktrees(spec.Shared), MCPServers: claudeRemote(remoteServers(s.MCPServers, environ))},
		State: state,
		Log:   log,
	}
	if s.Record {
		cfg.RecordPath = filepath.Join(filepath.Dir(logPath), layout.SDKRecording)
	}
	if courseOn(spec) && !s.Replay {
		cfg.Session.GuardSocket = paths.GuardSocket
	}
	if deployAsks(spec) {
		cfg.Session.DeploySocket = paths.GuardSocket
	}
	return claude.New(cfg), nil
}

// newOpenCodeAdapter builds the adapter driving the sandbox's opencode serve. The password comes from flowd, which
// writes it into the host unit's EnvironmentFile: without it every call would be refused, so a host that starts
// without one fails here and says why instead of failing turn by turn.
func newOpenCodeAdapter(spec Spec, logPath string, environ []string, state func() AgentState,
	log *slog.Logger) (Adapter, error) {
	s := spec.Session
	password := lookup(environ, opencode.PasswordVar)
	if password == "" {
		return nil, errors.New("host: no " + opencode.PasswordVar + " in the environment")
	}
	prefs := spec.AgentPreferences()
	return opencode.New(opencode.Config{
		Client:      opencode.NewClient("http://127.0.0.1:"+strconv.Itoa(layout.OpenCodePort), password),
		Session:     s.ID,
		Dir:         spec.AgentDir(),
		Title:       s.Name,
		Model:       s.Model,
		Effort:      s.Effort,
		Mode:        s.Mode,
		ModeCap:     s.ModeCap,
		OwnerPrompt: OwnerPrompt(prefs),
		Implementer: s.Worker() && s.ReviewRole == "",
		Reviewer:    s.ReviewRole,
		// BinDir's symlink, not this host's resolved binary: serve outlives the host, and old releases are pruned.
		MCPCommand: []string{layout.BinDir + "/flowd", "mcp"},
		MCPEnv: mcpEnv(s.ID, s.ProjectID, lookup(environ, claude.MCPTokenVar),
			mcpSwitches{scheduleRun: s.ScheduleRun, deploy: s.Deploy, child: s.ParentID != ""}),
		Deploy:    s.Deploy && s.ParentID == "",
		RemoteMCP: openCodeRemote(remoteServers(s.MCPServers, environ)),
		// The host runs inside the sandbox beside opencode serve: both see the same files.
		AttachmentsDir: attachmentsDir(logPath),
		AdmitSocket:    layout.FlowdSocket,
		State: func() opencode.State {
			a := state()
			return opencode.State{Model: a.Model, Effort: a.Effort, Mode: a.Mode, ModeCap: a.ModeCap,
				CentralMCP: a.CentralMCP}
		},
		Log: log,
	}), nil
}

// sharedWorktrees are the worktrees of the session this one works in (Spec.Shared), as that one's log names them.
func sharedWorktrees(wts []flowdproto.WorktreeState) []event.WorktreeAdded {
	var out []event.WorktreeAdded
	for _, w := range wts {
		out = append(out, event.WorktreeAdded{Repo: w.Repo, Branch: w.Branch, Path: w.Path, BaseRef: w.BaseRef,
			BaseSHA: w.BaseSHA})
	}
	return out
}

// attachmentsDir is the session's attachments directory beside its event log (layout.AttachmentsDir for the default
// root), derived from the log so a host on another root finds its own.
func attachmentsDir(logPath string) string {
	return filepath.Join(filepath.Dir(logPath), filepath.Base(layout.AttachmentsDir("")))
}

// noteDirs are the directories the flow note names that are directories now: the project's (layout.HistoryDir,
// layout.ChecksDir) and the scratch directory beside the agent's worktree (scratchBeside). Claude Code is not handed
// a directory that is not there. The first archive makes the one, the first gate run the other; a host started later
// gets it. A chat gets none (no project: ValidProjectDir refuses its empty one, and NewStartSpec gives it the work
// and docs directories instead). OpenCode gets none: its default allows everything and Flow's rules add no ask
// for a path outside the working directory (opencode/modes.go); a write to the scratch directory was not measured.
func noteDirs(projectDir, cwd string) []string {
	if !layout.ValidProjectDir(projectDir) {
		return nil
	}
	dirs := []string{layout.HistoryDir(projectDir), layout.ChecksDir(projectDir)}
	if d := scratchBeside(projectDir, cwd); d != "" {
		dirs = append(dirs, d)
	}
	var out []string
	for _, d := range dirs {
		if fi, err := os.Stat(d); err == nil && fi.IsDir() {
			out = append(out, d)
		}
	}
	return out
}

// scratchBeside is the scratch directory (layout.SessionScratch) of the session directory cwd is a worktree of, the
// session's own or the one it works in: a write there is outside the working directory, so it must be an additional
// one or every mock would ask the owner. "" for an agent that works in the session directory itself, which has it
// below its working directory, and for any other path.
func scratchBeside(projectDir, cwd string) string {
	dir := path.Dir(path.Clean(cwd))
	if path.Dir(dir) != layout.SessionsRoot(projectDir) || !layout.ValidName(path.Base(dir)) {
		return ""
	}
	return layout.SessionScratch(projectDir, path.Base(dir))
}

// mcpSwitches are what of the session's spec turns tools of an OpenCode session's tool server on or off.
type mcpSwitches struct {
	scheduleRun, deploy, child bool
}

// mcpEnv names the session and, when it has one, its project to the flow tool server (mcp.SessionIDVar,
// mcp.ProjectIDVar), and hands it the session's MCP token when the host has one (claude.MCPTokenVar), with which it
// proves its session to flowd. It is the OpenCode session's only (the Claude start spec builds its own), so it turns
// on propose_plan (mcp.PlanVar); for a started session only the child switch (mcp.ChildVar), else report_run
// (mcp.ReportVar) for a session a schedule started and deploy (mcp.DeployVar) while a deploy server is registered.
func mcpEnv(sessionID, projectID, token string, sw mcpSwitches) map[string]string {
	env := map[string]string{mcp.SessionIDVar: sessionID, mcp.PlanVar: "1"}
	if sw.child {
		env[mcp.ChildVar] = "1"
	} else {
		if sw.scheduleRun {
			env[mcp.ReportVar] = "1"
		}
		if sw.deploy {
			env[mcp.DeployVar] = "1"
		}
	}
	if projectID != "" {
		env[mcp.ProjectIDVar] = projectID
	}
	if token != "" {
		env[claude.MCPTokenVar] = token
	}
	return env
}

// knownSecrets are the credentials in environ the host masks in content events: the non-empty values of the Claude
// credentials, the MCP token, the OpenCode password and the values of the headers the spec's central MCP servers
// mark secret (refs' SecretHeaders): a plain header's value (X-Toolsets: repos) is no secret, and masking it would
// blank every such word a tool prints. redact.Values ignores a value too short to mask. A value with an auth scheme
// ("Bearer <token>") adds the token alone too: a tool that prints the token prints it without the scheme.
func knownSecrets(environ []string, refs []flowdproto.MCPServerRef) [][]byte {
	var out [][]byte
	for _, name := range []string{claude.OAuthTokenVar, claude.APIKeyVar, claude.MCPTokenVar, opencode.PasswordVar} {
		if v := lookup(environ, name); v != "" {
			out = append(out, []byte(v))
		}
	}
	held := mcpHeaders(environ)
	for _, ref := range refs {
		for _, h := range ref.SecretHeaders {
			v, ok := held[ref.Name][h]
			if !ok || v == "" {
				continue
			}
			out = append(out, []byte(v))
			if _, token, ok := strings.Cut(strings.TrimSpace(v), " "); ok && strings.TrimSpace(token) != "" {
				out = append(out, []byte(strings.TrimSpace(token)))
			}
		}
	}
	return out
}

// mcpHeaders is flowdproto.MCPHeadersVar from environ: server name → header name → value; nil when unset or not
// JSON (flowd writes it, so that would be a broken unit file: the servers then go without headers).
func mcpHeaders(environ []string) map[string]map[string]string {
	raw := lookup(environ, flowdproto.MCPHeadersVar)
	if raw == "" {
		return nil
	}
	var out map[string]map[string]string
	if err := json.Unmarshal([]byte(raw), &out); err != nil {
		return nil
	}
	return out
}

// remoteMCP is a central http MCP server of the session as both adapters take it.
type remoteMCP struct {
	name, url string
	headers   map[string]string
}

// remoteServers are the spec's central MCP servers with their headers from environ, in the spec's order. A header the
// environment lacks (the server changed after the host's unit was written) is left out. flow, Flow's own server, is
// never one of them: the server refuses the name, and the adapters keep theirs whatever comes here.
func remoteServers(refs []flowdproto.MCPServerRef, environ []string) []remoteMCP {
	held := mcpHeaders(environ)
	var out []remoteMCP
	for _, ref := range refs {
		if ref.Name == "" || ref.Name == "flow" || ref.URL == "" {
			continue
		}
		r := remoteMCP{name: ref.Name, url: ref.URL}
		for _, h := range ref.HeaderNames {
			if v, ok := held[ref.Name][h]; ok {
				if r.headers == nil {
					r.headers = map[string]string{}
				}
				r.headers[h] = v
			}
		}
		out = append(out, r)
	}
	return out
}

func claudeRemote(rs []remoteMCP) []claude.RemoteMCP {
	var out []claude.RemoteMCP
	for _, r := range rs {
		out = append(out, claude.RemoteMCP{Name: r.name, URL: r.url, Headers: r.headers})
	}
	return out
}

func openCodeRemote(rs []remoteMCP) []opencode.RemoteMCP {
	var out []opencode.RemoteMCP
	for _, r := range rs {
		out = append(out, opencode.RemoteMCP{Name: r.name, URL: r.url, Headers: r.headers})
	}
	return out
}

func lookup(environ []string, name string) string {
	for _, kv := range environ {
		if len(kv) > len(name) && kv[len(name)] == '=' && kv[:len(name)] == name {
			return kv[len(name)+1:]
		}
	}
	return ""
}
