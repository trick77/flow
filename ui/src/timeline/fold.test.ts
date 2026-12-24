import type {
  TaskEnded,
  TaskStarted,
  TaskUpdated,
  ToolKind,
  TypedEvent,
} from "../contract/events.gen";
import { fixtureEvents, mk } from "../test/flowEvents";
import {
  foldEvents,
  type Folded,
  type FoldItem,
  hostGone,
  type PermissionItem,
  type PlanItem,
  type QuestionItem,
  type ResultItem,
  TASK_NOTIFICATION,
  TASK_PROGRESS,
  TASK_STARTED,
  type TaskRow,
  THINKING_TOKENS as THINKING,
  type TimelineItem,
  type ToolRow,
  previewFiles,
  withPreviews,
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
});

describe("foldEvents edge cases", () => {
  describe("rate limit warnings", () => {
    const warn = (utilization?: string) => ({
      code: "rate_limit_warning",
      level: "warning" as const,
      params: {
        rateLimitType: "seven_day",
        resetsAt: "1796986800",
        ...(utilization === undefined ? {} : { utilization }),
      },
    });
    // The seqs of the notices shown; the first notice has seq 1.
    const used = (...values: string[]) =>
      foldGrown(
        values.map((u, i) => mk("notice", warn(u), { seq: i + 1 })),
      ).items.map((i) => Number(i.key.replace("notice:", "")));

    it("shows the first, then one at 90% and one at 95%", () => {
      expect(used("0.76", "0.77", "0.89")).toEqual([1]);
      expect(
        used("0.76", "0.77", "0.89", "0.90", "0.93", "0.95", "0.99"),
      ).toEqual([1, 4, 6]);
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
      { type: "text", key: "text:b1", text: "a", live: false, seq: 1, ts: TS },
      { type: "text", key: "text:b2", text: "typing", live: true, seq: 1 },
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

  it("closes requests that were resolved", () => {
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
    expect(cut.pendingQuestion).toBeDefined();
    const cutItems = cut.items.filter(
      (i) => i.type === "question" || i.type === "plan",
    );
    // Both outlive their turn: the answer starts the session again.
    expect(cutItems.map((i) => [i.type, i.open, i.resolved])).toEqual([
      ["question", true, undefined],
      ["plan", true, undefined],
    ]);
  });

  it("closes a permission only by its resolution, turn ended or not", () => {
    const perm = {
      requestId: "r1",
      tool: "Bash",
      kind: "command",
      mode: "auto",
      canAlwaysAllow: false,
    } as const;
    const cut = foldRaw([
      turn("t1", 1),
      mk("permission.requested", perm, { seq: 2, turn: "t1" }),
      end("t1", 3),
    ]);
    expect(cut.items.find((i) => i.type === "permission")).not.toHaveProperty(
      "decision",
    );
  });

  describe("a plan whose turn ended without a resolution", () => {
    const planOf = (f: Folded) =>
      f.items.find((i) => i.type === "plan") as PlanItem;
    const said = (messageId: string, text: string, seq: number) =>
      mk("message.user", { messageId, text, origin: "user" }, { seq });
    const stopped = [
      said("m-t1", "Plan it", 1),
      turn("t1", 2),
      mk("plan.proposed", plan, { seq: 3, turn: "t1" }),
      end("t1", 4),
    ];

    it.each(["interrupted", "lost"] as const)(
      "stays open after a turn that ended %s",
      (outcome) => {
        const f = foldGrown([
          ...stopped.slice(0, 3),
          mk("turn.ended", { outcome, durationMs: 5 }, { seq: 4, turn: "t1" }),
        ]);
        expect(planOf(f)).toMatchObject({ open: true });
        expect(planOf(f).resolved).toBeUndefined();
        expect(f.turnOpen).toBe(false);
      },
    );

    it("closes when a later turn starts with no resolution (an old log)", () => {
      let s = stateOf(stopped);
      const before = planOf(foldEvents(s));
      expect(before.open).toBe(true);
      s = reduceStream(s, {
        type: "event",
        event: said("m-t2", "resume", 5),
      });
      // The message alone closes nothing: the host says expired, or a turn
      // starts.
      expect(planOf(foldEvents(s))).toBe(before);
      s = reduceStream(s, { type: "event", event: turn("t2", 6) });
      const after = planOf(foldEvents(s));
      expect(after).not.toBe(before);
      expect(after).toMatchObject({ open: false });
      expect(after.resolved).toBeUndefined();
      // Closed stays closed, whatever follows.
      s = reduceStream(s, { type: "event", event: end("t2", 7) });
      expect(planOf(foldEvents(s)).open).toBe(false);
      foldGrown([...stopped, turn("t2", 6), end("t2", 7)]);
    });

    it("stays open when its own turn's start is written again", () => {
      const f = foldGrown([
        turn("t1", 1),
        mk("plan.proposed", plan, { seq: 2, turn: "t1" }),
        turn("t1", 3),
      ]);
      expect(planOf(f).open).toBe(true);
    });

    it("closes on the host's expired before the next turn", () => {
      const f = foldGrown([
        ...stopped,
        mk(
          "plan.resolved",
          { requestId: "p1", decision: "expired" },
          { seq: 5 },
        ),
        said("m-t2", "resume", 6),
        turn("t2", 7),
      ]);
      expect(planOf(f)).toMatchObject({
        open: false,
        resolved: { decision: "expired" },
      });
    });

    it("is never open when logged after another turn began", () => {
      const f = foldRaw([
        turn("t1", 1),
        end("t1", 2),
        turn("t2", 3),
        mk("plan.proposed", plan, { seq: 4, turn: "t1" }),
      ]);
      expect(planOf(f).open).toBe(false);
    });

    it.each([
      [
        "approve",
        { requestId: "p1", decision: "approved", mode: "auto" },
        "The owner approved the plan. Implement it.",
      ],
      [
        "keep planning",
        { requestId: "p1", decision: "rejected", feedback: "smaller" },
        "The owner sent the plan back: smaller",
      ],
    ] as const)(
      "shows a late %s on the card, Flow's line to the agent nowhere",
      (_, resolved, text) => {
        const f = foldGrown([
          ...stopped,
          mk("plan.resolved", resolved, { seq: 5 }),
          mk(
            "message.user",
            { messageId: "m-r", text, origin: "plan_reply" },
            { seq: 6 },
          ),
          turn("t2", 7),
          mk(
            "tool.started",
            { toolId: "x", name: "Edit", kind: "edit" },
            { seq: 8, turn: "t2" },
          ),
        ]);
        expect(planOf(f)).toMatchObject({
          open: false,
          resolved: { decision: resolved.decision },
        });
        // One bubble: the owner's. The reply makes none, and no card: the
        // ended turn's clock and the new turn's group follow the plan.
        expect(f.items.map((i) => i.key)).toEqual([
          "msg:m-t1:1",
          "plan:p1",
          "turn:t1",
          "turn:t2",
        ]);
        expect(JSON.stringify(f.items)).not.toContain(text);
        // The turn it starts is named by its origin: the composer steers
        // into it like into the owner's.
        expect(f.turnFrom).toBe("plan_reply");
      },
    );

    it("drops a queued reply once it is delivered", () => {
      const f = foldRaw([
        ...stopped,
        mk(
          "message.queued",
          { messageId: "m-r", text: "approved", origin: "plan_reply" },
          { seq: 5 },
        ),
        mk(
          "message.user",
          { messageId: "m-r", text: "approved", origin: "plan_reply" },
          { seq: 6 },
        ),
      ]);
      expect(f.queue).toEqual([]);
      expect(f.items.filter((i) => i.type === "user")).toHaveLength(1);
    });
  });

  describe("a question whose turn ended without a resolution", () => {
    const questionOf = (f: Folded) =>
      f.items.find((i) => i.type === "question") as QuestionItem;
    const said = (messageId: string, text: string, seq: number) =>
      mk("message.user", { messageId, text, origin: "user" }, { seq });
    const stopped = [
      said("m-t1", "Ask it", 1),
      turn("t1", 2),
      mk("question.asked", question, { seq: 3, turn: "t1" }),
      end("t1", 4),
    ];

    it.each(["interrupted", "lost"] as const)(
      "stays open after a turn that ended %s",
      (outcome) => {
        const f = foldGrown([
          ...stopped.slice(0, 3),
          mk("turn.ended", { outcome, durationMs: 5 }, { seq: 4, turn: "t1" }),
        ]);
        expect(questionOf(f)).toMatchObject({ open: true });
        expect(questionOf(f).resolved).toBeUndefined();
        expect(f.turnOpen).toBe(false);
      },
    );

    it("stays the pending question after the turn ended", () => {
      const f = foldGrown(stopped);
      expect(questionOf(f)).toMatchObject({ open: true });
      expect(f.pendingQuestion).toMatchObject({ open: true });
    });

    it("closes when a later turn starts with no resolution (an old log)", () => {
      let s = stateOf(stopped);
      const before = questionOf(foldEvents(s));
      expect(before.open).toBe(true);
      s = reduceStream(s, {
        type: "event",
        event: said("m-t2", "resume", 5),
      });
      // The message alone closes nothing: the host says expired, or a turn
      // starts.
      expect(questionOf(foldEvents(s))).toBe(before);
      s = reduceStream(s, { type: "event", event: turn("t2", 6) });
      const after = questionOf(foldEvents(s));
      expect(after).not.toBe(before);
      expect(after).toMatchObject({ open: false });
      expect(after.resolved).toBeUndefined();
      // Closed stays closed, whatever follows.
      s = reduceStream(s, { type: "event", event: end("t2", 7) });
      expect(questionOf(foldEvents(s)).open).toBe(false);
      foldGrown([...stopped, turn("t2", 6), end("t2", 7)]);
    });

    it("stays open when its own turn's start is written again", () => {
      const f = foldGrown([
        turn("t1", 1),
        mk("question.asked", question, { seq: 2, turn: "t1" }),
        turn("t1", 3),
      ]);
      expect(questionOf(f).open).toBe(true);
    });

    it("closes on the host's expired before the next turn", () => {
      const f = foldGrown([
        ...stopped,
        mk(
          "question.resolved",
          { requestId: "q1", outcome: "expired" },
          { seq: 5 },
        ),
        said("m-t2", "resume", 6),
        turn("t2", 7),
      ]);
      expect(questionOf(f)).toMatchObject({
        open: false,
        resolved: { outcome: "expired" },
      });
    });

    it("is never open when logged after another turn began", () => {
      const f = foldRaw([
        turn("t1", 1),
        end("t1", 2),
        turn("t2", 3),
        mk("question.asked", question, { seq: 4, turn: "t1" }),
      ]);
      expect(questionOf(f).open).toBe(false);
    });

    it.each([
      [
        "answer",
        {
          requestId: "q1",
          outcome: "answered",
          text: "Key on the tree",
        },
        "The owner answered the question: Key on the tree",
      ],
      [
        "decline",
        { requestId: "q1", outcome: "declined" },
        "The owner declined the question. Continue without it.",
      ],
    ] as const)(
      "shows a late %s on the card, Flow's line to the agent nowhere",
      (_, resolved, text) => {
        const f = foldGrown([
          ...stopped,
          mk("question.resolved", resolved, { seq: 5 }),
          mk(
            "message.user",
            { messageId: "m-r", text, origin: "question_reply" },
            { seq: 6 },
          ),
          turn("t2", 7),
          mk(
            "tool.started",
            { toolId: "x", name: "Edit", kind: "edit" },
            { seq: 8, turn: "t2" },
          ),
        ]);
        expect(questionOf(f)).toMatchObject({
          open: false,
          resolved: { outcome: resolved.outcome },
        });
        // One bubble: the owner's. The reply makes none, and no card: the
        // ended turn's clock and the new turn's group follow the question.
        expect(f.items.map((i) => i.key)).toEqual([
          "msg:m-t1:1",
          "question:q1",
          "turn:t1",
          "turn:t2",
        ]);
        expect(JSON.stringify(f.items)).not.toContain(text);
        // The turn it starts is named by its origin: the composer steers
        // into it like into the owner's.
        expect(f.turnFrom).toBe("question_reply");
      },
    );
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

    // A revision's approved spec carries its title and version, no text.
    const revised = foldRaw([
      mk(
        "message.queued",
        {
          messageId: "revision-r1-1",
          text: "",
          origin: "user",
          spec: {
            sessionId: "r1",
            title: "Rate limits",
            version: 4,
            plan: "p",
            revision: "approved",
          },
        },
        { seq: 1 },
      ),
    ]);
    expect(revised.queue[0].revision).toEqual({
      title: "Rate limits",
      version: 4,
    });
  });
});

describe("foldEvents on a first message from a spec", () => {
  it("carries the spec on the message, none on a later one", () => {
    const spec = {
      sessionId: "sp1",
      title: "Rate limits",
      version: 2,
      plan: "Do it",
    };
    const f = foldRaw([
      mk(
        "message.user",
        { messageId: "m1", text: "Go", origin: "user", spec },
        { seq: 1 },
      ),
      mk(
        "message.user",
        { messageId: "m2", text: "More", origin: "user" },
        { seq: 2 },
      ),
    ]);
    const users = f.items.filter((i) => i.type === "user");
    expect(users).toHaveLength(2);
    expect(users[0]).toMatchObject({ text: "Go", spec });
    expect(users[1]).not.toHaveProperty("spec");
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
  const read = [
    mk(
      "message.user",
      { messageId: "m1", text: "Go", origin: "user" },
      { seq: 1 },
    ),
    mk("turn.started", { messageId: "m1" }, { seq: 2, turn: t }),
    step("a", 3),
    mk(
      "message.queued",
      { ...message, origin: "user", steer: true },
      { seq: 4, turn: t },
    ),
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
    expect(
      folds.filter((g) => g.latest && g.durationMs === 5000).map((g) => g.key),
    ).toEqual(["turn:t:2"]);
  });
});

describe("foldEvents on started sessions", () => {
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
    const f = foldGrown([
      mk(
        "child.started",
        {
          session: "c1",
          title: "Update loom",
          repos: ["dev/loom"],
          mode: "auto",
        },
        { seq: 1, turn: "t1" },
      ),
      reported(2, "c1", "All green."),
    ]);
    expect(f.items).toEqual([
      {
        type: "child-started",
        key: "child-started:1",
        session: "c1",
        title: "Update loom",
        repos: ["dev/loom"],
        mode: "auto",
        seq: 1,
      },
      {
        type: "child-reported",
        key: "child-reported:2",
        session: "c1",
        title: "Title c1",
        outcome: "done",
        summary: "All green.",
        seq: 2,
      },
    ]);
  });

  it("carries the kind of a handed-over session, none without", () => {
    const f = foldRaw([
      mk(
        "child.started",
        {
          session: "c1",
          title: "Spec",
          repos: [],
          mode: "plan",
          kind: "spec",
        },
        { seq: 1 },
      ),
      mk(
        "child.started",
        { session: "c2", title: "Build", repos: [], mode: "auto" },
        { seq: 2 },
      ),
    ]);
    expect(f.items[0]).toMatchObject({ type: "child-started", kind: "spec" });
    expect(f.items[1]).toMatchObject({ type: "child-started", session: "c2" });
    expect(f.items[1]).not.toHaveProperty("kind");
  });

  it("keeps the source session of a handed-over message", () => {
    const f = foldRaw([
      mk(
        "message.user",
        {
          messageId: "m1",
          text: "Continue",
          origin: "handoff",
          fromSession: "src1",
        },
        { seq: 1 },
      ),
    ]);
    expect(f.items).toHaveLength(1);
    expect(f.items[0]).toMatchObject({
      type: "user",
      origin: "handoff",
      fromSession: "src1",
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

  describe("task bookends", () => {
    const task = (name: string, raw: object, seq: number) =>
      mk(
        "provider.passthrough",
        { provider: "claude", name, raw: { type: "system", ...raw } },
        { seq, turn: t },
      );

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
});

describe("the time under a turn's last answer", () => {
  const at = (s: number) => `2026-11-26T12:00:${String(s).padStart(2, "0")}Z`;
  const text = (id: string, seq: number, turn?: string, extra = {}) =>
    mk(
      "assistant.text",
      { blockId: id, text: id },
      { seq, turn, ts: at(seq), ...extra },
    );
  const tool = (id: string, seq: number, turn: string) =>
    mk(
      "tool.started",
      { toolId: id, name: "Read", kind: "read", path: `${id}.go` },
      { seq, turn },
    );
  const start = (turn: string | undefined, seq: number) =>
    mk("turn.started", { messageId: `m${seq}` }, { seq, turn });
  const end = (turn: string | undefined, seq: number) =>
    mk("turn.ended", { outcome: "completed", durationMs: 5 }, { seq, turn });
  const marked = (f: Folded) =>
    f.items.flatMap((i) =>
      i.type === "text" && i.endsTurn ? [`${i.key}@${i.ts}`] : [],
    );

  const turn = [
    start("t", 1),
    text("a", 2, "t"),
    tool("x", 3, "t"),
    text("b", 4, "t"),
    // A subagent's text is a note on its row, never the answer.
    text("sub", 5, "t", { parentTool: "x" }),
    tool("y", 6, "t"),
    text("c", 7, "t"),
  ];

  it("marks only the last answer, once the turn ended", () => {
    expect(marked(foldGrown(turn))).toEqual([]);
    const f = foldGrown([
      ...turn,
      end("t", 8),
      start("u", 9),
      text("d", 10, "u"),
      text("e", 11, "u"),
      end("u", 12),
    ]);
    expect(marked(f)).toEqual([`text:c@${at(7)}`, `text:e@${at(11)}`]);
  });

  it("keeps the mark on a last block whose text was replaced", () => {
    const f = foldGrown([
      ...turn,
      mk(
        "assistant.text",
        { blockId: "c", text: "c, again" },
        { seq: 8, turn: "t", ts: at(8) },
      ),
      end("t", 9),
    ]);
    expect(marked(f)).toEqual([`text:c@${at(7)}`]);
  });

  it("hands out a new item when the turn ends, the old snapshot as it was", () => {
    const before = stateOf(turn);
    const running = foldEvents(before);
    const last = running.items.find((i) => i.key === "text:c");
    expect(last).toBeDefined();
    const ended = foldEvents(
      reduceStream(before, { type: "event", event: end("t", 8) }),
    );
    const now = ended.items.find((i) => i.key === "text:c");
    expect(now).not.toBe(last);
    expect(now).toMatchObject({ key: "text:c", endsTurn: true });
    expect(last).not.toHaveProperty("endsTurn");
  });

  it("marks each turn without an id on its own", () => {
    const f = foldRaw([
      text("a", 1),
      end(undefined, 2),
      text("b", 3),
      text("c", 4),
      end(undefined, 5),
    ]);
    expect(marked(f)).toEqual([`text:a@${at(1)}`, `text:c@${at(4)}`]);
  });

  it("marks no subagent text without its row, nor one from before the turn", () => {
    const f = foldRaw([
      start("t", 1),
      text("a", 2, "t"),
      text("sub", 3, "t", { parentTool: "gone" }),
      end("t", 4),
      text("late", 5),
      start(undefined, 6),
      tool("x", 7, "t"),
      end(undefined, 8),
    ]);
    expect(marked(f)).toEqual([`text:a@${at(2)}`]);
  });

  it("gives a live block no time", () => {
    const f = foldEvents({
      ...stateOf([start("t", 1)]),
      live: [{ blockId: "b", text: "typing" }],
    });
    expect(f.items[f.items.length - 1]).toMatchObject({ live: true });
    expect(f.items[f.items.length - 1]).not.toHaveProperty("ts");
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

  it("puts the steps after a plan card below it, in a group of their own", () => {
    const f = foldGrown([
      started,
      tool("a", 2),
      done("a", 3),
      // The plan's own call: still open while the owner decides.
      tool("exit", 4),
      mk(
        "plan.proposed",
        { requestId: "p", plan: "1. Do it" },
        { seq: 5, turn: t },
      ),
      mk(
        "plan.resolved",
        { requestId: "p", decision: "approved" },
        { seq: 6, turn: t },
      ),
      done("exit", 7),
      tool("b", 8),
      done("b", 9),
      tool("c", 10),
      mk(
        "assistant.text",
        { blockId: "end", text: "end" },
        { seq: 11, turn: t },
      ),
      mk(
        "turn.ended",
        { outcome: "completed", durationMs: 53000 },
        { seq: 12, turn: t },
      ),
    ]);
    expect(f.items.map((i) => i.key)).toEqual([
      "turn:t",
      "plan:p",
      "turn:t:2",
      "text:end",
    ]);
    const [first, second] = f.items.filter(
      (i): i is FoldItem => i.type === "fold",
    );
    expect(first.rows.map((r) => r.key)).toEqual(["tool:a", "tool:exit"]);
    expect(second.rows.map((r) => r.key)).toEqual(["tool:b", "tool:c"]);
    // The plan's call ends in its own, earlier group.
    expect((first.rows[1] as ToolRow).finished?.status).toBe("ok");
    expect([first.latest, second.latest]).toEqual([false, true]);
    expect([first.durationMs, second.durationMs]).toEqual([undefined, 53000]);
    expect([first.outcome, second.outcome]).toEqual([undefined, "completed"]);
  });
});

describe("a subagent's text", () => {
  const t = "t";
  const read = (id: string, seq: number, parent?: string) =>
    mk(
      "tool.started",
      { toolId: id, name: "Read", kind: "read", path: `${id}.go` },
      { seq, turn: t, ...(parent && { parentTool: parent }) },
    );
  const events = [
    mk("turn.started", { messageId: "m" }, { seq: 1, turn: t }),
    mk(
      "tool.started",
      { toolId: "ag", name: "Agent", kind: "subagent", description: "dig" },
      { seq: 2, turn: t },
    ),
    read("n1", 3, "ag"),
    mk(
      "assistant.text",
      { blockId: "s:0", text: "Looking at the store." },
      { seq: 4, turn: t, parentTool: "ag" },
    ),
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
      seq: 4,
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
});

describe("the agent's thinking", () => {
  const t = "t";
  const read = (id: string, seq: number) =>
    mk(
      "tool.started",
      { toolId: id, name: "Read", kind: "read", path: `${id}.go` },
      { seq, turn: t },
    );

  it("is a row of its turn's group that closes no group", () => {
    const f = foldGrown([
      mk("turn.started", { messageId: "m" }, { seq: 1, turn: t }),
      read("a", 2),
      mk(
        "assistant.thinking",
        { blockId: "b", text: "Where is the store?\nMaybe in db." },
        { seq: 3, turn: t },
      ),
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
      seq: 3,
    });
  });
});

describe("foldEvents running tools", () => {
  const t = "t1";
  const events = [
    mk("turn.started", { messageId: "m" }, { seq: 1, turn: t }),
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

  it("lists the open turn's running foreground calls", () => {
    const f = foldGrown(events);
    expect(f.runningTools?.map((r) => r.toolId)).toEqual(["sub", "make"]);
    expect(f.runningTools?.[1].startedAt).toBe("2026-11-26T12:00:04Z");
    expect(f.foregroundAgents).toBeUndefined();
  });
});

describe("foldEvents foreground agents", () => {
  const t = "t1";
  const pt = (name: string, raw: object, seq: number) =>
    mk(
      "provider.passthrough",
      {
        provider: "claude",
        name,
        raw: { type: "system", task_id: "k", ...raw },
      },
      { seq, turn: t, parentTool: "ag" },
    );
  const running = [
    mk("turn.started", { messageId: "m" }, { seq: 1, turn: t }),
    mk(
      "tool.started",
      {
        toolId: "ag",
        name: "Agent",
        kind: "subagent",
        agentType: "implementer",
        description: "write the fix",
      },
      { seq: 2, turn: t },
    ),
    pt(
      TASK_STARTED,
      {
        tool_use_id: "ag",
        description: "write the fix",
        task_type: "local_agent",
        is_backgrounded: false,
      },
      3,
    ),
    pt(TASK_PROGRESS, { last_tool_name: "Edit", usage: { tool_uses: 7 } }, 4),
  ];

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
      // Where its text stands.
      seq: 1,
    });
  });
});

describe("foldEvents context window", () => {
  it("takes the last context.updated of the main conversation, not a subagent's", () => {
    const f = foldGrown([
      mk("context.updated", { tokens: 1000, limit: 200000 }, { seq: 1 }),
      mk("context.updated", { tokens: 5000, limit: 200000 }, { seq: 2 }),
      mk(
        "context.updated",
        { tokens: 9000, limit: 200000 },
        { seq: 3, parentTool: "toolu_sub" },
      ),
    ]);
    expect(f.context).toEqual({ tokens: 5000, limit: 200000 });
    expect(f.items).toEqual([]);
  });
});

describe("background tasks", () => {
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
});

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

  describe("the open turn's work", () => {
    it("counts its calls and its tasks' tokens, from zero each turn", () => {
      const first = [
        turn("t0", 1),
        call("c0", 2, {}, "t0"),
        start("old", {}, { seq: 3, turn: "t0" }),
        update("old", { usage: { tokens: 999 } }, { seq: 4, turn: "t0" }),
        turnEnd("t0", 5),
      ];
      expect(foldGrown(first).turnWork).toBeUndefined();
      const f = foldGrown([
        ...first,
        turn(t, 6),
        call("c1", 7),
        start("a", {}, { seq: 8, turn: t }),
        call("c2", 9, { name: "Bash", kind: "bash" }),
        update("a", { usage: { tokens: 100 } }, { seq: 10, turn: t }),
        start("b", {}, { seq: 11, turn: t }),
        update("a", { usage: { tokens: 300 } }, { seq: 12, turn: t }),
        end("b", "completed", { usage: { tokens: 50 } }, { seq: 13, turn: t }),
        // A task of the turn before reports on: not this turn's.
        update("old", { usage: { tokens: 2000 } }, { seq: 14, turn: t }),
      ]);
      expect(f.turnWork).toEqual({ tools: 2, tokens: 350 });
    });

    it("leaves out the owner's commands and an earlier turn's subagent", () => {
      const f = foldGrown([
        turn("t0", 1),
        call("bg", 2, {}, "t0"),
        turnEnd("t0", 3),
        turn(t, 4),
        call("c1", 5),
        // The subagent of c1 works: counted.
        mk(
          "tool.started",
          { toolId: "n1", name: "Read", kind: "read" },
          { seq: 6, turn: t, parentTool: "c1" },
        ),
        // The background subagent of the turn before works on: not counted.
        mk(
          "tool.started",
          { toolId: "n2", name: "Bash", kind: "bash" },
          { seq: 7, turn: t, parentTool: "bg" },
        ),
        // The owner's own command, written turnless: not counted.
        mk(
          "tool.started",
          { toolId: "sh", name: "Bash", kind: "bash", origin: "user" },
          { seq: 8 },
        ),
      ]);
      expect(f.turnWork).toEqual({ tools: 2 });
    });

    it("keeps an earlier run's tokens and leaves out housekeeping", () => {
      const f = foldGrown([
        turn(t, 1),
        start("a", {}, { seq: 2, turn: t }),
        update("a", { usage: { tokens: 5000 } }, { seq: 3, turn: t }),
        // A second run of the same task.
        start("a", {}, { seq: 4, turn: t }),
        update("a", { usage: { tokens: 200 } }, { seq: 5, turn: t }),
        start("h", { ambient: true }, { seq: 6, turn: t }),
        update("h", { usage: { tokens: 900 } }, { seq: 7, turn: t }),
      ]);
      expect(f.turnWork).toEqual({ tools: 0, tokens: 5200 });
    });

    it("leaves out a task an earlier turn's subagent starts", () => {
      const f = foldGrown([
        turn("t0", 1),
        call("bg", 2, {}, "t0"),
        turnEnd("t0", 3),
        turn(t, 4),
        start("n", {}, { seq: 5, turn: t, parentTool: "bg" }),
        update("n", { usage: { tokens: 700 } }, { seq: 6, turn: t }),
      ]);
      expect(f.turnWork).toEqual({ tools: 0 });
    });

    it("keeps its work when its start comes again, not a late earlier call", () => {
      const f = foldGrown([
        turn("t0", 1),
        turnEnd("t0", 2),
        turn(t, 3),
        call("c1", 4),
        turn(t, 5),
        // Late from the turn before.
        call("late", 6, {}, "t0"),
      ]);
      expect(f.turnWork).toEqual({ tools: 1 });
    });

    it("has no tokens before a task reports any", () => {
      const f = foldGrown([turn(t, 1), call("c1", 2)]);
      expect(f.turnWork).toEqual({ tools: 1 });
    });
  });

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
  });

  it("ends the earlier row of a task resumed in a later turn as continued below", () => {
    const f = foldGrown([
      turn("t1", 1),
      start("w", { title: "watch", background: true }, { seq: 2, turn: "t1" }),
      update("w", { usage: { tokens: 5 } }, { seq: 3, turn: "t1" }),
      turnEnd("t1", 4),
      turn("t2", 5),
      start("w", {}, { seq: 6, turn: "t2" }),
    ]);
    expect(f.items.map((i) => i.key)).toEqual(["turn:t1", "turn:t2"]);
    const [first, second] = f.items as FoldItem[];
    expect(first.rows[0]).toMatchObject({
      key: "task:w:2",
      status: "continued",
    });
    expect(second.rows[0]).toMatchObject({ key: "task:w:6" });
    expect((second.rows[0] as TaskRow).status).toBeUndefined();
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

  it("runs an OpenCode background job on the shell call's row, late work after the turn", () => {
    const f = foldGrown([
      turn(t, 1),
      call("call_1", 2, { name: "bash", kind: "bash", command: "sleep 40" }),
      done("call_1", 3),
      start(
        "sh_1",
        { kind: "shell", background: true, output: true, title: "sleep 40" },
        { seq: 4, turn: t, parentTool: "call_1" },
      ),
      turnEnd(t, 5),
    ]);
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

  describe("background tasks", () => {
    const agent = (seq: number) =>
      start(
        "k",
        { title: "dig", kind: "agent", background: true },
        { seq, turn: t },
      );

    it("is filled while the turn is open, empty once the host is gone", () => {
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
      expect(hostGone(f).backgroundTasks).toEqual([]);
    });
  });
});

describe("each item's place in the log", () => {
  const t = "t";
  const watch: TaskStarted = {
    taskId: "w",
    kind: "agent",
    title: "watch",
    background: true,
    output: false,
  };
  const head: TypedEvent[] = [
    mk(
      "message.user",
      { messageId: "m1", text: "Go", origin: "user" },
      { seq: 1 },
    ),
    mk("turn.started", { messageId: "m1" }, { seq: 2, turn: t }),
    mk(
      "tool.started",
      { toolId: "a", name: "Agent", kind: "subagent" },
      { seq: 3, turn: t },
    ),
    mk(
      "assistant.text",
      { blockId: "n", text: "Sub says" },
      { seq: 4, turn: t, parentTool: "a" },
    ),
    mk(
      "assistant.thinking",
      { blockId: "th", text: "Hmm" },
      { seq: 5, turn: t },
    ),
    // The call's end makes no row: nothing takes seq 6.
    mk("tool.finished", { toolId: "a", status: "ok" }, { seq: 6, turn: t }),
    mk("assistant.text", { blockId: "x", text: "Done" }, { seq: 7, turn: t }),
  ];
  const tail: TypedEvent[] = [
    // No seq: the group it opens and its row take the last one seen (7).
    mk(
      "tool.started",
      { toolId: "b", name: "Read", kind: "read", path: "b.go" },
      { turn: t },
    ),
    mk("task.started", watch, { seq: 9, turn: t }),
    mk(
      "question.asked",
      {
        requestId: "q",
        questions: [
          { id: "a", text: "Which?", multiSelect: false, options: [] },
        ],
      },
      { seq: 10, turn: t },
    ),
    mk(
      "plan.proposed",
      { requestId: "p", plan: "1. Do" },
      { seq: 11, turn: t },
    ),
    mk(
      "files.changed",
      {
        repo: "dev/flow",
        files: [{ path: "a.go", change: "modified", added: 1, removed: 0 }],
      },
      { seq: 12, turn: t },
    ),
    mk(
      "child.started",
      { session: "c1", title: "Kid", repos: ["dev/flow"], mode: "auto" },
      { seq: 13, turn: t },
    ),
    // The call's end changes the row, not its place.
    mk("tool.finished", { toolId: "b", status: "ok" }, { seq: 14, turn: t }),
  ];
  const seqs = (f: Folded) =>
    Object.fromEntries(
      f.items.flatMap((i) => [
        [i.key, i.seq],
        ...(i.type === "fold" ? i.rows.map((r) => [r.key, r.seq]) : []),
      ]),
    );

  it("is the seq of the event that made it, else the last one seen", () => {
    const f = foldGrown([...head, ...tail]);
    expect(seqs(f)).toEqual({
      "msg:m1:1": 1,
      "turn:t": 3,
      "tool:a": 3,
      "note:n": 4,
      "thought:th": 5,
      "text:x": 7,
      "turn:t:2": 7,
      "tool:b": 7,
      "task:w:9": 9,
      "question:q": 10,
      "plan:p": 11,
      "files:12": 12,
      "child-started:13": 13,
    });
  });

  it("stays undefined before any seq, stays put while folding on", () => {
    const early = foldRaw([
      mk("message.user", { messageId: "m0", text: "Hi", origin: "user" }),
    ]);
    expect(early.items[0].seq).toBeUndefined();

    const half = foldEvents({ ...emptyStream, events: head });
    const all = foldEvents({ ...emptyStream, events: [...head, ...tail] });
    // The rest folded on the same folder: untouched items are the same
    // objects, every item of the first half keeps its seq.
    expect(all.items[0]).toBe(half.items[0]);
    for (const [key, seq] of Object.entries(seqs(half))) {
      expect(seqs(all)[key]).toBe(seq);
    }
  });

  it("is kept by a preview card (its text's) and by hostGone", () => {
    const S = "0123456789ab";
    const f = foldRaw([
      mk("turn.started", { messageId: "m" }, { seq: 1, turn: t }),
      mk("task.started", watch, { seq: 2, turn: t }),
      mk(
        "assistant.text",
        {
          blockId: "x",
          text: `See https://preview-${S}-5173.example.com/`,
        },
        { seq: 3, turn: t },
      ),
    ]);
    const shown = withPreviews(f, S);
    expect(shown.items.map((i) => [i.type, i.seq])).toEqual([
      ["fold", 2],
      ["text", 3],
      ["preview", 3],
    ]);
    const gone = hostGone(shown);
    const rows = (gone.items[0] as FoldItem).rows;
    expect(rows[0]).toMatchObject({ status: "stopped", seq: 2 });
    expect(gone.items[0].seq).toBe(2);
  });
});

describe("the course in the stream", () => {
  const t = "t1";
  const go = { messageId: "m1", text: "go", origin: "user" as const };
  const course = (
    spans: {
      step: "plan" | "plan_check" | "units" | "gate";
      seq: number;
      repo?: string;
      end?: string;
    }[],
    more: Record<string, unknown> = {},
  ) => ({
    steps: [
      { id: "plan", state: "done", round: 1 },
      { id: "units", state: "running", round: 1 },
    ],
    spans: spans.map((sp) => ({ at: TS, ...sp })),
    ...more,
  });
  const upd = (seq: number, data: unknown) =>
    mk("course.updated", data as never, { seq });
  const kinds = (f: Folded) => f.items.map((i) => `${i.type}@${i.seq ?? "-"}`);

  it("puts a new pass's marker at its span's seq, before the item it began with", () => {
    const f = foldGrown([
      mk("message.user", go, { seq: 1 }),
      mk("turn.started", { messageId: "m1" }, { seq: 2, turn: t }),
      mk("assistant.text", { blockId: "b", text: "ok" }, { seq: 3, turn: t }),
      upd(4, course([{ step: "plan", seq: 1 }])),
    ]);
    expect(kinds(f)).toEqual(["marker@1", "user@1", "text@3"]);
  });

  it("puts a changed result at the event's seq, nothing for the same snapshot", () => {
    const one = course([{ step: "units", seq: 1 }], {
      units: [{ id: "u1", step: "units", state: "running", at: TS }],
    });
    const two = course([{ step: "units", seq: 1 }], {
      units: [{ id: "u1", step: "units", state: "done", at: TS, ms: 9 }],
    });
    const f = foldGrown([
      mk("message.user", go, { seq: 1 }),
      upd(2, one),
      mk("assistant.text", { blockId: "b", text: "a" }, { seq: 3 }),
      upd(4, one),
      upd(5, two),
    ]);
    expect(kinds(f)).toEqual([
      "marker@1",
      "user@1",
      "result@2",
      "text@3",
      "result@5",
    ]);
  });

  it("keeps a result in its pass's section when the same snapshot begins another step", () => {
    const f = foldGrown([
      mk("message.user", go, { seq: 1 }),
      upd(
        2,
        course(
          [
            { step: "units", seq: 1, end: TS },
            { step: "gate", seq: 2 },
          ],
          { units: [{ id: "u1", step: "units", state: "done", at: TS }] },
        ),
      ),
    ]);
    expect(kinds(f)).toEqual(["marker@1", "user@1", "result@2", "marker@2"]);
  });

  it("closes the turn's open group for a new marker and for a result", () => {
    const running = {
      units: [{ id: "u1", step: "units", state: "running", at: TS }],
    };
    const f = foldGrown([
      mk("turn.started", { messageId: "m1" }, { seq: 1, turn: t }),
      call("a", 2),
      back("a", 3),
      upd(4, course([], running)),
      call("b", 5),
      back("b", 6),
      upd(7, course([{ step: "units", seq: 7 }], running)),
      call("c", 8),
    ]);
    expect(kinds(f)).toEqual([
      "fold@2",
      "result@4",
      "fold@5",
      "marker@7",
      "fold@8",
    ]);
  });

  const call = (toolId: string, seq: number, parentTool?: string) =>
    mk(
      "tool.started",
      { toolId, name: "Bash", kind: "bash" },
      { seq, turn: t, parentTool },
    );
  const back = (toolId: string, seq: number, parentTool?: string) =>
    mk("tool.finished", { toolId, status: "ok" }, { seq, turn: t, parentTool });
  const begin = mk("turn.started", { messageId: "m1" }, { seq: 1, turn: t });
  // Each item, a group as its calls.
  const laid = (f: Folded) =>
    f.items.map((i) =>
      i.type === "fold"
        ? i.rows.map((r) => (r.type === "tool" ? r.toolId : r.type)).join("+")
        : i.type === "notice"
          ? i.code
          : i.type,
    );

  // Each step's result data, as far as a snapshot at the pass's start has it.
  const at = TS;
  it.each([
    ["mock", { mocks: [{ file: "a.html", round: 1, at }] }, true],
    ["mock_review", {}, false],
    ["plan_check", { objections: [{ claim: "c", why: "w" }] }, true],
    ["plan", {}, false],
    [
      "units",
      { units: [{ id: "x", step: "units", state: "running", at }] },
      true,
    ],
    ["code_review", { passes: [{ at, count: 0, findings: [] }] }, true],
    [
      "fixes",
      { units: [{ id: "x", step: "fixes", state: "running", at }] },
      true,
    ],
    ["gate", {}, false],
    ["merge", {}, false],
    ["release", {}, false],
    ["deploy", {}, false],
  ])(
    "keeps the running call below the marker and card of %s",
    (id, more, card) => {
      const snap = {
        steps: [{ id, state: "running", round: 1 }],
        spans: [{ step: id, seq: 4, at }],
        ...more,
      };
      const f = foldGrown([
        begin,
        call("before", 2),
        back("before", 3),
        call("x", 4),
        upd(5, snap),
        call("inner", 6, "x"),
        back("x", 7),
        call("next", 8),
      ]);
      expect(laid(f)).toEqual([
        "before",
        "marker",
        ...(card ? ["result"] : []),
        "x+inner+next",
      ]);
      expect((f.items[f.items.length - 1] as FoldItem).latest).toBe(true);
      expect(new Set(f.items.map((i) => i.key)).size).toBe(f.items.length);
    },
  );

  it("begins the marker's group with its call when that returned already", () => {
    const f = foldGrown([
      begin,
      call("before", 2),
      back("before", 3),
      call("x", 4),
      back("x", 5),
      upd(6, course([{ step: "gate", seq: 4 }])),
      call("next", 7),
    ]);
    expect(laid(f)).toEqual(["before", "marker", "x+next"]);
  });

  it("begins the marker's group with its call when only a later one still runs", () => {
    const f = foldGrown([
      begin,
      call("before", 2),
      back("before", 3),
      call("x", 4),
      call("y", 5),
      back("x", 6),
      upd(7, course([{ step: "gate", seq: 4 }])),
    ]);
    expect(laid(f)).toEqual(["before", "marker", "x+y"]);
  });

  it("puts the next call below a result that came with its marker after the call returned", () => {
    const f = foldGrown([
      begin,
      call("x", 2),
      back("x", 3),
      upd(
        4,
        course([{ step: "units", seq: 2 }], {
          units: [{ id: "x", step: "units", state: "done", at }],
        }),
      ),
      call("next", 5),
    ]);
    expect(laid(f)).toEqual(["marker", "x", "result", "next"]);
  });

  it.each([
    ["runs", false],
    ["returned", true],
  ])(
    "keeps the thought before the call with it when the call %s",
    (_, returned) => {
      const thought = (seq: number) =>
        mk(
          "assistant.thinking",
          { blockId: `b${seq}`, text: "hm" },
          { seq, turn: t },
        );
      const f = foldGrown([
        begin,
        thought(2),
        call("a", 3),
        back("a", 4),
        thought(5),
        call("x", 6),
        ...(returned ? [back("x", 7)] : []),
        upd(8, course([{ step: "gate", seq: 6 }])),
      ]);
      expect(laid(f)).toEqual(["thought+a", "marker", "thought+x"]);
      // First in its group already: nothing is left above the marker.
      const g = foldGrown([
        begin,
        thought(2),
        call("x", 3),
        ...(returned ? [back("x", 4)] : []),
        upd(5, course([{ step: "gate", seq: 3 }])),
      ]);
      expect(laid(g)).toEqual(["marker", "thought+x"]);
    },
  );

  it("keeps parallel calls together below a card and a later run's card above it", () => {
    const units = (...ids: string[]) =>
      course([{ step: "units", seq: 2 }], {
        units: ids.map((id) => ({ id, step: "units", state: "running", at })),
      });
    const f = foldGrown([
      begin,
      call("u1", 2),
      upd(3, units("u1")),
      call("u2", 4),
      upd(5, units("u1", "u2")),
      back("u1", 6),
      back("u2", 7),
      call("u3", 8),
      upd(9, units("u1", "u2", "u3")),
    ]);
    expect(laid(f)).toEqual([
      "marker",
      "result",
      "result",
      "u1+u2",
      "result",
      "u3",
    ]);
  });

  it.each([
    "permission_check_status",
    "background_tasks_changed",
    "vcs_state_changed",
    "code_change_published",
    "permission_denied",
  ])("shows no row for Claude's %s in a log that says row", (subtype) => {
    const f = foldGrown([
      begin,
      call("a", 2),
      mk(
        "provider.passthrough",
        {
          provider: "claude",
          name: `system/${subtype}`,
          raw: {},
          display: "row",
        },
        { seq: 3, turn: t },
      ),
    ]);
    expect(laid(f)).toEqual(["a"]);
  });

  it("puts a notice above the running call, below one that returned", () => {
    const notice = (seq: number) =>
      mk("notice", { code: "api_retry", level: "warning" }, { seq, turn: t });
    const f = foldGrown([
      begin,
      call("a", 2),
      back("a", 3),
      call("b", 4),
      notice(5),
      call("in", 6, "b"),
      back("b", 7),
      notice(8),
      call("c", 9),
    ]);
    expect(laid(f)).toEqual(["a", "api_retry", "b+in", "api_retry", "c"]);
  });

  it("keeps a later result below a notice and a returned parallel call", () => {
    const f = foldGrown([
      begin,
      call("x", 2),
      call("z", 3),
      mk(
        "notice",
        { code: "api_retry", level: "warning" },
        { seq: 4, turn: t },
      ),
      back("x", 5),
      upd(
        6,
        course([], {
          units: [{ id: "u", step: "units", state: "running", at }],
        }),
      ),
    ]);
    expect(laid(f)).toEqual(["api_retry", "x", "result", "z"]);
  });

  it("gives each of two new passes its own call", () => {
    const f = foldGrown([
      begin,
      call("x", 2),
      back("x", 3),
      call("y", 4),
      back("y", 5),
      upd(
        6,
        course([
          { step: "units", seq: 2 },
          { step: "gate", seq: 4 },
        ]),
      ),
      call("next", 7),
    ]);
    expect(laid(f)).toEqual(["marker", "x", "marker", "y+next"]);
  });

  it("keeps the running group's key when what stood before it moves up", () => {
    const events = [begin, call("a", 2), back("a", 3), call("b", 4)];
    const before = foldGrown(events).items[0].key;
    const f = foldGrown([
      ...events,
      upd(5, course([{ step: "gate", seq: 4 }])),
    ]);
    expect(laid(f)).toEqual(["a", "marker", "b"]);
    expect(f.items[2].key).toBe(before);
  });

  it("puts nothing new above what was said below the running call", () => {
    const f = foldGrown([
      begin,
      call("x", 2),
      mk(
        "message.user",
        { messageId: "m2", text: "and?", origin: "user" },
        { seq: 3, turn: t },
      ),
      mk(
        "notice",
        { code: "api_retry", level: "warning" },
        { seq: 4, turn: t },
      ),
      upd(5, course([{ step: "gate", seq: 5 }])),
    ]);
    expect(laid(f)).toEqual(["x", "user", "api_retry", "marker"]);
  });

  it("leaves a self-started turn's cause above the marker of its first call", () => {
    const f = foldGrown([
      mk(
        "turn.started",
        { trigger: "loop_wakeup", origin: "provider" } as never,
        { seq: 1, turn: t },
      ),
      call("x", 2),
      upd(3, course([{ step: "gate", seq: 2 }])),
    ]);
    expect(laid(f)).toEqual(["", "marker", "x"]);
    expect(f.items[0]).toMatchObject({ selfStarted: true, latest: false });
    expect((f.items[2] as FoldItem).selfStarted).toBeUndefined();
  });

  it("puts Claude Code's reason for a refused call on its row", () => {
    const f = foldGrown([
      begin,
      call("a", 2),
      mk(
        "provider.passthrough",
        {
          provider: "claude",
          name: "system/permission_denied",
          raw: { tool_use_id: "a", decision_reason: "[Unauthorized Access]" },
          display: "hidden",
        },
        { seq: 3, turn: t },
      ),
    ]);
    expect((f.items[0] as FoldItem).rows).toMatchObject([
      { toolId: "a", refused: "[Unauthorized Access]" },
    ]);
  });

  it("leaves an open permission below the call that waits for it", () => {
    const f = foldGrown([
      begin,
      call("a", 2),
      mk(
        "permission.requested",
        { requestId: "p", kind: "tool", title: "Bash" } as never,
        { seq: 3, turn: t },
      ),
      upd(4, course([{ step: "gate", seq: 2 }])),
    ]);
    expect(laid(f)).toEqual(["marker", "a", "permission"]);
  });

  it("does not take a background call for the running one", () => {
    const f = foldGrown([
      begin,
      mk(
        "tool.started",
        { toolId: "bg", name: "Bash", kind: "bash", background: true },
        { seq: 2, turn: t },
      ),
      call("x", 3),
      upd(4, course([{ step: "gate", seq: 3 }])),
    ]);
    expect(laid(f)).toEqual(["bg", "marker", "x"]);
  });

  it("updates the newest result in place while only its figures change", () => {
    const unit = (more: Record<string, unknown>) =>
      course([], {
        units: [
          { id: "u1", step: "units", state: "running", at: TS, ...more },
          { id: "u2", step: "units", state: "running", at: TS },
        ],
      });
    const f = foldGrown([
      mk("message.user", go, { seq: 1 }),
      upd(2, unit({})),
      upd(3, unit({ files: 2 })),
      upd(4, unit({ files: 3, added: 9 })),
    ]);
    expect(kinds(f)).toEqual(["user@1", "result@2"]);
    const r = f.items[1] as ResultItem;
    expect(r.course.units?.[0]).toMatchObject({ files: 3, added: 9 });
  });

  // A plan check's result stands where its answer came, before the plan it
  // checked, however late the course calls the check done: a review
  // session's check ends with the approval on older hosts.
  it.each([
    ["ends with the approval", false],
    ["ends with its answer", true],
  ])("keeps a plan check before its plan when it %s", (_, early) => {
    const objections = [{ claim: "c", why: "w", change: "x", pass: 1 }];
    const snap = (
      check: string,
      plan: string,
      spans: { step: "plan" | "plan_check"; seq: number; end?: string }[],
    ) => ({
      steps: [
        { id: "plan", state: plan, round: 1 },
        { id: "plan_check", state: check, round: 1, count: 1 },
      ],
      spans: spans.map((sp) => ({ at: TS, ...sp })),
      objections,
    });
    const f = foldGrown([
      mk("message.user", go, { seq: 1 }),
      mk("turn.started", { messageId: "m1" }, { seq: 2, turn: t }),
      upd(4, snap("running", "pending", [{ step: "plan_check", seq: 3 }])),
      upd(
        5,
        snap(early ? "done" : "running", "pending", [
          { step: "plan_check", seq: 3, ...(early ? { end: TS } : {}) },
        ]),
      ),
      mk(
        "plan.proposed",
        { requestId: "p1", plan: "1. Do it" },
        { seq: 6, turn: t },
      ),
      upd(
        7,
        snap(early ? "done" : "running", "running", [
          { step: "plan_check", seq: 3, ...(early ? { end: TS } : {}) },
          { step: "plan", seq: 6 },
        ]),
      ),
      mk(
        "plan.resolved",
        { requestId: "p1", decision: "approved" },
        { seq: 8, turn: t },
      ),
      upd(
        9,
        snap("done", "done", [
          { step: "plan_check", seq: 3, end: TS },
          { step: "plan", seq: 6, end: TS },
        ]),
      ),
    ]);
    const order = f.items
      .filter((i) => i.type === "marker" || i.type === "result")
      .map((i) =>
        i.type === "marker" ? `marker:${i.span.step}` : `result:${i.step}`,
      );
    expect(order).toEqual([
      "marker:plan_check",
      "result:plan_check",
      "marker:plan",
    ]);
  });

  it("shows a further check pass at its answer, not at its start", () => {
    const o1 = { claim: "a", why: "w", change: "x", pass: 1 };
    const o2 = { claim: "b", why: "w", change: "x", pass: 2 };
    const snap = (state: string, count: number, objections: unknown[]) => ({
      steps: [{ id: "plan_check", state, round: 1, count }],
      spans: [{ step: "plan_check", seq: 2, at: TS }],
      objections,
    });
    const f = foldGrown([
      mk("message.user", go, { seq: 1 }),
      upd(3, snap("done", 1, [o1])),
      mk("assistant.text", { blockId: "b1", text: "again" }, { seq: 4 }),
      upd(5, snap("running", 2, [o1])),
      mk("assistant.text", { blockId: "b2", text: "waiting" }, { seq: 6 }),
      upd(7, snap("done", 2, [o1, o2])),
    ]);
    expect(kinds(f).filter((k) => !k.startsWith("marker"))).toEqual([
      "user@1",
      "result@3",
      "text@4",
      "text@6",
      "result@7",
    ]);
  });

  it("shows a new cycle's first check as a result of its own", () => {
    const snap = (claim: string, earlier?: { seq: number }[]) => ({
      steps: [{ id: "plan_check", state: "done", round: 1, count: 1 }],
      spans: [{ step: "plan_check", seq: 2, at: TS }],
      objections: [{ claim, why: "w", change: "x", pass: 1 }],
      ...(earlier ? { earlier } : {}),
    });
    const f = foldGrown([
      mk("message.user", go, { seq: 1 }),
      upd(3, snap("a")),
      mk("assistant.text", { blockId: "b1", text: "merged" }, { seq: 4 }),
      upd(5, snap("b", [{ seq: 5 }])),
    ]);
    expect(kinds(f).filter((k) => !k.startsWith("marker"))).toEqual([
      "user@1",
      "result@3",
      "text@4",
      "result@5",
    ]);
  });

  it("alternates two repositories' passes in time, and keeps markers the host dropped", () => {
    const f = foldGrown([
      mk("message.user", go, { seq: 1 }),
      upd(2, course([{ step: "gate", seq: 2, repo: "o/ship" }])),
      mk("assistant.text", { blockId: "b", text: "a" }, { seq: 3 }),
      upd(4, course([{ step: "gate", seq: 4, repo: "o/flow" }])),
    ]);
    expect(
      f.items.filter((i) => i.type === "marker").map((i) => i.key),
    ).toEqual(["marker:gate@o/ship:2", "marker:gate@o/flow:4"]);
  });
});

describe("foldEvents with mcp.status", () => {
  it("has no servers before a report", () => {
    const f = foldGrown([
      mk(
        "message.user",
        { messageId: "m1", text: "hi", origin: "user" },
        { seq: 1 },
      ),
    ]);
    expect(f.mcp).toBeUndefined();
  });

  it("replaces the last snapshot with the next, ignoring a subagent's", () => {
    const f = foldGrown([
      mk(
        "mcp.status",
        {
          servers: [
            { name: "flow", status: "connected", central: false },
            { name: "github", status: "pending", central: true },
          ],
        },
        { seq: 1 },
      ),
      mk(
        "mcp.status",
        {
          servers: [
            { name: "github", status: "connected", central: true, tools: 3 },
          ],
        },
        { seq: 2 },
      ),
      mk(
        "mcp.status",
        { servers: [{ name: "x", status: "failed", central: false }] },
        { seq: 3, parentTool: "toolu_1" },
      ),
    ]);
    expect(f.mcp).toEqual([
      { name: "github", status: "connected", central: true, tools: 3 },
    ]);
  });
});

describe("previewFiles", () => {
  const mock = (round: number, to?: string, open?: boolean) => ({
    round,
    file: `/w${to ?? "/x.html"}`,
    ...(to !== undefined && { to }),
    ...(open && { open }),
  });

  it("lists every round's written mock pages once, the newest first, with no card", () => {
    expect(
      previewFiles(
        [],
        [
          mock(1, "/.scratch/mock/app/index.html"),
          mock(1, "/.scratch/mock/app/settings.html"),
          mock(2, "/.scratch/mock/app/index.html"),
          mock(2, "/.scratch/mock/app/busy.html", true),
          mock(2),
        ],
      ),
    ).toEqual([
      { label: "app/index.html", path: "/.scratch/mock/app/index.html" },
      { label: "app/settings.html", path: "/.scratch/mock/app/settings.html" },
    ]);
  });

  it("lists a mock its card names too once, before the other files", () => {
    const card = {
      type: "preview",
      files: [
        { label: "shots/a.png", to: "/.scratch/shots/a.png" },
        { label: "mock/a.html", to: "/.scratch/mock/a.html" },
      ],
    } as unknown as TimelineItem;
    expect(
      previewFiles([card], [mock(1, "/.scratch/mock/a.html")]).map(
        (f) => f.path,
      ),
    ).toEqual(["/.scratch/mock/a.html", "/.scratch/shots/a.png"]);
  });

  it("lists the files a question names on the session's own host", () => {
    const host = (short: string, port: number) =>
      `https://preview-${short}-${port}.example.com`;
    const own = "0123456789ab";
    const question = {
      type: "question",
      request: {
        requestId: "q",
        questions: [
          {
            id: "q0",
            text: `Mock: ${host(own, 0)}/.scratch/mock/a.html — or ${host(own, 5173)}/ or ${host("ba9876543210", 0)}/b.html?`,
          },
        ],
      },
    } as unknown as TimelineItem;
    expect(previewFiles([question], [], own)).toEqual([
      { label: "mock/a.html", path: "/.scratch/mock/a.html" },
    ]);
  });
});
