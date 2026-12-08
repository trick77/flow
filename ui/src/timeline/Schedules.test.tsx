import {
  fireEvent,
  render,
  screen,
  waitFor,
  within,
} from "@testing-library/react";

import type {
  Provider,
  ScheduleItem,
  TypedEvent,
} from "../contract/events.gen";
import type { AgentCatalog } from "../api/types.gen";
import { loadCatalog, resetCatalog } from "../composer/catalog";
import { resources } from "../i18n/resources";
import { fixtureLines, mk } from "../test/flowEvents";
import { json, routeFetch } from "../test/routeFetch";
import { TurnCause } from "./Activity";
import {
  foldEvents,
  type FoldItem,
  hostGone,
  shownSchedule,
  type TaskRow,
  taskRuns,
  type ToolRow,
} from "./fold";
import { formatWhen, scheduleFacts } from "./schedule";
import { ScheduleBar } from "./ScheduleBar";
import { emptyStream, reduceStream, type StreamState } from "./state";
import { Timeline } from "./Timeline";

const en = resources.en.timeline;
const t = "t-1";

type Msg = Record<string, unknown> & {
  type: string;
  subtype?: string;
  tool_use_id?: string;
  tool_use_result?: unknown;
  message?: { content?: unknown };
};

// recorded is a recording's SDK messages (contract/fixtures/mapping).
function recorded(name: string): Msg[] {
  return fixtureLines(`mapping/claude-schedules/${name}`)
    .map((l) => JSON.parse(l) as { msg?: Msg })
    .flatMap((r) => (r.msg ? [r.msg] : []));
}

interface Block {
  type: string;
  id?: string;
  name?: string;
  input?: unknown;
  tool_use_id?: string;
  content?: unknown;
}

// flowEvents turns a recording's messages into the Flow events the Claude
// adapter makes of them, as far as the timeline reads them: tool calls and
// results, task messages as pass-throughs under their call.
function flowEvents(msgs: Msg[], from = 2): TypedEvent[] {
  const out: TypedEvent[] = [];
  let seq = from;
  for (const m of msgs) {
    const blocks = Array.isArray(m.message?.content)
      ? (m.message.content as Block[])
      : [];
    if (m.type === "assistant") {
      for (const b of blocks) {
        if (b.type !== "tool_use") continue;
        out.push(
          mk(
            "tool.started",
            { toolId: b.id!, name: b.name!, kind: "other", input: b.input },
            { seq: seq++, turn: t },
          ),
        );
      }
    } else if (m.type === "user") {
      for (const b of blocks) {
        if (b.type !== "tool_result") continue;
        out.push(
          mk(
            "tool.finished",
            {
              toolId: b.tool_use_id!,
              status: "ok",
              output: typeof b.content === "string" ? b.content : undefined,
              rawResult: m.tool_use_result,
            },
            { seq: seq++, turn: t },
          ),
        );
      }
    } else if (m.type === "system" && m.subtype?.startsWith("task_")) {
      out.push(
        mk(
          "provider.passthrough",
          { provider: "claude", name: `system/${m.subtype}`, raw: m },
          {
            seq: seq++,
            turn: t,
            ...(m.tool_use_id !== undefined && { parentTool: m.tool_use_id }),
          },
        ),
      );
    }
  }
  return out;
}

const turnStarted = mk("turn.started", { messageId: "m" }, { seq: 1, turn: t });
const turnEnded = mk(
  "turn.ended",
  { outcome: "completed", durationMs: 3000 },
  { seq: 999, turn: t },
);

function stateOf(events: TypedEvent[]): StreamState {
  return events.reduce<StreamState>(
    (s, event) => reduceStream(s, { type: "event", event }),
    emptyStream,
  );
}

const fold = (events: TypedEvent[]) => foldEvents(stateOf(events));

const rowsOf = (f: ReturnType<typeof fold>) =>
  f.items.flatMap((i) => (i.type === "fold" ? i.rows : []));

// The workflow recording up to (not with) the task's own end.
const workflowMsgs = recorded("workflow.jsonl");
const workflowEnd = workflowMsgs.findIndex((m) => m.subtype === "task_updated");
const workflowRunning = flowEvents(workflowMsgs.slice(0, workflowEnd));
const workflowDone = flowEvents(workflowMsgs);

describe("workflow rows in the fold", () => {
  it("puts a recorded workflow on its call's row, running in the background", () => {
    const f = fold([turnStarted, ...workflowRunning, turnEnded]);
    const rows = rowsOf(f);
    expect(rows.map((r) => r.key)).toEqual([
      "tool:toolu_01X1tS7JG4Zffrced9XedSa1",
    ]);
    const task = (rows[0] as ToolRow).task!;
    expect(task).toMatchObject({
      taskId: "w8xclgdg6",
      taskType: "local_workflow",
      workflowName: "twowords",
      background: true,
      // The last task_progress's usage.
      usage: { tokens: 43559, toolUses: 0, durationMs: 2685 },
    });
    expect(taskRuns(task)).toBe(true);
    // The call returned, the workflow goes on after its turn.
    expect(f.lateWork).toBe(true);
  });

  it("ends it with the notification's status and usage", () => {
    const f = fold([turnStarted, ...workflowDone, turnEnded]);
    const task = (rowsOf(f)[0] as ToolRow).task!;
    expect(task).toMatchObject({
      status: "completed",
      usage: { tokens: 43559, toolUses: 0, durationMs: 2651 },
    });
    expect(f.lateWork).toBe(false);
  });

  it("names a workflow without a name by its description, on its own row", () => {
    const f = fold([
      turnStarted,
      mk(
        "provider.passthrough",
        {
          provider: "claude",
          name: "system/task_started",
          raw: {
            type: "system",
            subtype: "task_started",
            task_id: "w1",
            task_type: "local_workflow",
            description: "two agents, one word each",
          },
        },
        { seq: 2, turn: t },
      ),
    ]);
    expect(rowsOf(f)[0]).toMatchObject({
      type: "task",
      taskId: "w1",
      workflowName: "two agents, one word each",
      background: true,
    });
  });

  it("counts a new run's usage from its own start", () => {
    const progress = (seq: number, run: string, tokens: number) =>
      mk(
        "provider.passthrough",
        {
          provider: "claude",
          name: "system/task_progress",
          raw: {
            type: "system",
            subtype: "task_progress",
            task_id: "w1",
            run_id: run,
            usage: { total_tokens: tokens },
          },
        },
        { seq, turn: t },
      );
    const start = (seq: number, run: string) =>
      mk(
        "provider.passthrough",
        {
          provider: "claude",
          name: "system/task_started",
          raw: {
            type: "system",
            subtype: "task_started",
            task_id: "w1",
            run_id: run,
            task_type: "local_workflow",
          },
        },
        { seq, turn: t },
      );
    const f = fold([
      turnStarted,
      start(2, "r1"),
      progress(3, "r1", 500),
      start(4, "r2"),
    ]);
    expect((rowsOf(f)[0] as TaskRow).usage).toBeUndefined();
    // A progress of a task never seen stays a generic row.
    const odd = fold([turnStarted, progress(2, "r1", 5)]);
    expect(rowsOf(odd)[0].type).toBe("raw");
  });

  it("drops a progress cut short: no raw row, the last usage stays", () => {
    const cut = (seq: number) =>
      mk(
        "provider.passthrough",
        {
          provider: "claude",
          name: "system/task_progress",
          raw: '{"type":"system","subtype":"task_progress","task_id":"w8x',
          rawTruncated: true,
        },
        { seq, turn: t, parentTool: "toolu_01X1tS7JG4Zffrced9XedSa1" },
      );
    const f = fold([
      turnStarted,
      ...workflowRunning,
      ...Array.from({ length: 40 }, (_, i) => cut(500 + i)),
      turnEnded,
    ]);
    const rows = rowsOf(f);
    expect(rows.map((r) => r.type)).toEqual(["tool"]);
    expect((rows[0] as ToolRow).task?.usage).toEqual({
      tokens: 43559,
      toolUses: 0,
      durationMs: 2685,
    });
  });
});

describe("turns a schedule fired", () => {
  const started = (data: object, seq = 1, turn = t) =>
    mk("turn.started", { messageId: "", ...data } as never, { seq, turn });

  it("carries the trigger and its due time on the turn's first group", () => {
    const f = fold([
      started({
        origin: "provider",
        trigger: "wakeup",
        scheduledFor: "2026-12-04T22:26:00Z",
      }),
    ]);
    expect(f.items[0]).toMatchObject({
      type: "fold",
      selfStarted: true,
      trigger: "wakeup",
      scheduledFor: "2026-12-04T22:26:00Z",
    });
  });

  it("ignores a trigger on a turn a message started", () => {
    const f = fold([
      started({ origin: "user", trigger: "cron" }),
      mk(
        "tool.started",
        { toolId: "a", name: "Read", kind: "read" },
        { seq: 2, turn: t },
      ),
    ]);
    const g = f.items[0] as FoldItem;
    expect(g.selfStarted).toBeUndefined();
    expect(g.trigger).toBeUndefined();
  });

  it("does so for a turn without a turn id too", () => {
    const f = foldEvents(
      stateOf([
        mk("turn.started", { origin: "provider", trigger: "cron" } as never, {
          seq: 1,
        }),
      ]),
    );
    expect(f.items[0]).toMatchObject({ selfStarted: true, trigger: "cron" });
  });
});

describe("the schedule snapshot", () => {
  const item = (id: string): ScheduleItem => ({
    id,
    schedule: "*/1 * * * *",
    humanSchedule: "Every minute",
    prompt: "say tick",
    recurring: true,
  });
  const snap = (seq: number, items: ScheduleItem[]) =>
    mk("schedule.updated", { items }, { seq });

  it("replaces the last one; an empty one is nothing", () => {
    expect(fold([]).schedule).toBeUndefined();
    const two = fold([snap(1, [item("a")]), snap(2, [item("b"), item("c")])]);
    expect(two.schedule?.map((i) => i.id)).toEqual(["b", "c"]);
    expect(fold([snap(1, [item("a")]), snap(2, [])]).schedule).toBeUndefined();
  });

  it("goes with the agent process: a new host, a host gone", () => {
    const resumed = fold([
      snap(1, [item("a")]),
      mk("session.resumed", {} as never, { seq: 2 }),
    ]);
    expect(resumed.schedule).toBeUndefined();
    const live = fold([snap(1, [item("a")])]);
    expect(live.schedule).toHaveLength(1);
    expect(hostGone(live).schedule).toBeUndefined();
  });

  it("shows only while the session's row says something is scheduled", () => {
    // The host ended without a new one starting: its last snapshot stays in
    // the log, the row knows better.
    const live = fold([snap(1, [item("a")])]);
    expect(shownSchedule(live, true)?.map((i) => i.id)).toEqual(["a"]);
    expect(shownSchedule(live, false)).toBeUndefined();
    expect(shownSchedule(live, undefined)).toBeUndefined();
    expect(shownSchedule(fold([]), true)).toBeUndefined();
  });
});

function show(events: TypedEvent[], provider: Provider = "claude") {
  render(
    <Timeline
      sessionId="s1"
      folded={fold(events)}
      working={false}
      provider={provider}
    />,
  );
  // The groups open by hand.
  for (const b of screen.queryAllByRole("button", { expanded: false })) {
    if (b.classList.contains("fold-head")) fireEvent.click(b);
  }
}

// seedCatalog loads the catalog that supplies the agent's capabilities, its
// Claude declaring taskStop as given: Timeline never fetches it
// (useLoadedCatalog), the app shell does.
async function seedCatalog(taskStop = true) {
  resetCatalog();
  const catalog: AgentCatalog = {
    providers: [
      {
        provider: "claude",
        available: true,
        capabilities: {
          taskStop,
          taskStopInTurn: true,
          autoAsks: true,
          planApproval: true,
          planReadOnly: true,
        },
        models: [{ id: "claude-opus-5-5", label: "Opus 5.5" }],
      },
    ],
    modes: ["plan", "ask", "accept_edits", "auto", "full_access"],
  };
  vi.stubGlobal(
    "fetch",
    vi.fn(async () => json(200, catalog)),
  );
  await loadCatalog();
  vi.unstubAllGlobals();
}

// Every test gets Claude's capabilities from a loaded catalog.
beforeEach(() => seedCatalog());
afterEach(() => {
  vi.unstubAllGlobals();
  resetCatalog();
});

describe("workflow rows", () => {
  const rowId = "tool:toolu_01X1tS7JG4Zffrced9XedSa1";

  it("shows a running workflow's name, state, usage and its stop", async () => {
    const calls = routeFetch({
      "POST /api/sessions/s1/interrupt": new Response(null, { status: 204 }),
    });
    show([turnStarted, ...workflowRunning, turnEnded]);
    const row = screen.getByTestId(rowId);
    expect(row).toHaveTextContent(`${en.workflowRunning} twowords`);
    expect(row).toHaveTextContent(en.taskStatusRunning);
    expect(row).toHaveTextContent("43.6K tokens");
    expect(within(row).getByTitle("43'559 tokens")).toBeInTheDocument();
    // The script on demand.
    fireEvent.click(within(row).getByRole("button", { expanded: false }));
    expect(row.querySelector("pre")?.textContent).toContain(
      "export const meta",
    );
    const stop = within(row).getByRole("button", { name: "Stop twowords" });
    fireEvent.click(stop);
    await waitFor(() => expect(calls).toHaveLength(1));
    expect(calls[0].body).toEqual({ taskId: "w8xclgdg6" });
    // Taken: it stays pending until the task reports its end.
    await new Promise((r) => setTimeout(r, 0));
    expect(stop).toBeDisabled();
    expect(stop).toHaveTextContent(en.taskStopping);
  });

  it("says when a stop failed, and it can be tried again", async () => {
    routeFetch({
      "POST /api/sessions/s1/interrupt": json(409, { code: "not_running" }),
    });
    show([turnStarted, ...workflowRunning, turnEnded]);
    const row = screen.getByTestId(rowId);
    const stop = within(row).getByRole("button", { name: "Stop twowords" });
    fireEvent.click(stop);
    expect(await within(row).findByRole("alert")).toBeInTheDocument();
    await waitFor(() => expect(stop).toBeEnabled());
    expect(stop).toHaveTextContent(en.taskStop);
  });

  it("shows a finished one without a stop", () => {
    show([turnStarted, ...workflowDone, turnEnded]);
    const row = screen.getByTestId(rowId);
    expect(row).toHaveTextContent(`${en.workflowRan} twowords`);
    expect(row).toHaveTextContent(en.taskStatus.completed);
    expect(row).toHaveTextContent("2s");
    expect(within(row).queryByRole("button", { name: /^Stop/ })).toBeNull();
  });

  it("offers no per-task stop where the agent declares none", async () => {
    await seedCatalog(false);
    show([turnStarted, ...workflowRunning, turnEnded]);
    const row = screen.getByTestId(rowId);
    expect(within(row).queryByRole("button", { name: /^Stop/ })).toBeNull();
  });

  it("puts the stop on any running background task's row", async () => {
    const calls = routeFetch({
      "POST /api/sessions/s1/interrupt": new Response(null, { status: 204 }),
    });
    show([
      turnStarted,
      mk(
        "tool.started",
        {
          toolId: "b1",
          name: "Bash",
          kind: "bash",
          command: "sleep 45",
          description: "Sleep in background",
        },
        { seq: 2, turn: t },
      ),
      mk(
        "provider.passthrough",
        {
          provider: "claude",
          name: "system/task_started",
          raw: {
            type: "system",
            subtype: "task_started",
            task_id: "bt1",
            tool_use_id: "b1",
            task_type: "local_bash",
            is_backgrounded: true,
          },
        },
        { seq: 3, turn: t, parentTool: "b1" },
      ),
      mk("tool.finished", { toolId: "b1", status: "ok" }, { seq: 4, turn: t }),
      turnEnded,
    ]);
    const row = screen.getByTestId("tool:b1");
    fireEvent.click(
      within(row).getByRole("button", { name: "Stop Sleep in background" }),
    );
    await waitFor(() => expect(calls).toHaveLength(1));
    expect(calls[0].body).toEqual({ taskId: "bt1" });
  });
});

describe("schedule tool rows", () => {
  it("shows a wake-up: in how long, at what time, why and what", () => {
    const msgs = recorded("wakeup.jsonl");
    show([turnStarted, ...flowEvents(msgs), turnEnded]);
    const row = screen.getByTestId("tool:toolu_018pdHnZ3MHLKECkccxg6jHf");
    expect(row).toHaveTextContent(
      `${en.scheduleTools.wakeup} in 1m 00s → ${formatWhen(1796426760000)}`,
    );
    fireEvent.click(within(row).getByRole("button", { expanded: false }));
    expect(row).toHaveTextContent(en.scheduleField.reason);
    expect(row).toHaveTextContent("say woke");
  });

  it("shows crons: the schedule, once or recurring, a cancel, a list", () => {
    const msgs = recorded("cron.jsonl");
    show([turnStarted, ...flowEvents(msgs), turnEnded]);
    const once = screen.getByTestId("tool:toolu_01FKP3UzK1n9MPPehkpHBENL");
    expect(once).toHaveTextContent(
      `${en.scheduleTools.cronCreate} 35 23 4 12 *`,
    );
    expect(once).toHaveTextContent(en.scheduleOnce);
    const every = screen.getByTestId("tool:toolu_01JnPFeRfLLvbZZdkqRuh5NK");
    expect(every).toHaveTextContent(
      `${en.scheduleTools.cronCreate} Every minute`,
    );
    expect(every).toHaveTextContent(en.scheduleRecurring);
    fireEvent.click(within(every).getByRole("button", { expanded: false }));
    expect(every).toHaveTextContent("say every");
    expect(every).toHaveTextContent("*/1 * * * *");
    expect(every).toHaveTextContent("50fda368");
    const cancel = screen.getByTestId("tool:toolu_01VCHUJ2X3Dj6ewdpHi24jVQ");
    expect(cancel).toHaveTextContent(`${en.scheduleTools.cronDelete} 50fda368`);
    const list = screen.getByTestId("tool:toolu_01Qh1rJWkLqUTrZdfxZ1JkRs");
    expect(list).toHaveTextContent(en.scheduleTools.cronList);
    expect(list).toHaveTextContent("1 scheduled");
    fireEvent.click(within(list).getByRole("button", { expanded: false }));
    expect(list).toHaveTextContent("say oneshot");
  });

  it("reads what a call carries, nothing more", () => {
    const row = {
      type: "tool",
      key: "tool:x",
      toolId: "x",
      name: "ScheduleWakeup",
      kind: "other",
      nested: false,
      input: "{truncated",
      inputTruncated: true,
    } as ToolRow;
    expect(scheduleFacts(row, "wakeup")).toEqual({});
    expect(
      scheduleFacts(
        {
          ...row,
          name: "CronCreate",
          input: { cron: "0 3 * * *", prompt: "p", recurring: false },
          finished: {
            status: "ok",
            rawResult: { id: "c1", nextFireAt: "2026-12-05T02:00:00Z" },
          },
        },
        "cronCreate",
      ),
    ).toEqual({
      cron: "0 3 * * *",
      prompt: "p",
      recurring: false,
      id: "c1",
      next: Date.parse("2026-12-05T02:00:00Z"),
    });
  });

  it("says a failed call failed", () => {
    show([
      turnStarted,
      mk(
        "tool.started",
        { toolId: "c", name: "CronDelete", kind: "other", input: { id: "x" } },
        { seq: 2, turn: t },
      ),
      mk(
        "tool.finished",
        { toolId: "c", status: "error", output: "No job x" },
        { seq: 3, turn: t },
      ),
      turnEnded,
    ]);
    const row = screen.getByTestId("tool:c");
    expect(row).toHaveTextContent(en.toolFailed);
    fireEvent.click(within(row).getByRole("button", { expanded: false }));
    expect(row).toHaveTextContent("No job x");
  });
});

describe("the divider of a turn the agent began", () => {
  it("says what fired it and when it was due", () => {
    const due = "2026-12-04T22:26:00Z";
    const { rerender } = render(
      <TurnCause trigger="wakeup" scheduledFor={due} />,
    );
    expect(document.body).toHaveTextContent(
      `${en.triggered.wakeup} · due ${formatWhen(Date.parse(due))}`,
    );
    rerender(<TurnCause trigger="cron" />);
    expect(document.body).toHaveTextContent(en.triggered.cron);
    rerender(<TurnCause />);
    expect(document.body).toHaveTextContent(en.selfStarted);
    // A trigger this build does not know.
    rerender(<TurnCause trigger={"later" as never} />);
    expect(document.body).toHaveTextContent(en.selfStarted);
  });

  it("stands above the turn in the timeline", () => {
    show([
      mk(
        "turn.started",
        {
          origin: "provider",
          trigger: "cron",
          scheduledFor: "2026-12-04T22:26:00Z",
        } as never,
        { seq: 1, turn: t },
      ),
    ]);
    expect(screen.getByText(/^Scheduled run · due/)).toBeInTheDocument();
  });
});

describe("the schedule bar", () => {
  const items: ScheduleItem[] = [
    {
      id: "a",
      schedule: "*/1 * * * *",
      humanSchedule: "Every minute",
      prompt: "say tick and then a very long prompt that goes on",
      recurring: true,
      nextAt: "2026-12-04T22:27:00Z",
    },
    { id: "b", schedule: "35 23 4 12 *", prompt: "say once", recurring: false },
    {
      id: "c",
      // The sandbox's local time (UTC), not the owner's.
      schedule: "11 1 * * *",
      prompt: "say late woke",
      recurring: false,
      nextAt: "2026-12-05T01:11:00Z",
    },
  ];

  it("shows a one-shot by its time, never its cron", () => {
    render(<ScheduleBar items={items} />);
    const row = within(
      screen.getByRole("group", { name: en.scheduleBar }),
    ).getAllByRole("listitem")[2];
    const time = formatWhen(Date.parse("2026-12-05T01:11:00Z"));
    expect(row).toHaveTextContent(`Once at ${time}say late woke`);
    expect(row).not.toHaveTextContent("11 1 * * *");
    expect(row).not.toHaveTextContent("next");
  });

  it("lists what is scheduled: when, whether again, next, the prompt", () => {
    render(<ScheduleBar items={items} />);
    const bar = screen.getByRole("group", { name: en.scheduleBar });
    const [first, second] = within(bar).getAllByRole("listitem");
    expect(first).toHaveTextContent("Every minute");
    expect(first).toHaveTextContent(en.scheduleRecurring);
    expect(first).toHaveTextContent(
      `next ${formatWhen(Date.parse("2026-12-04T22:27:00Z"))}`,
    );
    expect(second).toHaveTextContent("35 23 4 12 *");
    expect(second).toHaveTextContent(en.scheduleOnce);
    expect(second).not.toHaveTextContent("next");
    const prompt = within(first).getByRole("button");
    expect(prompt).toHaveAttribute("title", items[0].prompt);
    fireEvent.click(prompt);
    expect(prompt).toHaveAttribute("aria-expanded", "true");
    expect(first).toHaveClass("open");
  });

  it("shows nothing when nothing is scheduled", () => {
    const { container, rerender } = render(<ScheduleBar items={[]} />);
    expect(container).toBeEmptyDOMElement();
    rerender(<ScheduleBar />);
    expect(container).toBeEmptyDOMElement();
  });
});
