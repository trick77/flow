package httpapi

import "net/http"

// One interface per x-flow-area of api/openapi.json, one method per operation, named after its operationId (Go's
// initialisms: createApiKey is CreateAPIKey). An area
// implementer writes a type in its own package (internal/<area>/api.go) that implements its interface and
// reads path values with r.PathValue; cmd/flow passes it in Areas. Nobody edits routes.go for that.

// Auth is the auth area: sign-in through kit/auth.
type Auth interface {
	GetAuthSession(w http.ResponseWriter, r *http.Request)
	AuthLogin(w http.ResponseWriter, r *http.Request)
	AuthCallback(w http.ResponseWriter, r *http.Request)
	AuthLogout(w http.ResponseWriter, r *http.Request)
}

// Profile is the profile area.
type Profile interface {
	GetProfile(w http.ResponseWriter, r *http.Request)
	UpdateProfile(w http.ResponseWriter, r *http.Request)
	SyncConfigRepo(w http.ResponseWriter, r *http.Request)
}

// Connections is the connections area: GitHub App, API keys, Claude sign-in state.
type Connections interface {
	GetConnections(w http.ResponseWriter, r *http.Request)
	StartGitHubDeviceFlow(w http.ResponseWriter, r *http.Request)
	PollGitHubDeviceFlow(w http.ResponseWriter, r *http.Request)
	DisconnectGitHub(w http.ResponseWriter, r *http.Request)
	CreateAPIKey(w http.ResponseWriter, r *http.Request)
	DeleteAPIKey(w http.ResponseWriter, r *http.Request)
	ListGitHubRepos(w http.ResponseWriter, r *http.Request)
	ListGitHubInstallations(w http.ResponseWriter, r *http.Request)
}

// Projects is the projects area.
type Projects interface {
	ListProjects(w http.ResponseWriter, r *http.Request)
	CreateProject(w http.ResponseWriter, r *http.Request)
	GetProject(w http.ResponseWriter, r *http.Request)
	UpdateProject(w http.ResponseWriter, r *http.Request)
	DeleteProject(w http.ResponseWriter, r *http.Request)
	AddProjectRepo(w http.ResponseWriter, r *http.Request)
	RemoveProjectRepo(w http.ResponseWriter, r *http.Request)
	RetrySetup(w http.ResponseWriter, r *http.Request)
}

// Sandboxes is the sandboxes area.
type Sandboxes interface {
	GetSandbox(w http.ResponseWriter, r *http.Request)
	StartSandbox(w http.ResponseWriter, r *http.Request)
	StopSandbox(w http.ResponseWriter, r *http.Request)
	RebuildSandbox(w http.ResponseWriter, r *http.Request)
	MarkSandboxUpdateSeen(w http.ResponseWriter, r *http.Request)
	GetSetupLog(w http.ResponseWriter, r *http.Request)
	ReadSandboxJournal(w http.ResponseWriter, r *http.Request)
}

// Sessions is the sessions area.
type Sessions interface {
	ListAgents(w http.ResponseWriter, r *http.Request)
	ListSessions(w http.ResponseWriter, r *http.Request)
	CreateSession(w http.ResponseWriter, r *http.Request)
	GetSession(w http.ResponseWriter, r *http.Request)
	UpdateSession(w http.ResponseWriter, r *http.Request)
	ArchiveSession(w http.ResponseWriter, r *http.Request)
	CheckArchive(w http.ResponseWriter, r *http.Request)
	GetSessionRecap(w http.ResponseWriter, r *http.Request)
	GetSessionRoles(w http.ResponseWriter, r *http.Request)
	MarkSessionSeen(w http.ResponseWriter, r *http.Request)
}

// Timeline is the timeline area: event streams, messages, commands, replies.
type Timeline interface {
	StreamAppEvents(w http.ResponseWriter, r *http.Request)
	StreamSessionEvents(w http.ResponseWriter, r *http.Request)
	ReadSessionLog(w http.ResponseWriter, r *http.Request)
	SendMessage(w http.ResponseWriter, r *http.Request)
	UploadAttachment(w http.ResponseWriter, r *http.Request)
	ReadAttachment(w http.ResponseWriter, r *http.Request)
	SendQueuedNow(w http.ResponseWriter, r *http.Request)
	RemoveQueued(w http.ResponseWriter, r *http.Request)
	ReadTaskOutput(w http.ResponseWriter, r *http.Request)
	InterruptTurn(w http.ResponseWriter, r *http.Request)
	ReplyPermission(w http.ResponseWriter, r *http.Request)
	ProvideSecret(w http.ResponseWriter, r *http.Request)
	ReplyQuestion(w http.ResponseWriter, r *http.Request)
	ReplyPlan(w http.ResponseWriter, r *http.Request)
	OverrideCourse(w http.ResponseWriter, r *http.Request)
}

// Schedules is the schedules area: sessions the server starts unattended, and their runs.
type Schedules interface {
	ListSchedules(w http.ResponseWriter, r *http.Request)
	CreateSchedule(w http.ResponseWriter, r *http.Request)
	ParseSchedule(w http.ResponseWriter, r *http.Request)
	GetSchedule(w http.ResponseWriter, r *http.Request)
	UpdateSchedule(w http.ResponseWriter, r *http.Request)
	DeleteSchedule(w http.ResponseWriter, r *http.Request)
	RunSchedule(w http.ResponseWriter, r *http.Request)
	ListScheduleRuns(w http.ResponseWriter, r *http.Request)
	AcknowledgeSchedule(w http.ResponseWriter, r *http.Request)
}

// Signals is the signals area: findings an outside system pushes in, and the sessions they start.
type Signals interface {
	ReceiveRadarSignal(w http.ResponseWriter, r *http.Request)
	ListSignals(w http.ResponseWriter, r *http.Request)
	GetSignal(w http.ResponseWriter, r *http.Request)
	AcknowledgeSignal(w http.ResponseWriter, r *http.Request)
	GetSignalSettings(w http.ResponseWriter, r *http.Request)
	UpdateSignalSettings(w http.ResponseWriter, r *http.Request)
	CreateSignalToken(w http.ResponseWriter, r *http.Request)
}

// Usage is the usage area: what a session used, from the usage ledger.
type Usage interface {
	GetSessionUsage(w http.ResponseWriter, r *http.Request)
	GetUsage(w http.ResponseWriter, r *http.Request)
	GetUsageLimits(w http.ResponseWriter, r *http.Request)
}

// Review is the review area: diffs.
type Review interface {
	GetSessionDiff(w http.ResponseWriter, r *http.Request)
}

// Terminals is the terminals area.
type Terminals interface {
	CreateTerminal(w http.ResponseWriter, r *http.Request)
	AttachTerminal(w http.ResponseWriter, r *http.Request)
}

// Previews is the previews area (the API side; the preview hosts are Options.Preview).
type Previews interface {
	ListPreviews(w http.ResponseWriter, r *http.Request)
	CreatePreviewTicket(w http.ResponseWriter, r *http.Request)
	ReadPreviewLog(w http.ResponseWriter, r *http.Request)
	ReadPreviewImage(w http.ResponseWriter, r *http.Request)
}

// Harnesses is the harnesses area: the agent CLIs' pinned and upstream versions.
type Harnesses interface {
	ListHarnesses(w http.ResponseWriter, r *http.Request)
}

// System is the system area: what the server and the sandbox use, now and over time, and operations figures.
type System interface {
	GetSystem(w http.ResponseWriter, r *http.Request)
	GetSystemHistory(w http.ResponseWriter, r *http.Request)
	GetSystemOperations(w http.ResponseWriter, r *http.Request)
}

// Logs is the logs area: the server's own stored log.
type Logs interface {
	ListLogs(w http.ResponseWriter, r *http.Request)
}

// Tokens is the tokens area: the owner's read-only API tokens.
type Tokens interface {
	ListAPITokens(w http.ResponseWriter, r *http.Request)
	CreateAPIToken(w http.ResponseWriter, r *http.Request)
	DeleteAPIToken(w http.ResponseWriter, r *http.Request)
}

// Ideas is the ideas area: the thoughts the owner keeps for a project.
type Ideas interface {
	ListProjectIdeas(w http.ResponseWriter, r *http.Request)
	CreateProjectIdea(w http.ResponseWriter, r *http.Request)
	UpdateIdea(w http.ResponseWriter, r *http.Request)
	DeleteIdea(w http.ResponseWriter, r *http.Request)
}

// Checks is the checks area: ship's gate runs per project and the flaky tests they show.
type Checks interface {
	ListFlakyTests(w http.ResponseWriter, r *http.Request)
}

// Decisions is the decisions area: the decision model's readings of the final replies of turns.
type Decisions interface {
	ListCourseDecisions(w http.ResponseWriter, r *http.Request)
}

// Deploy is the deploy area: the registered deploy servers and what runs on each.
type Deploy interface {
	ListDeployServers(w http.ResponseWriter, r *http.Request)
	CreateDeployServer(w http.ResponseWriter, r *http.Request)
	DeleteDeployServer(w http.ResponseWriter, r *http.Request)
	ListDeployTargets(w http.ResponseWriter, r *http.Request)
	StartDeploy(w http.ResponseWriter, r *http.Request)
	GetDeployRun(w http.ResponseWriter, r *http.Request)
}

// MCPServers is the mcp area: the http MCP servers the owner defines and the projects each is active in.
type MCPServers interface {
	ListMcpServers(w http.ResponseWriter, r *http.Request)
	CreateMcpServer(w http.ResponseWriter, r *http.Request)
	UpdateMcpServer(w http.ResponseWriter, r *http.Request)
	DeleteMcpServer(w http.ResponseWriter, r *http.Request)
	ActivateProjectMcpServer(w http.ResponseWriter, r *http.Request)
	DeactivateProjectMcpServer(w http.ResponseWriter, r *http.Request)
}

// Notifications is the notifications area: push subscriptions of the owner's browsers and the tabs in front.
type Notifications interface {
	GetPush(w http.ResponseWriter, r *http.Request)
	SavePushSubscription(w http.ResponseWriter, r *http.Request)
	DeletePushSubscription(w http.ResponseWriter, r *http.Request)
	TestPush(w http.ResponseWriter, r *http.Request)
	MarkPresence(w http.ResponseWriter, r *http.Request)
}

// Egress is the egress area: the sandbox's way out through Flow (mode, host rules, target log, open questions).
type Egress interface {
	GetEgress(w http.ResponseWriter, r *http.Request)
	CheckEgress(w http.ResponseWriter, r *http.Request)
	SetEgressMode(w http.ResponseWriter, r *http.Request)
	ListEgressRules(w http.ResponseWriter, r *http.Request)
	CreateEgressRule(w http.ResponseWriter, r *http.Request)
	DeleteEgressRule(w http.ResponseWriter, r *http.Request)
	ListEgressAllowances(w http.ResponseWriter, r *http.Request)
	CreateEgressAllowance(w http.ResponseWriter, r *http.Request)
	EndEgressAllowance(w http.ResponseWriter, r *http.Request)
	ListEgressLog(w http.ResponseWriter, r *http.Request)
	ListEgressAsks(w http.ResponseWriter, r *http.Request)
	AnswerEgressAsk(w http.ResponseWriter, r *http.Request)
	GetEgressUnapproved(w http.ResponseWriter, r *http.Request)
	GetEgressUnseen(w http.ResponseWriter, r *http.Request)
	MarkEgressSeen(w http.ResponseWriter, r *http.Request)
}

// Chats is the chats area: the Flow chat, a question-and-answer thread across all projects.
type Chats interface {
	ListChats(w http.ResponseWriter, r *http.Request)
	CreateChat(w http.ResponseWriter, r *http.Request)
	AskChat(w http.ResponseWriter, r *http.Request)
	StreamChatEvents(w http.ResponseWriter, r *http.Request)
	InterruptChat(w http.ResponseWriter, r *http.Request)
	MarkChatSeen(w http.ResponseWriter, r *http.Request)
	ReadChatFile(w http.ResponseWriter, r *http.Request)
	GetChatProposal(w http.ResponseWriter, r *http.Request)
	ApplyChatProposal(w http.ResponseWriter, r *http.Request)
}

// Areas holds one implementation per area; a nil one answers not_implemented.
type Areas struct {
	Auth          Auth
	Profile       Profile
	Connections   Connections
	Projects      Projects
	Sandboxes     Sandboxes
	Sessions      Sessions
	Timeline      Timeline
	Schedules     Schedules
	Signals       Signals
	Usage         Usage
	Review        Review
	Terminals     Terminals
	Previews      Previews
	Harnesses     Harnesses
	System        System
	Logs          Logs
	Tokens        Tokens
	Ideas         Ideas
	Checks        Checks
	Decisions     Decisions
	Deploy        Deploy
	MCPServers    MCPServers
	Notifications Notifications
	Egress        Egress
	Chats         Chats
}

// Guard admits the owner: it wraps every route the spec does not mark public (security: []). The auth area
// implements it with kit/auth's session cookie. token says the route also takes a read-only API token (the spec's
// security lists apiToken), for GET only.
type Guard interface {
	Require(next http.Handler, token bool) http.Handler
}

// NotImplemented answers every operation with 501 and code not_implemented; it is every area's default, and the
// default Guard, so an unwired server fails closed.
type NotImplemented struct{}

func (NotImplemented) answer(w http.ResponseWriter) { WriteError(w, errNotImplemented) }

// Require implements Guard: nothing passes.
func (n NotImplemented) Require(http.Handler, bool) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { n.answer(w) })
}

// GetAuthSession answers not_implemented.
func (n NotImplemented) GetAuthSession(w http.ResponseWriter, _ *http.Request) { n.answer(w) }

// AuthLogin answers not_implemented.
func (n NotImplemented) AuthLogin(w http.ResponseWriter, _ *http.Request) { n.answer(w) }

// AuthCallback answers not_implemented.
func (n NotImplemented) AuthCallback(w http.ResponseWriter, _ *http.Request) { n.answer(w) }

// AuthLogout answers not_implemented.
func (n NotImplemented) AuthLogout(w http.ResponseWriter, _ *http.Request) { n.answer(w) }

// GetProfile answers not_implemented.
func (n NotImplemented) GetProfile(w http.ResponseWriter, _ *http.Request) { n.answer(w) }

// UpdateProfile answers not_implemented.
func (n NotImplemented) UpdateProfile(w http.ResponseWriter, _ *http.Request) { n.answer(w) }

// SyncConfigRepo answers not_implemented.
func (n NotImplemented) SyncConfigRepo(w http.ResponseWriter, _ *http.Request) { n.answer(w) }

// GetConnections answers not_implemented.
func (n NotImplemented) GetConnections(w http.ResponseWriter, _ *http.Request) { n.answer(w) }

// StartGitHubDeviceFlow answers not_implemented.
func (n NotImplemented) StartGitHubDeviceFlow(w http.ResponseWriter, _ *http.Request) { n.answer(w) }

// PollGitHubDeviceFlow answers not_implemented.
func (n NotImplemented) PollGitHubDeviceFlow(w http.ResponseWriter, _ *http.Request) { n.answer(w) }

// DisconnectGitHub answers not_implemented.
func (n NotImplemented) DisconnectGitHub(w http.ResponseWriter, _ *http.Request) { n.answer(w) }

// CreateAPIKey answers not_implemented.
func (n NotImplemented) CreateAPIKey(w http.ResponseWriter, _ *http.Request) { n.answer(w) }

// DeleteAPIKey answers not_implemented.
func (n NotImplemented) DeleteAPIKey(w http.ResponseWriter, _ *http.Request) { n.answer(w) }

// ListGitHubRepos answers not_implemented.
func (n NotImplemented) ListGitHubRepos(w http.ResponseWriter, _ *http.Request) { n.answer(w) }

// ListGitHubInstallations answers not_implemented.
func (n NotImplemented) ListGitHubInstallations(w http.ResponseWriter, _ *http.Request) { n.answer(w) }

// ListProjects answers not_implemented.
func (n NotImplemented) ListProjects(w http.ResponseWriter, _ *http.Request) { n.answer(w) }

// CreateProject answers not_implemented.
func (n NotImplemented) CreateProject(w http.ResponseWriter, _ *http.Request) { n.answer(w) }

// GetProject answers not_implemented.
func (n NotImplemented) GetProject(w http.ResponseWriter, _ *http.Request) { n.answer(w) }

// UpdateProject answers not_implemented.
func (n NotImplemented) UpdateProject(w http.ResponseWriter, _ *http.Request) { n.answer(w) }

// DeleteProject answers not_implemented.
func (n NotImplemented) DeleteProject(w http.ResponseWriter, _ *http.Request) { n.answer(w) }

// AddProjectRepo answers not_implemented.
func (n NotImplemented) AddProjectRepo(w http.ResponseWriter, _ *http.Request) { n.answer(w) }

// RemoveProjectRepo answers not_implemented.
func (n NotImplemented) RemoveProjectRepo(w http.ResponseWriter, _ *http.Request) { n.answer(w) }

// RetrySetup answers not_implemented.
func (n NotImplemented) RetrySetup(w http.ResponseWriter, _ *http.Request) { n.answer(w) }

// GetSandbox answers not_implemented.
func (n NotImplemented) GetSandbox(w http.ResponseWriter, _ *http.Request) { n.answer(w) }

// StartSandbox answers not_implemented.
func (n NotImplemented) StartSandbox(w http.ResponseWriter, _ *http.Request) { n.answer(w) }

// StopSandbox answers not_implemented.
func (n NotImplemented) StopSandbox(w http.ResponseWriter, _ *http.Request) { n.answer(w) }

// RebuildSandbox answers not_implemented.
func (n NotImplemented) RebuildSandbox(w http.ResponseWriter, _ *http.Request) { n.answer(w) }

// MarkSandboxUpdateSeen answers not_implemented.
func (n NotImplemented) MarkSandboxUpdateSeen(w http.ResponseWriter, _ *http.Request) { n.answer(w) }

// GetSetupLog answers not_implemented.
func (n NotImplemented) GetSetupLog(w http.ResponseWriter, _ *http.Request) { n.answer(w) }

// ReadSandboxJournal answers not_implemented.
func (n NotImplemented) ReadSandboxJournal(w http.ResponseWriter, _ *http.Request) { n.answer(w) }

// ListAgents answers not_implemented.
func (n NotImplemented) ListAgents(w http.ResponseWriter, _ *http.Request) { n.answer(w) }

// ListSessions answers not_implemented.
func (n NotImplemented) ListSessions(w http.ResponseWriter, _ *http.Request) { n.answer(w) }

// CreateSession answers not_implemented.
func (n NotImplemented) CreateSession(w http.ResponseWriter, _ *http.Request) { n.answer(w) }

// GetSession answers not_implemented.
func (n NotImplemented) GetSession(w http.ResponseWriter, _ *http.Request) { n.answer(w) }

// UpdateSession answers not_implemented.
func (n NotImplemented) UpdateSession(w http.ResponseWriter, _ *http.Request) { n.answer(w) }

// ArchiveSession answers not_implemented.
func (n NotImplemented) ArchiveSession(w http.ResponseWriter, _ *http.Request) { n.answer(w) }

// CheckArchive answers not_implemented.
func (n NotImplemented) CheckArchive(w http.ResponseWriter, _ *http.Request) { n.answer(w) }

// GetSessionRecap answers not_implemented.
func (n NotImplemented) GetSessionRecap(w http.ResponseWriter, _ *http.Request) { n.answer(w) }

// GetSessionRoles answers not_implemented.
func (n NotImplemented) GetSessionRoles(w http.ResponseWriter, _ *http.Request) { n.answer(w) }

// MarkSessionSeen answers not_implemented.
func (n NotImplemented) MarkSessionSeen(w http.ResponseWriter, _ *http.Request) { n.answer(w) }

// StreamAppEvents answers not_implemented.
func (n NotImplemented) StreamAppEvents(w http.ResponseWriter, _ *http.Request) { n.answer(w) }

// StreamSessionEvents answers not_implemented.
func (n NotImplemented) StreamSessionEvents(w http.ResponseWriter, _ *http.Request) { n.answer(w) }

// ReadSessionLog answers not_implemented.
func (n NotImplemented) ReadSessionLog(w http.ResponseWriter, _ *http.Request) { n.answer(w) }

// SendMessage answers not_implemented.
func (n NotImplemented) SendMessage(w http.ResponseWriter, _ *http.Request) { n.answer(w) }

// UploadAttachment answers not_implemented.
func (n NotImplemented) UploadAttachment(w http.ResponseWriter, _ *http.Request) { n.answer(w) }

// ReadAttachment answers not_implemented.
func (n NotImplemented) ReadAttachment(w http.ResponseWriter, _ *http.Request) { n.answer(w) }

// SendQueuedNow answers not_implemented.
func (n NotImplemented) SendQueuedNow(w http.ResponseWriter, _ *http.Request) { n.answer(w) }

// RemoveQueued answers not_implemented.
func (n NotImplemented) RemoveQueued(w http.ResponseWriter, _ *http.Request) { n.answer(w) }

// ReadTaskOutput answers not_implemented.
func (n NotImplemented) ReadTaskOutput(w http.ResponseWriter, _ *http.Request) { n.answer(w) }

// InterruptTurn answers not_implemented.
func (n NotImplemented) InterruptTurn(w http.ResponseWriter, _ *http.Request) { n.answer(w) }

// ReplyPermission answers not_implemented.
func (n NotImplemented) ReplyPermission(w http.ResponseWriter, _ *http.Request) { n.answer(w) }

// ProvideSecret answers not_implemented.
func (n NotImplemented) ProvideSecret(w http.ResponseWriter, _ *http.Request) { n.answer(w) }

// ReplyQuestion answers not_implemented.
func (n NotImplemented) ReplyQuestion(w http.ResponseWriter, _ *http.Request) { n.answer(w) }

// ReplyPlan answers not_implemented.
func (n NotImplemented) ReplyPlan(w http.ResponseWriter, _ *http.Request) { n.answer(w) }

// OverrideCourse answers not_implemented.
func (n NotImplemented) OverrideCourse(w http.ResponseWriter, _ *http.Request) { n.answer(w) }

// ListSchedules answers not_implemented.
func (n NotImplemented) ListSchedules(w http.ResponseWriter, _ *http.Request) { n.answer(w) }

// CreateSchedule answers not_implemented.
func (n NotImplemented) CreateSchedule(w http.ResponseWriter, _ *http.Request) { n.answer(w) }

// ParseSchedule answers not_implemented.
func (n NotImplemented) ParseSchedule(w http.ResponseWriter, _ *http.Request) { n.answer(w) }

// GetSchedule answers not_implemented.
func (n NotImplemented) GetSchedule(w http.ResponseWriter, _ *http.Request) { n.answer(w) }

// UpdateSchedule answers not_implemented.
func (n NotImplemented) UpdateSchedule(w http.ResponseWriter, _ *http.Request) { n.answer(w) }

// DeleteSchedule answers not_implemented.
func (n NotImplemented) DeleteSchedule(w http.ResponseWriter, _ *http.Request) { n.answer(w) }

// RunSchedule answers not_implemented.
func (n NotImplemented) RunSchedule(w http.ResponseWriter, _ *http.Request) { n.answer(w) }

// ListScheduleRuns answers not_implemented.
func (n NotImplemented) ListScheduleRuns(w http.ResponseWriter, _ *http.Request) { n.answer(w) }

// AcknowledgeSchedule answers not_implemented.
func (n NotImplemented) AcknowledgeSchedule(w http.ResponseWriter, _ *http.Request) { n.answer(w) }

// ReceiveRadarSignal answers not_implemented.
func (n NotImplemented) ReceiveRadarSignal(w http.ResponseWriter, _ *http.Request) { n.answer(w) }

// ListSignals answers not_implemented.
func (n NotImplemented) ListSignals(w http.ResponseWriter, _ *http.Request) { n.answer(w) }

// GetSignal answers not_implemented.
func (n NotImplemented) GetSignal(w http.ResponseWriter, _ *http.Request) { n.answer(w) }

// AcknowledgeSignal answers not_implemented.
func (n NotImplemented) AcknowledgeSignal(w http.ResponseWriter, _ *http.Request) { n.answer(w) }

// GetSignalSettings answers not_implemented.
func (n NotImplemented) GetSignalSettings(w http.ResponseWriter, _ *http.Request) { n.answer(w) }

// UpdateSignalSettings answers not_implemented.
func (n NotImplemented) UpdateSignalSettings(w http.ResponseWriter, _ *http.Request) { n.answer(w) }

// CreateSignalToken answers not_implemented.
func (n NotImplemented) CreateSignalToken(w http.ResponseWriter, _ *http.Request) { n.answer(w) }

// GetSessionUsage answers not_implemented.
func (n NotImplemented) GetSessionUsage(w http.ResponseWriter, _ *http.Request) { n.answer(w) }

// GetUsage answers not_implemented.
func (n NotImplemented) GetUsage(w http.ResponseWriter, _ *http.Request) { n.answer(w) }

// GetUsageLimits answers not_implemented.
func (n NotImplemented) GetUsageLimits(w http.ResponseWriter, _ *http.Request) { n.answer(w) }

// GetSessionDiff answers not_implemented.
func (n NotImplemented) GetSessionDiff(w http.ResponseWriter, _ *http.Request) { n.answer(w) }

// CreateTerminal answers not_implemented.
func (n NotImplemented) CreateTerminal(w http.ResponseWriter, _ *http.Request) { n.answer(w) }

// AttachTerminal answers not_implemented.
func (n NotImplemented) AttachTerminal(w http.ResponseWriter, _ *http.Request) { n.answer(w) }

// ListPreviews answers not_implemented.
func (n NotImplemented) ListPreviews(w http.ResponseWriter, _ *http.Request) { n.answer(w) }

// CreatePreviewTicket answers not_implemented.
func (n NotImplemented) CreatePreviewTicket(w http.ResponseWriter, _ *http.Request) { n.answer(w) }

// ReadPreviewLog answers not_implemented.
func (n NotImplemented) ReadPreviewLog(w http.ResponseWriter, _ *http.Request) { n.answer(w) }

// ReadPreviewImage answers not_implemented.
func (n NotImplemented) ReadPreviewImage(w http.ResponseWriter, _ *http.Request) { n.answer(w) }

// ListHarnesses answers not_implemented.
func (n NotImplemented) ListHarnesses(w http.ResponseWriter, _ *http.Request) { n.answer(w) }

// GetSystem answers not_implemented.
func (n NotImplemented) GetSystem(w http.ResponseWriter, _ *http.Request) { n.answer(w) }

// GetSystemHistory answers not_implemented.
func (n NotImplemented) GetSystemHistory(w http.ResponseWriter, _ *http.Request) { n.answer(w) }

// GetSystemOperations answers not_implemented.
func (n NotImplemented) GetSystemOperations(w http.ResponseWriter, _ *http.Request) { n.answer(w) }

// ListLogs answers not_implemented.
func (n NotImplemented) ListLogs(w http.ResponseWriter, _ *http.Request) { n.answer(w) }

// ListAPITokens answers not_implemented.
func (n NotImplemented) ListAPITokens(w http.ResponseWriter, _ *http.Request) { n.answer(w) }

// CreateAPIToken answers not_implemented.
func (n NotImplemented) CreateAPIToken(w http.ResponseWriter, _ *http.Request) { n.answer(w) }

// DeleteAPIToken answers not_implemented.
func (n NotImplemented) DeleteAPIToken(w http.ResponseWriter, _ *http.Request) { n.answer(w) }

// ListProjectIdeas answers not_implemented.
func (n NotImplemented) ListProjectIdeas(w http.ResponseWriter, _ *http.Request) { n.answer(w) }

// CreateProjectIdea answers not_implemented.
func (n NotImplemented) CreateProjectIdea(w http.ResponseWriter, _ *http.Request) { n.answer(w) }

// UpdateIdea answers not_implemented.
func (n NotImplemented) UpdateIdea(w http.ResponseWriter, _ *http.Request) { n.answer(w) }

// DeleteIdea answers not_implemented.
func (n NotImplemented) DeleteIdea(w http.ResponseWriter, _ *http.Request) { n.answer(w) }

// ListFlakyTests answers not_implemented.
func (n NotImplemented) ListFlakyTests(w http.ResponseWriter, _ *http.Request) { n.answer(w) }

// ListCourseDecisions answers not_implemented.
func (n NotImplemented) ListCourseDecisions(w http.ResponseWriter, _ *http.Request) { n.answer(w) }

// ListDeployTargets answers not_implemented.
func (n NotImplemented) ListDeployTargets(w http.ResponseWriter, _ *http.Request) { n.answer(w) }

// StartDeploy answers not_implemented.
func (n NotImplemented) StartDeploy(w http.ResponseWriter, _ *http.Request) { n.answer(w) }

// GetDeployRun answers not_implemented.
func (n NotImplemented) GetDeployRun(w http.ResponseWriter, _ *http.Request) { n.answer(w) }

// ListDeployServers answers not_implemented.
func (n NotImplemented) ListDeployServers(w http.ResponseWriter, _ *http.Request) { n.answer(w) }

// CreateDeployServer answers not_implemented.
func (n NotImplemented) CreateDeployServer(w http.ResponseWriter, _ *http.Request) { n.answer(w) }

// DeleteDeployServer answers not_implemented.
func (n NotImplemented) DeleteDeployServer(w http.ResponseWriter, _ *http.Request) { n.answer(w) }

// ListMcpServers answers not_implemented.
func (n NotImplemented) ListMcpServers(w http.ResponseWriter, _ *http.Request) { n.answer(w) }

// CreateMcpServer answers not_implemented.
func (n NotImplemented) CreateMcpServer(w http.ResponseWriter, _ *http.Request) { n.answer(w) }

// UpdateMcpServer answers not_implemented.
func (n NotImplemented) UpdateMcpServer(w http.ResponseWriter, _ *http.Request) { n.answer(w) }

// DeleteMcpServer answers not_implemented.
func (n NotImplemented) DeleteMcpServer(w http.ResponseWriter, _ *http.Request) { n.answer(w) }

// ActivateProjectMcpServer answers not_implemented.
func (n NotImplemented) ActivateProjectMcpServer(w http.ResponseWriter, _ *http.Request) { n.answer(w) }

// DeactivateProjectMcpServer answers not_implemented.
func (n NotImplemented) DeactivateProjectMcpServer(w http.ResponseWriter, _ *http.Request) {
	n.answer(w)
}

// GetPush answers not_implemented.
func (n NotImplemented) GetPush(w http.ResponseWriter, _ *http.Request) { n.answer(w) }

// SavePushSubscription answers not_implemented.
func (n NotImplemented) SavePushSubscription(w http.ResponseWriter, _ *http.Request) { n.answer(w) }

// DeletePushSubscription answers not_implemented.
func (n NotImplemented) DeletePushSubscription(w http.ResponseWriter, _ *http.Request) { n.answer(w) }

// TestPush answers not_implemented.
func (n NotImplemented) TestPush(w http.ResponseWriter, _ *http.Request) { n.answer(w) }

// MarkPresence answers not_implemented.
func (n NotImplemented) MarkPresence(w http.ResponseWriter, _ *http.Request) { n.answer(w) }

// GetEgress answers not_implemented.
func (n NotImplemented) GetEgress(w http.ResponseWriter, _ *http.Request) { n.answer(w) }

// CheckEgress answers not_implemented.
func (n NotImplemented) CheckEgress(w http.ResponseWriter, _ *http.Request) { n.answer(w) }

// SetEgressMode answers not_implemented.
func (n NotImplemented) SetEgressMode(w http.ResponseWriter, _ *http.Request) { n.answer(w) }

// ListEgressRules answers not_implemented.
func (n NotImplemented) ListEgressRules(w http.ResponseWriter, _ *http.Request) { n.answer(w) }

// CreateEgressRule answers not_implemented.
func (n NotImplemented) CreateEgressRule(w http.ResponseWriter, _ *http.Request) { n.answer(w) }

// DeleteEgressRule answers not_implemented.
func (n NotImplemented) DeleteEgressRule(w http.ResponseWriter, _ *http.Request) { n.answer(w) }

// ListEgressAllowances answers not_implemented.
func (n NotImplemented) ListEgressAllowances(w http.ResponseWriter, _ *http.Request) { n.answer(w) }

// CreateEgressAllowance answers not_implemented.
func (n NotImplemented) CreateEgressAllowance(w http.ResponseWriter, _ *http.Request) { n.answer(w) }

// EndEgressAllowance answers not_implemented.
func (n NotImplemented) EndEgressAllowance(w http.ResponseWriter, _ *http.Request) { n.answer(w) }

// ListEgressLog answers not_implemented.
func (n NotImplemented) ListEgressLog(w http.ResponseWriter, _ *http.Request) { n.answer(w) }

// ListEgressAsks answers not_implemented.
func (n NotImplemented) ListEgressAsks(w http.ResponseWriter, _ *http.Request) { n.answer(w) }

// AnswerEgressAsk answers not_implemented.
func (n NotImplemented) AnswerEgressAsk(w http.ResponseWriter, _ *http.Request) { n.answer(w) }

// GetEgressUnapproved answers not_implemented.
func (n NotImplemented) GetEgressUnapproved(w http.ResponseWriter, _ *http.Request) { n.answer(w) }

// GetEgressUnseen answers not_implemented.
func (n NotImplemented) GetEgressUnseen(w http.ResponseWriter, _ *http.Request) { n.answer(w) }

// MarkEgressSeen answers not_implemented.
func (n NotImplemented) MarkEgressSeen(w http.ResponseWriter, _ *http.Request) { n.answer(w) }

// ListChats answers not_implemented.
func (n NotImplemented) ListChats(w http.ResponseWriter, _ *http.Request) { n.answer(w) }

// CreateChat answers not_implemented.
func (n NotImplemented) CreateChat(w http.ResponseWriter, _ *http.Request) { n.answer(w) }

// AskChat answers not_implemented.
func (n NotImplemented) AskChat(w http.ResponseWriter, _ *http.Request) { n.answer(w) }

// StreamChatEvents answers not_implemented.
func (n NotImplemented) StreamChatEvents(w http.ResponseWriter, _ *http.Request) { n.answer(w) }

// InterruptChat answers not_implemented.
func (n NotImplemented) InterruptChat(w http.ResponseWriter, _ *http.Request) { n.answer(w) }

// MarkChatSeen answers not_implemented.
func (n NotImplemented) MarkChatSeen(w http.ResponseWriter, _ *http.Request) { n.answer(w) }

// ReadChatFile answers not_implemented.
func (n NotImplemented) ReadChatFile(w http.ResponseWriter, _ *http.Request) { n.answer(w) }

// GetChatProposal answers not_implemented.
func (n NotImplemented) GetChatProposal(w http.ResponseWriter, _ *http.Request) { n.answer(w) }

// ApplyChatProposal answers not_implemented.
func (n NotImplemented) ApplyChatProposal(w http.ResponseWriter, _ *http.Request) { n.answer(w) }
