import {
  ERROR_CODE_VALUES,
  type AgentCatalog,
  type ApiKey,
  type ApiKeyCreate,
  type ApiToken,
  type ApiTokenCreate,
  type ApiTokenCreated,
  type ArchiveCheck,
  type Attachment,
  type AuthSession,
  type Chat,
  type ChatProposal,
  type ChatQuestion,
  type ConfigSync,
  type Connections,
  type CourseOverride,
  type DeployServer,
  type DeployServerCreate,
  type DeployRun,
  DeployServers,
  DeployStart,
  DeployTargets,
  type DeviceFlow,
  type Diff,
  type EgressAllowance,
  type EgressAllowanceCreate,
  type EgressAnswer,
  type EgressAnswerKind,
  type EgressAsk,
  type EgressLogEntry,
  type EgressMode,
  type EgressModeUpdate,
  type EgressOverview,
  type EgressRule,
  type EgressRuleCreate,
  type EgressSeen,
  type EgressUnapproved,
  type EgressUnseen,
  type EventPage,
  type ErrorCode,
  type FlakyTest,
  type GitHubConnection,
  type GitHubInstallations,
  type GitHubRepoList,
  type Harness,
  type Idea,
  type IdeaCreate,
  type IdeaUpdate,
  type InterruptRequest,
  type LogPage,
  type McpServer,
  type McpServerCreate,
  type McpServers,
  type McpServerUpdate,
  type MessageAccepted,
  type MessageCreate,
  type PlanAnswer,
  type PreviewList,
  type PreviewTicket,
  type Profile,
  type ProfileUpdate,
  type Project,
  type ProjectCreate,
  type ProjectList,
  type ProjectRepoAdd,
  type ProjectUpdate,
  type Presence,
  type PushConfig,
  type PushEndpoint,
  type PushSubscription,
  type QuestionAnswer,
  type ReplyDecision,
  type Sandbox,
  type Schedule,
  type ScheduleCreate,
  type ScheduleList,
  type ScheduleParse,
  type SchedulePreview,
  type ScheduleRun,
  type ScheduleRunList,
  type ScheduleUpdate,
  type SecretValue,
  type Session,
  type SessionCreate,
  type SessionList,
  type SessionUpdate,
  type SessionRoles,
  type SessionUsage,
  type SetupLog,
  type SignalDetail,
  type SignalList,
  type SignalSettings,
  type SignalSettingsUpdate,
  type SignalToken,
  type SystemHistory,
  type SystemOperations,
  type SystemStatus,
  type TaskOutput,
  type UsageLimits,
  type UsageReport,
} from "./types.gen";

// ApiError is a non-2xx answer (or no answer at all). code is one of the API's
// error codes; the UI shows t(code, { ns: "errors" }), never the detail.
// detailCode is the body's detail where an operation documents it as a code
// (the deploy server form's rules): the UI words it, never shows it as is.
// coded says the body carried one of the API's codes: the server's own answer.
// Without it (a reverse proxy's 502/504 page, no answer at all) code is
// internal by default, and nothing says what became of the request.
export class ApiError extends Error {
  readonly code: ErrorCode;
  readonly status: number;
  readonly field?: string;
  readonly coded: boolean;
  // archiveCheck says what an archive refused with work_would_be_lost would
  // lose.
  readonly archiveCheck?: ArchiveCheck;
  readonly detailCode?: string;

  constructor(
    code: ErrorCode,
    status: number,
    field?: string,
    coded = false,
    archiveCheck?: ArchiveCheck,
    detailCode?: string,
  ) {
    super(code);
    this.name = "ApiError";
    this.code = code;
    this.status = status;
    this.field = field;
    this.coded = coded;
    this.archiveCheck = archiveCheck;
    this.detailCode = detailCode;
  }
}

function isErrorCode(value: unknown): value is ErrorCode {
  return ERROR_CODE_VALUES.includes(value as ErrorCode);
}

// errorCode maps anything a call may throw to an error code: a network failure
// (fetch rejects) or a body without a known code reads as internal; the errors
// namespace has a sentence for exactly the API's codes.
export function errorCode(err: unknown): ErrorCode {
  return err instanceof ApiError ? err.code : "internal";
}

// answerLost: the request may have been carried out although no answer says
// so (no answer at all, or a server or proxy failure); a 501 is a refusal.
export function answerLost(err: unknown): boolean {
  if (!(err instanceof ApiError)) return true;
  if (err.code === "not_implemented") return false;
  return err.status === 0 || err.status >= 500;
}

async function failure(res: Response): Promise<ApiError> {
  let body: unknown = null;
  try {
    body = await res.json();
  } catch {
    // Not JSON (a proxy's HTML page, an empty body): no code to read.
  }
  const b = (body ?? {}) as {
    code?: unknown;
    field?: unknown;
    detail?: unknown;
    archiveCheck?: unknown;
  };
  const coded = isErrorCode(b.code);
  const code = coded ? (b.code as ErrorCode) : "internal";
  const field = typeof b.field === "string" ? b.field : undefined;
  const detailCode =
    coded && typeof b.detail === "string" && b.detail !== ""
      ? b.detail
      : undefined;
  const check =
    typeof b.archiveCheck === "object" && b.archiveCheck !== null
      ? (b.archiveCheck as ArchiveCheck)
      : undefined;
  return new ApiError(code, res.status, field, coded, check, detailCode);
}

const unauthenticatedListeners = new Set<() => void>();

// onUnauthenticated calls fn whenever an API call answers unauthenticated (the
// session expired or was cleared): the shell swaps to its sign-in screen.
// Returns the unsubscribe.
export function onUnauthenticated(fn: () => void): () => void {
  unauthenticatedListeners.add(fn);
  return () => {
    unauthenticatedListeners.delete(fn);
  };
}

// request is the one fetch every call goes through: JSON in, JSON out, a
// non-2xx answer thrown as ApiError. 204 and 202-without-body give undefined.
// signal aborts the request (the server sees its request context end); an
// aborted one rejects like a lost answer. keepalive lets the request outlive
// the page (a tab being closed).
export async function request<T>(
  method: string,
  path: string,
  body?: unknown,
  signal?: AbortSignal,
  keepalive = false,
): Promise<T> {
  const headers: Record<string, string> = { Accept: "application/json" };
  if (body !== undefined) {
    headers["Content-Type"] = "application/json";
  }
  const res = await call(path, {
    method,
    headers,
    body: body === undefined ? undefined : JSON.stringify(body),
    signal,
    ...(keepalive ? { keepalive: true } : {}),
  });
  if (res.status === 204) {
    return undefined as T;
  }
  const text = await res.text();
  return (text === "" ? undefined : JSON.parse(text)) as T;
}

// call is the fetch under request and the raw-body calls: same credentials,
// a non-2xx answer thrown as ApiError, unauthenticated told to the shell.
async function call(path: string, init: RequestInit): Promise<Response> {
  let res: Response;
  try {
    res = await fetch(path, { ...init, credentials: "same-origin" });
  } catch {
    throw new ApiError("internal", 0);
  }
  if (!res.ok) {
    const err = await failure(res);
    if (err.code === "unauthenticated") {
      unauthenticatedListeners.forEach((fn) => fn());
    }
    throw err;
  }
  return res;
}

// uploadAttachment stores an image's bytes under the session; the answer is
// the reference a message carries. A repeat with the same id is harmless.
export async function uploadAttachment(
  sessionId: string,
  attachmentId: string,
  body: Blob,
  name: string,
  signal?: AbortSignal,
): Promise<Attachment> {
  const res = await call(
    `/api/sessions/${seg(sessionId)}/attachments/${seg(attachmentId)}?name=${seg(name)}`,
    {
      method: "PUT",
      headers: {
        Accept: "application/json",
        "Content-Type": "application/octet-stream",
      },
      body,
      signal,
    },
  );
  try {
    return (await res.json()) as Attachment;
  } catch {
    throw new ApiError("internal", res.status);
  }
}

// fetchAttachment reads an attachment's image bytes back.
export async function fetchAttachment(
  sessionId: string,
  attachmentId: string,
  signal?: AbortSignal,
): Promise<Blob> {
  const res = await call(
    `/api/sessions/${seg(sessionId)}/attachments/${seg(attachmentId)}`,
    { method: "GET", signal },
  );
  try {
    return await res.blob();
  } catch {
    throw new ApiError("internal", 0);
  }
}

const seg = encodeURIComponent;

// LOGIN_PATH starts a sign-in: a browser navigation, not a fetch (it
// redirects to the identity provider).
export const LOGIN_PATH = "/api/auth/login";

export function getAuthSession(): Promise<AuthSession> {
  return request<AuthSession>("GET", "/api/auth/session");
}

export function logout(): Promise<void> {
  return request<void>("POST", "/api/auth/logout");
}

export function listProjects(): Promise<ProjectList> {
  return request<ProjectList>("GET", "/api/projects");
}

export function getProject(projectId: string): Promise<Project> {
  return request<Project>("GET", `/api/projects/${seg(projectId)}`);
}

export function listSessions(): Promise<SessionList> {
  return request<SessionList>("GET", "/api/sessions");
}

// listArchivedSessions lists the archived sessions (each with archivedAt),
// without their courses: nothing shows an archived one's.
export function listArchivedSessions(): Promise<SessionList> {
  return request<SessionList>(
    "GET",
    "/api/sessions?archived=true&course=false",
  );
}

export function getSession(sessionId: string): Promise<Session> {
  return request<Session>("GET", `/api/sessions/${seg(sessionId)}`);
}

// readSessionLogBefore is the page of the log's durable events up to seq
// before - 1, newest last, at most limit; sandbox_unavailable while the
// sandbox does not run (never started for it).
export function readSessionLogBefore(
  sessionId: string,
  before: number,
  limit: number,
  signal?: AbortSignal,
): Promise<EventPage> {
  return request<EventPage>(
    "GET",
    `/api/sessions/${seg(sessionId)}/log?before=${before}&limit=${limit}`,
    undefined,
    signal,
  );
}

// getSessionDiff is one worktree's diff against the commit it was cut from;
// sandbox_unavailable while the sandbox does not run (never started for it).
export function getSessionDiff(
  sessionId: string,
  repoId: string,
): Promise<Diff> {
  return request<Diff>(
    "GET",
    `/api/sessions/${seg(sessionId)}/repos/${seg(repoId)}/diff`,
  );
}

// listPreviews is the session's dev-server ports: the ones opened for it and
// what listens in its sandbox. not_implemented while previews are off on
// this server, sandbox_unavailable while the sandbox does not run.
export function listPreviews(sessionId: string): Promise<PreviewList> {
  return request<PreviewList>(
    "GET",
    `/api/sessions/${seg(sessionId)}/previews`,
  );
}

// previewImageUrl is the address an <img> loads an image of the session's
// directory from. to: its path as its preview address has it, still escaped;
// query and fragment are dropped. version: the browser shows a picture the
// page already holds under the same address, whatever its headers say; the
// server ignores it.
export function previewImageUrl(
  sessionId: string,
  to: string,
  version?: string,
): string {
  const path = to.split(/[?#]/)[0];
  const v = version === undefined ? "" : `&v=${seg(version)}`;
  return `/api/sessions/${seg(sessionId)}/preview-image?path=${seg(path)}${v}`;
}

// createPreviewTicket is a one-use URL that signs the browser in to the
// port's preview origin and lands on it; to: the path it lands on.
export function createPreviewTicket(
  sessionId: string,
  port: number,
  to?: string,
): Promise<PreviewTicket> {
  const query = to === undefined ? "" : `?to=${encodeURIComponent(to)}`;
  return request<PreviewTicket>(
    "POST",
    `/api/sessions/${seg(sessionId)}/previews/${port}/ticket${query}`,
  );
}

// createSession starts a session: worktrees on fresh origin/<default branch>,
// the agent, and the message as its first turn.
export function createSession(session: SessionCreate): Promise<Session> {
  return request<Session>("POST", "/api/sessions", session);
}

// listAgents is the agent catalog: providers with their models and whether
// they can run now, and the permission modes.
export function listAgents(): Promise<AgentCatalog> {
  return request<AgentCatalog>("GET", "/api/agents");
}

export function sendMessage(
  sessionId: string,
  message: MessageCreate,
): Promise<MessageAccepted> {
  return request<MessageAccepted>(
    "POST",
    `/api/sessions/${seg(sessionId)}/messages`,
    message,
  );
}

export function replyPermission(
  sessionId: string,
  requestId: string,
  decision: ReplyDecision,
): Promise<void> {
  return request<void>(
    "POST",
    `/api/sessions/${seg(sessionId)}/permissions/${seg(requestId)}`,
    { decision },
  );
}

// provideSecret hands the value a secret request asks for to the server,
// which writes it into the session's sandbox; the request then resolves with
// permission.resolved. Declining is replyPermission's deny.
export function provideSecret(
  sessionId: string,
  requestId: string,
  value: string,
): Promise<void> {
  const body: SecretValue = { value };
  return request<void>(
    "POST",
    `/api/sessions/${seg(sessionId)}/secrets/${seg(requestId)}`,
    body,
  );
}

// replyQuestion answers a question: the chosen options per question, or the
// text typed in the composer instead, or declines it ({ declined: true }).
export function replyQuestion(
  sessionId: string,
  requestId: string,
  answer: QuestionAnswer,
): Promise<void> {
  return request<void>(
    "POST",
    `/api/sessions/${seg(sessionId)}/questions/${seg(requestId)}`,
    answer,
  );
}

// replyPlan approves a plan (optionally in another mode) or keeps planning
// with feedback.
export function replyPlan(
  sessionId: string,
  requestId: string,
  answer: PlanAnswer,
): Promise<void> {
  return request<void>(
    "POST",
    `/api/sessions/${seg(sessionId)}/plans/${seg(requestId)}`,
    answer,
  );
}

// overrideCourse lets one commit through the merge guard of an orchestrator
// session: the agent's next merge at head runs without the missing stamps.
export function overrideCourse(sessionId: string, head: string): Promise<void> {
  const body: CourseOverride = { head };
  return request<void>(
    "POST",
    `/api/sessions/${seg(sessionId)}/course/override`,
    body,
  );
}

// updateSession changes the title, model or permission mode; absent fields
// stay as they are.
export function updateSession(
  sessionId: string,
  update: SessionUpdate,
): Promise<Session> {
  return request<Session>("PATCH", `/api/sessions/${seg(sessionId)}`, update);
}

// markSessionSeen: the owner has seen the session up to seq.
export function markSessionSeen(sessionId: string, seq: number): Promise<void> {
  return request<void>("POST", `/api/sessions/${seg(sessionId)}/seen`, {
    seq,
  });
}

// sendQueuedNow interrupts the running turn and sends the queued message.
export function sendQueuedNow(
  sessionId: string,
  messageId: string,
): Promise<void> {
  return request<void>(
    "POST",
    `/api/sessions/${seg(sessionId)}/queue/${seg(messageId)}/send-now`,
  );
}

// removeQueued drops a message from the session's queue.
export function removeQueued(
  sessionId: string,
  messageId: string,
): Promise<void> {
  return request<void>(
    "DELETE",
    `/api/sessions/${seg(sessionId)}/queue/${seg(messageId)}`,
  );
}

// archiveSessionPath is the archive's request path; drop confirms the loss.
export function archiveSessionPath(sessionId: string, drop: boolean): string {
  return `/api/sessions/${seg(sessionId)}${drop ? "?drop=true" : ""}`;
}

// archiveSession stops the session's host and drops its work (worktrees,
// branches, agent state). Its log and attachments go too, once its final
// recap pass is done; only the recap stays. Without drop the server refuses
// one that would lose work (work_would_be_lost, the error's archiveCheck
// saying what).
export function archiveSession(sessionId: string, drop = false): Promise<void> {
  return request<void>("DELETE", archiveSessionPath(sessionId, drop));
}

// checkArchive says what archiving the session would lose now; a stopped
// sandbox answers reachable false.
export function checkArchive(sessionId: string): Promise<ArchiveCheck> {
  return request<ArchiveCheck>(
    "GET",
    `/api/sessions/${seg(sessionId)}/archive-check`,
  );
}

// interruptTurn stops the running turn; background stops the provider's
// background tasks instead, while no turn is open; shells stops only the
// owner's bash mode commands, the turn and background tasks go on; with
// runId only that command's run (or the processes it left running); taskId
// stops only that one background task of the provider (a workflow, a
// subagent, a shell task), the turn and the other tasks go on.
export function interruptTurn(
  sessionId: string,
  { background = false, shells = false, runId, taskId }: InterruptRequest = {},
): Promise<void> {
  const body: InterruptRequest | undefined =
    taskId !== undefined
      ? { taskId }
      : shells
        ? runId !== undefined
          ? { shells: true, runId }
          : { shells: true }
        : background
          ? { background: true }
          : undefined;
  return request<void>(
    "POST",
    `/api/sessions/${seg(sessionId)}/interrupt`,
    body,
  );
}

// getSessionUsage reads what the session and the ones it started used, from
// the server's ledger: no sandbox needed. turns: the session's ended turns
// with it. tail, only with turns: the server then lists the last n ended
// turns; totals stay the session's.
export function getSessionUsage(
  sessionId: string,
  opts?: { turns?: boolean; tail?: number },
): Promise<SessionUsage> {
  let path = `/api/sessions/${seg(sessionId)}/usage`;
  if (opts?.turns) {
    path += "?turns=true";
    if (opts.tail !== undefined) path += `&tail=${opts.tail}`;
  }
  return request<SessionUsage>("GET", path);
}

// getSessionRoles reads who works in an orchestrated build, each role with its
// model; empty for any other session. No sandbox needed.
export function getSessionRoles(sessionId: string): Promise<SessionRoles> {
  return request<SessionRoles>("GET", `/api/sessions/${seg(sessionId)}/roles`);
}

// getUsage reads tokens and API cost across all sessions for the last days
// calendar days, from the server's ledger.
export function getUsage(days: 7 | 30 | 90): Promise<UsageReport> {
  return request<UsageReport>("GET", `/api/usage?days=${days}`);
}

// getUsageLimits reads the subscription limits as last reported and their
// reports over the last 7 days.
export function getUsageLimits(): Promise<UsageLimits> {
  return request<UsageLimits>("GET", "/api/usage/limits");
}

// getSystem reads the flow process's build and uptime, the database's size and,
// while the sandbox is warm, its load and storage now.
export function getSystem(): Promise<SystemStatus> {
  return request<SystemStatus>("GET", "/api/system");
}

// getSystemHistory reads the sandbox's sampled load over the range.
export function getSystemHistory(
  range: "1h" | "24h" | "7d" | "14d",
): Promise<SystemHistory> {
  return request<SystemHistory>("GET", `/api/system/history?range=${range}`);
}

// getSystemOperations reads sessions now and turns, counters and waits over
// the range.
export function getSystemOperations(
  range: "24h" | "7d" | "30d",
): Promise<SystemOperations> {
  return request<SystemOperations>(
    "GET",
    `/api/system/operations?range=${range}`,
  );
}

// readTaskOutput reads what a background task wrote, at most 64 KiB from
// byte offset; without one its last 64 KiB. A task without an output file
// is not_found, a sandbox whose flowd cannot read it not_implemented.
export function readTaskOutput(
  sessionId: string,
  taskId: string,
  offset?: number,
): Promise<TaskOutput> {
  const qs = offset !== undefined ? `?offset=${offset}` : "";
  return request<TaskOutput>(
    "GET",
    `/api/sessions/${seg(sessionId)}/tasks/${seg(taskId)}/output${qs}`,
  );
}

export function getProfile(): Promise<Profile> {
  return request<Profile>("GET", "/api/profile");
}

// updateProfile changes the fields given; an empty string clears a text
// field.
export function updateProfile(update: ProfileUpdate): Promise<Profile> {
  return request<Profile>("PATCH", "/api/profile", update);
}

// syncConfigRepo starts a sync of the agent config repository into the
// sandboxes; the answer is the state it started in. conflict while no
// repository is set.
export function syncConfigRepo(): Promise<ConfigSync> {
  return request<ConfigSync>("POST", "/api/profile/config-sync");
}

// getPushConfig says whether the server sends push notifications and the key
// a browser subscribes with.
export function getPushConfig(): Promise<PushConfig> {
  return request<PushConfig>("GET", "/api/push");
}

// putPushSubscription stores this browser's subscription. The server refuses
// unknown fields: the body is exactly the three, never a
// PushSubscription.toJSON() as it is.
export function putPushSubscription(sub: PushSubscription): Promise<void> {
  const body: PushSubscription = {
    endpoint: sub.endpoint,
    keys: { p256dh: sub.keys.p256dh, auth: sub.keys.auth },
    applicationServerKey: sub.applicationServerKey,
  };
  return request<void>("PUT", "/api/push/subscription", body);
}

export function deletePushSubscription(endpoint: string): Promise<void> {
  const body: PushEndpoint = { endpoint };
  return request<void>("DELETE", "/api/push/subscription", body);
}

// sendTestPush pushes a test notification to one subscription: not_found
// when it is not (or no longer) stored, upstream when the push service
// refused it.
export function sendTestPush(endpoint: string): Promise<void> {
  const body: PushEndpoint = { endpoint };
  return request<void>("POST", "/api/push/test", body);
}

// postPresence says whether this tab is in front: the server sends no push
// while one is. keepalive for the last one of a tab being closed.
export function postPresence(
  presence: Presence,
  keepalive = false,
): Promise<void> {
  const body: Presence = { tab: presence.tab, active: presence.active };
  return request<void>("POST", "/api/presence", body, undefined, keepalive);
}

export function getConnections(): Promise<Connections> {
  return request<Connections>("GET", "/api/connections");
}

// createApiKey stores or replaces a secret; the answer never carries it.
export function createApiKey(key: ApiKeyCreate): Promise<ApiKey> {
  return request<ApiKey>("POST", "/api/connections/api-keys", key);
}

export function deleteApiKey(keyId: string): Promise<void> {
  return request<void>("DELETE", `/api/connections/api-keys/${seg(keyId)}`);
}

// listApiTokens is every read-only API token, newest first; never a secret.
export function listApiTokens(): Promise<ApiToken[]> {
  return request<ApiToken[]>("GET", "/api/tokens");
}

// listHarnesses is each agent CLI: the version this release pins, the newest
// upstream one and whether the sandbox runs an older one than pinned.
export function listHarnesses(): Promise<Harness[]> {
  return request<Harness[]>("GET", "/api/harnesses");
}

// createApiToken makes a read-only API token living expiresInDays (0: never);
// the secret is in this answer only.
export function createApiToken(
  name: string,
  expiresInDays: 0 | 30 | 90,
): Promise<ApiTokenCreated> {
  const body: ApiTokenCreate = { name, expiresInDays };
  return request<ApiTokenCreated>("POST", "/api/tokens", body);
}

// deleteApiToken revokes a token: a request with it is refused from then on.
export function deleteApiToken(id: string): Promise<void> {
  return request<void>("DELETE", `/api/tokens/${seg(id)}`);
}

// listDeployServers is every deploy server with what its agent says runs
// there; a server that could not be asked carries its error instead.
export function listDeployServers(): Promise<DeployServers> {
  return request<DeployServers>("GET", "/api/deploy/servers");
}

// createDeployServer registers a deploy agent; the token is write-only.
export function createDeployServer(
  body: DeployServerCreate,
): Promise<DeployServer> {
  return request<DeployServer>("POST", "/api/deploy/servers", body);
}

export function deleteDeployServer(serverId: string): Promise<void> {
  return request<void>("DELETE", `/api/deploy/servers/${seg(serverId)}`);
}

// listDeployTargets is what runs on the deploy servers beside what is
// released, of one project or of all.
export function listDeployTargets(projectId?: string): Promise<DeployTargets> {
  const q = projectId ? `?projectId=${encodeURIComponent(projectId)}` : "";
  return request<DeployTargets>("GET", `/api/deploy/targets${q}`);
}

// startDeploy deploys a target of the project on the owner's word; the same
// requestId sent again answers the run it started.
export function startDeploy(
  projectId: string,
  body: DeployStart,
): Promise<DeployRun> {
  return request<DeployRun>(
    "POST",
    `/api/projects/${seg(projectId)}/deploy`,
    body,
  );
}

export function getDeployRun(
  serverId: string,
  runId: string,
): Promise<DeployRun> {
  return request<DeployRun>(
    "GET",
    `/api/deploy/servers/${seg(serverId)}/runs/${seg(runId)}`,
  );
}

// listMcpServers is every central MCP server; a sensitive header's value
// never comes back.
export function listMcpServers(): Promise<McpServers> {
  return request<McpServers>("GET", "/api/mcp/servers");
}

export function createMcpServer(body: McpServerCreate): Promise<McpServer> {
  return request<McpServer>("POST", "/api/mcp/servers", body);
}

// updateMcpServer sets the fields sent; headers, when sent, replace them all
// (a sensitive one without a value keeps its stored value).
export function updateMcpServer(
  serverId: string,
  body: McpServerUpdate,
): Promise<McpServer> {
  return request<McpServer>("PATCH", `/api/mcp/servers/${seg(serverId)}`, body);
}

export function deleteMcpServer(serverId: string): Promise<void> {
  return request<void>("DELETE", `/api/mcp/servers/${seg(serverId)}`);
}

// activateProjectMcpServer switches a central MCP server on in a project;
// its sessions get it at their next agent start.
export function activateProjectMcpServer(
  projectId: string,
  serverId: string,
): Promise<void> {
  return request<void>(
    "PUT",
    `/api/projects/${seg(projectId)}/mcp-servers/${seg(serverId)}`,
  );
}

export function deactivateProjectMcpServer(
  projectId: string,
  serverId: string,
): Promise<void> {
  return request<void>(
    "DELETE",
    `/api/projects/${seg(projectId)}/mcp-servers/${seg(serverId)}`,
  );
}

// listIdeas is every idea kept for a project, open and done, newest first.
export function listIdeas(projectId: string): Promise<Idea[]> {
  return request<Idea[]>("GET", `/api/projects/${seg(projectId)}/ideas`);
}

// createIdea keeps a thought for a project; no agent sees it.
export function createIdea(projectId: string, text: string): Promise<Idea> {
  const body: IdeaCreate = { text };
  return request<Idea>("POST", `/api/projects/${seg(projectId)}/ideas`, body);
}

// updateIdea sets the fields sent: the text, or done (false opens it again).
export function updateIdea(ideaId: string, update: IdeaUpdate): Promise<Idea> {
  return request<Idea>("PATCH", `/api/ideas/${seg(ideaId)}`, update);
}

export function deleteIdea(ideaId: string): Promise<void> {
  return request<void>("DELETE", `/api/ideas/${seg(ideaId)}`);
}

// listFlakyTests is the tests the project's gate runs saw red in one run and
// green in another, most often red first.
export function listFlakyTests(projectId: string): Promise<FlakyTest[]> {
  return request<FlakyTest[]>(
    "GET",
    `/api/projects/${seg(projectId)}/flaky-tests`,
  );
}

// getEgress is the sandbox's way out: the switch, the mode, the lock's state,
// today's counts, the rule counts and the built-in list.
export function getEgress(): Promise<EgressOverview> {
  return request<EgressOverview>("GET", "/api/egress");
}

// checkEgress asks the sandbox at once how its way out stands; the overview
// with the fresh state. One check runs at a time (the server's).
export function checkEgress(): Promise<EgressOverview> {
  return request<EgressOverview>("POST", "/api/egress/check");
}

// setEgressMode sets what happens to a host no rule names.
export function setEgressMode(mode: EgressMode): Promise<EgressOverview> {
  const body: EgressModeUpdate = { mode };
  return request<EgressOverview>("PUT", "/api/egress/mode", body);
}

export function listEgressRules(): Promise<EgressRule[]> {
  return request<EgressRule[]>("GET", "/api/egress/rules");
}

// createEgressRule allows or blocks a host (or *.domain) for the whole
// sandbox; a rule for the same pattern and port is replaced.
export function createEgressRule(rule: EgressRuleCreate): Promise<EgressRule> {
  return request<EgressRule>("POST", "/api/egress/rules", rule);
}

export function deleteEgressRule(ruleId: string): Promise<void> {
  return request<void>("DELETE", `/api/egress/rules/${seg(ruleId)}`);
}

// listEgressAllowances is the hosts allowed for an hour, the running ones only.
export function listEgressAllowances(): Promise<EgressAllowance[]> {
  return request<EgressAllowance[]>("GET", "/api/egress/allowances");
}

// createEgressAllowance allows a single host for an hour from now; one already
// running begins anew.
export function createEgressAllowance(
  allowance: EgressAllowanceCreate,
): Promise<EgressAllowance> {
  return request<EgressAllowance>("POST", "/api/egress/allowances", allowance);
}

export function endEgressAllowance(allowanceId: string): Promise<void> {
  return request<void>("DELETE", `/api/egress/allowances/${seg(allowanceId)}`);
}

// listEgressLog is the hosts of the last 7 days, open questions first.
export function listEgressLog(): Promise<EgressLogEntry[]> {
  return request<EgressLogEntry[]>("GET", "/api/egress/log");
}

// getEgressUnapproved is the hosts of the last 7 days no rule decided
// (unlisted, refused, waiting), waiting first, with the seen mark's count.
export function getEgressUnapproved(): Promise<EgressUnapproved> {
  return request<EgressUnapproved>("GET", "/api/egress/unapproved");
}

// getEgressUnseen counts the unapproved hosts newer than the seen mark.
export function getEgressUnseen(): Promise<EgressUnseen> {
  return request<EgressUnseen>("GET", "/api/egress/unseen");
}

// markEgressSeen moves the seen mark to through, the Unapproved list shown.
export function markEgressSeen(through: string): Promise<void> {
  const body: EgressSeen = { through };
  return request<void>("POST", "/api/egress/seen", body);
}

export function listEgressAsks(): Promise<EgressAsk[]> {
  return request<EgressAsk[]>("GET", "/api/egress/asks");
}

// answerEgressAsk answers an open question: always, hour or block.
export function answerEgressAsk(
  askId: string,
  answer: EgressAnswerKind,
): Promise<void> {
  const body: EgressAnswer = { answer };
  return request<void>("POST", `/api/egress/asks/${seg(askId)}`, body);
}

// startGitHubDeviceFlow asks GitHub for a device code: the owner enters the
// user code at the verification URL; pollGitHubDeviceFlow then says whether
// the owner has confirmed.
export function startGitHubDeviceFlow(): Promise<DeviceFlow> {
  return request<DeviceFlow>("POST", "/api/connections/github/device");
}

export function pollGitHubDeviceFlow(): Promise<GitHubConnection> {
  return request<GitHubConnection>(
    "POST",
    "/api/connections/github/device/poll",
  );
}

// disconnectGitHub forgets the tokens; sandboxes lose git and gh access to
// GitHub on the next push of credentials.
export function disconnectGitHub(): Promise<void> {
  return request<void>("DELETE", "/api/connections/github");
}

// listGitHubRepos is what the GitHub connection can reach, optionally
// filtered on the server (owner/name or description); signal gives up a
// search a newer one replaced.
export function listGitHubRepos(
  query = "",
  signal?: AbortSignal,
): Promise<GitHubRepoList> {
  const q = query === "" ? "" : `?query=${seg(query)}`;
  return request<GitHubRepoList>(
    "GET",
    `/api/github/repos${q}`,
    undefined,
    signal,
  );
}

// listGitHubInstallations is each GitHub App installation the owner can see
// with the permissions Flow needs that it does not grant; read from GitHub on
// every call.
export function listGitHubInstallations(): Promise<GitHubInstallations> {
  return request<GitHubInstallations>("GET", "/api/github/installations");
}

export function createProject(project: ProjectCreate): Promise<Project> {
  return request<Project>("POST", "/api/projects", project);
}

export function updateProject(
  projectId: string,
  update: ProjectUpdate,
): Promise<Project> {
  return request<Project>("PATCH", `/api/projects/${seg(projectId)}`, update);
}

export function deleteProject(projectId: string): Promise<void> {
  return request<void>("DELETE", `/api/projects/${seg(projectId)}`);
}

// addProjectRepo adds a repository to a project; the answer is the project
// with it.
export function addProjectRepo(
  projectId: string,
  repo: ProjectRepoAdd,
): Promise<Project> {
  return request<Project>(
    "POST",
    `/api/projects/${seg(projectId)}/repos`,
    repo,
  );
}

// removeProjectRepo removes a repository from a project, and with it the
// archived sessions that used it; repo_in_use while an open session does.
export function removeProjectRepo(
  projectId: string,
  repoId: string,
): Promise<void> {
  return request<void>(
    "DELETE",
    `/api/projects/${seg(projectId)}/repos/${seg(repoId)}`,
  );
}

// retrySetup runs a project's failed setup scripts again in the background;
// project.updated on the stream follows. conflict when none failed.
export function retrySetup(projectId: string): Promise<Project> {
  return request<Project>(
    "POST",
    `/api/projects/${seg(projectId)}/setup/retry`,
  );
}

// getSandbox is the one sandbox's state; sandbox.updated on the app stream
// keeps it after that (the stream has no replay).
export function getSandbox(): Promise<Sandbox> {
  return request<Sandbox>("GET", "/api/sandbox");
}

// getSetupLog is the last setup run's log lines after line `after` (at most
// 1000 per answer), or with `tail` its last that many lines: every project's
// repositories, each after a header line. sandbox_unavailable while the
// sandbox cannot answer.
export function getSetupLog(after = 0, tail = 0): Promise<SetupLog> {
  const q = tail > 0 ? `?tail=${tail}` : after > 0 ? `?after=${after}` : "";
  return request<SetupLog>("GET", `/api/sandbox/setup-log${q}`);
}

// LogQuery narrows GET /api/logs: before pages back, after follows the log
// (records above that id); level is the minimum. Filters combine.
export interface LogQuery {
  before?: number;
  after?: number;
  limit?: number;
  level?: "info" | "warn" | "error";
  area?: string;
  project?: string;
  q?: string;
}

// listLogs is a page of the server's stored log records, newest first.
export function listLogs(q: LogQuery = {}): Promise<LogPage> {
  const params = new URLSearchParams();
  for (const [k, v] of Object.entries(q)) {
    if (v !== undefined && v !== "") params.set(k, String(v));
  }
  const qs = params.toString();
  return request<LogPage>("GET", `/api/logs${qs ? `?${qs}` : ""}`);
}

// listChats is the Flow chats, at most 5, newest first.
export function listChats(): Promise<Chat[]> {
  return request<Chat[]>("GET", "/api/chats");
}

// createChat starts a chat and asks its first question; the answer follows on
// the chat's event stream. sandbox_unavailable while the sandbox is not
// running.
export function createChat(body: ChatQuestion): Promise<Chat> {
  return request<Chat>("POST", "/api/chats", body);
}

// askChat asks a chat the next question; conflict while an answer runs (wait
// for it, or interrupt it).
export function askChat(chatId: string, body: ChatQuestion): Promise<void> {
  return request<void>("POST", `/api/chats/${seg(chatId)}/messages`, body);
}

// interruptChat stops the answer being produced; without one running it does
// nothing.
export function interruptChat(chatId: string): Promise<void> {
  return request<void>("POST", `/api/chats/${seg(chatId)}/interrupt`);
}

// markChatSeen clears the chat's unread mark: the owner has seen its answers.
export function markChatSeen(chatId: string): Promise<void> {
  return request<void>("POST", `/api/chats/${seg(chatId)}/seen`);
}

// getChatProposal is a proposal the chat made: every item, and the results
// once applied.
export function getChatProposal(
  chatId: string,
  proposalId: string,
): Promise<ChatProposal> {
  return request<ChatProposal>(
    "GET",
    `/api/chats/${seg(chatId)}/proposals/${seg(proposalId)}`,
  );
}

// applyChatProposal applies the chosen items of a proposal, once: conflict
// when it was applied already (read it again for its results).
export function applyChatProposal(
  chatId: string,
  proposalId: string,
  items: string[],
): Promise<ChatProposal> {
  return request<ChatProposal>(
    "POST",
    `/api/chats/${seg(chatId)}/proposals/${seg(proposalId)}/apply`,
    { items },
  );
}

export function listSchedules(): Promise<ScheduleList> {
  return request<ScheduleList>("GET", "/api/schedules");
}

export function createSchedule(body: ScheduleCreate): Promise<Schedule> {
  return request<Schedule>("POST", "/api/schedules", body);
}

// parseSchedule reads an interval and draws a slot, saving nothing: each
// call may draw another one.
export function parseSchedule(
  body: ScheduleParse,
  signal?: AbortSignal,
): Promise<SchedulePreview> {
  return request<SchedulePreview>("POST", "/api/schedules/parse", body, signal);
}

// updateSchedule changes the fields sent; enabled pauses and resumes.
export function updateSchedule(
  scheduleId: string,
  body: ScheduleUpdate,
): Promise<Schedule> {
  return request<Schedule>("PATCH", `/api/schedules/${seg(scheduleId)}`, body);
}

// deleteSchedule leaves the sessions it started alone.
export function deleteSchedule(scheduleId: string): Promise<void> {
  return request<void>("DELETE", `/api/schedules/${seg(scheduleId)}`);
}

// runSchedule starts a run now, in every project whose last run has ended;
// schedule_busy when there is none.
export function runSchedule(scheduleId: string): Promise<ScheduleRun> {
  return request<ScheduleRun>("POST", `/api/schedules/${seg(scheduleId)}/run`);
}

// listScheduleRuns is a schedule's runs, newest first.
export function listScheduleRuns(
  scheduleId: string,
  limit?: number,
): Promise<ScheduleRunList> {
  const qs = limit === undefined ? "" : `?limit=${limit}`;
  return request<ScheduleRunList>(
    "GET",
    `/api/schedules/${seg(scheduleId)}/runs${qs}`,
  );
}

// acknowledgeSchedule marks its failed targets without a session as seen.
export function acknowledgeSchedule(scheduleId: string): Promise<void> {
  return request<void>("POST", `/api/schedules/${seg(scheduleId)}/acknowledge`);
}

// SignalFilter is what a list of signals names: the open ones (pending,
// running or counting on Signals), the ones that ended, or all of them.
export type SignalFilter = "open" | "done" | "all";

// listSignals is the signals an outside scanner pushed to Flow, newest
// first.
export function listSignals(filter?: SignalFilter): Promise<SignalList> {
  const qs = filter === undefined ? "" : `?filter=${filter}`;
  return request<SignalList>("GET", `/api/signals${qs}`);
}

// getSignal is one signal with the deliveries its findings came with.
export function getSignal(signalId: string): Promise<SignalDetail> {
  return request<SignalDetail>("GET", `/api/signals/${seg(signalId)}`);
}

// acknowledgeSignal marks a signal as looked at: it stops counting on
// Signals.
export function acknowledgeSignal(signalId: string): Promise<void> {
  return request<void>("POST", `/api/signals/${seg(signalId)}/acknowledge`);
}

export function getSignalSettings(): Promise<SignalSettings> {
  return request<SignalSettings>("GET", "/api/signals/settings");
}

// updateSignalSettings changes the fields sent; the rest stays as it is.
export function updateSignalSettings(
  body: SignalSettingsUpdate,
): Promise<SignalSettings> {
  return request<SignalSettings>("PUT", "/api/signals/settings", body);
}

// createSignalToken makes a new hook token and returns it once; Flow keeps
// only its hash.
export function createSignalToken(): Promise<SignalToken> {
  return request<SignalToken>("POST", "/api/signals/settings/token");
}

// SandboxAction is what the owner can do with the sandbox.
export type SandboxAction = "start" | "stop" | "rebuild";

// sandboxAction asks for a start, stop or rebuild. Its answer is no state to
// show: an event the stream has shown already may be newer.
export function sandboxAction(action: SandboxAction): Promise<Sandbox> {
  return request<Sandbox>("POST", `/api/sandbox/${action}`);
}

// markSandboxUpdateSeen marks the notice of the sandbox's auto-update as
// seen. Only an at that matches the notice's own clears it: the notice is
// already gone on the server when another tab or device saw it first.
export function markSandboxUpdateSeen(at: string): Promise<Sandbox> {
  return request<Sandbox>("POST", "/api/sandbox/auto-update/seen", { at });
}
