// Package claude is the session host's Claude adapter: it runs the Node sidecar (sidecar/, the Claude Agent SDK) as
// the host's child over stdio and supervises it. stdin carries the start line, then the commands of the kinds marked
// sidecar; stdout carries event drafts, which the host numbers and logs; stderr goes to the unit's journal, capped.
// The sidecar is started on the first message and again on the next message after it ended, resuming the session;
// whether to resume, the cost to continue from, model and modes come from the host's log, never from the sidecar.
// docs/processes.md (Claude sidecar, Claude SDK settings) and docs/architecture.md ("Failures") give the rules.
package claude

import (
	"encoding/json"
	"fmt"
	"strings"

	"github.com/trick77/flow/internal/adapterkit"
	"github.com/trick77/flow/internal/event"
	"github.com/trick77/flow/internal/flowdproto"
	"github.com/trick77/flow/internal/layout"
	"github.com/trick77/flow/internal/mcp"
)

// StartKind is the sidecar's own first command (sidecar/src/options.ts START_KIND); not a contract kind.
const StartKind = "sidecar.start"

// StartSpec is the data of the start line, sidecar/src/options.ts StartSpec.
type StartSpec struct {
	SessionID string `json:"sessionId"`
	// Resume: the provider has the session already; the sidecar then passes resume instead of sessionId.
	Resume  bool                 `json:"resume"`
	Cwd     string               `json:"cwd"`
	Mode    event.PermissionMode `json:"mode"`
	ModeCap event.PermissionMode `json:"modeCap,omitempty"`
	Model   string               `json:"model,omitempty"`
	// Effort: the session's effort; default (or absent) has the sidecar pass none, so Claude Code uses its own.
	Effort           event.Effort     `json:"effort,omitempty"`
	ClaudeAuth       event.ClaudeAuth `json:"claudeAuth,omitempty"`
	ClaudeExecutable string           `json:"claudeExecutable"`
	SettingsPath     string           `json:"settingsPath"`
	// Settings is the Flow settings layer of this session (SettingsLayer), passed to the SDK inline in place of
	// SettingsPath, which holds only BaseSettings.
	Settings   json.RawMessage      `json:"settings,omitempty"`
	MCPServers map[string]MCPServer `json:"mcpServers,omitempty"`
	// AdditionalDirectories are the worktrees outside Cwd (a repository added to a session that works in its first
	// one), so Claude Code's file tools reach them without asking.
	AdditionalDirectories []string `json:"additionalDirectories,omitempty"`
	// AppendSystemPrompt is Flow's note on the environment: the layout note (which directory holds which repository,
	// when Cwd is not the session's one worktree), then the flow MCP server's (mcpNote) when it is configured. Never
	// the owner's preferences.
	AppendSystemPrompt string `json:"appendSystemPrompt,omitempty"`
	// OwnerPrompt is the owner's preferences as text (host.OwnerPrompt), appended after AppendSystemPrompt.
	OwnerPrompt string `json:"ownerPrompt,omitempty"`
	// RolePrompt, Agents and SubagentPolicy are the session's role (Role): its text, the subagents it defines and
	// what any other subagent runs on. All absent for a standard session.
	RolePrompt     string           `json:"rolePrompt,omitempty"`
	Agents         map[string]Agent `json:"agents,omitempty"`
	SubagentPolicy *SubagentPolicy  `json:"subagentPolicy,omitempty"`
	// SpecSession: a spec session (Session.Spec); the sidecar denies the shell commands that commit, push, merge,
	// tag or open a pull request.
	SpecSession bool `json:"specSession,omitempty"`
	// Chat: a chat (Session.Chat): the sidecar's canUseTool decides every tool call and lets the agent write only
	// inside Cwd, so it reaches no note and no subagent (NewStartSpec); its only tool server is the flow one
	// serving the read-only chat tools (mcp.ChatVar).
	Chat bool `json:"chat,omitempty"`
	// FromSpec: a build from an approved spec (Session.FromSpec), which runs in auto, never in plan: the sidecar denies
	// EnterPlanMode and puts auto back when the SDK reports plan.
	FromSpec bool `json:"fromSpec,omitempty"`
	// ForkOf is the spec session whose conversation a forked build's first start forks (Session.ForkOf); only while
	// Resume is false. The sidecar resumes it with forkSession and SessionID as the fork's id.
	ForkOf string `json:"forkOf,omitempty"`
	// Version names the Flow release in CLAUDE_AGENT_SDK_CLIENT_APP=flow/<version>, which the sidecar sets from it;
	// CLAUDE_CODE_ENTRYPOINT=sdk-ts the sidecar always sets itself.
	Version string `json:"version,omitempty"`
	// PriorCostUSD is sent on a resume only: the SDK's cumulative total continues from the session's earlier cost.
	PriorCostUSD *float64 `json:"priorCostUsd,omitempty"`
	// PriorModelUsage likewise, for the SDK's cumulative usage per model; absent when it is not known.
	PriorModelUsage []event.ModelUsage `json:"priorModelUsage,omitempty"`
	// AttachmentsDir is where a message's attachments are, one file per attachment id (Session.AttachmentsDir).
	AttachmentsDir string `json:"attachmentsDir,omitempty"`
	// AdmitSocket is flowd's socket the Bash hook asks before a shell command runs (op admit); absent: no hook.
	AdmitSocket string `json:"admitSocket,omitempty"`
	// GuardSocket is the session host's own socket the Bash hook asks before a merge (op course_check), and a spec
	// session's ExitPlanMode hook whether the plan was checked (op plan_check); set for an orchestrator or spec session
	// (the host answers a spec session's merge check at once: its course has no review or gate), absent: no merge guard.
	GuardSocket string `json:"guardSocket,omitempty"`
	// DeploySocket is the same socket, which the deploy hook asks whether the session made the release it deploys (op
	// deploy_check); set for a session with the deploy tool and a course of its own, absent: Claude Code decides.
	DeploySocket string `json:"deploySocket,omitempty"`
}

// MCPServer is one MCP server: stdio (the SDK's McpStdioServerConfig: Command, Args, Env) or http
// (McpHttpServerConfig: URL, Headers).
type MCPServer struct {
	Type    string            `json:"type"`
	Command string            `json:"command,omitempty"`
	Args    []string          `json:"args,omitempty"`
	Env     map[string]string `json:"env,omitempty"`
	URL     string            `json:"url,omitempty"`
	Headers map[string]string `json:"headers,omitempty"`
}

// RemoteMCP is a central http MCP server of the session (SessionSpec.MCPServers), its headers opened.
type RemoteMCP struct {
	Name, URL string
	Headers   map[string]string
}

// Session is what stays fixed for one host: the spec's identity and the paths.
type Session struct {
	ID               string
	Cwd              string
	ClaudeAuth       event.ClaudeAuth
	ClaudeExecutable string
	SettingsPath     string
	Version          string
	// MCPCommand is the flowd binary serving "flowd mcp"; MCPToken identifies the session to it (MCPTokenVar).
	MCPCommand string
	MCPToken   string
	// ProjectID is the session's project, passed to the flow tool server (mcp.ProjectIDVar); empty: none.
	ProjectID string
	// Attribution keeps Claude Code's own attribution in commits and pull requests (the owner's preference as the
	// session started with it, flowdproto.Preferences); off by default.
	Attribution bool
	// OwnerPrompt is the owner's preferences as text (the agent language among them), the same at every start of
	// the session.
	OwnerPrompt string
	// Role is the session's role (empty: standard) and Agents the subagents it defines, as the spec sends them.
	Role   string
	Agents []flowdproto.AgentSpec
	// Spec: a spec session (SessionSpec.Spec): its role text and mock-writer (SpecRole), no commits.
	Spec bool
	// Chat: a chat (SessionSpec.Chat): no project, no worktrees, its own directory as Cwd, the work volume's
	// projects and Flow's docs as its reach (NewStartSpec).
	Chat bool
	// FromSpec: a session from an approved spec (SessionSpec.FromSpec): an orchestrator's text without planning.
	FromSpec bool
	// ScheduleRun: a schedule started the session (SessionSpec.ScheduleRun), so its tool server offers report_run.
	ScheduleRun bool
	// Deploy: a deploy server is registered and no session started this one (SessionSpec.Deploy), so its tool server
	// offers deploy.
	Deploy bool
	// Child: another session started this one (SessionSpec.ParentID), so its tool server offers none of the tools Flow
	// refuses it (mcp.ChildVar).
	Child bool
	// AttachmentsDir holds the session's image attachments by id (layout.AttachmentsDir); the sidecar reads a
	// message's attachments from there.
	AttachmentsDir string
	// AdmitSocket is layout.FlowdSocket, where the sidecar's Bash hook asks for the sandbox's load admission.
	AdmitSocket string
	// NoteDirs are the directories the flow note points at (layout.HistoryDir, layout.ChecksDir, and the scratch
	// directory beside the worktree the agent works in), those that exist: additional directories, so the read or
	// grep the note suggests, and a write of a mock, runs without a permission request.
	NoteDirs []string
	// GuardSocket is the host's own socket for the merge guard (StartSpec.GuardSocket); empty: none.
	GuardSocket string
	// DeploySocket is the host's own socket for the deploy hook (StartSpec.DeploySocket); empty: none.
	DeploySocket string
	// ForkOf: a build forked from this spec session (SessionSpec.ForkOf): its first start continues that conversation.
	// A standard build starts as the spec session does, for its prompt cache; an orchestrator keeps its own role.
	ForkOf string
	// Shared are the worktrees of the session this one works in (host.Spec.Shared), for the worktree note of a
	// session that logged none of its own.
	Shared []event.WorktreeAdded
	// MCPServers are the session's central http MCP servers, beside flow (never in a chat's start).
	MCPServers []RemoteMCP
}

// BaseSettings is the part of the Flow settings layer every session shares, also written to layout.Settings by flowd:
// Claude Code's own sandbox off, since the Flow sandbox is the boundary; messages from other sessions refused and
// Remote Control never started, since Flow is the only channel to a session: anything arriving or steering from
// elsewhere is invisible to the owner. docs/transport.md, "Sandbox layout".
const BaseSettings = `{"sandbox": {"enabled": false}, "crossSessionInbound": "refuse", "remoteControlAtStartup": false}`

// noAttribution empties both attribution texts and drops the claude.ai session link, what the type definitions say
// false means. All keys, since Claude Code 2.1.332 takes a text it finds unset from its default (and sessionUrl
// defaults to true); the object form, not false, since the type definitions say older versions reject a boolean.
var noAttribution = map[string]any{"commit": "", "pr": "", "sessionUrl": false}

// SettingsLayer is the Flow settings layer one session starts with: BaseSettings plus the attribution-off object
// unless the session's preferences keep the attribution. It is the flag-settings layer (the SDK's settings option),
// above the owner's user settings and a repository's project settings, below managed settings, so neither a synced
// config nor a repository can turn the attribution back on. The same at every start of the session: the
// preferences are kept from its first start. The agent language is not here: Claude Code's language key would ask
// for code comments in it too, so Flow's own instruction in the owner prompt is the only one (host.OwnerPrompt).
func SettingsLayer(s Session) json.RawMessage {
	layer := map[string]any{}
	if err := json.Unmarshal([]byte(BaseSettings), &layer); err != nil {
		panic(err) // a constant
	}
	if !s.Attribution {
		layer["attribution"] = noAttribution
	}
	b, err := json.Marshal(layer)
	if err != nil {
		panic(err) // strings, booleans and maps only
	}
	return b
}

// worktreeLayout is what the agent is told about its worktrees beyond its working directory: the ones outside cwd
// (to pass as additional directories) and a note naming every repository's directory. Neither when cwd is the
// session's one worktree. The note depends only on the worktrees, in their logged order, so it is the same at every
// start until a worktree is added.
func worktreeLayout(cwd string, wts []event.WorktreeAdded) (outside []string, note string) {
	if len(wts) == 0 || len(wts) == 1 && wts[0].Path == cwd {
		return nil, ""
	}
	var b strings.Builder
	b.WriteString("The session's repositories, each a git worktree in its own directory " +
		"(run git commands inside the repository's directory):\n")
	for _, w := range wts {
		if w.Path != cwd && !strings.HasPrefix(w.Path, cwd+"/") {
			outside = append(outside, w.Path)
		}
		fmt.Fprintf(&b, "- %s: %s, branch %s, based on %s\n", w.Path, w.Repo, w.Branch, w.BaseRef)
	}
	return outside, strings.TrimSuffix(b.String(), "\n")
}

// mcpNote tells the model about the flow MCP server. Claude Code defers MCP tools until the model searches for
// them, so the model must be told they exist. It depends only on MCPCommand, so it is the same at every start of
// every session.
const mcpNote = adapterkit.FlowNote

// NewStartSpec builds the start line's data. The flow MCP server's env is per session (its token, the session's id
// and project, mcp.SessionIDVar and mcp.ProjectIDVar); a chat's carries mcp.ChatVar instead of the project and every
// switch, so its server serves only the read-only chat tools and the chat gets no note. The system prompt note is
// the same for every session, and so is the tool list except end_session, which only an orchestrator gets
// (mcp.LeadVar), deploy, which a session gets while a deploy server is registered (mcp.DeployVar), report_run,
// which only a session a schedule started gets (mcp.ReportVar), and what a started session is refused
// (mcp.ChildVar). A session with deploy and no role text of an orchestrator gets the deploy rule appended.
func NewStartSpec(s Session, st adapterkit.AgentState) StartSpec {
	mode := st.Mode
	if mode == "" {
		mode = event.PermissionModePlan // the sidecar refuses a start without a mode
	}
	if s.Chat && mode == event.PermissionModePlan {
		// A chat writes its diagram's file and nothing else: plan would forbid the write. The sidecar's canUseTool
		// decides every call the chat makes (sidecar/src/session.ts).
		mode = event.PermissionModeAuto
	}
	spec := StartSpec{SessionID: s.ID, Resume: st.Resume, Cwd: s.Cwd, Mode: mode, ModeCap: st.ModeCap, Model: st.Model,
		Effort: st.Effort, ClaudeAuth: s.ClaudeAuth, ClaudeExecutable: s.ClaudeExecutable, SettingsPath: s.SettingsPath,
		Settings: SettingsLayer(s), OwnerPrompt: s.OwnerPrompt, Version: s.Version, AttachmentsDir: s.AttachmentsDir,
		AdmitSocket: s.AdmitSocket, GuardSocket: s.GuardSocket, DeploySocket: s.DeploySocket}
	if s.Chat {
		// A chat reads every project and Flow's docs and answers; it changes nothing outside its own directory and
		// starts nothing (the sidecar's canUseTool decides each call): the work volume's projects and the docs as its
		// tools' reach, its role text, no worktree note, no deploy rule, no notes and no subagents. It has a flow
		// tool server, but only the read-only chat one (mcp.ChatVar: flowd mcp then serves no other tool, and Flow
		// refuses a chat's id for every other request): never the project marker and never a switch whatever the
		// session carries, and the sessions' flow note is replaced by a line in its role.
		spec.AdditionalDirectories = []string{layout.Work, layout.FlowDocs}
		spec.RolePrompt, spec.Chat = ChatRole(), true
		if s.MCPCommand != "" {
			env := map[string]string{mcp.SessionIDVar: s.ID, mcp.ChatVar: "1"}
			if s.MCPToken != "" {
				env[MCPTokenVar] = s.MCPToken
			}
			spec.MCPServers = map[string]MCPServer{"flow": {Type: "stdio", Command: s.MCPCommand,
				Args: []string{"mcp"}, Env: env}}
		}
		if spec.ModeCap == event.PermissionModePlan {
			spec.ModeCap = "" // a plan cap would hold the chat in plan
		}
	} else {
		sessionSpec(&spec, s, st)
	}
	// A start that continues a conversation carries its totals — the cost and usage the provider reported for its
	// turns — whatever else the start takes: a chat's unit stops after every answer and each follow-up resumes, so
	// without them its turns would be metered without a cost. One place, after both branches above: none may skip
	// it. A fork's first start continues its spec session's conversation, and the SDK its totals (host.Spec.ForkBase).
	if st.Resume || spec.ForkOf != "" {
		c := st.PriorCostUSD // rounded by the host
		spec.PriorCostUSD = &c
		spec.PriorModelUsage = st.PriorModelUsage
	}
	return spec
}

// sessionSpec is what only a session gets (never a chat): the worktrees' directories and their note, the role text
// and subagents, the flow tool server with its note and rules, and a fork's continuation of its spec session.
func sessionSpec(spec *StartSpec, s Session, st adapterkit.AgentState) {
	wts := st.Worktrees
	if len(wts) == 0 {
		wts = s.Shared // working in another session's: its note
	}
	spec.AdditionalDirectories, spec.AppendSystemPrompt = worktreeLayout(s.Cwd, wts)
	spec.AdditionalDirectories = append(spec.AdditionalDirectories, s.NoteDirs...)
	spec.RolePrompt, spec.Agents, spec.SubagentPolicy = Role(s.Role, s.Agents, s.FromSpec)
	spec.FromSpec = s.FromSpec
	switch {
	case s.Spec:
		spec.RolePrompt, spec.Agents = SpecRole()
		spec.SpecSession = true
	case s.ForkOf != "" && s.Role == RoleOrchestrator:
		// An orchestrator's request can never hit the spec session's prompt cache: other role text, other subagents
		// in the Agent tool, end_session in the tool set. It keeps its own role text, subagents and policy at every
		// start, cold resume or not, and forks the conversation on its first start.
		if !st.Resume {
			spec.ForkOf = s.ForkOf
		}
	case s.ForkOf != "" && st.Resume && st.CacheCold:
		// A fork's resume whose cache cannot be warm any more (its last turn ended over adapterkit.CacheLife ago):
		// the whole conversation is read anew whatever the prompt, so it runs on a standard session's role text, as
		// any build does.
	case s.ForkOf != "":
		// A build forks its spec session for the conversation; on the same model, soon after, the prompt cache makes it
		// nearly free as well. The cache holds only for the same request prefix: model, tool list (the mock-writer is part of the Agent tool's text) and system
		// prompt (measured on SDK 0.3.341: one tool less, another role text or another cwd and the whole conversation
		// is read again; the permission mode may differ). So the fork keeps the spec session's role text and subagent
		// at its first start and at every resume while its own cache can be warm, as it keeps its cwd, worktree note
		// and preferences (flowd). Not the spec guard: the fork builds, its first message's note says the spec rules
		// are off, and the role text says such a note does.
		spec.RolePrompt, spec.Agents = SpecRole()
		if !st.Resume {
			spec.ForkOf = s.ForkOf
		}
	}
	if s.MCPCommand != "" {
		srv := MCPServer{Type: "stdio", Command: s.MCPCommand, Args: []string{"mcp"},
			Env: map[string]string{mcp.SessionIDVar: s.ID}}
		if s.ProjectID != "" {
			srv.Env[mcp.ProjectIDVar] = s.ProjectID
		}
		if s.MCPToken != "" {
			srv.Env[MCPTokenVar] = s.MCPToken
		}
		switch {
		case s.Child:
			srv.Env[mcp.ChildVar] = "1"
		case s.Role == RoleOrchestrator:
			srv.Env[mcp.LeadVar] = "1"
		case s.ScheduleRun:
			srv.Env[mcp.ReportVar] = "1"
		}
		// A spec session has the tool and the rule too, only so that a build forked from it reads its prompt cache:
		// the cache holds for the same tool list and system prompt alone. The server refuses a spec session's deploy.
		if s.Deploy && !s.Child {
			srv.Env[mcp.DeployVar] = "1"
		}
		spec.MCPServers = map[string]MCPServer{"flow": srv}
		if spec.AppendSystemPrompt != "" {
			spec.AppendSystemPrompt += "\n\n"
		}
		spec.AppendSystemPrompt += mcpNote
		// An orchestrator's role text carries the rule already.
		if srv.Env[mcp.DeployVar] != "" && s.Role != RoleOrchestrator {
			spec.AppendSystemPrompt += "\n\n" + adapterkit.DeployRule
		}
	}
	// The project's central servers, with or without flow; never under flow's name, which is Flow's own.
	for _, r := range s.MCPServers {
		if r.Name == "" || r.Name == "flow" {
			continue
		}
		if spec.MCPServers == nil {
			spec.MCPServers = map[string]MCPServer{}
		}
		spec.MCPServers[r.Name] = MCPServer{Type: "http", URL: r.URL, Headers: r.Headers}
	}
}

// startRole is the role text a start runs on, as the log names it: "spec", "orchestrator", "chat" or "standard".
func startRole(spec StartSpec, s Session) string {
	switch {
	case spec.Chat:
		return "chat"
	case spec.SpecSession:
		return "spec"
	case s.Role == RoleOrchestrator:
		return "orchestrator"
	case spec.RolePrompt != "":
		return "spec" // a standard fork on the spec session's role text
	}
	return "standard"
}

// StartLine is the start command as one stdin line, the first the sidecar reads.
func StartLine(id string, spec StartSpec) ([]byte, error) {
	data, err := json.Marshal(spec)
	if err != nil {
		return nil, err
	}
	b, err := json.Marshal(struct {
		V    int             `json:"v"`
		ID   string          `json:"id"`
		Kind string          `json:"kind"`
		Data json.RawMessage `json:"data"`
	}{event.Version, id, StartKind, data})
	return append(b, '\n'), err
}
