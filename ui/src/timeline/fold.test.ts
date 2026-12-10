import type {
  FileChange,
  TaskEnded,
  TaskStarted,
  TaskUpdated,
  ToolKind,
  TypedEvent,
} from "../contract/events.gen";
import { fixtureEvents, mk } from "../test/flowEvents";
import {
  chipTasks,
  type FilesItem,
  foldEvents,
  type FoldItem,
  hostGone,
  isWorkflow,
  JOB_ENDED,
  JOB_STARTED,
  latestPlan,
  type PermissionItem,
  type PlanItem,
  previewFiles,
  type QuestionItem,
  TASK_NOTIFICATION,
  TASK_PROGRESS,
  TASK_STARTED,
  TASK_UPDATED,
  type TaskRow,
  THINKING_TOKENS as THINKING,
  type ToolRow,
  withPreviews,
  WORKFLOW_TASK,
} from "./fold";
import { emptyStream, reduceStream, type StreamState } from "./state";

// mk's default envelope time: a task's start.
const TS = "2026-11-26T12:00:00Z";

function stateOf(events: TypedEvent[]): StreamState {
  return events.reduce<StreamState>(
    (s, event) => reduceStream(s, { type: "event", event }),
    emptyStream,
  );
}

// Fold raw events (no seq dedupe), as a log with gaps would come in.
function foldRaw(events: TypedEvent[]) {
  return foldEvents({ ...emptyStream, events });
}

// foldGrown folds the log event by event, a snapshot after each, as a
// stream delivers it, and checks a fold of copies from scratch gives the
// same.
function foldGrown(events: TypedEvent[]) {
  let s = emptyStream;
  let grown = foldEvents(s);
  for (const event of events) {
    s = reduceStream(s, { type: "event", event });
    grown = foldEvents(s);
  }
  const fresh = foldEvents(stateOf(events.map((e) => structuredClone(e))));
  expect(grown.items).toEqual(fresh.items);
  expect(grown.openTool).toEqual(fresh.openTool);
  expect(grown.lateWork).toBe(fresh.lateWork);
  return grown;
}

describe("foldEvents on the demo turn", () => {
  const demo = fixtureEvents("demo.jsonl");
  const folded = foldEvents(stateOf(demo));

  it("lays out message, fold, todo, permission, answer, files", () => {
    expect(folded.items.map((i) => i.type)).toEqual([
      "user",
      "fold",
      "todo",
      "permission",
      "text",
      "files",
    ]);
    expect(folded.items.map((i) => i.key)).toEqual([
      "msg:0193a8f2-9100-7000-8000-000000000001:3",
      "turn:t-1",
      "todo:t-1",
      "perm:perm-d1",
      "text:msg_d9:0",
      "files:26",
    ]);
    expect(folded.status).toBe("done");
    expect(folded.turnOpen).toBe(false);
    expect(folded.openTool).toBeUndefined();
    expect(folded.provider).toBe("claude");
  });

  it("puts every tool into the turn's fold, the held call's too", () => {
    const fold = folded.items[1] as FoldItem;
    expect(fold.running).toBe(false);
    expect(fold.durationMs).toBe(221000);
    expect(fold.outcome).toBe("completed");
    expect(fold.startedAt).toBe("2026-11-26T12:49:01.01Z");
    expect(fold.rows.map((r) => r.key)).toEqual([
      "tool:toolu_d1",
      "tool:toolu_d2",
      "tool:toolu_d3",
      "tool:toolu_d4",
      "tool:toolu_d5",
      "tool:toolu_d6",
    ]);
    const search = fold.rows[1] as ToolRow;
    expect(search).toMatchObject({
      kind: "search",
      pattern: "--ui-sidebar-pref",
      path: "scener/ui/src",
      finished: { status: "ok", result: { matches: 9 } },
    });
    // Held, then admitted: no longer marked.
    expect((fold.rows[5] as ToolRow).held).toBeUndefined();
  });

  it("resolves the permission request", () => {
    const perm = folded.items[3] as PermissionItem;
    expect(perm.request.command).toBe("make check");
    expect(perm.decision).toBe("allow_once");
    expect(perm.remembered).toBeUndefined();
  });

  it("marks a request the host allowed from the session's earlier choice", () => {
    const f = foldRaw([
      mk(
        "permission.requested",
        {
          requestId: "r",
          tool: "Bash",
          kind: "command",
          command: "echo hi",
          mode: "auto",
          canAlwaysAllow: false,
        },
        { seq: 1 },
      ),
      mk(
        "permission.resolved",
        { requestId: "r", decision: "allow_always", remembered: true },
        { seq: 2 },
      ),
    ]);
    expect(f.items[0]).toMatchObject({
      decision: "allow_always",
      remembered: true,
    });
  });

  it("shows the turn as running, with its open tool, part way in", () => {
    const part = foldEvents(stateOf(demo.slice(0, 21)));
    expect(part.turnOpen).toBe(true);
    expect(part.status).toBe("working");
    expect(part.openTool?.toolId).toBe("toolu_d6");
    expect((part.items[1] as FoldItem).running).toBe(true);
    const asking = foldEvents(stateOf(demo.slice(0, 18)));
    expect(asking.status).toBe("approval");
    expect((asking.items[3] as PermissionItem).decision).toBeUndefined();
    expect(asking.openTool).toBeUndefined();
  });

  it("keeps keys stable as events arrive", () => {
    const a = foldEvents(stateOf(demo.slice(0, 15)));
    const b = foldEvents(stateOf(demo));
    expect(a.items.map((i) => i.key)).toEqual(
      b.items.slice(0, a.items.length).map((i) => i.key),
    );
  });
});

describe("foldEvents on the kind fixtures", () => {
  // Not a stream: seqs restart, turns have no turn.started. It must still
  // fold without throwing.
  const folded = foldRaw(fixtureEvents("events.jsonl"));

  it("folds every kind without throwing", () => {
    const types = new Set(folded.items.map((i) => i.type));
    for (const t of [
      "user",
      "fold",
      "text",
      "todo",
      "permission",
      "question",
      "plan",
      "files",
      "resumed",
      "notice",
    ]) {
      expect(types, t).toContain(t);
    }
  });

  it("resolves the fixture's question and plan", () => {
    const q = folded.items.find((i) => i.type === "question") as QuestionItem;
    expect(q.open).toBe(false);
    expect(q.resolved?.answers?.[0].optionIds).toEqual(["o0"]);
    const p = folded.items.find((i) => i.type === "plan") as PlanItem;
    expect(p.resolved?.decision).toBe("approved");
    expect(folded.pendingQuestion).toBeUndefined();
  });

  it("nests subagent tools and ends a held call's hold at its start", () => {
    // The turn's text splits its activity: the steps before it, then the
    // subagent and the held call after it.
    const first = folded.items.find((i) => i.key === "turn:t-0001") as FoldItem;
    const fold = folded.items.find(
      (i) => i.key === "turn:t-0001:2",
    ) as FoldItem;
    expect(first.latest).toBe(false);
    expect(fold.latest).toBe(true);
    expect(fold.durationMs).toBe(400000);
    expect(first.durationMs).toBeUndefined();
    const nested = fold.rows.find((r) => r.key === "tool:toolu_06") as ToolRow;
    expect(nested.nested).toBe(true);
    const held = fold.rows.find((r) => r.key === "tool:toolu_07") as ToolRow;
    expect(held.command).toBe("go test ./...");
    expect(held.held).toBeUndefined();
    const bash = first.rows.find((r) => r.key === "tool:toolu_03") as ToolRow;
    expect(bash.finished?.status).toBe("error");
  });

  it("shows the notice with its params", () => {
    const n = folded.items.find((i) => i.type === "notice");
    expect(n).toMatchObject({
      code: "context_compacted",
      level: "info",
      params: { trigger: "auto" },
    });
  });
});

describe("foldEvents fileTouches", () => {
  it("counts the finished calls that may change files", () => {
    const call = (seq: number, id: string, kind: string) => [
      mk(
        "tool.started",
        { toolId: id, name: kind, kind: kind as "edit" },
        { seq, turn: "t" },
      ),
      mk(
        "tool.finished",
        { toolId: id, status: "ok" },
        { seq: seq + 1, turn: "t" },
      ),
    ];
    const f = foldEvents(
      stateOf([
        mk("turn.started", { messageId: "m" }, { seq: 1, turn: "t" }),
        ...call(2, "e", "edit"),
        ...call(4, "w", "write"),
        ...call(6, "b", "bash"),
        ...call(8, "r", "read"),
        ...call(10, "s", "search"),
        // Started, not finished: nothing changed yet.
        mk(
          "tool.started",
          { toolId: "open", name: "Edit", kind: "edit" },
          { seq: 12, turn: "t" },
        ),
        // A detached command finishes twice: one call.
        mk(
          "tool.finished",
          { toolId: "b", status: "ok", detached: true },
          { seq: 13, turn: "t" },
        ),
      ]),
    );
    expect(f.fileTouches).toBe(3);
    expect(foldEvents(emptyStream).fileTouches).toBe(0);
  });
});

describe("foldEvents compactions", () => {
  const compacted = (
    seq: number,
    params?: Record<string, string>,
    parentTool?: string,
  ) =>
    mk(
      "notice",
      { code: "context_compacted", level: "info", params },
      { seq, parentTool },
    );

  it("lists the main conversation's, their notices staying", () => {
    const f = foldGrown([
      compacted(1, {
        trigger: "auto",
        preTokens: "180000",
        postTokens: "32000",
      }),
      compacted(2, { preTokens: "170000" }, "toolu_1"),
      mk("notice", { code: "api_retry", level: "warning" }, { seq: 3 }),
      compacted(4, { trigger: "manual", preTokens: "many", postTokens: "0" }),
      compacted(5),
    ]);
    expect(f.compactions).toStrictEqual([
      {
        seq: 1,
        ts: TS,
        trigger: "auto",
        preTokens: 180_000,
        postTokens: 32_000,
      },
      { seq: 4, ts: TS, trigger: "manual" },
      { seq: 5, ts: TS },
    ]);
    expect(f.items.map((i) => i.key)).toEqual(
      [1, 2, 3, 4, 5].map((seq) => `notice:${seq}`),
    );
  });

  it("is empty without one", () => {
    expect(foldEvents(emptyStream).compactions).toEqual([]);
  });

  it("leaves an earlier fold's list as it was", () => {
    const one = stateOf([compacted(1)]);
    const before = foldEvents(one);
    const after = foldEvents(
      reduceStream(one, { type: "event", event: compacted(2) }),
    );
    expect(before.compactions.map((c) => c.seq)).toEqual([1]);
    expect(after.compactions.map((c) => c.seq)).toEqual([1, 2]);
  });

  describe("the one the context still comes from", () => {
    // The adapter reports the post figure rounded.
    const params = { preTokens: "180000", postTokens: "31999.6" };
    const report = (seq: number, tokens: number, parentTool?: string) =>
      mk("context.updated", { tokens, limit: 200_000 }, { seq, parentTool });
    const ended = (seq: number, tokens?: number) =>
      mk(
        "turn.ended",
        {
          outcome: "completed",
          durationMs: 1,
          ...(tokens !== undefined && { context: { tokens, limit: 200_000 } }),
        },
        { seq, turn: "t-1" },
      );
    const seqOf = (events: TypedEvent[]) => foldGrown(events).compactedNow?.seq;

    it("is set by the notice and kept by its own report", () => {
      const log = [report(1, 180_000), compacted(2, params)];
      expect(seqOf(log)).toBe(2);
      expect(seqOf([...log, report(3, 32_000)])).toBe(2);
      expect(
        seqOf([
          ...log,
          report(3, 32_000),
          report(4, 5000, "toolu_1"),
          ended(5, 32_000),
        ]),
      ).toBe(2);
      expect(seqOf([...log, ended(3)])).toBe(2);
    });

    it("is cleared by a different report, for good", () => {
      const log = [compacted(1, params), report(2, 32_000)];
      expect(seqOf([...log, report(3, 40_000)])).toBeUndefined();
      expect(seqOf([...log, ended(3, 40_000)])).toBeUndefined();
      expect(
        seqOf([...log, report(3, 40_000), report(4, 32_000)]),
      ).toBeUndefined();
    });

    it("without a post figure is cleared by the first report", () => {
      const log = [compacted(1, { preTokens: "180000" })];
      expect(seqOf(log)).toBe(1);
      expect(seqOf([...log, report(2, 32_000)])).toBeUndefined();
    });

    it("is never a subagent's", () => {
      expect(seqOf([compacted(1, params, "toolu_1")])).toBeUndefined();
    });
  });
});

describe("foldEvents edge cases", () => {
  it("shows no row for the provider_session marker, but other notices", () => {
    const f = foldEvents(
      stateOf([
        mk("notice", { code: "provider_session", level: "info" }, { seq: 1 }),
        mk(
          "notice",
          { code: "message_may_not_have_run", level: "error" },
          { seq: 2 },
        ),
      ]),
    );
    expect(f.items.map((i) => i.type === "notice" && i.code)).toEqual([
      "message_may_not_have_run",
    ]);
  });

  describe("rate limit warnings", () => {
    const warn = (
      utilization?: string,
      extra: Record<string, string> = {},
      code = "rate_limit_warning",
    ) => ({
      code,
      level: "warning" as const,
      params: {
        rateLimitType: "seven_day",
        resetsAt: "1796986800",
        ...(utilization === undefined ? {} : { utilization }),
        ...extra,
      },
    });
    // The seqs of the notices shown; the first notice has seq 1.
    const shown = (notices: ReturnType<typeof warn>[]) =>
      foldGrown(
        notices.map((n, i) => mk("notice", n, { seq: i + 1 })),
      ).items.map((i) => Number(i.key.replace("notice:", "")));
    const used = (...values: string[]) => shown(values.map((u) => warn(u)));

    it("shows the first, then one at 90% and one at 95%", () => {
      expect(used("0.76", "0.77", "0.89")).toEqual([1]);
      expect(
        used("0.76", "0.77", "0.89", "0.90", "0.93", "0.95", "0.99"),
      ).toEqual([1, 4, 6]);
    });

    it("shows no lower step after a higher one", () => {
      expect(used("0.96", "0.97", "0.91", "0.5")).toEqual([1]);
    });

    it("shows another limit or reset time again", () => {
      expect(
        shown([
          warn("0.76"),
          warn("0.77", { rateLimitType: "five_hour" }),
          warn("0.77", { resetsAt: "1797591600" }),
          warn("0.78"),
        ]),
      ).toEqual([1, 2, 3]);
    });

    it("shows one without a readable utilization once", () => {
      expect(shown([warn(), warn(), warn("x"), warn("Infinity")])).toEqual([1]);
    });

    it("shows none below 70%, and the next one above still", () => {
      expect(used("0.26", "0.69", "0.76", "0.80")).toEqual([3]);
    });

    it("compares the rounded percent", () => {
      expect(used("0.886", "0.896", "0.906")).toEqual([1, 2]);
      expect(used("0.694", "0.695")).toEqual([2]);
    });

    it("shows every one without a reset time, from 70%", () => {
      const open = (u?: string) => {
        const { resetsAt: _, ...params } = warn(u).params;
        return { ...warn(u), params };
      };
      const bare = { code: "rate_limit_warning", level: "warning" as const };
      const f = foldGrown(
        [open("0.76"), open("0.76"), open("0.5"), open(), bare, bare].map(
          (n, i) => mk("notice", n, { seq: i + 1 }),
        ),
      );
      expect(f.items.map((i) => i.key)).toEqual(
        [1, 2, 4, 5, 6].map((seq) => `notice:${seq}`),
      );
    });

    it("takes the surpassed threshold without a readable utilization", () => {
      const at = (surpassedThreshold: string, u?: string) =>
        warn(u, { surpassedThreshold });
      expect(shown([at("0.75"), at("0.9"), at("0.95", "x")])).toEqual([
        1, 2, 3,
      ]);
      expect(shown([at("0.5"), at("0.95", "0.76"), at("0.9")])).toEqual([2, 3]);
    });

    it("drops no rate_limited", () => {
      const limited = warn("0.76", {}, "rate_limited");
      expect(shown([warn("0.76"), limited, limited])).toEqual([1, 2, 3]);
    });
  });

  it("appends open blocks after the log, without finished ones", () => {
    const s: StreamState = {
      ...stateOf([
        mk("assistant.text", { blockId: "b1", text: "a" }, { seq: 1 }),
      ]),
      live: [
        { blockId: "b1", text: "stale" },
        { blockId: "b2", text: "typing" },
      ],
    };
    const f = foldEvents(s);
    expect(f.items).toEqual([
      { type: "text", key: "text:b1", text: "a", live: false },
      { type: "text", key: "text:b2", text: "typing", live: true },
    ]);
  });

  it("merges repeated blocks, tools, requests and todos", () => {
    const f = foldRaw([
      mk("assistant.text", { blockId: "b", text: "one" }, { seq: 1 }),
      mk("assistant.text", { blockId: "b", text: "two" }, { seq: 2 }),
      mk(
        "tool.started",
        { toolId: "t", name: "Read", kind: "read" },
        { seq: 3, turn: "x" },
      ),
      mk(
        "tool.started",
        { toolId: "t", name: "Read", kind: "read" },
        { seq: 4, turn: "x" },
      ),
      mk("tool.finished", { toolId: "nope", status: "ok" }, { seq: 5 }),
      mk(
        "permission.requested",
        {
          requestId: "r",
          tool: "Bash",
          kind: "command",
          mode: "auto",
          canAlwaysAllow: false,
        },
        { seq: 6 },
      ),
      mk(
        "permission.requested",
        {
          requestId: "r",
          tool: "Bash",
          kind: "command",
          mode: "auto",
          canAlwaysAllow: false,
        },
        { seq: 7 },
      ),
      mk(
        "permission.resolved",
        { requestId: "other", decision: "deny" },
        { seq: 8 },
      ),
      mk(
        "todo.updated",
        { items: [{ text: "a", status: "pending" }] },
        { seq: 9 },
      ),
      mk(
        "todo.updated",
        { items: [{ text: "b", status: "completed" }] },
        { seq: 10 },
      ),
    ]);
    expect(f.items.map((i) => i.key)).toEqual([
      "text:b",
      "turn:x",
      "perm:r",
      "todo:9",
    ]);
    expect(f.items[0]).toMatchObject({ text: "two" });
    expect((f.items[1] as FoldItem).rows).toHaveLength(1);
    expect(f.items[3]).toMatchObject({ items: [{ text: "b" }] });
  });

  it("marks a held call on its row, a hold logged first once the row comes", () => {
    const f = foldRaw([
      mk("turn.started", { messageId: "m" }, { seq: 1, turn: "t" }),
      mk("gate.queued", { toolId: "a", position: 2 }, { seq: 2, turn: "t" }),
      mk(
        "tool.started",
        { toolId: "a", name: "Bash", kind: "bash" },
        { seq: 3, turn: "t" },
      ),
      mk(
        "tool.started",
        { toolId: "b", name: "Bash", kind: "bash" },
        { seq: 4, turn: "t" },
      ),
      mk("gate.queued", { toolId: "b", position: 1 }, { seq: 5, turn: "t" }),
      mk("gate.started", { toolId: "b", waitedMs: 9 }, { seq: 6, turn: "t" }),
      mk("gate.queued", { toolId: "c", position: 1 }, { seq: 7, turn: "t" }),
      mk(
        "turn.ended",
        { outcome: "completed", durationMs: 1 },
        { seq: 8, turn: "t" },
      ),
      mk(
        "tool.started",
        { toolId: "c", name: "Bash", kind: "bash" },
        { seq: 9 },
      ),
    ]);
    const rows = f.items.flatMap((i) => (i.type === "fold" ? i.rows : []));
    const held = Object.fromEntries(
      rows.map((r) => [r.key, r.type === "tool" ? r.held : undefined]),
    );
    // c's hold was dropped with its turn.
    expect(held).toEqual({
      "tool:a": 2,
      "tool:b": undefined,
      "tool:c": undefined,
    });
  });
});

describe("foldEvents: a changed-files list's totals", () => {
  const file = (path: string): FileChange => ({
    path,
    change: "modified",
    added: 2,
    removed: 1,
  });

  it("carries the turn's totals of a cut list through", () => {
    const f = foldRaw([
      mk(
        "files.changed",
        {
          repo: "dev/riptide",
          files: [file("a.go"), file("b.go")],
          totalFiles: 5_000,
          added: 90_000,
          removed: 1_234,
        },
        { seq: 1 },
      ),
    ]);
    expect(f.items[0]).toMatchObject({
      type: "files",
      key: "files:1",
      repo: "dev/riptide",
      totalFiles: 5_000,
      added: 90_000,
      removed: 1_234,
    });
    expect((f.items[0] as FilesItem).files).toHaveLength(2);
  });

  it("leaves them undefined when the list is the whole turn", () => {
    const f = foldRaw([
      mk(
        "files.changed",
        { repo: "dev/scener", files: [file("a.go")] },
        { seq: 1 },
      ),
    ]);
    const item = f.items[0] as FilesItem;
    expect(item.files).toHaveLength(1);
    expect(item.totalFiles).toBeUndefined();
    expect(item.added).toBeUndefined();
    expect(item.removed).toBeUndefined();
  });
});

describe("foldEvents: questions, plans, the queue", () => {
  const question = {
    requestId: "q1",
    questions: [
      {
        id: "a",
        text: "Which key?",
        multiSelect: false,
        options: [{ id: "o1", label: "SHA" }],
      },
    ],
  };
  const plan = { requestId: "p1", plan: "1. Do it" };
  const turn = (id: string, seq: number) =>
    mk("turn.started", { messageId: `m-${id}` }, { seq, turn: id });
  const end = (id: string, seq: number) =>
    mk(
      "turn.ended",
      { outcome: "interrupted", durationMs: 5 },
      { seq, turn: id },
    );

  it("keeps an unanswered question of the running turn pending", () => {
    const f = foldRaw([
      turn("t1", 1),
      mk("question.asked", question, { seq: 2, turn: "t1" }),
      mk("question.asked", question, { seq: 3, turn: "t1" }),
      mk("plan.proposed", plan, { seq: 4, turn: "t1" }),
    ]);
    const q = f.items.filter((i) => i.type === "question");
    expect(q).toHaveLength(1);
    expect(q[0]).toMatchObject({ key: "question:q1", open: true });
    expect(f.pendingQuestion?.request.requestId).toBe("q1");
    expect(f.items.find((i) => i.type === "plan")).toMatchObject({
      key: "plan:p1",
      open: true,
    });
  });

  it("closes requests that were resolved or whose turn ended", () => {
    const answered = foldRaw([
      turn("t1", 1),
      mk("question.asked", question, { seq: 2, turn: "t1" }),
      mk(
        "question.resolved",
        { requestId: "q1", outcome: "answered", text: "tree hash" },
        { seq: 3, turn: "t1" },
      ),
      mk("plan.proposed", plan, { seq: 4, turn: "t1" }),
      mk(
        "plan.resolved",
        { requestId: "p1", decision: "rejected", feedback: "smaller" },
        { seq: 5, turn: "t1" },
      ),
      mk("question.resolved", { requestId: "gone", outcome: "expired" }),
      mk("plan.resolved", { requestId: "gone", decision: "expired" }),
    ]);
    expect(answered.pendingQuestion).toBeUndefined();
    expect(answered.items.find((i) => i.type === "question")).toMatchObject({
      open: false,
      resolved: { text: "tree hash" },
    });
    expect(answered.items.find((i) => i.type === "plan")).toMatchObject({
      open: false,
      resolved: { decision: "rejected" },
    });

    const cut = foldRaw([
      turn("t1", 1),
      mk("question.asked", question, { seq: 2, turn: "t1" }),
      mk("plan.proposed", plan, { seq: 3, turn: "t1" }),
      end("t1", 4),
    ]);
    expect(cut.pendingQuestion).toBeUndefined();
    const cutItems = cut.items.filter(
      (i) => i.type === "question" || i.type === "plan",
    );
    expect(cutItems.map((i) => [i.type, i.open, i.resolved])).toEqual([
      ["question", false, undefined],
      ["plan", false, undefined],
    ]);
  });

  it("keeps the queue in order, front first, each id once", () => {
    const q = (id: string, seq: number, front?: boolean) =>
      mk(
        "message.queued",
        { messageId: id, text: `text ${id}`, origin: "user", front },
        { seq },
      );
    const f = foldRaw([
      q("a", 1),
      q("b", 2),
      q("c", 3),
      // Sent now: logged again with front, it moves to the head.
      q("c", 4, true),
      mk("message.dequeued", { messageId: "a", reason: "removed" }, { seq: 5 }),
    ]);
    expect(f.queue.map((m) => m.messageId)).toEqual(["c", "b"]);
    expect(f.queue[0]).toEqual({
      messageId: "c",
      text: "text c",
      origin: "user",
    });

    const delivered = foldRaw([
      q("a", 1),
      mk(
        "message.user",
        { messageId: "a", text: "text a", origin: "user" },
        { seq: 2 },
      ),
    ]);
    expect(delivered.queue).toEqual([]);
  });

  it("carries a message's images on the queued and the user item", () => {
    const att = [
      { id: "a1", name: "one.png", mediaType: "image/png", size: 10 },
      { id: "a2", name: "two.jpg", mediaType: "image/jpeg", size: 20 },
    ];
    const queued = foldRaw([
      mk(
        "message.queued",
        { messageId: "m", text: "look", origin: "user", attachments: att },
        { seq: 1 },
      ),
    ]);
    expect(queued.queue).toEqual([
      { messageId: "m", text: "look", origin: "user", attachments: att },
    ]);

    const delivered = foldRaw([
      mk(
        "message.queued",
        { messageId: "m", text: "look", origin: "user", attachments: att },
        { seq: 1 },
      ),
      mk(
        "message.user",
        { messageId: "m", text: "look", origin: "user", attachments: att },
        { seq: 2 },
      ),
    ]);
    expect(delivered.queue).toEqual([]);
    const user = delivered.items.find((i) => i.type === "user");
    expect(user).toMatchObject({ type: "user", text: "look" });
    expect(user && user.type === "user" && user.attachments).toEqual(att);
  });

  it("leaves the field out for a message without images", () => {
    const f = foldRaw([
      mk(
        "message.queued",
        { messageId: "q", text: "later", origin: "user", attachments: [] },
        { seq: 1 },
      ),
      mk(
        "message.user",
        { messageId: "m", text: "hi", origin: "user" },
        { seq: 2 },
      ),
    ]);
    expect(f.queue[0]).not.toHaveProperty("attachments");
    const user = f.items.find((i) => i.type === "user");
    expect(user).not.toHaveProperty("attachments");
  });
});

describe("foldEvents on a message read inside a turn", () => {
  const t = "t";
  const step = (id: string, seq: number) =>
    mk(
      "tool.started",
      { toolId: id, name: "Read", kind: "read", path: `${id}.go` },
      { seq, turn: t },
    );
  const message = { messageId: "m2", text: "Use sqlite", origin: "user" };
  const queued = (seq: number, steer: boolean) =>
    mk(
      "message.queued",
      { ...message, origin: "user", ...(steer ? { steer } : {}) },
      { seq, turn: t },
    );
  const before = [
    mk(
      "message.user",
      { messageId: "m1", text: "Go", origin: "user" },
      { seq: 1 },
    ),
    mk("turn.started", { messageId: "m1" }, { seq: 2, turn: t }),
    step("a", 3),
    queued(4, true),
  ];
  const read = [
    ...before,
    mk(
      "message.dequeued",
      { messageId: "m2", reason: "sent" },
      { seq: 5, turn: t },
    ),
    mk("message.user", { ...message, origin: "user" }, { seq: 6, turn: t }),
  ];
  const end = (seq: number) =>
    mk(
      "turn.ended",
      { outcome: "completed", durationMs: 5000 },
      { seq, turn: t },
    );
  // The groups that say how long the turn took.
  const clocks = (f: ReturnType<typeof foldRaw>) =>
    f.items
      .filter((i) => i.type === "fold" && i.latest && i.durationMs === 5000)
      .map((i) => i.key);

  it("keeps steer on the queued message until it is taken back", () => {
    expect(foldGrown(before).queue).toEqual([{ ...message, steer: true }]);
    expect(foldGrown([...before, queued(5, false)]).queue).toEqual([message]);
    expect(foldGrown(read).queue).toEqual([]);
  });

  it("splits the turn's activity at the bubble, one clock at its end", () => {
    const f = foldGrown([...read, step("b", 7), end(8)]);
    expect(f.items.map((i) => i.key)).toEqual([
      "msg:m1:1",
      "turn:t",
      "msg:m2:6",
      "turn:t:2",
    ]);
    const folds = f.items.filter((i): i is FoldItem => i.type === "fold");
    expect(folds.map((g) => g.rows.map((r) => r.key))).toEqual([
      ["tool:a"],
      ["tool:b"],
    ]);
    expect(clocks(f)).toEqual(["turn:t:2"]);
  });

  it("ends the turn below the bubble with no step after it", () => {
    const f = foldGrown([
      ...read,
      mk("assistant.text", { blockId: "x", text: "Done" }, { seq: 7, turn: t }),
      end(8),
    ]);
    expect(f.items.map((i) => i.key)).toEqual([
      "msg:m1:1",
      "turn:t",
      "msg:m2:6",
      "text:x",
      "turn:t:2",
    ]);
    expect(clocks(f)).toEqual(["turn:t:2"]);
  });

  it("adds no group when the message's own turn starts after it", () => {
    const f = foldGrown([
      ...before,
      mk("message.user", { ...message, origin: "user" }, { seq: 5 }),
      mk("turn.started", { messageId: "m2" }, { seq: 6, turn: "t2" }),
      end(7),
    ]);
    expect(f.items.map((i) => i.key)).toEqual([
      "msg:m1:1",
      "turn:t",
      "msg:m2:5",
    ]);
  });
});

describe("foldEvents on started sessions", () => {
  const started = (seq: number) =>
    mk(
      "child.started",
      {
        session: "c1",
        title: "Update loom",
        repos: ["dev/loom"],
        mode: "accept_edits",
      },
      { seq, turn: "t1" },
    );
  const reported = (seq: number, session: string, summary?: string) =>
    mk(
      "child.reported",
      {
        session,
        outcome: "done",
        title: `Title ${session}`,
        ...(summary === undefined ? {} : { summary }),
      },
      { seq },
    );
  const delivery = (seq: number, id = "r") =>
    mk(
      "message.user",
      {
        messageId: id,
        text: "Reported back: done.",
        origin: "child_report",
        fromSession: "c1",
      },
      { seq },
    );

  it("makes a card for a started session and for its report", () => {
    const f = foldGrown([started(1), reported(2, "c1", "All green.")]);
    expect(f.items).toEqual([
      {
        type: "child-started",
        key: "child-started:1",
        session: "c1",
        title: "Update loom",
        repos: ["dev/loom"],
        mode: "accept_edits",
      },
      {
        type: "child-reported",
        key: "child-reported:2",
        session: "c1",
        title: "Title c1",
        outcome: "done",
        summary: "All green.",
      },
    ]);
  });

  it("leaves a report's optional fields out", () => {
    const f = foldRaw([
      mk("child.reported", { session: "c1", outcome: "failed" }, { seq: 1 }),
    ]);
    expect(f.items[0]).toEqual({
      type: "child-reported",
      key: "child-reported:1",
      session: "c1",
      outcome: "failed",
    });
  });

  it("marks another session's reply", () => {
    const f = foldRaw([
      mk(
        "child.reported",
        { session: "o1", outcome: "done", peer: true },
        { seq: 1 },
      ),
    ]);
    expect(f.items[0]).toEqual({
      type: "child-reported",
      key: "child-reported:1",
      session: "o1",
      outcome: "done",
      peer: true,
    });
  });

  it("keeps another session's message as a bubble", () => {
    const f = foldRaw([
      mk(
        "message.user",
        {
          messageId: "m",
          text: "Is it merged?",
          origin: "peer_session",
          fromSession: "o1",
        },
        { seq: 1 },
      ),
    ]);
    expect(f.items[0]).toMatchObject({
      type: "user",
      origin: "peer_session",
      fromSession: "o1",
    });
  });

  it("makes no row of the started session's own report", () => {
    const f = foldRaw([
      mk(
        "session.reported",
        { parentSession: "p1", outcome: "done" },
        { seq: 1 },
      ),
    ]);
    expect(f.items).toEqual([]);
  });

  it("keeps the sending session of a parent's message", () => {
    const f = foldRaw([
      mk(
        "message.user",
        {
          messageId: "m",
          text: "Also bump it",
          origin: "parent_session",
          fromSession: "p1",
        },
        { seq: 1 },
      ),
    ]);
    expect(f.items[0]).toMatchObject({
      type: "user",
      origin: "parent_session",
      fromSession: "p1",
    });
  });

  it("folds a report delivery into its cards", () => {
    const q = mk(
      "message.queued",
      {
        messageId: "r",
        text: "Reported back: done.",
        origin: "child_report",
        fromSession: "c1",
      },
      { seq: 1 },
    );
    const f = foldGrown([
      q,
      reported(2, "c1"),
      reported(3, "c2"),
      delivery(4),
      mk("turn.started", { messageId: "r" }, { seq: 5, turn: "t2" }),
    ]);
    expect(f.items.map((i) => i.type)).toEqual([
      "child-reported",
      "child-reported",
    ]);
    expect(f.queue).toEqual([]);
    // The host's order: the delivery first, its cards behind it.
    const g = foldGrown([
      q,
      delivery(2),
      reported(3, "c1"),
      reported(4, "c2"),
      mk("turn.started", { messageId: "r" }, { seq: 5, turn: "t2" }),
    ]);
    expect(g.items.map((i) => i.type)).toEqual([
      "child-reported",
      "child-reported",
    ]);
    expect(g.queue).toEqual([]);
  });

  it("keeps the bubble of a delivery whose cards are missing", () => {
    const f = foldGrown([
      delivery(1),
      mk("turn.started", { messageId: "r" }, { seq: 2, turn: "t1" }),
      reported(3, "c1"),
    ]);
    expect(f.items.map((i) => i.type)).toEqual(["user", "child-reported"]);
  });

  it("keeps the bubble of a report without cards before it", () => {
    const f = foldGrown([delivery(1)]);
    expect(f.items).toEqual([
      expect.objectContaining({
        type: "user",
        origin: "child_report",
        fromSession: "c1",
      }),
    ]);
    // Another item between the cards and the delivery: the cards no longer
    // stand for it.
    const g = foldGrown([
      reported(1, "c1"),
      mk("notice", { code: "context_compacted", level: "info" }, { seq: 2 }),
      delivery(3),
    ]);
    expect(g.items.map((i) => i.type)).toEqual([
      "child-reported",
      "notice",
      "user",
    ]);
    // A second delivery after the first has no cards of its own.
    const h = foldGrown([reported(1, "c1"), delivery(2), delivery(3, "r2")]);
    expect(h.items.map((i) => i.type)).toEqual(["child-reported", "user"]);
  });

  it("carries a queued report", () => {
    const f = foldRaw([
      mk(
        "message.queued",
        {
          messageId: "r",
          text: "Reported back: done.",
          origin: "child_report",
          fromSession: "c1",
          report: {
            session: "c1",
            outcome: "done",
            title: "Update loom",
            summary: "All green.",
          },
        },
        { seq: 1 },
      ),
    ]);
    expect(f.queue).toEqual([
      {
        messageId: "r",
        text: "Reported back: done.",
        origin: "child_report",
        report: { session: "c1", title: "Update loom", outcome: "done" },
      },
    ]);
  });

  it("marks a queued reply", () => {
    const f = foldRaw([
      mk(
        "message.queued",
        {
          messageId: "r",
          text: "It is merged.",
          origin: "child_report",
          fromSession: "o1",
          report: { session: "o1", outcome: "done", peer: true },
        },
        { seq: 1 },
      ),
    ]);
    expect(f.queue[0]?.report).toEqual({
      session: "o1",
      outcome: "done",
      peer: true,
    });
  });
});

describe("latestPlan", () => {
  it("is the newest plan, open or decided", () => {
    expect(latestPlan(foldEvents(emptyStream).items)).toBeUndefined();
    const decided = [
      mk("turn.started", { messageId: "m" }, { seq: 1, turn: "t1" }),
      mk(
        "plan.proposed",
        { requestId: "p1", plan: "one" },
        { seq: 2, turn: "t1" },
      ),
      mk(
        "plan.resolved",
        { requestId: "p1", decision: "rejected" },
        { seq: 3, turn: "t1" },
      ),
    ];
    const one = latestPlan(foldEvents(stateOf(decided)).items);
    expect(one?.request.plan).toBe("one");
    expect(one?.open).toBe(false);
    const two = latestPlan(
      foldEvents(
        stateOf([
          ...decided,
          mk(
            "plan.proposed",
            { requestId: "p2", plan: "two" },
            { seq: 4, turn: "t1" },
          ),
        ]),
      ).items,
    );
    expect(two?.request.plan).toBe("two");
    expect(two?.open).toBe(true);
  });
});

describe("provider messages the timeline does not show", () => {
  const t = "t-1";
  const pt = (name: string, raw: unknown, seq: number, rawTruncated = false) =>
    mk(
      "provider.passthrough",
      { provider: "claude", name, raw, ...(rawTruncated && { rawTruncated }) },
      { seq, turn: t },
    );
  const started = mk("turn.started", { messageId: "m" }, { seq: 1, turn: t });
  const rows = (f: ReturnType<typeof foldRaw>) =>
    f.items.flatMap((i) => (i.type === "fold" ? i.rows : []));

  it("hides CLI bookkeeping and the interrupt marker, keeps everything else", () => {
    const f = foldRaw([
      started,
      pt("command_lifecycle", { type: "command_lifecycle", state: "done" }, 2),
      pt("rate_limit_event", { type: "rate_limit_event" }, 3),
      pt(
        "user",
        {
          type: "user",
          message: {
            role: "user",
            content: [{ type: "text", text: "[Request interrupted by user]" }],
          },
        },
        4,
      ),
      pt(
        "user",
        {
          type: "user",
          message: {
            role: "user",
            content: "[Request interrupted by user for tool use]",
          },
        },
        5,
      ),
      // A user message with more than the marker, a truncated one, an
      // unknown kind: still rows.
      pt(
        "user",
        {
          type: "user",
          message: {
            role: "user",
            content: [
              { type: "text", text: "[Request interrupted by user]" },
              { type: "text", text: "and something else" },
            ],
          },
        },
        6,
      ),
      pt(
        "user",
        '{"type":"user","message":{"role":"user","content":"[Req',
        7,
        true,
      ),
      pt("system/workspace_indexed", { type: "system" }, 8),
    ]);
    expect(rows(f).map((r) => r.key)).toEqual(["raw:6", "raw:7", "raw:8"]);
  });

  it("makes no empty fold for a hidden message outside a turn", () => {
    const f = foldRaw([
      mk(
        "provider.passthrough",
        { provider: "claude", name: "command_lifecycle", raw: {} },
        { seq: 1 },
      ),
    ]);
    expect(f.items).toEqual([]);
  });

  it("shows the same names of another provider as rows", () => {
    const f = foldRaw([
      started,
      mk(
        "provider.passthrough",
        { provider: "opencode", name: "rate_limit_event", raw: {} },
        { seq: 2, turn: t },
      ),
    ]);
    expect(rows(f).map((r) => r.key)).toEqual(["raw:2"]);
  });

  it("turns thinking estimates into one indicator for the running turn", () => {
    const thinking = [
      started,
      pt(THINKING, { estimated_tokens: 120, estimated_tokens_delta: 120 }, 2),
      pt(THINKING, { estimated_tokens: 1834, estimated_tokens_delta: 1714 }, 3),
    ];
    const f = foldRaw(thinking);
    expect(rows(f)).toEqual([]);
    expect(f.thinking).toEqual({});
    // One marker object for every fold: memoized items keep their props.
    expect(foldRaw(thinking.slice(0, 2)).thinking).toBe(f.thinking);

    // Over once the agent does something else, or the turn ends.
    const tool = mk(
      "tool.started",
      { toolId: "tl", name: "Read", kind: "read", path: "a.go" },
      { seq: 4, turn: t },
    );
    expect(foldRaw([...thinking, tool]).thinking).toBeUndefined();
    const ended = mk(
      "turn.ended",
      { outcome: "completed", durationMs: 1 },
      { seq: 4, turn: t },
    );
    expect(foldRaw([...thinking, ended]).thinking).toBeUndefined();
    // A hidden message in between does not end it.
    expect(
      foldRaw([...thinking, pt("command_lifecycle", {}, 4)]).thinking,
    ).toEqual({});
    // Not while the answer streams already.
    expect(
      foldEvents({
        ...emptyStream,
        events: thinking,
        live: [{ blockId: "b", text: "Here" }],
      }).thinking,
    ).toBeUndefined();
  });

  describe("marked by the adapter", () => {
    const marked = (
      display: "hidden" | "thinking",
      seq: number,
      over: { turn?: string } = { turn: t },
    ) =>
      mk(
        "provider.passthrough",
        { provider: "opencode", name: "some.message", raw: {}, display },
        { seq, ...over },
      );

    it("hides by the field, whatever the provider and name", () => {
      expect(foldRaw([marked("hidden", 1, {})]).items).toEqual([]);
      const f = foldGrown([started, marked("hidden", 2)]);
      expect(rows(f)).toEqual([]);
      expect(f.thinking).toBeUndefined();
    });

    it("shows the thinking indicator by the field, until the next activity", () => {
      const f = foldGrown([started, marked("thinking", 2)]);
      expect(rows(f)).toEqual([]);
      expect(f.thinking).toEqual({});
      // A hidden message in between does not end it, a row does.
      expect(
        foldRaw([started, marked("thinking", 2), marked("hidden", 3)]).thinking,
      ).toEqual({});
      const g = foldRaw([
        started,
        marked("thinking", 2),
        pt("system/workspace_indexed", {}, 3),
      ]);
      expect(g.thinking).toBeUndefined();
      expect(rows(g).map((r) => r.key)).toEqual(["raw:3"]);
    });

    it("shows a row for a message marked so, whatever its name", () => {
      const names = ["command_lifecycle", THINKING, "rate_limit_event"];
      const f = foldRaw([
        started,
        ...names.map((name, i) =>
          mk(
            "provider.passthrough",
            { provider: "claude", name, raw: {}, display: "row" },
            { seq: i + 2, turn: t },
          ),
        ),
      ]);
      expect(f.thinking).toBeUndefined();
      expect(rows(f).map((r) => r.key)).toEqual(["raw:2", "raw:3", "raw:4"]);
    });

    // The sidecar's task messages carry the field too, and stay tasks.
    it("keeps a task message marked as a row on its task's row", () => {
      const f = foldRaw([
        started,
        mk(
          "provider.passthrough",
          {
            provider: "claude",
            name: TASK_STARTED,
            raw: { type: "system", task_id: "k", skip_transcript: true },
            display: "row",
          },
          { seq: 2, turn: t },
        ),
      ]);
      expect(rows(f)).toEqual([]);
    });

    it("goes by the field before the name; a value it does not know is a row", () => {
      const over = (name: string, display: string, seq: number) =>
        mk(
          "provider.passthrough",
          {
            provider: "claude",
            name,
            raw: {},
            display: display as "hidden",
          },
          { seq, turn: t },
        );
      const f = foldRaw([
        started,
        over(THINKING, "hidden", 2),
        over("command_lifecycle", "brand_new", 3),
      ]);
      expect(f.thinking).toBeUndefined();
      expect(rows(f).map((r) => r.key)).toEqual(["raw:3"]);
    });
  });

  it("shows the indicator for a truncated thinking message too, no raw row", () => {
    const f = foldRaw([started, pt(THINKING, '{"estimated', 2, true)]);
    expect(rows(f)).toEqual([]);
    expect(f.thinking).toEqual({});
  });

  describe("task bookends", () => {
    const agent = mk(
      "tool.started",
      { toolId: "ag", name: "Agent", kind: "subagent", description: "review" },
      { seq: 2, turn: t },
    );
    const bash = mk(
      "tool.started",
      { toolId: "bg", name: "Bash", kind: "bash", command: "make watch" },
      { seq: 2, turn: t },
    );
    const task = (name: string, raw: object, seq: number, parent?: string) =>
      mk(
        "provider.passthrough",
        { provider: "claude", name, raw: { type: "system", ...raw } },
        { seq, turn: t, ...(parent && { parentTool: parent }) },
      );
    const startedOf = (tool: string, seq: number, extra: object = {}) =>
      task(
        TASK_STARTED,
        {
          subtype: "task_started",
          task_id: `k-${tool}`,
          tool_use_id: tool,
          description: "review",
          ...extra,
        },
        seq,
        tool,
      );
    const endOf = (tool: string, seq: number, status = "completed") =>
      task(
        TASK_NOTIFICATION,
        {
          subtype: "task_notification",
          task_id: `k-${tool}`,
          tool_use_id: tool,
          status,
          summary: `Task ${status}`,
          output_file: "/tmp/x",
        },
        seq,
        tool,
      );

    it("puts them on the row of the call that started the task", () => {
      const f = foldRaw([started, agent, startedOf("ag", 3), endOf("ag", 4)]);
      expect(rows(f).map((r) => r.key)).toEqual(["tool:ag"]);
      expect((rows(f)[0] as ToolRow).task).toEqual({
        taskId: "k-ag",
        background: false,
        ambient: false,
        status: "completed",
        summary: "Task completed",
        startedAt: TS,
      });
    });

    it("ends a background task on its call's row in an earlier group", () => {
      const f = foldRaw([
        started,
        bash,
        startedOf("bg", 3, { is_backgrounded: true }),
        mk(
          "tool.finished",
          { toolId: "bg", status: "ok" },
          { seq: 4, turn: t },
        ),
        mk(
          "assistant.text",
          { blockId: "x:0", text: "Meanwhile" },
          {
            seq: 5,
            turn: t,
          },
        ),
        endOf("bg", 6, "failed"),
      ]);
      // No second row and no new group: the call's row ends wherever it is.
      expect(f.items.map((i) => i.key)).toEqual(["turn:t-1", "text:x:0"]);
      const first = f.items[0] as FoldItem;
      expect(first.rows).toHaveLength(1);
      expect((first.rows[0] as ToolRow).task).toMatchObject({
        background: true,
        status: "failed",
      });
    });

    it("gives a task without a tool row a quiet row, one per task", () => {
      const f = foldRaw([
        started,
        task(
          TASK_STARTED,
          { subtype: "task_started", task_id: "w", description: "watch" },
          2,
        ),
        task(
          TASK_NOTIFICATION,
          { subtype: "task_notification", task_id: "w", status: "stopped" },
          3,
        ),
      ]);
      expect(rows(f)).toEqual([
        {
          type: "task",
          key: "task:w:2",
          taskId: "w",
          description: "watch",
          background: false,
          ambient: false,
          status: "stopped",
          startedAt: TS,
          nested: false,
        },
      ]);
    });

    it("hides housekeeping tasks, keeps odd shapes as generic rows", () => {
      const f = foldRaw([
        started,
        task(
          TASK_STARTED,
          { subtype: "task_started", task_id: "h", skip_transcript: true },
          2,
        ),
        task(TASK_STARTED, { subtype: "task_started" }, 3),
        task(
          TASK_NOTIFICATION,
          { subtype: "task_notification", task_id: "w", status: "paused" },
          4,
        ),
        pt(TASK_STARTED, '{"type":"system","subtype":"task_started"', 5, true),
      ]);
      expect(rows(f).map((r) => r.key)).toEqual(["raw:3", "raw:4", "raw:5"]);
    });

    const text = (id: string, seq: number) =>
      mk("assistant.text", { blockId: id, text: id }, { seq, turn: t });

    it("updates a lone task's row in an earlier group, keeping its background", () => {
      const f = foldRaw([
        started,
        task(
          TASK_STARTED,
          {
            subtype: "task_started",
            task_id: "w",
            description: "watch the logs",
            is_backgrounded: true,
          },
          2,
        ),
        text("x:0", 3),
        task(
          TASK_NOTIFICATION,
          { subtype: "task_notification", task_id: "w", status: "completed" },
          4,
        ),
      ]);
      expect(f.items.map((i) => i.key)).toEqual(["turn:t-1", "text:x:0"]);
      expect(rows(f)).toEqual([
        {
          type: "task",
          key: "task:w:2",
          taskId: "w",
          description: "watch the logs",
          background: true,
          ambient: false,
          status: "completed",
          startedAt: TS,
          nested: false,
        },
      ]);
    });

    it("gives an end without any row one quiet row, background as started", () => {
      // The start was skipped by nothing but sat in another turn's row: an
      // end with no row at all still shows once.
      const f = foldRaw([
        started,
        task(
          TASK_NOTIFICATION,
          { subtype: "task_notification", task_id: "z", status: "failed" },
          2,
        ),
      ]);
      expect(rows(f).map((r) => [r.key, (r as TaskRow).status])).toEqual([
        ["task:z:2", "failed"],
      ]);
    });

    it("runs a resumed task again and ignores the old run's late end", () => {
      const run = (status: string | null, runId: string, seq: number) =>
        task(
          status === null ? TASK_STARTED : TASK_NOTIFICATION,
          {
            subtype: status === null ? "task_started" : "task_notification",
            task_id: "k-ag",
            run_id: runId,
            ...(status !== null && { status }),
          },
          seq,
        );
      const head = [
        started,
        agent,
        startedOf("ag", 3, { run_id: "r1", is_backgrounded: true }),
        mk(
          "tool.finished",
          { toolId: "ag", status: "ok" },
          { seq: 4, turn: t },
        ),
        run("completed", "r1", 5),
        // Resumed: same task, a new run, no call of its own.
        run(null, "r2", 6),
      ];
      const status = (evs: TypedEvent[]) =>
        (rows(foldRaw(evs))[0] as ToolRow).task?.status;
      expect(status(head.slice(0, 5))).toBe("completed");
      expect(status(head)).toBeUndefined();
      // A late end of the first run changes nothing.
      expect(status([...head, run("completed", "r1", 7)])).toBeUndefined();
      expect(status([...head, run("failed", "r2", 7)])).toBe("failed");
      expect(rows(foldRaw(head))).toHaveLength(1);
      // The resumed start says nothing of the background: it still is.
      expect((rows(foldRaw(head))[0] as ToolRow).task?.background).toBe(true);
    });

    it("runs a resumed task again on a patch of its new run without a status", () => {
      const f = foldGrown([
        started,
        agent,
        startedOf("ag", 3, { run_id: "r1", is_backgrounded: true }),
        mk(
          "tool.finished",
          { toolId: "ag", status: "ok" },
          { seq: 4, turn: t },
        ),
        task(
          TASK_UPDATED,
          {
            subtype: "task_updated",
            task_id: "k-ag",
            run_id: "r1",
            patch: { status: "failed", error: "boom" },
          },
          5,
        ),
        // The new run joins before its task_started (sdk.d.ts).
        task(
          TASK_UPDATED,
          {
            subtype: "task_updated",
            task_id: "k-ag",
            run_id: "r2",
            patch: { is_backgrounded: true },
          },
          6,
        ),
      ]);
      // A new run: the old run's start no longer counts.
      expect((rows(f)[0] as ToolRow).task).toEqual({
        taskId: "k-ag",
        background: true,
        ambient: false,
      });
    });

    it("applies task_updated patches to the task's row, never as a row", () => {
      const update = (patch: unknown, seq: number, id = "k-ag") =>
        task(
          TASK_UPDATED,
          { subtype: "task_updated", task_id: id, patch },
          seq,
        );
      const head = [
        started,
        agent,
        startedOf("ag", 3, { is_backgrounded: false }),
        // Moved to the background: the call returns, the task goes on.
        update({ is_backgrounded: true }, 4),
        mk(
          "tool.finished",
          { toolId: "ag", status: "ok" },
          { seq: 5, turn: t },
        ),
      ];
      const f = foldRaw(head);
      expect(rows(f).map((r) => r.key)).toEqual(["tool:ag"]);
      expect((rows(f)[0] as ToolRow).task).toEqual({
        taskId: "k-ag",
        background: true,
        ambient: false,
        startedAt: TS,
      });
      const taskOf = (evs: TypedEvent[]) =>
        (rows(foldRaw(evs))[0] as ToolRow).task;
      expect(taskOf([...head, update({ status: "killed" }, 6)])?.status).toBe(
        "stopped",
      );
      expect(
        taskOf([...head, update({ status: "failed", error: "boom" }, 6)]),
      ).toMatchObject({ status: "failed", summary: "boom" });
      expect(
        taskOf([
          ...head,
          update({ status: "completed" }, 6),
          update({ status: "running" }, 7),
        ])?.status,
      ).toBeUndefined();
      // A patch of a task the fold never saw, or one it cannot read, keeps
      // its generic row.
      const odd = foldRaw([
        ...head,
        update({ status: "running" }, 6, "unknown"),
        update({ status: "exploded" }, 7),
        update("not a patch", 8),
      ]);
      expect(rows(odd).map((r) => r.key)).toEqual([
        "tool:ag",
        "raw:6",
        "raw:7",
        "raw:8",
      ]);
    });

    it("hides a housekeeping task's later messages too", () => {
      const f = foldRaw([
        started,
        task(
          TASK_STARTED,
          { subtype: "task_started", task_id: "h", skip_transcript: true },
          2,
        ),
        task(
          TASK_UPDATED,
          {
            subtype: "task_updated",
            task_id: "h",
            patch: { status: "running" },
          },
          3,
        ),
        task(
          TASK_NOTIFICATION,
          { subtype: "task_notification", task_id: "h", status: "completed" },
          4,
        ),
      ]);
      expect(rows(f)).toEqual([]);
    });

    it("ends a shown task whose end asks to skip the transcript", () => {
      const f = foldGrown([
        started,
        task(
          TASK_STARTED,
          {
            subtype: "task_started",
            task_id: "w",
            description: "watch",
            is_backgrounded: true,
          },
          2,
        ),
        task(
          TASK_NOTIFICATION,
          {
            subtype: "task_notification",
            task_id: "w",
            status: "completed",
            skip_transcript: true,
          },
          3,
        ),
      ]);
      // The row stays a step as it was: the flag only keeps rows from
      // opening.
      expect(rows(f)).toMatchObject([
        { key: "task:w:2", status: "completed", ambient: false },
      ]);
      expect(f.lateWork).toBe(false);
    });

    it("ends the thinking estimate with a new task row, not an ambient one", () => {
      const thinking = pt(THINKING, { estimated_tokens: 1200 }, 2);
      const lone = (id: string, seq: number, extra: object = {}) =>
        task(
          TASK_STARTED,
          { subtype: "task_started", task_id: id, ...extra },
          seq,
        );
      expect(
        foldRaw([started, thinking, lone("w", 3)]).thinking,
      ).toBeUndefined();
      expect(
        foldRaw([started, thinking, lone("m", 3, { ambient: true })]).thinking,
      ).toEqual({});
    });

    it("marks ambient tasks, on a call's row and on their own", () => {
      const f = foldRaw([
        started,
        bash,
        startedOf("bg", 3, { is_backgrounded: true, ambient: true }),
        task(
          TASK_STARTED,
          {
            subtype: "task_started",
            task_id: "m",
            description: "watch CI",
            ambient: true,
          },
          4,
        ),
      ]);
      expect((rows(f)[0] as ToolRow).task).toEqual({
        taskId: "k-bg",
        background: true,
        ambient: true,
        startedAt: TS,
      });
      expect(rows(f)[1]).toMatchObject({ type: "task", ambient: true });
    });
  });
});

describe("subagent steps after the agent's text", () => {
  const t = "t";
  const started = mk("turn.started", { messageId: "m" }, { seq: 1, turn: t });
  const tool = (id: string, seq: number, parent?: string) =>
    mk(
      "tool.started",
      { toolId: id, name: "Read", kind: "read", path: `${id}.go` },
      { seq, turn: t, ...(parent && { parentTool: parent }) },
    );

  it("go under their subagent's row, in its group", () => {
    const f = foldRaw([
      started,
      mk(
        "tool.started",
        { toolId: "ag", name: "Agent", kind: "subagent", description: "dig" },
        { seq: 2, turn: t },
      ),
      tool("n1", 3, "ag"),
      tool("r1", 4),
      mk("assistant.text", { blockId: "x", text: "x" }, { seq: 5, turn: t }),
      tool("c", 6),
      // The background subagent goes on: its next step and a raw message.
      tool("n2", 7, "ag"),
      mk(
        "provider.passthrough",
        { provider: "claude", name: "system/brand_new", raw: {} },
        { seq: 8, turn: t, parentTool: "ag" },
      ),
      tool("n3", 9, "n2"),
    ]);
    const [first, , second] = f.items as FoldItem[];
    expect(first.rows.map((r) => [r.key, "nested" in r && r.nested])).toEqual([
      ["tool:ag", false],
      ["tool:n1", true],
      ["tool:n2", true],
      ["tool:n3", true],
      ["raw:8", true],
      ["tool:r1", false],
    ]);
    expect(second.rows.map((r) => r.key)).toEqual(["tool:c"]);
  });
});

describe("a turn the agent began by itself", () => {
  const read = (id: string, seq: number, turn: string) =>
    mk(
      "tool.started",
      { toolId: id, name: "Read", kind: "read", path: `${id}.go` },
      { seq, turn },
    );
  const events = [
    mk(
      "message.user",
      { messageId: "m", text: "go", origin: "user" },
      {
        seq: 1,
      },
    ),
    mk("turn.started", { messageId: "m" }, { seq: 2, turn: "u" }),
    read("u1", 3, "u"),
    mk("assistant.text", { blockId: "ua", text: "a" }, { seq: 4, turn: "u" }),
    read("u2", 5, "u"),
    mk(
      "turn.ended",
      { outcome: "completed", durationMs: 10 },
      {
        seq: 6,
        turn: "u",
      },
    ),
    mk("turn.started", { origin: "provider" }, { seq: 7, turn: "p" }),
    read("p1", 8, "p"),
    mk("assistant.text", { blockId: "pa", text: "b" }, { seq: 9, turn: "p" }),
    read("p2", 10, "p"),
    mk(
      "turn.ended",
      { outcome: "completed", durationMs: 20 },
      {
        seq: 11,
        turn: "p",
      },
    ),
  ];

  it("marks only the turn's first group", () => {
    const folds = foldRaw(events).items.filter(
      (i): i is FoldItem => i.type === "fold",
    );
    expect(folds.map((f) => [f.key, f.selfStarted === true])).toEqual([
      ["turn:u", false],
      ["turn:u:2", false],
      ["turn:p", true],
      ["turn:p:2", false],
    ]);
    foldGrown(events);
  });

  it("marks the empty group of a turn without rows at its end", () => {
    const quiet = [
      mk("turn.started", { origin: "provider" }, { seq: 1, turn: "q" }),
      mk(
        "turn.ended",
        { outcome: "completed", durationMs: 5 },
        {
          seq: 2,
          turn: "q",
        },
      ),
    ];
    const [f] = foldRaw(quiet).items as FoldItem[];
    expect(f.key).toBe("turn:q");
    expect(f.rows).toEqual([]);
    expect(f.selfStarted).toBe(true);
    expect(f.durationMs).toBe(5);
    foldGrown(quiet);
  });

  const started = mk(
    "turn.started",
    { origin: "provider" },
    { seq: 1, turn: "q" },
  );
  const text = mk(
    "assistant.text",
    { blockId: "qa", text: "hi" },
    { seq: 2, turn: "q" },
  );
  const end = (seq: number) =>
    mk(
      "turn.ended",
      { outcome: "completed", durationMs: 5 },
      { seq, turn: "q" },
    );
  const shape = (events: TypedEvent[]) =>
    foldRaw(events).items.map((i) =>
      i.type === "fold" ? `fold:${i.selfStarted === true}` : i.type,
    );

  it("opens the first group of a turn it began at its start", () => {
    const running = foldRaw([started]);
    const [f] = running.items as FoldItem[];
    expect(f.key).toBe("turn:q");
    expect(f.selfStarted).toBe(true);
    expect(f.running).toBe(true);
    expect(f.latest).toBe(true);
    expect(f.rows).toEqual([]);
    foldGrown([started]);
  });

  it("notes a turn of text only above its text", () => {
    expect(shape([started, text])).toEqual(["fold:true", "text"]);
    const events = [started, text, end(3)];
    expect(shape(events)).toEqual(["fold:true", "text"]);
    const [f] = foldRaw(events).items as FoldItem[];
    expect(f.durationMs).toBe(5);
    foldGrown(events);
  });

  it("notes a turn that writes before its steps above its text", () => {
    const events = [started, text, read("q1", 3, "q"), end(4)];
    expect(shape(events)).toEqual(["fold:true", "text", "fold:false"]);
    const folds = foldRaw(events).items.filter(
      (i): i is FoldItem => i.type === "fold",
    );
    expect(folds.map((f) => [f.key, f.rows.length, f.latest])).toEqual([
      ["turn:q", 0, false],
      ["turn:q:2", 1, true],
    ]);
    foldGrown(events);
  });

  it("puts a turn's first steps in the group it opened", () => {
    const events = [started, read("q1", 2, "q"), end(3)];
    expect(shape(events)).toEqual(["fold:true"]);
    const [f] = foldRaw(events).items as FoldItem[];
    expect(f.key).toBe("turn:q");
    expect(f.rows.map((r) => r.key)).toEqual(["tool:q1"]);
    foldGrown(events);
  });
});

describe("folding a log as it grows", () => {
  const demo = fixtureEvents("demo.jsonl");

  it("hands out the same objects for what a new event did not touch", () => {
    let s = stateOf(demo.slice(0, 20));
    const a = foldEvents(s);
    s = reduceStream(s, { type: "event", event: demo[20] });
    const b = foldEvents(s);
    // demo[20] starts a step in the turn's group: that group is new, the
    // other items and the group's earlier rows are the objects of before.
    const changed = b.items.filter((item, i) => item !== a.items[i]);
    expect(changed.map((i) => i.key)).toEqual(["turn:t-1"]);
    const [fa, fb] = [a.items[1], b.items[1]] as FoldItem[];
    expect(fb.rows).toHaveLength(fa.rows.length + 1);
    fa.rows.forEach((r, i) => expect(fb.rows[i]).toBe(r));
    // Folding the same state again changes nothing.
    expect(foldEvents(s).items).toEqual(b.items);
  });

  it("folds a shorter log of the same objects from the start", () => {
    const whole = foldEvents(stateOf(demo));
    expect(whole.items.map((i) => i.key)).toContain("files:26");
    const cut = foldRaw(demo.slice(0, 12));
    expect(cut.items).toEqual(
      foldRaw(demo.slice(0, 12).map((e) => ({ ...e }))).items,
    );
    expect(cut.items.map((i) => i.key)).not.toContain("files:26");
  });

  it("folds again when an earlier event object was replaced", () => {
    const t = "t";
    const read = (id: string, seq: number) =>
      mk(
        "tool.started",
        { toolId: id, name: "Read", kind: "read", path: `${id}.go` },
        { seq, turn: t },
      );
    const a = mk("turn.started", { messageId: "m" }, { seq: 1, turn: t });
    const c = read("c", 3);
    foldRaw([a, read("b", 2), c]);
    const keys = (f: ReturnType<typeof foldRaw>) =>
      (f.items[0] as FoldItem).rows.map((r) => r.key);
    // The first and the last folded event are the same objects.
    expect(keys(foldRaw([a, read("x", 2), c, read("d", 4)]))).toEqual([
      "tool:x",
      "tool:c",
      "tool:d",
    ]);
  });

  it("reads only the ends of the log it folded before, not every event", () => {
    const base = stateOf(demo.slice(0, 20));
    foldEvents(base);
    const next = reduceStream(base, { type: "event", event: demo[20] });
    let reads = 0;
    const seen = base.events;
    for (let i = 1; i < seen.length - 1; i++) {
      const v = seen[i];
      Object.defineProperty(seen, i, {
        get: () => {
          reads++;
          return v;
        },
      });
    }
    const f = foldEvents(next);
    expect(reads).toBe(0);
    expect(f.openTool?.toolId).toBe("toolu_d6");
  });

  it("gives a log re-read from the start the same items and keys", () => {
    const reread = (evs: TypedEvent[]) =>
      evs.map((e) => JSON.parse(JSON.stringify(e)) as TypedEvent);
    const grown = foldEvents(stateOf(demo));
    const again = foldEvents(stateOf(reread(demo)));
    expect(again.items).toEqual(grown.items);
    // A shorter state after a longer one, from the same objects: no stale
    // rows from the longer one.
    const part = foldEvents(stateOf(demo.slice(0, 10)));
    expect(part.items.map((i) => i.key)).toEqual(
      foldEvents(stateOf(reread(demo.slice(0, 10)))).items.map((i) => i.key),
    );
  });
});

describe("groups of a turn's activity", () => {
  const t = "t";
  const tool = (id: string, seq: number, extra: object = {}) =>
    mk(
      "tool.started",
      { toolId: id, name: "Read", kind: "read", path: `${id}.go` },
      { seq, turn: t, ...extra },
    );
  const text = (id: string, seq: number, extra: object = {}) =>
    mk("assistant.text", { blockId: id, text: id }, { seq, turn: t, ...extra });
  const events = [
    mk("turn.started", { messageId: "m" }, { seq: 1, turn: t }),
    text("intro", 2),
    tool("a", 3),
    tool("b", 4),
    text("mid", 5),
    // A subagent's text goes under its subagent's row, in that row's group.
    text("sub", 6, { parentTool: "b" }),
    tool("c", 7),
    mk(
      "permission.requested",
      {
        requestId: "r",
        tool: "Bash",
        kind: "command",
        command: "make",
        mode: "auto",
        canAlwaysAllow: false,
      },
      { seq: 8, turn: t },
    ),
    tool("d", 9),
  ];

  it("splits at the agent's texts, so steps land below the newest one", () => {
    const f = foldRaw(events);
    expect(f.items.map((i) => i.key)).toEqual([
      "text:intro",
      "turn:t",
      "text:mid",
      "turn:t:2",
      "perm:r",
    ]);
    const [, first, , second] = f.items as FoldItem[];
    expect(first.rows.map((r) => r.key)).toEqual([
      "tool:a",
      "tool:b",
      "note:sub",
    ]);
    // A permission card is no split (one step per approval would make one
    // group each); a plan card and a question card are.
    expect(second.rows.map((r) => r.key)).toEqual(["tool:c", "tool:d"]);
    expect([first.running, second.running]).toEqual([true, true]);
    expect([first.latest, second.latest]).toEqual([false, true]);
    expect(first.startedAt).toBeUndefined();
    expect(second.startedAt).toBe(events[0].ts);
    expect(f.openTool?.toolId).toBe("d");
  });

  it("keeps the clock on the latest group once the turn ends", () => {
    const f = foldRaw([
      ...events,
      text("done", 10),
      mk(
        "turn.ended",
        { outcome: "completed", durationMs: 5000 },
        { seq: 11, turn: t },
      ),
    ]);
    const folds = f.items.filter((i) => i.type === "fold");
    expect(folds.map((g) => [g.key, g.running, g.durationMs])).toEqual([
      ["turn:t", false, undefined],
      ["turn:t:2", false, 5000],
    ]);
    expect(f.items[f.items.length - 1].key).toBe("text:done");
  });

  it("keeps a turn's clock and outcome without a turn id", () => {
    const start = mk("turn.started", { messageId: "m" }, { seq: 1 });
    const step = mk(
      "tool.started",
      { toolId: "a", name: "Read", kind: "read", path: "a.go" },
      { seq: 2 },
    );
    const open = foldRaw([start, step]);
    expect(open.items).toHaveLength(1);
    expect(open.items[0]).toMatchObject({
      key: "fold:1",
      running: true,
      latest: true,
      startedAt: start.ts,
    });
    expect(open.openTool?.toolId).toBe("a");
    const over = foldRaw([
      start,
      step,
      mk(
        "turn.ended",
        { outcome: "interrupted", durationMs: 3000 },
        { seq: 3 },
      ),
    ]);
    expect(over.items[0]).toMatchObject({
      running: false,
      durationMs: 3000,
      outcome: "interrupted",
    });
  });

  it("ends a turnless turn's own group after its text", () => {
    const start = mk("turn.started", { messageId: "m" }, { seq: 1 });
    const f = foldGrown([
      start,
      mk(
        "tool.started",
        { toolId: "a", name: "Read", kind: "read", path: "a.go" },
        { seq: 2 },
      ),
      mk("assistant.text", { blockId: "done", text: "done" }, { seq: 3 }),
      mk("turn.ended", { outcome: "completed", durationMs: 4000 }, { seq: 4 }),
    ]);
    expect(f.items.map((i) => i.key)).toEqual(["fold:1", "text:done"]);
    expect(f.items[0]).toMatchObject({
      running: false,
      startedAt: start.ts,
      durationMs: 4000,
      outcome: "completed",
    });
    expect(f.openTool).toBeUndefined();
  });

  it("starts a new todo list for each turnless turn", () => {
    const todo = (text: string, seq: number) =>
      mk("todo.updated", { items: [{ text, status: "pending" }] }, { seq });
    const f = foldGrown([
      mk("turn.started", { messageId: "m" }, { seq: 1 }),
      todo("a", 2),
      todo("a2", 3),
      mk("turn.ended", { outcome: "completed", durationMs: 1 }, { seq: 4 }),
      mk("turn.started", { messageId: "n" }, { seq: 5 }),
      todo("b", 6),
      mk("turn.ended", { outcome: "completed", durationMs: 1 }, { seq: 7 }),
    ]);
    const lists = f.items.filter((i) => i.type === "todo");
    expect(lists.map((l) => [l.key, l.items[0].text])).toEqual([
      ["todo:2", "a2"],
      ["todo:6", "b"],
    ]);
  });

  it("keys turnless todo lists apart without a seq", () => {
    const todo = (text: string) =>
      mk("todo.updated", { items: [{ text, status: "pending" }] });
    const f = foldRaw([
      mk("turn.started", { messageId: "m" }),
      todo("a"),
      mk("turn.ended", { outcome: "completed", durationMs: 1 }),
      mk("turn.started", { messageId: "n" }),
      todo("b"),
      mk("turn.ended", { outcome: "completed", durationMs: 1 }),
    ]);
    const keys = f.items.filter((i) => i.type === "todo").map((l) => l.key);
    expect(keys).toHaveLength(2);
    expect(new Set(keys).size).toBe(2);
  });

  it("keeps a turnless call open when its group turns into a turn later", () => {
    const f = foldGrown([
      mk(
        "tool.started",
        { toolId: "x", name: "Read", kind: "read", path: "x.go" },
        { seq: 1 },
      ),
      mk("turn.started", { messageId: "m" }, { seq: 2 }),
    ]);
    expect(f.openTool?.toolId).toBe("x");
  });

  it("gives a turn without steps its empty group where it ended", () => {
    const f = foldRaw([
      mk("turn.started", { messageId: "m" }, { seq: 1, turn: t }),
      text("only", 2),
      mk(
        "turn.ended",
        { outcome: "completed", durationMs: 41000 },
        { seq: 3, turn: t },
      ),
    ]);
    expect(f.items.map((i) => i.key)).toEqual(["text:only", "turn:t"]);
    expect(f.items[1]).toMatchObject({ rows: [], durationMs: 41000 });
  });
});

describe("plan and question cards in a turn's activity", () => {
  const t = "t";
  const started = mk("turn.started", { messageId: "m" }, { seq: 1, turn: t });
  const tool = (id: string, seq: number) =>
    mk(
      "tool.started",
      { toolId: id, name: "Bash", kind: "bash", command: id },
      { seq, turn: t },
    );
  const done = (id: string, seq: number) =>
    mk(
      "tool.finished",
      { toolId: id, status: "ok", durationMs: 1 },
      { seq, turn: t },
    );
  const plan = (id: string, seq: number, toolId?: string) =>
    mk(
      "plan.proposed",
      { requestId: id, plan: "1. Do it", ...(toolId && { toolId }) },
      { seq, turn: t },
    );
  const planned = (
    id: string,
    seq: number,
    decision: "approved" | "rejected" | "expired",
  ) => mk("plan.resolved", { requestId: id, decision }, { seq, turn: t });
  const ask = (id: string, seq: number) =>
    mk(
      "question.asked",
      {
        requestId: id,
        questions: [
          {
            id: "k",
            text: "Which key?",
            multiSelect: false,
            options: [{ id: "o1", label: "SHA" }],
          },
        ],
      },
      { seq, turn: t },
    );
  const answered = (id: string, seq: number) =>
    mk(
      "question.resolved",
      { requestId: id, outcome: "answered", text: "SHA" },
      { seq, turn: t },
    );
  const ended = (seq: number) =>
    mk(
      "turn.ended",
      { outcome: "completed", durationMs: 53000 },
      { seq, turn: t },
    );
  const folds = (f: ReturnType<typeof foldRaw>) =>
    f.items.filter((i): i is FoldItem => i.type === "fold");
  const rowKeys = (g: FoldItem) => g.rows.map((r) => r.key);

  it("puts the steps after a plan card below it, in a group of their own", () => {
    const f = foldGrown([
      started,
      tool("a", 2),
      done("a", 3),
      // The plan's own call: still open while the owner decides.
      tool("exit", 4),
      plan("p", 5),
      planned("p", 6, "approved"),
      done("exit", 7),
      tool("b", 8),
      done("b", 9),
      tool("c", 10),
      mk(
        "assistant.text",
        { blockId: "end", text: "end" },
        { seq: 11, turn: t },
      ),
      ended(12),
    ]);
    expect(f.items.map((i) => i.key)).toEqual([
      "turn:t",
      "plan:p",
      "turn:t:2",
      "text:end",
    ]);
    const [first, second] = folds(f);
    expect(rowKeys(first)).toEqual(["tool:a", "tool:exit"]);
    expect(rowKeys(second)).toEqual(["tool:b", "tool:c"]);
    // The plan's call ends in its own, earlier group.
    expect((first.rows[1] as ToolRow).finished?.status).toBe("ok");
    expect([first.latest, second.latest]).toEqual([false, true]);
    expect([first.durationMs, second.durationMs]).toEqual([undefined, 53000]);
    expect([first.outcome, second.outcome]).toEqual([undefined, "completed"]);
  });

  it("keeps the clock and the running call on the right group while the turn runs", () => {
    const f = foldGrown([
      started,
      tool("a", 2),
      done("a", 3),
      tool("exit", 4),
      plan("p", 5),
      planned("p", 6, "approved"),
      tool("b", 7),
    ]);
    const [first, second] = folds(f);
    expect([first.key, second.key]).toEqual(["turn:t", "turn:t:2"]);
    expect([first.latest, second.latest]).toEqual([false, true]);
    expect(first.startedAt).toBeUndefined();
    expect(second.startedAt).toBe(started.ts);
    // The plan's call has not returned yet: it still spins where it began.
    expect((first.rows[1] as ToolRow).finished).toBeUndefined();
    expect(f.openTool?.toolId).toBe("b");
  });

  it("puts the steps after a question card below it, in a group of their own", () => {
    const f = foldGrown([
      started,
      tool("a", 2),
      tool("ask", 3),
      mk(
        "question.asked",
        {
          requestId: "q",
          questions: [
            {
              id: "k",
              text: "Which key?",
              multiSelect: false,
              options: [{ id: "o1", label: "SHA" }],
            },
          ],
        },
        { seq: 4, turn: t },
      ),
      mk(
        "question.resolved",
        { requestId: "q", outcome: "answered", text: "SHA" },
        { seq: 5, turn: t },
      ),
      done("ask", 6),
      tool("b", 7),
      ended(8),
    ]);
    expect(f.items.map((i) => i.key)).toEqual([
      "turn:t",
      "question:q",
      "turn:t:2",
    ]);
    const [first, second] = folds(f);
    expect(rowKeys(first)).toEqual(["tool:a", "tool:ask"]);
    expect((first.rows[1] as ToolRow).finished?.status).toBe("ok");
    expect(rowKeys(second)).toEqual(["tool:b"]);
    expect([first.durationMs, second.durationMs]).toEqual([undefined, 53000]);
  });

  it("leaves one group and no empty one when nothing follows a plan card", () => {
    const f = foldGrown([
      started,
      tool("a", 2),
      plan("p", 3),
      planned("p", 4, "approved"),
      ended(5),
    ]);
    expect(f.items.map((i) => i.key)).toEqual(["turn:t", "plan:p"]);
    const [only] = folds(f);
    expect(rowKeys(only)).toEqual(["tool:a"]);
    expect(only).toMatchObject({ latest: true, durationMs: 53000 });
  });

  it("puts a step sent while a question is open in the group above it", () => {
    // One message with [AskUserQuestion, Read]: the Read comes after the card.
    const open = [
      started,
      tool("a", 2),
      tool("ask", 3),
      ask("q", 4),
      tool("read", 5),
    ];
    const f = foldGrown(open);
    expect(f.items.map((i) => i.key)).toEqual(["turn:t", "question:q"]);
    expect(rowKeys(folds(f)[0])).toEqual(["tool:a", "tool:ask", "tool:read"]);
    // Answered: the next step opens the group below the card.
    const g = foldGrown([...open, answered("q", 6), tool("b", 7)]);
    expect(g.items.map((i) => i.key)).toEqual([
      "turn:t",
      "question:q",
      "turn:t:2",
    ]);
    const [first, second] = folds(g);
    expect(rowKeys(first)).toEqual(["tool:a", "tool:ask", "tool:read"]);
    expect(rowKeys(second)).toEqual(["tool:b"]);
  });

  it("puts the plan's own call arriving after its card in the group above it", () => {
    const f = foldGrown([
      started,
      tool("a", 2),
      plan("p", 3),
      tool("exit", 4),
      planned("p", 5, "approved"),
      done("exit", 6),
      tool("b", 7),
    ]);
    expect(f.items.map((i) => i.key)).toEqual(["turn:t", "plan:p", "turn:t:2"]);
    const [first, second] = folds(f);
    expect(rowKeys(first)).toEqual(["tool:a", "tool:exit"]);
    expect((first.rows[1] as ToolRow).finished?.status).toBe("ok");
    expect(rowKeys(second)).toEqual(["tool:b"]);
  });

  it("leaves one group while a card is open, whatever comes", () => {
    const f = foldGrown([
      started,
      tool("a", 2),
      plan("p", 3),
      tool("b", 4),
      ask("q", 5),
      tool("c", 6),
      ended(7),
    ]);
    expect(f.items.map((i) => i.key)).toEqual([
      "turn:t",
      "plan:p",
      "question:q",
    ]);
    const [only] = folds(f);
    expect(rowKeys(only)).toEqual(["tool:a", "tool:b", "tool:c"]);
    expect(only).toMatchObject({ latest: true, durationMs: 53000 });
  });

  it("splits at the card's turn when the resolution carries none", () => {
    const f = foldGrown([
      started,
      tool("a", 2),
      plan("p", 3),
      mk("plan.resolved", { requestId: "p", decision: "approved" }, { seq: 4 }),
      tool("b", 5),
    ]);
    expect(f.items.map((i) => i.key)).toEqual(["turn:t", "plan:p", "turn:t:2"]);
  });

  it("splits once per card, however often it is resolved", () => {
    const f = foldGrown([
      started,
      tool("a", 2),
      ask("q", 3),
      answered("q", 4),
      tool("b", 5),
      answered("q", 6),
      tool("c", 7),
    ]);
    expect(f.items.map((i) => i.key)).toEqual([
      "turn:t",
      "question:q",
      "turn:t:2",
    ]);
    expect(rowKeys(folds(f)[1])).toEqual(["tool:b", "tool:c"]);
  });

  it("keeps one group below a card shown before the turn's first step", () => {
    const f = foldGrown([
      started,
      ask("q", 2),
      tool("a", 3),
      answered("q", 4),
      tool("b", 5),
    ]);
    // The group opened below the card already: the answer does not split it.
    expect(f.items.map((i) => i.key)).toEqual(["question:q", "turn:t"]);
    expect(rowKeys(folds(f)[0])).toEqual(["tool:a", "tool:b"]);
  });

  it("orders group, card, group, card when the owner keeps planning", () => {
    const f = foldGrown([
      started,
      tool("a", 2),
      plan("p1", 3),
      planned("p1", 4, "rejected"),
      tool("b", 5),
      plan("p2", 6),
    ]);
    expect(f.items.map((i) => i.key)).toEqual([
      "turn:t",
      "plan:p1",
      "turn:t:2",
      "plan:p2",
    ]);
    const [first, second] = folds(f);
    expect(rowKeys(first)).toEqual(["tool:a"]);
    expect(rowKeys(second)).toEqual(["tool:b"]);
  });

  it("puts a card's own late call above it after a text closed that group", () => {
    const f = foldGrown([
      started,
      tool("a", 2),
      plan("p", 3, "exit"),
      mk(
        "assistant.text",
        { blockId: "note", text: "note" },
        { seq: 4, turn: t },
      ),
      tool("exit", 5),
      tool("b", 6),
    ]);
    expect(f.items.map((i) => i.key)).toEqual([
      "turn:t",
      "plan:p",
      "text:note",
      "turn:t:2",
    ]);
    const [first, second] = folds(f);
    expect(rowKeys(first)).toEqual(["tool:a", "tool:exit"]);
    expect(rowKeys(second)).toEqual(["tool:b"]);
  });

  it("puts a card's own late call above it after a sibling's answer", () => {
    const f = foldGrown([
      started,
      tool("a", 2),
      ask("q", 3),
      plan("p", 4, "exit"),
      answered("q", 5),
      tool("exit", 6),
      tool("b", 7),
    ]);
    expect(f.items.map((i) => i.key)).toEqual([
      "turn:t",
      "question:q",
      "plan:p",
      "turn:t:2",
    ]);
    const [first, second] = folds(f);
    expect(rowKeys(first)).toEqual(["tool:a", "tool:exit"]);
    expect(rowKeys(second)).toEqual(["tool:b"]);
  });

  it("puts a card's own call above it when the card was resolved first", () => {
    const f = foldGrown([
      started,
      tool("a", 2),
      plan("p", 3, "exit"),
      planned("p", 4, "expired"),
      tool("exit", 5),
      done("exit", 6),
      tool("b", 7),
      ended(8),
    ]);
    expect(f.items.map((i) => i.key)).toEqual(["turn:t", "plan:p", "turn:t:2"]);
    const [first, second] = folds(f);
    expect(rowKeys(first)).toEqual(["tool:a", "tool:exit"]);
    expect((first.rows[1] as ToolRow).finished?.status).toBe("ok");
    expect(rowKeys(second)).toEqual(["tool:b"]);
    // The clock stays on the group with the later steps.
    expect([first.latest, second.latest]).toEqual([false, true]);
    expect([first.durationMs, second.durationMs]).toEqual([undefined, 53000]);
  });

  it("opens a group right before a card for its own call when none is above", () => {
    const f = foldGrown([
      started,
      plan("p", 2, "exit"),
      planned("p", 3, "expired"),
      tool("exit", 4),
      tool("b", 5),
      ended(6),
    ]);
    expect(f.items.map((i) => i.key)).toEqual([
      "turn:t:plan:p",
      "plan:p",
      "turn:t:2",
    ]);
    const [first, second] = folds(f);
    expect(rowKeys(first)).toEqual(["tool:exit"]);
    expect(rowKeys(second)).toEqual(["tool:b"]);
    expect([first.latest, second.latest]).toEqual([false, true]);
    expect(second.durationMs).toBe(53000);
  });
});

describe("a subagent's text", () => {
  const t = "t";
  const started = mk("turn.started", { messageId: "m" }, { seq: 1, turn: t });
  const agent = mk(
    "tool.started",
    { toolId: "ag", name: "Agent", kind: "subagent", description: "dig" },
    { seq: 2, turn: t },
  );
  const read = (id: string, seq: number, parent?: string) =>
    mk(
      "tool.started",
      { toolId: id, name: "Read", kind: "read", path: `${id}.go` },
      { seq, turn: t, ...(parent && { parentTool: parent }) },
    );
  const said = (id: string, text: string, seq: number, parent: string) =>
    mk(
      "assistant.text",
      { blockId: id, text },
      { seq, turn: t, parentTool: parent },
    );
  const events = [
    started,
    agent,
    read("n1", 3, "ag"),
    said("s:0", "Looking at the store.", 4, "ag"),
    read("r1", 5),
    read("n2", 6, "ag"),
  ];

  it("goes under its subagent's row, so no step of it lands above it", () => {
    const f = foldRaw(events);
    expect(f.items.map((i) => i.key)).toEqual(["turn:t"]);
    const rows = (f.items[0] as FoldItem).rows;
    expect(rows.map((r) => r.key)).toEqual([
      "tool:ag",
      "tool:n1",
      "note:s:0",
      "tool:n2",
      "tool:r1",
    ]);
    expect(rows[2]).toEqual({
      type: "note",
      key: "note:s:0",
      text: "Looking at the store.",
      nested: true,
    });
    // The group is still the last item: the turn's live line.
    expect(f.items[f.items.length - 1].type).toBe("fold");
    const open = foldEvents({
      ...emptyStream,
      events,
      live: [{ blockId: "s:0", text: "Look" }],
    });
    expect(open.items.map((i) => i.key)).toEqual(["turn:t"]);
  });

  it("is updated in place when it comes again", () => {
    let s = stateOf(events);
    const before = foldEvents(s);
    s = reduceStream(s, {
      type: "event",
      event: said("s:0", "Looking at the store again.", 7, "ag"),
    });
    const f = foldEvents(s);
    const rows = (f.items[0] as FoldItem).rows;
    expect(rows[2]).toMatchObject({ text: "Looking at the store again." });
    expect(f.items[0]).not.toBe(before.items[0]);
    expect(rows[0]).toBe((before.items[0] as FoldItem).rows[0]);
  });

  it("splits the activity like the agent's own text without its subagent's row", () => {
    const f = foldRaw([
      started,
      read("a", 2),
      said("s:0", "Orphan.", 3, "gone"),
      read("b", 4),
    ]);
    expect(f.items.map((i) => i.key)).toEqual([
      "turn:t",
      "text:s:0",
      "turn:t:2",
    ]);
  });
});

describe("the agent's thinking", () => {
  const t = "t";
  const started = mk("turn.started", { messageId: "m" }, { seq: 1, turn: t });
  const read = (id: string, seq: number, parent?: string) =>
    mk(
      "tool.started",
      { toolId: id, name: "Read", kind: "read", path: `${id}.go` },
      { seq, turn: t, ...(parent && { parentTool: parent }) },
    );
  const thought = (id: string, text: string, seq: number, parent?: string) =>
    mk(
      "assistant.thinking",
      { blockId: id, text },
      { seq, turn: t, ...(parent && { parentTool: parent }) },
    );

  it("is a row of its turn's group that closes no group", () => {
    const f = foldGrown([
      started,
      read("a", 2),
      thought("b", "Where is the store?\nMaybe in db.", 3),
      read("c", 4),
    ]);
    expect(f.items.map((i) => i.key)).toEqual(["turn:t"]);
    const rows = (f.items[0] as FoldItem).rows;
    expect(rows.map((r) => r.key)).toEqual(["tool:a", "thought:b", "tool:c"]);
    expect(rows[1]).toEqual({
      type: "thought",
      key: "thought:b",
      text: "Where is the store?\nMaybe in db.",
      truncated: false,
    });
  });

  it("says when its text was cut", () => {
    const f = foldGrown([
      started,
      mk(
        "assistant.thinking",
        { blockId: "b", text: "Head\n…\ntail", truncated: true },
        { seq: 2, turn: t },
      ),
    ]);
    expect((f.items[0] as FoldItem).rows).toEqual([
      {
        type: "thought",
        key: "thought:b",
        text: "Head\n…\ntail",
        truncated: true,
      },
    ]);
  });

  it("adds no row for empty thinking", () => {
    const f = foldGrown([started, thought("e", "", 2), thought("w", " \n", 3)]);
    expect(f.items).toEqual([]);
  });

  it("is updated in place when it comes again", () => {
    let s = stateOf([started, read("a", 2), thought("b", "First.", 3)]);
    const before = foldEvents(s);
    s = reduceStream(s, {
      type: "event",
      event: thought("b", "First, then more.", 4),
    });
    const f = foldEvents(s);
    const rows = (f.items[0] as FoldItem).rows;
    expect(rows.map((r) => r.key)).toEqual(["tool:a", "thought:b"]);
    expect(rows[1]).toMatchObject({ text: "First, then more." });
    expect(rows[0]).toBe((before.items[0] as FoldItem).rows[0]);
  });

  it("makes no row when it is a subagent's, its call known or not", () => {
    const agent = mk(
      "tool.started",
      { toolId: "ag", name: "Agent", kind: "subagent", description: "dig" },
      { seq: 2, turn: t },
    );
    const f = foldGrown([
      started,
      agent,
      read("n1", 3, "ag"),
      read("r1", 4),
      thought("s", "Look at the store.", 5, "ag"),
      thought("o", "Look elsewhere.", 6, "gone"),
    ]);
    expect(f.items.map((i) => i.key)).toEqual(["turn:t"]);
    const rows = (f.items[0] as FoldItem).rows;
    expect(rows.map((r) => r.key)).toEqual(["tool:ag", "tool:n1", "tool:r1"]);
  });
});

describe("a task resumed in a later turn", () => {
  const pt = (raw: object, seq: number, turn: string, parent?: string) =>
    mk(
      "provider.passthrough",
      {
        provider: "claude",
        name: raw && "status" in raw ? TASK_NOTIFICATION : TASK_STARTED,
        raw: { type: "system", ...raw },
      },
      { seq, turn, ...(parent && { parentTool: parent }) },
    );
  const turn = (id: string, seq: number) =>
    mk("turn.started", { messageId: `m-${id}` }, { seq, turn: id });
  const end = (id: string, seq: number) =>
    mk(
      "turn.ended",
      { outcome: "completed", durationMs: 5 },
      { seq, turn: id },
    );
  const head = [
    turn("t1", 1),
    pt(
      {
        task_id: "w",
        run_id: "r1",
        description: "watch",
        is_backgrounded: true,
      },
      2,
      "t1",
    ),
    end("t1", 3),
    turn("t2", 4),
  ];
  const resumed = pt({ task_id: "w", run_id: "r2" }, 5, "t2");

  it("ends the earlier row as continued below; the new row runs", () => {
    let s = stateOf(head);
    const before = foldEvents(s);
    s = reduceStream(s, { type: "event", event: resumed });
    const f = foldEvents(s);
    expect(f.items.map((i) => i.key)).toEqual(["turn:t1", "turn:t2"]);
    const [first, second] = f.items as FoldItem[];
    expect(first).not.toBe(before.items[0]);
    expect(first.rows[0]).toMatchObject({
      key: "task:w:2",
      status: "continued",
    });
    expect(second.rows[0]).toMatchObject({ key: "task:w:5", background: true });
    expect((second.rows[0] as TaskRow).status).toBeUndefined();
  });

  it("keeps the end the earlier row had", () => {
    const f = foldRaw([
      ...head.slice(0, 2),
      pt({ task_id: "w", run_id: "r1", status: "failed" }, 3, "t1"),
      end("t1", 4),
      turn("t2", 5),
      pt({ task_id: "w", run_id: "r2" }, 6, "t2"),
    ]);
    const [first] = f.items as FoldItem[];
    expect((first.rows[0] as TaskRow).status).toBe("failed");
  });

  it("ends the earlier call's row the same way", () => {
    const f = foldRaw([
      turn("t1", 1),
      mk(
        "tool.started",
        { toolId: "ag", name: "Agent", kind: "subagent", description: "dig" },
        { seq: 2, turn: "t1" },
      ),
      pt(
        {
          task_id: "k",
          tool_use_id: "ag",
          run_id: "r1",
          is_backgrounded: true,
        },
        3,
        "t1",
        "ag",
      ),
      mk(
        "tool.finished",
        { toolId: "ag", status: "ok" },
        { seq: 4, turn: "t1" },
      ),
      end("t1", 5),
      turn("t2", 6),
      pt({ task_id: "k", run_id: "r2" }, 7, "t2"),
    ]);
    const [first, second] = f.items as FoldItem[];
    expect((first.rows[0] as ToolRow).task?.status).toBe("continued");
    expect(second.rows[0]).toMatchObject({ type: "task", key: "task:k:7" });
  });

  it("ends the earlier call's row when a later call resumes the task", () => {
    const call = (id: string, seq: number, turnId: string) =>
      mk(
        "tool.started",
        { toolId: id, name: "Agent", kind: "subagent", description: "dig" },
        { seq, turn: turnId },
      );
    const done = (id: string, seq: number, turnId: string) =>
      mk("tool.finished", { toolId: id, status: "ok" }, { seq, turn: turnId });
    const f = foldGrown([
      turn("t1", 1),
      call("a", 2, "t1"),
      pt(
        { task_id: "k", tool_use_id: "a", run_id: "r1", is_backgrounded: true },
        3,
        "t1",
        "a",
      ),
      done("a", 4, "t1"),
      end("t1", 5),
      turn("t2", 6),
      call("b", 7, "t2"),
      pt({ task_id: "k", tool_use_id: "b", run_id: "r2" }, 8, "t2", "b"),
      done("b", 9, "t2"),
      pt(
        { task_id: "k", tool_use_id: "b", run_id: "r2", status: "completed" },
        10,
        "t2",
        "b",
      ),
      end("t2", 11),
    ]);
    const [first, second] = f.items as FoldItem[];
    expect((first.rows[0] as ToolRow).task?.status).toBe("continued");
    expect((second.rows[0] as ToolRow).task?.status).toBe("completed");
    expect(f.lateWork).toBe(false);
  });
});

describe("work that runs after its turn ended", () => {
  const pt = (name: string, raw: object, seq: number, extra: object = {}) =>
    mk(
      "provider.passthrough",
      { provider: "claude", name, raw: { type: "system", ...raw } },
      { seq, ...extra },
    );
  const head = [
    mk("turn.started", { messageId: "m" }, { seq: 1, turn: "t1" }),
    mk(
      "tool.started",
      { toolId: "ag", name: "Agent", kind: "subagent", description: "dig" },
      { seq: 2, turn: "t1" },
    ),
    pt(
      TASK_STARTED,
      { task_id: "k", tool_use_id: "ag", is_backgrounded: true },
      3,
      { turn: "t1", parentTool: "ag" },
    ),
    mk("tool.finished", { toolId: "ag", status: "ok" }, { seq: 4, turn: "t1" }),
  ];
  const ended = mk(
    "turn.ended",
    { outcome: "completed", durationMs: 5000 },
    { seq: 5, turn: "t1" },
  );
  // The subagent's next step, after its turn ended: no turn id.
  const late = mk(
    "tool.started",
    { toolId: "n", name: "Read", kind: "read", path: "deep.go" },
    { seq: 6, parentTool: "ag" },
  );

  it("stays under its subagent's row and is late work", () => {
    expect(foldRaw(head).lateWork).toBe(false);
    const f = foldRaw([...head, ended, late]);
    expect(f.lateWork).toBe(true);
    expect(f.items.map((i) => i.key)).toEqual(["turn:t1"]);
    const rows = (f.items[0] as FoldItem).rows;
    expect(rows.map((r) => [r.key, (r as ToolRow).parent])).toEqual([
      ["tool:ag", undefined],
      ["tool:n", "ag"],
    ]);
  });

  it("is over once its task ends", () => {
    const f = foldRaw([
      ...head,
      ended,
      late,
      pt(
        TASK_NOTIFICATION,
        { task_id: "k", tool_use_id: "ag", status: "completed" },
        7,
        { parentTool: "ag" },
      ),
    ]);
    expect(f.lateWork).toBe(false);
  });

  it.each([
    ["a new host", [mk("session.resumed", { reason: "message" }, { seq: 7 })]],
    [
      "a lost turn",
      [
        mk("turn.started", { messageId: "m2" }, { seq: 7, turn: "t2" }),
        mk(
          "turn.ended",
          { outcome: "lost", durationMs: 1 },
          { seq: 8, turn: "t2" },
        ),
      ],
    ],
  ])("is over with %s: the process that ran it is gone", (_, gone) => {
    let s = stateOf([...head, ended, late]);
    const before = foldEvents(s);
    for (const event of gone) s = reduceStream(s, { type: "event", event });
    const f = foldEvents(s);
    expect(f.lateWork).toBe(false);
    const fold = f.items[0] as FoldItem;
    expect(fold).not.toBe(before.items[0]);
    expect((fold.rows[0] as ToolRow).task?.status).toBe("stopped");
  });

  it("is over while the host is gone with no event to say so", () => {
    const f = foldRaw([...head, ended, late]);
    const gone = hostGone(f);
    expect(gone.lateWork).toBe(false);
    expect(((gone.items[0] as FoldItem).rows[0] as ToolRow).task?.status).toBe(
      "stopped",
    );
    // The fold itself is as it was.
    expect(((f.items[0] as FoldItem).rows[0] as ToolRow).task?.status).toBe(
      undefined,
    );
  });
});

describe("OpenCode's background jobs", () => {
  const job = (name: string, raw: object, seq: number, extra: object = {}) =>
    mk(
      "provider.passthrough",
      { provider: "opencode", name, raw },
      {
        seq,
        ...extra,
      },
    );
  const shell = mk(
    "tool.started",
    { toolId: "call_1", name: "bash", kind: "bash", command: "sleep 40" },
    { seq: 2, turn: "t1" },
  );
  const head = (parent?: string) => [
    mk("turn.started", { messageId: "m" }, { seq: 1, turn: "t1" }),
    shell,
    mk(
      "tool.finished",
      { toolId: "call_1", status: "ok" },
      { seq: 3, turn: "t1" },
    ),
    job(JOB_STARTED, { id: "sh_1", kind: "shell", title: "sleep 40" }, 4, {
      turn: "t1",
      ...(parent && { parentTool: parent }),
    }),
  ];
  const ended = mk(
    "turn.ended",
    { outcome: "completed", durationMs: 5000 },
    { seq: 5, turn: "t1" },
  );
  const end = (status: string, seq = 6, parent?: string) =>
    job(JOB_ENDED, { id: "sh_1", status }, seq, {
      ...(parent && { parentTool: parent }),
    });

  it("runs on the shell call's row and is late work after the turn", () => {
    expect(foldGrown(head("call_1")).lateWork).toBe(false);
    const f = foldGrown([...head("call_1"), ended]);
    expect(f.lateWork).toBe(true);
    const rows = (f.items[0] as FoldItem).rows;
    expect(rows.map((r) => r.key)).toEqual(["tool:call_1"]);
    expect((rows[0] as ToolRow).task).toEqual({
      taskId: "sh_1",
      background: true,
      ambient: false,
      startedAt: TS,
    });
  });

  it.each(["completed", "failed", "stopped"])(
    "is over once the job ends %s",
    (status) => {
      const f = foldGrown([...head("call_1"), ended, end(status, 6, "call_1")]);
      expect(f.lateWork).toBe(false);
      const row = (f.items[0] as FoldItem).rows[0] as ToolRow;
      expect(row.task?.status).toBe(status);
    },
  );

  it("gets a task row of its own without its call", () => {
    let f = foldGrown([...head(), ended]);
    expect(f.lateWork).toBe(true);
    const rows = (f.items[0] as FoldItem).rows;
    expect(rows.map((r) => r.key)).toEqual(["tool:call_1", "task:sh_1:4"]);
    expect(rows[1]).toMatchObject({
      type: "task",
      description: "sleep 40",
      background: true,
    });
    expect((rows[1] as TaskRow).status).toBeUndefined();
    f = foldGrown([...head(), ended, end("completed")]);
    expect(f.lateWork).toBe(false);
    expect(((f.items[0] as FoldItem).rows[1] as TaskRow).status).toBe(
      "completed",
    );
  });

  it.each([
    ["its call's row", "call_1", "tool:call_1"],
    ["its own row", undefined, "task:sh_1:4"],
  ])(
    "runs again on %s when a new host reports it running",
    (_, parent, key) => {
      const resumed = mk("session.resumed", { reason: "message" }, { seq: 6 });
      const status = (f: ReturnType<typeof foldGrown>) => {
        const row = (f.items[0] as FoldItem).rows.find((r) => r.key === key);
        return row?.type === "tool"
          ? row.task?.status
          : (row as TaskRow).status;
      };
      let f = foldGrown([...head(parent), ended, resumed]);
      expect(status(f)).toBe("stopped");
      expect(f.lateWork).toBe(false);
      // The new host's adapter reports it at the life's start, outside a
      // turn and without the call.
      const again = job(
        JOB_STARTED,
        { id: "sh_1", kind: "shell", title: "sleep 40" },
        7,
      );
      f = foldGrown([...head(parent), ended, resumed, again]);
      const keys = f.items.flatMap((i) =>
        i.type === "fold" ? i.rows.map((r) => r.key) : [],
      );
      expect(keys.filter((k) => k.includes("sh_1") || k === key)).toEqual([
        key,
      ]);
      expect(status(f)).toBeUndefined();
      expect(f.lateWork).toBe(true);
      f = foldGrown([...head(parent), ended, resumed, again, end("failed", 8)]);
      expect(status(f)).toBe("failed");
      expect(f.lateWork).toBe(false);
    },
  );

  it("leaves a Claude task that starts again after a new host to its turn", () => {
    const claude = (seq: number, turn: string) =>
      mk(
        "provider.passthrough",
        {
          provider: "claude",
          name: TASK_STARTED,
          raw: {
            type: "system",
            subtype: "task_started",
            task_id: "k",
            description: "watch",
          },
        },
        { seq, turn },
      );
    const f = foldGrown([
      mk("turn.started", { messageId: "m" }, { seq: 1, turn: "t1" }),
      claude(2, "t1"),
      mk(
        "turn.ended",
        { outcome: "completed", durationMs: 1 },
        { seq: 3, turn: "t1" },
      ),
      mk("session.resumed", { reason: "message" }, { seq: 4 }),
      mk("turn.started", { messageId: "m2" }, { seq: 5, turn: "t2" }),
      claude(6, "t2"),
    ]);
    const rows = f.items.flatMap((i) => (i.type === "fold" ? i.rows : []));
    expect(rows.map((r) => r.key)).toEqual(["task:k:2", "task:k:6"]);
    expect((rows[0] as TaskRow).status).toBe("stopped");
    expect((rows[1] as TaskRow).status).toBeUndefined();
  });

  it.each([
    ["no id", JOB_STARTED, { title: "x" }],
    ["an unknown status", JOB_ENDED, { id: "sh_1", status: "lost" }],
    ["no object", JOB_ENDED, "sh_1"],
  ])("keeps its generic row with %s", (_, name, raw) => {
    const f = foldRaw([
      mk("turn.started", { messageId: "m" }, { seq: 1, turn: "t1" }),
      job(name, raw as object, 2, { turn: "t1" }),
    ]);
    const rows = (f.items[0] as FoldItem).rows;
    expect(rows).toHaveLength(1);
    expect(rows[0]).toMatchObject({ type: "raw", provider: "opencode", name });
    expect(f.lateWork).toBe(false);
  });

  it("is no raw row besides its task row", () => {
    const f = foldRaw([
      ...head("call_1"),
      ended,
      end("completed", 6, "call_1"),
    ]);
    const raws = f.items.flatMap((i) =>
      i.type === "fold" ? i.rows.filter((r) => r.type === "raw") : [],
    );
    expect(raws).toEqual([]);
  });
});

describe("foldEvents running tools", () => {
  const t = "t1";
  const start = mk("turn.started", { messageId: "m" }, { seq: 1, turn: t });
  const events = [
    start,
    mk(
      "tool.started",
      { toolId: "sub", name: "Task", kind: "subagent" },
      { seq: 2, turn: t, ts: "2026-11-26T12:00:01Z" },
    ),
    mk(
      "tool.started",
      { toolId: "inner", name: "Read", kind: "read", path: "a.go" },
      { seq: 3, turn: t, ts: "2026-11-26T12:00:02Z", parentTool: "sub" },
    ),
    mk(
      "tool.started",
      {
        toolId: "bg",
        name: "Bash",
        kind: "bash",
        command: "npm run dev",
        background: true,
      },
      { seq: 4, turn: t, ts: "2026-11-26T12:00:03Z" },
    ),
    mk(
      "tool.started",
      { toolId: "make", name: "Bash", kind: "bash", command: "make check" },
      { seq: 5, turn: t, ts: "2026-11-26T12:00:04Z" },
    ),
  ];

  it("keeps a call's start time and background flag", () => {
    const f = foldGrown(events);
    const rows = (f.items[0] as FoldItem).rows as ToolRow[];
    const byId = new Map(rows.map((r) => [r.toolId, r]));
    expect(byId.get("bg")).toMatchObject({
      startedAt: "2026-11-26T12:00:03Z",
      background: true,
    });
    expect(byId.get("make")?.startedAt).toBe("2026-11-26T12:00:04Z");
    expect(byId.get("make")?.background).toBeUndefined();
  });

  it("lists the open turn's running foreground calls", () => {
    const f = foldGrown(events);
    expect(f.runningTools?.map((r) => r.toolId)).toEqual(["sub", "make"]);
    expect(f.runningTools?.[1].startedAt).toBe("2026-11-26T12:00:04Z");
    expect(f.foregroundAgents).toBeUndefined();
  });

  it("lists none once the turn is over", () => {
    const f = foldGrown([
      ...events,
      mk(
        "turn.ended",
        { outcome: "completed", durationMs: 5000 },
        { seq: 6, turn: t },
      ),
    ]);
    expect(f.runningTools).toBeUndefined();
  });
});

describe("foldEvents foreground agents", () => {
  const t = "t1";
  const turn = mk("turn.started", { messageId: "m" }, { seq: 1, turn: t });
  const call = mk(
    "tool.started",
    {
      toolId: "ag",
      name: "Agent",
      kind: "subagent",
      agentType: "implementer",
      description: "write the fix",
    },
    { seq: 2, turn: t },
  );
  const pt = (name: string, raw: object, seq: number, parentTool = "ag") =>
    mk(
      "provider.passthrough",
      {
        provider: "claude",
        name,
        raw: { type: "system", task_id: "k", ...raw },
      },
      { seq, turn: t, parentTool },
    );
  const startedOf = (seq: number, raw: object = {}, parentTool = "ag") =>
    pt(
      TASK_STARTED,
      {
        tool_use_id: parentTool,
        description: "write the fix",
        task_type: "local_agent",
        is_backgrounded: false,
        ...raw,
      },
      seq,
      parentTool,
    );
  const progress = (seq: number, tool: string, uses: number) =>
    pt(
      TASK_PROGRESS,
      { last_tool_name: tool, usage: { tool_uses: uses } },
      seq,
    );
  const running = [turn, call, startedOf(3), progress(4, "Edit", 7)];
  const turnEnded = (seq: number) =>
    mk(
      "turn.ended",
      { outcome: "interrupted", durationMs: 5 },
      { seq, turn: t },
    );

  it("lists a running foreground subagent with its type and activity", () => {
    const f = foldGrown(running);
    expect(f.foregroundAgents).toEqual([
      {
        taskId: "k",
        rowKey: "tool:ag",
        kind: "agent",
        label: "write the fix",
        agentType: "implementer",
        startedAt: TS,
        activity: { tool: "Edit" },
        toolUses: 7,
        hasOutput: false,
        foreground: true,
      },
    ]);
    expect(f.backgroundTasks).toEqual([]);
    expect(f.lateWork).toBe(false);
  });

  it("lists one its typed events report, and follows its updates", () => {
    let s = stateOf([
      turn,
      call,
      mk(
        "task.started",
        {
          taskId: "k",
          kind: "agent",
          title: "write the fix",
          background: false,
          output: true,
        },
        { seq: 3, turn: t, parentTool: "ag" },
      ),
    ]);
    const a = foldEvents(s);
    expect(a.foregroundAgents).toMatchObject([
      { taskId: "k", agentType: "implementer", hasOutput: false },
    ]);
    s = reduceStream(s, {
      type: "event",
      event: mk(
        "task.updated",
        { taskId: "k", activity: { tool: "Edit" }, usage: { toolUses: 7 } },
        { seq: 4, turn: t, parentTool: "ag" },
      ),
    });
    const b = foldEvents(s);
    expect(b.foregroundAgents).not.toBe(a.foregroundAgents);
    expect(b.foregroundAgents).toMatchObject([
      { taskId: "k", activity: { tool: "Edit" }, toolUses: 7 },
    ]);
  });

  it.each([
    [
      "its call finished",
      mk("tool.finished", { toolId: "ag", status: "ok" }, { seq: 5, turn: t }),
    ],
    ["its task ended", pt(TASK_NOTIFICATION, { status: "completed" }, 5)],
    ["its turn ended without a tool.finished", turnEnded(5)],
    [
      "a new host runs the session, the turn still open",
      mk("session.resumed", { reason: "message" }, { seq: 5 }),
    ],
  ])("lists none once %s", (_, event) => {
    expect(foldGrown(running).foregroundAgents).toHaveLength(1);
    const f = foldGrown([...running, event]);
    expect(f.foregroundAgents).toBeUndefined();
    expect(f.backgroundTasks).toEqual([]);
  });

  it("moves to the background tasks once a patch backgrounds it", () => {
    const before = foldGrown(running);
    const after = foldGrown([
      ...running,
      pt(TASK_UPDATED, { patch: { is_backgrounded: true } }, 5),
    ]);
    expect(after.foregroundAgents).toBeUndefined();
    expect(after.backgroundTasks.map((x) => x.taskId)).toEqual(["k"]);
    for (const f of [before, after]) {
      expect(
        chipTasks(f, false).map((x) => [x.taskId, x.startedAt, x.agentType]),
      ).toEqual([["k", TS, "implementer"]]);
    }
    expect(chipTasks(after, false)[0].foreground).toBeUndefined();
  });

  it("leaves out a nested subagent's call", () => {
    const f = foldGrown([
      ...running,
      mk(
        "tool.started",
        { toolId: "inner", name: "Agent", kind: "subagent" },
        { seq: 5, turn: t, parentTool: "ag" },
      ),
      startedOf(6, { task_id: "k2" }, "inner"),
    ]);
    expect(f.foregroundAgents?.map((x) => x.taskId)).toEqual(["k"]);
  });

  it.each([
    ["an ambient task", [turn, call, startedOf(3, { ambient: true })]],
    [
      "a paused task",
      [...running, pt(TASK_UPDATED, { patch: { status: "paused" } }, 5)],
    ],
    ["a subagent call without a task", [turn, call]],
    [
      "a bash call",
      [
        turn,
        mk(
          "tool.started",
          { toolId: "sh", name: "Bash", kind: "bash", command: "make" },
          { seq: 2, turn: t },
        ),
        startedOf(3, { task_type: "local_bash" }, "sh"),
      ],
    ],
  ])("leaves out %s", (_, events) => {
    const f = foldGrown(events);
    expect(f.runningTools).toHaveLength(1);
    expect(f.foregroundAgents).toBeUndefined();
  });

  it("keeps the same list while nothing changes", () => {
    let s = stateOf(running);
    const a = foldEvents(s);
    s = reduceStream(s, {
      type: "event",
      event: mk(
        "assistant.text",
        { blockId: "b", text: "hi" },
        { seq: 5, turn: t },
      ),
    });
    const b = foldEvents(s);
    expect(a.foregroundAgents).toHaveLength(1);
    expect(b.foregroundAgents).toBe(a.foregroundAgents);
  });

  it("drops them once the host is gone", () => {
    const f = foldGrown(running);
    expect(hostGone(f).foregroundAgents).toBeUndefined();
    expect(chipTasks(f, true)).toEqual([]);
  });

  it("gives the chip both lists, in start order", () => {
    const shell = (seq: number, taskId: string, ts: string) =>
      mk(
        "task.started",
        { taskId, kind: "shell", background: true, output: true },
        { seq, turn: t, ts },
      );
    const f = foldGrown([
      ...running,
      shell(5, "late", "2026-11-26T12:00:09Z"),
      shell(6, "early", "2026-11-26T11:59:00Z"),
    ]);
    expect(chipTasks(f, false).map((x) => x.taskId)).toEqual([
      "early",
      "k",
      "late",
    ]);
    const ended = foldGrown([
      ...running,
      shell(5, "late", "2026-11-26T12:00:09Z"),
      turnEnded(6),
    ]);
    expect(ended.backgroundTasks).toHaveLength(1);
    expect(chipTasks(ended, false)).toBe(ended.backgroundTasks);
  });
});

// Bash mode: a command the owner ran (tool.started origin user), turnless.
describe("foldEvents with the owner's shell commands", () => {
  const t = "t-shell";
  const shell = (id: string, seq: number, command = "ls -la") =>
    mk(
      "tool.started",
      { toolId: id, name: "Bash", kind: "bash", command, origin: "user" },
      { seq },
    );

  it("carries the origin and keeps the command out of the running turn's group", () => {
    const f = foldGrown([
      mk("turn.started", { messageId: "m" }, { seq: 1, turn: t }),
      mk(
        "tool.started",
        { toolId: "a", name: "Read", kind: "read", path: "a.go" },
        { seq: 2, turn: t },
      ),
      shell("shell-r1", 3),
      mk(
        "tool.started",
        { toolId: "b", name: "Read", kind: "read", path: "b.go" },
        { seq: 4, turn: t },
      ),
    ]);
    const folds = f.items.filter((i) => i.type === "fold") as FoldItem[];
    expect(folds.map((g) => g.key)).toEqual([
      `turn:${t}`,
      "shell:shell-r1",
      `turn:${t}:2`,
    ]);
    // The agent's next call opens its turn's next group, below the command.
    expect(folds[0].rows.map((r) => r.key)).toEqual(["tool:a"]);
    expect(folds[2].rows.map((r) => r.key)).toEqual(["tool:b"]);
    expect(folds[1].rows).toHaveLength(1);
    expect(folds[1].rows[0]).toMatchObject({
      toolId: "shell-r1",
      origin: "user",
      command: "ls -la",
    });
    expect(folds[1].running).toBe(false);
    expect(f.shellRunning).toBe(true);
    // Not the turn's open tool: the working indicator shows the agent's.
    expect(f.openTool?.toolId).toBe("b");
  });

  it("keeps the order: the turn's rows after the command come below it", () => {
    const f = foldGrown([
      mk("turn.started", { messageId: "m" }, { seq: 1, turn: "t-1" }),
      mk(
        "tool.started",
        { toolId: "a", name: "Read", kind: "read", path: "a.go" },
        { seq: 2, turn: "t-1" },
      ),
      shell("shell-ls", 3, "ls"),
      mk(
        "tool.started",
        { toolId: "b", name: "Read", kind: "read", path: "b.go" },
        { seq: 4, turn: "t-1" },
      ),
      mk(
        "assistant.text",
        { blockId: "x", text: "Done." },
        { seq: 5, turn: "t-1" },
      ),
    ]);
    const order = f.items.map((i) =>
      i.type === "fold" ? i.rows.map((r) => r.key).join(",") : i.type,
    );
    expect(order).toEqual(["tool:a", "tool:shell-ls", "tool:b", "text"]);
    // The turn's clock moves to its latest group, below the command.
    const folds = f.items.filter((i) => i.type === "fold") as FoldItem[];
    expect(folds.map((g) => g.latest)).toEqual([false, false, true]);
  });

  it("gives each command its own group, apart from turnless agent rows", () => {
    const f = foldGrown([
      shell("shell-r1", 1),
      shell("shell-r2", 2, "pwd"),
      mk(
        "tool.started",
        { toolId: "a", name: "Bash", kind: "bash" },
        { seq: 3 },
      ),
    ]);
    const folds = f.items as FoldItem[];
    expect(folds.map((g) => g.rows.map((r) => r.key))).toEqual([
      ["tool:shell-r1"],
      ["tool:shell-r2"],
      ["tool:a"],
    ]);
  });

  it("says no command runs once each finished", () => {
    const f = foldGrown([
      shell("shell-r1", 1),
      mk(
        "tool.finished",
        { toolId: "shell-r1", status: "ok", result: { exitCode: 0 } },
        { seq: 2 },
      ),
    ]);
    expect(f.shellRunning).toBe(false);
    const row = (f.items[0] as FoldItem).rows[0] as ToolRow;
    expect(row.finished?.result?.exitCode).toBe(0);
  });

  it("keeps a command running while its leftovers run, until its final end", () => {
    const started = { ...shell("shell-d", 1, "npm run dev &"), cmd: "run-7" };
    const detached = foldGrown([
      started,
      mk(
        "tool.finished",
        {
          toolId: "shell-d",
          status: "ok",
          output: "a\n",
          result: { exitCode: 0 },
          detached: true,
        },
        { seq: 2 },
      ),
    ]);
    const row = (detached.items[0] as FoldItem).rows[0] as ToolRow;
    expect(row).toMatchObject({ runId: "run-7", detached: true });
    expect(row.finished?.output).toBe("a\n");
    // Not the composer's to stop: only the row's own stop ends leftovers.
    expect(detached.shellRunning).toBe(false);

    const final = foldGrown([
      started,
      mk(
        "tool.finished",
        {
          toolId: "shell-d",
          status: "ok",
          output: "a\n",
          result: { exitCode: 0 },
          detached: true,
        },
        { seq: 2 },
      ),
      mk(
        "tool.finished",
        {
          toolId: "shell-d",
          status: "interrupted",
          output: "a\nb\n",
          result: { exitCode: 0 },
        },
        { seq: 3 },
      ),
    ]);
    const done = (final.items[0] as FoldItem).rows[0] as ToolRow;
    expect(done.detached).toBeUndefined();
    expect(done.finished?.status).toBe("interrupted");
    expect(done.finished?.output).toBe("a\nb\n");
    expect(final.shellRunning).toBe(false);

    // The host gone killed the leftovers; output and exit code stay.
    const gone = hostGone(detached);
    const left = (gone.items[0] as FoldItem).rows[0] as ToolRow;
    expect(left.detached).toBeUndefined();
    expect(left.finished?.status).toBe("interrupted");
    expect(left.finished?.output).toBe("a\n");
    expect(gone.shellRunning).toBe(false);
  });

  it("ends a detached command's leftovers with its host", () => {
    const f = foldGrown([
      { ...shell("shell-d", 1, "npm run dev &"), cmd: "run-7" },
      mk(
        "tool.finished",
        {
          toolId: "shell-d",
          status: "ok",
          output: "a\n",
          result: { exitCode: 0 },
          detached: true,
        },
        { seq: 2 },
      ),
      shell("shell-r", 3, "sleep 60"),
      mk("session.resumed", { reason: "host_restart" }, { seq: 4 }),
    ]);
    const [d, r] = (f.items as FoldItem[])
      .filter((i) => i.type === "fold")
      .map((i) => i.rows[0] as ToolRow);
    expect(d.detached).toBeUndefined();
    expect(d.finished).toMatchObject({
      status: "interrupted",
      output: "a\n",
      result: { exitCode: 0 },
    });
    expect(r.finished?.status).toBe("interrupted");
    expect(f.shellRunning).toBe(false);
  });

  it("ends a running command with its host", () => {
    const events = [shell("shell-r1", 1)];
    const f = foldGrown([
      ...events,
      mk("session.resumed", { reason: "host_restart" }, { seq: 2 }),
    ]);
    expect(f.shellRunning).toBe(false);
    expect(((f.items[0] as FoldItem).rows[0] as ToolRow).finished?.status).toBe(
      "interrupted",
    );
    const gone = hostGone(foldGrown(events));
    expect(gone.shellRunning).toBe(false);
    expect(
      ((gone.items[0] as FoldItem).rows[0] as ToolRow).finished?.status,
    ).toBe("interrupted");
  });
});

describe("preview cards from the agent's text", () => {
  const S = "0123456789ab";
  const host = (port: number) => `https://preview-${S}-${port}.example.com`;
  const fold = (...texts: string[]) =>
    foldRaw(
      texts.map((text, i) =>
        mk("assistant.text", { blockId: `b${i}`, text }, { seq: i + 1 }),
      ),
    );

  it("puts a card below a text holding the session's addresses", () => {
    const folded = withPreviews(
      fold(
        `Running at ${host(5173)}/. Files:\n\n\`\`\`\n${host(0)}/web/docs/a.html\n${host(0)}/web/b%20c.html?x=1\n${host(0)}/web/docs/a.html\n\`\`\`\nAgain ${host(5173)}/x and ${host(5173)}/x`,
        "Nothing here: https://preview-ffffffffffff-3000.example.com/",
      ),
      S,
    );
    expect(folded.items.map((i) => i.type)).toEqual([
      "text",
      "preview",
      "text",
    ]);
    expect(folded.items[1]).toEqual({
      type: "preview",
      key: "preview:text:b0",
      // One entry per distinct address of a port, in order.
      ports: [
        { port: 5173, to: "/", url: `${host(5173)}/` },
        { port: 5173, to: "/x", url: `${host(5173)}/x` },
      ],
      files: [
        {
          label: "docs/a.html",
          to: "/web/docs/a.html",
          url: `${host(0)}/web/docs/a.html`,
        },
        {
          label: "web/b c.html",
          to: "/web/b%20c.html?x=1",
          url: `${host(0)}/web/b%20c.html?x=1`,
        },
      ],
    });
  });

  it("leaves a fold without addresses or short id as it is", () => {
    const folded = fold("plain text");
    expect(withPreviews(folded, S)).toBe(folded);
    const withUrl = fold(`${host(5173)}/`);
    expect(withPreviews(withUrl, "")).toBe(withUrl);
  });

  it("keeps a card's object while its text is unchanged", () => {
    const folded = fold(`${host(5173)}/`);
    expect(withPreviews(folded, S).items[1]).toBe(
      withPreviews(folded, S).items[1],
    );
  });

  it("lists the cards' files newest first, each once", () => {
    const folded = withPreviews(
      fold(
        `${host(0)}/r/a.html ${host(0)}/r/b.html`,
        `${host(0)}/r/c.html ${host(0)}/r/a.html`,
      ),
      S,
    );
    expect(previewFiles(folded.items).map((f) => f.path)).toEqual([
      "/r/c.html",
      "/r/a.html",
      "/r/b.html",
    ]);
  });
});

describe("foldEvents context window", () => {
  it("takes the last context.updated of the main conversation", () => {
    const f = foldGrown([
      mk("context.updated", { tokens: 1000, limit: 200000 }, { seq: 1 }),
      mk("context.updated", { tokens: 5000, limit: 200000 }, { seq: 2 }),
    ]);
    expect(f.context).toEqual({ tokens: 5000, limit: 200000 });
    expect(f.items).toEqual([]);
  });

  it("ignores a subagent's context.updated", () => {
    const f = foldGrown([
      mk("context.updated", { tokens: 1000, limit: 200000 }, { seq: 1 }),
      mk(
        "context.updated",
        { tokens: 9000, limit: 200000 },
        { seq: 2, parentTool: "toolu_sub" },
      ),
    ]);
    expect(f.context).toEqual({ tokens: 1000, limit: 200000 });
  });

  it("takes the context turn.ended reports", () => {
    const f = foldGrown([
      mk("context.updated", { tokens: 1000, limit: 200000 }, { seq: 1 }),
      mk("turn.started", { messageId: "m" }, { seq: 2, turn: "t" }),
      mk(
        "turn.ended",
        {
          outcome: "completed",
          durationMs: 10,
          context: { tokens: 3000, limit: 200000 },
        },
        { seq: 3, turn: "t" },
      ),
      mk("turn.started", { messageId: "n" }, { seq: 4, turn: "u" }),
      mk(
        "turn.ended",
        { outcome: "completed", durationMs: 10 },
        { seq: 5, turn: "u" },
      ),
    ]);
    expect(f.context).toEqual({ tokens: 3000, limit: 200000 });
    expect(foldEvents(stateOf([])).context).toBeUndefined();
  });
});

describe("background tasks", () => {
  const pt = (name: string, raw: object, seq: number, extra: object = {}) =>
    mk(
      "provider.passthrough",
      { provider: "claude", name, raw: { type: "system", ...raw } },
      { seq, turn: "t1", ...extra },
    );
  const turn = mk("turn.started", { messageId: "m" }, { seq: 1, turn: "t1" });
  const agent = (seq: number, raw: object = {}) =>
    pt(
      TASK_STARTED,
      {
        task_id: "k",
        description: "dig",
        task_type: "local_agent",
        is_backgrounded: true,
        ...raw,
      },
      seq,
    );

  it("lists a background shell until its notification", () => {
    const events = fixtureEvents("background/claude-bash.jsonl");
    const at = events.findIndex(
      (e) => e.kind === "provider.passthrough" && e.data.name === TASK_STARTED,
    );
    const f = foldGrown(events.slice(0, at + 1));
    expect(f.backgroundTasks).toHaveLength(1);
    expect(f.backgroundTasks[0]).toMatchObject({
      taskId: "b30guf4k9",
      rowKey: "tool:toolu_bg01",
      kind: "shell",
      label: "Run Vite dev server for harness",
      command: "npx vite --port 5199 --strictPort --host 127.0.0.1",
      startedAt: events[at].ts,
      hasOutput: true,
    });
    expect(foldGrown(events).backgroundTasks).toEqual([]);
  });

  it("names who started the open turn", () => {
    expect(foldGrown([turn]).turnOrigin).toBe("user");
    const cover = mk(
      "turn.started",
      { origin: "provider" },
      { seq: 1, turn: "t1" },
    );
    expect(foldGrown([cover]).turnOrigin).toBe("provider");
    const ended = foldGrown([
      cover,
      mk(
        "turn.ended",
        { outcome: "completed", durationMs: 5 },
        { seq: 2, turn: "t1" },
      ),
    ]);
    expect(ended.turnOpen).toBe(false);
    expect(ended.turnOrigin).toBeUndefined();
  });

  describe("names the message that started the open turn", () => {
    type Origin = "user" | "child_report" | "parent_session" | "peer_session";
    const user = (seq: number, origin?: Origin, turnId?: string) =>
      mk(
        "message.user",
        // origin left out: the contract's default, the owner.
        origin === undefined
          ? ({ messageId: `m${seq}`, text: "hi" } as never)
          : { messageId: `m${seq}`, text: "hi", origin },
        turnId === undefined ? { seq } : { seq, turn: turnId },
      );
    const started = (seq: number, id: string, origin?: "provider") =>
      mk("turn.started", origin === undefined ? {} : { origin }, {
        seq,
        turn: id,
      });
    const ended = (seq: number, id: string) =>
      mk(
        "turn.ended",
        { outcome: "completed", durationMs: 5 },
        { seq, turn: id },
      );

    it.each([
      ["the owner's", "user", "user"],
      ["a report", "child_report", "child_report"],
      ["a parent session's", "parent_session", "parent_session"],
      ["a peer's", "peer_session", "peer_session"],
      ["one without origin", undefined, "user"],
    ] as const)("%s", (_, origin, want) => {
      const f = foldGrown([user(1, origin), started(2, "t1")]);
      expect(f.turnFrom).toBe(want);
    });

    it("none in a turn the provider began", () => {
      const f = foldGrown([
        user(1, "user"),
        started(2, "t1"),
        ended(3, "t1"),
        started(4, "t2", "provider"),
      ]);
      expect(f.turnOrigin).toBe("provider");
      expect(f.turnFrom).toBeUndefined();
    });

    it("none once the turn ended, the next message's after", () => {
      const done = [user(1, "child_report"), started(2, "t1"), ended(3, "t1")];
      expect(foldGrown(done).turnFrom).toBeUndefined();
      expect(
        foldGrown([...done, user(4, "user"), started(5, "t2")]).turnFrom,
      ).toBe("user");
    });

    it("keeps it when a message is read inside the turn", () => {
      const owner = foldGrown([
        user(1, "user"),
        started(2, "t1"),
        user(3, "child_report", "t1"),
      ]);
      expect(owner.turnFrom).toBe("user");
      const report = foldGrown([
        user(1, "child_report"),
        started(2, "t1"),
        user(3, "user", "t1"),
      ]);
      expect(report.turnFrom).toBe("child_report");
    });

    it("the owner's for a steered message that came too late", () => {
      const f = foldGrown([
        user(1, "child_report"),
        started(2, "t1"),
        mk(
          "message.queued",
          { messageId: "s", text: "hi", origin: "user", steer: true },
          { seq: 3 },
        ),
        ended(4, "t1"),
        mk("message.dequeued", { messageId: "s", reason: "sent" }, { seq: 5 }),
        mk(
          "message.user",
          { messageId: "s", text: "hi", origin: "user" },
          { seq: 6, turn: "t2" },
        ),
        started(7, "t2"),
      ]);
      expect(f.turnOpen).toBe(true);
      expect(f.turnFrom).toBe("user");
    });

    it("none from a log without the turn's message", () => {
      const f = foldGrown([started(5, "t3")]);
      expect(f.turnOpen).toBe(true);
      expect(f.turnFrom).toBeUndefined();
    });
  });

  it("is filled while the turn is open", () => {
    const f = foldGrown([turn, agent(2)]);
    expect(f.turnOpen).toBe(true);
    expect(f.backgroundTasks).toEqual([
      {
        taskId: "k",
        rowKey: "task:k:2",
        kind: "agent",
        label: "dig",
        startedAt: TS,
        hasOutput: false,
      },
    ]);
  });

  it("shows a progress's last tool, summary and tool uses", () => {
    const progress = (seq: number, raw: object) =>
      pt(TASK_PROGRESS, { task_id: "k", ...raw }, seq);
    let f = foldGrown([
      turn,
      agent(2),
      progress(3, {
        last_tool_name: "Read",
        summary: "reading reader.go",
        usage: { tool_uses: 4 },
      }),
    ]);
    expect(f.backgroundTasks[0]).toMatchObject({
      activity: { tool: "Read", text: "reading reader.go" },
      toolUses: 4,
    });
    // A later progress replaces it.
    f = foldGrown([
      turn,
      agent(2),
      progress(3, { last_tool_name: "Read", summary: "reading reader.go" }),
      progress(4, { last_tool_name: "Grep" }),
    ]);
    expect(f.backgroundTasks[0].activity).toEqual({ tool: "Grep" });
    // A new start clears it.
    f = foldGrown([
      turn,
      agent(2),
      progress(3, { last_tool_name: "Read" }),
      agent(4),
    ]);
    expect(f.backgroundTasks[0].activity).toBeUndefined();
  });

  it("keeps the same list while nothing changes", () => {
    let s = stateOf([turn, agent(2)]);
    const a = foldEvents(s);
    s = reduceStream(s, {
      type: "event",
      event: mk(
        "assistant.text",
        { blockId: "b", text: "hi" },
        {
          seq: 3,
          turn: "t1",
        },
      ),
    });
    const b = foldEvents(s);
    expect(b.backgroundTasks).toBe(a.backgroundTasks);
  });

  it.each([
    ["ambient", { ambient: true }],
    ["skip_transcript", { skip_transcript: true }],
  ])("leaves out an %s task", (_, raw) => {
    expect(foldGrown([turn, agent(2, raw)]).backgroundTasks).toEqual([]);
  });

  it("lists a foreground task once a patch backgrounds it", () => {
    const fg = [turn, agent(2, { is_backgrounded: false })];
    expect(foldGrown(fg).backgroundTasks).toEqual([]);
    const f = foldGrown([
      ...fg,
      pt(TASK_UPDATED, { task_id: "k", patch: { is_backgrounded: true } }, 3),
    ]);
    expect(f.backgroundTasks.map((t) => t.taskId)).toEqual(["k"]);
  });

  it("does not bring back an ended task with a stale run", () => {
    const f = foldGrown([
      turn,
      agent(2, { run_id: "r2" }),
      pt(
        TASK_NOTIFICATION,
        { task_id: "k", run_id: "r2", status: "completed" },
        3,
      ),
      agent(4, { run_id: "r1" }),
    ]);
    expect(f.backgroundTasks).toEqual([]);
  });

  it("lists a workflow and a Monitor watch by their kind", () => {
    const f = foldGrown([
      turn,
      mk(
        "tool.started",
        {
          toolId: "mon",
          name: "Monitor",
          kind: "other",
          input: { command: "tail -f log" },
        },
        { seq: 2, turn: "t1" },
      ),
      pt(
        TASK_STARTED,
        {
          task_id: "m1",
          tool_use_id: "mon",
          task_type: "local_bash",
          is_backgrounded: true,
        },
        3,
        { parentTool: "mon" },
      ),
      pt(
        TASK_STARTED,
        {
          task_id: "w1",
          task_type: "local_workflow",
          workflow_name: "release",
        },
        4,
        { ts: "2026-11-26T12:00:01Z" },
      ),
    ]);
    expect(
      f.backgroundTasks.map((t) => [t.kind, t.label, t.command, t.hasOutput]),
    ).toEqual([
      ["monitor", "tail -f log", "tail -f log", true],
      ["workflow", "release", undefined, false],
    ]);
  });

  it("lists an OpenCode shell job until it ends", () => {
    const job = (name: string, raw: object, seq: number) =>
      mk(
        "provider.passthrough",
        { provider: "opencode", name, raw },
        { seq, turn: "t1" },
      );
    const head = [
      mk(
        "session.started",
        { provider: "opencode", model: "m", mode: "auto", cwd: "/w" },
        { seq: 1 },
      ),
      mk("turn.started", { messageId: "m" }, { seq: 2, turn: "t1" }),
      job(JOB_STARTED, { id: "sh_1", kind: "shell", title: "sleep 40" }, 3),
      job(JOB_STARTED, { id: "ag_1", kind: "subagent", title: "look" }, 4),
      job(JOB_STARTED, { id: "x_1", title: "other" }, 5),
    ];
    const f = foldGrown(head);
    expect(
      f.backgroundTasks.map((t) => [t.taskId, t.kind, t.hasOutput, t.label]),
    ).toEqual([
      ["sh_1", "shell", true, "sleep 40"],
      ["ag_1", "agent", false, "look"],
      ["x_1", "job", false, "other"],
    ]);
    expect(f.backgroundTasks[0].provider).toBe("opencode");
    const g = foldGrown([
      ...head,
      job(JOB_ENDED, { id: "sh_1", status: "completed" }, 6),
    ]);
    expect(g.backgroundTasks.map((t) => t.taskId)).toEqual(["ag_1", "x_1"]);
  });

  it("is empty once the host is gone", () => {
    const f = foldGrown([turn, agent(2)]);
    expect(f.backgroundTasks).toHaveLength(1);
    expect(hostGone(f).backgroundTasks).toEqual([]);
  });
});

// The typed task events (task.started, task.updated, task.ended): the same
// scenarios as the pass-throughs above, the same rows and list.
describe("typed task events", () => {
  const start = (
    taskId: string,
    data: Partial<TaskStarted>,
    extra: Parameters<typeof mk>[2] = {},
  ) =>
    mk(
      "task.started",
      { taskId, kind: "agent", background: false, output: false, ...data },
      extra,
    );
  const update = (
    taskId: string,
    data: Omit<TaskUpdated, "taskId">,
    extra: Parameters<typeof mk>[2] = {},
  ) => mk("task.updated", { taskId, ...data }, extra);
  const end = (
    taskId: string,
    status: TaskEnded["status"],
    data: Omit<TaskEnded, "taskId" | "status"> = {},
    extra: Parameters<typeof mk>[2] = {},
  ) => mk("task.ended", { taskId, status, ...data }, extra);
  const rowsOf = (f: ReturnType<typeof foldRaw>) =>
    f.items.flatMap((i) => (i.type === "fold" ? i.rows : []));
  const t = "t1";
  const turn = (id: string, seq: number) =>
    mk("turn.started", { messageId: `m-${id}` }, { seq, turn: id });
  const turnEnd = (id: string, seq: number) =>
    mk(
      "turn.ended",
      { outcome: "completed", durationMs: 5 },
      { seq, turn: id },
    );
  const call = (
    toolId: string,
    seq: number,
    data: { name?: string; kind?: ToolKind; command?: string } = {},
    turnId = t,
  ) =>
    mk(
      "tool.started",
      {
        toolId,
        name: data.name ?? "Agent",
        kind: data.kind ?? "subagent",
        description: "review",
        ...(data.command !== undefined && { command: data.command }),
      },
      { seq, turn: turnId },
    );
  const done = (toolId: string, seq: number, turnId: string = t) =>
    mk("tool.finished", { toolId, status: "ok" }, { seq, turn: turnId });

  describe("task bookends", () => {
    it("puts them on the row of the call that started the task", () => {
      const f = foldGrown([
        turn(t, 1),
        call("ag", 2),
        start(
          "k-ag",
          { title: "review" },
          { seq: 3, turn: t, parentTool: "ag" },
        ),
        end(
          "k-ag",
          "completed",
          { summary: "Task completed" },
          { seq: 4, turn: t, parentTool: "ag" },
        ),
      ]);
      expect(rowsOf(f).map((r) => r.key)).toEqual(["tool:ag"]);
      expect((rowsOf(f)[0] as ToolRow).task).toEqual({
        taskId: "k-ag",
        background: false,
        ambient: false,
        status: "completed",
        summary: "Task completed",
        startedAt: TS,
      });
    });

    it("ends a background task on its call's row in an earlier group", () => {
      const f = foldGrown([
        turn(t, 1),
        call("bg", 2, { name: "Bash", kind: "bash", command: "make watch" }),
        start(
          "k-bg",
          { kind: "shell", background: true, output: true },
          { seq: 3, turn: t, parentTool: "bg" },
        ),
        done("bg", 4),
        mk(
          "assistant.text",
          { blockId: "x:0", text: "Meanwhile" },
          {
            seq: 5,
            turn: t,
          },
        ),
        end("k-bg", "failed", {}, { seq: 6, parentTool: "bg" }),
      ]);
      expect(f.items.map((i) => i.key)).toEqual(["turn:t1", "text:x:0"]);
      const first = f.items[0] as FoldItem;
      expect(first.rows).toHaveLength(1);
      expect((first.rows[0] as ToolRow).task).toMatchObject({
        background: true,
        status: "failed",
      });
    });

    it.each([
      ["in its group", false],
      ["in an earlier group, keeping its background", true],
    ])("gives a task without a call a quiet row %s", (_, later) => {
      const f = foldGrown([
        turn(t, 1),
        start("w", { title: "watch", background: later }, { seq: 2, turn: t }),
        ...(later
          ? [
              mk(
                "assistant.text",
                { blockId: "x:0", text: "x" },
                { seq: 3, turn: t },
              ),
            ]
          : []),
        end("w", "stopped", {}, { seq: 4, turn: t }),
      ]);
      expect(rowsOf(f)).toEqual([
        {
          type: "task",
          key: "task:w:2",
          taskId: "w",
          description: "watch",
          background: later,
          ambient: false,
          status: "stopped",
          startedAt: TS,
          nested: false,
        },
      ]);
    });

    it("gives an end without any row one quiet row", () => {
      const f = foldGrown([
        turn(t, 1),
        end("z", "failed", {}, { seq: 2, turn: t }),
      ]);
      expect(rowsOf(f).map((r) => [r.key, (r as TaskRow).status])).toEqual([
        ["task:z:2", "failed"],
      ]);
    });

    it("applies updates to the task's row, never as a row", () => {
      const head = [
        turn(t, 1),
        call("ag", 2),
        start("k-ag", {}, { seq: 3, turn: t, parentTool: "ag" }),
        update("k-ag", { background: true }, { seq: 4, turn: t }),
        done("ag", 5),
      ];
      const f = foldGrown(head);
      expect(rowsOf(f).map((r) => r.key)).toEqual(["tool:ag"]);
      expect((rowsOf(f)[0] as ToolRow).task).toEqual({
        taskId: "k-ag",
        background: true,
        ambient: false,
        startedAt: TS,
      });
      const taskOf = (evs: TypedEvent[]) =>
        (rowsOf(foldGrown(evs))[0] as ToolRow).task;
      expect(
        taskOf([...head, update("k-ag", { state: "paused" }, { seq: 6 })])
          ?.status,
      ).toBe("paused");
      expect(
        taskOf([
          ...head,
          update("k-ag", { state: "paused" }, { seq: 6 }),
          update("k-ag", { state: "running" }, { seq: 7 }),
        ])?.status,
      ).toBeUndefined();
      expect(
        taskOf([
          ...head,
          update(
            "k-ag",
            { title: "dig deeper", summary: "half way" },
            {
              seq: 6,
            },
          ),
        ]),
      ).toMatchObject({ summary: "half way" });
      // An update of a task the fold never saw makes no row at all.
      const odd = foldGrown([
        ...head,
        update("unknown", { state: "running" }, { seq: 6, turn: t }),
      ]);
      expect(rowsOf(odd).map((r) => r.key)).toEqual(["tool:ag"]);
    });

    it("adds a later summary to an ended row without changing its end", () => {
      const f = foldGrown([
        turn(t, 1),
        start("w", { title: "watch", background: true }, { seq: 2, turn: t }),
        end("w", "completed", {}, { seq: 3, turn: t }),
        update(
          "w",
          {
            state: "running",
            summary: "all green",
            usage: { tokens: 1200 },
            background: false,
          },
          { seq: 4 },
        ),
      ]);
      expect(rowsOf(f)).toMatchObject([
        {
          key: "task:w:2",
          status: "completed",
          summary: "all green",
          usage: { tokens: 1200 },
          background: true,
        },
      ]);
      expect(f.backgroundTasks).toEqual([]);
    });

    it("marks ambient tasks, on a call's row and on their own", () => {
      const f = foldGrown([
        turn(t, 1),
        call("bg", 2, { name: "Bash", kind: "bash", command: "make watch" }),
        start(
          "k-bg",
          { kind: "shell", background: true, ambient: true },
          { seq: 3, turn: t, parentTool: "bg" },
        ),
        start("m", { title: "watch CI", ambient: true }, { seq: 4, turn: t }),
      ]);
      expect((rowsOf(f)[0] as ToolRow).task).toEqual({
        taskId: "k-bg",
        background: true,
        ambient: true,
        startedAt: TS,
      });
      expect(rowsOf(f)[1]).toMatchObject({ type: "task", ambient: true });
      expect(f.backgroundTasks).toEqual([]);
    });

    it("ends the thinking estimate with a new task row, not an ambient one", () => {
      const thinking = mk(
        "provider.passthrough",
        { provider: "claude", name: THINKING, raw: { estimated_tokens: 1 } },
        { seq: 2, turn: t },
      );
      expect(
        foldRaw([turn(t, 1), thinking, start("w", {}, { seq: 3, turn: t })])
          .thinking,
      ).toBeUndefined();
      expect(
        foldRaw([
          turn(t, 1),
          thinking,
          start("m", { ambient: true }, { seq: 3, turn: t }),
        ]).thinking,
      ).toEqual({});
    });

    it("folds a pass-through start and a typed end into one row", () => {
      const f = foldGrown([
        turn(t, 1),
        mk(
          "provider.passthrough",
          {
            provider: "claude",
            name: TASK_STARTED,
            raw: {
              type: "system",
              subtype: "task_started",
              task_id: "w",
              description: "watch",
              is_backgrounded: true,
            },
          },
          { seq: 2, turn: t },
        ),
        end("w", "completed", { summary: "done" }, { seq: 3, turn: t }),
      ]);
      expect(rowsOf(f)).toEqual([
        {
          type: "task",
          key: "task:w:2",
          taskId: "w",
          description: "watch",
          background: true,
          ambient: false,
          status: "completed",
          summary: "done",
          startedAt: TS,
          nested: false,
        },
      ]);
    });
  });

  describe("a task resumed in a later turn", () => {
    const head = [
      turn("t1", 1),
      start("w", { title: "watch", background: true }, { seq: 2, turn: "t1" }),
      update("w", { usage: { tokens: 5 } }, { seq: 3, turn: "t1" }),
      turnEnd("t1", 4),
      turn("t2", 5),
    ];

    it("ends the earlier row as continued below; the new row runs", () => {
      const f = foldGrown([...head, start("w", {}, { seq: 6, turn: "t2" })]);
      expect(f.items.map((i) => i.key)).toEqual(["turn:t1", "turn:t2"]);
      const [first, second] = f.items as FoldItem[];
      expect(first.rows[0]).toMatchObject({
        key: "task:w:2",
        status: "continued",
      });
      expect(second.rows[0]).toMatchObject({ key: "task:w:6" });
      expect((second.rows[0] as TaskRow).status).toBeUndefined();
    });

    it("goes on on the row it has when it says resumed", () => {
      const f = foldGrown([
        ...head.slice(0, 3),
        end("w", "completed", {}, { seq: 4, turn: "t1" }),
        turnEnd("t1", 5),
        turn("t2", 6),
        start(
          "w",
          { background: true, resumed: true },
          { seq: 7, turn: "t2", ts: "2026-11-26T12:05:00Z" },
        ),
      ]);
      // No row in the later turn: its group has nothing to show yet.
      expect(f.items.map((i) => i.key)).toEqual(["turn:t1"]);
      const rows = rowsOf(f);
      expect(rows).toHaveLength(1);
      expect(rows[0]).toMatchObject({
        key: "task:w:2",
        startedAt: "2026-11-26T12:05:00Z",
      });
      expect((rows[0] as TaskRow).status).toBeUndefined();
      // The new run counts from its own start.
      expect((rows[0] as TaskRow).usage).toBeUndefined();
      expect(f.lateWork).toBe(true);
    });

    it("ends the earlier call's row when a later call resumes the task", () => {
      const f = foldGrown([
        turn("t1", 1),
        call("a", 2, {}, "t1"),
        start(
          "k",
          { background: true },
          { seq: 3, turn: "t1", parentTool: "a" },
        ),
        done("a", 4, "t1"),
        turnEnd("t1", 5),
        turn("t2", 6),
        call("b", 7, {}, "t2"),
        start(
          "k",
          { background: true },
          { seq: 8, turn: "t2", parentTool: "b" },
        ),
        done("b", 9, "t2"),
        end("k", "completed", {}, { seq: 10, turn: "t2", parentTool: "b" }),
        turnEnd("t2", 11),
      ]);
      const [first, second] = f.items as FoldItem[];
      expect((first.rows[0] as ToolRow).task?.status).toBe("continued");
      expect((second.rows[0] as ToolRow).task?.status).toBe("completed");
      expect(f.lateWork).toBe(false);
    });
  });

  describe("work that runs after its turn ended", () => {
    const head = [
      turn(t, 1),
      call("ag", 2),
      start("k", { background: true }, { seq: 3, turn: t, parentTool: "ag" }),
      done("ag", 4),
      turnEnd(t, 5),
      mk(
        "tool.started",
        { toolId: "n", name: "Read", kind: "read", path: "deep.go" },
        { seq: 6, parentTool: "ag" },
      ),
    ];

    it("is late work until its task ends", () => {
      expect(foldGrown(head).lateWork).toBe(true);
      expect(
        foldGrown([
          ...head,
          end("k", "completed", {}, { seq: 7, parentTool: "ag" }),
        ]).lateWork,
      ).toBe(false);
    });

    it("is over with a new host", () => {
      const f = foldGrown([
        ...head,
        mk("session.resumed", { reason: "message" }, { seq: 7 }),
      ]);
      expect(f.lateWork).toBe(false);
      expect(((f.items[0] as FoldItem).rows[0] as ToolRow).task?.status).toBe(
        "stopped",
      );
    });
  });

  describe("OpenCode's background jobs", () => {
    const head = (parent?: string) => [
      turn(t, 1),
      call("call_1", 2, { name: "bash", kind: "bash", command: "sleep 40" }),
      done("call_1", 3),
      start(
        "sh_1",
        { kind: "shell", background: true, output: true, title: "sleep 40" },
        { seq: 4, turn: t, ...(parent && { parentTool: parent }) },
      ),
      turnEnd(t, 5),
    ];

    it("runs on the shell call's row and is late work after the turn", () => {
      const f = foldGrown(head("call_1"));
      expect(f.lateWork).toBe(true);
      const rows = (f.items[0] as FoldItem).rows;
      expect(rows.map((r) => r.key)).toEqual(["tool:call_1"]);
      expect((rows[0] as ToolRow).task).toEqual({
        taskId: "sh_1",
        background: true,
        ambient: false,
        startedAt: TS,
      });
      expect(f.backgroundTasks).toMatchObject([
        {
          taskId: "sh_1",
          kind: "shell",
          hasOutput: true,
        },
      ]);
    });

    it.each(["completed", "failed", "stopped"] as const)(
      "is over once the job ends %s",
      (status) => {
        const f = foldGrown([
          ...head("call_1"),
          end("sh_1", status, {}, { seq: 6, parentTool: "call_1" }),
        ]);
        expect(f.lateWork).toBe(false);
        const row = (f.items[0] as FoldItem).rows[0] as ToolRow;
        expect(row.task?.status).toBe(status);
      },
    );

    it("gets a task row of its own without its call", () => {
      const f = foldGrown(head());
      const rows = (f.items[0] as FoldItem).rows;
      expect(rows.map((r) => r.key)).toEqual(["tool:call_1", "task:sh_1:4"]);
      expect(rows[1]).toMatchObject({
        type: "task",
        description: "sleep 40",
        background: true,
      });
    });

    it.each([
      ["its call's row", "call_1", "tool:call_1"],
      ["its own row", undefined, "task:sh_1:4"],
    ])(
      "runs again on %s when a new host reports it resumed",
      (_, parent, key) => {
        const resumed = mk(
          "session.resumed",
          { reason: "message" },
          { seq: 6 },
        );
        const again = start(
          "sh_1",
          {
            kind: "shell",
            background: true,
            output: true,
            title: "sleep 40",
            resumed: true,
          },
          { seq: 7 },
        );
        const status = (f: ReturnType<typeof foldGrown>) => {
          const row = (f.items[0] as FoldItem).rows.find((r) => r.key === key);
          return row?.type === "tool"
            ? row.task?.status
            : (row as TaskRow).status;
        };
        let f = foldGrown([...head(parent), resumed]);
        expect(status(f)).toBe("stopped");
        f = foldGrown([...head(parent), resumed, again]);
        const keys = rowsOf(f).map((r) => r.key);
        expect(keys.filter((k) => k.includes("sh_1") || k === key)).toEqual([
          key,
        ]);
        expect(status(f)).toBeUndefined();
        expect(f.lateWork).toBe(true);
        f = foldGrown([
          ...head(parent),
          resumed,
          again,
          end("sh_1", "failed", {}, { seq: 8 }),
        ]);
        expect(status(f)).toBe("failed");
        expect(f.lateWork).toBe(false);
      },
    );

    it.each([
      ["its call's row", "call_1", "tool:call_1"],
      ["its own row", undefined, "task:sh_1:4"],
    ])(
      "runs again on %s when a new host reports it running without a call",
      (_, parent, key) => {
        const resumed = mk(
          "session.resumed",
          { reason: "message" },
          { seq: 6 },
        );
        // The new host's table knows no earlier run: a plain start.
        const again = start(
          "sh_1",
          { kind: "shell", background: true, output: true, title: "sleep 40" },
          { seq: 7 },
        );
        const f = foldGrown([...head(parent), resumed, again]);
        const keys = rowsOf(f).map((r) => r.key);
        expect(keys.filter((k) => k.includes("sh_1") || k === key)).toEqual([
          key,
        ]);
        const row = rowsOf(f).find((r) => r.key === key);
        expect(
          row?.type === "tool" ? row.task?.status : (row as TaskRow).status,
        ).toBeUndefined();
        expect(f.lateWork).toBe(true);
        expect(f.backgroundTasks.map((x) => x.taskId)).toEqual(["sh_1"]);
      },
    );

    describe("a subagent's own shell under the subagent's call", () => {
      const events = [
        turn(t, 1),
        call("sub", 2),
        start(
          "ses_c",
          { kind: "agent", background: true, title: "look around" },
          { seq: 3, turn: t, parentTool: "sub" },
        ),
        start(
          "sh_c",
          { kind: "shell", background: true, output: true, noStop: true },
          { seq: 4, turn: t, parentTool: "sub" },
        ),
        turnEnd(t, 5),
      ];
      const shellRow = (f: ReturnType<typeof foldGrown>) =>
        rowsOf(f).find((r) => r.key === "task:sh_c:4") as TaskRow;
      const subRow = (f: ReturnType<typeof foldGrown>) =>
        rowsOf(f).find((r) => r.key === "tool:sub") as ToolRow;

      it("gets a row of its own, nested under the call", () => {
        const f = foldGrown(events);
        expect(rowsOf(f).map((r) => r.key)).toEqual([
          "tool:sub",
          "task:sh_c:4",
        ]);
        expect(subRow(f).task?.taskId).toBe("ses_c");
        expect(subRow(f).task?.noStop).toBeUndefined();
        expect(shellRow(f)).toMatchObject({
          type: "task",
          taskId: "sh_c",
          nested: true,
          noStop: true,
        });
        expect(
          f.backgroundTasks.map((x) => [x.taskId, x.kind, x.noStop]),
        ).toEqual([
          ["ses_c", "agent", undefined],
          ["sh_c", "shell", true],
        ]);
      });

      it("leaves the shell running when the subagent ends", () => {
        const f = foldGrown([
          ...events,
          end("ses_c", "completed", {}, { seq: 6, parentTool: "sub" }),
        ]);
        expect(subRow(f).task?.status).toBe("completed");
        expect(shellRow(f).status).toBeUndefined();
        expect(f.backgroundTasks.map((x) => x.taskId)).toEqual(["sh_c"]);
        expect(f.lateWork).toBe(true);
      });

      it("leaves the subagent's row alone when the shell ends", () => {
        const before = foldGrown(events);
        const f = foldGrown([
          ...events,
          update("sh_c", { title: "sleep 300" }, { seq: 6, parentTool: "sub" }),
          end("sh_c", "failed", {}, { seq: 7, parentTool: "sub" }),
        ]);
        expect(subRow(f).task).toEqual(subRow(before).task);
        expect(shellRow(f).status).toBe("failed");
        expect(shellRow(f).description).toBe("sleep 300");
        expect(f.backgroundTasks.map((x) => x.taskId)).toEqual(["ses_c"]);
      });
    });

    it("is no raw row besides its task row", () => {
      const f = foldGrown([
        ...head("call_1"),
        update("sh_1", { activity: { text: "x" } }, { seq: 6 }),
        end("sh_1", "completed", {}, { seq: 7, parentTool: "call_1" }),
        update("nope", { summary: "x" }, { seq: 8 }),
        end("gone", "completed", {}, { seq: 9 }),
      ]);
      expect(rowsOf(f).filter((r) => r.type === "raw")).toEqual([]);
    });
  });

  describe("background tasks", () => {
    const agent = (seq: number, data: Partial<TaskStarted> = {}) =>
      start(
        "k",
        { title: "dig", kind: "agent", background: true, ...data },
        { seq, turn: t },
      );

    it("is filled while the turn is open", () => {
      const f = foldGrown([turn(t, 1), agent(2)]);
      expect(f.backgroundTasks).toEqual([
        {
          taskId: "k",
          rowKey: "task:k:2",
          kind: "agent",
          label: "dig",
          startedAt: TS,
          hasOutput: false,
        },
      ]);
    });

    it("shows an update's activity and tool uses; a new start clears them", () => {
      let f = foldGrown([
        turn(t, 1),
        agent(2),
        update(
          "k",
          {
            activity: { tool: "Read", text: "reading reader.go" },
            usage: { toolUses: 4 },
          },
          { seq: 3 },
        ),
      ]);
      expect(f.backgroundTasks[0]).toMatchObject({
        activity: { tool: "Read", text: "reading reader.go" },
        toolUses: 4,
      });
      f = foldGrown([
        turn(t, 1),
        agent(2),
        update("k", { activity: { tool: "Read" } }, { seq: 3 }),
        agent(4),
      ]);
      expect(f.backgroundTasks[0].activity).toBeUndefined();
    });

    it("leaves out an ambient task", () => {
      expect(
        foldGrown([turn(t, 1), agent(2, { ambient: true })]).backgroundTasks,
      ).toEqual([]);
    });

    it("drops a task an update turns ambient; its row stays, quiet", () => {
      const events = [
        turn(t, 1),
        agent(2),
        turnEnd(t, 3),
        update("k", { ambient: true }, { seq: 4 }),
      ];
      const f = foldGrown(events);
      expect(f.backgroundTasks).toEqual([]);
      expect(f.lateWork).toBe(false);
      expect(rowsOf(f)).toMatchObject([
        { type: "task", taskId: "k", ambient: true },
      ]);
      // A later change does not bring it back.
      const g = foldGrown([
        ...events,
        update("k", { activity: { tool: "Read" } }, { seq: 5 }),
        end("k", "completed", {}, { seq: 6 }),
      ]);
      expect(g.backgroundTasks).toEqual([]);
      expect(rowsOf(g)).toMatchObject([{ ambient: true, status: "completed" }]);
      // Learned only after the end: quiet too, the end stays.
      const h = foldGrown([
        turn(t, 1),
        agent(2),
        end("k", "failed", {}, { seq: 3 }),
        update("k", { ambient: true }, { seq: 4 }),
      ]);
      expect(rowsOf(h)).toMatchObject([{ ambient: true, status: "failed" }]);
    });

    it("lists a foreground task once an update backgrounds it", () => {
      const fg = [turn(t, 1), agent(2, { background: false })];
      expect(foldGrown(fg).backgroundTasks).toEqual([]);
      const f = foldGrown([
        ...fg,
        update("k", { background: true }, { seq: 3 }),
      ]);
      expect(f.backgroundTasks.map((x) => x.taskId)).toEqual(["k"]);
    });

    it("lists each kind as it came, the output as it says", () => {
      const at = (s: number) => `2026-11-26T12:00:0${s}Z`;
      const f = foldGrown([
        turn(t, 1),
        mk(
          "tool.started",
          {
            toolId: "mon",
            name: "Monitor",
            kind: "other",
            input: { command: "tail -f log" },
          },
          { seq: 2, turn: t },
        ),
        start(
          "m1",
          { kind: "monitor", background: true, output: true },
          { seq: 3, turn: t, parentTool: "mon", ts: at(1) },
        ),
        start(
          "w1",
          { kind: "workflow", background: true, name: "release" },
          { seq: 4, turn: t, ts: at(2) },
        ),
        start(
          "a1",
          { kind: "agent", background: true, title: "look", output: true },
          { seq: 5, turn: t, ts: at(3) },
        ),
        start(
          "j1",
          { kind: "job", background: true, title: "other" },
          { seq: 6, turn: t, ts: at(4) },
        ),
        start(
          "s1",
          { kind: "shell", background: true, title: "sleep 40" },
          { seq: 7, turn: t, ts: at(5) },
        ),
      ]);
      expect(
        f.backgroundTasks.map((x) => [x.kind, x.label, x.hasOutput]),
      ).toEqual([
        ["monitor", "tail -f log", true],
        ["workflow", "release", false],
        ["agent", "look", true],
        ["job", "other", false],
        ["shell", "sleep 40", false],
      ]);
    });

    it("shows a workflow as a workflow, with its name and usage", () => {
      const f = foldGrown([
        turn(t, 1),
        start(
          "w1",
          { kind: "workflow", background: true, name: "release" },
          { seq: 2, turn: t },
        ),
        update("w1", { usage: { tokens: 43600, toolUses: 3 } }, { seq: 3 }),
      ]);
      const row = rowsOf(f)[0] as TaskRow;
      expect(isWorkflow(row)).toBe(true);
      expect(row).toMatchObject({
        taskType: WORKFLOW_TASK,
        workflowName: "release",
        usage: { tokens: 43600, toolUses: 3 },
      });
      expect(f.backgroundTasks[0]).toMatchObject({
        kind: "workflow",
        label: "release",
        toolUses: 3,
      });
    });

    it("carries noStop on the row and in the list", () => {
      const f = foldGrown([
        turn(t, 1),
        call("ag", 2),
        start(
          "k",
          { kind: "shell", background: true, noStop: true },
          { seq: 3, turn: t, parentTool: "ag" },
        ),
      ]);
      expect((rowsOf(f)[0] as ToolRow).task?.noStop).toBe(true);
      expect(f.backgroundTasks.map((x) => [x.taskId, x.noStop])).toEqual([
        ["k", true],
      ]);
      const g = foldGrown([
        turn(t, 1),
        start("k", { background: true, noStop: true }, { seq: 2, turn: t }),
        start("q", { background: true, title: "free" }, { seq: 3, turn: t }),
      ]);
      expect(g.backgroundTasks.map((x) => [x.taskId, x.noStop])).toEqual([
        ["k", true],
        ["q", undefined],
      ]);
      expect((rowsOf(g)[1] as TaskRow).noStop).toBeUndefined();
    });

    it("is empty once the host is gone", () => {
      const f = foldGrown([turn(t, 1), agent(2)]);
      expect(f.backgroundTasks).toHaveLength(1);
      expect(hostGone(f).backgroundTasks).toEqual([]);
    });
  });
});
