// End-to-end tests of the stdio loop against a stand-in for the SDK's query
// function: no Claude Code, no network, no credentials. Every line the
// sidecar writes is checked against contract/events.schema.json. The SDK
// behaviour the stand-in plays (one result per turn, the uuid echo,
// interrupt ending the turn with error_during_execution, canUseTool waiting)
// is taken from the SDK's documentation and types: "[docs only]" until a
// recorded real session confirms it.

import {
  mkdirSync,
  mkdtempSync,
  readFileSync,
  rmSync,
  writeFileSync,
} from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { createInterface } from "node:readline";
import { PassThrough } from "node:stream";

import type {
  HookInput,
  Options,
  PermissionResult,
  PermissionUpdate,
  Query,
  SDKControlGetContextUsageResponse,
  SDKMessage,
  SDKUserMessage,
} from "@anthropic-ai/claude-agent-sdk";
import { afterEach, describe, expect, it, vi } from "vitest";

import type {
  EventDraft,
  TurnWorkAdded,
  TypedCommand,
} from "./contract/events.gen.js";
import { MOCK_RUNNING, MOCK_UNSEEN, parseStartSpec } from "./options.js";
import { answeredAll, LATE_DECLINED } from "./requests.js";
import type { QueryFn } from "./session.js";
import {
  HELD_WAIT_MS,
  INTERRUPT_GRACE_MS,
  MAX_ANSWERED,
  messageUUID,
  Session,
  WORK_EVERY_MS,
} from "./session.js";
import { runSidecar } from "./stdio.js";
import { type AdmitCall, FakeFlowd } from "./testing/flowd.js";
import { draftErrors, fixtureLines } from "./testing/schema.js";

// The harness's own clock: a test that fakes the sidecar's timers or its date
// keeps its waits real.
const realSetTimeout = setTimeout;
const realNow = Date.now;
afterEach(() => {
  vi.useRealTimers();
});

// attachmentReads.gate, when set, holds every attachment read open until it
// resolves; held counts the reads it caught.
const attachmentReads = vi.hoisted(() => ({
  gate: undefined as Promise<void> | undefined,
  held: 0,
}));
vi.mock("./attachments.js", async (importOriginal) => {
  const real = await importOriginal<typeof import("./attachments.js")>();
  return {
    ...real,
    loadAttachments: async (
      ...args: Parameters<typeof real.loadAttachments>
    ) => {
      if (attachmentReads.gate !== undefined) attachmentReads.held++;
      await attachmentReads.gate;
      return real.loadAttachments(...args);
    },
  };
});

const SID = "0193a8f2-5d1e-7c3a-9b2e-6f1d2a3b4c5d";
const CWD = "/home/flow/work/.sessions/flaky";

// ROLE is a start's role fields: two defined subagents, Plan inherited.
const ROLE = {
  rolePrompt: "# Your role\n\nYou orchestrate.",
  agents: {
    implementer: {
      description: "Implements a briefed change",
      prompt: "You implement.",
      model: "opus",
      effort: "high",
      tools: ["Read", "Edit", "Bash"],
      disallowedTools: ["Agent"],
    },
    Explore: {
      description: "Searches",
      prompt: "You search.",
      model: "sonnet",
    },
  } as Record<string, Record<string, unknown>>,
  subagentPolicy: { inherit: ["Plan"], model: "haiku", effort: "low" },
};

const SECRET = "sk-ant-test-secret";

// Queue is an async FIFO that can be closed.
class Queue<T> implements AsyncIterable<T> {
  private items: T[] = [];
  private waiters: ((r: IteratorResult<T>) => void)[] = [];
  private closed = false;
  push(v: T) {
    const w = this.waiters.shift();
    if (w) w({ value: v, done: false });
    else this.items.push(v);
  }
  close() {
    this.closed = true;
    for (const w of this.waiters.splice(0)) w({ value: undefined, done: true });
  }
  // taken: every item is out and the reader waits for the next.
  taken(): boolean {
    return this.items.length === 0 && this.waiters.length > 0;
  }
  [Symbol.asyncIterator](): AsyncIterator<T> {
    return {
      next: () => {
        if (this.items.length > 0)
          return Promise.resolve({
            value: this.items.shift() as T,
            done: false,
          });
        if (this.closed)
          return Promise.resolve({ value: undefined, done: true });
        return new Promise((r) => this.waiters.push(r));
      },
    };
  }
}

// Ctx is what a stand-in script sees of one query() call.
interface Ctx {
  options: Options;
  next(): Promise<SDKUserMessage | undefined>;
  emit(m: unknown): void;
  ask(
    toolName: string,
    input: Record<string, unknown>,
    o: {
      toolUseID: string;
      requestId: string;
      suggestions?: PermissionUpdate[];
      agentID?: string;
    },
  ): Promise<PermissionResult>;
  interrupted(): Promise<void>;
  modes: string[];
  models: string[];
  // contextUsage answers the query's getContextUsage().
  contextUsage: () => Promise<SDKControlGetContextUsageResponse>;
  // mcpStatus answers mcpServerStatus(), mcpAsks counts the calls;
  // initResult is what initializationResult() answers.
  mcpStatus: () => Promise<unknown[]>;
  mcpAsks: number;
  initResult: Record<string, unknown>;
  closed: boolean;
  // interrupts counts the query's interrupt() calls; stopped lists every
  // stopTask id in call order, failStop the ids whose stopTask rejects.
  interrupts: number;
  // unread are the uuids of the messages the query holds unread (lifecycle
  // keeps it), ownQueue what it queued itself: an interrupt leaves both, with
  // cancelQueued neither. cancels lists every cancelAsyncMessage uuid in call
  // order; onCancel, when set, answers it instead. A message whose uuid was
  // cancelled is ignored when it comes again (next).
  unread: Set<string>;
  ownQueue: Set<string>;
  cancels: string[];
  onCancel?: (uuid: string) => Promise<boolean>;
  // lifecycle emits a message's command_lifecycle frame.
  lifecycle(u: SDKUserMessage | undefined, state: string): void;
  stopped: string[];
  failStop: Set<string>;
  // drained resolves once the sidecar has taken every message emitted so
  // far and handled it.
  drained(): Promise<void>;
}

// contextUsage is a getContextUsage summary: a 400k window that compacts at
// 367k unless over says otherwise.
function contextUsage(
  over: Record<string, unknown> = {},
): SDKControlGetContextUsageResponse {
  return {
    categories: [],
    totalTokens: 0,
    maxTokens: 400000,
    rawMaxTokens: 400000,
    percentage: 0,
    gridRows: [],
    model: "claude-opus-5-5",
    memoryFiles: [],
    mcpTools: [],
    autoCompactThreshold: 367000,
    isAutoCompactEnabled: true,
    ...over,
  } as unknown as SDKControlGetContextUsageResponse;
}

function fakeSDK(scripts: ((ctx: Ctx) => Promise<void>)[]) {
  const calls: Ctx[] = [];
  const query: QueryFn = ({ prompt, options }) => {
    const out = new Queue<unknown>();
    const it = prompt[Symbol.asyncIterator]();
    const abort = new AbortController();
    let onInterrupt: (() => void) | undefined;
    const cancelled = new Set<string>();
    const ctx: Ctx = {
      options,
      modes: [],
      models: [],
      contextUsage: async () => contextUsage(),
      mcpStatus: async () => [],
      mcpAsks: 0,
      initResult: { mcp_servers_applied: true },
      closed: false,
      interrupts: 0,
      unread: new Set(),
      ownQueue: new Set(),
      cancels: [],
      lifecycle: (u, state) => {
        const uuid = String(u?.uuid);
        if (state === "queued") ctx.unread.add(uuid);
        else ctx.unread.delete(uuid);
        if (state === "cancelled") cancelled.add(uuid);
        out.push({
          ...base,
          type: "command_lifecycle",
          command_uuid: uuid,
          state,
        });
      },
      stopped: [],
      failStop: new Set(),
      next: async () => {
        for (;;) {
          const u = (await it.next()).value as SDKUserMessage | undefined;
          if (u === undefined || !cancelled.has(String(u.uuid))) return u;
        }
      },
      emit: (m) => out.push(m),
      ask: (toolName, input, o) => {
        const canUseTool = options.canUseTool;
        if (canUseTool === undefined) throw new Error("no canUseTool");
        return canUseTool(toolName, input, {
          signal: abort.signal,
          ...o,
        }) as Promise<PermissionResult>;
      },
      interrupted: () => new Promise((r) => (onInterrupt = r)),
      drained: () => waitFor(() => out.taken(), "the sidecar to take it all"),
    };
    const script = scripts[calls.length];
    calls.push(ctx);
    void script(ctx).then(
      () => out.close(),
      (err: unknown) =>
        out.push(err instanceof Error ? err : new Error(String(err))),
    );
    const gen = (async function* () {
      for await (const m of out) {
        if (m instanceof Error) throw m;
        yield m as SDKMessage;
      }
    })();
    return Object.assign(gen, {
      interrupt: async (o?: { cancelQueued?: boolean }) => {
        ctx.interrupts++;
        const all = [...ctx.unread, ...ctx.ownQueue];
        onInterrupt?.();
        if (o?.cancelQueued !== true) return { still_queued: all };
        for (const uuid of ctx.unread) cancelled.add(uuid);
        ctx.unread.clear();
        ctx.ownQueue.clear();
        return { still_queued: [], cancelled: all };
      },
      cancelAsyncMessage: async (uuid: string) => {
        ctx.cancels.push(uuid);
        if (ctx.onCancel !== undefined) return ctx.onCancel(uuid);
        if (!ctx.unread.delete(uuid)) return false;
        cancelled.add(uuid);
        return true;
      },
      stopTask: async (taskId: string) => {
        ctx.stopped.push(taskId);
        if (ctx.failStop.has(taskId)) throw new Error(`no task ${taskId}`);
      },
      setPermissionMode: async (mode: string) => {
        ctx.modes.push(mode);
        return { mode };
      },
      setModel: async (model?: string) => {
        ctx.models.push(String(model));
      },
      supportedAgents: async () => [],
      getContextUsage: () => ctx.contextUsage(),
      mcpServerStatus: () => {
        ctx.mcpAsks++;
        return ctx.mcpStatus();
      },
      initializationResult: async () => ctx.initResult,
      applyFlagSettings: async () => {},
      close: () => {
        ctx.closed = true;
        abort.abort();
        out.close();
      },
    }) as unknown as Query;
  };
  return { query, calls };
}

function harness(
  query: QueryFn,
  extra: {
    recordPath?: string;
    signal?: AbortSignal;
  } = {},
) {
  const stdin = new PassThrough();
  const stdout = new PassThrough();
  const stderr = new PassThrough();
  let errText = "";
  stderr.on("data", (b: Buffer) => (errText += b.toString()));
  const drafts: EventDraft[] = [];
  const lines: string[] = [];
  let wake: (() => void) | undefined;
  createInterface({ input: stdout }).on("line", (l) => {
    lines.push(l);
    drafts.push(JSON.parse(l) as EventDraft);
    wake?.();
  });
  const done = runSidecar(
    { stdin, stdout, stderr },
    {
      query,
      env: { PATH: "/usr/bin", ANTHROPIC_API_KEY: SECRET },
      ...extra,
    },
  );
  let cursor = 0;
  const h = {
    drafts,
    lines,
    done,
    stderr: () => errText,
    raw(line: string) {
      stdin.write(`${line}\n`);
    },
    send(
      kind: string,
      data: unknown,
      id = `cmd-${kind}-${Math.random().toString(36).slice(2)}`,
    ) {
      h.raw(JSON.stringify({ v: 1, id, session: SID, kind, data }));
      return id;
    },
    start(over: Record<string, unknown> = {}) {
      h.raw(
        JSON.stringify({
          v: 1,
          id: "start-1",
          kind: "sidecar.start",
          data: {
            sessionId: SID,
            resume: false,
            cwd: CWD,
            mode: "auto",
            claudeAuth: "subscription_token",
            claudeExecutable: "/usr/local/bin/claude",
            settingsPath: "/etc/flow/claude-settings.json",
            mcpServers: {
              flow: {
                type: "stdio",
                command: "/opt/flow/bin/flowd",
                args: ["mcp"],
                env: { BACKEND_MCP_TOKEN: "t" },
              },
            },
            version: "0.1.0",
            ...over,
          },
        }),
      );
    },
    // until waits for the next draft (after the last one awaited) that
    // matches, and returns it.
    async until(
      pred: (d: EventDraft) => boolean,
      what = "draft",
    ): Promise<EventDraft> {
      const deadline = realNow() + 30_000;
      for (;;) {
        for (; cursor < drafts.length; cursor++) {
          if (pred(drafts[cursor])) return drafts[cursor++];
        }
        if (realNow() > deadline)
          throw new Error(
            `timed out waiting for ${what}; got ${JSON.stringify(drafts.map((d) => d.kind))}`,
          );
        await new Promise<void>((r) => {
          wake = r;
          realSetTimeout(r, 50);
        });
      }
    },
    kind(k: string) {
      return h.until((d) => d.kind === k, k);
    },
    close() {
      stdin.end();
      return done;
    },
  };
  return h;
}

const base = { session_id: SID, uuid: "00000000-0000-4000-8000-0000000000ff" };

function assistant(id: string, content: unknown[]) {
  return {
    ...base,
    type: "assistant",
    parent_tool_use_id: null,
    message: { id, role: "assistant", content },
  };
}

function result(
  u: SDKUserMessage | undefined,
  over: Record<string, unknown> = {},
) {
  return {
    ...base,
    type: "result",
    subtype: "success",
    duration_ms: 1200,
    duration_api_ms: 900,
    is_error: false,
    num_turns: 1,
    result: "Done.",
    stop_reason: "end_turn",
    total_cost_usd: 0.1,
    usage: {
      input_tokens: 100,
      output_tokens: 50,
      cache_read_input_tokens: 1000,
      cache_creation_input_tokens: 10,
    },
    modelUsage: {},
    permission_denials: [],
    ...(u?.uuid !== undefined && {
      user_message_uuid: u.uuid,
      user_message_uuids: [u.uuid],
    }),
    ...over,
  };
}

// backgroundTasks is Claude Code's list of the live background tasks.
function backgroundTasks(ids: string[]) {
  return {
    ...base,
    type: "system",
    subtype: "background_tasks_changed",
    tasks: ids.map((id) => ({
      task_id: id,
      run_id: `run_${id}`,
      task_type: "local_bash",
      description: `task ${id}`,
    })),
  };
}

// settle is waitFor's poll step.
function settle(ms: number): Promise<void> {
  return new Promise((r) => realSetTimeout(r, ms));
}

// waitFor polls until pred holds.
async function waitFor(pred: () => boolean, what: string): Promise<void> {
  const deadline = realNow() + 30_000;
  while (!pred()) {
    if (realNow() > deadline) throw new Error(`timed out waiting for ${what}`);
    await settle(10);
  }
}

function messageText(u: SDKUserMessage | undefined): unknown {
  return u?.message.content;
}

const suggestions: PermissionUpdate[] = [
  {
    type: "addRules",
    rules: [{ toolName: "Bash", ruleContent: "go test:*" }],
    behavior: "allow",
    destination: "localSettings",
  },
];

describe("stdio loop against a stand-in SDK", () => {
  it("[docs only] runs turns with tools, a permission, a question, a plan, an interrupt, a crash and a resume", async () => {
    const answers: Record<string, PermissionResult> = {};
    const seen: Record<string, unknown> = {};
    const sdk = fakeSDK([
      async (ctx) => {
        // Turn 1: text, an unknown message, a tool call that needs permission.
        let u = await ctx.next();
        seen.first = messageText(u);
        seen.firstUuid = u?.uuid;
        ctx.emit({
          ...base,
          type: "system",
          subtype: "init",
          cwd: CWD,
          model: "claude-opus-5-5",
          permissionMode: "auto",
          tools: [],
          mcp_servers: [],
          apiKeySource: "none",
          claude_code_version: "2.1.240",
          slash_commands: [],
          output_style: "default",
          skills: [],
          plugins: [],
        });
        ctx.emit({
          ...base,
          type: "stream_event",
          parent_tool_use_id: null,
          event: { type: "message_start", message: { id: "msg_1" } },
        });
        ctx.emit({
          ...base,
          type: "stream_event",
          parent_tool_use_id: null,
          event: {
            type: "content_block_delta",
            index: 0,
            delta: { type: "text_delta", text: "Running " },
          },
        });
        ctx.emit({
          ...base,
          type: "stream_event",
          parent_tool_use_id: null,
          event: {
            type: "content_block_delta",
            index: 0,
            delta: { type: "text_delta", text: "the tests." },
          },
        });
        ctx.emit(
          assistant("msg_1", [{ type: "text", text: "Running the tests." }]),
        );
        ctx.emit({
          ...base,
          type: "system",
          subtype: "workspace_indexed",
          files: 1840,
        });
        ctx.emit(
          assistant("msg_1", [
            {
              type: "tool_use",
              id: "toolu_1",
              name: "Bash",
              input: { command: "go test ./...", description: "Run tests" },
            },
          ]),
        );
        answers.bash = await ctx.ask(
          "Bash",
          { command: "go test ./...", description: "Run tests" },
          { toolUseID: "toolu_1", requestId: "req_1", suggestions },
        );
        ctx.emit({
          ...base,
          type: "user",
          parent_tool_use_id: null,
          message: {
            role: "user",
            content: [
              {
                type: "tool_result",
                tool_use_id: "toolu_1",
                content: "ok",
                is_error: false,
              },
            ],
          },
          tool_use_result: { stdout: "ok", stderr: "", interrupted: false },
        });
        ctx.emit(result(u));

        // Turn 2: a question, then a plan approval.
        u = await ctx.next();
        ctx.emit(
          assistant("msg_2", [
            {
              type: "tool_use",
              id: "toolu_2",
              name: "AskUserQuestion",
              input: {},
            },
          ]),
        );
        answers.question = await ctx.ask(
          "AskUserQuestion",
          {
            questions: [
              {
                question: "Which key?",
                header: "Key",
                multiSelect: false,
                options: [
                  { label: "SHA", description: "a" },
                  { label: "SHA + config", description: "b" },
                ],
              },
            ],
          },
          { toolUseID: "toolu_2", requestId: "req_2" },
        );
        ctx.emit(
          assistant("msg_2b", [
            {
              type: "tool_use",
              id: "toolu_3",
              name: "ExitPlanMode",
              input: {},
            },
          ]),
        );
        answers.plan = await ctx.ask(
          "ExitPlanMode",
          { plan: "# Plan\n1. Do it." },
          { toolUseID: "toolu_3", requestId: "req_3" },
        );
        ctx.emit(result(u, { total_cost_usd: 0.25 }));

        // Turn 3: interrupted while a permission waits.
        u = await ctx.next();
        ctx.emit(
          assistant("msg_3", [
            {
              type: "tool_use",
              id: "toolu_4",
              name: "Bash",
              input: { command: "rm -rf build" },
            },
          ]),
        );
        const interrupted = ctx.interrupted();
        answers.interrupted = await ctx.ask(
          "Bash",
          { command: "rm -rf build" },
          { toolUseID: "toolu_4", requestId: "req_4" },
        );
        await interrupted;
        ctx.emit({
          ...base,
          type: "user",
          parent_tool_use_id: null,
          message: {
            role: "user",
            content: [
              {
                type: "tool_result",
                tool_use_id: "toolu_4",
                content: "Interrupted",
                is_error: true,
              },
            ],
          },
        });
        ctx.emit(
          result(u, {
            subtype: "error_during_execution",
            is_error: true,
            errors: [],
            total_cost_usd: 0.3,
          }),
        );

        // Turn 4: Claude Code dies mid-turn.
        await ctx.next();
        ctx.emit(
          assistant("msg_4", [
            {
              type: "tool_use",
              id: "toolu_5",
              name: "Read",
              input: { file_path: `${CWD}/go.mod` },
            },
          ]),
        );
        throw new Error("Claude Code process exited with code 1");
      },
      async (ctx) => {
        // The next message resumes the session in a new query.
        seen.resumeOptions = {
          resume: ctx.options.resume,
          sessionId: ctx.options.sessionId,
        };
        const u = await ctx.next();
        ctx.emit(result(u, { total_cost_usd: 0.35 }));
        await ctx.next();
      },
    ]);
    const h = harness(sdk.query);
    h.raw("{oops");
    expect((await h.kind("notice")).data).toMatchObject({
      code: "sidecar_bad_command",
      params: { reason: "not_json" },
    });
    h.start();

    // Turn 1.
    const m1 = h.send("message.send", {
      messageId: "0193a8f2-6000-7000-8000-000000000001",
      text: "Run the tests.",
      origin: "user",
    });
    expect((await h.kind("session.started")).data).toEqual({
      provider: "claude",
      claudeAuth: "subscription_token",
      model: "claude-opus-5-5",
      mode: "auto",
      providerSessionId: SID,
      cwd: CWD,
    });
    expect((await h.kind("assistant.text_delta")).data).toEqual({
      blockId: "msg_1:0",
      text: "Running ",
    });
    expect((await h.kind("assistant.text")).data).toEqual({
      blockId: "msg_1:0",
      text: "Running the tests.",
    });
    expect((await h.kind("provider.passthrough")).data).toMatchObject({
      provider: "claude",
      name: "system/workspace_indexed",
    });
    expect((await h.kind("tool.started")).data).toMatchObject({
      toolId: "toolu_1",
      kind: "bash",
      command: "go test ./...",
    });
    const perm = await h.kind("permission.requested");
    expect(perm.data).toMatchObject({
      requestId: "req_1",
      toolId: "toolu_1",
      kind: "command",
      mode: "auto",
      canAlwaysAllow: true,
      cwd: CWD,
    });
    h.send("permission.reply", { requestId: "nope", decision: "allow_once" });
    expect((await h.kind("notice")).data).toMatchObject({
      code: "sidecar_reply_not_pending",
      params: { requestId: "nope", reason: "unknown" },
    });
    h.send("permission.reply", {
      requestId: "req_1",
      decision: "allow_always",
    });
    expect((await h.kind("tool.finished")).data).toMatchObject({
      toolId: "toolu_1",
      status: "ok",
      output: "ok",
    });
    const end1 = await h.kind("turn.ended");
    expect(end1.data).toEqual({
      outcome: "completed",
      durationMs: 1200,
      usage: {
        inputTokens: 100,
        outputTokens: 50,
        cacheReadTokens: 1000,
        cacheWriteTokens: 10,
      },
      costUsd: 0.1,
    });
    expect(seen.first).toBe("Run the tests.");
    expect(seen.firstUuid).toBe("0193a8f2-6000-7000-8000-000000000001");
    expect(answers.bash).toEqual({
      behavior: "allow",
      updatedInput: { command: "go test ./...", description: "Run tests" },
      updatedPermissions: [{ ...suggestions[0], destination: "session" }],
    });
    // The same reply again: already answered, not applied twice.
    h.send("permission.reply", { requestId: "req_1", decision: "deny" });
    expect((await h.kind("notice")).data).toMatchObject({
      params: { requestId: "req_1", reason: "answered" },
    });

    // Settings between turns.
    h.send("settings.set", { mode: "plan", model: "claude-sonnet-4-5" });
    await waitFor(
      () => sdk.calls[0].modes.length > 0 && sdk.calls[0].models.length > 0,
      "the mode and model set",
    );
    expect(sdk.calls[0].modes).toEqual(["plan"]);
    expect(sdk.calls[0].models).toEqual(["claude-sonnet-4-5"]);

    // Turn 2.
    h.send("message.send", {
      messageId: "msg-2",
      text: "Plan it.",
      origin: "user",
    });
    const q = await h.kind("question.asked");
    expect(q.data).toEqual({
      requestId: "req_2",
      toolId: "toolu_2",
      questions: [
        {
          id: "q0",
          header: "Key",
          text: "Which key?",
          multiSelect: false,
          options: [
            { id: "o0", label: "SHA", description: "a" },
            { id: "o1", label: "SHA + config", description: "b" },
          ],
        },
      ],
    });
    h.send("question.reply", {
      requestId: "req_2",
      answers: [{ questionId: "q0", optionIds: ["o1"] }],
    });
    const plan = await h.kind("plan.proposed");
    expect(plan.data).toEqual({
      requestId: "req_3",
      toolId: "toolu_3",
      plan: "# Plan\n1. Do it.",
    });
    h.send("plan.reply", {
      requestId: "req_3",
      decision: "approved",
      mode: "auto",
    });
    expect((await h.kind("turn.ended")).data).toMatchObject({
      outcome: "completed",
      costUsd: 0.15,
    });
    expect(answers.question).toMatchObject({
      behavior: "allow",
      updatedInput: { answers: { "Which key?": "SHA + config" } },
    });
    expect(answers.plan).toMatchObject({
      behavior: "allow",
      updatedPermissions: [
        { type: "setMode", mode: "auto", destination: "session" },
      ],
    });

    // Turn 3: interrupt while the permission waits.
    h.send("message.send", {
      messageId: "msg-3",
      text: "Clean up.",
      origin: "user",
    });
    const p4 = await h.kind("permission.requested");
    // After the approved plan the session continues in auto.
    expect(p4.data).toMatchObject({ requestId: "req_4", mode: "auto" });
    h.send("turn.interrupt", {});
    expect((await h.kind("tool.finished")).data).toMatchObject({
      toolId: "toolu_4",
      status: "interrupted",
    });
    expect((await h.kind("turn.ended")).data).toMatchObject({
      outcome: "interrupted",
      costUsd: 0.05,
    });
    expect(answers.interrupted).toEqual({
      behavior: "deny",
      message: "Interrupted by the user.",
      interrupt: true,
    });

    // Turn 4: the query dies; the turn fails, the process stays usable.
    h.send("message.send", {
      messageId: "msg-4",
      text: "Read go.mod.",
      origin: "user",
    });
    expect((await h.kind("tool.started")).data).toMatchObject({
      toolId: "toolu_5",
      path: "go.mod",
    });
    expect((await h.kind("tool.finished")).data).toMatchObject({
      toolId: "toolu_5",
      status: "interrupted",
    });
    expect((await h.kind("turn.ended")).data).toMatchObject({
      outcome: "error",
      errorCode: "provider_exited",
    });

    // Turn 5: a new query resumes the session.
    h.send("message.send", {
      messageId: "msg-5",
      text: "Again.",
      origin: "user",
    });
    expect((await h.kind("turn.ended")).data).toMatchObject({
      outcome: "completed",
      costUsd: 0.05,
    });
    expect(seen.resumeOptions).toEqual({ resume: SID, sessionId: undefined });

    await h.close();
    expect(sdk.calls[1].closed).toBe(true);
    for (const d of h.drafts) expect(draftErrors(d), d.kind).toEqual([]);
    // Turn ends match the messages sent, one each.
    expect(h.drafts.filter((d) => d.kind === "turn.ended")).toHaveLength(5);
    expect(h.drafts.filter((d) => d.cmd === m1)).toHaveLength(0);
    expect(h.stderr()).not.toContain(SECRET);
  });

  it("[docs only] starts Claude Code with the options the architecture prescribes", async () => {
    const sdk = fakeSDK([
      async (ctx) => {
        const u = await ctx.next();
        ctx.emit(result(u));
        await ctx.next();
      },
    ]);
    const h = harness(sdk.query);
    h.start({
      modeCap: "auto",
      additionalDirectories: ["/srv/flow-home/cache"],
    });
    h.send("message.send", { messageId: "m", text: "hi", origin: "user" });
    await h.kind("turn.ended");
    await h.close();
    const o = sdk.calls[0].options;
    expect(o).toMatchObject({
      cwd: CWD,
      sessionId: SID,
      pathToClaudeCodeExecutable: "/usr/local/bin/claude",
      includePartialMessages: true,
      settingSources: ["user", "project", "local"],
      settings: "/etc/flow/claude-settings.json",
      systemPrompt: { type: "preset", preset: "claude_code" },
      permissionMode: "auto",
      additionalDirectories: ["/srv/flow-home/cache"],
      mcpServers: {
        flow: {
          type: "stdio",
          command: "/opt/flow/bin/flowd",
          args: ["mcp"],
          env: { BACKEND_MCP_TOKEN: "t" },
        },
      },
      mcpServersDelivery: "initialize",
    });
    expect(o.resume).toBeUndefined();
    // No mode Flow runs needs the SDK's bypass.
    expect(o.allowDangerouslySkipPermissions).toBeUndefined();
    expect(o.extraArgs).toEqual({ "thinking-display": "summarized" });
    // A start without a role: no subagent definitions, Claude Code's own
    // prompt.
    expect(o.agents).toBeUndefined();
    expect(o.systemPrompt).toEqual({ type: "preset", preset: "claude_code" });
    expect(o.env).toMatchObject({
      PATH: "/usr/bin",
      ANTHROPIC_API_KEY: SECRET,
      CLAUDE_CODE_ENTRYPOINT: "sdk-ts",
      CLAUDE_AGENT_SDK_CLIENT_APP: "flow/0.1.0",
      DISABLE_AUTOUPDATER: "1",
      CLAUDE_CODE_DISABLE_AGENT_VIEW: "1",
      CLAUDE_CODE_EXPERIMENTAL_AGENT_TEAMS: "0",
      CLAUDE_CODE_DISABLE_OFFICIAL_MARKETPLACE_AUTOINSTALL: "1",
    });
    // Exactly this: SendMessage stays, it continues the session's subagents.
    expect(o.disallowedTools).toEqual(["ListAgents"]);
    // The irreversible guard's Bash matcher, one PreToolUse matcher for both
    // names of the subagent tool, the one for the lead's own tools, and the
    // one that notes where a Bash call runs, last.
    const pre = o.hooks?.PreToolUse;
    expect(pre).toHaveLength(4);
    expect(pre?.[0].matcher).toBe("Bash|Monitor");
    expect(pre?.[1].matcher).toBe("Agent|Task");
    expect(pre?.[1].hooks).toHaveLength(1);
    expect(pre?.[2].matcher).toBe(
      "mcp__flow__deploy|mcp__flow__deploy_status|mcp__flow__end_session",
    );
    expect(pre?.[2].onFailure).toBe("block");
    expect(pre?.[3].matcher).toBe("Bash");
    // A failed hook blocks the call instead of letting it run as the model
    // wrote it.
    expect(pre?.[0].onFailure).toBe("block");
    expect(pre?.[1].onFailure).toBe("block");
  });

  it("asks flowd before a shell command and releases it with the turn, the task or the query", async () => {
    const f = await FakeFlowd.start();
    try {
      const signal = new AbortController().signal;
      // The first Bash matcher past the guards, which block on failure.
      const hookOf = (o: Options, event: "PreToolUse" | "PostToolUse") => {
        const m = o.hooks?.[event]?.find(
          (x) => x.matcher === "Bash" && x.onFailure !== "block",
        );
        if (m === undefined) throw new Error(`no Bash ${event} hook`);
        return m.hooks[0];
      };
      const call = (event: "PreToolUse" | "PostToolUse", id: string) =>
        ({
          session_id: SID,
          transcript_path: "/t",
          cwd: CWD,
          hook_event_name: event,
          tool_name: "Bash",
          tool_input: { command: "make check", run_in_background: true },
          tool_use_id: id,
          tool_response: { backgroundTaskId: "bash_1" },
        }) as unknown as HookInput;
      const admitted = async (o: Options, id: string) => {
        const p = hookOf(o, "PreToolUse")(call("PreToolUse", id), id, {
          signal,
        });
        const c = await f.next();
        c.answer({ admitted: true, waitedMs: 0, heavy: true });
        expect(await p).toEqual({});
        return c;
      };
      let last: Promise<void> | undefined;
      const sdk = fakeSDK([
        async (ctx) => {
          const u = await ctx.next();
          // A heavy background command, and a call that gets no PostToolUse.
          const bg = await admitted(ctx.options, "toolu_1");
          await hookOf(ctx.options, "PostToolUse")(
            call("PostToolUse", "toolu_1"),
            "toolu_1",
            { signal },
          );
          const lost = await admitted(ctx.options, "toolu_2");
          ctx.emit(result(u));
          await lost.closed;
          expect(lost.reportedDone()).toBe(false);
          expect(bg.isClosed()).toBe(false);
          ctx.emit({
            ...base,
            type: "system",
            subtype: "task_notification",
            task_id: "bash_1",
            tool_use_id: "toolu_1",
            status: "completed",
            summary: "done",
          });
          await bg.closed;
          expect(bg.reportedDone()).toBe(true);
          // One still running when the query goes.
          const third = await admitted(ctx.options, "toolu_3");
          last = third.closed.then(() => {
            expect(third.reportedDone()).toBe(false);
          });
          await ctx.next();
        },
      ]);
      const h = harness(sdk.query);
      h.start({ admitSocket: f.path });
      h.send("message.send", { messageId: "m", text: "hi", origin: "user" });
      await h.kind("turn.ended");
      await waitFor(() => last !== undefined, "the third call");
      await h.close();
      await last;
    } finally {
      await f.stop();
    }
  });

  it("holds no admission ticket while the owner decides on a shell command", async () => {
    const f = await FakeFlowd.start();
    try {
      const signal = new AbortController().signal;
      let first: AdmitCall | undefined;
      let again: AdmitCall | undefined;
      let answer: unknown;
      const sdk = fakeSDK([
        async (ctx) => {
          const u = await ctx.next();
          ctx.emit(
            assistant("msg_a", [
              {
                type: "tool_use",
                id: "toolu_1",
                name: "Bash",
                input: { command: "make check" },
              },
            ]),
          );
          const m = ctx.options.hooks?.PreToolUse?.find(
            (x) => x.matcher === "Bash" && x.onFailure !== "block",
          );
          if (m === undefined) throw new Error("no Bash PreToolUse hook");
          const p = m.hooks[0](
            {
              session_id: SID,
              transcript_path: "/t",
              cwd: CWD,
              hook_event_name: "PreToolUse",
              tool_name: "Bash",
              tool_input: { command: "make check" },
              tool_use_id: "toolu_1",
            } as HookInput,
            "toolu_1",
            { signal },
          );
          first = await f.next();
          first.answer({ admitted: true, waitedMs: 0, heavy: true });
          await p;
          const asked = ctx.ask(
            "Bash",
            { command: "make check" },
            { toolUseID: "toolu_1", requestId: "req_1" },
          );
          again = await f.next();
          again.answer({ admitted: true, waitedMs: 0, heavy: true });
          answer = await asked;
          ctx.emit(result(u));
          await ctx.next();
        },
      ]);
      const h = harness(sdk.query);
      h.start({ admitSocket: f.path });
      h.send("message.send", { messageId: "m", text: "hi", origin: "user" });
      await h.kind("permission.requested");
      // Released while the prompt is open: the command is not running.
      await first?.closed;
      expect(first?.reportedDone()).toBe(false);
      h.send("permission.reply", {
        requestId: "req_1",
        decision: "allow_once",
      });
      await h.kind("turn.ended");
      expect(answer).toMatchObject({ behavior: "allow" });
      expect(again?.req).toEqual(first?.req);
      // The turn's end releases the second ticket.
      await again?.closed;
      await h.close();
    } finally {
      await f.stop();
    }
  });

  it("sets the model and effort of every subagent call by the policy", async () => {
    const sdk = fakeSDK([
      async (ctx) => {
        const u = await ctx.next();
        ctx.emit(result(u));
        await ctx.next();
      },
    ]);
    const h = harness(sdk.query);
    h.start(ROLE);
    h.send("message.send", { messageId: "m", text: "hi", origin: "user" });
    await h.kind("turn.ended");
    await h.close();
    const hook = sdk.calls[0].options.hooks?.PreToolUse?.find(
      (m) => m.matcher === "Agent|Task",
    )?.hooks[0];
    expect(hook).toBeDefined();
    const signal = new AbortController().signal;
    const call = (
      tool_name: string,
      tool_input: unknown,
      permission_mode?: string,
    ) =>
      hook!(
        {
          session_id: SID,
          transcript_path: "/tmp/t.jsonl",
          cwd: CWD,
          ...(permission_mode !== undefined && { permission_mode }),
          hook_event_name: "PreToolUse",
          tool_name,
          tool_input,
          tool_use_id: "toolu_H",
        },
        "toolu_H",
        { signal },
      );

    // In auto and plan every type is allowed with the policy's input, a
    // type Flow defined as much as a built-in's name; in default none gets
    // a decision. Every call runs in the foreground.
    const cases: [Record<string, unknown>, Record<string, unknown>][] = [
      [
        {
          prompt: "p",
          subagent_type: "Explore",
          model: "opus",
          run_in_background: true,
        },
        { prompt: "p", subagent_type: "Explore", run_in_background: false },
      ],
      [
        { prompt: "p", subagent_type: "Plan", model: "haiku" },
        {
          prompt: "p",
          subagent_type: "Plan",
          effort: "low",
          run_in_background: false,
        },
      ],
      [
        { prompt: "p", subagent_type: "general-purpose", model: "opus" },
        {
          prompt: "p",
          subagent_type: "general-purpose",
          model: "haiku",
          effort: "low",
          run_in_background: false,
        },
      ],
    ];
    for (const [input, updatedInput] of cases) {
      for (const mode of ["auto", "plan"]) {
        expect(await call("Agent", input, mode)).toEqual({
          hookSpecificOutput: {
            hookEventName: "PreToolUse",
            permissionDecision: "allow",
            updatedInput,
          },
        });
      }
      expect(await call("Agent", input, "default")).toEqual({
        hookSpecificOutput: { hookEventName: "PreToolUse", updatedInput },
      });
    }
    // A fork stays refused in every mode.
    for (const mode of ["auto", "plan", "default"]) {
      expect(
        await call("Agent", { prompt: "p", subagent_type: "fork" }, mode),
      ).toEqual({
        hookSpecificOutput: {
          hookEventName: "PreToolUse",
          permissionDecision: "deny",
          permissionDecisionReason:
            "A fork runs on this session's model and effort, which this session's role does not allow. Use a named subagent instead.",
        },
      });
    }
    // Other tools stay untouched.
    expect(
      await call("Bash", { command: "sleep 9", run_in_background: true }),
    ).toEqual({});
    expect(await call("TaskCreate", { subject: "s" })).toEqual({});
  });

  it("a background stop with no turn running stops each background task, not the query; a plain stop stops nothing", async () => {
    const sdk = fakeSDK([
      async (ctx) => {
        const u = await ctx.next();
        ctx.emit(backgroundTasks(["bash_1", "bash_2"]));
        ctx.emit(result(u));
        await ctx.next();
      },
    ]);
    const h = harness(sdk.query);
    h.start();
    h.send("message.send", { messageId: "m", text: "hi", origin: "user" });
    await h.kind("turn.ended");
    // A turn's stop that came after its turn ended ends no background work.
    // Commands run in order: once the second one stopped the tasks, the first
    // is done, and each task stands in stopped once.
    h.send("turn.interrupt", {});
    h.send("turn.interrupt", { background: true });
    await waitFor(() => sdk.calls[0].stopped.length >= 2, "two stopTask calls");
    await h.close();
    expect(sdk.calls[0].stopped).toEqual(["bash_1", "bash_2"]);
    expect(sdk.calls[0].interrupts).toBe(0);
  });

  it("a query that ends closes a background task's open calls before the task", async () => {
    const call = (id: string, name: string, parent: string | null) => ({
      ...assistant(`msg_${id}`, [{ type: "tool_use", id, name, input: {} }]),
      parent_tool_use_id: parent,
    });
    const sdk = fakeSDK([
      async (ctx) => {
        const u = await ctx.next();
        ctx.emit(call("toolu_A", "Agent", null));
        ctx.emit({
          ...base,
          type: "system",
          subtype: "task_started",
          task_id: "t1",
          tool_use_id: "toolu_A",
          description: "d",
        });
        ctx.emit(backgroundTasks(["t1"]));
        ctx.emit({
          ...base,
          type: "user",
          parent_tool_use_id: null,
          message: {
            role: "user",
            content: [
              { type: "tool_result", tool_use_id: "toolu_A", content: "x" },
            ],
          },
        });
        ctx.emit(call("toolu_B", "Bash", "toolu_A"));
        ctx.emit(result(u));
      },
    ]);
    const h = harness(sdk.query);
    h.start();
    h.send("message.send", { messageId: "m", text: "hi", origin: "user" });
    await h.kind("turn.ended");
    const finished = await h.kind("tool.finished");
    expect(finished).toMatchObject({
      parentTool: "toolu_A",
      data: { toolId: "toolu_B", status: "interrupted" },
    });
    expect((await h.kind("provider.passthrough")).data).toMatchObject({
      name: "system/task_notification",
      raw: { task_id: "t1", synthetic: true },
    });
    await h.close();
  });

  // The measured work goes out with the main thread's interrupted call, still
  // inside the turn.
  it("a query that ends inside a turn closes its calls once and reports the work", async () => {
    const sdk = fakeSDK([
      async (ctx) => {
        await ctx.next();
        const m = assistant("msg_1", [
          { type: "tool_use", id: "toolu_1", name: "Bash", input: {} },
        ]);
        Object.assign(m.message, {
          model: "opus",
          usage: { input_tokens: 10, output_tokens: 1 },
        });
        ctx.emit(m);
      },
    ]);
    const h = harness(sdk.query);
    h.start();
    h.send("message.send", { messageId: "m", text: "hi", origin: "user" });
    await h.kind("turn.ended");
    await h.close();
    const kinds = h.drafts.map((d) => d.kind);
    expect(kinds.slice(kinds.indexOf("tool.finished"))).toEqual([
      "tool.finished",
      "turn.work",
      "turn.ended",
    ]);
  });

  it("sends a message's attachments as image blocks before its text; one without stays plain text", async () => {
    const dir = mkdtempSync(join(tmpdir(), "flow-att-"));
    const png = Buffer.from([
      0x89, 0x50, 0x4e, 0x47, 0x0d, 0x0a, 0x1a, 0x0a, 7,
    ]);
    writeFileSync(join(dir, "img-1"), png);
    const recordPath = join(mkdtempSync(join(tmpdir(), "flow-rec-")), "r");
    const got: SDKUserMessage[] = [];
    const sdk = fakeSDK([
      async (ctx) => {
        for (;;) {
          const u = await ctx.next();
          if (u === undefined) return;
          got.push(u);
          ctx.emit(result(u));
        }
      },
    ]);
    const h = harness(sdk.query, { recordPath });
    h.start({ attachmentsDir: dir });
    const attachment = {
      id: "img-1",
      name: "shot.gif",
      mediaType: "image/gif",
      size: png.length,
    };
    h.send("message.send", {
      messageId: "m1",
      text: "look",
      origin: "user",
      attachments: [attachment],
    });
    await h.kind("turn.ended");
    h.send("message.send", { messageId: "m2", text: "plain", origin: "user" });
    await h.kind("turn.ended");
    await h.close();
    expect(got.map(messageText)).toEqual([
      [
        {
          type: "image",
          source: {
            type: "base64",
            media_type: "image/png",
            data: png.toString("base64"),
          },
        },
        { type: "text", text: "look" },
      ],
      "plain",
    ]);
    const b64 = png.toString("base64");
    expect(h.lines.join("\n")).not.toContain(b64);
    expect(h.stderr()).not.toContain(b64);
    expect(readFileSync(recordPath, "utf8")).not.toContain(b64);
  });

  it("a message whose turn ended while its files were read is dropped with a notice", async () => {
    const dir = mkdtempSync(join(tmpdir(), "flow-att-"));
    writeFileSync(
      join(dir, "img-1"),
      Buffer.from([0x89, 0x50, 0x4e, 0x47, 0x0d, 0x0a, 0x1a, 0x0a, 7]),
    );
    const got: SDKUserMessage[] = [];
    let exit = () => {};
    const exitDue = new Promise<void>((r) => (exit = r));
    const sdk = fakeSDK([
      async (ctx) => {
        const u = await ctx.next();
        got.push(u!);
        ctx.emit(result(u));
        // Claude Code exits while the next message's files are read.
        await exitDue;
      },
    ]);
    const h = harness(sdk.query);
    h.start({ attachmentsDir: dir });
    h.send("message.send", { messageId: "m0", text: "first", origin: "user" });
    await h.kind("turn.ended");
    let release = () => {};
    attachmentReads.held = 0;
    attachmentReads.gate = new Promise<void>((r) => (release = r));
    const cmd = h.send("message.send", {
      messageId: "m1",
      text: "look",
      origin: "user",
      attachments: [
        { id: "img-1", name: "a.png", mediaType: "image/png", size: 9 },
      ],
    });
    try {
      await waitFor(() => attachmentReads.held === 1, "the read held");
      exit();
      expect((await h.kind("turn.ended")).data).toMatchObject({
        outcome: "error",
        errorCode: "provider_exited",
      });
    } finally {
      attachmentReads.gate = undefined;
      release();
    }
    const n = await h.kind("notice");
    expect(n.cmd).toBe(cmd);
    expect(n.data).toEqual({
      code: "sidecar_message_dropped",
      level: "warning",
      params: { messageId: "m1" },
    });
    await h.close();
    expect(got.map(messageText)).toEqual(["first"]);
    expect(sdk.calls).toHaveLength(1);
  });

  it("fails the turn of a message whose attachment cannot be read, with no attachment dropped silently", async () => {
    const dir = mkdtempSync(join(tmpdir(), "flow-att-"));
    writeFileSync(join(dir, "doc"), "not an image");
    const got: SDKUserMessage[] = [];
    const sdk = fakeSDK([
      async (ctx) => {
        const u = await ctx.next();
        if (u !== undefined) {
          got.push(u);
          ctx.emit(result(u));
        }
        await ctx.next();
      },
    ]);
    const h = harness(sdk.query);
    h.start({ attachmentsDir: dir });
    const cmd = h.send("message.send", {
      messageId: "m1",
      text: "look",
      origin: "user",
      attachments: [
        { id: "doc", name: "a.png", mediaType: "image/png", size: 12 },
      ],
    });
    const n = await h.kind("notice");
    expect(n.cmd).toBe(cmd);
    expect(n.data).toMatchObject({
      code: "sidecar_attachment_failed",
      level: "error",
      params: { messageId: "m1" },
    });
    expect((n.data as { params: { reason: string } }).params.reason).toMatch(
      /doc/,
    );
    expect((await h.kind("turn.ended")).data).toMatchObject({
      outcome: "error",
      errorCode: "attachment_failed",
    });
    // No query started for it; the next message starts its turn as usual.
    expect(sdk.calls).toHaveLength(0);
    h.send("message.send", { messageId: "m2", text: "again", origin: "user" });
    expect((await h.kind("turn.ended")).data).toMatchObject({
      outcome: "completed",
    });
    await h.close();
    expect(got.map(messageText)).toEqual(["again"]);
  });

  it("[docs only] a resume start passes resume, never sessionId", async () => {
    const sdk = fakeSDK([
      async (ctx) => {
        const u = await ctx.next();
        ctx.emit(
          result(u, {
            total_cost_usd: 1.5,
            modelUsage: {
              opus: { inputTokens: 150, outputTokens: 30, costUSD: 1.5 },
            },
          }),
        );
        await ctx.next();
      },
    ]);
    const h = harness(sdk.query);
    h.start({
      resume: true,
      priorCostUsd: 1.2,
      priorModelUsage: [
        { model: "opus", inputTokens: 100, outputTokens: 20, costUsd: 1.2 },
      ],
    });
    h.send("message.send", { messageId: "m", text: "hi", origin: "user" });
    expect((await h.kind("turn.ended")).data).toMatchObject({
      costUsd: 0.3,
      models: [
        { model: "opus", inputTokens: 50, outputTokens: 10, costUsd: 0.3 },
      ],
    });
    await h.close();
    expect(sdk.calls[0].options.resume).toBe(SID);
    expect(sdk.calls[0].options.sessionId).toBeUndefined();
  });

  it("a fork's first start forks the spec session under its own id, from the spec session's totals; a restart resumes its own", async () => {
    const SPEC = "0193a8f2-5d1e-7c3a-9b2e-000000000001";
    const sdk = fakeSDK([
      async (ctx) => {
        const u = await ctx.next();
        ctx.emit(init());
        // The forked transcript's totals carry the spec session's 1.2.
        ctx.emit(
          result(u, {
            total_cost_usd: 1.5,
            modelUsage: {
              opus: { inputTokens: 150, outputTokens: 30, costUSD: 1.5 },
            },
          }),
        );
        await ctx.next();
        throw new Error("exited");
      },
      async (ctx) => {
        const u = await ctx.next();
        ctx.emit(result(u));
        await ctx.next();
      },
    ]);
    const h = harness(sdk.query);
    h.start({
      resume: false,
      forkOf: SPEC,
      priorCostUsd: 1.2,
      priorModelUsage: [
        { model: "opus", inputTokens: 100, outputTokens: 20, costUsd: 1.2 },
      ],
    });
    h.send("message.send", { messageId: "m1", text: "hi", origin: "user" });
    expect((await h.kind("turn.ended")).data).toMatchObject({
      costUsd: 0.3,
      models: [
        { model: "opus", inputTokens: 50, outputTokens: 10, costUsd: 0.3 },
      ],
    });
    h.send("message.send", { messageId: "m2", text: "b", origin: "user" });
    await waitFor(
      () => h.drafts.filter((d) => d.kind === "turn.ended").length >= 2,
      "the second turn's end",
    );
    h.send("message.send", { messageId: "m3", text: "c", origin: "user" });
    await waitFor(
      () => h.drafts.filter((d) => d.kind === "turn.ended").length >= 3,
      "the third turn's end",
    );
    await h.close();
    expect(sdk.calls[0].options).toMatchObject({
      resume: SPEC,
      forkSession: true,
      sessionId: SID,
    });
    expect(sdk.calls[1].options.resume).toBe(SID);
    expect(sdk.calls[1].options.forkSession).toBeUndefined();
    expect(sdk.calls[1].options.sessionId).toBeUndefined();
  });

  it("refuses forkOf on a resume start", () => {
    const data = {
      sessionId: SID,
      resume: true,
      cwd: CWD,
      mode: "auto",
      claudeExecutable: "/usr/local/bin/claude",
      settingsPath: "/etc/flow/claude-settings.json",
    };
    expect(typeof parseStartSpec({ ...data, resume: false, forkOf: "x" })).toBe(
      "object",
    );
    expect(parseStartSpec({ ...data, forkOf: "x" })).toBe("forkOf");
    expect(parseStartSpec({ ...data, resume: false, forkOf: "" })).toBe(
      "forkOf",
    );
  });

  it("[docs only] shows concurrent requests one at a time; a withdrawn one is denied without a draft", async () => {
    const got: Record<string, PermissionResult> = {};
    let withdraw: (() => void) | undefined;
    const sdk = fakeSDK([
      async (ctx) => {
        const u = await ctx.next();
        ctx.emit(
          assistant("msg_c", [
            {
              type: "tool_use",
              id: "toolu_a",
              name: "Bash",
              input: { command: "a" },
            },
            {
              type: "tool_use",
              id: "toolu_b",
              name: "Bash",
              input: { command: "b" },
            },
            {
              type: "tool_use",
              id: "toolu_c",
              name: "Bash",
              input: { command: "c" },
            },
          ]),
        );
        const ac = new AbortController();
        withdraw = () => ac.abort();
        const canUseTool = ctx.options.canUseTool;
        if (canUseTool === undefined) throw new Error("no canUseTool");
        const [a, b, c] = await Promise.all([
          ctx.ask(
            "Bash",
            { command: "a" },
            { toolUseID: "toolu_a", requestId: "req_a" },
          ),
          canUseTool(
            "Bash",
            { command: "b" },
            { signal: ac.signal, toolUseID: "toolu_b", requestId: "req_b" },
          ),
          ctx.ask(
            "Bash",
            { command: "c" },
            { toolUseID: "toolu_c", requestId: "req_c" },
          ),
        ]);
        Object.assign(got, { a, b, c });
        ctx.emit(result(u));
        await ctx.next();
      },
    ]);
    const h = harness(sdk.query);
    h.start();
    h.send("message.send", { messageId: "m", text: "hi", origin: "user" });
    expect((await h.kind("permission.requested")).data).toMatchObject({
      requestId: "req_a",
    });
    // One request at a time: b and c wait, with their rows out. The notice
    // comes after whatever the sidecar wrote before the reply.
    await h.until(
      (d) =>
        d.kind === "tool.started" &&
        (d.data as { toolId: string }).toolId === "toolu_c",
      "c's row",
    );
    h.send("permission.reply", { requestId: "nope", decision: "allow_once" });
    expect((await h.kind("notice")).data).toMatchObject({
      code: "sidecar_reply_not_pending",
      params: { requestId: "nope", reason: "unknown" },
    });
    expect(
      h.drafts.filter((d) => d.kind === "permission.requested"),
    ).toHaveLength(1);
    h.send("permission.reply", { requestId: "req_a", decision: "allow_once" });
    expect((await h.kind("permission.requested")).data).toMatchObject({
      requestId: "req_b",
    });
    // The SDK withdraws b while it is shown, c queued: b is closed as
    // expired (the host frees its slot), then c follows at once.
    withdraw?.();
    const next = await h.until(
      (d) =>
        d.kind === "permission.resolved" || d.kind === "permission.requested",
      "expired b",
    );
    expect(next).toEqual({
      kind: "permission.resolved",
      data: { requestId: "req_b", decision: "expired" },
    });
    expect((await h.kind("permission.requested")).data).toMatchObject({
      requestId: "req_c",
    });
    // A late reply for b is acknowledged, not applied.
    h.send("permission.reply", { requestId: "req_b", decision: "allow_once" });
    expect((await h.kind("notice")).data).toMatchObject({
      code: "sidecar_reply_not_pending",
      params: { requestId: "req_b", reason: "answered" },
    });
    h.send("permission.reply", {
      requestId: "req_c",
      decision: "deny",
      message: "no",
    });
    await h.kind("turn.ended");
    await h.close();
    expect(got.a).toMatchObject({ behavior: "allow" });
    expect(got.b).toMatchObject({ behavior: "deny", interrupt: true });
    expect(got.c).toEqual({ behavior: "deny", message: "no" });
    expect(h.drafts.filter((d) => d.kind.endsWith(".resolved"))).toHaveLength(
      1,
    );
  });

  it("review 6 and 7: a cap from settings.set reaches requests; a refused mode is undone, for a restarted query too", async () => {
    const sdk = fakeSDK([
      async (ctx) => {
        const u = await ctx.next();
        ctx.emit(result(u));
        await ctx.next();
        ctx.emit(
          assistant("msg_k", [
            {
              type: "tool_use",
              id: "toolu_k",
              name: "Bash",
              input: { command: "x" },
            },
          ]),
        );
        await ctx.ask(
          "Bash",
          { command: "x" },
          { toolUseID: "toolu_k", requestId: "req_k" },
        );
        throw new Error("exited");
      },
      async (ctx) => {
        const u = await ctx.next();
        ctx.emit(result(u));
        await ctx.next();
      },
    ]);
    // The SDK refuses the change to auto.
    const query: QueryFn = (params) => {
      const q = sdk.query(params);
      const set = q.setPermissionMode.bind(q);
      return Object.assign(q, {
        setPermissionMode: async (
          mode: Parameters<Query["setPermissionMode"]>[0],
        ) => {
          if (mode === "auto") throw new Error("refused");
          return set(mode);
        },
      });
    };
    const h = harness(query);
    h.start({ mode: "plan", modeCap: "plan" });
    h.send("message.send", { messageId: "m1", text: "a", origin: "user" });
    await h.kind("turn.ended");
    const cmd = h.send("settings.set", { mode: "auto", modeCap: "auto" });
    expect(await h.kind("notice")).toMatchObject({
      cmd,
      data: { code: "mode_change_failed" },
    });
    expect(await h.kind("session.settings")).toMatchObject({
      cmd,
      data: { mode: "plan" },
    });
    h.send("message.send", { messageId: "m2", text: "b", origin: "user" });
    expect((await h.kind("permission.requested")).data).toMatchObject({
      mode: "plan",
      modeCap: "auto",
    });
    h.send("permission.reply", { requestId: "req_k", decision: "allow_once" });
    await h.kind("turn.ended");
    h.send("message.send", { messageId: "m3", text: "c", origin: "user" });
    await h.kind("turn.ended");
    await h.close();
    expect(sdk.calls[1].options.permissionMode).toBe("plan");
  });

  it("puts Flow's mode back when init reports one Flow has none for, again after the SDK reported a mode Flow has", async () => {
    const status = (permissionMode: string) => ({
      ...base,
      type: "system",
      subtype: "status",
      status: null,
      permissionMode,
    });
    const sdk = fakeSDK([
      async (ctx) => {
        const u = await ctx.next();
        // acceptEdits and bypassPermissions have no Flow mode either.
        ctx.emit({ ...init(), permissionMode: "acceptEdits" });
        ctx.emit(result(u));
        const v = await ctx.next();
        ctx.emit(status("auto"));
        ctx.emit(status("bypassPermissions"));
        ctx.emit(result(v));
        await ctx.next();
      },
    ]);
    const h = harness(sdk.query);
    h.start({ mode: "auto" });
    h.send("message.send", { messageId: "m1", text: "a", origin: "user" });
    await h.kind("turn.ended");
    h.send("message.send", { messageId: "m2", text: "b", origin: "user" });
    await waitFor(
      () => h.drafts.filter((d) => d.kind === "turn.ended").length >= 2,
      "the second turn's end",
    );
    await waitFor(
      () => sdk.calls[0].modes.length === 2,
      "the second re-assert",
    );
    await h.close();
    expect(sdk.calls[0].modes).toEqual(["auto", "auto"]);
    expect(
      h.drafts.filter(
        (d) =>
          d.kind === "notice" &&
          (d.data as { code: string }).code === "mode_unmapped",
      ),
    ).toEqual([]);
  });

  it("a build from a spec takes no plan the SDK reports: auto goes back, the owner sees no plan", async () => {
    const sdk = fakeSDK([
      async (ctx) => {
        const u = await ctx.next();
        ctx.emit({ ...init(), permissionMode: "plan" });
        ctx.emit({
          ...base,
          type: "system",
          subtype: "status",
          status: null,
          permissionMode: "plan",
        });
        ctx.emit(result(u));
        await ctx.next();
      },
    ]);
    const h = harness(sdk.query);
    h.start({ mode: "auto", fromSpec: true });
    h.send("message.send", { messageId: "m1", text: "a", origin: "user" });
    await h.kind("turn.ended");
    await waitFor(() => sdk.calls[0].modes.length >= 1, "the re-assert");
    await h.close();
    expect(sdk.calls[0].modes[0]).toBe("auto");
    expect(
      h.drafts.filter(
        (d) =>
          (d.kind === "session.settings" || d.kind === "session.started") &&
          (d.data as { mode?: string }).mode === "plan",
      ),
    ).toEqual([]);
    expect(h.drafts.filter((d) => d.kind === "notice")).toEqual([]);
  });

  it("a build from a spec whose SDK stays in plan tells the owner once, never takes plan", async () => {
    const sdk = fakeSDK([
      async (ctx) => {
        const u = await ctx.next();
        ctx.emit({ ...init(), permissionMode: "plan" });
        ctx.emit(result(u));
        await ctx.next();
      },
    ]);
    const query: QueryFn = (params) =>
      Object.assign(sdk.query(params), {
        setPermissionMode: async () => ({ mode: "plan" }),
      });
    const h = harness(query);
    h.start({ mode: "auto", fromSpec: true });
    h.send("message.send", { messageId: "m1", text: "a", origin: "user" });
    await h.kind("turn.ended");
    await waitFor(
      () => h.drafts.some((d) => d.kind === "notice"),
      "the notice",
    );
    await h.close();
    expect(
      h.drafts
        .filter((d) => d.kind === "notice")
        .map((d) => (d.data as { code: string }).code),
    ).toEqual(["plan_refused"]);
    expect(
      h.drafts.filter(
        (d) =>
          d.kind === "session.settings" &&
          (d.data as { mode?: string }).mode === "plan",
      ),
    ).toEqual([]);
  });

  it("a build from a spec takes no plan a mode change's answer names", async () => {
    let answers = 0;
    const sdk = fakeSDK([
      async (ctx) => {
        const u = await ctx.next();
        ctx.emit(init());
        h.send("settings.set", { mode: "auto" }, "set1");
        await waitFor(() => answers >= 2, "the change and its re-assert");
        ctx.emit(result(u));
        await ctx.next();
      },
    ]);
    const query: QueryFn = (params) =>
      Object.assign(sdk.query(params), {
        // The change is answered with plan, the re-assert with auto.
        setPermissionMode: async (mode: string) => {
          answers++;
          return { mode: answers === 1 ? "plan" : mode };
        },
      });
    const h = harness(query);
    h.start({ mode: "auto", fromSpec: true });
    h.send("message.send", { messageId: "m1", text: "a", origin: "user" });
    await h.kind("turn.ended");
    await h.close();
    expect(
      h.drafts.filter(
        (d) =>
          d.kind === "session.settings" &&
          (d.data as { mode?: string }).mode === "plan",
      ),
    ).toEqual([]);
    expect(h.drafts.filter((d) => d.kind === "notice")).toEqual([]);
  });

  it("a refused model is undone on record and for the next query", async () => {
    const sdk = fakeSDK([
      async (ctx) => {
        const u = await ctx.next();
        ctx.emit(result(u));
        await ctx.next();
        throw new Error("exited");
      },
      async (ctx) => {
        const u = await ctx.next();
        ctx.emit(result(u));
        await ctx.next();
      },
    ]);
    const query: QueryFn = (params) =>
      Object.assign(sdk.query(params), {
        setModel: async () => {
          throw new Error("model not available");
        },
      });
    const h = harness(query);
    h.start({ model: "claude-opus-5-5" });
    h.send("message.send", { messageId: "m1", text: "a", origin: "user" });
    await h.kind("turn.ended");
    const cmd = h.send("settings.set", { model: "claude-nope" });
    expect(await h.kind("notice")).toMatchObject({
      cmd,
      data: { code: "model_change_failed" },
    });
    expect(await h.kind("session.settings")).toMatchObject({
      cmd,
      data: { model: "claude-opus-5-5" },
    });
    // The first query exits with the next turn; the one after starts a new
    // query on the model in force.
    h.send("message.send", { messageId: "m2", text: "b", origin: "user" });
    await h.kind("turn.ended");
    h.send("message.send", { messageId: "m3", text: "c", origin: "user" });
    await h.kind("turn.ended");
    await h.close();
    expect(sdk.calls[1].options.model).toBe("claude-opus-5-5");
  });

  it("refuses a start whose settings leave Claude Code's sandbox on", () => {
    const data = {
      sessionId: SID,
      resume: false,
      cwd: CWD,
      mode: "auto",
      claudeExecutable: "/usr/local/bin/claude",
      settingsPath: "/etc/flow/claude-settings.json",
    };
    expect(
      typeof parseStartSpec({
        ...data,
        settings: { sandbox: { enabled: false } },
      }),
    ).toBe("object");
    for (const bad of [
      null,
      {},
      { sandbox: {} },
      { sandbox: { enabled: true } },
    ]) {
      expect(parseStartSpec({ ...data, settings: bad })).toBe("settings");
    }
  });

  it("a request_secret call without a valid name or a purpose of at most 1000 characters is denied at once, its row denied", async () => {
    const bad: Record<string, unknown>[] = [
      {},
      { name: "gh/token", purpose: "push" },
      { name: "gh-token", purpose: "ä".repeat(1001) },
    ];
    const got: PermissionResult[] = [];
    let good: PermissionResult | undefined;
    const sdk = fakeSDK([
      async (ctx) => {
        const u = await ctx.next();
        for (const [i, input] of bad.entries()) {
          const id = `toolu_s${i}`;
          ctx.emit(
            assistant(`msg_s${i}`, [
              {
                type: "tool_use",
                id,
                name: "mcp__flow__request_secret",
                input,
              },
            ]),
          );
          const r = await ctx.ask("mcp__flow__request_secret", input, {
            toolUseID: id,
            requestId: `req_s${i}`,
          });
          got.push(r);
          ctx.emit({
            ...base,
            type: "user",
            parent_tool_use_id: null,
            message: {
              role: "user",
              content: [
                {
                  type: "tool_result",
                  tool_use_id: id,
                  content: r.behavior === "deny" ? r.message : "",
                  is_error: true,
                },
              ],
            },
          });
        }
        good = await ctx.ask(
          "mcp__flow__request_secret",
          { name: "gh-token", purpose: "😀".repeat(1000) },
          { toolUseID: "toolu_ok", requestId: "req_ok" },
        );
        ctx.emit(result(u));
        await ctx.next();
      },
    ]);
    const h = harness(sdk.query);
    h.start();
    h.send("message.send", { messageId: "m", text: "go", origin: "user" });
    expect((await h.kind("permission.requested")).data).toMatchObject({
      requestId: "req_ok",
      kind: "secret",
    });
    const message =
      "request_secret needs a name (lowercase letters, digits, `.`, `_`, `-`) and a purpose of at most 1000 characters. Load the tool's schema and call it again with both.";
    expect(got).toEqual(bad.map(() => ({ behavior: "deny", message })));
    const finished = h.drafts.filter((d) => d.kind === "tool.finished");
    expect(finished.map((d) => d.data)).toEqual(
      bad.map((_, i) =>
        expect.objectContaining({ toolId: `toolu_s${i}`, status: "denied" }),
      ),
    );
    expect(
      h.drafts.filter((d) => d.kind === "permission.requested"),
    ).toHaveLength(1);
    h.send("permission.reply", { requestId: "req_ok", decision: "deny" });
    await h.kind("turn.ended");
    await h.close();
    expect(good).toMatchObject({ behavior: "deny" });
  });

  it("a chat decides every tool call itself and never asks the owner", async () => {
    // The chat's directory must stand: the write check looks at its real path.
    const dir = mkdtempSync(join(tmpdir(), "flow-chat-"));
    const calls: [string, Record<string, unknown>][] = [
      ["Bash", { command: "ls" }],
      ["Edit", { file_path: `${dir}/f`, old_string: "a", new_string: "b" }],
      ["Agent", { prompt: "go" }],
      ["mcp__other__x", { prompt: "go" }],
      ["Write", { file_path: "/elsewhere/evil.svg", content: "x" }],
      ["Write", { file_path: `${dir}/../evil.svg`, content: "x" }],
      ["Write", { file_path: `${dir}/.claude/settings.json`, content: "x" }],
      ["Write", { file_path: `${dir}/sub/x.svg`, content: "x" }],
      ["Read", { file_path: `${dir}/f` }],
      ["Grep", { pattern: "x" }],
      ["Glob", { pattern: "*" }],
      ["Skill", { skill: "diagram-design" }],
      ["mcp__flow__flow_status", {}],
      ["Write", { file_path: `${dir}/diagram.svg`, content: "<svg/>" }],
    ];
    const got: PermissionResult[] = [];
    const sdk = fakeSDK([
      async (ctx) => {
        const u = await ctx.next();
        for (const [i, [name, input]] of calls.entries()) {
          got.push(
            await ctx.ask(name, input, {
              toolUseID: `toolu_${i}`,
              requestId: `req_${i}`,
            }),
          );
        }
        ctx.emit(result(u));
        await ctx.next();
      },
    ]);
    const h = harness(sdk.query);
    h.start({ chat: true, cwd: dir });
    h.send("message.send", { messageId: "m", text: "hi", origin: "user" });
    await h.kind("turn.ended");
    // A chat never asks the owner: not one of the calls reaches them.
    expect(
      h.drafts.filter((d) => d.kind === "permission.requested"),
    ).toHaveLength(0);
    expect(got.map((r) => r.behavior)).toEqual([
      "deny", // Bash
      "deny", // Edit
      "deny", // Agent
      "deny", // mcp__other__*, another server's tool
      "deny", // Write, absolute elsewhere
      "deny", // Write, .. out of the directory
      "deny", // Write, .claude/settings.json
      "deny", // Write, a subdirectory's
      "allow", // Read
      "allow", // Grep
      "allow", // Glob
      "allow", // Skill
      "allow", // mcp__flow__*, the chat's own flow server
      "allow", // Write in the chat's own directory
    ]);
    for (const r of got.slice(0, 6)) {
      expect(r).toMatchObject({ behavior: "deny" });
      expect(r).toHaveProperty("message");
    }
    await h.close();
  });

  it("ends a turn itself when Claude Code ignores the interrupt", async () => {
    let running = false;
    const sdk = fakeSDK([
      async (ctx) => {
        ctx.emit(requesting(await ctx.next()));
        await ctx.drained();
        running = true;
        await new Promise(() => {}); // never answers
      },
    ]);
    const h = harness(sdk.query);
    h.start();
    h.send("message.send", { messageId: "m", text: "hi", origin: "user" });
    await waitFor(() => running, "the turn running");
    vi.useFakeTimers({ toFake: ["setTimeout", "clearTimeout"] });
    h.send("turn.interrupt", {});
    // The grace is armed before the SDK's interrupt is called.
    await waitFor(() => sdk.calls[0].interrupts === 1, "the interrupt");
    await vi.advanceTimersByTimeAsync(INTERRUPT_GRACE_MS + 1); // the fake never ends the turn
    expect((await h.kind("turn.ended")).data).toMatchObject({
      outcome: "interrupted",
    });
    expect(sdk.calls[0].closed).toBe(true);
    await h.close();
  });

  it.each([
    {
      how: "an interrupt",
      exits: false,
      denied: {
        behavior: "deny",
        message: "Interrupted by the user.",
        interrupt: true,
      },
      ended: { outcome: "interrupted" },
    },
    {
      how: "Claude Code's exit",
      exits: true,
      denied: { behavior: "deny", message: "The request was cancelled." },
      ended: { outcome: "error", errorCode: "provider_exited" },
    },
  ])(
    "$how denies the open request, and the next turn's request is shown",
    async ({ exits, denied, ended }) => {
      const answers: Record<string, PermissionResult> = {};
      let exit: (() => void) | undefined;
      const exited = new Promise<void>((r) => (exit = r));
      // row puts a call's row out, so its request (ask) is not held back.
      const row = async (ctx: Ctx, n: number) => {
        ctx.emit(
          assistant(`msg_${n}`, [
            {
              type: "tool_use",
              id: `toolu_${n}`,
              name: "Bash",
              input: { command: `c${n}` },
            },
          ]),
        );
        await ctx.drained();
      };
      const ask = (ctx: Ctx, n: number) =>
        ctx.ask(
          "Bash",
          { command: `c${n}` },
          { toolUseID: `toolu_${n}`, requestId: `req_${n}` },
        );
      const second = async (ctx: Ctx) => {
        const u = await ctx.next();
        await row(ctx, 2);
        answers.second = await ask(ctx, 2);
        ctx.emit(result(u));
        await ctx.next();
      };
      const sdk = fakeSDK([
        async (ctx) => {
          const u = await ctx.next();
          const interrupted = ctx.interrupted();
          await row(ctx, 1);
          const open = ask(ctx, 1).then((r) => (answers.open = r));
          if (exits) {
            await exited;
            throw new Error("exit 1");
          }
          await interrupted;
          await open;
          // A call that asks after the stop, before the turn's end.
          await row(ctx, 9);
          const late = ask(ctx, 9);
          ctx.emit(
            result(u, {
              subtype: "error_during_execution",
              is_error: true,
              errors: [],
            }),
          );
          answers.late = await late;
          await second(ctx);
        },
        second,
      ]);
      const h = harness(sdk.query);
      h.start();
      h.send("message.send", { messageId: "m1", text: "a", origin: "user" });
      expect((await h.kind("permission.requested")).data).toMatchObject({
        requestId: "req_1",
      });
      if (exits) exit?.();
      else h.send("turn.interrupt", {});
      expect((await h.kind("turn.ended")).data).toMatchObject(ended);
      expect(answers.open).toEqual(denied);
      h.send("message.send", { messageId: "m2", text: "b", origin: "user" });
      expect((await h.kind("permission.requested")).data).toMatchObject({
        requestId: "req_2",
      });
      h.send("permission.reply", {
        requestId: "req_2",
        decision: "allow_once",
      });
      expect((await h.kind("turn.ended")).data).toMatchObject({
        outcome: "completed",
      });
      await h.close();
      expect(answers.second).toMatchObject({ behavior: "allow" });
      // The late one was denied like the open one, and never shown.
      expect(answers.late).toEqual(exits ? undefined : denied);
      expect(
        h.drafts
          .filter((d) => d.kind === "permission.requested")
          .map((d) => (d.data as { requestId: string }).requestId),
      ).toEqual(["req_1", "req_2"]);
    },
  );

  it("denies a request too large to show, says so and shows the next one", async () => {
    const answers: PermissionResult[] = [];
    const items = Array.from({ length: 200_000 }, (_, i) => `k${i}`);
    const sdk = fakeSDK([
      async (ctx) => {
        const u = await ctx.next();
        const calls = [{ items }, { items: ["a"] }];
        ctx.emit(
          assistant(
            "msg_1",
            calls.map((input, i) => ({
              type: "tool_use",
              id: `toolu_${i}`,
              name: "mcp__x__put",
              input,
            })),
          ),
        );
        await ctx.drained();
        for (const [i, input] of calls.entries()) {
          answers.push(
            await ctx.ask("mcp__x__put", input, {
              toolUseID: `toolu_${i}`,
              requestId: `req_${i}`,
            }),
          );
        }
        ctx.emit(result(u));
        await ctx.next();
      },
    ]);
    const h = harness(sdk.query);
    h.start();
    h.send("message.send", { messageId: "m", text: "go", origin: "user" });
    expect((await h.kind("notice")).data).toEqual({
      code: "request_too_large",
      level: "error",
      params: { requestId: "req_0", tool: "mcp__x__put" },
    });
    expect((await h.kind("permission.requested")).data).toMatchObject({
      requestId: "req_1",
    });
    h.send("permission.reply", { requestId: "req_1", decision: "allow_once" });
    await h.kind("turn.ended");
    await h.close();
    expect(answers).toMatchObject([
      {
        behavior: "deny",
        message: "The request was too large to show to the user.",
      },
      { behavior: "allow" },
    ]);
  });

  it("the stop signal ends the running turn and the sidecar with stdin open", async () => {
    const sdk = fakeSDK([
      async (ctx) => {
        const u = await ctx.next();
        const interrupted = ctx.interrupted();
        ctx.emit(assistant("msg_1", [{ type: "text", text: "on it" }]));
        await interrupted;
        ctx.emit(
          result(u, {
            subtype: "error_during_execution",
            is_error: true,
            errors: [],
          }),
        );
        await ctx.next();
      },
    ]);
    const sigterm = new AbortController();
    const h = harness(sdk.query, { signal: sigterm.signal });
    h.start();
    h.send("message.send", { messageId: "m", text: "go", origin: "user" });
    await h.kind("assistant.text");
    sigterm.abort();
    expect((await h.kind("turn.ended")).data).toMatchObject({
      outcome: "interrupted",
    });
    await h.done;
    expect(sdk.calls[0].closed).toBe(true);
  });

  it("answers commands before the start, unknown kinds and broken payloads with notices", async () => {
    const h = harness(fakeSDK([]).query);
    h.send("message.send", { messageId: "m", text: "hi", origin: "user" });
    expect((await h.kind("notice")).data).toMatchObject({
      code: "sidecar_bad_command",
      params: { reason: "not_started" },
    });
    h.start({ mode: "everything" });
    expect((await h.kind("notice")).data).toMatchObject({
      params: { reason: "start.mode" },
    });
    h.start();
    h.send("gate.update", { state: "queued", position: 1 });
    expect((await h.kind("notice")).data).toMatchObject({
      code: "sidecar_command_skipped",
      params: { reason: "kind", kind: "gate.update" },
    });
    const bad = h.send("message.send", { messageId: "m" });
    expect(await h.kind("notice")).toMatchObject({
      cmd: bad,
      data: { code: "sidecar_bad_command", params: { reason: "data.text" } },
    });
    await h.close();
    for (const d of h.drafts) expect(draftErrors(d)).toEqual([]);
  });
});

// init and requesting are the frames a turn opens with; requesting names the
// user messages the turn answers, none on a turn Claude Code began itself.
function init() {
  return {
    ...base,
    type: "system",
    subtype: "init",
    cwd: CWD,
    model: "claude-opus-5-5",
    permissionMode: "auto",
    tools: [],
    mcp_servers: [],
    apiKeySource: "none",
    claude_code_version: "2.1.332",
    slash_commands: [],
    output_style: "default",
    skills: [],
    plugins: [],
  };
}

function requesting(u?: SDKUserMessage) {
  return {
    ...base,
    type: "system",
    subtype: "status",
    status: "requesting",
    ...(u?.uuid !== undefined && { user_message_uuids: [u.uuid] }),
  };
}

describe("turns Claude Code begins itself", () => {
  it("announces the turn, ends it with its own cost, and the next message runs as usual", async () => {
    let next: unknown;
    const sdk = fakeSDK([
      async (ctx) => {
        const first = await ctx.next();
        ctx.emit(init());
        ctx.emit(requesting(first));
        ctx.emit(result(first, { total_cost_usd: 0.1 }));
        // Claude Code begins a turn by itself.
        ctx.emit(init());
        ctx.emit(requesting());
        ctx.emit(
          assistant("msg_self", [{ type: "text", text: "the build finished" }]),
        );
        ctx.emit(result(undefined, { total_cost_usd: 0.25 }));
        const u = await ctx.next();
        next = messageText(u);
        ctx.emit(requesting(u));
        ctx.emit(result(u, { total_cost_usd: 0.3 }));
        await ctx.next();
      },
    ]);
    const h = harness(sdk.query);
    h.start();
    h.send("message.send", { messageId: "m1", text: "go", origin: "user" });
    const first = (await h.kind("turn.ended")).data;
    expect(first).toMatchObject({ costUsd: 0.1 });
    expect(first).not.toHaveProperty("origin");
    expect((await h.kind("turn.started")).data).toEqual({
      origin: "provider",
    });
    expect((await h.kind("assistant.text")).data).toMatchObject({
      text: "the build finished",
    });
    expect((await h.kind("turn.ended")).data).toMatchObject({
      outcome: "completed",
      costUsd: 0.15,
      origin: "provider",
    });
    h.send("message.send", { messageId: "m2", text: "more", origin: "user" });
    const last = (await h.kind("turn.ended")).data;
    expect(last).toMatchObject({ outcome: "completed", costUsd: 0.05 });
    expect(last).not.toHaveProperty("origin");
    await h.close();
    expect(next).toBe("more");
    expect(h.drafts.some((d) => d.kind === "notice")).toBe(false);
    for (const d of h.drafts) expect(draftErrors(d), d.kind).toEqual([]);
  });
});

// Recorded sessions of the real SDK, each message emitted and each Stop hook
// input handed to the Stop hook at its recorded time. The recordings hold
// neither the request status nor the user_message_uuids stamp of a result
// (docs/events.md, turns Claude Code begins by itself): the script adds
// both.
describe("recorded schedules", () => {
  interface Recorded {
    t?: number;
    msg?: { type: string; subtype?: string };
    hook?: string;
    input?: HookInput;
    action?: string;
    text?: string;
  }

  // WAKEUP and CRON put each recording's t 0 where its schedule fires on
  // time.
  const WAKEUP = 1796426760000 - 98488;
  const CRON = 1796427300000 - 87749;
  const oneShot = {
    id: "31cb0833",
    schedule: "35 23 4 12 *",
    prompt: "say oneshot",
    recurring: false,
  };
  const every = {
    id: "50fda368",
    schedule: "*/1 * * * *",
    humanSchedule: "Every minute",
    prompt: "say every",
    recurring: true,
  };
  const daily = {
    id: "5d72cff1",
    schedule: "0 3 * * *",
    humanSchedule: "Every day at 3:00 AM",
    prompt: "say durable",
    recurring: true,
  };

  it.each<[string, number, unknown[]]>([
    [
      "wakeup",
      WAKEUP,
      [
        {
          items: [
            {
              id: "434204fa",
              schedule: "26 23 * * *",
              prompt: "say woke",
              recurring: false,
              nextAt: new Date(1796426760000).toISOString(),
            },
          ],
        },
        {
          origin: "provider",
          trigger: "wakeup",
          scheduledFor: new Date(1796426760000).toISOString(),
        },
        { items: [] },
      ],
    ],
    [
      "cron",
      CRON,
      [
        {
          items: [
            {
              ...oneShot,
              humanSchedule: oneShot.schedule,
              nextAt: new Date(1796427300000).toISOString(),
            },
          ],
        },
        // Claude Code names no time a session cron was due.
        { origin: "provider", trigger: "cron" },
        { items: [] },
        {
          items: [{ ...every, nextAt: new Date(1796427369491).toISOString() }],
        },
        { origin: "provider", trigger: "cron" },
        { items: [every] },
        { items: [] },
        {
          items: [{ ...daily, nextAt: new Date(1796441400000).toISOString() }],
        },
        { items: [] },
      ],
    ],
  ])("%s.jsonl: the list and what began each turn", async (name, t0, want) => {
    const lines = fixtureLines<Recorded>(
      `mapping/claude-schedules/${name}.jsonl`,
    );
    const first = lines.find((l) => l.action === "send");
    if (first === undefined) throw new Error(`${name}: nothing sent`);
    vi.useFakeTimers({ toFake: ["Date"], now: t0 });
    let played = false;
    const sdk = fakeSDK([
      async (ctx) => {
        // u is the message of the turn that runs, undefined in one Claude
        // Code began itself.
        let u: SDKUserMessage | undefined;
        for (const l of lines) {
          await ctx.drained();
          if (l.t !== undefined) vi.setSystemTime(t0 + l.t);
          if (l.action === "send") {
            // The first one is out: it started the query.
            if (l !== first) send(l);
            u = await ctx.next();
          } else if (l.hook === "Stop") {
            for (const m of ctx.options.hooks?.Stop ?? []) {
              for (const hook of m.hooks) {
                await hook(l.input as HookInput, undefined, {
                  signal: new AbortController().signal,
                });
              }
            }
          } else if (l.msg?.type === "result") {
            ctx.emit({
              ...l.msg,
              ...(u !== undefined && { user_message_uuids: [u.uuid] }),
            });
            u = undefined;
          } else if (l.msg !== undefined) {
            ctx.emit(l.msg);
            if (l.msg.subtype === "init") ctx.emit(requesting(u));
          }
        }
        await ctx.drained();
        played = true;
        await ctx.next();
      },
    ]);
    const h = harness(sdk.query);
    const send = (l: Recorded) =>
      h.send("message.send", {
        messageId: `m${l.t}`,
        text: l.text,
        origin: "user",
      });
    h.start();
    send(first);
    await waitFor(() => played, "the recording played");
    await h.close();
    expect(
      h.drafts
        .filter(
          (d) => d.kind === "schedule.updated" || d.kind === "turn.started",
        )
        .map((d) => d.data),
    ).toEqual(want);
  });
});

describe("a running turn's work", () => {
  // measured is a main thread message that carries usage.
  const measured = (id: string, tokens: number) => {
    const m = assistant(id, [{ type: "text", text: id }]);
    Object.assign(m.message, {
      model: "opus",
      usage: { input_tokens: tokens, output_tokens: 1 },
    });
    return m;
  };

  // running has the turn's first call measured, its timer on the fake clock.
  async function running() {
    let u: SDKUserMessage | undefined;
    const sdk = fakeSDK([
      async (ctx) => {
        u = await ctx.next();
        ctx.emit(measured("msg_1", 10));
        await ctx.interrupted();
        ctx.emit(
          result(u, {
            subtype: "error_during_execution",
            is_error: true,
            errors: [],
          }),
        );
        await ctx.next();
      },
    ]);
    const h = harness(sdk.query);
    vi.useFakeTimers({ toFake: ["setTimeout", "clearTimeout"] });
    h.start();
    h.send("message.send", { messageId: "m", text: "hi", origin: "user" });
    await h.kind("assistant.text");
    const ctx = sdk.calls[0];
    await ctx.drained();
    const works = () =>
      h.drafts
        .filter((d) => d.kind === "turn.work")
        .map((d) => (d.data as TurnWorkAdded).work.map((e) => e.inputTokens));
    return { h, ctx, works, end: () => ctx.emit(result(u)) };
  }

  it("goes out every 30 s with what is new, until the turn ends", async () => {
    const { h, ctx, works, end } = await running();
    await vi.advanceTimersByTimeAsync(WORK_EVERY_MS - 1);
    expect(works()).toEqual([]);
    await vi.advanceTimersByTimeAsync(1);
    await h.kind("turn.work");
    // Nothing new for two intervals: the next one that writes has only the
    // second call.
    await vi.advanceTimersByTimeAsync(2 * WORK_EVERY_MS);
    ctx.emit(measured("msg_2", 20));
    await h.kind("assistant.text");
    await ctx.drained();
    await vi.advanceTimersByTimeAsync(WORK_EVERY_MS);
    await h.kind("turn.work");
    expect(works()).toEqual([[10], [20]]);
    end();
    await h.kind("turn.ended");
    await ctx.drained();
    // A call after the end is measured, but no timer is left to report it.
    ctx.emit(measured("msg_3", 40));
    await h.kind("assistant.text");
    await ctx.drained();
    await vi.advanceTimersByTimeAsync(2 * WORK_EVERY_MS);
    await h.close();
    expect(works()).toEqual([[10], [20]]);
  });
});

describe("protocol", () => {
  it("derives a stable uuid for a message id that is not one", () => {
    const a = messageUUID("msg-2", "cmd-1");
    expect(a).toMatch(
      /^[0-9a-f]{8}-[0-9a-f]{4}-5[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$/,
    );
    expect(messageUUID("msg-2", "cmd-1")).toBe(a);
    expect(messageUUID("msg-2", "cmd-2")).not.toBe(a);
  });

  // Before, every request id the session ever answered stayed in the set.
  it("remembers a bounded number of answered requests, the newest", () => {
    const s = new Session(
      {
        sessionId: SID,
        resume: false,
        cwd: CWD,
        mode: "auto",
        claudeExecutable: "/usr/local/bin/claude",
        settingsPath: "/etc/flow/claude-settings.json",
      },
      {
        query: fakeSDK([]).query,
        emit: () => Promise.resolve(true),
        log: () => {},
        env: {},
        stderr: () => {},
      },
    );
    const inner = s as unknown as {
      answered: Set<string>;
      markAnswered(id: string): void;
    };
    for (let i = 0; i < MAX_ANSWERED + 10; i++) inner.markAnswered(`req_${i}`);
    expect(inner.answered.size).toBe(MAX_ANSWERED);
    expect(inner.answered.has(`req_${MAX_ANSWERED + 9}`)).toBe(true);
    expect(inner.answered.has("req_0")).toBe(false);
  });
});

describe("steered messages", () => {
  // story is what the host reads about turns and messages, in order.
  const story = (h: ReturnType<typeof harness>) =>
    h.drafts
      .filter((d) =>
        [
          "message.user",
          "message.queued",
          "turn.started",
          "turn.ended",
        ].includes(d.kind),
      )
      .map((d) => {
        const { messageId, outcome } = d.data as Record<string, unknown>;
        return [d.kind, messageId ?? outcome];
      });
  const steer = (h: ReturnType<typeof harness>, messageId: string) =>
    h.send("message.send", {
      messageId,
      text: `text of ${messageId}`,
      origin: "user",
      whenBusy: "steer",
    });
  // begun takes the turn's message and shows that it runs.
  const begun = async (ctx: Ctx) => {
    const u = await ctx.next();
    ctx.emit(init());
    ctx.emit(requesting(u));
    ctx.emit(assistant("msg_b", [{ type: "text", text: "on it" }]));
    return u;
  };
  const queued = async (ctx: Ctx) => {
    const u = await ctx.next();
    ctx.lifecycle(u, "queued");
    return u;
  };
  const both = (us: (SDKUserMessage | undefined)[]) =>
    result(us[us.length - 1], { user_message_uuids: us.map((u) => u?.uuid) });
  const interruptedResult = (u: SDKUserMessage | undefined) =>
    result(u, {
      subtype: "error_during_execution",
      is_error: true,
      errors: [],
    });
  // gate is a promise and what resolves it.
  const gate = () => {
    let open = () => {};
    const passed = new Promise<void>((r) => (open = r));
    return { passed, open };
  };

  async function running(script: (ctx: Ctx) => Promise<void>) {
    const sdk = fakeSDK([script]);
    const h = harness(sdk.query);
    h.start();
    h.send("message.send", { messageId: "m1", text: "go", origin: "user" });
    await h.kind("assistant.text");
    return { h, sdk };
  }

  it("read inside the turn: one draft says so, one result ends the turn", async () => {
    let text: unknown;
    const { h } = await running(async (ctx) => {
      const u1 = await begun(ctx);
      const u2 = await queued(ctx);
      text = messageText(u2);
      ctx.lifecycle(u2, "started");
      ctx.lifecycle(u2, "completed");
      ctx.emit(both([u1, u2]));
      await ctx.next();
    });
    steer(h, "m2");
    await h.kind("turn.ended");
    await h.close();
    expect(text).toBe("text of m2");
    expect(story(h)).toEqual([
      ["message.user", "m2"],
      ["turn.ended", "completed"],
    ]);
    expect(h.drafts.find((d) => d.kind === "message.user")?.data).toEqual({
      messageId: "m2",
    });
    expect(h.drafts.some((d) => d.kind === "notice")).toBe(false);
  });

  it("a stop gives an unread message back", async () => {
    let uuid = "";
    const { h, sdk } = await running(async (ctx) => {
      ctx.ownQueue.add("a wake-up");
      const u1 = await begun(ctx);
      const u2 = await queued(ctx);
      uuid = String(u2?.uuid);
      await ctx.interrupted();
      // Claude Code starts no turn for a message once it is cancelled.
      await waitFor(() => ctx.unread.size === 0, "the message cancelled");
      ctx.emit(interruptedResult(u1));
      await ctx.next();
    });
    steer(h, "m2");
    await h.until(
      (d) =>
        d.kind === "provider.passthrough" &&
        (d.data as { raw: { state?: string } }).raw.state === "queued",
      "the message queued",
    );
    h.send("turn.interrupt", {});
    await h.kind("turn.ended");
    await h.close();
    expect(story(h)).toEqual([
      ["message.queued", "m2"],
      ["turn.ended", "interrupted"],
    ]);
    expect(h.drafts.find((d) => d.kind === "message.queued")?.data).toEqual({
      messageId: "m2",
    });
    expect(sdk.calls[0].cancels).toEqual([uuid]);
    // What Claude Code queued itself is not the stop's to drop.
    expect([...sdk.calls[0].ownQueue]).toEqual(["a wake-up"]);
  });

  it.each<[string, () => Promise<boolean>]>([
    ["answers no", async () => false],
    ["fails", () => Promise.reject(new Error("gone"))],
    ["never answers", () => new Promise(() => {})],
  ])(
    "goes back when no word about it comes and the cancel %s",
    async (_, onCancel) => {
      const sdk = fakeSDK([
        async (ctx) => {
          ctx.onCancel = onCancel;
          const u1 = await begun(ctx);
          await ctx.next(); // m2, of which nothing is heard
          ctx.emit(result(u1));
          await ctx.next();
        },
      ]);
      const drafts: EventDraft[] = [];
      const s = new Session(
        {
          sessionId: SID,
          resume: false,
          cwd: CWD,
          mode: "auto",
          claudeExecutable: "/usr/local/bin/claude",
          settingsPath: "/etc/flow/claude-settings.json",
        },
        {
          query: sdk.query,
          emit: async (d) => {
            drafts.push(d);
            return true;
          },
          log: () => {},
          env: {},
          stderr: () => {},
        },
      );
      const send = (messageId: string, over: object = {}) =>
        s.handle({
          v: 1,
          id: messageId,
          session: SID,
          kind: "message.send",
          data: { messageId, text: "x", origin: "user", ...over },
        } as TypedCommand);
      const has = (kind: string) => () => drafts.some((d) => d.kind === kind);
      send("m1");
      await waitFor(has("assistant.text"), "the turn running");
      // From here the held message's wait is the fake clock's.
      vi.useFakeTimers({ toFake: ["setTimeout", "clearTimeout"] });
      send("m2", { whenBusy: "steer" });
      await waitFor(has("turn.ended"), "the turn's end");
      await waitFor(() => sdk.calls[0].cancels.length > 0, "the cancel");
      expect(has("message.queued")()).toBe(false);
      await vi.advanceTimersByTimeAsync(HELD_WAIT_MS);
      await waitFor(has("message.queued"), "the message back");
      vi.useRealTimers();
      await s.shutdown();
      expect(drafts.filter((d) => d.kind === "message.queued")).toHaveLength(1);
    },
  );

  it("a session that ends hands a steered message back", async () => {
    const end = gate();
    const { h } = await running(async (ctx) => {
      const u1 = await begun(ctx);
      await end.passed;
      ctx.emit(result(u1));
      await ctx.next();
    });
    h.send("host.shutdown", { reason: "stop" });
    steer(h, "m2");
    expect((await h.kind("message.queued")).data).toEqual({ messageId: "m2" });
    end.open();
    await h.done;
  });

  it("remove takes an unread message back, and not one already read", async () => {
    const end = gate();
    const { h, sdk } = await running(async (ctx) => {
      const u1 = await begun(ctx);
      const u2 = await queued(ctx);
      const u3 = await queued(ctx);
      ctx.lifecycle(u2, "started");
      await end.passed;
      ctx.lifecycle(u3, "cancelled");
      ctx.emit(both([u1, u2]));
      await ctx.next();
    });
    steer(h, "m2");
    steer(h, "m3");
    await h.kind("message.user");
    for (const messageId of ["m2", "nope", "m3"])
      h.send("message.remove", { messageId });
    expect((await h.kind("message.queued")).data).toEqual({ messageId: "m3" });
    end.open();
    await h.kind("turn.ended");
    await h.close();
    expect(story(h)).toEqual([
      ["message.user", "m2"],
      ["message.queued", "m3"],
      ["turn.ended", "completed"],
    ]);
    expect(sdk.calls[0].cancels).toHaveLength(1);
    expect(h.drafts.some((d) => d.kind === "notice")).toBe(false);
  });

  it("a plain message in a turn is refused, one with attachments goes back", async () => {
    const end = gate();
    const { h } = await running(async (ctx) => {
      const u1 = await begun(ctx);
      await end.passed;
      ctx.emit(result(u1));
      await ctx.next();
    });
    const plain = h.send("message.send", {
      messageId: "m2",
      text: "x",
      origin: "user",
    });
    const n = await h.kind("notice");
    expect(n.cmd).toBe(plain);
    expect(n.data).toMatchObject({ code: "sidecar_busy" });
    h.send("message.send", {
      messageId: "m3",
      text: "x",
      origin: "user",
      whenBusy: "steer",
      attachments: [
        { id: "img-1", name: "a.png", mediaType: "image/png", size: 9 },
      ],
    });
    expect((await h.kind("message.queued")).data).toEqual({ messageId: "m3" });
    end.open();
    await h.kind("turn.ended");
    await h.close();
    // m3 went back alone: no refusal of it besides.
    expect(h.drafts.filter((d) => d.kind === "notice")).toHaveLength(1);
  });

  it("gives a held message back when Claude Code exits, before the turn's end", async () => {
    const { h } = await running(async (ctx) => {
      await begun(ctx);
      await queued(ctx);
    });
    steer(h, "m2");
    await h.kind("turn.ended");
    await h.close();
    expect(story(h)).toEqual([
      ["message.queued", "m2"],
      ["turn.ended", "error"],
    ]);
  });
});

describe("stopping one task", () => {
  it("leaves the running turn alone, and a task Claude Code refuses to stop is logged", async () => {
    const sdk = fakeSDK([
      async (ctx) => {
        const u = await ctx.next();
        ctx.emit(init());
        ctx.emit(requesting(u));
        ctx.emit(assistant("msg_1", [{ type: "text", text: "working" }]));
        await waitFor(() => ctx.stopped.length === 2, "two stopTask calls");
        ctx.emit(result(u));
        await ctx.next();
      },
    ]);
    const h = harness(sdk.query);
    h.start();
    h.send("message.send", { messageId: "m", text: "go", origin: "user" });
    await h.kind("assistant.text");
    sdk.calls[0].failStop.add("gone");
    h.send("turn.interrupt", { taskId: "gone" });
    h.send("turn.interrupt", { taskId: "bash_1" });
    expect((await h.kind("turn.ended")).data).toMatchObject({
      outcome: "completed",
    });
    await h.close();
    expect(sdk.calls[0].stopped).toEqual(["gone", "bash_1"]);
    expect(sdk.calls[0].interrupts).toBe(0);
    expect(h.stderr()).toContain("stopping task gone failed: no task gone");
  });
});

describe("context window limit", () => {
  // answered is a main-thread answer whose request read tokens.
  function answered(id: string, tokens: number) {
    const m = assistant(id, [{ type: "text", text: "Hi." }]);
    return { ...m, message: { ...m.message, usage: { input_tokens: tokens } } };
  }

  it("of two asks answering in reverse order the later one's limit stays: init's, then the compaction's", async () => {
    const asks: ((limit: number) => void)[] = [];
    const limited = (limit: number) =>
      h.drafts.some(
        (d) =>
          d.kind === "context.updated" &&
          (d.data as { limit?: number }).limit === limit,
      );
    const sdk = fakeSDK([
      async (ctx) => {
        ctx.contextUsage = () =>
          new Promise((res) =>
            asks.push((t) => res(contextUsage({ autoCompactThreshold: t }))),
          );
        const u = await ctx.next();
        ctx.emit(init());
        ctx.emit(answered("msg_1", 1000));
        ctx.emit({
          ...base,
          type: "system",
          subtype: "compact_boundary",
          compact_metadata: {
            trigger: "auto",
            pre_tokens: 360000,
            post_tokens: 500,
          },
        });
        await ctx.drained();
        await waitFor(() => asks.length === 2, "two asks");
        asks[1](300000);
        await waitFor(() => limited(300000), "the later limit out");
        asks[0](367000);
        await ctx.drained();
        ctx.emit(result(u));
        await ctx.next();
      },
    ]);
    const h = harness(sdk.query);
    h.start();
    h.send("message.send", { messageId: "m", text: "hi", origin: "user" });
    const ended = await h.kind("turn.ended");
    await h.close();
    expect(
      h.drafts.filter((d) => d.kind === "context.updated").map((d) => d.data),
    ).toEqual([
      { tokens: 1000 },
      { tokens: 500 },
      { tokens: 500, limit: 300000 },
    ]);
    expect((ended.data as { context?: unknown }).context).toEqual({
      tokens: 500,
      limit: 300000,
    });
  });
});

describe("mcp status", () => {
  const FLOW = {
    type: "stdio",
    command: "/opt/flow/bin/flowd",
    args: ["mcp"],
    env: { BACKEND_MCP_TOKEN: "t" },
  };
  const CENTRAL = {
    flow: FLOW,
    gh: {
      type: "http",
      url: "https://gh.example/mcp",
      headers: { Authorization: "Bearer x" },
    },
    linear: { type: "http", url: "https://linear.example/mcp" },
  };
  function initWith(servers: { name: string; status: string }[]) {
    return { ...init(), mcp_servers: servers };
  }
  const tools = (n: number) =>
    Array.from({ length: n }, (_, i) => ({ name: `t${i}` }));
  const statuses = (h: ReturnType<typeof harness>) =>
    h.drafts.filter((d) => d.kind === "mcp.status").map((d) => d.data);

  it("init reports, the status after init and after each turn adds tools and errors, only a change goes out", async () => {
    const first = [
      { name: "flow", status: "connected", tools: tools(2) },
      { name: "gh", status: "failed", error: "HTTP 401" },
      { name: "manual", status: "connected", tools: [] },
    ];
    const later = [
      { name: "flow", status: "connected", tools: tools(2) },
      { name: "gh", status: "connected", tools: tools(1) },
      { name: "manual", status: "connected", tools: [] },
    ];
    const sdk = fakeSDK([
      async (ctx) => {
        ctx.mcpStatus = async () => (ctx.mcpAsks < 3 ? first : later);
        const u1 = await ctx.next();
        ctx.emit(
          initWith([
            { name: "manual", status: "weird" },
            { name: "gh", status: "pending" },
            { name: "flow", status: "connected" },
          ]),
        );
        await waitFor(() => ctx.mcpAsks >= 1, "the ask after init");
        ctx.emit(result(u1));
        const u2 = await ctx.next();
        await waitFor(() => ctx.mcpAsks >= 2, "the ask at the turn's end");
        // init names no tools or errors: the last ones stay.
        ctx.emit(
          initWith([
            { name: "flow", status: "connected" },
            { name: "gh", status: "failed" },
            { name: "manual", status: "connected" },
          ]),
        );
        ctx.emit(result(u2));
        await ctx.next();
      },
    ]);
    const h = harness(sdk.query);
    h.start({ mcpServers: CENTRAL });
    h.send("message.send", { messageId: "m1", text: "hi", origin: "user" });
    await h.kind("turn.ended");
    await waitFor(() => statuses(h).length >= 2, "init's and the ask's");
    h.send("message.send", { messageId: "m2", text: "go", origin: "user" });
    await h.kind("turn.ended");
    await waitFor(() => statuses(h).length >= 3, "the third report");
    await h.close();
    expect(sdk.calls[0].mcpAsks).toBe(3);
    expect(statuses(h)).toEqual([
      {
        servers: [
          { name: "flow", status: "connected", central: false },
          { name: "gh", status: "pending", central: true },
          { name: "linear", status: "unknown", central: true },
          { name: "manual", status: "unknown", central: false },
        ],
      },
      {
        servers: [
          { name: "flow", status: "connected", central: false, tools: 2 },
          {
            name: "gh",
            status: "failed",
            central: true,
            error: "HTTP 401",
          },
          { name: "linear", status: "unknown", central: true },
          { name: "manual", status: "connected", central: false, tools: 0 },
        ],
      },
      {
        servers: [
          { name: "flow", status: "connected", central: false, tools: 2 },
          { name: "gh", status: "connected", central: true, tools: 1 },
          { name: "linear", status: "unknown", central: true },
          { name: "manual", status: "connected", central: false, tools: 0 },
        ],
      },
    ]);
    for (const l of h.lines) expect(l).not.toContain("Bearer x");
  });

  it("a failed ask emits nothing, the turn ends, and the next turn's ask still reports", async () => {
    const sdk = fakeSDK([
      async (ctx) => {
        ctx.mcpStatus = async () => {
          if (ctx.mcpAsks === 1) throw new Error("control request lost");
          return [{ name: "flow", status: "connected", tools: tools(5) }];
        };
        const u1 = await ctx.next();
        ctx.emit(initWith([]));
        await waitFor(() => ctx.mcpAsks >= 1, "the ask after init");
        ctx.emit(result(u1));
        await ctx.next();
      },
    ]);
    const h = harness(sdk.query);
    h.start();
    h.send("message.send", { messageId: "m1", text: "hi", origin: "user" });
    await h.kind("turn.ended");
    expect((await h.kind("mcp.status")).data).toEqual({
      servers: [
        { name: "flow", status: "connected", central: false, tools: 5 },
      ],
    });
    await h.close();
    expect(statuses(h)).toHaveLength(1);
    expect(h.stderr()).toContain("mcp status failed: control request lost");
  });

  it("a chat reports nothing and asks nothing", async () => {
    const sdk = fakeSDK([
      async (ctx) => {
        ctx.mcpStatus = async () => [{ name: "flow", status: "connected" }];
        const u1 = await ctx.next();
        ctx.emit(initWith([{ name: "flow", status: "connected" }]));
        ctx.emit(result(u1));
        await ctx.next();
      },
    ]);
    const h = harness(sdk.query);
    h.start({ chat: true });
    h.send("message.send", { messageId: "m1", text: "hi", origin: "user" });
    await h.kind("session.started");
    await h.kind("turn.ended");
    await h.close();
    expect(statuses(h)).toEqual([]);
    expect(sdk.calls[0].mcpAsks).toBe(0);
  });

  it("a new query reports again", async () => {
    const flow = [{ name: "flow", status: "connected" }];
    const sdk = fakeSDK([
      async (ctx) => {
        ctx.mcpStatus = async () => flow;
        const u = await ctx.next();
        ctx.emit(initWith(flow));
        await waitFor(() => ctx.mcpAsks >= 1, "the ask after init");
        ctx.emit(result(u));
        await ctx.next();
        throw new Error("exited");
      },
      async (ctx) => {
        ctx.mcpStatus = async () => flow;
        const u = await ctx.next();
        ctx.emit(initWith(flow));
        ctx.emit(result(u));
        await ctx.next();
      },
    ]);
    const h = harness(sdk.query);
    const ends = (n: number) => () =>
      h.drafts.filter((d) => d.kind === "turn.ended").length >= n;
    h.start();
    h.send("message.send", { messageId: "m1", text: "hi", origin: "user" });
    await waitFor(ends(1), "the first turn's end");
    h.send("message.send", { messageId: "m2", text: "b", origin: "user" });
    await waitFor(ends(2), "the lost turn's end");
    h.send("message.send", { messageId: "m3", text: "c", origin: "user" });
    await waitFor(ends(3), "the second query's turn end");
    await waitFor(() => sdk.calls[1].mcpAsks >= 2, "the second query's asks");
    await h.close();
    const one = {
      servers: [{ name: "flow", status: "connected", central: false }],
    };
    expect(statuses(h)).toEqual([one, one]);
  });

  it("warns when Claude Code did not take the start spec's servers", async () => {
    const sdk = fakeSDK([
      async (ctx) => {
        ctx.initResult = { mcp_servers_applied: false };
        const u = await ctx.next();
        ctx.emit(initWith([]));
        ctx.emit(result(u));
        await ctx.next();
      },
    ]);
    const h = harness(sdk.query);
    h.start();
    h.send("message.send", { messageId: "m1", text: "hi", origin: "user" });
    await waitFor(
      () =>
        h
          .stderr()
          .includes("Claude Code did not take the start spec's MCP servers"),
      "the warning",
    );
    await h.close();
    expect(statuses(h)).toEqual([]);
  });
});

describe("lead calls", () => {
  const CREATE = "mcp__flow__create_session";
  const WAIT = "mcp__flow__wait_for_sessions";
  const STATUS = "mcp__flow__get_status";
  const SEND = "mcp__flow__send_message";
  const END = "mcp__flow__end_session";
  const DEPLOY = "mcp__flow__deploy";
  const DEPLOY_STATUS = "mcp__flow__deploy_status";

  // call plays one tool call through to its end. The owner denies a request
  // and rejects a plan; asked tells whether there was one.
  async function call(
    over: Record<string, unknown>,
    name: string,
    input: Record<string, unknown>,
    agentID?: string,
  ) {
    let answer: PermissionResult | undefined;
    const sdk = fakeSDK([
      async (ctx) => {
        const u = await ctx.next();
        ctx.emit(init());
        ctx.emit(
          assistant("msg_1", [
            { type: "tool_use", id: "toolu_1", name, input },
          ]),
        );
        answer = await ctx.ask(name, input, {
          toolUseID: "toolu_1",
          requestId: "req_1",
          ...(agentID !== undefined && { agentID }),
        });
        ctx.emit({
          ...base,
          type: "user",
          parent_tool_use_id: null,
          message: {
            role: "user",
            content: [
              {
                type: "tool_result",
                tool_use_id: "toolu_1",
                content: "x",
                is_error: answer.behavior === "deny",
              },
            ],
          },
        });
        ctx.emit(result(u));
        await ctx.next();
      },
    ]);
    const h = harness(sdk.query);
    h.start(over);
    h.send("message.send", { messageId: "m", text: "go", origin: "user" });
    const first = await h.until(
      (d) =>
        d.kind === "permission.requested" ||
        d.kind === "plan.proposed" ||
        d.kind === "turn.ended",
      "a request or the turn's end",
    );
    const asked = first.kind !== "turn.ended";
    if (first.kind === "plan.proposed") {
      h.send("plan.reply", { requestId: "req_1", decision: "rejected" });
      await h.kind("turn.ended");
    } else if (asked) {
      expect(first.data).toMatchObject({ requestId: "req_1", tool: name });
      h.send("permission.reply", { requestId: "req_1", decision: "deny" });
      await h.kind("turn.ended");
    }
    await h.close();
    const kinds = h.drafts
      .map((d) => d.kind as string)
      .filter((k) => /^(tool|permission|plan)\./.test(k));
    const finished = h.drafts.find((d) => d.kind === "tool.finished");
    return { asked, answer, kinds, finished };
  }

  const allowed: [string, Record<string, unknown>][] = [
    [CREATE, { prompt: "p", role: "plan-reviewer" }],
    [WAIT, { sessions: ["s1"] }],
    [STATUS, { session: "s1" }],
    [END, { session: "s1" }],
  ];

  it.each(allowed)(
    "are allowed unasked with a role: %s %j",
    async (name, input) => {
      const c = await call({ ...ROLE, mode: "auto" }, name, input);
      expect(c.answer).toEqual({ behavior: "allow", updatedInput: input });
      expect(c.kinds).toEqual(["tool.started", "tool.finished"]);
      expect(c.finished?.data).toMatchObject({
        toolId: "toolu_1",
        status: "ok",
      });
    },
  );

  it.each<[string, Record<string, unknown>]>([
    ["no role", {}],
    ["a role", ROLE],
    ["a spec session", { ...ROLE, specSession: true }],
  ])("a message to any session goes unasked in plan: %s", async (_, over) => {
    const send = { session: "s1", text: "t" };
    const c = await call({ ...over, mode: "plan" }, SEND, send);
    expect(c.asked).toBe(false);
    expect(c.answer).toEqual({ behavior: "allow", updatedInput: send });
  });

  it.each<[string, string, Record<string, unknown>]>([
    ["spec", "no role", {}],
    ["spec", "a role", ROLE],
    ["spec", "a spec session", { ...ROLE, specSession: true }],
    ["build", "no role", {}],
    ["build", "a role", ROLE],
    ["build", "a spec session", { ...ROLE, specSession: true }],
  ])("a %s handoff goes unasked in plan: %s", async (kind, _, over) => {
    const input = { title: "t", prompt: "p", kind };
    const c = await call({ ...over, mode: "plan" }, CREATE, input);
    expect(c.asked).toBe(false);
    expect(c.answer).toEqual({ behavior: "allow", updatedInput: input });
  });

  it("a subagent ends no session", async () => {
    const c = await call(
      { ...ROLE, mode: "auto" },
      END,
      { session: "s1" },
      "agent_1",
    );
    expect(c.asked).toBe(false);
    expect(c.answer).toEqual({
      behavior: "deny",
      message: "Only the lead ends sessions.",
    });
    expect(c.kinds).toEqual(["tool.started", "tool.finished"]);
    expect(c.finished?.data).toMatchObject({ status: "denied" });
  });

  it("a subagent proposes no plan", async () => {
    const c = await call(
      { ...ROLE, mode: "plan" },
      "ExitPlanMode",
      { plan: "# P" },
      "agent_1",
    );
    expect(c.asked).toBe(false);
    expect(c.answer).toEqual({
      behavior: "deny",
      message: "Only the lead proposes a plan. Return yours as your answer.",
    });
    expect(c.kinds).toEqual(["tool.started", "tool.finished"]);
    expect(c.finished?.data).toMatchObject({ status: "denied" });
  });

  it("a subagent deploys nothing", async () => {
    const c = await call(
      { ...ROLE, mode: "auto" },
      DEPLOY,
      { server: "prod", project: "app", service: "web" },
      "agent_1",
    );
    expect(c.asked).toBe(false);
    expect(c.answer).toEqual({
      behavior: "deny",
      message: "Only the lead deploys.",
    });
    expect(c.kinds).toEqual(["tool.started", "tool.finished"]);
    expect(c.finished?.data).toMatchObject({ status: "denied" });
  });

  it("a subagent reads no deploy", async () => {
    const c = await call(
      { ...ROLE, mode: "auto" },
      DEPLOY_STATUS,
      {},
      "agent_1",
    );
    expect(c.asked).toBe(false);
    expect(c.answer).toEqual({
      behavior: "deny",
      message: "Only the lead reads deploys.",
    });
    expect(c.kinds).toEqual(["tool.started", "tool.finished"]);
    expect(c.finished?.data).toMatchObject({ status: "denied" });
  });

  it.each([["plan", {}]])(
    "reads deploys unasked: mode %s, %j",
    async (mode, over) => {
      const input = { server: "prod", id: "r1" };
      const c = await call({ ...over, mode }, DEPLOY_STATUS, input);
      expect(c.asked).toBe(false);
      expect(c.answer).toEqual({ behavior: "allow", updatedInput: input });
      expect(c.kinds).toEqual(["tool.started", "tool.finished"]);
    },
  );

  it.each<
    [string, Record<string, unknown>, string, Record<string, unknown>, string?]
  >([
    ["no role argument", ROLE, CREATE, { prompt: "p" }],
    ["the reviewer role", ROLE, CREATE, { prompt: "p", role: "reviewer" }],
    [
      "a subagent's message",
      ROLE,
      SEND,
      { session: "s1", text: "t" },
      "agent_1",
    ],
    [
      "a subagent's create",
      ROLE,
      CREATE,
      { prompt: "p", role: "plan-reviewer" },
      "agent_1",
    ],
    [
      "a subagent's handoff",
      ROLE,
      CREATE,
      { title: "t", prompt: "p", kind: "spec" },
      "agent_1",
    ],
    [
      "an unknown kind",
      ROLE,
      CREATE,
      { title: "t", prompt: "p", kind: "other" },
    ],
    [
      "a create without a session role",
      {},
      CREATE,
      { prompt: "p", role: "plan-reviewer" },
    ],
    [
      "the lead's deploy",
      ROLE,
      DEPLOY,
      { server: "prod", project: "app", service: "web" },
    ],
  ])("ask the owner: %s", async (_, over, name, input, agentID) => {
    const c = await call({ ...over, mode: "plan" }, name, input, agentID);
    expect(c.asked).toBe(true);
    expect(c.answer).toMatchObject({ behavior: "deny" });
  });

  // Claude Code asks for every write in plan mode; in a spec session's own
  // scratch directory the owner has nothing to decide.
  it.each<[string, boolean, Record<string, unknown>, string?]>([
    ["a spec session's lead", false, { specSession: true }],
    ["its subagent", true, { specSession: true }, "agent_1"],
    ["another session", true, {}],
  ])("a write to .scratch by %s asks: %s", async (_, asks, over, agentID) => {
    const dir = mkdtempSync(join(tmpdir(), "scratch-"));
    try {
      const scratch = join(dir, ".scratch");
      mkdirSync(scratch);
      const input = { file_path: join(scratch, "notes.md"), content: "x" };
      const c = await call(
        { ...over, mode: "plan", additionalDirectories: [scratch] },
        "Write",
        input,
        agentID,
      );
      expect(c.asked).toBe(asks);
      expect(c.answer?.behavior).toBe(asks ? "deny" : "allow");
    } finally {
      rmSync(dir, { recursive: true });
    }
  });
});

describe("a spec session's commit guard", () => {
  const COMMIT = {
    session_id: SID,
    transcript_path: "/t",
    cwd: CWD,
    hook_event_name: "PreToolUse",
    tool_name: "Bash",
    tool_input: { command: "git commit -am build" },
    tool_use_id: "toolu_b",
  } as HookInput;
  const DENIED = { hookSpecificOutput: { permissionDecision: "deny" } };

  // One turn: the guard asked, a plan proposed and approved, the guard asked
  // again.
  it("holds past the plan's approval, which keeps the session in plan", async () => {
    const signal = new AbortController().signal;
    const got: Record<string, unknown> = {};
    const sdk = fakeSDK([
      async (ctx) => {
        const u = await ctx.next();
        ctx.emit(init());
        // The spec guard: the Bash matcher after the irreversible guard's.
        const bash = ctx.options.hooks?.PreToolUse?.filter(
          (m) => m.matcher === "Bash|Monitor",
        )[1];
        if (bash === undefined) throw new Error("no spec guard");
        got.before = await bash.hooks[0](COMMIT, "toolu_b", { signal });
        ctx.emit(
          assistant("msg_p", [
            {
              type: "tool_use",
              id: "toolu_p",
              name: "ExitPlanMode",
              input: {},
            },
          ]),
        );
        got.plan = await ctx.ask(
          "ExitPlanMode",
          { plan: "# Plan" },
          { toolUseID: "toolu_p", requestId: "req_p" },
        );
        got.after = await bash.hooks[0](COMMIT, "toolu_b", { signal });
        ctx.emit(result(u));
        await ctx.next();
      },
    ]);
    const h = harness(sdk.query);
    h.start({ specSession: true, mode: "plan", modeCap: "plan" });
    h.send("message.send", { messageId: "m", text: "spec it", origin: "user" });
    await h.kind("plan.proposed");
    h.send("plan.reply", {
      requestId: "req_p",
      decision: "approved",
      mode: "plan",
    });
    await h.kind("turn.ended");
    await h.close();
    expect(got.before).toMatchObject(DENIED);
    expect(got.plan).toMatchObject({ behavior: "deny" });
    expect(got.after).toMatchObject(DENIED);
  });
});

describe("a spec session's mock-writer", () => {
  const SPEC = {
    specSession: true,
    mode: "plan",
    modeCap: "plan",
    agents: {
      "mock-writer": {
        description: "Writes a mock",
        prompt: "You write.",
        model: "inherit",
        tools: ["Write"],
        permissionMode: "acceptEdits",
      },
    },
  };
  const hookInput = (
    event: "PreToolUse" | "PostToolUse" | "PostToolUseFailure",
    id: string,
    type: string,
  ) =>
    ({
      session_id: SID,
      transcript_path: "/t",
      cwd: CWD,
      hook_event_name: event,
      tool_name: "Agent",
      tool_input: { subagent_type: type, prompt: "p", description: "d" },
      tool_use_id: id,
      ...(event === "PostToolUse" && { tool_response: {} }),
      ...(event === "PostToolUseFailure" && { error: "failed" }),
    }) as HookInput;

  // Step is one subagent call's hooks, run as Claude Code runs them: every
  // matching hook of the event, all awaited. modes is what the SDK was set to
  // once they finished. Result: the call's result message alone (a refused
  // launch). Write: a Write's PreToolUse hooks, by the agent type named (""
  // the lead); their decisions go to writes. Wrote: that Write's
  // PostToolUse hooks. Ask, Plan: the lead's AskUserQuestion, ExitPlanMode,
  // likewise. End: the turn ends and a message of the origin named begins the
  // next one; Steer: one is read into the running turn;
  // Steered, Read: the same in two steps. Answer: a question is
  // put to the owner, who answers with replyToQuestion; Asked, Reply: the same in two steps.
  type Step = [
    (
      | "PreToolUse"
      | "PostToolUse"
      | "PostToolUseFailure"
      | "Result"
      | "Write"
      | "Wrote"
      | "Ask"
      | "Plan"
      | "End"
      | "Steer"
      | "Steered"
      | "Read"
      | "Answer"
      | "Asked"
      | "Reply"
    ),
    string,
    string,
  ];

  let replyToQuestion: Record<string, unknown> = {};

  // turn plays one turn of steps, then ends it, and returns the SDK's modes
  // after each step and at the end, and the drafts.
  async function turn(
    over: Record<string, unknown>,
    steps: Step[],
    inTurn = 0,
  ) {
    const signal = new AbortController().signal;
    const after: string[][] = [];
    const writes: unknown[] = [];
    let ends = 0;
    const turnsEnded = (n: number) =>
      waitFor(
        () => h.drafts.filter((d) => d.kind === "turn.ended").length === n,
        "the turns' ends",
      );
    const sdk = fakeSDK([
      async (ctx) => {
        let u = await ctx.next();
        let steered: typeof u;
        let asked: Promise<unknown> | undefined;
        let question: EventDraft | undefined;
        ctx.emit(init());
        for (const [event, id, type] of steps) {
          if (event === "Result") {
            ctx.emit({
              ...base,
              type: "user",
              parent_tool_use_id: null,
              message: {
                role: "user",
                content: [
                  {
                    type: "tool_result",
                    tool_use_id: id,
                    content: "refused",
                    is_error: true,
                  },
                ],
              },
            });
            await ctx.drained();
            after.push([...ctx.modes]);
            continue;
          }
          if (event === "End") {
            ctx.emit(result(u));
            ends++;
            await turnsEnded(ends);
            h.send("message.send", {
              messageId: id,
              text: type === "question_reply" ? LATE_DECLINED : "x",
              origin: type,
            });
            u = await ctx.next();
            after.push([...ctx.modes]);
            continue;
          }
          if (event === "Answer" || event === "Asked") {
            asked = ctx.ask(
              "AskUserQuestion",
              {
                questions: [
                  {
                    question: "Fits?",
                    header: "Look",
                    multiSelect: false,
                    options: [
                      { label: "Yes", description: "" },
                      { label: "No", description: "" },
                    ],
                  },
                ],
              },
              { toolUseID: id, requestId: `req_${id}` },
            );
            question = await h.kind("question.asked");
            if (event === "Asked") {
              after.push([...ctx.modes]);
              continue;
            }
          }
          if (event === "Answer" || event === "Reply") {
            h.send("question.reply", {
              requestId: (question!.data as { requestId: string }).requestId,
              ...replyToQuestion,
            });
            await asked;
            after.push([...ctx.modes]);
            continue;
          }
          if (event === "Steer" || event === "Steered") {
            h.send("message.send", {
              messageId: id,
              text: "x",
              origin: type,
              whenBusy: "steer",
            });
            steered = await ctx.next();
            if (event === "Steered") {
              after.push([...ctx.modes]);
              continue;
            }
          }
          if (event === "Steer" || event === "Read") {
            ctx.emit({
              ...base,
              type: "command_lifecycle",
              command_uuid: steered!.uuid,
              state: "started",
            });
            await waitFor(
              () =>
                h.drafts.some(
                  (d) =>
                    d.kind === "message.user" &&
                    (d.data as { messageId: string }).messageId === id,
                ),
              "the steered message read",
            );
            after.push([...ctx.modes]);
            continue;
          }
          if (
            event === "Write" ||
            event === "Wrote" ||
            event === "Ask" ||
            event === "Plan"
          ) {
            const name =
              event === "Ask"
                ? "AskUserQuestion"
                : event === "Plan"
                  ? "ExitPlanMode"
                  : "Write";
            const on = event === "Wrote" ? "PostToolUse" : "PreToolUse";
            const input = {
              session_id: SID,
              transcript_path: "/t",
              cwd: CWD,
              hook_event_name: on,
              tool_name: name,
              tool_input:
                name !== "Write"
                  ? {}
                  : { file_path: `${CWD}/x.html`, content: "x" },
              tool_use_id: id,
              ...(type !== "" && { agent_id: "ag1", agent_type: type }),
            } as HookInput;
            const out = await Promise.all(
              (ctx.options.hooks?.[on] ?? [])
                .filter(
                  (m) =>
                    // Not specPlanHook's own matcher: no host answers here.
                    m.matcher !== "ExitPlanMode" &&
                    m.matcher?.split("|").includes(name),
                )
                .flatMap((m) => m.hooks.map((hk) => hk(input, id, { signal }))),
            );
            writes.push(...out.filter((o) => Object.keys(o).length > 0));
            after.push([...ctx.modes]);
            continue;
          }
          const matchers = (ctx.options.hooks?.[event] ?? []).filter(
            (m) => m.matcher === "Agent|Task",
          );
          await Promise.all(
            matchers.flatMap((m) =>
              m.hooks.map((hk) =>
                hk(hookInput(event, id, type), id, { signal }),
              ),
            ),
          );
          if (event === "PreToolUse" && ctx.modes.at(-1) === "acceptEdits") {
            // What the SDK reports in the window is no drift.
            ctx.emit({
              ...base,
              type: "system",
              subtype: "status",
              status: null,
              permissionMode: "acceptEdits",
            });
            await ctx.drained();
          }
          after.push([...ctx.modes]);
        }
        // The turn waits for that many mode changes before it ends: those
        // came from the steps, not from the turn's end.
        await waitFor(() => ctx.modes.length >= inTurn, "the mode changes");
        ctx.emit(result(u));
        await ctx.next();
      },
    ]);
    const h = harness(sdk.query);
    h.start({ ...SPEC, ...over });
    h.send("message.send", { messageId: "m", text: "mock it", origin: "user" });
    const turns = 1 + steps.filter(([event]) => event === "End").length;
    await turnsEnded(turns);
    await h.close();
    return { after, writes, modes: sdk.calls[0].modes, drafts: h.drafts };
  }

  it("leaves plan for its run alone, unseen by the owner", async () => {
    const t = await turn(
      {},
      [
        ["PreToolUse", "a1", "mock-writer"],
        ["PostToolUse", "a1", "mock-writer"],
      ],
      2,
    );
    // The launch waits for acceptEdits; its result puts plan back.
    expect(t.after[0]).toEqual(["acceptEdits"]);
    expect(t.modes).toEqual(["acceptEdits", "plan"]);
    expect(t.drafts.filter((d) => d.kind === "session.settings")).toEqual([]);
    expect(
      t.drafts.filter(
        (d) =>
          d.kind === "notice" &&
          (d.data as { code: string }).code === "mode_unmapped",
      ),
    ).toEqual([]);
  });

  it("keeps acceptEdits until the last of two runs ends, also on a failure", async () => {
    const t = await turn(
      {},
      [
        ["PreToolUse", "a1", "mock-writer"],
        ["PreToolUse", "a2", "mock-writer"],
        ["PostToolUseFailure", "a1", "mock-writer"],
        ["PostToolUse", "a2", "mock-writer"],
      ],
      2,
    );
    expect(t.after[2]).toEqual(["acceptEdits"]);
    expect(t.modes).toEqual(["acceptEdits", "plan"]);
  });

  it("puts plan back with the result of a launch refused after it opened", async () => {
    const t = await turn(
      {},
      [
        ["PreToolUse", "a1", "mock-writer"],
        ["Result", "a1", "mock-writer"],
      ],
      2,
    );
    expect(t.modes).toEqual(["acceptEdits", "plan"]);
  });

  it("asks the owner for a write in the window unless the mock-writer's", async () => {
    const ASK = {
      hookSpecificOutput: {
        hookEventName: "PreToolUse",
        permissionDecision: "ask",
      },
    };
    const t = await turn({}, [
      ["Write", "w0", ""],
      ["PreToolUse", "a1", "mock-writer"],
      ["Write", "w1", "mock-writer"],
      ["Write", "w2", ""],
      ["Write", "w3", "general-purpose"],
      ["PostToolUse", "a1", "mock-writer"],
      ["Write", "w4", ""],
    ]);
    // Outside the window plan's own rules decide: no answer from the hook.
    expect(t.writes).toEqual([ASK, ASK]);
  });

  const REFUSED = {
    hookSpecificOutput: {
      hookEventName: "PreToolUse",
      permissionDecision: "deny",
      permissionDecisionReason: MOCK_UNSEEN,
    },
  };
  const BUILT: Step[] = [
    ["PreToolUse", "a1", "mock-writer"],
    ["Wrote", "w1", "mock-writer"],
    ["PostToolUse", "a1", "mock-writer"],
  ];

  const RUNNING = {
    hookSpecificOutput: {
      ...REFUSED.hookSpecificOutput,
      permissionDecisionReason: MOCK_RUNNING,
    },
  };

  it("lets a question through once the mock is written, a plan not", async () => {
    const t = await turn({}, [...BUILT, ["Ask", "q1", ""], ["Plan", "p1", ""]]);
    expect(t.writes).toEqual([REFUSED]);
  });

  it("refuses a question and a plan beside the running mock-writer", async () => {
    const t = await turn({}, [
      ["PreToolUse", "a1", "mock-writer"],
      ["Wrote", "w1", "mock-writer"],
      ["Ask", "q1", ""],
      ["Plan", "p1", ""],
      ["PostToolUse", "a1", "mock-writer"],
    ]);
    expect(t.writes).toEqual([RUNNING, RUNNING]);
  });

  it("wants every question of a dialog answered", () => {
    const req = {
      requestId: "r",
      toolName: "AskUserQuestion",
      toolUseID: "t",
      input: {
        questions: [{ question: "Fits?" }, { question: "Which database?" }],
      },
    };
    const allow = (answers: Record<string, string>) =>
      ({ behavior: "allow", updatedInput: { answers } }) as PermissionResult;
    expect(answeredAll(req, allow({ "Which database?": "SQLite" }))).toBe(
      false,
    );
    expect(
      answeredAll(req, allow({ "Fits?": "Yes", "Which database?": "SQLite" })),
    ).toBe(true);
  });

  it("lets a plan through after a run that wrote nothing", async () => {
    const t = await turn({}, [
      ["PreToolUse", "a1", "mock-writer"],
      ["PostToolUse", "a1", "mock-writer"],
      ["Plan", "p1", ""],
    ]);
    expect(t.writes).toEqual([]);
  });

  it("lets a plan through only after the owner's message, not another session's", async () => {
    const t = await turn({}, [
      ...BUILT,
      ["End", "m2", "child_report"],
      ["Plan", "p1", ""],
      ["End", "m3", "user"],
      ["Plan", "p2", ""],
    ]);
    expect(t.writes).toEqual([REFUSED]);
  });

  it("takes a message steered in before the mock was written for no answer to it", async () => {
    const t = await turn({}, [
      ["PreToolUse", "a1", "mock-writer"],
      ["Steered", "m2", "user"],
      ["Wrote", "w1", "mock-writer"],
      ["PostToolUse", "a1", "mock-writer"],
      ["Read", "m2", ""],
      ["Plan", "p1", ""],
    ]);
    expect(t.writes).toEqual([REFUSED]);
  });

  it("lets a plan through once the owner's steered message is read", async () => {
    const t = await turn({}, [
      ...BUILT,
      ["Steer", "m2", "child_report"],
      ["Plan", "p1", ""],
      ["Steer", "m3", "user"],
      ["Plan", "p2", ""],
    ]);
    expect(t.writes).toEqual([REFUSED]);
  });

  it("takes a late question declined for no answer to the mock", async () => {
    const t = await turn({}, [
      ...BUILT,
      ["End", "m2", "question_reply"],
      ["Plan", "p1", ""],
    ]);
    expect(t.writes).toEqual([REFUSED]);
  });

  it("takes the answer to a question asked before the mock for none to it", async () => {
    replyToQuestion = { answers: [{ questionId: "q0", optionIds: ["o0"] }] };
    const t = await turn({}, [
      ["Asked", "q1", ""],
      ...BUILT,
      ["Reply", "q1", ""],
      ["Plan", "p1", ""],
    ]);
    expect(t.writes).toEqual([REFUSED]);
  });

  it.each([
    ["answered", { answers: [{ questionId: "q0", optionIds: ["o0"] }] }, []],
    ["declined", { declined: true }, [REFUSED]],
    ["replied to with nothing", { answers: [] }, [REFUSED]],
  ])("a question %s in the mock's turn", async (_, reply, writes) => {
    replyToQuestion = reply;
    const t = await turn({}, [
      ...BUILT,
      ["Answer", "q1", ""],
      ["Plan", "p1", ""],
    ]);
    expect(t.writes).toEqual(writes);
  });

  it("puts plan back at the turn's end when no result came", async () => {
    const t = await turn({}, [["PreToolUse", "a1", "mock-writer"]]);
    expect(t.after[0]).toEqual(["acceptEdits"]);
    expect(t.modes).toEqual(["acceptEdits", "plan"]);
  });

  it.each([
    ["another subagent", {}, "Explore"],
    ["a session with no spec", { specSession: false }, "mock-writer"],
  ])("leaves the mode alone for %s", async (_, over, type) => {
    const t = await turn(over, [
      ["PreToolUse", "a1", type],
      ["PostToolUse", "a1", type],
    ]);
    expect(t.modes).toEqual([]);
  });
});
