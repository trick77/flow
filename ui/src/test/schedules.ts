import type {
  AgentCatalog,
  Project,
  Schedule,
  ScheduleRun,
  ScheduleRunTarget,
  SessionSummary,
} from "../api/types.gen";

// Hand-made rows for the schedules tests.

export const project = (id: string, name: string, repo?: string): Project => ({
  id,
  name,
  repos: repo
    ? [{ fullName: repo, defaultBranch: "master" } as Project["repos"][number]]
    : [],
  setup: { state: "none", repos: [] },
  createdAt: "2026-11-20T10:00:00Z",
  defaultModel: "",
  mcpServerIds: [],
});

// target is a target with its times as the server sets them: started unless
// it is pending, ended unless it is open. A test of one that failed before it
// had a session takes startedAt off.
export const target = (
  over: Partial<ScheduleRunTarget> = {},
): ScheduleRunTarget => {
  const status = over.status ?? "changed";
  return {
    id: "t1",
    projectId: "pa",
    projectName: "alpha",
    sessionArchived: false,
    status,
    waiting: false,
    summary: "",
    leftOpen: false,
    error: "",
    startedAt: status === "pending" ? undefined : "2026-11-25T05:12:05Z",
    finishedAt:
      status === "pending" || status === "running"
        ? undefined
        : "2026-11-25T05:13:00Z",
    ...over,
  };
};

export const run = (
  id: string,
  targets: ScheduleRunTarget[],
  over: Partial<ScheduleRun> = {},
): ScheduleRun => ({
  id,
  scheduleId: "sc1",
  slotAt: "2026-11-25T05:12:00Z",
  manual: false,
  startedAt: "2026-11-25T05:12:00Z",
  finishedAt: "2026-11-25T05:19:00Z",
  targets,
  ...over,
});

export const schedule = (over: Partial<Schedule> = {}): Schedule => ({
  id: "sc1",
  name: "Check versions",
  prompt: "Check the versions.",
  projectIds: ["pa"],
  provider: "claude",
  claudeAuth: "subscription_token",
  model: "claude-opus-5-5",
  effort: "default",
  mode: "auto",
  interval: "once a day, early",
  template: "~ 5~7 * * *",
  cron: "12 6 * * *",
  timeZone: "Europe/Zurich",
  summary: "Daily at 06:12",
  enabled: true,
  nextRunAt: "2030-01-15T05:12:00Z",
  running: false,
  unacknowledged: 0,
  createdAt: "2026-11-20T10:00:00Z",
  updatedAt: "2026-11-20T10:00:00Z",
  ...over,
});

export const session = (
  over: Partial<SessionSummary> = {},
): SessionSummary => ({
  id: "s",
  projectId: "pa",
  title: "t",
  titlePending: false,
  provider: "claude",
  model: "claude-opus-5-5",
  mode: "auto",
  status: "done",
  unseen: false,
  repos: [],
  branch: "b",
  backgroundTasks: 0,
  lastActivityAt: "2026-11-25T10:00:00Z",
  createdAt: "2026-11-20T10:00:00Z",
  ...over,
});

export const catalog: AgentCatalog = {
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
      claudeAuths: ["subscription_token"],
      models: [
        { id: "claude-opus-5-5", label: "Opus 5.5" },
        { id: "claude-haiku-5-5", label: "Haiku 5.5" },
      ],
      defaultModel: "claude-opus-5-5",
    },
  ],
  modes: ["plan", "auto"],
};
