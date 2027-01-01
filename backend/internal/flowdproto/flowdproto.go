// Package flowdproto is the Flow↔flowd protocol: HTTP/1.1 with JSON bodies and server-sent events, Flow always the
// client, over the Incus bridge to the sandbox's flowd on Port. API is the one interface both ends implement: the
// HTTP client in Flow (flowd runtime area), flowd's core behind its HTTP server, and flowdfake for Flow's tests.
// docs/transport.md explains the rules; this file holds the wire names. The control stream (RouteControl,
// ControlRequest and its data types): flowd raises requests from flowd.sock and serves them, Flow decides them.
//
// Authentication: every request carries "Authorization: Bearer <token>", the sandbox's token Flow generated and
// pushed to /etc/flow/flowd.json through the Incus file API; it authenticates Flow to flowd, since anything on the
// sandbox network can reach flowd's port. Flow addresses flowd at the sandbox's fixed address, only while Incus
// reports it on the bridge; nothing flowd sends is trusted beyond the sandbox it came from.
//
// Versioning: both ends send HeaderProtocol. flowd serves the range [MinProtocol, Protocol] it reports in Hello;
// Flow refuses a flowd outside its own range with ErrProtocol and redeploys flowd. Within a protocol version a
// side only adds optional fields, new control kinds and new routes, and ignores unknown ones. Fields no build ever
// read may be removed without a new version (Hello's sandbox, arch, bootId, sessions, terminals went that way).
package flowdproto

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"iter"
	"net/http"
	"time"

	"github.com/trick77/flow/internal/apitypes"
	"github.com/trick77/flow/internal/event"
)

// Protocol versions this build speaks. 2: setup job ids carry the script's hash and an attempt
// (layout.SetupJobID), and RepoState names the script blob; a flowd of 1 refuses those ids.
const (
	Protocol    = 2
	MinProtocol = 2
)

// Port is flowd's listen port on the sandbox's bridge address.
const Port = 7433

// StreamHeartbeat is the interval of flowd's keepalive comments on the SSE routes; Flow takes a stream silent for a
// few of them as broken.
const StreamHeartbeat = 15 * time.Second

// HeaderProtocol carries the sender's protocol version on every request and response.
const HeaderProtocol = "Flow-Protocol"

// HeaderPortRefused marks flowd's own 404 on RoutePort for a port its scan does not list, so Flow tells it from an
// app's 404: flowd strips it from every app answer.
const HeaderPortRefused = "Flow-Port-Refused"

// PortPrefix starts RoutePort's paths: PortPrefix + <port> + the path below it.
const PortPrefix = "/v1/ports/"

// Routes, as net/http patterns. The SSE routes send "id: <seq>" on durable events (Events) or the request id
// (Control) and honour Last-Event-ID.
const (
	RouteHello          = "GET /v1/hello"
	RouteEnv            = "PUT /v1/env"
	RouteRepos          = "POST /v1/repos"
	RouteSessionPut     = "PUT /v1/sessions/{id}"
	RouteSessionGet     = "GET /v1/sessions/{id}"
	RouteSessionDelete  = "DELETE /v1/sessions/{id}"
	RouteCommands       = "POST /v1/sessions/{id}/commands"
	RouteEvents         = "GET /v1/sessions/{id}/events"
	RouteDiff           = "GET /v1/sessions/{id}/diff"
	RouteFiles          = "GET /v1/sessions/{id}/files/{path...}"
	RouteArchiveCheck   = "GET /v1/sessions/{id}/archive-check"
	RouteControl        = "GET /v1/control"
	RouteControlReply   = "POST /v1/control/{id}"
	RouteTerminalPut    = "PUT /v1/terminals/{id}"
	RouteTerminalAttach = "GET /v1/terminals/{id}/attach"
	RouteTerminalDelete = "DELETE /v1/terminals/{id}"
	RoutePort           = "/v1/ports/{port}/"
	RoutePorts          = "GET /v1/ports"
	RouteStats          = "GET /v1/stats"
	RouteJobPut         = "PUT /v1/jobs/{id}"
	RouteJobGet         = "GET /v1/jobs/{id}"
	RouteJobLog         = "GET /v1/jobs/{id}/log"
	RouteJanitor        = "POST /v1/janitor"
	RouteJournal        = "GET /v1/journal"
	RouteSecretPut      = "PUT /v1/sessions/{id}/secrets/{key}"
	RouteSecretDelete   = "DELETE /v1/sessions/{id}/secrets/{key}" //nolint:gosec // a route, not a credential
	RoutePreviewLogPut  = "PUT /v1/sessions/{id}/preview-log"
	RoutePreviewLogDrop = "DELETE /v1/sessions/{id}/preview-log"
	RouteFlakyTestsPut  = "PUT /v1/projects/{dir}/flaky-tests"
	RouteAttachmentPut  = "PUT /v1/sessions/{id}/attachments/{attachment}"
	RouteAttachmentGet  = "GET /v1/sessions/{id}/attachments/{attachment}"
	RouteSessionEnd     = "POST /v1/sessions/{id}/end"
	RouteSessionLogDrop = "DELETE /v1/sessions/{id}/log"
	RouteTaskOutput     = "GET /v1/sessions/{id}/tasks/{task}/output"
	RouteBranchRename   = "POST /v1/sessions/{id}/branch"
	RouteSpecFiles      = "POST /v1/sessions/{id}/spec-files"
	RouteEgress         = "GET /v1/egress"
)

// Errors, as the HTTP client maps flowd's error codes; test with errors.Is.
var (
	ErrNotFound     = errors.New("flowd: not found")
	ErrProtocol     = errors.New("flowd: protocol version outside this build's range")
	ErrUnauthorized = errors.New("flowd: token refused")
	ErrUnavailable  = errors.New("flowd: not reachable")
	// ErrNotPending: a reply to a request that is not open in the session.
	ErrNotPending = errors.New("flowd: request not pending")
	// ErrRepoBroken: a main checkout exists but is not usable, and flowd will not remove it because it may hold work
	// (local branches, worktrees, unknown files). It needs the owner's look.
	ErrRepoBroken = errors.New("flowd: main checkout broken")
	// ErrInvalid: flowd or the host refused a request as malformed (CodeInvalid), e.g. a message whose event cannot be
	// written.
	ErrInvalid = errors.New("flowd: invalid request")
	// ErrNotImplemented: flowd cannot do this yet (CodeNotImplemented), e.g. a job kind it does not run.
	ErrNotImplemented = errors.New("flowd: not implemented")
	// ErrProviderUnavailable: the session's provider cannot run in this sandbox now (CodeProviderUnavailable), e.g.
	// OpenCode without a stored provider key. Flow offers such a session only where it can run, so this is the answer
	// to a request that outran that.
	ErrProviderUnavailable = errors.New("flowd: provider unavailable in this sandbox")
	// ErrCleanupIncomplete: an archive (StopSession with remove) stopped the host, but the session's leftovers
	// (containers, worktrees, branches, its directory) are not all removed (CodeCleanupIncomplete). Safe to retry.
	// DropSessionLog answers it too while the archive is not finished (host running, claim still held).
	ErrCleanupIncomplete = errors.New("flowd: host stopped, session cleanup incomplete")
	// ErrWorkFull: the work volume has too little free space for a session host, which ends when it cannot write its
	// log (CodeWorkFull). Nothing was started.
	ErrWorkFull = errors.New("flowd: work volume full")
)

// CleanupError is ErrCleanupIncomplete with its cause as one chain: errors.Is matches ErrCleanupIncomplete and
// whatever Err matches. A single Unwrap, never Unwrap() []error: a multi-unwrap error reads as a join of independent
// failures, and this is one (Err may itself join the steps that failed).
type CleanupError struct{ Err error }

func (e *CleanupError) Error() string {
	if e.Err == nil {
		return ErrCleanupIncomplete.Error()
	}
	return ErrCleanupIncomplete.Error() + ": " + e.Err.Error()
}

// Is reports ErrCleanupIncomplete; the cause is reached through Unwrap.
func (e *CleanupError) Is(target error) bool { return target == ErrCleanupIncomplete }

func (e *CleanupError) Unwrap() error { return e.Err }

// ErrorBody is every non-2xx response body; Code is one of the Code* constants.
type ErrorBody struct {
	Code   string `json:"code"`
	Detail string `json:"detail,omitempty"`
}

// Error codes flowd answers with.
const (
	CodeNotFound     = "not_found"
	CodeProtocol     = "protocol"
	CodeUnauthorized = "unauthorized"
	CodeInvalid      = "invalid"
	CodeBusy         = "busy"
	CodeInternal     = "internal"
	CodeNotPending   = "not_pending"
	CodeRepoBroken   = "repo_broken"
	// CodeNotImplemented: a feature this flowd does not have yet. No provider falls under it: a session of a provider
	// that cannot run here is CodeProviderUnavailable.
	CodeNotImplemented = "not_implemented"
	// CodeProviderUnavailable: the session's provider cannot run in this sandbox now, e.g. OpenCode without a
	// provider key, which it has no model to run.
	CodeProviderUnavailable = "provider_unavailable"
	// CodeCleanupIncomplete: the host is stopped, the session's leftovers are not all removed; safe to retry.
	CodeCleanupIncomplete = "cleanup_incomplete"
	// CodeWorkFull: the work volume has too little free space to start a session host.
	CodeWorkFull = "work_full"
)

// UnitState is a systemd unit's state as flowd sees it.
type UnitState string

// UnitState values.
const (
	UnitActive     UnitState = "active"
	UnitActivating UnitState = "activating"
	UnitInactive   UnitState = "inactive"
	UnitFailed     UnitState = "failed"
	UnitMissing    UnitState = "missing"
)

// Running reports whether the unit is up or coming up: a starting one is not stopped.
func (u UnitState) Running() bool {
	return u == UnitActive || u == UnitActivating
}

// Hello is flowd's self-description, the first call after every (re)connect.
type Hello struct {
	Protocol    int    `json:"protocol"`
	MinProtocol int    `json:"minProtocol"`
	Version     string `json:"version"`
	// Release is the release directory flowd runs from (layout.Release): its version plus a hash of the delivered
	// flowd and sidecar bundle, so it names one build even when two builds report the same Version. Flow delivers
	// again when it differs from the release it would deliver; empty from a flowd older than the field.
	Release string `json:"release,omitempty"`
	// EnvRevision is the last Env applied, 0 after a flowd restart: flowd then answers a unit start busy until Flow
	// pushes again (its bring-up after the busy answer does).
	EnvRevision int64 `json:"envRevision"`
	// ClaudeSignedIn: the home volume holds a Claude login. flowd checks the file's presence, never reads it.
	ClaudeSignedIn bool `json:"claudeSignedIn"`
	// Harnesses: the agent CLIs' versions the sandbox's image pins (its inventory), by harness id; empty from a flowd
	// older than the field or an image without an inventory.
	Harnesses map[string]string `json:"harnesses,omitempty"`
}

// Env is everything sandbox-wide that flowd delivers to git, gh and the agents: the one place credentials enter a
// sandbox, and the list of the installation's projects. A push replaces the whole set; flowd ignores a Revision not
// above the one it has. Nothing here that rotates reaches a process environment: the GitHub token is served to git by
// the credential helper on every use and written to gh's hosts.yml (layout.GHHosts) atomically on every push.
type Env struct {
	Revision int64  `json:"revision"`
	GitName  string `json:"gitName"`
	GitEmail string `json:"gitEmail"`
	// GitHubToken is the GitHub App user token (8 hours). Empty: not connected, or the refresh token is no longer
	// valid; git and gh then fail with GitHubState's reason instead of hanging.
	GitHubToken          string    `json:"githubToken,omitempty"`
	GitHubTokenExpiresAt time.Time `json:"githubTokenExpiresAt,omitzero"`
	// GitHubState is connected, expired (Flow could not renew in time) or disconnected (not connected, or reconnect
	// needed). Flow renews the token about 15 minutes before it ends and pushes the new one at once: GitHub
	// invalidates the old token with the refresh, so flowd's copy is always the one current token.
	GitHubState string `json:"githubState"`
	// GitHubLogin is the account the token acts as (gh's hosts.yml names it).
	GitHubLogin string `json:"githubLogin,omitempty"`
	// ClaudeOAuthToken reaches only the hosts of sessions with ClaudeAuth subscription_token, as
	// CLAUDE_CODE_OAUTH_TOKEN; AnthropicAPIKey only those with api_key, as ANTHROPIC_API_KEY. A subscription_login
	// session gets neither. Claude Code prefers an API key over a token over a stored login, so setting more than
	// the chosen one would silently switch who pays.
	ClaudeOAuthToken string `json:"claudeOAuthToken,omitempty"`
	AnthropicAPIKey  string `json:"anthropicApiKey,omitempty"`
	// ProviderKeys maps OpenCode provider environment variable names (OPENROUTER_API_KEY, ...) to values, for the
	// opencode serve unit.
	ProviderKeys map[string]string `json:"providerKeys,omitempty"`
	// Projects is every project of this Flow installation with its repositories, for the flow tool server's
	// list_projects (layout.ProjectsFile). Names only: no credential, and nothing a sandbox could not learn through gh.
	// Nil means this push says nothing about the projects: flowd keeps the list it holds and leaves the file as it
	// is. Flow sends every project, none marked Current. An empty, non-nil list says there is no project: omitzero
	// sends it as [] (omitempty would drop it), and flowd rewrites the file to list none.
	Projects []ProjectRef `json:"projects,omitzero"`
	// Preview is where the owner reaches a session's previews, for the flow tool server's preview tool
	// (layout.PreviewFile). Nil means previews are off: flowd removes the file. A flowd from before the field ignores
	// it, and its absence from an older Flow reads as off.
	Preview *Preview `json:"preview,omitempty"`
	// Egress routes the sandbox's internet traffic through Flow's proxy (BACKEND_EGRESS_PROXY); nil: off. flowd keeps
	// the last one on /run, so a flowd restart re-engages without waiting for a push.
	Egress *Egress `json:"egress,omitempty"`
	// MCPHeaders are the headers of every central MCP server (server name → header name → value), opened. They reach a
	// session's host only for the servers its spec names (SessionSpec.MCPServers), through the unit's EnvironmentFile
	// as MCPHeadersVar, so spec.json, which is on disk, carries their names alone. Nil, as for Projects, means this
	// push says nothing about them (Flow could not read them): flowd keeps the set it holds. An empty, non-nil map says
	// there is no server: omitzero sends it as {}, and flowd drops what it held.
	MCPHeaders map[string]map[string]string `json:"mcpHeaders,omitzero"`
}

// MCPHeadersVar carries a session's MCP server headers to its host: a JSON object, server name → header name →
// value, of the servers in its spec only. The host reads it and hands it to no agent process.
const MCPHeadersVar = "BACKEND_MCP_HEADERS"

// MCPServerRef is a central http MCP server a session gets next to flow: its headers by name only, their values
// travel in Env.MCPHeaders.
type MCPServerRef struct {
	Name        string   `json:"name"`
	URL         string   `json:"url"`
	HeaderNames []string `json:"headerNames,omitempty"`
	// SecretHeaders names the headers the owner marked sensitive, a subset of HeaderNames: the host masks only their
	// values in events, a plain one (X-Toolsets: repos) would otherwise mask every "repos" a tool prints.
	SecretHeaders []string `json:"secretHeaders,omitempty"`
}

// Egress is what flowd needs to route the sandbox through Flow: the proxy (host:port, reached from the sandbox) and
// the sandbox's own address (flowd's DNS listens there).
type Egress struct {
	Proxy   string `json:"proxy"`
	Address string `json:"address"`
}

// EgressStatus is flowd's side of the sandbox's way out, for Flow's status check.
type EgressStatus struct {
	// Wanted: Flow pushed egress on (or flowd restored it); Engaged: flowd's DNS, interception and rules run and the
	// sandbox's resolvers point at flowd. Wanted but not engaged: the probe through Flow's proxy failed (Error) and
	// flowd retries, leaving the sandbox as it was.
	Wanted  bool   `json:"wanted"`
	Engaged bool   `json:"engaged"`
	Proxy   string `json:"proxy,omitempty"`
	Error   string `json:"error,omitempty"`
	// DNS, Interceptor: flowd's resolver and redirect listener run.
	DNS         bool `json:"dns"`
	Interceptor bool `json:"interceptor"`
	// Direct is what a direct connection from the sandbox to DirectTarget did: refused (a reject or reset came back:
	// the host's lock holds), reached (it does not), or unknown (no answer in time).
	Direct       string `json:"direct"`
	DirectTarget string `json:"directTarget"`
	// Names is how many names hold a fake address.
	Names int `json:"names"`
}

// Direct outcomes in EgressStatus.
const (
	DirectRefused = "refused"
	DirectReached = "reached"
	DirectUnknown = "unknown"
)

// Preview is the scheme, domain and port of every preview address, scheme://preview-<short>-<port>.<domain>[:Port].
type Preview struct {
	Scheme string `json:"scheme"`
	Domain string `json:"domain"`
	// Port is Flow's own listen port in dev mode, 0 behind the proxy's default port.
	Port int `json:"port"`
}

// ProjectRef is one project in Env.Projects.
type ProjectRef struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	// Current marks the calling session's project: Flow never sets it, flowd mcp does when it serves the list.
	Current bool      `json:"current,omitempty"`
	Repos   []RepoRef `json:"repos"`
}

// RepoRef is one repository of a ProjectRef.
type RepoRef struct {
	FullName      string `json:"fullName"` // owner/name
	DefaultBranch string `json:"defaultBranch"`
}

// GitHub states in Env.
const (
	GitHubConnected    = "connected"
	GitHubExpired      = "expired"
	GitHubDisconnected = "disconnected"
)

// RepoSpec asks for a main checkout (layout.Checkout), cloned or fetched.
type RepoSpec struct {
	Repo string `json:"repo"` // owner/name
	// DefaultBranch is where the setup script is read (origin/<DefaultBranch>); empty: refs/remotes/origin/HEAD.
	DefaultBranch string `json:"defaultBranch"`
	// ProjectDir is the project's directory (layout.ProjectDir); flowd refuses an empty or invalid one.
	ProjectDir string `json:"projectDir,omitempty"`
}

// RepoState is a main checkout after EnsureRepo.
type RepoState struct {
	Repo string `json:"repo"`
	Path string `json:"path"`
	// SetupBlob is the git blob of .flow/setup.sh at origin/<default> after the fetch ("" none: no file, or a link at
	// it or at .flow, or a mode other than 100644/100755). Read from the fetched branch, never the working tree, which
	// the agent may have changed.
	SetupBlob string `json:"setupBlob,omitempty"`
	// FetchError is why the fetch of an existing checkout failed (GitHub away, an expired token): the checkout is
	// used as it was, SetupBlob read from its last fetch. "" when the fetch worked or a clone ran.
	FetchError string `json:"fetchError,omitempty"`
}

// Limits bound one unit (MemoryMax, CPUQuota, TasksMax; MemorySwapMax=0 and OOMPolicy=continue always, so the
// kernel kills the one process past MemoryMax and the unit lives on). Zero leaves a bound unset.
type Limits struct {
	MemoryMaxBytes  int64 `json:"memoryMaxBytes"`
	CPUQuotaPercent int   `json:"cpuQuotaPercent"`
	TasksMax        int   `json:"tasksMax,omitempty"`
}

// WorktreeSpec asks for a worktree of Repo on Branch, cut from BaseRef (origin/<default branch>) after a fetch.
// RenamedFrom is the branch flowd made it on (flow/<name>) once RenameBranch renamed it to Branch, "" before: a
// spec flowd lost or set aside rebuilds the worktree's ownership from it, or an archive would keep the renamed
// branch as another's.
type WorktreeSpec struct {
	Repo        string `json:"repo"`
	Branch      string `json:"branch"`
	BaseRef     string `json:"baseRef"`
	RenamedFrom string `json:"renamedFrom,omitempty"`
}

// WorktreeState is a created worktree. RenamedFrom is the branch flowd made the worktree on (flow/<name>) once
// RenameBranch renamed it to Branch; "" while it was never renamed.
type WorktreeState struct {
	Repo        string `json:"repo"`
	Branch      string `json:"branch"`
	Path        string `json:"path"`
	BaseRef     string `json:"baseRef"`
	BaseSHA     string `json:"baseSha"`
	RenamedFrom string `json:"renamedFrom,omitempty"`
}

// BranchRename asks flowd to rename a session's branch From to To in its worktrees (API.RenameBranch).
type BranchRename struct {
	From string `json:"from"`
	To   string `json:"to"`
}

// SpecFilesCopy names the spec session whose mocks (layout.SessionMocks) a session takes over (API.CopySpecFiles).
type SpecFilesCopy struct {
	Spec string `json:"spec"`
}

// BranchRenamed is the branch each worktree of the session is on after a RenameBranch, renamed or not.
type BranchRenamed struct {
	Worktrees []WorktreeBranch `json:"worktrees"`
}

// WorktreeBranch is a worktree's branch; Path as in WorktreeState.
type WorktreeBranch struct {
	Repo   string `json:"repo"`
	Path   string `json:"path"`
	Branch string `json:"branch"`
}

// SessionSpec asks flowd to make sure a session's host unit runs. Idempotent: a running host with the same ID is
// left as it is (settings changes go as commands); a stopped one is started with resume.
type SessionSpec struct {
	ID string `json:"id"`
	// ProjectID is the session's project, for the flow tool server (it marks that project current); absent from a
	// Flow before it.
	ProjectID string `json:"projectId,omitempty"`
	Name      string `json:"name"` // directory under layout.SessionsRoot(ProjectDir)
	// ProjectDir is the session's project directory (layout.ProjectDir); flowd refuses an empty or invalid one.
	ProjectDir        string               `json:"projectDir,omitempty"`
	Provider          event.Provider       `json:"provider"`
	ClaudeAuth        event.ClaudeAuth     `json:"claudeAuth,omitempty"`
	Model             string               `json:"model"`
	Effort            event.Effort         `json:"effort,omitempty"` // absent: default (a Flow before efforts)
	Mode              event.PermissionMode `json:"mode"`
	ModeCap           event.PermissionMode `json:"modeCap,omitempty"`
	ProviderSessionID string               `json:"providerSessionId,omitempty"`
	Worktrees         []WorktreeSpec       `json:"worktrees"`
	Limits            Limits               `json:"limits"`
	// ParentID is set for a started session; flowd passes it to the MCP server's session table.
	ParentID string `json:"parentId,omitempty"`
	// Role is the session's role (empty: standard) and Agents the subagents it defines. Both are sent on every start
	// (a row fact and the catalog), so flowd keeps nothing of them.
	Role   string      `json:"role,omitempty"`
	Agents []AgentSpec `json:"agents,omitempty"`
	// Spec is set for a spec session (kind spec): it writes a checked plan and mocks, never commits. A row fact,
	// sent on every start.
	Spec bool `json:"spec,omitempty"`
	// FromSpec is set for a build session started from an approved spec session (its row's from_spec, which
	// outlives the spec's delete); sent on every start. Its first message carries the plan (event.MessageSpec), whatever flowd does with this.
	FromSpec bool `json:"fromSpec,omitempty"`
	// Chat is set for a chat: a question-and-answer thread across all projects with no project of its own. It has no
	// project (ProjectDir stays empty, which only a chat may), no worktrees, no branch, no claim, no .scratch, and
	// leaves no .history file; its directory is layout.ChatDir(ID), its working directory. A row fact, sent on every
	// start.
	Chat bool `json:"chat,omitempty"`
	// SpecID is that spec session's id (empty: none). flowd copies its mocks (layout.SessionMocks, in
	// its scratch directory) into this session's, once (host.Spec.SpecFiles).
	SpecID string `json:"specId,omitempty"`
	// Composition is the id of the fixed composition an orchestrator session runs (empty: none), and WorkIn the id of
	// the session in whose worktrees this one works, without any of its own (empty: in its own). No
	// flowd that would ignore WorkIn ever gets one: the server's bring-up delivers its own flowd to a sandbox whose
	// Hello.Release differs and hands the connection out only once that release answers (sandboxes.Manager.greet).
	Composition string `json:"composition,omitempty"`
	WorkIn      string `json:"workIn,omitempty"`
	// ReviewRole is set for a session that reviews for the session WorkIn (ReviewRolePlan); empty for any other.
	ReviewRole string `json:"reviewRole,omitempty"`
	// ForkOf is set for a build forked from its spec session (WorkIn and SpecID name it too): the agent's first start
	// forks the spec session's conversation, with the spec session's role text, preferences and worktree note, so its
	// requests begin with the spec session's prefix and read its prompt cache. A row fact, sent on every start.
	ForkOf string `json:"forkOf,omitempty"`
	// ScheduleRun is set for a session a schedule started: its flow tool server offers report_run. A row fact, sent
	// on every start.
	ScheduleRun bool `json:"scheduleRun,omitempty"`
	// Deploy is set for a session no session started while a deploy server is registered: its flow tool server offers
	// deploy. Read at each start.
	Deploy bool `json:"deploy,omitempty"`
	// DeployTarget is set with Deploy when the session's project has a target on a registered deploy server and the
	// session is no spec session: only then does the host take the owner's go through deploy (Course.deployable).
	// Read when Flow builds the spec, which the host takes at its start: a target added or gone later counts from the
	// host's next start. An older host ignores it and goes by Deploy alone.
	DeployTarget bool `json:"deployTarget,omitempty"`
	// MCPServers are the central http MCP servers active in the session's project, by name, for a session no session
	// started; read at each start.
	MCPServers []MCPServerRef `json:"mcpServers,omitempty"`
	// Replay plays the recorded demo turn for every message instead of starting the provider's agent: tests and
	// demos (BACKEND_SESSION_REPLAY), whichever provider the session names. Provider decides the adapter otherwise:
	// the Claude sidecar, or the OpenCode adapter over the sandbox's opencode serve.
	Replay bool `json:"replay,omitempty"`
	// Record has the Claude sidecar append every raw SDK message beside the session's log (layout.SDKRecording),
	// for contract fixtures from real runs. Off by default; read at each host start.
	Record bool `json:"record,omitempty"`
	// ResumeReason goes into the session.resumed of a host this call starts (empty: message). sandbox_start starts
	// it only to log a turn a sandbox stop cut off as lost, command only to take a held command (stop, reply, queue
	// removal, settings): either way the host leaves queued messages queued.
	ResumeReason event.ResumeReason `json:"resumeReason,omitempty"`
	// Preferences are the owner's as the profile has them now. flowd keeps the ones of the session's first start
	// (host.Spec.Preferences) and ignores later ones: a session keeps what it started with.
	Preferences Preferences `json:"preferences,omitzero"`
	// Settings are the settings changes the owner made while the host was down, oldest first. A host this call
	// starts applies each as its settings.set command ID would, after reading its log, so the agent starts with them;
	// one whose log already holds an ID skips that one. A running host ignores them: Flow sends them as those
	// commands, as it does after a start for a host that could not log them.
	Settings []HeldSettings `json:"settings,omitempty"`
}

// Worker reports whether the session works in the worktrees of the session that started it (an implementer or a
// review session); a build forked from its spec session works in that one's too, started by the owner.
func (s SessionSpec) Worker() bool { return s.WorkIn != "" && s.ParentID == s.WorkIn }

// HeldSettings is a settings change waiting for the host's start, under the command id it is logged with.
type HeldSettings struct {
	ID  string            `json:"id"`
	Set event.SettingsSet `json:"set"`
}

// AgentSpec is a subagent the session's role defines, by the name the agent calls it. Model and effort are Flow's
// choice; the text and tools are the host's.
type AgentSpec struct {
	Name   string       `json:"name"`
	Model  string       `json:"model"`
	Effort event.Effort `json:"effort,omitempty"`
}

// Preferences are the owner's agent preferences from the profile, the same for every agent type; each adapter turns
// them into its agent's settings. The zero value is the default.
type Preferences struct {
	// Attribution: the agent adds its own attribution to commits and pull requests (Claude Code's Co-Authored-By
	// trailer and PR line). Off by default.
	Attribution bool `json:"attribution,omitempty"`
	// Language the agent talks to the owner in: en, de or de-CH (German as written in Switzerland). Empty: no
	// preference, the agent answers in the language of the request.
	Language string `json:"language,omitempty"`
	// Instructions are the owner's standing instructions for every session, as the owner wrote them (one text, line
	// breaks allowed, at most 4000 bytes; empty: none).
	Instructions string `json:"instructions,omitempty"`
}

// Preference languages (Preferences.Language).
const (
	LanguageEnglish     = "en"
	LanguageGerman      = "de"
	LanguageSwissGerman = "de-CH"
)

// SessionState is a session's host as flowd sees it.
type SessionState struct {
	ID        string              `json:"id"`
	Unit      UnitState           `json:"unit"`
	LastSeq   int64               `json:"lastSeq"`
	Status    event.SessionStatus `json:"status"`
	Dir       string              `json:"dir"`
	Worktrees []WorktreeState     `json:"worktrees"`
	// Started: this EnsureSession started the host (it did not run before). Set only in EnsureSession's answer.
	Started bool `json:"started,omitempty"`
	// Hello: the running host answered its hello; LastSeq, Status, Busy and PeerMessages come from it.
	Hello bool `json:"hello,omitempty"`
	// Busy: the running host has a turn open (hostproto.Hello), with Hello. The status alone does not say: plan is
	// also the status of a plan that waits with no turn open.
	Busy bool `json:"busy,omitempty"`
	// PeerMessages: the running host takes messages of origin peer_session (hostproto.Hello). With Hello, false is a
	// host started by a build from before.
	PeerMessages bool `json:"peerMessages,omitempty"`
	// Release is the release directory the running host's unit starts from (its ExecStart), with Hello; a host
	// keeps the release it started from until it stops. Empty when flowd cannot tell.
	Release string `json:"release,omitempty"`
	// UserRuns counts the owner's bash-mode runs the running host has going, still running or detached (a dev server
	// started with `&`), with Hello: they die with the host. A host from before that does not say is counted from
	// its log since its start.
	UserRuns int `json:"userRuns,omitempty"`
	// CredentialStale: the running host was started with another Claude credential than the one flowd holds now for
	// the session's mode, with Hello. It keeps the old one until it stops. False when flowd holds none.
	CredentialStale bool `json:"credentialStale,omitempty"`
	// CredentialFailed: with CredentialStale, the provider refused that credential (its account's limit, its sign-in
	// or its billing) and has not answered the running host since. False when the log does not say.
	CredentialFailed bool `json:"credentialFailed,omitempty"`
}

// SessionHistory heads an archived session's history file: what Flow's database holds of it and flowd does not know.
// It carries what the archive list filters on (title, project, branch, recap), so a grep of the history files finds
// every session that list finds. All may be empty: the file then names the session by id.
type SessionHistory struct {
	Title      string    `json:"title,omitempty"`
	Project    string    `json:"project,omitempty"`
	Branch     string    `json:"branch,omitempty"`
	Recap      string    `json:"recap,omitempty"`
	ArchivedAt time.Time `json:"archivedAt,omitzero"`
}

// ArchiveLoss is what removing a session would drop: per worktree with something to lose its changed files and its
// own commits no remote holds, and the entries of the session directory that are no worktree.
type ArchiveLoss struct {
	Repos []RepoLoss `json:"repos"`
	Stray int        `json:"stray"`
}

// RepoLoss is one worktree's share of an ArchiveLoss. UnpushedCommits leaves out commits the base holds an
// equivalent patch of (a branch rebased onto it upstream, its remote branch deleted, counts none).
type RepoLoss struct {
	Repo            string `json:"repo"`
	ChangedFiles    int    `json:"changedFiles"`
	UnpushedCommits int    `json:"unpushedCommits"`
}

// Empty reports whether nothing would be lost.
func (l ArchiveLoss) Empty() bool {
	if l.Stray > 0 {
		return false
	}
	for _, r := range l.Repos {
		if r.ChangedFiles > 0 || r.UnpushedCommits > 0 {
			return false
		}
	}
	return true
}

// CommandResult acknowledges a command once the host has accepted it (not when its effect is done).
type CommandResult struct {
	ID string `json:"id"`
	// Duplicate: the host had this command id already; nothing was applied again.
	Duplicate bool `json:"duplicate,omitempty"`
	// Queued: a message.send the host queued behind the running turn (also on a duplicate, while it waits).
	Queued bool `json:"queued,omitempty"`
	// Steered: a message.send the host handed into the running turn; the agent has not read it yet.
	Steered bool `json:"steered,omitempty"`
}

// ControlKind is a request flowd raises for Flow to decide: the child-session tools, a schedule run's report, the
// deploy tool and the Flow chat's read-only tools.
type ControlKind string

// ControlKind values.
const (
	ControlChildCreate ControlKind = "child.create"
	ControlChildSend   ControlKind = "child.send"
	ControlChildStatus ControlKind = "child.status"
	ControlChildList   ControlKind = "child.list"
	ControlChildWait   ControlKind = "child.wait"
	ControlChildEnd    ControlKind = "child.end"
	ControlRunReport   ControlKind = "run.report"
	ControlDeploy      ControlKind = "deploy"
	ControlChatTool    ControlKind = "chat.tool"
)

// Deploy is the data of deploy: the deploy tool's input. ID set: the status of that run on Server. Project or
// Service set: deploy Project/Service on Server, expecting Version, and wait for the end. Nothing set: list the
// calling project's targets. Flow answers a DeployReply.
type Deploy struct {
	Server  string `json:"server,omitempty"`
	Project string `json:"project,omitempty"`
	Service string `json:"service,omitempty"`
	Version string `json:"version,omitempty"`
	ID      string `json:"id,omitempty"`
}

// DeployReply answers deploy: the tool's text as is.
type DeployReply struct {
	Text string `json:"text"`
}

// ChatTool is one call of a Flow chat's read-only tool; Flow answers a ChatToolReply.
type ChatTool struct {
	Tool string          `json:"tool"`
	Args json.RawMessage `json:"args,omitempty"`
}

// ChatToolReply is Flow's answer to a ChatTool: the tool's JSON as text.
type ChatToolReply struct {
	Text string `json:"text"`
}

// RunReport is the data of run.report: the report_run tool's input. Flow keeps it on the schedule run the calling
// session was started for while that run is open, the last one of several; it answers no data.
type RunReport struct {
	Outcome string `json:"outcome"` // RunOutcomeChanged or RunOutcomeNothing
	Summary string `json:"summary"`
}

// What a run.report says of its run: the session changed something, or found nothing to do.
const (
	RunOutcomeChanged = "changed"
	RunOutcomeNothing = "nothing"
)

// ControlRequest is one item of the control stream. flowd keeps unanswered requests and sends
// them again to every new control stream until replied to; Flow treats ID as an idempotency key.
type ControlRequest struct {
	ID string `json:"id"`
	// Session is the calling session as flowd identified it (MCP token). Flow checks
	// it belongs to this sandbox's project and applies the child-session rules itself.
	Session string          `json:"session"`
	Kind    ControlKind     `json:"kind"`
	Data    json.RawMessage `json:"data"`
	Created time.Time       `json:"created"`
	// Dropped is set on an item that is no request: flowd dropped request ID unanswered (its caller left or its hold
	// ran out), so a reply to it is refused as not pending. Only ID is set then. On the wire it is a
	// ControlEventDropped frame, never a field.
	Dropped bool `json:"-"`
}

// ControlEventDropped is the SSE event name of a dropped request on the control stream (requests go as "control");
// its data is ControlDropped. flowd sends every drop to every open stream and the last ones again to a new stream,
// so an id may come more than once or name a request the stream never sent.
const ControlEventDropped = "dropped"

// ControlDropped is the data of a ControlEventDropped frame.
type ControlDropped struct {
	ID string `json:"id"`
}

// ControlReply answers a ControlRequest; Error is an apitypes.ErrorCode when Flow refused, and Data then a JSON
// string with one sentence for the agent. It is also the answer line on flowd.sock: when flowd itself refuses
// there, Error is CodeUnauthorized, CodeInvalid or CodeBusy.
type ControlReply struct {
	ID    string          `json:"id"`
	Error string          `json:"error,omitempty"`
	Data  json.RawMessage `json:"data,omitempty"`
}

// SocketOpControl is the flowd.sock request of the flow tool server: one JSON line in, one ControlReply line out.
const SocketOpControl = "control"

// SocketControl is that request. Token is the caller's BACKEND_MCP_TOKEN, Session its BACKEND_SESSION_ID.
type SocketControl struct {
	Op      string          `json:"op"`
	Token   string          `json:"token"`
	Session string          `json:"session"`
	Kind    ControlKind     `json:"kind"`
	Data    json.RawMessage `json:"data,omitempty"`
}

// flowd.sock requests of the load admission (internal/gate), raised by the agent's hook before a shell command runs.
// admit: one AdmitRequest line in, one AdmitAnswer line out once the command may run; the caller keeps the
// connection open while it runs and closes it when the command ends (EOF is the release, a crash included); a command
// that really finished first writes one AdmitDone line, so only its run is learnt from. flowd
// never refuses: a busy flowd, an unknown caller or a bad request is admitted at once, and flowd stopping admits and
// closes; the one answer without admission is CodeCanceled, for a command its interrupt stops. admit.cancel: one
// AdmitCancel line in, one AdmitCanceled line out; only from the session's own unit.
const (
	SocketOpAdmit       = "admit"
	SocketOpAdmitCancel = "admit.cancel"
)

// SocketOpLand is the flowd.sock request of a running "flowd land" (internal/land): one LandNote line in, one LandCall
// line out.
const SocketOpLand = "land"

// LandNote is that request. With PR alone it asks which shell call this landing is: the admitted command that lands
// that pull request, in the clone Repo when several do. With the call it tells its place in the landing queue, or, Position 0, that it waits no more; Failed: it
// ended and merged nothing; Merged: it ended and merged.
type LandNote struct {
	Op       string `json:"op"`
	PR       int    `json:"pr,omitempty"`
	Repo     string `json:"repo,omitempty"`
	Session  string `json:"session,omitempty"`
	ToolID   string `json:"toolId,omitempty"`
	Position int    `json:"position,omitempty"`
	WaitedMs int64  `json:"waitedMs,omitempty"`
	Failed   bool   `json:"failed,omitempty"`
	Merged   bool   `json:"merged,omitempty"`
}

// LandCall is the shell call a landing runs in; empty when flowd knows none, or when the session's host did not take
// the note.
type LandCall struct {
	Session string `json:"session,omitempty"`
	ToolID  string `json:"toolId,omitempty"`
}

// CodeCanceled answers a waiting admit whose calling session was interrupted (admit.cancel): interrupted, the command
// does not run. Its caller holds no ticket and stops nothing itself: the interrupt stops the command anyway.
const CodeCanceled = "canceled"

// AdmitRequest asks to run Command. Session and Origin are read only from a caller in the shared OpenCode unit:
// Session is the Flow session the call counts for (its OpenCode session id, ses_<flow id>, a subagent's root's),
// Origin the OpenCode session that made the call when that is another (a subagent's), which admit.cancel matches. A
// Claude caller's session comes from its cgroup. Repo is the repository of its working directory.
type AdmitRequest struct {
	Op      string `json:"op"`
	Session string `json:"session,omitempty"`
	Origin  string `json:"origin,omitempty"`
	ToolID  string `json:"toolId,omitempty"`
	Command string `json:"command"`
	Repo    string `json:"repo,omitempty"`
}

// AdmitAnswer is admit's answer line: Admitted false only with Error CodeCanceled. WaitedMs is how long the command was held.
// Heavy: the command counts as heavy, so its ticket is worth holding while it runs in the background.
type AdmitAnswer struct {
	Admitted bool   `json:"admitted"`
	WaitedMs int64  `json:"waitedMs"`
	Heavy    bool   `json:"heavy,omitempty"`
	Error    string `json:"error,omitempty"`
}

// AdmitDone is the line an admitted caller writes before it closes when its command really finished: only such a run
// is learnt from. A plain close (refused, swept, crashed) releases without learning.
type AdmitDone struct {
	Done bool `json:"done"`
}

// AdmitCancel ends the waiting admits of the calls the session made itself with CodeCanceled (an OpenCode interrupt:
// the plugin hears of none). Its subagents' calls (another Origin) wait on: the interrupt does not stop them.
type AdmitCancel struct {
	Op      string `json:"op"`
	Session string `json:"session"`
}

// AdmitCanceled answers AdmitCancel: how many admits were waiting, or Error CodeUnauthorized/CodeInvalid.
type AdmitCanceled struct {
	Canceled int    `json:"canceled"`
	Error    string `json:"error,omitempty"`
}

// ChildCreate is the data of child.create: the create_session tool's input. It names no provider or model: Flow
// decides what the session runs on. The tool server of a session host that has not restarted since an older release
// may still send "provider" and "model"; they are ignored.
type ChildCreate struct {
	Title  string               `json:"title"`
	Prompt string               `json:"prompt"`
	Repos  []string             `json:"repos"`
	Mode   event.PermissionMode `json:"mode,omitempty"`
	// Role makes the session an orchestrator's reviewer (ReviewRolePlan); empty: a normal one.
	Role string `json:"role,omitempty"`
	// Kind, set, makes the create a handoff: the owner's own session of that kind (spec or build), with no parent.
	Kind string `json:"kind,omitempty"`
}

// ReviewRolePlan is the review role (ChildCreate.Role, SessionSpec.ReviewRole) that checks the orchestrator's plan.
const ReviewRolePlan = "plan-reviewer"

// ChildSend is the data of child.send.
type ChildSend struct {
	Session string `json:"session"`
	Text    string `json:"text"`
}

// ChildSent answers child.send; the zero value for a session the caller started. Peer: the caller did not start the
// session, which replies by itself when its turn ends. WaitsForOwner: that session waits for the owner now.
type ChildSent struct {
	Peer          bool `json:"peer,omitempty"`
	WaitsForOwner bool `json:"waitsForOwner,omitempty"`
}

// ChildWait is the data of child.wait; Flow answers when one (Any) or all of the sessions are done, failed or need
// the owner, or after TimeoutSeconds (at most 600) from the request's creation.
type ChildWait struct {
	Sessions       []string `json:"sessions"`
	Any            bool     `json:"any,omitempty"`
	TimeoutSeconds int      `json:"timeoutSeconds"`
	// Wait is one wait_for_sessions call's random id, the same on every request the call sends: a newer request of the
	// caller's with it takes the place of the older one, whose connection is gone. Empty: a tool server that sends none.
	Wait string `json:"wait,omitempty"`
	// Created is its request's (ControlRequest.Created), filled in by Flow; never a field on the wire.
	Created time.Time `json:"-"`
}

// ChildRef is the data of child.status and child.end.
type ChildRef struct {
	Session string `json:"session"`
}

// ListAllMax is how many sessions child.list with scope "all" answers at most.
const ListAllMax = 30

// ChildList is the data of child.list. Scope "" or "started": the sessions the caller started; "all": every
// session of every project. Query keeps the sessions it matches. Both answer an array of ChildInfo. "archived": the
// archived sessions of the caller's project ranked by the meaning of Query, which must be given; answers ArchivedList.
type ChildList struct {
	Scope string `json:"scope,omitempty"`
	Query string `json:"query,omitempty"`
}

// ArchivedList is what child.list with scope "archived" answers.
type ArchivedList struct {
	// Hits come best first; a weak match is a hit too.
	Hits []ArchivedHit `json:"hits"`
	// Pending counts the project's archived sessions not searchable yet, those waiting for their final recap included.
	Pending int `json:"pending,omitempty"`
	// Off: there is no search, or it failed; nothing was looked up.
	Off bool `json:"off,omitempty"`
}

// ArchivedHit is an archived session found.
type ArchivedHit struct {
	Session    string    `json:"session"`
	Title      string    `json:"title"`
	Branch     string    `json:"branch,omitempty"`
	ArchivedAt time.Time `json:"archivedAt"`
	Recap      string    `json:"recap,omitempty"` // cut
	// InHistory: the log was dropped: the thread file exists in the project's layout.HistoryDir unless the session
	// predates .history or had no log.
	InHistory bool `json:"inHistory,omitempty"`
}

// ChildInfo is what child.create, child.status and child.end answer; child.wait, and child.list but for scope
// "archived", answer an array of them, one per session.
type ChildInfo struct {
	Session  string               `json:"session"`
	Title    string               `json:"title"`
	Repos    []string             `json:"repos"`
	Mode     event.PermissionMode `json:"mode"`
	Status   event.SessionStatus  `json:"status"`
	LastText string               `json:"lastText,omitempty"`
	// ReviewRole is what a review session reviews as (ReviewRolePlan; a past one may hold "reviewer"), "" for any other.
	ReviewRole string `json:"reviewRole,omitempty"`
	// Ended: the session is archived or ended.
	Ended bool `json:"ended,omitempty"`
	// Project is set only for child.status and child.list with scope "all", Task and Recap for child.status and
	// child.list.
	Project string `json:"project,omitempty"` // the project's name
	Task    string `json:"task,omitempty"`    // head of the message that started the current or last turn
	Recap   string `json:"recap,omitempty"`
	// StartedBy is the id of the session that started this one, set only for child.status and child.list with scope
	// "all".
	StartedBy string `json:"startedBy,omitempty"`
	// Branch is the session's branch, set only for child.status and child.list with scope "all".
	Branch string `json:"branch,omitempty"`
	// Build is the build session this spec session's plan went to (a revision sent: the build it revises), set only
	// for child.status: a spec's own status reads done once its plan is approved, the work goes on in the build.
	Build *ChildInfo `json:"build,omitempty"`
	// Reviews are the further review sessions of the same round, set only in child.create's reply to a create with a
	// role: one review session per model that can read the plan, this one the first.
	Reviews []ChildInfo `json:"reviews,omitempty"`
}

// JobKind is a long sandbox-wide task flowd runs as its own unit (layout.JobUnit), logging to layout.JobLog: it
// outlives flowd restarts like every other unit, and runs for minutes, which rules out sandbox.Runtime.Exec.
type JobKind string

// JobKind values.
const (
	// JobSetup runs a repository's .flow/setup.sh as the agent user.
	JobSetup JobKind = "setup"
	// JobConfigSync clones the owner's agent config repository into layout.AgentConfig, or fast-forwards the
	// checkout there (git pull --ff-only), as the agent user; then it points Claude Code's user memory
	// (layout.ClaudeMemory) at the repository's layout.AgentConfigEntry through an import line, unless the owner
	// keeps a file of their own there, and links Claude Code's user skills (layout.ClaudeSkills) at the
	// repository's layout.AgentConfigSkills directory, unless the owner keeps a directory or link of their own
	// there. A clean checkout of another repository (the previous config repository: no local changes, no commits
	// missing from its upstream) is replaced by a clone. An empty Repo unlinks: no git, the checkout left as it is,
	// only a memory file and a skills link the sync wrote removed (exit 0, no Commit, no Files); only a link the
	// sync made is ever removed. Every sync is a new job (layout.ConfigSyncJobID). Exit codes: 0 synced; 2 the
	// checkout cannot be fast-forwarded or replaced (local commits or changes, or not a checkout git can read); any
	// other non-zero: git failed (network, auth, repository missing).
	JobConfigSync JobKind = "config_sync"
	// JobProjectCleanup removes a deleted project's work (ProjectDir, layout.CleanupJobID): every SessionIDs
	// session's host and terminals are stopped and flowd's state of it dropped, then, as root and never through a
	// link, its log directory, the project's directory in layout.Work (checkouts, worktrees) and its claims go.
	// Idempotent: what is gone already counts as removed. Exit 0: all of it is gone.
	JobProjectCleanup JobKind = "project_cleanup"
	// JobRepoCleanup removes one repository's main checkout (Repo) from a project that stays (ProjectDir,
	// layout.RepoCleanupJobID: one id per removal and attempt): every SessionIDs session (archived ones) first loses
	// what an archive removes, its worktrees in every repository among them, and flowd's state of it; of one whose
	// directory another session holds now, only what its id names. Terminals in the checkout are closed. Then, as root
	// and never through a link, the sessions' log directories, the repository's setup worktree and the checkout go; the
	// project's other checkouts, sessions and claims stay. A checkout a live session still has a worktree of (registered
	// in git, or, when git cannot read the checkout, a session directory holding one) is kept and the job fails.
	// Idempotent: a checkout that is gone counts as removed. Exit 0: all of it is gone.
	JobRepoCleanup JobKind = "repo_cleanup"
)

// ConfigSyncRefused is JobConfigSync's exit code for a checkout it cannot fast-forward or replace.
const ConfigSyncRefused = 2

// JobSpec starts a job; idempotent by ID (a running or finished job with the ID is reported, not started again).
// A job whose unit ended without recording a result (the sandbox stopped under it) is started again.
type JobSpec struct {
	ID   string  `json:"id"`
	Kind JobKind `json:"kind"`
	// Repo is owner/name for JobSetup and JobRepoCleanup, the config repository for JobConfigSync (empty for a config
	// sync: unlink).
	Repo string `json:"repo"`
	// ProjectDir is the project directory of a JobSetup's or JobRepoCleanup's repository or a JobProjectCleanup's
	// project (layout.ProjectDir); unused by a config sync.
	ProjectDir string `json:"projectDir,omitempty"`
	// SessionIDs are a JobProjectCleanup's sessions, every one the project had, or a JobRepoCleanup's: the archived
	// sessions whose leftovers go with the checkout (optional).
	SessionIDs []string `json:"sessionIds,omitempty"`
	// DefaultBranch is a JobSetup's branch, as in RepoSpec. flowd reads the script from origin/<DefaultBranch> and
	// refuses the job when its blob is not the one the id names (layout.SetupJobID).
	DefaultBranch string `json:"defaultBranch,omitempty"`
	// Limits bound the job's unit as a session's (zero: unset); TimeoutSeconds ends it (0: flowd's default,
	// JobTimeout).
	Limits         Limits `json:"limits,omitzero"`
	TimeoutSeconds int    `json:"timeoutSeconds,omitempty"`
}

// JobTimeout is a job's time limit when its spec names none.
const JobTimeout = 20 * time.Minute

// JobLogPage bounds the lines one JobLog call returns; the caller asks again after the last one.
const JobLogPage = 1000

// JobState is a job as flowd sees it. Done: it recorded a result (ExitCode, TimedOut); not Done with a Unit that
// is neither active nor activating: it ended without one (interrupted).
type JobState struct {
	ID       string    `json:"id"`
	Kind     JobKind   `json:"kind"`
	Unit     UnitState `json:"unit"`
	Done     bool      `json:"done"`
	ExitCode int       `json:"exitCode"`
	// TimedOut: the job ran past its time limit and was ended.
	TimedOut bool `json:"timedOut,omitempty"`
	// Lines is the number of log lines so far.
	Lines int `json:"lines"`
	// Commit is the origin/<default> commit a setup script ran at, or a finished config sync's; Script the setup script's
	// git blob. Files reports a finished config sync.
	Commit string `json:"commit,omitempty"`
	Script string `json:"script,omitempty"`
	Files  int    `json:"files,omitempty"`
}

// Running reports whether the job's unit still runs.
func (j JobState) Running() bool {
	return !j.Done && j.Unit.Running()
}

// LogLine is one line of a job's output, numbered from 1.
type LogLine struct {
	N    int    `json:"n"`
	Text string `json:"text"`
}

// TerminalSpec asks for a terminal unit (layout.TerminalUnit, running `flowd term`); idempotent by ID: a running
// terminal is reported as it is, an ended one is started again. Session is the session the terminal belongs to.
// Dir is the shell's directory: a session directory. Zero Limits take flowd's defaults.
type TerminalSpec struct {
	ID      string `json:"id"`
	Session string `json:"session,omitempty"`
	Dir     string `json:"dir"`
	Cols    int    `json:"cols"`
	Rows    int    `json:"rows"`
	Limits  Limits `json:"limits,omitzero"`
	// ClaudeAuth is the session's Claude mode for a Claude session's terminal: the shell gets that mode's one
	// credential, as the session's agent does. Empty (another provider): no provider credential.
	ClaudeAuth event.ClaudeAuth `json:"claudeAuth,omitempty"`
}

// TerminalState is a terminal unit as flowd sees it. Exited with ExitCode: the shell ended (the unit is gone; flowd
// keeps the status until the terminal is started again or closed).
type TerminalState struct {
	ID       string    `json:"id"`
	Session  string    `json:"session,omitempty"`
	Unit     UnitState `json:"unit"`
	Dir      string    `json:"dir"`
	Exited   bool      `json:"exited,omitempty"`
	ExitCode int       `json:"exitCode,omitempty"`
}

// Terminal window bounds: a resize or a spec outside them is refused (a size is the browser's to choose, so it is
// checked on every leg).
const (
	TerminalMaxCols = 500
	TerminalMaxRows = 200
)

// ValidTerminalSize reports whether cols x rows is a window flowd accepts.
func ValidTerminalSize(cols, rows int) bool {
	return cols >= 1 && cols <= TerminalMaxCols && rows >= 1 && rows <= TerminalMaxRows
}

// TerminalConn is an attached terminal: bytes both ways, plus resizes. The scrollback arrives first. Once the shell
// has exited and its output is read, Read returns a *TerminalExit.
type TerminalConn interface {
	io.ReadWriteCloser
	Resize(cols, rows int) error
}

// TerminalExit is the end of an attached terminal: the shell's exit code, or 128 + the signal that ended it.
type TerminalExit struct {
	Code int
}

func (e *TerminalExit) Error() string { return fmt.Sprintf("terminal exited with status %d", e.Code) }

// TerminalMessage is a text frame on a terminal WebSocket, both legs (Flow↔flowd here, browser↔Flow as the API's
// TerminalControl and TerminalEvent, same JSON). Binary frames carry the terminal's bytes. Resize goes towards the
// terminal; Exit comes from it, as its last frame before a normal close.
type TerminalMessage struct {
	Resize *TerminalSize `json:"resize,omitempty"`
	Exit   *TerminalEnd  `json:"exit,omitempty"`
}

// TerminalSize is a window size in character cells.
type TerminalSize struct {
	Cols int `json:"cols"`
	Rows int `json:"rows"`
}

// TerminalEnd is the exit status in a TerminalMessage.
type TerminalEnd struct {
	Code int `json:"code"`
}

// JanitorOptions shape one Janitor pass.
type JanitorOptions struct {
	// SkipDocker leaves Docker alone: right after a start every container without a restart policy is exited, so
	// an image prune then would take images a stopped stack still needs.
	SkipDocker bool `json:"skipDocker,omitempty"`
	// SkipReleases leaves the releases and the OpenCode retries alone: the Docker-only call Flow makes without its
	// sandbox lock, since a prune may take minutes and must not hold up a session's start.
	SkipReleases bool `json:"skipReleases,omitempty"`
	// SkipDisk leaves the home volume's caches alone.
	SkipDisk bool `json:"skipDisk,omitempty"`
	// CacheLimitBytes is the size above which a cache is emptied; 0 empties none.
	CacheLimitBytes int64 `json:"cacheLimitBytes,omitempty"`
}

// JanitorReport is what one Janitor pass removed. Docker holds the prune commands' summary lines (empty: Docker
// skipped or not there); OpenCodeDropped counts the archived OpenCode sessions opencode serve deleted on this retry.
type JanitorReport struct {
	ReleasesRemoved []string `json:"releasesRemoved"`
	FreedBytes      int64    `json:"freedBytes"`
	Docker          string   `json:"docker,omitempty"`
	OpenCodeDropped int      `json:"openCodeDropped"`
	// CachesEmptied names the caches emptied in this pass, CachesDeferred those over the limit left for a later
	// pass because something ran in the sandbox.
	CachesEmptied  []string `json:"cachesEmptied,omitempty"`
	CachesDeferred []string `json:"cachesDeferred,omitempty"`
}

// Listener is a TCP port listening inside the sandbox that a preview may reach.
type Listener struct {
	Port     int    `json:"port"`
	Loopback bool   `json:"loopback,omitempty"` // bound to 127.0.0.1/::1 only
	Session  string `json:"session,omitempty"`  // owning session id, "" when no session owns it
	Process  string `json:"process,omitempty"`  // comm of the listening process (docker-proxy, rootlesskit on a rootless image: the container name)
	// Stray: no session owns it, and it runs in OpenCode's unit: some session's process outside every session
	// directory, not a service the sessions share. Listed only where it was opened.
	Stray bool `json:"stray,omitempty"`
}

// Stats is the sandbox's load and disk: CPU pressure and memory from its cgroup, the volumes' usage and, when asked
// for, the sizes of the directories that fill them.
type Stats struct {
	CPUSomeAvg10 float64 `json:"cpuSomeAvg10"` // PSI avg10 in percent
	CPUFullAvg10 float64 `json:"cpuFullAvg10"`
	MemCurrent   int64   `json:"memCurrent"` // bytes
	MemMax       int64   `json:"memMax"`     // bytes, 0: no limit
	Disks        []Disk  `json:"disks"`      // never null
	// Sizes is the last measurement of the directories, largest first; SizedAt is when it was taken, nil: not
	// measured yet.
	Sizes   []DirSize  `json:"sizes,omitempty"`
	SizedAt *time.Time `json:"sizedAt,omitempty"`
}

// Disk is one mounted volume's usage in bytes; Mount is its path in the sandbox.
type Disk struct {
	Mount string `json:"mount"`
	Total int64  `json:"total"`
	Used  int64  `json:"used"`
}

// DirSize is the bytes of the regular files below one directory; Kind is a Size* constant.
type DirSize struct {
	Kind  string `json:"kind"`
	Name  string `json:"name"`
	Bytes int64  `json:"bytes"`
}

// DirSize kinds: a home volume build cache, the agent's Docker data, the session logs, a project's work directory.
const (
	SizeCache   = "cache"
	SizeDocker  = "docker"
	SizeLogs    = "logs"
	SizeProject = "project"
)

// JournalQuery asks for the tail of one unit's systemd journal. Unit is a name, never a systemd unit: "flowd"
// (layout.FlowdUnit), "opencode" (layout.OpenCodeUnit), "docker" (the sandbox's Docker daemon: docker.service, or
// the agent's user unit on a rootless image) or "session:<id>" (layout.HostUnit, whose journal carries the sidecar's
// stderr); any other is ErrInvalid. Lines is the number of newest lines (0 or less: 500, at most JournalMaxLines);
// Since, when set, leaves out older entries.
type JournalQuery struct {
	Unit  string    `json:"unit"`
	Lines int       `json:"lines"`
	Since time.Time `json:"since,omitzero"`
}

// JournalMaxLines bounds the lines one Journal call returns.
const JournalMaxLines = 2000

// MaxSecret bounds one secret's value (PutSecret).
const MaxSecret = 64 << 10

// Attachment limits. MaxAttachment bounds one image (PutAttachment): 3.7 MB stays under the model API's 5 MB per
// image once base64-encoded; the UI and the sidecar use the same number. MaxAttachmentPDF bounds one PDF, the
// owner's choice: its base64 is about 20 MB, under the model API's about 32 MB request limit. AttachmentLimit
// returns the bound of one attachment's media type and MaxAttachmentAny is the largest of them, what a body or a
// read is bounded by before its type is known. MaxAttachments bounds the attachments of one message,
// MaxAttachmentsTotal their sizes' sum. MaxPendingAttachments bounds a session's uploads no message committed yet.
const (
	MaxAttachment         = 3_700_000
	MaxAttachmentPDF      = 15_000_000
	MaxAttachmentAny      = max(MaxAttachment, MaxAttachmentPDF)
	MaxAttachments        = 10
	MaxAttachmentsTotal   = 20 << 20
	MaxPendingAttachments = 4 * MaxAttachments
)

// AttachmentPendingAge is how long an uploaded attachment no message referenced is kept.
const AttachmentPendingAge = 24 * time.Hour

// AttachmentInfo describes a stored attachment: its type as AttachmentType detects it and its size in bytes.
type AttachmentInfo struct {
	MediaType string `json:"mediaType"`
	Size      int64  `json:"size"`
}

// AttachmentType is an attachment's media type, detected from its bytes; ok only for PNG, JPEG, GIF, WebP and PDF.
// The one place that decides it: a type a client claims is never trusted.
func AttachmentType(data []byte) (mediaType string, ok bool) {
	switch t := http.DetectContentType(data); t {
	case "image/png", "image/jpeg", "image/gif", "image/webp", "application/pdf":
		return t, true
	}
	return "", false
}

// AttachmentLimit is one attachment's size bound by its media type: a PDF's MaxAttachmentPDF, an image's
// MaxAttachment. An unknown type is bounded as an image, since its bytes may be one.
func AttachmentLimit(mediaType string) int {
	if mediaType == "application/pdf" {
		return MaxAttachmentPDF
	}
	return MaxAttachment
}

// TaskOutputPage is the most bytes one TaskOutput read returns, and what a read without an offset returns of the
// output's end.
const TaskOutputPage = 65536

// TaskOutput is a slice of a background task's output: Data starts at byte Offset of Size bytes written so far;
// Truncated: bytes before Offset were skipped (a read of the end). Data is base64 on the wire.
type TaskOutput struct {
	Data      []byte `json:"data"`
	Offset    int64  `json:"offset"`
	Size      int64  `json:"size"`
	Truncated bool   `json:"truncated"`
}

// TaskOutputSpan is what a TaskOutput read of offset takes of an output of size bytes: n bytes from start, at most
// TaskOutputPage. A negative offset is the last page (truncated when bytes before it are left out); an offset past
// size reads nothing at size.
func TaskOutputSpan(size, offset int64) (start, n int64, truncated bool) {
	size = max(size, 0)
	if offset < 0 {
		start = max(size-TaskOutputPage, 0)
		return start, size - start, start > 0
	}
	start = min(offset, size)
	return start, min(size-start, TaskOutputPage), false
}

// MaxPreviewLog bounds one preview log's JSON body (PutPreviewLog).
const MaxPreviewLog = 256 << 10

// MaxFlakyTests bounds the flaky tests file's text (PutFlakyTests).
const MaxFlakyTests = 256 << 10

// PreviewLog is a session's preview request log as Flow pushes it into the
// sandbox: the newest Items and, apart, the newest Errors (status >= 400).
// Log is the log's id: a new one means Flow restarted or forgot the log.
type PreviewLog struct {
	Log    string           `json:"log"`
	AsOf   time.Time        `json:"asOf"`
	Items  []PreviewLogItem `json:"items"`
	Errors []PreviewLogItem `json:"errors"`
}

// PreviewLogItem is one request; Port 0 is the session's files.
type PreviewLogItem struct {
	Seq    int64     `json:"seq"`
	At     time.Time `json:"at"`
	Method string    `json:"method"`
	Path   string    `json:"path"`
	Port   int       `json:"port"`
	Status int       `json:"status"`
	Ms     float64   `json:"ms"`
}

// API is the protocol, one method per route.
type API interface {
	Hello(ctx context.Context) (Hello, error)
	PutEnv(ctx context.Context, e Env) error
	EnsureRepo(ctx context.Context, r RepoSpec) (RepoState, error)
	EnsureSession(ctx context.Context, s SessionSpec) (SessionState, error)
	Session(ctx context.Context, id string) (SessionState, error)
	// StopSession stops the host unit; remove (archive, the owner's drop) also deletes every worktree, dirty or not,
	// its branch, own commits or not, the session directory, its claim (layout.SessionClaim) and the agent's session
	// state; events.jsonl, spec.json and the committed attachments stay. A directory another session claims is left
	// alone. On the wire: DELETE ...?remove=true.
	StopSession(ctx context.Context, id string, remove bool) error
	// StopForRestart is StopSession without remove for a host the caller starts again at once (another credential): the
	// session's secrets stay, which any other stop removes, so the new host finds them where the agent knows them and
	// masks them again. On the wire: DELETE ...?restart=true.
	StopForRestart(ctx context.Context, id string) error
	// EndSession stops the host for good and keeps every file: an open plan expires, the session's terminals, the
	// processes and containers of its own directory and its OpenCode session go; worktrees, branches, directory, claim
	// and log stay for the archive. ErrCleanupIncomplete: the host stopped, some of the rest did not go.
	EndSession(ctx context.Context, id string) error
	// DropSessionLog removes the session's log directory whole (events.jsonl, spec.json, attachments), after its
	// archive. ErrCleanupIncomplete, nothing removed, while the host unit is active or the session directory's claim
	// still names id (the archive's cleanup is not finished: retry it, then this). ErrNotFound when there is no log
	// directory, which counts as done. Before the removal the thread's texts, headed by h, go to the project's
	// history file (layout.HistoryFile), best effort. Under the same per-session lock as StopSession. On the wire:
	// DELETE /v1/sessions/{id}/log, h as the body.
	DropSessionLog(ctx context.Context, id string, h SessionHistory) error
	// ArchiveCheck reports what StopSession's remove would lose now; a session without a spec loses nothing.
	ArchiveCheck(ctx context.Context, id string) (ArchiveLoss, error)
	Command(ctx context.Context, c event.Command) (CommandResult, error)
	// Events yields the durable events after seq after, then follows live (ephemeral ones included) until ctx
	// ends or the stream fails; a failure is the last item.
	Events(ctx context.Context, sessionID string, after int64) iter.Seq2[event.Event, error]
	Diff(ctx context.Context, sessionID, repo string) (apitypes.Diff, error)
	// Control yields flowd's pending requests, then new ones, until ctx ends; an item with Dropped set names a request
	// flowd dropped unanswered.
	Control(ctx context.Context) iter.Seq2[ControlRequest, error]
	ReplyControl(ctx context.Context, r ControlReply) error
	StartJob(ctx context.Context, j JobSpec) (JobState, error)
	Job(ctx context.Context, id string) (JobState, error)
	// JobLog returns the job's log lines after line after, at most JobLogPage.
	JobLog(ctx context.Context, id string, after int) ([]LogLine, error)
	EnsureTerminal(ctx context.Context, t TerminalSpec) (TerminalState, error)
	// AttachTerminal connects to a running terminal; a valid size resizes it before the scrollback is replayed.
	// ErrNotFound when it is not running and left no exit status, *TerminalExit when its shell has ended. ctx bounds
	// the handshake only; the connection lives until Close.
	AttachTerminal(ctx context.Context, id string, size TerminalSize) (TerminalConn, error)
	// CloseTerminal stops the terminal (its shell is hung up) and forgets its exit status.
	CloseTerminal(ctx context.Context, id string) error
	// Port forwards HTTP and WebSocket requests to the port inside the sandbox (localhost there), for previews: the
	// request's path reaches the app as the path below /v1/ports/<port>. Authorization is never forwarded to the app;
	// only ports Ports lists are reachable.
	Port(port int) http.Handler
	// Files serves the session's files read-only (GET and HEAD), for previews of static pages: a first path segment
	// that is the directory name of one of the session's worktrees picks that worktree, the rest is the file in it;
	// any other path is a file in the session directory. A directory serves its index.html; "/", .git, a missing file
	// and anything outside the picked directory are 404. The caller's Authorization never reaches flowd.
	Files(id string) http.Handler
	// Ports lists the listeners a preview may reach, sorted by port.
	Ports(ctx context.Context) ([]Listener, error)
	// Stats returns the sandbox's load and disk usage. sizes asks for directory sizes too: they are measured in the
	// background and held, so the answer carries the last measurement or none. On the wire: GET ?sizes=1.
	Stats(ctx context.Context, sizes bool) (Stats, error)
	// Janitor frees disk: flowd releases nothing runs from, Docker's old images, build cache and anonymous volumes,
	// stopped containers tied to no live session directory, and named volumes and networks left unused for a while
	// (never a running container), and retries the OpenCode session deletes archives left marked. Best effort: a step
	// that fails is logged and the rest runs.
	Janitor(ctx context.Context, o JanitorOptions) (JanitorReport, error)
	// Journal returns the newest lines of a unit's journal (JournalQuery names the units), oldest first, unredacted.
	// On the wire: GET ?unit=&lines=&since= (RFC 3339).
	Journal(ctx context.Context, q JournalQuery) ([]string, error)
	// PutSecret stages value for the session's secret request whose layout.SecretKey is key
	// (layout.SecretPendingFile), replacing one staged under that key. flowd never writes the secret itself: the
	// session's host moves the staged value to layout.SecretFile when it accepts the reply. The value is the request
	// body as it is, never JSON, so it is in no decoded struct and no error text.
	PutSecret(ctx context.Context, sessionID, key string, value []byte) error
	// DropSecret removes the staged value; one that is not there is no error.
	DropSecret(ctx context.Context, sessionID, key string) error
	// PutPreviewLog replaces the session's preview request log file.
	PutPreviewLog(ctx context.Context, sessionID string, log PreviewLog) error
	// DropPreviewLog removes it; a missing one is no error.
	DropPreviewLog(ctx context.Context, sessionID string) error
	// PutFlakyTests replaces the project's layout.FlakyTestsFile with text (at most MaxFlakyTests), agent-readable. A
	// project directory not there (yet) is ErrNotFound: flowd never creates it.
	PutFlakyTests(ctx context.Context, projectDir string, text []byte) error
	// PutAttachment stores an attachment, an image or a PDF (AttachmentType decides the type, AttachmentLimit its
	// size), for a session flowd knows, pending until a message.send references its id: that command commits it
	// (layout.AttachmentFile) before it reaches the host, and refuses an id never uploaded. A repeat replaces a
	// pending one; a committed one is never replaced, its info is returned. Pending ones older than
	// AttachmentPendingAge go; a new one beyond MaxPendingAttachments is refused, and an archive drops them all. The
	// bytes are the request body as they are, never JSON.
	PutAttachment(ctx context.Context, sessionID, attachmentID string, data []byte) (AttachmentInfo, error)
	// Attachment returns a committed attachment's bytes, with no host running (an archived session's too);
	// ErrNotFound for anything else, a pending one included.
	Attachment(ctx context.Context, sessionID, attachmentID string) ([]byte, error)
	// TaskOutput reads at most TaskOutputPage bytes of a background task's output from offset; a negative offset
	// reads the last TaskOutputPage bytes, one past the end reads none at the end. Never starts a host. ErrInvalid for
	// a task id the session's provider never makes, ErrNotFound for a task without output, ErrNotImplemented when the
	// session's host cannot answer it. On the wire: GET ?offset= (none for the end).
	TaskOutput(ctx context.Context, sessionID, taskID string, offset int64) (TaskOutput, error)
	// RenameBranch renames the session's local branch From to To in each worktree whose HEAD is on From, From is the
	// branch flowd made there, has no upstream and no branch of that name on origin; To taken is To-2, To-3 and so
	// on, a few times. Any other worktree keeps its branch. The session's name and directories never change. Never
	// starts a host; a running one logs worktree.added with the new branch. ErrNotFound for a session without a spec.
	// On the wire: POST /v1/sessions/{id}/branch.
	RenameBranch(ctx context.Context, sessionID string, r BranchRename) (BranchRenamed, error)
	// CopySpecFiles copies spec session c.Spec's mocks (layout.SessionMocks) into those of the session directory the
	// session works in (its own, or for one that works in another session that one's), as a build's first start does
	// (SessionSpec.SpecID), over a file of the same name. A revision's delivery to its build runs it. Never starts a
	// host. An error when a file could not be copied or was beyond the caps, or the session has no spec; what is never
	// copied by rule (a .git, a link out of the tree) is none, and a spec session without mocks or whose directory is
	// gone copies nothing, no error. On the wire: POST
	// /v1/sessions/{id}/spec-files.
	CopySpecFiles(ctx context.Context, sessionID string, c SpecFilesCopy) error
	// EgressStatus reports flowd's side of the sandbox's way out, with a direct connection attempt past Flow's proxy
	// (a few seconds at most) to direct, an IPv4 address:port Flow resolved (empty or not one: flowd's
	// DefaultDirectTarget). ErrNotImplemented from a flowd without egress. On the wire: GET /v1/egress?direct=<ip:port>.
	EgressStatus(ctx context.Context, direct string) (EgressStatus, error)
}

// Endpoint is where and how Flow reaches the sandbox's flowd.
type Endpoint struct {
	Sandbox string
	// Address is host:port on the bridge.
	Address string
	Token   string
}

// Dialer gives Flow an API for a sandbox. Implementations are cheap to call; connections are pooled inside.
type Dialer interface {
	Dial(e Endpoint) API
}

// Compatible reports whether a flowd's Hello falls in this build's protocol range.
func Compatible(h Hello) bool {
	return h.MinProtocol <= Protocol && h.Protocol >= MinProtocol
}
