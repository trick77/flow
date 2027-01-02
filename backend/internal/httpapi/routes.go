package httpapi

import "net/http"

// Route is one operation of api/openapi.json, registered here and nowhere else. TestRoutesMatchTheSpec keeps the
// table and the spec equal: method, path, operationId, area, whether it skips the Guard and whether it takes a token.
type Route struct {
	Method      string
	Path        string
	OperationID string
	Area        string
	// Public routes skip the Guard (security: [] in the spec).
	Public bool
	// Token routes also admit a read-only API token, GET only (the spec's security lists apiToken).
	Token   bool
	handler func(a *Areas) http.HandlerFunc
}

// Routes is the registration table, in spec order.
var Routes = []Route{
	{"GET", "/api/auth/session", "getAuthSession", "auth", true, false, func(a *Areas) http.HandlerFunc { return a.Auth.GetAuthSession }},
	{"GET", "/api/auth/login", "authLogin", "auth", true, false, func(a *Areas) http.HandlerFunc { return a.Auth.AuthLogin }},
	{"GET", "/api/auth/callback", "authCallback", "auth", true, false, func(a *Areas) http.HandlerFunc { return a.Auth.AuthCallback }},
	{"POST", "/api/auth/logout", "authLogout", "auth", true, false, func(a *Areas) http.HandlerFunc { return a.Auth.AuthLogout }},

	{"GET", "/api/profile", "getProfile", "profile", false, false, func(a *Areas) http.HandlerFunc { return a.Profile.GetProfile }},
	{"PATCH", "/api/profile", "updateProfile", "profile", false, false, func(a *Areas) http.HandlerFunc { return a.Profile.UpdateProfile }},
	{"POST", "/api/profile/config-sync", "syncConfigRepo", "profile", false, false, func(a *Areas) http.HandlerFunc { return a.Profile.SyncConfigRepo }},

	{"GET", "/api/connections", "getConnections", "connections", false, false, func(a *Areas) http.HandlerFunc { return a.Connections.GetConnections }},
	{"POST", "/api/connections/github/device", "startGitHubDeviceFlow", "connections", false, false, func(a *Areas) http.HandlerFunc { return a.Connections.StartGitHubDeviceFlow }},
	{"POST", "/api/connections/github/device/poll", "pollGitHubDeviceFlow", "connections", false, false, func(a *Areas) http.HandlerFunc { return a.Connections.PollGitHubDeviceFlow }},
	{"DELETE", "/api/connections/github", "disconnectGitHub", "connections", false, false, func(a *Areas) http.HandlerFunc { return a.Connections.DisconnectGitHub }},
	{"POST", "/api/connections/api-keys", "createApiKey", "connections", false, false, func(a *Areas) http.HandlerFunc { return a.Connections.CreateAPIKey }},
	{"DELETE", "/api/connections/api-keys/{keyId}", "deleteApiKey", "connections", false, false, func(a *Areas) http.HandlerFunc { return a.Connections.DeleteAPIKey }},
	{"GET", "/api/github/repos", "listGitHubRepos", "connections", false, false, func(a *Areas) http.HandlerFunc { return a.Connections.ListGitHubRepos }},
	{"GET", "/api/github/installations", "listGitHubInstallations", "connections", false, false, func(a *Areas) http.HandlerFunc { return a.Connections.ListGitHubInstallations }},

	{"GET", "/api/projects", "listProjects", "projects", false, true, func(a *Areas) http.HandlerFunc { return a.Projects.ListProjects }},
	{"POST", "/api/projects", "createProject", "projects", false, false, func(a *Areas) http.HandlerFunc { return a.Projects.CreateProject }},
	{"GET", "/api/projects/{projectId}", "getProject", "projects", false, true, func(a *Areas) http.HandlerFunc { return a.Projects.GetProject }},
	{"PATCH", "/api/projects/{projectId}", "updateProject", "projects", false, false, func(a *Areas) http.HandlerFunc { return a.Projects.UpdateProject }},
	{"DELETE", "/api/projects/{projectId}", "deleteProject", "projects", false, false, func(a *Areas) http.HandlerFunc { return a.Projects.DeleteProject }},
	{"POST", "/api/projects/{projectId}/repos", "addProjectRepo", "projects", false, false, func(a *Areas) http.HandlerFunc { return a.Projects.AddProjectRepo }},
	{"DELETE", "/api/projects/{projectId}/repos/{repoId}", "removeProjectRepo", "projects", false, false, func(a *Areas) http.HandlerFunc { return a.Projects.RemoveProjectRepo }},
	{"POST", "/api/projects/{projectId}/setup/retry", "retrySetup", "projects", false, false, func(a *Areas) http.HandlerFunc { return a.Projects.RetrySetup }},

	{"GET", "/api/sandbox", "getSandbox", "sandboxes", false, true, func(a *Areas) http.HandlerFunc { return a.Sandboxes.GetSandbox }},
	{"POST", "/api/sandbox/start", "startSandbox", "sandboxes", false, false, func(a *Areas) http.HandlerFunc { return a.Sandboxes.StartSandbox }},
	{"POST", "/api/sandbox/stop", "stopSandbox", "sandboxes", false, false, func(a *Areas) http.HandlerFunc { return a.Sandboxes.StopSandbox }},
	{"POST", "/api/sandbox/rebuild", "rebuildSandbox", "sandboxes", false, false, func(a *Areas) http.HandlerFunc { return a.Sandboxes.RebuildSandbox }},
	{"POST", "/api/sandbox/auto-update/seen", "markSandboxUpdateSeen", "sandboxes", false, false, func(a *Areas) http.HandlerFunc { return a.Sandboxes.MarkSandboxUpdateSeen }},
	{"GET", "/api/sandbox/setup-log", "getSetupLog", "sandboxes", false, true, func(a *Areas) http.HandlerFunc { return a.Sandboxes.GetSetupLog }},
	{"GET", "/api/sandbox/journal", "readSandboxJournal", "sandboxes", false, true, func(a *Areas) http.HandlerFunc { return a.Sandboxes.ReadSandboxJournal }},

	{"GET", "/api/agents", "listAgents", "sessions", false, false, func(a *Areas) http.HandlerFunc { return a.Sessions.ListAgents }},
	{"GET", "/api/sessions", "listSessions", "sessions", false, true, func(a *Areas) http.HandlerFunc { return a.Sessions.ListSessions }},
	{"POST", "/api/sessions", "createSession", "sessions", false, false, func(a *Areas) http.HandlerFunc { return a.Sessions.CreateSession }},
	{"GET", "/api/sessions/{sessionId}", "getSession", "sessions", false, true, func(a *Areas) http.HandlerFunc { return a.Sessions.GetSession }},
	{"PATCH", "/api/sessions/{sessionId}", "updateSession", "sessions", false, false, func(a *Areas) http.HandlerFunc { return a.Sessions.UpdateSession }},
	{"DELETE", "/api/sessions/{sessionId}", "archiveSession", "sessions", false, false, func(a *Areas) http.HandlerFunc { return a.Sessions.ArchiveSession }},
	{"GET", "/api/sessions/{sessionId}/archive-check", "checkArchive", "sessions", false, false, func(a *Areas) http.HandlerFunc { return a.Sessions.CheckArchive }},
	{"GET", "/api/sessions/{sessionId}/recap", "getSessionRecap", "sessions", false, true, func(a *Areas) http.HandlerFunc { return a.Sessions.GetSessionRecap }},
	{"GET", "/api/sessions/{sessionId}/roles", "getSessionRoles", "sessions", false, true, func(a *Areas) http.HandlerFunc { return a.Sessions.GetSessionRoles }},
	{"POST", "/api/sessions/{sessionId}/seen", "markSessionSeen", "sessions", false, false, func(a *Areas) http.HandlerFunc { return a.Sessions.MarkSessionSeen }},

	{"GET", "/api/events", "streamAppEvents", "timeline", false, false, func(a *Areas) http.HandlerFunc { return a.Timeline.StreamAppEvents }},
	{"GET", "/api/sessions/{sessionId}/events", "streamSessionEvents", "timeline", false, false, func(a *Areas) http.HandlerFunc { return a.Timeline.StreamSessionEvents }},
	{"GET", "/api/sessions/{sessionId}/log", "readSessionLog", "timeline", false, true, func(a *Areas) http.HandlerFunc { return a.Timeline.ReadSessionLog }},
	{"GET", "/api/schedules", "listSchedules", "schedules", false, true, func(a *Areas) http.HandlerFunc { return a.Schedules.ListSchedules }},
	{"POST", "/api/schedules", "createSchedule", "schedules", false, false, func(a *Areas) http.HandlerFunc { return a.Schedules.CreateSchedule }},
	{"POST", "/api/schedules/parse", "parseSchedule", "schedules", false, false, func(a *Areas) http.HandlerFunc { return a.Schedules.ParseSchedule }},
	{"GET", "/api/schedules/{scheduleId}", "getSchedule", "schedules", false, true, func(a *Areas) http.HandlerFunc { return a.Schedules.GetSchedule }},
	{"PATCH", "/api/schedules/{scheduleId}", "updateSchedule", "schedules", false, false, func(a *Areas) http.HandlerFunc { return a.Schedules.UpdateSchedule }},
	{"DELETE", "/api/schedules/{scheduleId}", "deleteSchedule", "schedules", false, false, func(a *Areas) http.HandlerFunc { return a.Schedules.DeleteSchedule }},
	{"POST", "/api/schedules/{scheduleId}/run", "runSchedule", "schedules", false, false, func(a *Areas) http.HandlerFunc { return a.Schedules.RunSchedule }},
	{"GET", "/api/schedules/{scheduleId}/runs", "listScheduleRuns", "schedules", false, true, func(a *Areas) http.HandlerFunc { return a.Schedules.ListScheduleRuns }},
	{"POST", "/api/schedules/{scheduleId}/acknowledge", "acknowledgeSchedule", "schedules", false, false, func(a *Areas) http.HandlerFunc { return a.Schedules.AcknowledgeSchedule }},

	{"POST", "/api/signals/radar", "receiveRadarSignal", "signals", true, false, func(a *Areas) http.HandlerFunc { return a.Signals.ReceiveRadarSignal }},
	{"GET", "/api/signals", "listSignals", "signals", false, false, func(a *Areas) http.HandlerFunc { return a.Signals.ListSignals }},
	{"GET", "/api/signals/{signalId}", "getSignal", "signals", false, false, func(a *Areas) http.HandlerFunc { return a.Signals.GetSignal }},
	{"POST", "/api/signals/{signalId}/acknowledge", "acknowledgeSignal", "signals", false, false, func(a *Areas) http.HandlerFunc { return a.Signals.AcknowledgeSignal }},
	{"GET", "/api/signals/settings", "getSignalSettings", "signals", false, false, func(a *Areas) http.HandlerFunc { return a.Signals.GetSignalSettings }},
	{"PUT", "/api/signals/settings", "updateSignalSettings", "signals", false, false, func(a *Areas) http.HandlerFunc { return a.Signals.UpdateSignalSettings }},
	{"POST", "/api/signals/settings/token", "createSignalToken", "signals", false, false, func(a *Areas) http.HandlerFunc { return a.Signals.CreateSignalToken }},

	{"GET", "/api/usage", "getUsage", "usage", false, true, func(a *Areas) http.HandlerFunc { return a.Usage.GetUsage }},
	{"GET", "/api/usage/limits", "getUsageLimits", "usage", false, true, func(a *Areas) http.HandlerFunc { return a.Usage.GetUsageLimits }},
	{"GET", "/api/sessions/{sessionId}/usage", "getSessionUsage", "usage", false, true, func(a *Areas) http.HandlerFunc { return a.Usage.GetSessionUsage }},
	{"POST", "/api/sessions/{sessionId}/messages", "sendMessage", "timeline", false, false, func(a *Areas) http.HandlerFunc { return a.Timeline.SendMessage }},
	{"PUT", "/api/sessions/{sessionId}/attachments/{attachmentId}", "uploadAttachment", "timeline", false, false, func(a *Areas) http.HandlerFunc { return a.Timeline.UploadAttachment }},
	{"GET", "/api/sessions/{sessionId}/attachments/{attachmentId}", "readAttachment", "timeline", false, false, func(a *Areas) http.HandlerFunc { return a.Timeline.ReadAttachment }},
	{"POST", "/api/sessions/{sessionId}/queue/{messageId}/send-now", "sendQueuedNow", "timeline", false, false, func(a *Areas) http.HandlerFunc { return a.Timeline.SendQueuedNow }},
	{"DELETE", "/api/sessions/{sessionId}/queue/{messageId}", "removeQueued", "timeline", false, false, func(a *Areas) http.HandlerFunc { return a.Timeline.RemoveQueued }},
	{"GET", "/api/sessions/{sessionId}/tasks/{taskId}/output", "readTaskOutput", "timeline", false, false, func(a *Areas) http.HandlerFunc { return a.Timeline.ReadTaskOutput }},
	{"POST", "/api/sessions/{sessionId}/interrupt", "interruptTurn", "timeline", false, false, func(a *Areas) http.HandlerFunc { return a.Timeline.InterruptTurn }},
	{"POST", "/api/sessions/{sessionId}/permissions/{requestId}", "replyPermission", "timeline", false, false, func(a *Areas) http.HandlerFunc { return a.Timeline.ReplyPermission }},
	{"POST", "/api/sessions/{sessionId}/secrets/{requestId}", "provideSecret", "timeline", false, false, func(a *Areas) http.HandlerFunc { return a.Timeline.ProvideSecret }},
	{"POST", "/api/sessions/{sessionId}/questions/{requestId}", "replyQuestion", "timeline", false, false, func(a *Areas) http.HandlerFunc { return a.Timeline.ReplyQuestion }},
	{"POST", "/api/sessions/{sessionId}/plans/{requestId}", "replyPlan", "timeline", false, false, func(a *Areas) http.HandlerFunc { return a.Timeline.ReplyPlan }},

	{"GET", "/api/sessions/{sessionId}/repos/{repoId}/diff", "getSessionDiff", "review", false, false, func(a *Areas) http.HandlerFunc { return a.Review.GetSessionDiff }},
	{"POST", "/api/sessions/{sessionId}/course/override", "overrideCourse", "timeline", false, false, func(a *Areas) http.HandlerFunc { return a.Timeline.OverrideCourse }},

	{"POST", "/api/terminals", "createTerminal", "terminals", false, false, func(a *Areas) http.HandlerFunc { return a.Terminals.CreateTerminal }},
	{"GET", "/api/terminals/{terminalId}/ws", "attachTerminal", "terminals", false, false, func(a *Areas) http.HandlerFunc { return a.Terminals.AttachTerminal }},

	{"GET", "/api/sessions/{sessionId}/previews", "listPreviews", "previews", false, false, func(a *Areas) http.HandlerFunc { return a.Previews.ListPreviews }},
	{"GET", "/api/sessions/{sessionId}/preview-log", "readPreviewLog", "previews", false, true, func(a *Areas) http.HandlerFunc { return a.Previews.ReadPreviewLog }},
	{"GET", "/api/sessions/{sessionId}/preview-image", "readPreviewImage", "previews", false, false, func(a *Areas) http.HandlerFunc { return a.Previews.ReadPreviewImage }},
	{"POST", "/api/sessions/{sessionId}/previews/{port}/ticket", "createPreviewTicket", "previews", false, false, func(a *Areas) http.HandlerFunc { return a.Previews.CreatePreviewTicket }},

	{"GET", "/api/harnesses", "listHarnesses", "harnesses", false, true, func(a *Areas) http.HandlerFunc { return a.Harnesses.ListHarnesses }},

	{"GET", "/api/system", "getSystem", "system", false, true, func(a *Areas) http.HandlerFunc { return a.System.GetSystem }},
	{"GET", "/api/system/history", "getSystemHistory", "system", false, true, func(a *Areas) http.HandlerFunc { return a.System.GetSystemHistory }},
	{"GET", "/api/system/operations", "getSystemOperations", "system", false, true, func(a *Areas) http.HandlerFunc { return a.System.GetSystemOperations }},

	{"GET", "/api/logs", "listLogs", "logs", false, true, func(a *Areas) http.HandlerFunc { return a.Logs.ListLogs }},

	{"GET", "/api/tokens", "listApiTokens", "tokens", false, false, func(a *Areas) http.HandlerFunc { return a.Tokens.ListAPITokens }},
	{"POST", "/api/tokens", "createApiToken", "tokens", false, false, func(a *Areas) http.HandlerFunc { return a.Tokens.CreateAPIToken }},
	{"DELETE", "/api/tokens/{tokenId}", "deleteApiToken", "tokens", false, false, func(a *Areas) http.HandlerFunc { return a.Tokens.DeleteAPIToken }},

	{"GET", "/api/projects/{projectId}/ideas", "listProjectIdeas", "ideas", false, false, func(a *Areas) http.HandlerFunc { return a.Ideas.ListProjectIdeas }},
	{"POST", "/api/projects/{projectId}/ideas", "createProjectIdea", "ideas", false, false, func(a *Areas) http.HandlerFunc { return a.Ideas.CreateProjectIdea }},
	{"PATCH", "/api/ideas/{ideaId}", "updateIdea", "ideas", false, false, func(a *Areas) http.HandlerFunc { return a.Ideas.UpdateIdea }},
	{"DELETE", "/api/ideas/{ideaId}", "deleteIdea", "ideas", false, false, func(a *Areas) http.HandlerFunc { return a.Ideas.DeleteIdea }},

	{"GET", "/api/projects/{projectId}/flaky-tests", "listFlakyTests", "checks", false, true, func(a *Areas) http.HandlerFunc { return a.Checks.ListFlakyTests }},
	{"GET", "/api/course-decisions", "listCourseDecisions", "decisions", false, true, func(a *Areas) http.HandlerFunc { return a.Decisions.ListCourseDecisions }},

	{"GET", "/api/deploy/servers", "listDeployServers", "deploy", false, false, func(a *Areas) http.HandlerFunc { return a.Deploy.ListDeployServers }},
	{"POST", "/api/deploy/servers", "createDeployServer", "deploy", false, false, func(a *Areas) http.HandlerFunc { return a.Deploy.CreateDeployServer }},
	{"DELETE", "/api/deploy/servers/{serverId}", "deleteDeployServer", "deploy", false, false, func(a *Areas) http.HandlerFunc { return a.Deploy.DeleteDeployServer }},
	{"GET", "/api/deploy/servers/{serverId}/runs/{runId}", "getDeployRun", "deploy", false, false, func(a *Areas) http.HandlerFunc { return a.Deploy.GetDeployRun }},
	{"GET", "/api/deploy/targets", "listDeployTargets", "deploy", false, false, func(a *Areas) http.HandlerFunc { return a.Deploy.ListDeployTargets }},
	{"POST", "/api/projects/{projectId}/deploy", "startDeploy", "deploy", false, false, func(a *Areas) http.HandlerFunc { return a.Deploy.StartDeploy }},

	{"GET", "/api/mcp/servers", "listMcpServers", "mcp", false, false, func(a *Areas) http.HandlerFunc { return a.MCPServers.ListMcpServers }},
	{"POST", "/api/mcp/servers", "createMcpServer", "mcp", false, false, func(a *Areas) http.HandlerFunc { return a.MCPServers.CreateMcpServer }},
	{"PATCH", "/api/mcp/servers/{mcpServerId}", "updateMcpServer", "mcp", false, false, func(a *Areas) http.HandlerFunc { return a.MCPServers.UpdateMcpServer }},
	{"DELETE", "/api/mcp/servers/{mcpServerId}", "deleteMcpServer", "mcp", false, false, func(a *Areas) http.HandlerFunc { return a.MCPServers.DeleteMcpServer }},
	{"PUT", "/api/projects/{projectId}/mcp-servers/{mcpServerId}", "activateProjectMcpServer", "mcp", false, false, func(a *Areas) http.HandlerFunc { return a.MCPServers.ActivateProjectMcpServer }},
	{"DELETE", "/api/projects/{projectId}/mcp-servers/{mcpServerId}", "deactivateProjectMcpServer", "mcp", false, false, func(a *Areas) http.HandlerFunc { return a.MCPServers.DeactivateProjectMcpServer }},

	{"GET", "/api/push", "getPush", "notifications", false, false, func(a *Areas) http.HandlerFunc { return a.Notifications.GetPush }},
	{"PUT", "/api/push/subscription", "savePushSubscription", "notifications", false, false, func(a *Areas) http.HandlerFunc { return a.Notifications.SavePushSubscription }},
	{"DELETE", "/api/push/subscription", "deletePushSubscription", "notifications", false, false, func(a *Areas) http.HandlerFunc { return a.Notifications.DeletePushSubscription }},
	{"POST", "/api/push/test", "testPush", "notifications", false, false, func(a *Areas) http.HandlerFunc { return a.Notifications.TestPush }},
	{"POST", "/api/presence", "markPresence", "notifications", false, false, func(a *Areas) http.HandlerFunc { return a.Notifications.MarkPresence }},

	{"GET", "/api/egress", "getEgress", "egress", false, true, func(a *Areas) http.HandlerFunc { return a.Egress.GetEgress }},
	{"POST", "/api/egress/check", "checkEgress", "egress", false, false, func(a *Areas) http.HandlerFunc { return a.Egress.CheckEgress }},
	{"PUT", "/api/egress/mode", "setEgressMode", "egress", false, false, func(a *Areas) http.HandlerFunc { return a.Egress.SetEgressMode }},
	{"GET", "/api/egress/rules", "listEgressRules", "egress", false, true, func(a *Areas) http.HandlerFunc { return a.Egress.ListEgressRules }},
	{"POST", "/api/egress/rules", "createEgressRule", "egress", false, false, func(a *Areas) http.HandlerFunc { return a.Egress.CreateEgressRule }},
	{"DELETE", "/api/egress/rules/{ruleId}", "deleteEgressRule", "egress", false, false, func(a *Areas) http.HandlerFunc { return a.Egress.DeleteEgressRule }},
	{"GET", "/api/egress/allowances", "listEgressAllowances", "egress", false, false, func(a *Areas) http.HandlerFunc { return a.Egress.ListEgressAllowances }},
	{"POST", "/api/egress/allowances", "createEgressAllowance", "egress", false, false, func(a *Areas) http.HandlerFunc { return a.Egress.CreateEgressAllowance }},
	{"DELETE", "/api/egress/allowances/{allowanceId}", "endEgressAllowance", "egress", false, false, func(a *Areas) http.HandlerFunc { return a.Egress.EndEgressAllowance }},
	{"GET", "/api/egress/log", "listEgressLog", "egress", false, true, func(a *Areas) http.HandlerFunc { return a.Egress.ListEgressLog }},
	{"GET", "/api/egress/asks", "listEgressAsks", "egress", false, false, func(a *Areas) http.HandlerFunc { return a.Egress.ListEgressAsks }},
	{"POST", "/api/egress/asks/{askId}", "answerEgressAsk", "egress", false, false, func(a *Areas) http.HandlerFunc { return a.Egress.AnswerEgressAsk }},
	{"GET", "/api/egress/unapproved", "getEgressUnapproved", "egress", false, false, func(a *Areas) http.HandlerFunc { return a.Egress.GetEgressUnapproved }},
	{"GET", "/api/egress/unseen", "getEgressUnseen", "egress", false, false, func(a *Areas) http.HandlerFunc { return a.Egress.GetEgressUnseen }},
	{"POST", "/api/egress/seen", "markEgressSeen", "egress", false, false, func(a *Areas) http.HandlerFunc { return a.Egress.MarkEgressSeen }},

	{"GET", "/api/chats", "listChats", "chats", false, false, func(a *Areas) http.HandlerFunc { return a.Chats.ListChats }},
	{"POST", "/api/chats", "createChat", "chats", false, false, func(a *Areas) http.HandlerFunc { return a.Chats.CreateChat }},
	{"POST", "/api/chats/{chatId}/messages", "askChat", "chats", false, false, func(a *Areas) http.HandlerFunc { return a.Chats.AskChat }},
	{"GET", "/api/chats/{chatId}/events", "streamChatEvents", "chats", false, false, func(a *Areas) http.HandlerFunc { return a.Chats.StreamChatEvents }},
	{"POST", "/api/chats/{chatId}/interrupt", "interruptChat", "chats", false, false, func(a *Areas) http.HandlerFunc { return a.Chats.InterruptChat }},
	{"POST", "/api/chats/{chatId}/seen", "markChatSeen", "chats", false, false, func(a *Areas) http.HandlerFunc { return a.Chats.MarkChatSeen }},
	{"GET", "/api/chats/{chatId}/files/{name}", "readChatFile", "chats", false, false, func(a *Areas) http.HandlerFunc { return a.Chats.ReadChatFile }},
	{"GET", "/api/chats/{chatId}/proposals/{proposalId}", "getChatProposal", "chats", false, false, func(a *Areas) http.HandlerFunc { return a.Chats.GetChatProposal }},
	{"POST", "/api/chats/{chatId}/proposals/{proposalId}/apply", "applyChatProposal", "chats", false, false, func(a *Areas) http.HandlerFunc { return a.Chats.ApplyChatProposal }},
}

// withDefaults fills every nil area with NotImplemented.
func withDefaults(a Areas) *Areas {
	var n NotImplemented
	if a.Auth == nil {
		a.Auth = n
	}
	if a.Profile == nil {
		a.Profile = n
	}
	if a.Connections == nil {
		a.Connections = n
	}
	if a.Projects == nil {
		a.Projects = n
	}
	if a.Sandboxes == nil {
		a.Sandboxes = n
	}
	if a.Sessions == nil {
		a.Sessions = n
	}
	if a.Timeline == nil {
		a.Timeline = n
	}
	if a.Schedules == nil {
		a.Schedules = n
	}
	if a.Signals == nil {
		a.Signals = n
	}
	if a.Usage == nil {
		a.Usage = n
	}
	if a.Review == nil {
		a.Review = n
	}
	if a.Terminals == nil {
		a.Terminals = n
	}
	if a.Previews == nil {
		a.Previews = n
	}
	if a.Harnesses == nil {
		a.Harnesses = n
	}
	if a.System == nil {
		a.System = n
	}
	if a.Logs == nil {
		a.Logs = n
	}
	if a.Tokens == nil {
		a.Tokens = n
	}
	if a.Ideas == nil {
		a.Ideas = n
	}
	if a.Checks == nil {
		a.Checks = n
	}
	if a.Decisions == nil {
		a.Decisions = n
	}
	if a.Deploy == nil {
		a.Deploy = n
	}
	if a.MCPServers == nil {
		a.MCPServers = n
	}
	if a.Notifications == nil {
		a.Notifications = n
	}
	if a.Egress == nil {
		a.Egress = n
	}
	if a.Chats == nil {
		a.Chats = n
	}
	return &a
}

// register mounts every route on mux; non-public ones behind guard.
func register(mux *http.ServeMux, a *Areas, guard Guard) {
	for _, r := range Routes {
		var h http.Handler = r.handler(a)
		if !r.Public {
			h = guard.Require(h, r.Token)
		}
		mux.Handle(r.Method+" "+r.Path, h)
	}
}
