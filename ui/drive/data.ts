// What the stubbed API answers (harness.mjs): one answer per path, and other
// states of them to pass as open()'s api. Invented, typed against the API: a
// contract change breaks the type check here.
import { crc32, deflateSync } from "node:zlib";

import type {
  AgentCatalog,
  ApiToken,
  Chat,
  ChatProposal,
  Connections,
  CourseRisk,
  CourseRiskItem,
  CourseStep,
  DeployProjectTarget,
  DeployRun,
  DeployServers,
  DeployTarget,
  DeployTargets,
  EgressAllowance,
  EgressAsk,
  EgressLogEntry,
  EgressOverview,
  EgressRule,
  EgressUnapproved,
  FlakyTest,
  GitHubInstallations,
  GitHubRepoList,
  Harness,
  Idea,
  LogPage,
  McpServers,
  Profile,
  Project,
  Sandbox,
  SessionRoles,
  SessionSummary,
  SignalSettings,
  SystemHistory,
  SystemOperations,
  SystemStatus,
  TokenUsage,
  UsageLimits,
  UsageReport,
} from "../src/api/types.gen";
import type { TypedEvent } from "../src/contract/events.gen";

// The clock every page sees.
export const NOW = Date.parse("2026-12-26T14:00:00+01:00");
const ago = (min: number) => new Date(NOW - min * 60_000).toISOString();

const FABLE = "claude-fable-5-2";
const OPUS = "claude-opus-5-6";
const SONNET = "claude-sonnet-5-5";
const DEEPSEEK = "deepseek/deepseek-flash";

export const catalog: AgentCatalog = {
  modes: ["plan", "auto"],
  providers: [
    {
      provider: "claude",
      available: true,
      capabilities: {
        taskStop: true,
        taskStopInTurn: true,
        autoAsks: true,
        planApproval: true,
        steer: true,
      },
      models: [
        {
          id: FABLE,
          label: "Fable",
          spec: true,
          specReviewers: ["DeepSeek"],
        },
        { id: OPUS, label: "Opus" },
      ],
      defaultModel: OPUS,
      compositions: [
        {
          id: "orchestrated-opencode",
          available: true,
          orchestrator: { name: "orchestrator", model: OPUS, effort: "high" },
          subagents: [
            {
              name: "implementer",
              provider: "opencode",
              model: DEEPSEEK,
              session: true,
            },
            { name: "code-reviewer", model: OPUS, effort: "high" },
            { name: "acceptance-reviewer", model: OPUS },
          ],
        },
      ],
    },
    {
      provider: "opencode",
      available: true,
      capabilities: {
        taskStop: false,
        taskStopInTurn: false,
        autoAsks: false,
        planApproval: false,
        steer: false,
      },
      models: [{ id: DEEPSEEK, label: "DeepSeek", via: "deepseek" }],
    },
  ],
};

const project: Project = {
  id: "p1",
  name: "todo-api",
  repos: [{ id: "r1", fullName: "example/todo-api", defaultBranch: "main" }],
  setup: {
    state: "done",
    repos: [{ repo: "example/todo-api", state: "done" }],
  },
  createdAt: "2026-11-02T09:00:00Z",
  defaultModel: "",
  color: "rose",
  kind: "standard",
  mcpServerIds: [],
};

// No model may write a spec.
export const noSpecCatalog: AgentCatalog = {
  ...catalog,
  providers: catalog.providers.map((p) => ({
    ...p,
    models: p.models.map((m) => ({
      ...m,
      spec: undefined,
      specReviewers: undefined,
    })),
  })),
};
// No agent can run at all.
export const deadCatalog: AgentCatalog = {
  ...catalog,
  providers: catalog.providers.map((p) => ({ ...p, available: false })),
};

const other = (id: string, name: string, color: Project["color"]): Project => ({
  ...project,
  id,
  name,
  color,
  repos: [
    { id: `r-${id}`, fullName: `example/${name}`, defaultBranch: "main" },
  ],
  setup: {
    state: "done",
    repos: [{ repo: `example/${name}`, state: "done" }],
  },
});
export const projects: Project[] = [
  project,
  other("p2", "shop-web", "blue"),
  other("p3", "notes", "purple"),
];

// session is an idle one of the first project, but for what over says.
export const session = (over: Partial<SessionSummary>): SessionSummary => ({
  id: "s1",
  projectId: "p1",
  title: "A session",
  titlePending: false,
  provider: "claude",
  model: "claude-opus-5-6",
  mode: "auto",
  status: "idle",
  unseen: false,
  repos: ["example/todo-api"],
  branch: "flow/a-session",
  backgroundTasks: 0,
  lastActivityAt: ago(30),
  createdAt: ago(300),
  ...over,
});

const working = (over: Partial<SessionSummary>) =>
  session({
    status: "working",
    turnStartedAt: ago(4),
    lastActivityAt: ago(1),
    ...over,
  });

// One in every state the sidebar tells apart.
export const sessions: SessionSummary[] = [
  session({
    id: "ask",
    title: "Rename the export endpoint",
    status: "approval",
  }),
  working({ id: "w1", title: "Add paging to the list" }),
  working({ id: "w2", title: "Show the tax at checkout", projectId: "p2" }),
  working({
    id: "kid",
    title: "U1: Tax per line",
    projectId: "p2",
    parentId: "w2",
  }),
  working({ id: "w3", title: "Index the notes", projectId: "p3" }),
  working({ id: "pin", title: "Long migration run", pinned: true }),
  session({
    id: "done",
    title: "Fix the cart badge",
    projectId: "p2",
    status: "done",
    unseen: true,
  }),
  session({
    id: "idle",
    title: "Why is the build slow?",
    lastActivityAt: ago(200),
  }),
];

const spec = (id: string, title: string, over: Partial<SessionSummary>) =>
  session({
    id,
    title,
    kind: "spec",
    mode: "plan",
    status: "done",
    specApprovedAt: ago(90),
    course: {
      steps: [{ id: "plan", state: "done", round: 1, at: ago(90), version: 2 }],
    },
    ...over,
  });
// Approved and not built yet; the second title is too long for its line.
export const readySpecs: SessionSummary[] = [
  spec("sp1", "Filter todos by done", {}),
  spec(
    "sp2",
    "Export the whole list as CSV, with the columns the owner picked and a header line",
    {
      specApprovedAt: ago(1500),
    },
  ),
];
// Built: a revision starts from it. List a session bld beside it.
export const builtSpec = spec("sp3", "Sort todos by due date", {
  builtBy: "bld",
});

// waiting is an orchestrated session that waits on the owner at its merge; at
// its release, whose run failed (one only still to come is an offer); or at its
// deploy, while a session it started asks (wait-deploy-kid).
const waiting = (
  id: string,
  title: string,
  at: "merge" | "release" | "deploy",
  risk?: CourseRisk,
): SessionSummary => {
  const pull = { number: 612, base: "main", branch: "flow/a-session" };
  const merged = at !== "merge";
  const released = at === "deploy";
  const step = (
    stepId: CourseStep["id"],
    more: Partial<CourseStep> = {},
  ): CourseStep => ({
    id: stepId,
    state: "done",
    round: 1,
    ...(more.state !== "pending" && { at: ago(40) }),
    ...more,
  });
  return session({
    id,
    title,
    role: "orchestrator",
    composition: "orchestrated-opencode",
    status: "done",
    openPulls: merged ? [] : [{ repo: "example/todo-api", number: 612 }],
    course: {
      deployable: true,
      steps: [
        step("plan", { version: 1 }),
        step("units"),
        step("code_review", { count: 7 }),
        step("acceptance"),
        step("gate"),
        step("merge", merged ? { pr: 612 } : { state: "pending" }),
        step(
          "release",
          released ? {} : { state: merged ? "failed" : "pending" },
        ),
        step("deploy", { state: "pending" }),
      ],
      pull: merged ? { ...pull, mergedAt: ago(35) } : pull,
      ...(released && { release: { at: ago(32), version: "v0.9.1" } }),
      acceptance: {
        criteria: [
          {
            id: "AC-1",
            text: "The list comes a page at a time",
            result: "met",
            evidence: "internal/list/page.go",
          },
          {
            id: "AC-2",
            text: "A page holds 50 todos",
            result: "changed",
            note: "holds 40: the phone has no room for more",
            evidence: "internal/list/page.go",
          },
        ],
      },
      work: [{ repo: "example/todo-api", ahead: 3, pushed: true, risk }],
    },
  });
};
const testsGone: CourseRiskItem = {
  kind: "tests_removed",
  where: "internal/list/page_test.go",
  removed: 18,
  added: 2,
  files: [
    "internal/list/page_test.go",
    "internal/export/export_test.go",
    "web/src/list/List.test.tsx",
    "web/src/export/columns.test.ts",
  ],
  more: 3,
};
// What waits on the owner's go, one session each. The merge by what its diff
// shows: risk-routine, risk-look, risk-serious; then wait-release, wait-deploy.
// In the conversation it has the timeline's width, in the factory a column.
export const waitingSessions: SessionSummary[] = [
  waiting("risk-routine", "Order the list by day", "merge", {
    level: "none",
    files: 3,
    added: 41,
    removed: 6,
    items: [],
  }),
  waiting("risk-look", "Export with a new library", "merge", {
    level: "look",
    files: 14,
    added: 612,
    removed: 88,
    items: [
      testsGone,
      {
        kind: "dependency_added",
        where: "backend/go.mod",
        name: "foo/bar",
        to: "v1.4.2",
      },
    ],
  }),
  waiting("risk-serious", "A goal line per list", "merge", {
    level: "serious",
    files: 19,
    added: 402,
    removed: 517,
    items: [
      {
        kind: "floor_lowered",
        where: "ship.yaml",
        name: "go.floor",
        from: "75",
        to: "60",
      },
      { kind: "step_removed", where: "ship.yaml", name: "docs references" },
      {
        kind: "patch_skipped",
        where: "a3f9c1e",
        name: "server: store a list's goal",
      },
      testsGone,
    ],
  }),
  waiting("wait-release", "Paging in the export", "release"),
  waiting("wait-deploy", "Filter by owner", "deploy"),
  session({
    id: "wait-deploy-kid",
    title: "U1: Filter in the query",
    parentId: "wait-deploy",
    status: "approval",
  }),
];

// Short, over two lines, with a line break of its own, and done.
export const ideas: Idea[] = [
  {
    id: "i1",
    projectId: "p1",
    text: "Dark mode for the login page",
    createdAt: ago(60),
  },
  {
    id: "i2",
    projectId: "p1",
    text: "The list should remember its filter per user, so that whoever opens the page again after lunch finds exactly what they left, also on the phone and after signing out and in again",
    createdAt: ago(1600),
  },
  {
    id: "i3",
    projectId: "p1",
    text: "Two lines typed by hand:\n- the second one is short",
    createdAt: ago(4000),
  },
  {
    id: "i5",
    projectId: "p1",
    text: "A line that runs right up to the button so the icons have letters below them",
    createdAt: ago(5000),
  },
  {
    id: "i4",
    projectId: "p1",
    text: "Swap the favicon",
    createdAt: ago(9000),
    doneAt: ago(100),
  },
  {
    id: "i6",
    projectId: "p1",
    text: "Send a mail when a todo is overdue",
    createdAt: ago(12000),
    doneAt: ago(400),
  },
];

export const profile: Profile = {
  gitName: "Demo Owner",
  gitEmail: "owner@example.com",
  timeZone: "Europe/Zurich",
  sidebarGrouping: "status",
  configRepo: "example/agent-config",
  configSync: {
    state: "synced",
    syncedAt: ago(50),
    commit: "4f9c2e1d7a30",
    files: 12,
  },
  claudeAttribution: false,
  agentLanguage: "en",
  agentInstructions: "Answer briefly.",
  defaultModel: "",
  notifyNeedsYou: true,
  notifyTurnDone: false,
  notifyTurnFailed: true,
  notifySystem: true,
  sandboxAutoUpdate: true,
};

const connections: Connections = {
  github: {
    state: "connected",
    available: true,
    login: "example",
    connectedAt: ago(9000),
  },
  apiKeys: [
    { id: "k1", kind: "claude_token", label: "", createdAt: ago(9000) },
    {
      id: "k2",
      kind: "opencode_provider",
      provider: "deepseek",
      label: "",
      createdAt: ago(8000),
    },
  ],
};
const tokens: ApiToken[] = [
  {
    id: "t1",
    name: "Status board",
    prefix: "flow_ab12",
    createdAt: ago(9000),
    lastUsedAt: ago(20),
  },
];
const harnesses: Harness[] = [
  {
    id: "claude",
    name: "Claude Code",
    pinned: "3.2.1",
    latest: "3.2.4",
    checkedAt: ago(40),
    updateAvailable: true,
    outdated: false,
    sdkVersion: "1.4.0",
  },
  {
    id: "opencode",
    name: "OpenCode",
    pinned: "2.8.0",
    latest: "2.8.0",
    checkedAt: ago(40),
    updateAvailable: false,
    outdated: false,
  },
];
const mcp: McpServers = {
  servers: [
    {
      id: "m1",
      name: "tickets",
      url: "https://mcp.example.com/tickets",
      headers: [
        { name: "Authorization", sensitive: true, valueRedacted: true },
      ],
      projectIds: ["p1"],
      createdAt: ago(9000),
      updatedAt: ago(9000),
      lastSeen: { status: "connected", sessionId: "idle", at: ago(200) },
    },
  ],
};
const signalSettings: SignalSettings = {
  enabled: false,
  hasToken: false,
  tokenPrefix: "",
  model: "",
  projects: [],
};
const deploy: DeployServers = {
  servers: [
    {
      server: {
        id: "d1",
        name: "home",
        url: "https://deploy.example.com",
        createdAt: ago(9000),
      },
      agentVersion: "0.9.0",
      host: "home",
      targets: [],
    },
  ],
};
const egress: EgressOverview = {
  enabled: true,
  mode: "ask",
  state: "locked",
  checkedAt: ago(5),
  today: { connections: 1312, blocked: 4, waiting: 0 },
  allowed: 3,
  blocked: 2,
  builtin: [
    {
      pattern: "api.anthropic.com",
      why: "Claude",
      description: "Anthropic API",
    },
    { pattern: "github.com", why: "git, gh", description: "Code hosting" },
    { pattern: "registry.npmjs.org", why: "npm" },
  ],
  own: [{ address: "203.0.113.20", name: "flow.example.com" }],
  merge: [],
};
// Hosts the sandbox tried: host, what runs there, result, projects, count and
// how many minutes ago last. A few of them on abuse.ch, for the search.
const tried = (
  host: string,
  description: string,
  result: EgressLogEntry["result"],
  projectIds: string[],
  count: number,
  min: number,
  more: Partial<EgressLogEntry> = {},
): EgressLogEntry => ({
  host,
  port: 443,
  description,
  result,
  projectIds,
  count,
  firstSeen: ago(min + 30),
  lastSeen: ago(min),
  ruleable: true,
  ...more,
});
const generated = (n: number, min: number) =>
  tried(
    `a0119a4fb6d6bb${n}64e70e569004.dns4.ipverse.net`,
    "address lookups by autonomous system",
    "unlisted",
    ["p3"],
    1,
    min,
    { pattern: "*.ipverse.net" },
  );
const undecided: EgressLogEntry[] = [
  tried("gitlab.com", "GitLab code hosting", "unlisted", ["p2"], 2, 41, {
    new: true,
  }),
  tried(
    "tracker.viriback.com",
    "malware C2 tracker",
    "unlisted",
    ["p2"],
    1,
    43,
    {
      new: true,
    },
  ),
  tried(
    "threatfox.abuse.ch",
    "abuse.ch indicator of compromise database",
    "unlisted",
    ["p1", "p2"],
    3,
    44,
    { new: true },
  ),
  tried(
    "urlhaus.abuse.ch",
    "abuse.ch malware URL database",
    "unlisted",
    ["p1", "p2"],
    3,
    116,
  ),
  tried("simonwillison.net", "a weblog", "refused", ["p3"], 2, 121),
  generated(1, 180),
  generated(2, 181),
  generated(3, 240),
  tried("198.51.100.7", "", "refused", [], 1, 300, {
    description: undefined,
    ruleable: false,
  }),
  tried(
    "feodotracker.abuse.ch",
    "abuse.ch botnet C2 tracker",
    "refused",
    ["p1"],
    2,
    4300,
  ),
];
const egressLog: EgressLogEntry[] = [
  tried("api.github.com", "GitHub API", "builtin", ["p1", "p2"], 412, 2),
  tried(
    "sslbl.abuse.ch",
    "abuse.ch SSL certificate blocklist",
    "allowed",
    ["p1"],
    5,
    16,
  ),
  ...undecided,
  tried(
    "bazaar.abuse.ch",
    "abuse.ch malware sample exchange",
    "allowed",
    ["p1"],
    21,
    117,
  ),
  tried(
    "mb-api.abuse.ch",
    "abuse.ch API that hands out malware samples",
    "blocked",
    ["p1"],
    3,
    980,
  ),
  tried(
    "www.abuse.ch",
    "abuse.ch project website",
    "unlisted",
    ["p2"],
    1,
    7200,
  ),
].sort((a, b) => Date.parse(b.lastSeen) - Date.parse(a.lastSeen));
const unapproved: EgressUnapproved = {
  entries: undecided,
  total: undecided.length,
  unseen: undecided.filter((e) => e.new).length,
  through: ago(0),
};
const egressRules: EgressRule[] = [
  {
    id: "1",
    kind: "host",
    pattern: "api.abuseipdb.com",
    port: 443,
    verdict: "allow",
    projectId: "p2",
    asked: true,
    createdAt: ago(90),
    lastUsed: ago(39),
    description: "AbuseIPDB IP reputation API",
  },
  {
    id: "2",
    kind: "host",
    pattern: "bazaar.abuse.ch",
    verdict: "allow",
    projectId: "p1",
    asked: true,
    createdAt: ago(9000),
    lastUsed: ago(117),
    description: "abuse.ch malware sample exchange",
  },
  {
    id: "3",
    kind: "host",
    pattern: "*.tile.openstreetmap.org",
    verdict: "allow",
    createdAt: ago(12000),
    description: "OpenStreetMap map tiles",
  },
  {
    id: "4",
    kind: "host",
    pattern: "mb-api.abuse.ch",
    verdict: "deny",
    projectId: "p1",
    asked: true,
    createdAt: ago(8000),
    lastUsed: ago(980),
    description: "abuse.ch API that hands out malware samples",
  },
  {
    id: "5",
    kind: "net",
    pattern: "192.0.2.0/24",
    verdict: "deny",
    createdAt: ago(14000),
  },
];
const allowances: EgressAllowance[] = [
  {
    id: "sslbl.abuse.ch:0",
    host: "sslbl.abuse.ch",
    since: ago(17),
    until: ago(-43),
    description: "abuse.ch SSL certificate blocklist",
  },
];
// An open network question: pass it as "/api/egress/asks". Not in base(): its
// banner would stand over every page.
export const waitingAsks: EgressAsk[] = [
  {
    id: "a1",
    host: "huggingface.co",
    port: 443,
    projectId: "p1",
    projectName: "todo-api",
    sessionTitle: "Pull the model card",
    askedAt: ago(1),
    expiresAt: ago(-9),
    description: "Hugging Face model and dataset hub",
  },
];
const limits: UsageLimits = { limits: [], history: [] };

export const warm: Sandbox = {
  state: "warm",
  lastUsedAt: ago(1),
  flowdVersion: "0.5.0",
  harnesses: [
    { id: "claude", version: "3.2.1" },
    { id: "opencode", version: "2.8.0" },
  ],
};

export const stopped: Sandbox = { state: "stopped" };
export const failed: Sandbox = {
  state: "failed",
  errorCode: "sandbox_setup_failed",
};
export const settingUp: Sandbox = {
  state: "setup",
  busy: true,
  step: "create",
};
export const outdated: Sandbox = { ...warm, outdated: true };

const installations: GitHubInstallations = { installations: [] };
// Enough to fill the repository picker's list and scroll it.
const gitHubRepos: GitHubRepoList = {
  items: [
    ...["todo-api", "shop-web", "notes", "mail-relay", "handbook"],
    ...Array.from({ length: 20 }, (_, i) => `service-${i + 1}`),
  ].map((name, i) => ({
    fullName: `example/${name}`,
    defaultBranch: "main",
    private: i % 3 === 0,
    description: `What ${name} is for`,
  })),
};

const hour = (n: number) => ago(n * 60);
const day = (n: number) => ago(n * 24 * 60).slice(0, 10);
const tokensOf = (n: number): TokenUsage => ({
  inputTokens: n,
  outputTokens: n / 10,
  cacheReadTokens: n * 20,
  cacheWriteTokens: n * 2,
});

const usage: UsageReport = {
  from: day(29),
  to: day(0),
  days: 30,
  timeZone: "Europe/Zurich",
  totals: { turns: 64, sessions: 9, usage: tokensOf(900_000), costUsd: 41.2 },
  models: [
    {
      provider: "claude",
      model: OPUS,
      label: "Opus",
      turns: 50,
      usage: tokensOf(700_000),
      costUsd: 39.9,
    },
    {
      provider: "opencode",
      model: DEEPSEEK,
      label: "DeepSeek",
      turns: 14,
      usage: tokensOf(200_000),
      costUsd: 1.3,
    },
  ],
  daily: [6, 5, 3, 1, 0].map((n) => ({
    day: day(n),
    models: [
      {
        provider: "claude",
        model: OPUS,
        usage: tokensOf(140_000),
        costUsd: 4 + n,
      },
    ],
  })),
  projects: [
    {
      projectId: "p1",
      name: "todo-api",
      usage: tokensOf(900_000),
      costUsd: 41.2,
    },
  ],
  roles: [
    { role: "orchestrator", usage: tokensOf(700_000), costUsd: 39.9 },
    { role: "implementer", usage: tokensOf(200_000), costUsd: 1.3 },
  ],
  helpers: { calls: 31, inputTokens: 42_000, outputTokens: 1_900 },
  sessions: [
    {
      sessionId: "s1",
      projectId: "p1",
      projectName: "todo-api",
      provider: "claude",
      title: "A session",
      model: OPUS,
      turns: 12,
      usage: tokensOf(300_000),
      archived: false,
      deleted: false,
      costUsd: 14.6,
    },
  ],
  time: {
    agentMs: 9 * 3_600_000,
    waitingMs: 3 * 3_600_000,
    sessions: 9,
    daily: [],
    mergedSessions: 4,
    medianSessionAgentMs: 40 * 60_000,
    medianSessionMs: 95 * 60_000,
    turns: 64,
    medianTurnMs: 4 * 60_000,
    medianWaitMs: 6 * 60_000,
    longest: [],
  },
};

const GB = 1024 ** 3;
const system: SystemStatus = {
  version: "0.20.0",
  startedAt: hour(50),
  databaseBytes: 0.4 * GB,
  hostMemoryBytes: 64 * GB,
  live: {
    cpuSomeAvg10: 3.2,
    memCurrent: 9 * GB,
    memMax: 32 * GB,
    processes: 214,
    processLimit: 8192,
    disks: [{ mount: "/work", total: 500 * GB, used: 120 * GB }],
    sizes: [],
  },
};

const systemHistory: SystemHistory = {
  from: hour(24),
  to: hour(0),
  stepSeconds: 3600,
  points: Array.from({ length: 24 }, (_, i) => ({
    at: hour(24 - i),
    cpuAvg: 10 + (i % 5) * 6,
    cpuMax: 60 + (i % 4) * 9,
    memAvg: (6 + (i % 6)) * GB,
    memMax: (8 + (i % 6)) * GB,
    memLimit: 32 * GB,
    processesAvg: 150 + i,
    processesMax: 260 + i,
    processLimit: 8192,
  })),
};

const systemOperations: SystemOperations = {
  from: hour(24),
  to: hour(0),
  sessionsRunning: 3,
  sessionsWaiting: 1,
  sessionsIdle: 4,
  turns: 21,
  turnErrors: 1,
  counters: [
    { counter: "turn_error", count: 1 },
    { counter: "turn_lost", count: 0 },
    { counter: "provider_error", count: 2 },
    { counter: "flow_restart", count: 0 },
  ],
  waits: [
    { reason: "owner_approval", totalMs: 1_800_000, count: 4 },
    { reason: "owner_question", totalMs: 600_000, count: 2 },
    { reason: "owner_plan", totalMs: 0, count: 0 },
    { reason: "check_queue", totalMs: 0, count: 0 },
  ],
};

const logs: LogPage = {
  records: [
    {
      id: 2,
      at: ago(3),
      level: "WARN",
      area: "sandbox",
      msg: "slow start",
      attrs: { took: "41s" },
    },
    {
      id: 1,
      at: ago(50),
      level: "INFO",
      area: "server",
      msg: "started",
      attrs: { version: "0.20.0" },
    },
  ],
  more: false,
};

const flaky: FlakyTest[] = [
  {
    repo: "example/todo-api",
    step: "go test",
    scope: "internal/list",
    name: "TestPaging",
    red: 2,
    runs: 31,
    lastRedAt: hour(30),
    greenSinceLastRed: 6,
  },
];

// Who works in an orchestrated session (/api/sessions/<id>/roles).
export const sessionRoles: SessionRoles = {
  roles: [
    {
      name: "orchestrator",
      provider: "claude",
      model: OPUS,
      effort: "high",
      runs: "self",
    },
    { name: "Explore", provider: "claude", model: SONNET, runs: "subagent" },
    {
      name: "implementer",
      provider: "opencode",
      model: DEEPSEEK,
      runs: "session",
    },
    {
      name: "plan-reviewer",
      provider: "opencode",
      model: DEEPSEEK,
      runs: "session",
    },
    {
      name: "code-reviewer",
      provider: "claude",
      model: OPUS,
      effort: "high",
      runs: "subagent",
    },
    {
      name: "acceptance-reviewer",
      provider: "claude",
      model: OPUS,
      effort: "high",
      runs: "subagent",
    },
    { name: "spec-writer", provider: "claude", model: FABLE, runs: "session" },
  ],
};

// base is what every page finds, by path; with a query where the answer hangs
// on it. A new page's paths go in here (example.mjs names the ones missing).
export const base = (): Record<string, unknown> => ({
  "/api/auth/session": { signedIn: true, mode: "dev", name: "dev" },
  "/api/projects": { items: projects },
  "/api/sessions": { items: [...sessions, ...readySpecs, ...waitingSessions] },
  "/api/sessions?archived=true&course=false": { items: [] },
  "/api/agents": catalog,
  "/api/sandbox": warm,
  "/api/profile": profile,
  "/api/connections": connections,
  "/api/github/installations": installations,
  "/api/github/repos": gitHubRepos,
  "/api/tokens": tokens,
  "/api/harnesses": harnesses,
  "/api/mcp/servers": mcp,
  "/api/signals": { items: [] },
  "/api/signals/settings": signalSettings,
  "/api/deploy/servers": deploy,
  "/api/deploy/targets": { targets: [], failed: [] },
  "/api/egress": egress,
  "/api/egress/asks": [],
  "/api/egress/rules": egressRules,
  "/api/egress/allowances": allowances,
  "/api/egress/log": egressLog,
  "/api/egress/unapproved": unapproved,
  "/api/egress/unseen": { count: unapproved.unseen },
  "/api/push": { available: false, publicKey: "" },
  "/api/schedules": { items: [] },
  "/api/chats": [],
  "/api/usage": usage,
  "/api/usage/limits": limits,
  "/api/system": system,
  "/api/system/history": systemHistory,
  "/api/system/operations": systemOperations,
  "/api/logs": logs,
  "/api/projects/p1/flaky-tests": flaky,
  "/api/projects/p2/flaky-tests": [],
  "/api/projects/p3/flaky-tests": [],
  "/api/projects/p1/ideas": ideas,
  "/api/projects/p2/ideas": [],
  "/api/projects/p3/ideas": [],
  ...Object.fromEntries(
    waitingSessions
      .filter((s) => s.role === "orchestrator")
      .map((s) => [`/api/sessions/${s.id}/roles`, sessionRoles]),
  ),
});

// The Projects page with targets in every state: pass projectsPage as open()'s
// api. Not in base(): the targets would add lines to the sessions' pages.
// target is one of a project's, up to date and healthy, but for what over and
// runs say.
const target = (
  projectId: string,
  server: string,
  service: string,
  over: Partial<DeployProjectTarget> = {},
  runs: Partial<DeployTarget> = {},
): DeployProjectTarget => {
  const [stack, name] = service.split("/");
  return {
    projectId,
    server: {
      id: server,
      name: server,
      url: `https://${server}.example.com`,
      createdAt: "2026-11-02T09:00:00Z",
    },
    release: "v0.19.7",
    releasedAt: ago(600),
    behind: false,
    ...over,
    target: {
      project: stack,
      service: name,
      container: `${stack}-${name}-1`,
      replicas: 1,
      image: `ghcr.io/example/${stack}:latest`,
      version: "0.19.7",
      state: "running",
      health: "healthy",
      startedAt: ago(500),
      deployable: true,
      ...runs,
    },
  };
};
const noHealth = (server: string) =>
  target("p2", server, "shop-agent/agent", {}, { health: undefined });
// failing is the shop's target: its deploy goes on in one read and has ended in
// the next.
const failing = (state: "starting" | "failed") =>
  target(
    "p2",
    "ark",
    "shop-web/web",
    { release: "v0.2.34", behind: true },
    { version: "0.2.33", lastDeploy: { id: "fails", state } },
  );
const targets = (shop: DeployProjectTarget): DeployTargets => ({
  targets: [
    target("p1", "zen", "todo-api/worker"),
    target("p1", "zen", "todo-api/api", { release: "v0.19.8", behind: true }),
    target(
      "p1",
      "zen",
      "todo-console/backend",
      { release: "v0.4.7", behind: true },
      { version: "0.4.6", lastDeploy: { id: "goes", state: "pulling" } },
    ),
    noHealth("ark"),
    shop,
    noHealth("flow"),
    noHealth("zen"),
    ...["docgen", "images", "notes", "search", "sync", "mail", "web"].map((s) =>
      target("p3", "ark", `notes/${s}`),
    ),
    target(
      "p3",
      "ark",
      "notes/worker",
      {},
      { lastDeploy: { id: "gone", state: "failed" } },
    ),
    target("p3", "ark", "notes/queue"),
    target("p5", "zen", "mail-relay/relay", {}, { state: "exited" }),
  ],
  failed: [],
});
const deployRun = (id: string, state: string, error?: string): DeployRun => ({
  id,
  state,
  ended: error !== undefined,
  error,
});

export const projectsPage = {
  "/api/projects": {
    items: [
      ...projects,
      {
        ...other("p4", "camera-sync", "teal"),
        setup: {
          state: "failed",
          repos: [{ repo: "example/camera-sync", state: "failed" }],
        },
      },
      other("p5", "mail-relay", "amber"),
      other("p6", "handbook", "green"),
      {
        ...other("p7", "a quick try", undefined),
        kind: "scratch",
        repos: [],
        setup: { state: "none", repos: [] },
      },
    ] satisfies Project[],
  },
  "/api/deploy/targets": targets(failing("starting")),
  "/api/deploy/servers/zen/runs/goes": deployRun("goes", "pulling"),
  "/api/deploy/servers/ark/runs/fails": deployRun(
    "fails",
    "failed",
    "container exited with status 1",
  ),
  ...Object.fromEntries(
    ["p4", "p5", "p6", "p7"].map((id) => [
      `/api/projects/${id}/flaky-tests`,
      [],
    ]),
  ),
};
// projectsPageLater is what the targets are once the shop's deploy has failed.
// A page tells a failure only of a deploy it saw going: put it into the page's
// state right after open(), before the first look at the run (POLL_MS).
export const projectsPageLater = targets(failing("failed"));

// A chat that proposes a session to start: spread startChat into open()'s api
// and send startChatEvents on its stream (window.driveStreams, "flow"). Not in
// base(): a listed chat changes the panel of every page. The apply is a write
// of its own, for a check's page.route to answer.
export const startProposal: ChatProposal = {
  id: "pr1",
  chatId: "c1",
  action: "session_create",
  items: [
    {
      id: "0",
      title: "Remember the list's filter per user",
      projectId: "p1",
      kind: "spec",
      repoIds: ["r1", "r1-web"],
      prompt: [
        "The todo list forgets its filter on every reload. Specify how it is remembered per user.",
        "",
        "What is known:",
        "- The filter lives in the page's state only (web/src/list/List.tsx).",
        "- The API already takes it as a query: GET /todos?done=false&owner=me.",
        "- There is a settings table per user, with one JSON column.",
        "",
        "Wanted:",
        "1. The filter is the same after a reload, on the phone and after signing in again.",
        "2. A link with a filter in it wins over the remembered one, and does not change it.",
        "3. Clearing the filter is remembered too.",
        "",
        "Decide where it is stored and what happens to a filter whose owner was deleted.",
        "Not part of it: sorting, and filters shared between users.",
        "Check the export as well: it reads the same query.",
      ].join("\n"),
    },
  ],
  createdAt: ago(2),
  results: [],
};
export const startChat = {
  "/api/projects": {
    items: projects.map((p) =>
      p.id === "p1"
        ? {
            ...p,
            repos: [
              ...p.repos,
              {
                id: "r1-web",
                fullName: "example/todo-web",
                defaultBranch: "main",
              },
            ],
          }
        : p,
    ),
  },
  "/api/chats": [
    {
      id: "c1",
      title: "Remember the filter",
      createdAt: ago(3),
      updatedAt: ago(2),
      running: false,
      failed: false,
      unread: false,
    },
  ] satisfies Chat[],
  "/api/chats/c1/proposals/pr1": startProposal,
};
const inChat = { v: 1 as const, ts: ago(2), session: "c1", turn: "t1" };
export const startChatEvents: TypedEvent[] = [
  {
    ...inChat,
    turn: undefined,
    seq: 1,
    kind: "message.user",
    data: {
      messageId: "m1",
      text: "Start a spec session for remembering the list's filter.",
      origin: "user",
    },
  },
  { ...inChat, seq: 2, kind: "turn.started", data: { messageId: "m1" } },
  {
    ...inChat,
    seq: 3,
    kind: "tool.started",
    data: { toolId: "x1", name: "mcp__flow__propose_action", kind: "mcp" },
  },
  {
    ...inChat,
    seq: 4,
    kind: "tool.finished",
    data: {
      toolId: "x1",
      status: "ok",
      output: JSON.stringify({
        action: "session_create",
        count: 1,
        proposalId: "pr1",
      }),
    },
  },
  {
    ...inChat,
    seq: 5,
    kind: "assistant.text",
    data: {
      blockId: "b1",
      text: "Here is the session. It starts when you click the button.",
    },
  },
  {
    ...inChat,
    seq: 6,
    kind: "turn.ended",
    data: { outcome: "completed", durationMs: 9_000 },
  },
];

// A session with previews: list it in "/api/sessions", pass shotEvents as its
// events. Not in base(): the harness answers JSON only, its images need a
// route of their own that fulfills with shotPng(path).
export const shotSession = session({
  id: "0190a1b2-c3d4-7e5f-8a9b-0123456789ab",
  title: "Login form: labels, spacing, error state",
  branch: "flow/login-form",
  lastActivityAt: ago(5),
});
const shotUrl = (path: string, port = 0) =>
  `https://preview-0123456789ab-${port}.example.com/${path}`;
const shot = (n: number, title: string) =>
  `- [${title}](${shotUrl(`.scratch/shot-${n}.png`)})`;

const shotTurns: { min: number; ask: string; answer: string }[] = [
  {
    min: 90,
    ask: "Show me the sign-up form first.",
    answer: [
      "The sign-up form as it is now:",
      "",
      shot(21, "Sign-up · 1440 px"),
      shot(22, "Sign-up · 390 px"),
      shot(23, "Sign-up · error"),
      shot(24, "Sign-up · dark"),
    ].join("\n"),
  },
  {
    min: 40,
    ask: "And the password reset?",
    answer: `Two pictures, unnamed: ${shotUrl(".scratch/reset-1.png")} and ${shotUrl(".scratch/reset-2.png")}`,
  },
  {
    min: 6,
    ask: "Fix the login form.",
    answer: [
      "The login form is fixed. Before and after:",
      "",
      shot(1, "Login · 1440 px · before"),
      shot(2, "Login · 1440 px · after"),
      shot(3, "Login · 390 px · before"),
      shot(4, "Login · 390 px · after"),
      shot(5, "Error state"),
      shot(6, "Dark mode"),
      shot(7, "Focus on the first field"),
      shot(8, "Password shown"),
      shot(9, "Button while it signs in"),
      "",
      `The mock is [Login mock](${shotUrl("mock/login.html")}), the dev server runs at ${shotUrl("login", 5173)}.`,
    ].join("\n"),
  },
];
export const shotEvents: TypedEvent[] = shotTurns.flatMap(
  ({ min, ask, answer }, i) => {
    const at = {
      v: 1 as const,
      ts: ago(min),
      session: shotSession.id,
      turn: `t${i}`,
    };
    const seq = i * 4;
    return [
      {
        ...at,
        turn: undefined,
        seq: seq + 1,
        kind: "message.user",
        data: { messageId: `m${i}`, text: ask, origin: "user" },
      },
      {
        ...at,
        seq: seq + 2,
        kind: "turn.started",
        data: { messageId: `m${i}` },
      },
      {
        ...at,
        seq: seq + 3,
        kind: "assistant.text",
        data: { blockId: `b${i}`, text: answer },
      },
      {
        ...at,
        seq: seq + 4,
        kind: "turn.ended",
        data: { outcome: "completed", durationMs: 60_000 },
      },
    ] satisfies TypedEvent[];
  },
);

// shotPng is the picture at a path: a page with a card on it, a colour and a
// card height per number in the name, phone-shaped for shots 3 and 4.
export function shotPng(path: string): Buffer {
  const n = Number(/(\d+)\.png$/.exec(path)?.[1] ?? 0);
  const [w, h] = n === 3 || n === 4 ? [390, 844] : [1440, 900];
  const hue = [0, 2, 4].map((k) =>
    Math.round(150 + 90 * Math.cos(n * 1.1 + (k * Math.PI) / 3)),
  );
  const colors = [[238, 240, 244], [205, 210, 220], [255, 255, 255], hue];
  const raw = Buffer.alloc(h * (1 + w));
  const top = h * 0.2;
  const cardW = Math.min(w * 0.8, 520);
  const cardH = h * (0.3 + (n % 5) * 0.07);
  for (let y = 0; y < h; y++) {
    for (let x = 0; x < w; x++) {
      const inCard = Math.abs(x - w / 2) < cardW / 2 && y > top;
      const color =
        y < 48
          ? 1
          : inCard && y < top + 80
            ? 3
            : inCard && y < top + cardH
              ? 2
              : 0;
      raw[y * (1 + w) + 1 + x] = color;
    }
  }
  const chunk = (type: string, data: Buffer) => {
    const body = Buffer.concat([Buffer.from(type), data]);
    const out = Buffer.alloc(body.length + 8);
    out.writeUInt32BE(data.length, 0);
    body.copy(out, 4);
    out.writeUInt32BE(crc32(body), body.length + 4);
    return out;
  };
  const head = Buffer.alloc(13);
  head.writeUInt32BE(w, 0);
  head.writeUInt32BE(h, 4);
  // 8 bits a pixel, by palette.
  head.set([8, 3], 8);
  return Buffer.concat([
    Buffer.from([137, 80, 78, 71, 13, 10, 26, 10]),
    chunk("IHDR", head),
    chunk("PLTE", Buffer.from(colors.flat())),
    chunk("IDAT", deflateSync(raw)),
    chunk("IEND", Buffer.alloc(0)),
  ]);
}
