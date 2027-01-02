// The run the README's animations show, written down once as a timetable: every
// scene is a moment in it, and states, durations and costs follow from that
// moment. Typed against the API, so a contract change breaks the type check
// here and not the next recording.
import type {
  AgentCatalog,
  Course,
  CourseSpan,
  CourseStep,
  CourseStepId,
  CourseUnit,
  Project,
  SessionRoles,
  SessionStatus,
  SessionSummary,
  SessionUsage,
  UsageStarted,
  UsageTurn,
} from "../src/api/types.gen";
import type { EventPayloads, TypedEvent } from "../src/contract/events.gen";

const FABLE = "claude-fable-5-2";
const OPUS = "claude-opus-5-6";
const SONNET = "claude-sonnet-5-5";
const DEEPSEEK = "deepseek/deepseek-flash";
const REPO = "example/todo-api";
const BRANCH = "flow/filter-todos-by-done";
const HEAD = "4f9c2e1d7a30b586c2e94f1a6d08b7355e1c9a24";
const TITLE = "Filter todos by done";

// ms is a time of the run's day, "14:12" or "14:12:30", in Zurich.
const ms = (time: string) =>
  Date.parse(`2026-12-22T${time.length === 5 ? `${time}:00` : time}+01:00`);
const iso = (time: string) => new Date(ms(time)).toISOString();

interface Span {
  step: CourseStepId;
  from: string;
  to: string;
}

const PLANNING: Span[] = [
  { step: "plan", from: "13:52", to: "13:58" },
  { step: "plan_check", from: "13:58", to: "14:00" },
  { step: "plan", from: "14:00:30", to: "14:04" },
  { step: "plan_check", from: "14:04", to: "14:05" },
];
const APPROVED = "14:08";
const BUILD = "14:12";
const BUILDING: Span[] = [
  { step: "units", from: "14:13", to: "14:20" },
  { step: "code_review", from: "14:21", to: "14:25" },
  { step: "fixes", from: "14:25", to: "14:29" },
  { step: "acceptance", from: "14:29:10", to: "14:32" },
  { step: "gate", from: "14:32:10", to: "14:37" },
  { step: "merge", from: "14:41", to: "14:42" },
  { step: "release", from: "14:42", to: "14:45" },
  { step: "deploy", from: "14:45", to: "14:46" },
];
const WAITS = "14:38";
const GO = "14:41";
const SHIPPED = "14:46";

interface Unit {
  id: string;
  step: "units" | "fixes";
  title: string;
  from: string;
  to: string;
  added: number;
  removed: number;
  usd: number;
}

const UNITS: Unit[] = [
  {
    id: "u1",
    step: "units",
    title: "U1: The store filters by done",
    from: "14:13",
    to: "14:17",
    added: 64,
    removed: 9,
    usd: 0.04,
  },
  {
    id: "u2",
    step: "units",
    title: "U2: GET /todos reads the done parameter",
    from: "14:13",
    to: "14:20",
    added: 118,
    removed: 6,
    usd: 0.07,
  },
  {
    id: "f1",
    step: "fixes",
    title: "F1: Refuse done=TRUE, encode []",
    from: "14:25",
    to: "14:29",
    added: 31,
    removed: 8,
    usd: 0.03,
  },
];

// The orchestrator's turns: what it spent itself, and the subagent it called.
interface Turn {
  from: string;
  to: string;
  own: number;
  agent?: { type: string; from: string; to: string; usd: number };
}

const TURNS: Turn[] = [
  { from: "14:12", to: "14:13", own: 0.31 },
  { from: "14:20", to: "14:21", own: 0.12 },
  {
    from: "14:21",
    to: "14:25",
    own: 0.05,
    agent: { type: "code-reviewer", from: "14:21", to: "14:25", usd: 0.46 },
  },
  {
    from: "14:29",
    to: "14:32",
    own: 0.09,
    agent: {
      type: "acceptance-reviewer",
      from: "14:29:20",
      to: "14:32",
      usd: 0.33,
    },
  },
  { from: "14:32", to: "14:38", own: 0.18 },
  { from: "14:41", to: "14:46", own: 0.14 },
];

// What the orchestrator says, from that moment on.
const WORDS: [string, string][] = [
  ["14:12:20", "I read the spec and split it into units."],
  [
    "14:13",
    "Two units that do not touch each other, built **at the same time**: the store's filter and the endpoint's parameter.",
  ],
  [
    "14:20:30",
    "Both units are checked and committed. An inspector reviews the whole change now.",
  ],
  [
    "14:25",
    "Three findings, all of them hold. They go back to the workshop as **one brief**.",
  ],
  [
    "14:29",
    "The findings are fixed. A fresh pair of eyes checks the result against the spec.",
  ],
  ["14:32", "All four criteria are met. I push the branch, its gate runs."],
  [
    "14:38",
    "Pull request 42 is open and the gate passed. **The merge is yours to give.**\n\n- **Review:** three findings, all fixed\n- **Acceptance:** all four criteria met, nothing built beyond the spec\n- **Release:** it would be `0.4.0`",
  ],
  ["14:41:10", "Merging pull request 42, then the release and the deploy."],
  ["14:46", "`0.4.0` is released and live."],
];

const RECAPS: [string, string][] = [
  ["14:20", "Filter on GET /todos: both units are built."],
  [
    "14:38",
    "Filter on GET /todos built in two units, reviewed, checked against the spec; pull request 42 is open.",
  ],
  ["14:46", "Filter on GET /todos built, reviewed, merged and live as 0.4.0."],
];

const planText = (second: boolean) => `## Goal

\`GET /todos\` takes \`done\` and returns only the matching todos. Without it the list stays as it is.

## Unit 1: The store filters by done

- \`List\` takes an optional \`done\`; the query filters, not the handler.
${second ? "- An index on `done`: the list is read on every page load.\n" : ""}
## Unit 2: GET /todos reads the parameter

- \`done=true\` and \`done=false\` filter.
${second ? "- Anything else is refused with `400`, it never falls back to the whole list." : "- Anything else returns the whole list."}

## Acceptance criteria

- AC-1: \`done=true\` returns only todos that are done
- AC-2: \`done=false\` returns only open todos
- AC-3: without \`done\` the list is unchanged
- AC-4: ${second ? "any other value answers `400`" : "any other value is ignored"}
`;

const noTokens = {
  inputTokens: 0,
  outputTokens: 0,
  cacheReadTokens: 0,
  cacheWriteTokens: 0,
};

const catalog: AgentCatalog = {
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
  repos: [{ id: "r1", fullName: REPO, defaultBranch: "main" }],
  setup: { state: "done", repos: [{ repo: REPO, state: "done" }] },
  createdAt: "2026-11-02T09:00:00Z",
  defaultModel: "",
  color: "rose",
  kind: "standard",
  mcpServerIds: [],
};

// Scene is one still: what the API answers and the log's events at a moment.
export interface Scene {
  name: string;
  // The clock the page sees, and how long the still stands, in ms.
  now: number;
  hold: number;
  session: "spec" | "build";
  // The button the pointer rests on, or the text it clicked.
  point?: string;
  click?: string;
  api: Record<string, unknown>;
  events: TypedEvent[];
}

const last = <T>(list: [string, T][], now: number): T | undefined =>
  list.filter(([at]) => ms(at) <= now).pop()?.[1];

function spansAt(all: readonly Span[], now: number): CourseSpan[] {
  return all.flatMap((s, i) =>
    ms(s.from) <= now
      ? [
          {
            step: s.step,
            seq: i + 1,
            at: iso(s.from),
            ...(ms(s.to) <= now && { end: iso(s.to) }),
          },
        ]
      : [],
  );
}

function stepAt(
  id: CourseStepId,
  spans: readonly CourseSpan[],
  more: Partial<CourseStep> = {},
): CourseStep {
  const own = spans.filter((s) => s.step === id);
  const newest = own[own.length - 1];
  const done = newest?.end !== undefined;
  return {
    id,
    state: !newest ? "pending" : done ? "done" : "running",
    round: Math.max(1, own.length),
    ...(newest && { at: newest.end ?? newest.at }),
    ...more,
  };
}

function specCourse(now: number): Course {
  const spans = spansAt(PLANNING, now);
  const plans = spans.filter((s) => s.step === "plan" && s.end).length;
  const checks = spans.filter((s) => s.step === "plan_check");
  const answered = checks.filter((s) => s.end).length;
  const approved = ms(APPROVED) <= now;
  return {
    steps: [
      {
        ...stepAt("plan", spans, { version: plans, model: FABLE }),
        // Proposed, it runs until the owner approves it.
        state: approved ? "done" : "running",
        ...(approved && { at: iso(APPROVED) }),
      },
      stepAt("plan_check", spans, {
        read: checks.length,
        count: checks.length,
        provider: "opencode",
        model: DEEPSEEK,
      }),
    ],
    spans,
    ...(answered > 0 && {
      objections: [
        {
          pass: 1,
          claim: "`done=yes` silently returns every todo",
          why: "A typo in the client reads as an unfiltered list.",
          change: "Refuse any other value with 400.",
        },
        {
          pass: 1,
          claim: "The filter scans the whole table",
          why: "The list is read on every page load.",
          change: "Add an index on done.",
        },
      ],
    }),
    answers: checks.flatMap((s, i) =>
      s.end
        ? [{ session: "reviewer", pass: i + 1, count: i === 0 ? 2 : 0 }]
        : [],
    ),
  };
}

function buildCourse(now: number): Course {
  const spans = spansAt(BUILDING, now);
  const ended = (id: CourseStepId) =>
    spans.some((s) => s.step === id && s.end !== undefined);
  const went = ms(GO) <= now;
  const units = UNITS.filter((u) => ms(u.from) <= now).map((u): CourseUnit => {
    const done = ms(u.to) <= now;
    return {
      id: u.id,
      step: u.step,
      title: u.title,
      session: true,
      state: done ? "done" : "running",
      at: iso(u.from),
      ms: (done ? ms(u.to) : now) - ms(u.from),
      ...(done && { added: u.added, removed: u.removed }),
      ...(u.step === "fixes" && { after: 3 }),
    };
  });
  const review = spans.find((s) => s.step === "code_review");
  return {
    steps: [
      {
        id: "spec",
        state: "done",
        round: 1,
        at: iso(BUILD),
        spec: { sessionId: "spec", title: TITLE, version: 2 },
      },
      stepAt("units", spans, { provider: "opencode", model: DEEPSEEK }),
      stepAt("code_review", spans, { level: "High", count: 3, model: OPUS }),
      stepAt("fixes", spans, { provider: "opencode", model: DEEPSEEK }),
      stepAt("acceptance", spans, { model: OPUS }),
      stepAt("gate", spans, { commit: HEAD, model: OPUS }),
      stepAt("merge", spans, { pr: 42 }),
      stepAt("release", spans),
      stepAt("deploy", spans),
    ],
    spans,
    units,
    ...(review && {
      passes: [
        {
          level: "High",
          at: review.at,
          ...(review.end && { end: review.end, count: 3 }),
        },
      ],
    }),
    ...(ended("acceptance") && {
      acceptance: {
        criteria: [
          "`done=true` returns only todos that are done",
          "`done=false` returns only open todos",
          "without `done` the list is unchanged",
          "any other value answers `400`",
        ].map((text, i) => ({
          id: `AC-${i + 1}`,
          text,
          result: "met" as const,
        })),
      },
    }),
    ...(ms(WAITS) <= now && {
      pull: {
        number: 42,
        title: TITLE,
        branch: BRANCH,
        base: "main",
        commits: 3,
        ...(ended("merge") && {
          method: "rebase" as const,
          mergedAt: iso("14:42"),
        }),
      },
    }),
    ...(ended("release") && {
      release: { at: iso("14:45"), version: "0.4.0" },
    }),
    ...(ended("release") && {
      deploy: {
        state: ended("deploy") ? ("done" as const) : ("running" as const),
        version: "0.4.0",
        at: iso("14:45"),
      },
    }),
    head: HEAD,
    deployable: true,
    ...(went && {
      go: { through: "deploy" as const, at: iso(GO) },
      decisions: [
        { kind: "go" as const, at: iso(GO), through: "deploy" as const },
      ],
    }),
  };
}

const buildWorks = (now: number) =>
  (now >= ms(BUILD) && now < ms(WAITS)) || (now >= ms(GO) && now < ms(SHIPPED));

function sessionsAt(now: number): SessionSummary[] {
  const common = {
    projectId: "p1",
    titlePending: false,
    unseen: false,
    repos: ["todo-api"],
    branch: BRANCH,
    backgroundTasks: 0,
  };
  const built = now >= ms(BUILD);
  const approved = now >= ms(APPROVED);
  const proposed = now >= ms("14:05");
  const specStatus: SessionStatus = approved
    ? "done"
    : proposed
      ? "plan"
      : "working";
  const checking = specCourse(now).steps[1].state === "running";
  const out: SessionSummary[] = [
    {
      ...common,
      id: "spec",
      title: TITLE,
      provider: "claude",
      model: FABLE,
      mode: "plan",
      modeCap: "plan",
      role: "standard",
      kind: "spec",
      status: specStatus,
      createdAt: iso("13:52"),
      lastActivityAt: iso(approved ? APPROVED : "13:58"),
      ...(specStatus === "working" && { turnStartedAt: iso("13:52") }),
      ...(approved && { specApprovedAt: iso(APPROVED) }),
      ...(built && { builtBy: "build", settled: true }),
      course: specCourse(now),
    },
    {
      ...common,
      id: "reviewer",
      parentId: "spec",
      worksIn: "spec",
      reviewRole: "plan-reviewer",
      title: "Plan review",
      provider: "opencode",
      model: DEEPSEEK,
      mode: "auto",
      status: checking ? "working" : "done",
      createdAt: iso("13:58"),
      lastActivityAt: iso("14:00"),
      ...(approved && { endedAt: iso(APPROVED) }),
    },
  ];
  if (!built) return out;
  const works = buildWorks(now);
  const waits = now >= ms(WAITS) && now < ms(GO);
  const recap = last(RECAPS, now);
  out.push({
    ...common,
    id: "build",
    title: TITLE,
    provider: "claude",
    model: OPUS,
    mode: "auto",
    role: "orchestrator",
    kind: "build",
    composition: "orchestrated-opencode",
    specId: "spec",
    fromSpec: true,
    status: works ? "working" : "done",
    createdAt: iso(BUILD),
    lastActivityAt: works
      ? new Date(now).toISOString()
      : iso(waits ? WAITS : SHIPPED),
    ...(works && { turnStartedAt: iso(now >= ms(GO) ? GO : BUILD) }),
    ...(waits && { openPulls: [{ repo: REPO, number: 42 }] }),
    ...(recap && {
      recap,
      recapAt: iso(RECAPS.filter(([at]) => ms(at) <= now).pop()![0]),
    }),
    course: buildCourse(now),
  });
  for (const u of UNITS) {
    if (ms(u.from) > now) continue;
    const done = ms(u.to) <= now;
    out.push({
      ...common,
      id: u.id,
      parentId: "build",
      worksIn: "build",
      title: u.title,
      provider: "opencode",
      model: DEEPSEEK,
      mode: "auto",
      status: done ? "done" : "working",
      createdAt: iso(u.from),
      lastActivityAt: iso(done ? u.to : u.from),
      ...(!done && { turnStartedAt: iso(u.from) }),
    });
  }
  return out;
}

const cents = (usd: number) => Math.round(usd * 100) / 100;

const totals = (turns: number, costUsd?: number) => ({
  turns,
  unreportedTurns: 0,
  durationMs: 0,
  usage: noTokens,
  ...(costUsd !== undefined && { costUsd: cents(costUsd) }),
});

const modelCost = (provider: string, model: string, costUsd: number) => ({
  provider,
  model,
  turns: 1,
  usage: noTokens,
  costUsd: cents(costUsd),
});

function usageAt(now: number): SessionUsage {
  const ended = TURNS.filter((t) => ms(t.to) <= now);
  const own = ended.reduce((n, t) => n + t.own, 0);
  const agents = ended.reduce((n, t) => n + (t.agent?.usd ?? 0), 0);
  const turns = ended.map((t, i): UsageTurn => ({
    seq: i + 1,
    turn: `t${i + 1}`,
    startedAt: iso(t.from),
    endedAt: iso(t.to),
    durationMs: ms(t.to) - ms(t.from),
    outcome: "completed",
    provider: "claude",
    model: OPUS,
    effort: "high",
    usage: noTokens,
    costUsd: cents(t.own + (t.agent?.usd ?? 0)),
    models: [],
    subagents: t.agent
      ? [
          {
            toolId: `a${i + 1}`,
            agentType: t.agent.type,
            background: false,
            startedAt: iso(t.agent.from),
            durationMs: ms(t.agent.to) - ms(t.agent.from),
            costUsd: t.agent.usd,
            status: "ok",
          },
        ]
      : [],
  }));
  const session = (
    id: string,
    provider: string,
    model: string,
    usd: number,
    more: Partial<UsageStarted> = {},
  ): UsageStarted => ({
    sessionId: id,
    provider,
    model,
    archived: false,
    totals: totals(1, usd),
    models: [modelCost(provider, model, usd)],
    ...more,
  });
  return {
    sessionId: "build",
    provider: "claude",
    composition: "orchestrated-opencode",
    totals: totals(ended.length, ended.length > 0 ? own + agents : undefined),
    models: own > 0 ? [modelCost("claude", OPUS, own + agents)] : [],
    helpers: { calls: 0, inputTokens: 0, outputTokens: 0 },
    started: UNITS.filter((u) => ms(u.to) <= now).map((u) =>
      session(u.id, "opencode", DEEPSEEK, u.usd, { worksIn: "build" }),
    ),
    linked: [
      session("spec", "claude", FABLE, 0.62, { link: "spec" }),
      session("reviewer", "opencode", DEEPSEEK, 0.02, {
        worksIn: "spec",
        reviewRole: "plan-reviewer",
      }),
    ],
    turns,
  };
}

// Who works in the build.
const buildRoles: SessionRoles = {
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

// log numbers events as the host does.
function log(session: string) {
  const events: TypedEvent[] = [];
  const add = <K extends keyof EventPayloads>(
    at: string,
    kind: K,
    data: EventPayloads[K],
    turn?: string,
  ) => {
    events.push({
      v: 1,
      seq: events.length + 1,
      ts: iso(at),
      session,
      kind,
      data,
      ...(turn && { turn }),
    } as TypedEvent);
  };
  return { events, add };
}

function specEvents(now: number): TypedEvent[] {
  const { events, add } = log("spec");
  const was = (at: string) => ms(at) <= now;
  add("13:52", "message.user", {
    messageId: "m1",
    text: "GET /todos should filter by done.",
    origin: "user",
  });
  add("13:52", "session.status", { status: "working" });
  add("13:52", "turn.started", { messageId: "m1" }, "t1");
  if (was("13:58"))
    add(
      "13:58",
      "plan.proposed",
      { requestId: "plan1", plan: planText(false) },
      "t1",
    );
  if (was("14:00"))
    add(
      "14:00",
      "plan.resolved",
      { requestId: "plan1", decision: "expired" },
      "t1",
    );
  if (was("14:04"))
    add(
      "14:04",
      "plan.proposed",
      { requestId: "plan2", plan: planText(true) },
      "t1",
    );
  if (was("14:05")) add("14:05", "session.status", { status: "plan" }, "t1");
  if (was(APPROVED)) {
    add(
      APPROVED,
      "plan.resolved",
      { requestId: "plan2", decision: "approved" },
      "t1",
    );
    add(
      APPROVED,
      "turn.ended",
      { outcome: "completed", durationMs: 1000 },
      "t1",
    );
    add(APPROVED, "session.status", { status: "done" });
  }
  return events;
}

function buildEvents(now: number): TypedEvent[] {
  const { events, add } = log("build");
  add(BUILD, "message.user", {
    messageId: "m1",
    text: "Build the approved spec.",
    origin: "user",
  });
  add(BUILD, "session.status", { status: "working" });
  add(BUILD, "turn.started", { messageId: "m1" }, "t1");
  const end = (at: string, turn: string) => {
    add(at, "turn.ended", { outcome: "completed", durationMs: 1000 }, turn);
    add(at, "session.status", { status: "done" });
  };
  for (const [i, [at, text]] of WORDS.entries()) {
    if (ms(at) > now) break;
    if (
      at > GO &&
      !events.some(
        (e) => e.kind === "message.user" && e.data.messageId === "m2",
      )
    ) {
      add(GO, "message.user", {
        messageId: "m2",
        text: "Merge #42, release and deploy.",
        origin: "user",
      });
      add(GO, "session.status", { status: "working" });
      add(GO, "turn.started", { messageId: "m2" }, "t2");
    }
    const turn = at > GO ? "t2" : "t1";
    add(at, "assistant.text", { blockId: `b${i}`, text }, turn);
    if (at === WAITS || at === SHIPPED) end(at, turn);
  }
  return events;
}

function scene(
  name: string,
  time: string,
  hold: number,
  session: Scene["session"],
  pointer: Pick<Scene, "point" | "click"> = {},
): Scene {
  const now = ms(time);
  const events = session === "spec" ? specEvents(now) : buildEvents(now);
  const sessions = sessionsAt(now).map((s) =>
    s.id === session ? { ...s, lastSeq: events.length } : s,
  );
  return {
    name,
    now,
    hold,
    session,
    ...pointer,
    events,
    api: {
      "/api/auth/session": { signedIn: true, mode: "dev", name: "dev" },
      "/api/projects": { items: [project] },
      "/api/sessions": { items: sessions },
      "/api/agents": catalog,
      "/api/sandbox": { state: "warm" },
      [`/api/sessions/${session}/usage`]: usageAt(now),
      "/api/sessions/build/roles": buildRoles,
    },
  };
}

const run: Scene[] = [
  scene("plan-check", "13:59", 1800, "spec"),
  scene("objections", "14:00:20", 2600, "spec"),
  scene("plan-v2", "14:06", 2600, "spec", { point: "Approve" }),
  scene("breakdown", "14:12:40", 1200, "build"),
  scene("build", "14:14", 1300, "build"),
  scene("build-half", "14:18", 1300, "build"),
  scene("review", "14:23", 1300, "build"),
  scene("fix", "14:27", 1600, "build"),
  scene("acceptance", "14:31", 1300, "build"),
  scene("gate", "14:35", 1300, "build"),
  scene("your-go", "14:39", 3000, "build", { point: "Go" }),
  scene("merge", "14:41:30", 900, "build"),
  scene("release", "14:44", 900, "build"),
  scene("deploy", "14:45:30", 900, "build"),
  scene("shipped", "14:47", 4000, "build"),
];

const spec: Scene[] = [
  scene("reading", "13:59", 2200, "spec"),
  scene("objections", "14:00:10", 2000, "spec"),
  scene("why", "14:00:20", 3800, "spec", {
    click: "silently returns every todo",
  }),
  scene("version-2", "14:04:30", 3200, "spec"),
  scene("approve", "14:06", 2600, "spec", { point: "Approve" }),
  scene("approved", "14:09", 3600, "spec", { point: "Start build" }),
];

// The recordings by file name (docs/images/<name>.webp), and how high each is.
export const recordings = [
  { name: "run", height: 900, scenes: run },
  { name: "spec", height: 740, scenes: spec },
];
