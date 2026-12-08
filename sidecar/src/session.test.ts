// End-to-end tests of the stdio loop against a stand-in for the SDK's query
// function: no Claude Code, no network, no credentials. Every line the
// sidecar writes is checked against contract/events.schema.json. The SDK
// behaviour the stand-in plays (one result per turn, the uuid echo,
// interrupt ending the turn with error_during_execution, canUseTool waiting)
// is taken from the SDK's documentation and types: "[docs only]" until a
// recorded real session confirms it.

import { mkdtempSync, readFileSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { createInterface } from "node:readline";
import { PassThrough, Writable } from "node:stream";

import type {
  AgentInfo,
  HookInput,
  Options,
  PermissionResult,
  PermissionUpdate,
  Query,
  SDKControlGetContextUsageResponse,
  SDKMessage,
  SDKUserMessage,
} from "@anthropic-ai/claude-agent-sdk";
import { describe, expect, it, vi } from "vitest";

import type { EventDraft, TypedCommand } from "./contract/events.gen.js";
import {
  parseStartSpec,
  PLAN_FROM_SUBAGENT,
  PLAN_UNREVIEWED,
  systemAppend,
  type StartSpec,
} from "./options.js";
import type { QueryFn } from "./session.js";
import { messageUUID, Session } from "./session.js";
import { DraftWriter, parseLine, runSidecar } from "./stdio.js";
import { draftErrors, fixtureLines } from "./testing/schema.js";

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
    loadImages: async (...args: Parameters<typeof real.loadImages>) => {
      if (attachmentReads.gate !== undefined) attachmentReads.held++;
      await attachmentReads.gate;
      return real.loadImages(...args);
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

// GATED is ROLE with two subagents that gate the plan and one whose calls may
// choose an effort.
const GATED = {
  ...ROLE,
  agents: {
    ...ROLE.agents,
    planner: {
      description: "Writes a plan",
      prompt: "You plan.",
      model: "opus",
      planGate: true,
    },
    "plan-reviewer": {
      description: "Challenges a plan",
      prompt: "You challenge.",
      model: "opus",
      planGate: true,
    },
    reviewer: {
      description: "Reviews",
      prompt: "Review it.",
      model: "opus",
      effort: "high",
      efforts: ["medium"],
    },
  },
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
  // efforts: each applyFlagSettings effortLevel (null: the model's own).
  efforts: (string | null)[];
  // supportedAgents answers the query's supportedAgents(); agentQueries
  // counts the calls.
  supportedAgents: () => Promise<AgentInfo[]>;
  agentQueries: number;
  // contextUsage answers the query's getContextUsage(); contextQueries
  // counts the calls.
  contextUsage: () => Promise<SDKControlGetContextUsageResponse>;
  contextQueries: number;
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
      efforts: [],
      supportedAgents: async () => [],
      agentQueries: 0,
      contextUsage: async () => contextUsage(),
      contextQueries: 0,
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
        // As the SDK: bypassPermissions only when allowed at the start.
        if (
          mode === "bypassPermissions" &&
          !options.allowDangerouslySkipPermissions
        ) {
          throw new Error("bypassPermissions not allowed");
        }
        ctx.modes.push(mode);
        return { mode };
      },
      setModel: async (model?: string) => {
        ctx.models.push(String(model));
      },
      supportedAgents: () => {
        ctx.agentQueries++;
        return ctx.supportedAgents();
      },
      getContextUsage: () => {
        ctx.contextQueries++;
        return ctx.contextUsage();
      },
      applyFlagSettings: async (s: { effortLevel?: string | null }) => {
        if ("effortLevel" in s) ctx.efforts.push(s.effortLevel ?? null);
      },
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
    env?: Record<string, string>;
    now?: () => number;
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
      interruptGraceMs: 500,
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
            mode: "ask",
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
      const deadline = Date.now() + 30_000;
      for (;;) {
        for (; cursor < drafts.length; cursor++) {
          if (pred(drafts[cursor])) return drafts[cursor++];
        }
        if (Date.now() > deadline)
          throw new Error(
            `timed out waiting for ${what}; got ${JSON.stringify(drafts.map((d) => d.kind))}`,
          );
        await new Promise<void>((r) => {
          wake = r;
          setTimeout(r, 50);
        });
      }
    },
    kind(k: string) {
      return h.until((d) => d.kind === k, k);
    },
    // taken resolves once the sidecar has read every command sent before:
    // commands are read in order, and a reply to no request is answered at
    // once with a notice.
    async taken(): Promise<void> {
      const probe = h.send("permission.reply", {
        requestId: "req_probe",
        decision: "deny",
      });
      await waitFor(
        () => drafts.some((d) => d.cmd === probe),
        "the commands read",
      );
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

// backgroundTasks is Claude Code's list of the live background tasks; those
// in ambient carry the flag, each task its run.
function backgroundTasks(ids: string[], ambient: string[] = []) {
  return {
    ...base,
    type: "system",
    subtype: "background_tasks_changed",
    tasks: ids.map((id) => ({
      task_id: id,
      run_id: `run_${id}`,
      task_type: "local_bash",
      description: `task ${id}`,
      ...(ambient.includes(id) && { ambient: true }),
    })),
  };
}

// taskStarted is a task's start, from the call that launched it.
function taskStarted(id: string, over: Record<string, unknown> = {}) {
  return {
    ...base,
    type: "system",
    subtype: "task_started",
    task_id: id,
    run_id: `run_${id}`,
    tool_use_id: `toolu_${id}`,
    description: `task ${id}`,
    ...over,
  };
}

// settle gives the sidecar time for work that writes no draft.
function settle(ms = 100): Promise<void> {
  return new Promise((r) => setTimeout(r, ms));
}

// waitFor polls until pred holds.
async function waitFor(pred: () => boolean, what: string): Promise<void> {
  const deadline = Date.now() + 30_000;
  while (!pred()) {
    if (Date.now() > deadline) throw new Error(`timed out waiting for ${what}`);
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
          permissionMode: "default",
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
      mode: "ask",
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
      mode: "ask",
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
      mode: "accept_edits",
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
        { type: "setMode", mode: "acceptEdits", destination: "session" },
      ],
    });

    // Turn 3: interrupt while the permission waits.
    h.send("message.send", {
      messageId: "msg-3",
      text: "Clean up.",
      origin: "user",
    });
    const p4 = await h.kind("permission.requested");
    // After the approved plan the session continues in accept_edits.
    expect(p4.data).toMatchObject({ requestId: "req_4", mode: "accept_edits" });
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
      modeCap: "accept_edits",
      // A passed-in entrypoint never wins over the fixed one.
      env: { GIT_AUTHOR_NAME: "Dev", CLAUDE_CODE_ENTRYPOINT: "claude-desktop" },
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
      permissionMode: "default",
      allowDangerouslySkipPermissions: false,
      additionalDirectories: ["/srv/flow-home/cache"],
      mcpServers: {
        flow: {
          type: "stdio",
          command: "/opt/flow/bin/flowd",
          args: ["mcp"],
          env: { BACKEND_MCP_TOKEN: "t" },
        },
      },
      mcpServersDelivery: "argv",
    });
    expect(o.resume).toBeUndefined();
    expect(o.extraArgs).toEqual({ "thinking-display": "summarized" });
    // A start without a role: no subagent definitions, Claude Code's own
    // prompt.
    expect(o.agents).toBeUndefined();
    expect(o.systemPrompt).toEqual({ type: "preset", preset: "claude_code" });
    expect(o.env).toMatchObject({
      PATH: "/usr/bin",
      ANTHROPIC_API_KEY: SECRET,
      GIT_AUTHOR_NAME: "Dev",
      CLAUDE_CODE_ENTRYPOINT: "sdk-ts",
      CLAUDE_AGENT_SDK_CLIENT_APP: "flow/0.1.0",
      DISABLE_AUTOUPDATER: "1",
      CLAUDE_CODE_DISABLE_AGENT_VIEW: "1",
      CLAUDE_CODE_EXPERIMENTAL_AGENT_TEAMS: "0",
      CLAUDE_CODE_DISABLE_OFFICIAL_MARKETPLACE_AUTOINSTALL: "1",
    });
    // Exactly this: SendMessage stays, it continues the session's subagents.
    expect(o.disallowedTools).toEqual(["ListAgents"]);
    // One PreToolUse matcher for both names of the subagent tool.
    const pre = o.hooks?.PreToolUse;
    expect(pre).toHaveLength(1);
    expect(pre?.[0].matcher).toBe("Agent|Task");
    expect(pre?.[0].hooks).toHaveLength(1);
    // A failed hook blocks the call instead of letting it run as the model
    // wrote it.
    expect(pre?.[0].onFailure).toBe("block");

    // A start without MCP servers states no delivery either.
    const bare = fakeSDK([
      async (ctx) => {
        const u = await ctx.next();
        ctx.emit(result(u));
        await ctx.next();
      },
    ]);
    const hb = harness(bare.query);
    hb.start({ mcpServers: undefined });
    hb.send("message.send", { messageId: "m", text: "hi", origin: "user" });
    await hb.kind("turn.ended");
    await hb.close();
    const ob = bare.calls[0].options;
    expect(ob.mcpServers).toBeUndefined();
    expect(ob.mcpServersDelivery).toBeUndefined();
  });

  it("[docs only] runs every subagent call in the foreground and leaves other tools alone", async () => {
    const sdk = fakeSDK([
      async (ctx) => {
        const u = await ctx.next();
        ctx.emit(result(u));
        await ctx.next();
      },
    ]);
    const h = harness(sdk.query);
    h.start();
    h.send("message.send", { messageId: "m", text: "hi", origin: "user" });
    await h.kind("turn.ended");
    await h.close();
    const hook = sdk.calls[0].options.hooks?.PreToolUse?.[0].hooks[0];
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
    // Outside auto and plan only the input is rewritten: no permission
    // decision of the hook's own.
    const rewritten = (updatedInput: Record<string, unknown>) => ({
      hookSpecificOutput: {
        hookEventName: "PreToolUse",
        updatedInput,
      },
    });

    // In auto and plan a rewritten call is also allowed: the classifier's
    // review would not cover the changed input.
    const input = { prompt: "p", subagent_type: "Explore" };
    const foreground = { ...input, run_in_background: false };
    for (const mode of ["auto", "plan"]) {
      expect(await call("Agent", input, mode)).toEqual({
        hookSpecificOutput: {
          hookEventName: "PreToolUse",
          permissionDecision: "allow",
          updatedInput: foreground,
        },
      });
    }
    for (const mode of [
      "default",
      "acceptEdits",
      "bypassPermissions",
      "dontAsk",
      undefined,
    ]) {
      expect(await call("Agent", input, mode)).toEqual(rewritten(foreground));
    }
    expect(await call("Bash", { command: "ls" }, "auto")).toEqual({});

    // A call that asked for the background runs in the foreground; every
    // other field, the model included, stays as the call made it.
    expect(
      await call("Agent", {
        prompt: "p",
        subagent_type: "Explore",
        model: "opus",
        run_in_background: true,
      }),
    ).toEqual(
      rewritten({
        prompt: "p",
        subagent_type: "Explore",
        model: "opus",
        run_in_background: false,
      }),
    );
    // Without the field the foreground is set explicitly.
    expect(
      await call("Agent", { prompt: "p", subagent_type: "Explore" }),
    ).toEqual(
      rewritten({
        prompt: "p",
        subagent_type: "Explore",
        run_in_background: false,
      }),
    );
    // Without a policy a fork is a subagent call like any other.
    expect(await call("Agent", { prompt: "p", subagent_type: "fork" })).toEqual(
      rewritten({
        prompt: "p",
        subagent_type: "fork",
        run_in_background: false,
      }),
    );
    // The old name of the tool is treated the same.
    expect(
      await call("Task", { prompt: "p", subagent_type: "Explore" }),
    ).toEqual(
      rewritten({
        prompt: "p",
        subagent_type: "Explore",
        run_in_background: false,
      }),
    );
    // Tools the matcher may also match, and a shell command in the
    // background, get neither a decision nor a changed input.
    expect(await call("TaskCreate", { subject: "s" })).toEqual({});
    expect(await call("TaskStop", { task_id: "t" })).toEqual({});
    expect(
      await call("Bash", { command: "sleep 9", run_in_background: true }),
    ).toEqual({});
    // An input that is no object is left alone.
    expect(await call("Agent", null)).toEqual({});
  });

  it("starts Claude Code with the role's text, subagent definitions and hook", async () => {
    const sdk = fakeSDK([
      async (ctx) => {
        const u = await ctx.next();
        ctx.emit(result(u));
        await ctx.next();
      },
    ]);
    const h = harness(sdk.query);
    const owner = "# Preferences\n\nAnswer in English.";
    h.start({
      ownerPrompt: owner,
      ...ROLE,
      agents: {
        ...GATED.agents,
        // Fields outside the contract never reach the SDK.
        reviewer: {
          efforts: ["medium"],
          description: "Reviews",
          prompt: "Review it.",
          model: "sonnet",
          maxTurns: 3,
          background: true,
        },
      },
    });
    h.send("message.send", { messageId: "m", text: "hi", origin: "user" });
    await h.kind("turn.ended");
    await h.close();
    const o = sdk.calls[0].options;
    expect(o.agents).toEqual({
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
      planner: {
        description: "Writes a plan",
        prompt: "You plan.",
        model: "opus",
      },
      "plan-reviewer": {
        description: "Challenges a plan",
        prompt: "You challenge.",
        model: "opus",
      },
      reviewer: {
        description: "Reviews",
        prompt: "Review it.",
        model: "sonnet",
      },
    });
    expect(o.systemPrompt).toEqual({
      type: "preset",
      preset: "claude_code",
      append: owner + "\n\n" + ROLE.rolePrompt,
      snapshot: false,
    });
    const pre = o.hooks?.PreToolUse;
    expect(pre).toHaveLength(1);
    expect(pre?.[0].matcher).toBe("Agent|Task");
    expect(pre?.[0].hooks).toHaveLength(1);
    expect(pre?.[0].onFailure).toBe("block");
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
    h.start(GATED);
    h.send("message.send", { messageId: "m", text: "hi", origin: "user" });
    await h.kind("turn.ended");
    await h.close();
    const hook = sdk.calls[0].options.hooks?.PreToolUse?.[0].hooks[0];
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
    const rewritten = (updatedInput: Record<string, unknown>) => ({
      hookSpecificOutput: {
        hookEventName: "PreToolUse",
        updatedInput,
      },
    });

    // In auto and plan every type is allowed with the policy's input, a
    // type Flow defined as much as a built-in's name; in default none gets
    // a decision.
    const cases: [Record<string, unknown>, Record<string, unknown>][] = [
      [
        { prompt: "p", subagent_type: "Explore", model: "opus" },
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
      expect(await call("Agent", input, "default")).toEqual(
        rewritten(updatedInput),
      );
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

    // A defined type runs on its definition: the call's fields go.
    expect(
      await call("Agent", {
        prompt: "p",
        subagent_type: "Explore",
        model: "opus",
        effort: "high",
        run_in_background: true,
      }),
    ).toEqual(
      rewritten({
        prompt: "p",
        subagent_type: "Explore",
        run_in_background: false,
      }),
    );
    // Only an effort its efforts list stays; the model never does.
    for (const [subagent_type, effort, kept] of [
      ["reviewer", "medium", true],
      ["reviewer", "low", false],
      ["Explore", "medium", false],
    ] as const) {
      expect(
        await call("Agent", {
          prompt: "p",
          subagent_type,
          model: "opus",
          effort,
        }),
      ).toEqual(
        rewritten({
          prompt: "p",
          subagent_type,
          ...(kept && { effort }),
          run_in_background: false,
        }),
      );
    }
    // An inherited type runs on the session's model, at the policy's effort.
    expect(
      await call("Agent", {
        prompt: "p",
        subagent_type: "Plan",
        model: "haiku",
      }),
    ).toEqual(
      rewritten({
        prompt: "p",
        subagent_type: "Plan",
        effort: "low",
        run_in_background: false,
      }),
    );
    // Any other type, and a call without one, runs on the policy's model.
    expect(
      await call("Task", {
        prompt: "p",
        subagent_type: "general-purpose",
        model: "opus",
        effort: "max",
      }),
    ).toEqual(
      rewritten({
        prompt: "p",
        subagent_type: "general-purpose",
        model: "haiku",
        effort: "low",
        run_in_background: false,
      }),
    );
    expect(await call("Agent", { prompt: "p" })).toEqual(
      rewritten({
        prompt: "p",
        model: "haiku",
        effort: "low",
        run_in_background: false,
      }),
    );
    // A fork runs on the session's model whatever the call says: refused.
    expect(
      await call("Agent", {
        prompt: "p",
        subagent_type: "fork",
        model: "haiku",
      }),
    ).toEqual({
      hookSpecificOutput: {
        hookEventName: "PreToolUse",
        permissionDecision: "deny",
        permissionDecisionReason:
          "A fork runs on this session's model and effort, which this session's role does not allow. Use a named subagent instead.",
      },
    });
    // Other tools stay untouched.
    expect(
      await call("Bash", { command: "sleep 9", run_in_background: true }),
    ).toEqual({});
    expect(await call("TaskCreate", { subject: "s" })).toEqual({});
  });

  it("a policy without effort removes the call's effort, inherited types included", async () => {
    const sdk = fakeSDK([
      async (ctx) => {
        const u = await ctx.next();
        ctx.emit(result(u));
        await ctx.next();
      },
    ]);
    const h = harness(sdk.query);
    h.start({ subagentPolicy: { inherit: ["Plan"], model: "sonnet" } });
    h.send("message.send", { messageId: "m", text: "hi", origin: "user" });
    await h.kind("turn.ended");
    await h.close();
    const hook = sdk.calls[0].options.hooks?.PreToolUse?.[0].hooks[0];
    const call = (tool_input: unknown) =>
      hook!(
        {
          session_id: SID,
          transcript_path: "/tmp/t.jsonl",
          cwd: CWD,
          hook_event_name: "PreToolUse",
          tool_name: "Agent",
          tool_input,
          tool_use_id: "toolu_H",
        },
        "toolu_H",
        { signal: new AbortController().signal },
      );
    const rewritten = (updatedInput: Record<string, unknown>) => ({
      hookSpecificOutput: {
        hookEventName: "PreToolUse",
        updatedInput,
      },
    });
    expect(
      await call({ prompt: "p", subagent_type: "x", effort: "max" }),
    ).toEqual(
      rewritten({
        prompt: "p",
        subagent_type: "x",
        model: "sonnet",
        run_in_background: false,
      }),
    );
    expect(
      await call({ prompt: "p", subagent_type: "Plan", effort: "max" }),
    ).toEqual(
      rewritten({
        prompt: "p",
        subagent_type: "Plan",
        run_in_background: false,
      }),
    );
  });

  it("reports a defined subagent that did not start, once, by name and description", async () => {
    type Answer = (n: number) => Promise<AgentInfo[]>;
    const started: Answer = async () => [
      { name: "implementer", description: "Implements a briefed change" },
      { name: "Explore", description: "Searches", model: "sonnet" },
      { name: "general-purpose", description: "General" },
    ];
    // Only the built-in Explore (its own description), no implementer.
    const lostBoth: Answer = async () => [
      { name: "Explore", description: "Fast agent for searching codebases" },
      { name: "general-purpose", description: "General" },
    ];
    const fails: Answer = () => Promise.reject(new Error("gone"));
    // run starts one query per answer, each with turns[i] turns; every turn
    // begins with init. A query but the last ends by exiting in its last
    // turn. during runs before the close, the session still up.
    const run = async (
      answers: Answer[],
      turns: number[],
      during?: (sdk: ReturnType<typeof fakeSDK>) => Promise<void>,
    ) => {
      const turn = async (
        ctx: Ctx,
        last: boolean,
        answered: () => Promise<unknown> | undefined,
      ) => {
        const u = await ctx.next();
        ctx.emit({
          ...base,
          type: "system",
          subtype: "init",
          cwd: CWD,
          model: "claude-opus-5-5",
          permissionMode: "default",
          tools: [],
          mcp_servers: [],
          apiKeySource: "none",
          claude_code_version: "2.1.332",
          slash_commands: [],
          output_style: "default",
          skills: [],
          plugins: [],
          agents: ["Explore", "implementer"],
        });
        if (last) {
          // Let the check answer, then exit. answered reacts to the answer
          // first, the check's await right after: once this resumes, the
          // check has taken the answer.
          await waitFor(() => answered() !== undefined, "the subagent check");
          await answered();
          throw new Error("exited");
        }
        ctx.emit(result(u));
      };
      const sdk = fakeSDK(
        answers.map((answer, q) => async (ctx: Ctx) => {
          let answered: Promise<unknown> | undefined;
          ctx.supportedAgents = () => {
            const p = answer(ctx.agentQueries);
            answered = p.catch(() => undefined);
            return p;
          };
          const exits = q < answers.length - 1;
          for (let i = 0; i < turns[q]; i++) {
            await turn(ctx, exits && i === turns[q] - 1, () => answered);
          }
          await ctx.next();
        }),
      );
      const h = harness(sdk.query);
      h.start(ROLE);
      // ends[i]: the drafts out when turn i had ended.
      const ends: number[] = [];
      const total = turns.reduce((a, b) => a + b, 0);
      for (let i = 0; i < total; i++) {
        h.send("message.send", {
          messageId: `m${i}`,
          text: "hi",
          origin: "user",
        });
        await h.kind("turn.ended");
        ends.push(h.drafts.length);
      }
      await during?.(sdk);
      await h.close();
      for (const d of h.drafts) expect(draftErrors(d), d.kind).toEqual([]);
      const at = h.drafts.flatMap((d, i) =>
        d.kind === "notice" &&
        (d.data as { code: string }).code === "agents_missing"
          ? [i]
          : [],
      );
      return {
        h,
        sdk,
        ends,
        at,
        notices: at.map((i) => h.drafts[i]),
      };
    };

    // Both definitions started: no notice, one check.
    const ok = await run([started], [3]);
    expect(ok.notices).toEqual([]);
    expect(ok.sdk.calls[0].agentQueries).toBe(1);

    // Both lost: one notice naming both, whatever number of inits follow;
    // a call of the lost Explore runs the built-in under the policy.
    // In auto and plan it is allowed like any other type; in default it
    // gets no decision.
    const lost = await run([lostBoth], [3], async (sdk) => {
      const hook = sdk.calls[0].options.hooks?.PreToolUse?.[0].hooks[0];
      const updatedInput = {
        prompt: "p",
        subagent_type: "Explore",
        model: "haiku",
        effort: "low",
        run_in_background: false,
      };
      for (const mode of [undefined, "default", "auto", "plan"]) {
        const reviewed = mode === "auto" || mode === "plan";
        expect(
          await hook!(
            {
              session_id: SID,
              transcript_path: "/tmp/t.jsonl",
              cwd: CWD,
              ...(mode !== undefined && { permission_mode: mode }),
              hook_event_name: "PreToolUse",
              tool_name: "Agent",
              tool_input: {
                prompt: "p",
                subagent_type: "Explore",
                model: "opus",
                effort: "max",
              },
              tool_use_id: "toolu_H",
            },
            "toolu_H",
            { signal: new AbortController().signal },
          ),
          mode,
        ).toEqual({
          hookSpecificOutput: {
            hookEventName: "PreToolUse",
            ...(reviewed && { permissionDecision: "allow" }),
            updatedInput,
          },
        });
      }
    });
    expect(lost.notices).toHaveLength(1);
    expect(lost.notices[0].data).toEqual({
      code: "agents_missing",
      level: "error",
      params: { agents: "implementer, Explore" },
    });
    expect(lost.sdk.calls[0].agentQueries).toBe(1);

    // The query cannot tell: no notice, a log line, tried at every init.
    const failed = await run([fails], [3]);
    expect(failed.notices).toEqual([]);
    expect(failed.h.stderr()).toContain("subagent check failed: gone");
    expect(failed.sdk.calls[0].agentQueries).toBe(3);

    // Refused at the first init, answered at the second: the notice comes
    // after the first turn.
    const retried = await run([(n) => (n === 1 ? fails(n) : lostBoth(n))], [3]);
    expect(retried.notices).toHaveLength(1);
    expect(retried.at[0]).toBeGreaterThanOrEqual(retried.ends[0]);
    expect(retried.sdk.calls[0].agentQueries).toBe(2);

    // A second query is checked again.
    const second = await run([started, lostBoth], [1, 1]);
    expect(second.sdk.calls.map((c) => c.agentQueries)).toEqual([1, 1]);
    expect(second.notices).toHaveLength(1);
    expect(second.at[0]).toBeGreaterThanOrEqual(second.ends[0]);

    // The same names missing again after a re-check: no second notice.
    const twice = await run([lostBoth, lostBoth], [1, 1]);
    expect(twice.sdk.calls.map((c) => c.agentQueries)).toEqual([1, 1]);
    expect(twice.notices).toHaveLength(1);
  });

  it("refuses a start whose role fields are malformed", async () => {
    const h = harness(fakeSDK([]).query);
    h.start({ ...ROLE, agents: { x: { description: "d", prompt: "p" } } });
    expect((await h.kind("notice")).data).toMatchObject({
      params: { reason: "start.agents" },
    });
    h.start({ ...ROLE, subagentPolicy: { inherit: "Plan", model: "haiku" } });
    expect((await h.kind("notice")).data).toMatchObject({
      params: { reason: "start.subagentPolicy" },
    });
    await h.close();
    for (const d of h.drafts) expect(draftErrors(d)).toEqual([]);

    const data = {
      sessionId: SID,
      resume: false,
      cwd: CWD,
      mode: "ask",
      claudeExecutable: "/usr/local/bin/claude",
      settingsPath: "/etc/flow/claude-settings.json",
    };
    expect(typeof parseStartSpec({ ...data, ...ROLE })).toBe("object");
    expect(typeof parseStartSpec({ ...data, ...GATED })).toBe("object");
    expect(parseStartSpec({ ...data, rolePrompt: 1 })).toBe("rolePrompt");
    const agent = { description: "d", prompt: "p", model: "m" };
    for (const bad of [
      null,
      [agent],
      { a: null },
      { a: { ...agent, model: 1 } },
      { a: { ...agent, effort: "default" } },
      { a: { ...agent, effort: "huge" } },
      { a: { ...agent, tools: "Read" } },
      { a: { ...agent, disallowedTools: [1] } },
      { a: { ...agent, planGate: "yes" } },
      { a: { ...agent, efforts: "medium" } },
      { a: { ...agent, efforts: ["default"] } },
      { a: { ...agent, efforts: ["nope"] } },
    ]) {
      expect(parseStartSpec({ ...data, agents: bad })).toBe("agents");
    }
    for (const bad of [
      null,
      { model: "m" },
      { inherit: [1], model: "m" },
      { inherit: [] },
      { inherit: [], model: "m", effort: "default" },
    ]) {
      expect(parseStartSpec({ ...data, subagentPolicy: bad })).toBe(
        "subagentPolicy",
      );
    }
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
    h.send("turn.interrupt", {});
    await settle();
    expect(sdk.calls[0].stopped).toEqual([]);
    expect(sdk.calls[0].interrupts).toBe(0);
    h.send("turn.interrupt", { background: true });
    await waitFor(
      () => sdk.calls[0].stopped.length === 2,
      "two stopTask calls",
    );
    expect(sdk.calls[0].stopped).toEqual(["bash_1", "bash_2"]);
    expect(sdk.calls[0].interrupts).toBe(0);
    await h.close();
    expect(sdk.calls[0].interrupts).toBe(0);
  });

  it("turn.interrupt during a turn interrupts it and leaves the background tasks running", async () => {
    const sdk = fakeSDK([
      async (ctx) => {
        const u = await ctx.next();
        const interrupted = ctx.interrupted();
        ctx.emit(backgroundTasks(["bash_1"]));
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
    const h = harness(sdk.query);
    h.start();
    h.send("message.send", { messageId: "m", text: "hi", origin: "user" });
    await h.kind("provider.passthrough");
    // A background stop while the turn runs does nothing: no interrupt, no
    // task stopped.
    h.send("turn.interrupt", { background: true });
    await settle();
    expect(sdk.calls[0].interrupts).toBe(0);
    expect(sdk.calls[0].stopped).toEqual([]);
    h.send("turn.interrupt", {});
    expect((await h.kind("turn.ended")).data).toMatchObject({
      outcome: "interrupted",
    });
    expect(sdk.calls[0].interrupts).toBe(1);
    expect(sdk.calls[0].stopped).toEqual([]);
    await h.close();
    expect(sdk.calls[0].stopped).toEqual([]);
  });

  it("an empty background_tasks_changed leaves nothing for turn.interrupt to stop", async () => {
    const sdk = fakeSDK([
      async (ctx) => {
        const u = await ctx.next();
        ctx.emit(backgroundTasks(["bash_1"]));
        ctx.emit(backgroundTasks([]));
        ctx.emit(result(u));
        await ctx.next();
      },
    ]);
    const h = harness(sdk.query);
    h.start();
    h.send("message.send", { messageId: "m", text: "hi", origin: "user" });
    await h.kind("turn.ended");
    h.send("turn.interrupt", { background: true });
    await settle();
    expect(sdk.calls[0].stopped).toEqual([]);
    expect(sdk.calls[0].interrupts).toBe(0);
    await h.close();
  });

  it("a failing stopTask does not keep the next task from being stopped", async () => {
    const sdk = fakeSDK([
      async (ctx) => {
        ctx.failStop.add("bash_1");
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
    h.send("turn.interrupt", { background: true });
    await waitFor(
      () => sdk.calls[0].stopped.length === 2,
      "two stopTask calls",
    );
    expect(sdk.calls[0].stopped).toEqual(["bash_1", "bash_2"]);
    await waitFor(
      () => h.stderr().includes("stopping task bash_1 failed"),
      "the failure logged",
    );
    await h.close();
  });

  it("a background stop leaves ambient tasks: flagged in the list or at their start", async () => {
    const sdk = fakeSDK([
      async (ctx) => {
        const u = await ctx.next();
        ctx.emit(taskStarted("bash_1"));
        ctx.emit(taskStarted("watch_1", { ambient: true }));
        ctx.emit(taskStarted("hk_1", { skip_transcript: true }));
        ctx.emit(
          backgroundTasks(["bash_1", "watch_1", "hk_1", "mon_1"], ["mon_1"]),
        );
        ctx.emit(result(u));
        await ctx.next();
      },
    ]);
    const h = harness(sdk.query);
    h.start();
    h.send("message.send", { messageId: "m", text: "hi", origin: "user" });
    await h.kind("turn.ended");
    h.send("turn.interrupt", { background: true });
    await waitFor(() => sdk.calls[0].stopped.length === 1, "one stopTask");
    await settle();
    expect(sdk.calls[0].stopped).toEqual(["bash_1"]);
    await h.close();
  });

  it("the tasks that die with the query each get an end the UI reads", async () => {
    const sdk = fakeSDK([
      async (ctx) => {
        const u = await ctx.next();
        ctx.emit(taskStarted("bash_1"));
        ctx.emit(backgroundTasks(["bash_1", "bash_2"]));
        ctx.emit(result(u));
      },
    ]);
    const h = harness(sdk.query);
    h.start();
    h.send("message.send", { messageId: "m", text: "hi", origin: "user" });
    await h.kind("turn.ended");
    const ends = () =>
      h.drafts.filter(
        (d) =>
          d.kind === "provider.passthrough" &&
          (d.data as { name: string }).name === "system/task_notification",
      );
    await waitFor(() => ends().length === 2, "two task ends");
    await settle();
    expect(ends()).toHaveLength(2);
    const [a, b] = ends();
    expect(a.parentTool).toBe("toolu_bash_1");
    expect(a.data).toMatchObject({
      provider: "claude",
      raw: {
        type: "system",
        subtype: "task_notification",
        task_id: "bash_1",
        run_id: "run_bash_1",
        tool_use_id: "toolu_bash_1",
        status: "stopped",
        summary: "",
        synthetic: true,
      },
    });
    // No task_started seen: no call to show it on.
    expect(b.parentTool).toBeUndefined();
    expect((b.data as { raw: Record<string, unknown> }).raw).toMatchObject({
      task_id: "bash_2",
      run_id: "run_bash_2",
      status: "stopped",
    });
    expect((b.data as { raw: Record<string, unknown> }).raw).not.toHaveProperty(
      "tool_use_id",
    );
    for (const d of ends()) expect(draftErrors(d), d.kind).toEqual([]);
    await h.close();
  });

  it("a query that ends with no live task reports no task end", async () => {
    const sdk = fakeSDK([
      async (ctx) => {
        const u = await ctx.next();
        ctx.emit(backgroundTasks(["bash_1"]));
        ctx.emit(backgroundTasks([]));
        ctx.emit(result(u));
      },
    ]);
    const h = harness(sdk.query);
    h.start();
    h.send("message.send", { messageId: "m", text: "hi", origin: "user" });
    await h.kind("turn.ended");
    await settle();
    expect(
      h.drafts.some(
        (d) =>
          d.kind === "provider.passthrough" &&
          (d.data as { name: string }).name === "system/task_notification",
      ),
    ).toBe(false);
    await h.close();
  });

  it("a task that reported its own end and ambient tasks get no end when the query goes", async () => {
    const sdk = fakeSDK([
      async (ctx) => {
        const u = await ctx.next();
        ctx.emit(taskStarted("bash_1"));
        ctx.emit(taskStarted("hk_1", { skip_transcript: true }));
        ctx.emit(
          backgroundTasks(["bash_1", "bash_2", "hk_1", "mon_1"], ["mon_1"]),
        );
        // bash_1 ends by itself; the list has not caught up yet.
        ctx.emit({
          ...base,
          type: "system",
          subtype: "task_notification",
          task_id: "bash_1",
          run_id: "run_bash_1",
          tool_use_id: "toolu_bash_1",
          status: "completed",
          summary: "done",
        });
        ctx.emit(result(u));
      },
    ]);
    const h = harness(sdk.query);
    h.start();
    h.send("message.send", { messageId: "m", text: "hi", origin: "user" });
    await h.kind("turn.ended");
    const synthetic = () =>
      h.drafts.filter(
        (d) =>
          d.kind === "provider.passthrough" &&
          (d.data as { raw: { synthetic?: boolean } }).raw.synthetic === true,
      );
    await waitFor(() => synthetic().length === 1, "one task end");
    await settle();
    expect(synthetic()).toHaveLength(1);
    expect(
      (synthetic()[0].data as { raw: Record<string, unknown> }).raw,
    ).toMatchObject({ task_id: "bash_2", status: "stopped" });
    await h.close();
  });

  it("a task end that cannot be written keeps neither the next one nor the turn's end", async () => {
    const sdk = fakeSDK([
      async (ctx) => {
        await ctx.next();
        ctx.emit(backgroundTasks(["bash_1", "bash_2"]));
        throw new Error("exited");
      },
    ]);
    const drafts: EventDraft[] = [];
    const tried: string[] = [];
    const logs: string[] = [];
    const s = new Session(
      {
        sessionId: SID,
        resume: false,
        cwd: CWD,
        mode: "ask",
        claudeExecutable: "/usr/local/bin/claude",
        settingsPath: "/etc/flow/claude-settings.json",
      },
      {
        query: sdk.query,
        emit: async (d) => {
          const raw = (
            d.data as { raw?: { synthetic?: boolean; task_id?: string } }
          ).raw;
          if (raw?.synthetic === true && raw.task_id !== undefined) {
            tried.push(raw.task_id);
            if (raw.task_id === "bash_1") throw new Error("stdout gone");
          }
          drafts.push(d);
          return true;
        },
        log: (m) => logs.push(m),
        env: {},
        stderr: () => {},
      },
    );
    s.handle({
      v: 1,
      id: "c1",
      session: SID,
      kind: "message.send",
      data: { messageId: "m1", text: "a", origin: "user" },
    } as TypedCommand);
    await waitFor(
      () => drafts.some((d) => d.kind === "turn.ended"),
      "the turn's end",
    );
    expect(tried).toEqual(["bash_1", "bash_2"]);
    expect(drafts.find((d) => d.kind === "turn.ended")?.data).toMatchObject({
      outcome: "error",
      errorCode: "provider_exited",
    });
    expect(logs.some((l) => l.includes("task bash_1 end not written"))).toBe(
      true,
    );
    await s.shutdown(false);
  });

  it("turn.interrupt before the first message does nothing", async () => {
    const sdk = fakeSDK([]);
    const h = harness(sdk.query);
    h.start();
    h.send("turn.interrupt", {});
    await settle();
    expect(sdk.calls).toHaveLength(0);
    expect(h.drafts).toEqual([]);
    await h.close();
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

  it("a stop while a message's files are read ends its turn as interrupted; the message is never sent and the query stays", async () => {
    const dir = mkdtempSync(join(tmpdir(), "flow-att-"));
    writeFileSync(
      join(dir, "img-1"),
      Buffer.from([0x89, 0x50, 0x4e, 0x47, 0x0d, 0x0a, 0x1a, 0x0a, 7]),
    );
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
    const h = harness(sdk.query);
    h.start({ attachmentsDir: dir });
    h.send("message.send", { messageId: "m0", text: "first", origin: "user" });
    await h.kind("turn.ended");
    let release = () => {};
    attachmentReads.held = 0;
    attachmentReads.gate = new Promise<void>((r) => (release = r));
    try {
      h.send("message.send", {
        messageId: "m1",
        text: "look",
        origin: "user",
        attachments: [
          { id: "img-1", name: "a.png", mediaType: "image/png", size: 9 },
        ],
      });
      await waitFor(() => attachmentReads.held === 1, "the read held");
      h.send("turn.interrupt", {});
      await waitFor(() => sdk.calls[0].interrupts === 1, "the interrupt");
    } finally {
      attachmentReads.gate = undefined;
      release();
    }
    expect((await h.kind("turn.ended")).data).toMatchObject({
      outcome: "interrupted",
    });
    h.send("message.send", { messageId: "m2", text: "again", origin: "user" });
    expect((await h.kind("turn.ended")).data).toMatchObject({
      outcome: "completed",
    });
    // Past the 500 ms grace: it closed nothing.
    await settle(600);
    expect(sdk.calls[0].closed).toBe(false);
    await h.close();
    expect(got.map(messageText)).toEqual(["first", "again"]);
    expect(sdk.calls).toHaveLength(1);
  });

  it("a result that comes while a message's files are read does not end its turn; the message goes out after", async () => {
    const dir = mkdtempSync(join(tmpdir(), "flow-att-"));
    writeFileSync(
      join(dir, "img-1"),
      Buffer.from([0x89, 0x50, 0x4e, 0x47, 0x0d, 0x0a, 0x1a, 0x0a, 7]),
    );
    const got: SDKUserMessage[] = [];
    let stray = () => {};
    const strayDue = new Promise<void>((r) => (stray = r));
    const sdk = fakeSDK([
      async (ctx) => {
        // An older CLI: no result is stamped, so an unstamped one would end
        // whatever turn runs.
        got.push((await ctx.next())!);
        ctx.emit(result(undefined));
        await strayDue;
        ctx.emit(result(undefined));
        const u = await ctx.next();
        if (u === undefined) return;
        got.push(u);
        ctx.emit(result(undefined));
        await ctx.next();
      },
    ]);
    const h = harness(sdk.query);
    h.start({ attachmentsDir: dir });
    h.send("message.send", { messageId: "m0", text: "first", origin: "user" });
    await h.kind("turn.ended");
    let release = () => {};
    attachmentReads.held = 0;
    attachmentReads.gate = new Promise<void>((r) => (release = r));
    try {
      h.send("message.send", {
        messageId: "m1",
        text: "look",
        origin: "user",
        attachments: [
          { id: "img-1", name: "a.png", mediaType: "image/png", size: 9 },
        ],
      });
      await waitFor(() => attachmentReads.held === 1, "the read held");
      stray();
      await h.until(
        (d) =>
          d.kind === "provider.passthrough" &&
          (d.data as { name: string }).name === "result",
        "the stray result passed through",
      );
    } finally {
      attachmentReads.gate = undefined;
      release();
    }
    expect((await h.kind("turn.ended")).data).toMatchObject({
      outcome: "completed",
    });
    await h.close();
    expect(got).toHaveLength(2);
    expect(messageText(got[1])).toMatchObject([
      { type: "image" },
      { type: "text", text: "look" },
    ]);
    expect(h.drafts.filter((d) => d.kind === "turn.ended")).toHaveLength(2);
    expect(
      h.drafts.some(
        (d) =>
          d.kind === "notice" &&
          (d.data as { code: string }).code === "sidecar_message_dropped",
      ),
    ).toBe(false);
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

  it("fails the turn of a message whose attachment cannot be read, with no image dropped silently", async () => {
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

  it("appends the host's layout note to Claude Code's prompt, not recorded once, and passes the worktrees outside cwd", async () => {
    const sdk = fakeSDK([
      async (ctx) => {
        const u = await ctx.next();
        ctx.emit(result(u));
        await ctx.next();
      },
    ]);
    const h = harness(sdk.query);
    const note = "The session's repositories:\n- /w/.sessions/s/api: acme/api";
    h.start({
      additionalDirectories: ["/w/.sessions/s/web"],
      appendSystemPrompt: note,
    });
    h.send("message.send", { messageId: "m", text: "hi", origin: "user" });
    await h.kind("turn.ended");
    await h.close();
    expect(sdk.calls[0].options).toMatchObject({
      systemPrompt: {
        type: "preset",
        preset: "claude_code",
        append: note,
        snapshot: false,
      },
      additionalDirectories: ["/w/.sessions/s/web"],
    });
  });

  it("appends the environment note, then the preferences, each only with content", () => {
    const base: StartSpec = {
      sessionId: SID,
      resume: false,
      cwd: CWD,
      mode: "ask",
      claudeExecutable: "/usr/local/bin/claude",
      settingsPath: "/etc/flow/claude-settings.json",
    };
    const env = "The session's repositories:\n- /w/s/api: acme/api";
    const owner = "# Preferences\n\nAnswer in German.";
    for (const [spec, want] of [
      [{}, ""],
      [{ appendSystemPrompt: "", ownerPrompt: "" }, ""],
      [{ appendSystemPrompt: env }, env],
      [{ ownerPrompt: owner }, owner],
      [{ appendSystemPrompt: env, ownerPrompt: owner }, env + "\n\n" + owner],
    ] as [Partial<StartSpec>, string][]) {
      expect(systemAppend({ ...base, ...spec })).toBe(want);
    }
  });

  it("passes the preferences after the note, not recorded once; without either, Claude Code's own prompt", async () => {
    const run = async (start: Partial<StartSpec>) => {
      const sdk = fakeSDK([
        async (ctx) => {
          const u = await ctx.next();
          ctx.emit(result(u));
          await ctx.next();
        },
      ]);
      const h = harness(sdk.query);
      h.start(start);
      h.send("message.send", { messageId: "m", text: "hi", origin: "user" });
      await h.kind("turn.ended");
      await h.close();
      return sdk.calls[0].options.systemPrompt;
    };
    const owner = "# Preferences\n\nAnswer in English.";
    expect(await run({ ownerPrompt: owner })).toEqual({
      type: "preset",
      preset: "claude_code",
      append: owner,
      snapshot: false,
    });
    expect(await run({ appendSystemPrompt: "", ownerPrompt: "" })).toEqual({
      type: "preset",
      preset: "claude_code",
    });
  });

  it("passes the session's settings layer inline in place of the shared file", async () => {
    const sdk = fakeSDK([
      async (ctx) => {
        const u = await ctx.next();
        ctx.emit(result(u));
        await ctx.next();
      },
    ]);
    const h = harness(sdk.query);
    const layer = {
      sandbox: { enabled: false },
      attribution: { commit: "", pr: "", sessionUrl: false },
    };
    h.start({ settings: layer });
    h.send("message.send", { messageId: "m", text: "hi", origin: "user" });
    await h.kind("turn.ended");
    await h.close();
    expect(sdk.calls[0].options.settings).toEqual(layer);
  });

  it("asks for a summarized thinking display only, leaving thinking itself to Claude Code", async () => {
    const sdk = fakeSDK([
      async (ctx) => {
        const u = await ctx.next();
        ctx.emit(result(u));
        await ctx.next();
      },
    ]);
    const h = harness(sdk.query);
    h.start();
    h.send("message.send", { messageId: "m", text: "hi", origin: "user" });
    await h.kind("turn.ended");
    await h.close();
    expect(sdk.calls[0].options.thinking).toBeUndefined();
    expect(sdk.calls[0].options.extraArgs).toEqual({
      "thinking-display": "summarized",
    });
  });

  it("refuses a start whose settings are not an object or leave Claude Code's sandbox on", () => {
    const data = {
      sessionId: SID,
      resume: false,
      cwd: CWD,
      mode: "ask",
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
      "x",
      [1],
      {},
      { attribution: { commit: "", pr: "", sessionUrl: false } },
      { sandbox: null },
      { sandbox: {} },
      { sandbox: { enabled: true } },
      { sandbox: { enabled: "false" } },
    ]) {
      expect(parseStartSpec({ ...data, settings: bad })).toBe("settings");
    }
  });

  it("refuses a start whose appendSystemPrompt is not a string", () => {
    const data = {
      sessionId: SID,
      resume: false,
      cwd: CWD,
      mode: "ask",
      claudeExecutable: "/usr/local/bin/claude",
      settingsPath: "/etc/flow/claude-settings.json",
    };
    expect(typeof parseStartSpec(data)).toBe("object");
    expect(parseStartSpec({ ...data, appendSystemPrompt: 1 })).toBe(
      "appendSystemPrompt",
    );
    expect(parseStartSpec({ ...data, ownerPrompt: 1 })).toBe("ownerPrompt");
    expect(typeof parseStartSpec({ ...data, effort: "xhigh" })).toBe("object");
    expect(parseStartSpec({ ...data, effort: "huge" })).toBe("effort");
    const used = { model: "m", inputTokens: 1, outputTokens: 2 };
    for (const ok of [[], [used], [{ ...used, costUsd: 0.1 }]]) {
      expect(typeof parseStartSpec({ ...data, priorModelUsage: ok })).toBe(
        "object",
      );
    }
    for (const bad of [null, used, [null], [{ ...used, costUsd: "1" }]]) {
      expect(parseStartSpec({ ...data, priorModelUsage: bad })).toBe(
        "priorModelUsage",
      );
    }
  });

  it("[docs only] host.shutdown while a permission waits: the request is denied, the turn interrupted, the process ends", async () => {
    const got: PermissionResult[] = [];
    const sdk = fakeSDK([
      async (ctx) => {
        const u = await ctx.next();
        const interrupted = ctx.interrupted();
        // No tool_use message: the request is shown after the hold anyway.
        got.push(
          await ctx.ask(
            "Write",
            { file_path: `${CWD}/x`, content: "" },
            { toolUseID: "toolu_9", requestId: "req_9" },
          ),
        );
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
    const h = harness(sdk.query);
    h.start();
    h.send("message.send", { messageId: "m", text: "hi", origin: "user" });
    expect((await h.kind("permission.requested")).data).toMatchObject({
      kind: "write",
      path: "x",
    });
    h.send("host.shutdown", { reason: "stop" });
    expect((await h.kind("turn.ended")).data).toMatchObject({
      outcome: "interrupted",
    });
    await h.done;
    expect(got).toEqual([
      {
        behavior: "deny",
        message: "Interrupted by the user.",
        interrupt: true,
      },
    ]);
    expect(sdk.calls[0].closed).toBe(true);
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
    await new Promise((r) => setTimeout(r, 50));
    // One request at a time: b and c wait.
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

  it("[docs only] a question withdrawn with nothing queued is closed as expired; the turn goes on", async () => {
    let got: PermissionResult | undefined;
    const sdk = fakeSDK([
      async (ctx) => {
        const u = await ctx.next();
        ctx.emit(
          assistant("msg_q", [
            {
              type: "tool_use",
              id: "toolu_q",
              name: "AskUserQuestion",
              input: {},
            },
          ]),
        );
        const ac = new AbortController();
        const canUseTool = ctx.options.canUseTool;
        if (canUseTool === undefined) throw new Error("no canUseTool");
        const asked = canUseTool(
          "AskUserQuestion",
          {
            questions: [
              {
                question: "Which?",
                header: "Q",
                multiSelect: false,
                options: [{ label: "A", description: "" }],
              },
            ],
          },
          { signal: ac.signal, toolUseID: "toolu_q", requestId: "req_q" },
        );
        await waitFor(
          () => h.drafts.some((d) => d.kind === "question.asked"),
          "the question shown",
        );
        ac.abort();
        got = (await asked) ?? undefined;
        ctx.emit(assistant("msg_q2", [{ type: "text", text: "moving on" }]));
        ctx.emit(result(u));
        await ctx.next();
      },
    ]);
    const h = harness(sdk.query);
    h.start();
    h.send("message.send", { messageId: "m", text: "go", origin: "user" });
    await h.kind("question.asked");
    expect(await h.kind("question.resolved")).toEqual({
      kind: "question.resolved",
      data: { requestId: "req_q", outcome: "expired" },
    });
    expect((await h.kind("assistant.text")).data).toMatchObject({
      text: "moving on",
    });
    h.send("question.reply", { requestId: "req_q", text: "late" });
    expect((await h.kind("notice")).data).toMatchObject({
      params: { requestId: "req_q", reason: "answered" },
    });
    await h.close();
    expect(got).toMatchObject({ behavior: "deny" });
    for (const d of h.drafts) expect(draftErrors(d), d.kind).toEqual([]);
  });

  it("[docs only] a declined question denies without interrupt, the sidecar emits no question.resolved, its row ends denied", async () => {
    let got: PermissionResult | undefined;
    const sdk = fakeSDK([
      async (ctx) => {
        const u = await ctx.next();
        ctx.emit(
          assistant("msg_q", [
            {
              type: "tool_use",
              id: "toolu_q",
              name: "AskUserQuestion",
              input: {},
            },
          ]),
        );
        got = await ctx.ask(
          "AskUserQuestion",
          {
            questions: [
              {
                question: "Which?",
                header: "Q",
                multiSelect: false,
                options: [{ label: "A", description: "" }],
              },
            ],
          },
          { toolUseID: "toolu_q", requestId: "req_q" },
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
                tool_use_id: "toolu_q",
                content: got.behavior === "deny" ? got.message : "",
                is_error: true,
              },
            ],
          },
        });
        ctx.emit(result(u));
        await ctx.next();
      },
    ]);
    const h = harness(sdk.query);
    h.start();
    h.send("message.send", { messageId: "m", text: "go", origin: "user" });
    await h.kind("question.asked");
    h.send("question.reply", { requestId: "req_q", declined: true });
    expect((await h.kind("tool.finished")).data).toMatchObject({
      toolId: "toolu_q",
      status: "denied",
    });
    expect((await h.kind("turn.ended")).data).toMatchObject({
      outcome: "completed",
    });
    await h.close();
    expect(got).toEqual({
      behavior: "deny",
      message:
        "The user declined to answer this question. Do not ask it again; continue with your own judgement, or stop and say what you need.",
    });
    expect(got).not.toHaveProperty("interrupt");
    expect(h.drafts.filter((d) => d.kind === "question.resolved")).toEqual([]);
    for (const d of h.drafts) expect(draftErrors(d), d.kind).toEqual([]);
  });

  it("review 1: a when-idle shutdown lets the turn finish, still takes replies, and refuses new messages", async () => {
    let answer: PermissionResult | undefined;
    const sdk = fakeSDK([
      async (ctx) => {
        const u = await ctx.next();
        ctx.emit(
          assistant("msg_w", [
            {
              type: "tool_use",
              id: "toolu_w",
              name: "Bash",
              input: { command: "make" },
            },
          ]),
        );
        answer = await ctx.ask(
          "Bash",
          { command: "make" },
          { toolUseID: "toolu_w", requestId: "req_w" },
        );
        ctx.emit(result(u));
        await ctx.next();
      },
    ]);
    const h = harness(sdk.query);
    h.start();
    h.send("message.send", { messageId: "m1", text: "go", origin: "user" });
    await h.kind("permission.requested");
    h.send("host.shutdown", { reason: "upgrade", whenIdle: true });
    h.send("message.send", { messageId: "m2", text: "more", origin: "user" });
    expect((await h.kind("notice")).data).toMatchObject({
      code: "sidecar_shutting_down",
    });
    h.send("permission.reply", { requestId: "req_w", decision: "allow_once" });
    expect((await h.kind("turn.ended")).data).toMatchObject({
      outcome: "completed",
    });
    await h.done;
    expect(answer).toMatchObject({ behavior: "allow" });
    expect(sdk.calls[0].closed).toBe(true);
  });

  it("review 1: an immediate stop cuts a pending when-idle shutdown short", async () => {
    let running = false;
    const sdk = fakeSDK([
      async (ctx) => {
        const u = await ctx.next();
        running = true;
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
    h.start();
    h.send("message.send", { messageId: "m1", text: "go", origin: "user" });
    await waitFor(() => running, "the turn running");
    h.send("host.shutdown", { reason: "upgrade", whenIdle: true });
    await h.taken();
    h.raw("");
    await h.close(); // stdin closes: the host is gone
    expect(h.drafts.find((d) => d.kind === "turn.ended")?.data).toMatchObject({
      outcome: "interrupted",
    });
    expect(sdk.calls[0].closed).toBe(true);
  });

  it("review 6 and 7: a cap from settings.set reaches requests and a restarted query; a refused mode is undone", async () => {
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
    const h = harness(sdk.query);
    h.start({ mode: "ask", modeCap: "accept_edits" });
    h.send("message.send", { messageId: "m1", text: "a", origin: "user" });
    await h.kind("turn.ended");
    // The first query was started with the cap accept_edits: bypass is refused.
    const cmd = h.send("settings.set", {
      mode: "full_access",
      modeCap: "full_access",
    });
    expect(await h.kind("notice")).toMatchObject({
      cmd,
      data: { code: "mode_change_failed" },
    });
    expect(await h.kind("session.settings")).toMatchObject({
      cmd,
      data: { mode: "ask" },
    });
    h.send("message.send", { messageId: "m2", text: "b", origin: "user" });
    expect((await h.kind("permission.requested")).data).toMatchObject({
      mode: "ask",
      modeCap: "full_access",
    });
    h.send("permission.reply", { requestId: "req_k", decision: "allow_once" });
    await h.kind("turn.ended");
    h.send("message.send", { messageId: "m3", text: "c", origin: "user" });
    await h.kind("turn.ended");
    await h.close();
    expect(sdk.calls[0].options.allowDangerouslySkipPermissions).toBe(false);
    expect(sdk.calls[1].options).toMatchObject({
      allowDangerouslySkipPermissions: true,
      permissionMode: "default",
    });
  });

  it("settings changes apply in order: a refused mode does not undo a later one", async () => {
    const sdk = fakeSDK([
      async (ctx) => {
        ctx.emit(result(await ctx.next()));
        await ctx.next();
        throw new Error("exited");
      },
      async (ctx) => {
        ctx.emit(result(await ctx.next()));
        await ctx.next();
      },
    ]);
    // The refusal of bypass arrives late, once the later change was read.
    let read = () => {};
    const laterRead = new Promise<void>((r) => (read = r));
    const query: QueryFn = (params) => {
      const q = sdk.query(params);
      const set = q.setPermissionMode.bind(q);
      return Object.assign(q, {
        setPermissionMode: async (
          mode: Parameters<Query["setPermissionMode"]>[0],
        ) => {
          if (mode === "bypassPermissions") await laterRead;
          return set(mode);
        },
      });
    };
    const h = harness(query);
    h.start({ mode: "ask", modeCap: "accept_edits" });
    h.send("message.send", { messageId: "m1", text: "a", origin: "user" });
    await h.kind("turn.ended");
    const a = h.send("settings.set", { mode: "full_access" });
    h.send("settings.set", { mode: "plan" });
    void h.taken().then(read);
    expect(
      await h.until((d) => d.kind === "notice" && d.cmd === a, "the refusal"),
    ).toMatchObject({
      cmd: a,
      data: { code: "mode_change_failed" },
    });
    await waitFor(() => sdk.calls[0].modes.length === 1, "the later mode set");
    h.send("message.send", { messageId: "m2", text: "b", origin: "user" });
    await h.kind("turn.ended");
    h.send("message.send", { messageId: "m3", text: "c", origin: "user" });
    await h.kind("turn.ended");
    await h.close();
    // plan stands, on record too: the refused change puts nothing back.
    expect(
      h.drafts.filter((d) => d.kind === "session.settings" && d.cmd === a),
    ).toEqual([]);
    expect(sdk.calls[0].modes).toEqual(["plan"]);
    expect(sdk.calls[1].options.permissionMode).toBe("plan");
  });

  it("settings: an SDK call that never returns holds up neither later values nor the next query's calls", async () => {
    const sdk = fakeSDK([
      async (ctx) => {
        ctx.emit(result(await ctx.next()));
        await ctx.next();
        throw new Error("exited");
      },
      async (ctx) => {
        ctx.emit(result(await ctx.next()));
        await ctx.next();
      },
    ]);
    // The first query's mode change is left pending, as a control request
    // to a Claude Code that went away.
    let first = true;
    const query: QueryFn = (params) => {
      const q = sdk.query(params);
      if (!first) return q;
      first = false;
      return Object.assign(q, {
        setPermissionMode: () => new Promise<never>(() => {}),
      });
    };
    const h = harness(query);
    h.start({ mode: "ask" });
    h.send("message.send", { messageId: "m1", text: "a", origin: "user" });
    await h.kind("turn.ended");
    h.send("settings.set", { mode: "plan" });
    h.send("settings.set", { model: "claude-sonnet-5", effort: "max" });
    h.send("message.send", { messageId: "m2", text: "b", origin: "user" });
    await h.kind("turn.ended");
    h.send("message.send", { messageId: "m3", text: "c", origin: "user" });
    await h.kind("turn.ended");
    h.send("settings.set", { effort: "low" });
    await waitFor(() => sdk.calls[1].efforts.length === 1, "the effort set");
    await h.close();
    expect(sdk.calls[0].models).toEqual([]);
    expect(sdk.calls[1].options).toMatchObject({
      permissionMode: "plan",
      model: "claude-sonnet-5",
      effort: "max",
    });
    expect(sdk.calls[1].efforts).toEqual(["low"]);
  });

  it("settings: a call refused after its query was replaced puts nothing back", async () => {
    const exits = async (ctx: Ctx) => {
      ctx.emit(result(await ctx.next()));
      await ctx.next();
      throw new Error("exited");
    };
    const sdk = fakeSDK([
      exits,
      exits,
      async (ctx) => {
        ctx.emit(result(await ctx.next()));
        await ctx.next();
      },
    ]);
    // The first query's mode change stays pending and is refused only once
    // the next query runs.
    let refuse: ((err: Error) => void) | undefined;
    let first = true;
    const query: QueryFn = (params) => {
      const q = sdk.query(params);
      if (!first) return q;
      first = false;
      return Object.assign(q, {
        setPermissionMode: () =>
          new Promise<never>((_, reject) => (refuse = reject)),
      });
    };
    const h = harness(query);
    h.start({ mode: "ask" });
    h.send("message.send", { messageId: "m1", text: "a", origin: "user" });
    await h.kind("turn.ended");
    const a = h.send("settings.set", { mode: "plan" });
    h.send("message.send", { messageId: "m2", text: "b", origin: "user" });
    await h.kind("turn.ended");
    h.send("message.send", { messageId: "m3", text: "c", origin: "user" });
    await h.kind("turn.ended");
    refuse?.(new Error("query closed"));
    expect(
      await h.until((d) => d.kind === "notice" && d.cmd === a, "refusal"),
    ).toMatchObject({ data: { code: "mode_change_failed" } });
    h.send("message.send", { messageId: "m4", text: "d", origin: "user" });
    await h.kind("turn.ended");
    h.send("message.send", { messageId: "m5", text: "e", origin: "user" });
    await h.kind("turn.ended");
    await h.close();
    expect(
      h.drafts.filter((d) => d.kind === "session.settings" && d.cmd === a),
    ).toEqual([]);
    expect(sdk.calls[1].options.permissionMode).toBe("plan");
    expect(sdk.calls[2].options.permissionMode).toBe("plan");
  });

  it("settings: a change whose step fails does not stop the next one", async () => {
    const sdk = fakeSDK([
      async (ctx) => {
        ctx.emit(result(await ctx.next()));
        await ctx.next();
      },
    ]);
    const query: QueryFn = (params) =>
      Object.assign(sdk.query(params), {
        setModel: async () => {
          throw new Error("model not available");
        },
      });
    const drafts: EventDraft[] = [];
    const logs: string[] = [];
    const s = new Session(
      {
        sessionId: SID,
        resume: false,
        cwd: CWD,
        mode: "ask",
        claudeExecutable: "/usr/local/bin/claude",
        settingsPath: "/etc/flow/claude-settings.json",
      },
      {
        query,
        // The failure notice cannot be written: the model's step rejects.
        emit: async (d) => {
          if (
            d.kind === "notice" &&
            (d.data as { code?: string }).code === "model_change_failed"
          ) {
            throw new Error("stdout gone");
          }
          drafts.push(d);
          return true;
        },
        log: (m) => logs.push(m),
        env: {},
        stderr: () => {},
      },
    );
    const cmd = (id: string, kind: string, data: unknown) =>
      ({ v: 1, id, session: SID, kind, data }) as TypedCommand;
    s.handle(
      cmd("c1", "message.send", { messageId: "m1", text: "a", origin: "user" }),
    );
    await waitFor(
      () => drafts.some((d) => d.kind === "turn.ended"),
      "the turn's end",
    );
    s.handle(cmd("c2", "settings.set", { model: "claude-nope" }));
    s.handle(cmd("c3", "settings.set", { effort: "max" }));
    await waitFor(() => sdk.calls[0].efforts.length >= 1, "the effort set");
    expect(sdk.calls[0].efforts).toEqual(["max"]);
    expect(logs.some((l) => l.includes("settings change failed"))).toBe(true);
    await s.shutdown(false);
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

  it("an effort starts the query, changes a running one, and default passes none", async () => {
    const sdk = fakeSDK([
      async (ctx) => {
        ctx.emit(result(await ctx.next()));
        await ctx.next();
        throw new Error("exited");
      },
      async (ctx) => {
        ctx.emit(result(await ctx.next()));
        await ctx.next();
      },
    ]);
    const h = harness(sdk.query);
    h.start({ effort: "high" });
    h.send("message.send", { messageId: "m1", text: "a", origin: "user" });
    await h.kind("turn.ended");
    h.send("settings.set", { effort: "max" });
    h.send("settings.set", { effort: "default" });
    await waitFor(() => sdk.calls[0].efforts.length === 2, "both efforts set");
    // Back to default: the query after a restart passes no effort.
    h.send("message.send", { messageId: "m2", text: "b", origin: "user" });
    await h.kind("turn.ended");
    h.send("message.send", { messageId: "m3", text: "c", origin: "user" });
    await h.kind("turn.ended");
    await h.close();
    expect(sdk.calls[0].options.effort).toBe("high");
    expect(sdk.calls[0].efforts).toEqual(["max", null]);
    expect(sdk.calls[1].options).not.toHaveProperty("effort");
  });

  it("a refused effort is put back on record, default included", async () => {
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
        applyFlagSettings: async () => {
          throw new Error("flag settings refused");
        },
      });
    const h = harness(query);
    h.start(); // no effort: Claude Code's own
    h.send("message.send", { messageId: "m1", text: "a", origin: "user" });
    await h.kind("turn.ended");
    const cmd = h.send("settings.set", { effort: "low" });
    expect(await h.kind("notice")).toMatchObject({
      cmd,
      data: { code: "effort_change_failed", params: { effort: "low" } },
    });
    expect(await h.kind("session.settings")).toMatchObject({
      cmd,
      data: { effort: "default" },
    });
    h.send("message.send", { messageId: "m2", text: "b", origin: "user" });
    await h.kind("turn.ended");
    h.send("message.send", { messageId: "m3", text: "c", origin: "user" });
    await h.kind("turn.ended");
    await h.close();
    expect(sdk.calls[0].options).not.toHaveProperty("effort");
    expect(sdk.calls[1].options).not.toHaveProperty("effort");
  });

  it("review 10: a request too large to show is denied, not left waiting", async () => {
    let answer: PermissionResult | undefined;
    const many = Array.from({ length: 200_000 }, (_, i) => `k${i}`);
    const sdk = fakeSDK([
      async (ctx) => {
        const u = await ctx.next();
        answer = await ctx.ask(
          "Workbench",
          { keys: many },
          { toolUseID: "toolu_big", requestId: "req_big" },
        );
        ctx.emit(result(u));
        await ctx.next();
      },
    ]);
    const h = harness(sdk.query);
    h.start();
    h.send("message.send", { messageId: "m", text: "go", origin: "user" });
    expect((await h.kind("notice")).data).toMatchObject({
      code: "request_too_large",
      params: { requestId: "req_big" },
    });
    await h.kind("turn.ended");
    await h.close();
    expect(answer).toMatchObject({ behavior: "deny" });
    expect(h.drafts.some((d) => d.kind === "permission.requested")).toBe(false);
  });

  it("a request_secret call without a valid name or a purpose of at most 1000 characters is denied at once, its row denied", async () => {
    const bad: Record<string, unknown>[] = [
      {},
      { name: "GitHub-token", purpose: "push" },
      { name: "gh/token", purpose: "push" },
      { name: "gh-token", purpose: "" },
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

  it("review 13: a message the mapping cannot handle is passed through and the turn goes on", async () => {
    const sdk = fakeSDK([
      async (ctx) => {
        const u = await ctx.next();
        ctx.emit({
          ...base,
          type: "assistant",
          parent_tool_use_id: null,
          message: null,
        });
        ctx.emit(assistant("msg_ok", [{ type: "text", text: "still here" }]));
        ctx.emit(result(u));
        await ctx.next();
      },
    ]);
    const h = harness(sdk.query);
    h.start();
    h.send("message.send", { messageId: "m", text: "go", origin: "user" });
    expect((await h.kind("notice")).data).toMatchObject({
      code: "sidecar_translate_failed",
      params: { name: "assistant" },
    });
    expect((await h.kind("provider.passthrough")).data).toMatchObject({
      name: "assistant",
    });
    expect((await h.kind("assistant.text")).data).toMatchObject({
      text: "still here",
    });
    expect((await h.kind("turn.ended")).data).toMatchObject({
      outcome: "completed",
    });
    await h.close();
  });

  it("a message the mapping cannot handle gets its row, whatever its name", async () => {
    const sdk = fakeSDK([
      async (ctx) => {
        const u = await ctx.next();
        // No rate_limit_info.
        ctx.emit({ ...base, type: "rate_limit_event" });
        ctx.emit(result(u));
        await ctx.next();
      },
    ]);
    const h = harness(sdk.query);
    h.start();
    h.send("message.send", { messageId: "m", text: "go", origin: "user" });
    expect((await h.kind("notice")).data).toMatchObject({
      code: "sidecar_translate_failed",
      params: { name: "rate_limit_event" },
    });
    expect((await h.kind("provider.passthrough")).data).toMatchObject({
      name: "rate_limit_event",
      display: "row",
    });
    await h.kind("turn.ended");
    await h.close();
  });

  it("review 14: Flow's DISABLE_AUTOUPDATER and channel switches win over both environments", async () => {
    const sdk = fakeSDK([
      async (ctx) => {
        const u = await ctx.next();
        ctx.emit(result(u));
        await ctx.next();
      },
    ]);
    const flipped = {
      DISABLE_AUTOUPDATER: "0",
      CLAUDE_CODE_DISABLE_AGENT_VIEW: "0",
      CLAUDE_CODE_EXPERIMENTAL_AGENT_TEAMS: "1",
      CLAUDE_CODE_DISABLE_OFFICIAL_MARKETPLACE_AUTOINSTALL: "0",
    };
    const h = harness(sdk.query, {
      env: { PATH: "/usr/bin", ANTHROPIC_API_KEY: SECRET, ...flipped },
    });
    h.start({ env: flipped });
    h.send("message.send", { messageId: "m", text: "go", origin: "user" });
    await h.kind("turn.ended");
    await h.close();
    expect(sdk.calls[0].options.env).toMatchObject({
      DISABLE_AUTOUPDATER: "1",
      CLAUDE_CODE_DISABLE_AGENT_VIEW: "1",
      CLAUDE_CODE_EXPERIMENTAL_AGENT_TEAMS: "0",
      CLAUDE_CODE_DISABLE_OFFICIAL_MARKETPLACE_AUTOINSTALL: "1",
    });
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
    h.send("turn.interrupt", {});
    expect((await h.kind("turn.ended")).data).toMatchObject({
      outcome: "interrupted",
    });
    expect(sdk.calls[0].closed).toBe(true);
    await h.close();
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
    h.raw(
      JSON.stringify({
        v: 2,
        id: "x",
        session: SID,
        kind: "turn.interrupt",
        data: {},
      }),
    );
    expect((await h.kind("notice")).data).toMatchObject({
      params: { reason: "version" },
    });
    const bad = h.send("message.send", { messageId: "m" });
    const n = await h.kind("notice");
    expect(n).toMatchObject({
      cmd: bad,
      data: { code: "sidecar_bad_command", params: { reason: "data.text" } },
    });
    h.raw("[1,2]");
    expect((await h.kind("notice")).data).toMatchObject({
      params: { reason: "not_object" },
    });
    await h.close();
    for (const d of h.drafts) expect(draftErrors(d)).toEqual([]);
  });

  it("records every raw SDK message and callback when asked to", async () => {
    const dir = mkdtempSync(join(tmpdir(), "flow-sidecar-rec-"));
    const file = join(dir, "session.jsonl");
    const sdk = fakeSDK([
      async (ctx) => {
        const u = await ctx.next();
        ctx.emit(
          assistant("msg_r", [
            {
              type: "tool_use",
              id: "toolu_r",
              name: "Bash",
              input: { command: "ls" },
            },
          ]),
        );
        await ctx.ask(
          "Bash",
          { command: "ls" },
          { toolUseID: "toolu_r", requestId: "req_r" },
        );
        ctx.emit(result(u));
        await ctx.next();
      },
    ]);
    const h = harness(sdk.query, { recordPath: file });
    h.start();
    h.send("message.send", { messageId: "m", text: "hi", origin: "user" });
    await h.kind("permission.requested");
    h.send("permission.reply", { requestId: "req_r", decision: "allow_once" });
    await h.kind("turn.ended");
    await h.close();
    const rec = readFileSync(file, "utf8")
      .trim()
      .split("\n")
      .map((l) => JSON.parse(l) as Record<string, unknown>);
    const kinds = rec.map((r) => Object.keys(r).filter((k) => k !== "ts")[0]);
    expect(kinds.sort()).toEqual(["callback", "message", "message", "reply"]);
    expect(rec.find((r) => r.callback !== undefined)).toMatchObject({
      callback: "canUseTool",
      toolName: "Bash",
      options: { requestId: "req_r", toolUseID: "toolu_r" },
    });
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
    permissionMode: "default",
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

// userTurn runs one stamped turn for the next message.
async function userTurn(ctx: Ctx, cost: number): Promise<void> {
  const u = await ctx.next();
  ctx.emit(init());
  ctx.emit(requesting(u));
  ctx.emit(result(u, { total_cost_usd: cost }));
}

// selfTurn is the start of a turn Claude Code began by itself.
function selfTurn(ctx: Ctx, text: string): void {
  ctx.emit(init());
  ctx.emit(requesting());
  ctx.emit(assistant("msg_self", [{ type: "text", text }]));
}

describe("turns Claude Code begins itself", () => {
  it("announces the turn, ends it with its own cost, and the next message runs as usual", async () => {
    let next: unknown;
    const sdk = fakeSDK([
      async (ctx) => {
        await userTurn(ctx, 0.1);
        selfTurn(ctx, "the build finished");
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
    const kinds = h.drafts
      .map((d) => d.kind)
      .filter((k) => k !== "provider.passthrough" && k !== "session.settings");
    expect(kinds).toEqual([
      "session.started",
      "turn.ended",
      "session.started",
      "turn.started",
      "assistant.text",
      "turn.ended",
      "turn.ended",
    ]);
    expect(h.drafts.some((d) => d.kind === "notice")).toBe(false);
    for (const d of h.drafts) expect(draftErrors(d), d.kind).toEqual([]);
  });

  it("an interrupt reaches Claude Code and ends the turn interrupted", async () => {
    const sdk = fakeSDK([
      async (ctx) => {
        await userTurn(ctx, 0.1);
        selfTurn(ctx, "working");
        await ctx.interrupted();
        ctx.emit(
          result(undefined, {
            subtype: "error_during_execution",
            is_error: true,
            errors: [],
          }),
        );
        await ctx.next();
      },
    ]);
    const h = harness(sdk.query);
    h.start();
    h.send("message.send", { messageId: "m1", text: "go", origin: "user" });
    await h.kind("turn.ended");
    await h.kind("turn.started");
    await h.kind("assistant.text");
    h.send("turn.interrupt", {});
    expect((await h.kind("turn.ended")).data).toMatchObject({
      outcome: "interrupted",
    });
    await h.close();
  });

  it("a message sent during the turn joins it, and its stamped result ends it once", async () => {
    let joined: unknown;
    const sdk = fakeSDK([
      async (ctx) => {
        await userTurn(ctx, 0.1);
        selfTurn(ctx, "working");
        const u = await ctx.next();
        joined = messageText(u);
        ctx.emit(requesting(u));
        ctx.emit(result(u, { total_cost_usd: 0.4 }));
        await ctx.next();
      },
    ]);
    const h = harness(sdk.query);
    h.start();
    h.send("message.send", { messageId: "m1", text: "go", origin: "user" });
    await h.kind("turn.ended");
    await h.kind("assistant.text");
    h.send("message.send", { messageId: "m2", text: "also", origin: "user" });
    const ended = (await h.kind("turn.ended")).data;
    expect(ended).toMatchObject({ outcome: "completed", costUsd: 0.3 });
    // The owner's message made it the owner's turn: its end is not marked.
    expect(ended).not.toHaveProperty("origin");
    await h.close();
    expect(joined).toBe("also");
    expect(h.drafts.filter((d) => d.kind === "turn.ended")).toHaveLength(2);
    expect(h.drafts.filter((d) => d.kind === "turn.started")).toHaveLength(1);
    expect(h.drafts.some((d) => d.kind === "notice")).toBe(false);
  });

  it("ends the turn as an exit when Claude Code dies in it", async () => {
    const sdk = fakeSDK([
      async (ctx) => {
        await userTurn(ctx, 0.1);
        selfTurn(ctx, "working");
      },
    ]);
    const h = harness(sdk.query);
    h.start();
    h.send("message.send", { messageId: "m1", text: "go", origin: "user" });
    await h.kind("turn.ended");
    await h.kind("turn.started");
    expect((await h.kind("turn.ended")).data).toMatchObject({
      outcome: "error",
      errorCode: "provider_exited",
      origin: "provider",
    });
    await h.close();
  });

  it("a turn a message joined ends unmarked when Claude Code dies in it", async () => {
    const sdk = fakeSDK([
      async (ctx) => {
        await userTurn(ctx, 0.1);
        selfTurn(ctx, "working");
        await ctx.next();
      },
    ]);
    const h = harness(sdk.query);
    h.start();
    h.send("message.send", { messageId: "m1", text: "go", origin: "user" });
    await h.kind("turn.ended");
    await h.kind("assistant.text");
    h.send("message.send", { messageId: "m2", text: "also", origin: "user" });
    const ended = (await h.kind("turn.ended")).data;
    expect(ended).toMatchObject({
      outcome: "error",
      errorCode: "provider_exited",
    });
    expect(ended).not.toHaveProperty("origin");
    await h.close();
  });

  it("a message that joins an interrupted turn does not inherit the interrupt", async () => {
    const sdk = fakeSDK([
      async (ctx) => {
        await userTurn(ctx, 0.1);
        selfTurn(ctx, "working");
        await ctx.interrupted();
        const u = await ctx.next();
        // The interrupted run's own result, unstamped, then the joined
        // message's, which takes longer than the interrupt's grace (500ms in
        // the harness).
        ctx.emit(
          result(undefined, {
            subtype: "error_during_execution",
            is_error: true,
            errors: [],
          }),
        );
        ctx.emit(requesting(u));
        await settle(700);
        if (ctx.closed) return;
        ctx.emit(result(u, { total_cost_usd: 0.4 }));
        await ctx.next();
      },
    ]);
    const h = harness(sdk.query);
    h.start();
    h.send("message.send", { messageId: "m1", text: "go", origin: "user" });
    await h.kind("turn.ended");
    await h.kind("assistant.text");
    h.send("turn.interrupt", {});
    await waitFor(() => sdk.calls[0].interrupts === 1, "the interrupt");
    h.send("message.send", { messageId: "m2", text: "also", origin: "user" });
    const ended = (await h.kind("turn.ended")).data;
    expect(ended).toMatchObject({ outcome: "completed" });
    expect(ended).not.toHaveProperty("origin");
    // The grace passed while the joined turn ran: the query stayed open.
    expect(sdk.calls[0].closed).toBe(false);
    expect(h.drafts.filter((d) => d.kind === "turn.ended")).toHaveLength(2);
    await h.close();
  });

  it.each([
    ["draining", true],
    ["stopping", false],
  ])("announces nothing while %s", async (_, whenIdle) => {
    let release: () => void = () => {};
    const gate = new Promise<void>((r) => (release = r));
    const sdk = fakeSDK([
      async (ctx) => {
        const u = await ctx.next();
        ctx.emit(requesting(u));
        ctx.emit(assistant("msg_u", [{ type: "text", text: "on it" }]));
        if (whenIdle) {
          await gate;
          ctx.emit(result(u));
        } else {
          await ctx.interrupted();
          ctx.emit(
            result(u, {
              subtype: "error_during_execution",
              is_error: true,
              errors: [],
            }),
          );
        }
        selfTurn(ctx, "late");
        ctx.emit(result(undefined, { total_cost_usd: 0.2 }));
        await ctx.next();
      },
    ]);
    const h = harness(sdk.query);
    h.start();
    h.send("message.send", { messageId: "m1", text: "go", origin: "user" });
    await h.kind("assistant.text");
    h.send("host.shutdown", { reason: "upgrade", whenIdle });
    // The shutdown taken before the turn ends. A stop interrupts at once
    // and may end the reader, so no command goes after it.
    if (whenIdle) await h.taken();
    else await waitFor(() => sdk.calls[0].interrupts === 1, "the interrupt");
    release();
    await h.done;
    expect(h.drafts.some((d) => d.kind === "turn.started")).toBe(false);
    expect(h.drafts.filter((d) => d.kind === "turn.ended")).toHaveLength(1);
  });

  it("a status without uuids inside a user's turn announces nothing", async () => {
    const sdk = fakeSDK([
      async (ctx) => {
        const u = await ctx.next();
        ctx.emit(requesting(u));
        ctx.emit(requesting());
        ctx.emit(result(u));
        await ctx.next();
      },
    ]);
    const h = harness(sdk.query);
    h.start();
    h.send("message.send", { messageId: "m1", text: "go", origin: "user" });
    expect((await h.kind("turn.ended")).data).toMatchObject({
      outcome: "completed",
    });
    await h.close();
    expect(h.drafts.some((d) => d.kind === "turn.started")).toBe(false);
  });
});

describe("protocol", () => {
  it("passes exactly the sidecar kinds of commands.jsonl", () => {
    for (const c of fixtureLines<{ id: string; kind: string }>(
      "commands.jsonl",
    )) {
      const l = parseLine(JSON.stringify(c));
      const sidecar = [
        "message.send",
        "message.remove",
        "turn.interrupt",
        "permission.reply",
        "question.reply",
        "plan.reply",
        "settings.set",
        "host.shutdown",
      ];
      expect(l.type, c.kind).toBe(
        sidecar.includes(c.kind) ? "command" : "skipped",
      );
    }
  });

  it("derives a stable uuid for a message id that is not one", () => {
    const a = messageUUID("msg-2", "cmd-1");
    expect(a).toMatch(
      /^[0-9a-f]{8}-[0-9a-f]{4}-5[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$/,
    );
    expect(messageUUID("msg-2", "cmd-1")).toBe(a);
    expect(messageUUID("msg-2", "cmd-2")).not.toBe(a);
  });

  it("keeps line order and waits for a full pipe to drain", async () => {
    const got: string[] = [];
    let slow = true;
    const out = new Writable({
      highWaterMark: 64,
      write(chunk: Buffer, _enc, cb) {
        got.push(chunk.toString());
        if (slow) setTimeout(cb, 1);
        else cb();
      },
    });
    const w = new DraftWriter(out);
    const writes = Array.from({ length: 200 }, (_, i) =>
      w.write({ kind: "notice", data: { code: `n${i}`, level: "info" } }),
    );
    slow = false;
    await Promise.all(writes);
    await w.flush();
    const lines = got.join("").split("\n").filter(Boolean);
    expect(lines).toHaveLength(200);
    expect(
      lines.map((l) => (JSON.parse(l) as { data: { code: string } }).data.code),
    ).toEqual(Array.from({ length: 200 }, (_, i) => `n${i}`));
  });
});

// Rec is one line of a recording in contract/fixtures/mapping/claude-schedules
// (the {"recorded"} header has no t).
interface Rec {
  t?: number;
  msg?: Record<string, unknown>;
  hook?: string;
  input?: Record<string, unknown>;
  action?: string;
  text?: string;
  taskId?: string;
}

function recording(name: string): Rec[] {
  return fixtureLines<Rec>(`mapping/claude-schedules/${name}`).filter(
    (r) => r.t !== undefined,
  );
}

// RECORDED_AT is the session's clock in the replays: before every schedule
// the recordings made, so no next run passes during a test.
const RECORDED_AT = Date.UTC(2026, 11, 4, 23, 20);

const at = (ms: number) => new Date(ms).toISOString();

// replay plays a recording as Claude Code. The recordings carry no request
// status and no uuid stamps, so it adds what a stamping CLI sends: a
// requesting status after every init, naming the owner's message on its
// turn, and that message's uuid on the turn's result. A send waits for the
// sidecar's message; a Stop hook goes to the options' Stop hook once the
// sidecar has handled every message before it, as do the other actions,
// which act plays from the host's side.
async function replay(
  ctx: Ctx,
  recs: Rec[],
  act: (r: Rec) => Promise<void> | void,
): Promise<void> {
  const stop = ctx.options.hooks?.Stop?.[0].hooks[0];
  if (stop === undefined) throw new Error("no Stop hook");
  const signal = new AbortController().signal;
  let sent: SDKUserMessage | undefined;
  let owner: SDKUserMessage | undefined;
  for (const r of recs) {
    if (r.msg !== undefined) {
      const m = r.msg;
      if (m.type === "system" && m.subtype === "init") {
        owner = sent;
        sent = undefined;
        ctx.emit({ ...init(), ...m });
        ctx.emit(requesting(owner));
        continue;
      }
      if (m.type === "result") {
        ctx.emit({
          ...m,
          ...(owner !== undefined && {
            user_message_uuid: owner.uuid,
            user_message_uuids: [owner.uuid],
          }),
        });
        owner = undefined;
        continue;
      }
      ctx.emit(m);
      continue;
    }
    if (r.hook === "Stop") {
      await ctx.drained();
      await stop(r.input as unknown as HookInput, undefined, { signal });
      continue;
    }
    switch (r.action) {
      case "send":
        await ctx.drained();
        await act(r);
        sent = await ctx.next();
        continue;
      case "stopTask":
      case "interrupt":
        await ctx.drained();
        await act(r);
        continue;
    }
  }
}

// played runs a recording against the sidecar to the end of its query;
// act gets its stopTask and interrupt actions.
async function played(
  name: string,
  act: (
    r: Rec,
    h: ReturnType<typeof harness>,
    ctx: Ctx,
  ) => Promise<void> | void = () => {},
) {
  const recs = recording(name);
  const first = recs.find((r) => r.action === "send");
  let n = 0;
  const send = (r: Rec) =>
    h.send("message.send", {
      messageId: `m${++n}`,
      text: r.text,
      origin: "user",
    });
  let done: Promise<void> | undefined;
  const sdk = fakeSDK([
    (ctx) => {
      done = replay(ctx, recs, (r) => {
        if (r.action !== "send") return act(r, h, ctx);
        // The first message went out already: it starts the query.
        if (r !== first) send(r);
      });
      return done;
    },
  ]);
  const h = harness(sdk.query, { now: () => RECORDED_AT });
  h.start();
  if (first !== undefined) send(first);
  await waitFor(() => done !== undefined, "the replay");
  await done;
  await h.close();
  for (const d of h.drafts) expect(draftErrors(d), d.kind).toEqual([]);
  return { h, sdk };
}

function snapshots(h: ReturnType<typeof harness>): unknown[] {
  return h.drafts
    .filter((d) => d.kind === "schedule.updated")
    .map((d) => (d.data as { items: unknown[] }).items);
}

function started(h: ReturnType<typeof harness>): unknown[] {
  return h.drafts.filter((d) => d.kind === "turn.started").map((d) => d.data);
}

describe("schedules from recorded Claude Code runs", () => {
  it("asks for per-task stops and registers the Stop hook", async () => {
    const { sdk } = await played("wakeup.jsonl");
    const o = sdk.calls[0].options;
    expect(o.perTaskStopAffordance).toBe(true);
    expect(o.hooks?.Stop).toHaveLength(1);
    expect(o.hooks?.Stop?.[0].hooks).toHaveLength(1);
    // The PreToolUse hook stays as it was.
    expect(o.hooks?.PreToolUse?.[0].matcher).toBe("Agent|Task");
  });

  it("wakeup.jsonl: one wake-up, then none once it fired; its turn says why it began", async () => {
    const { h } = await played("wakeup.jsonl");
    expect(snapshots(h)).toEqual([
      [
        {
          id: "434204fa",
          schedule: "26 23 * * *",
          prompt: "say woke",
          recurring: false,
          nextAt: at(1796426760000),
        },
      ],
      [],
    ]);
    expect(started(h)).toEqual([
      {
        origin: "provider",
        trigger: "wakeup",
        scheduledFor: "2026-12-04T23:26:00.000Z",
      },
    ]);
    const ends = h.drafts.filter((d) => d.kind === "turn.ended");
    expect(ends).toHaveLength(2);
    expect(ends[1].data).toMatchObject({
      outcome: "completed",
      origin: "provider",
    });
    // command_lifecycle stays a pass-through, both of its states.
    expect(
      h.drafts.filter(
        (d) =>
          d.kind === "provider.passthrough" &&
          (d.data as { name: string }).name === "command_lifecycle",
      ),
    ).toHaveLength(2);
  });

  it("wakeup-close.jsonl: the wake-up dies with the process", async () => {
    const { h } = await played("wakeup-close.jsonl");
    expect(snapshots(h)).toEqual([
      [
        {
          id: "7fe67f2d",
          schedule: "39 23 * * *",
          prompt: "say woke",
          recurring: false,
          nextAt: at(1796427540000),
        },
      ],
      [],
    ]);
    expect(started(h)).toEqual([]);
  });

  it("loop.jsonl: /loop is a recurring cron, each run a cron turn, gone once deleted", async () => {
    const { h } = await played("loop.jsonl");
    expect(snapshots(h)).toEqual([
      [
        {
          id: "c6ff786f",
          schedule: "*/1 * * * *",
          humanSchedule: "Every minute",
          prompt: "say tick",
          recurring: true,
          nextAt: at(1796426843320.07),
        },
      ],
      // CronDelete's result, before the turn's Stop hook.
      [],
    ]);
    // The fires carry no scheduled_for.
    expect(started(h)).toEqual(
      Array.from({ length: 5 }, () => ({
        origin: "provider",
        trigger: "cron",
      })),
    );
  });

  it("cron.jsonl: created, fired or deleted, each change at once", async () => {
    const { h } = await played("cron.jsonl");
    expect(snapshots(h)).toEqual([
      [
        {
          id: "31cb0833",
          schedule: "35 23 4 12 *",
          humanSchedule: "35 23 4 12 *",
          prompt: "say oneshot",
          recurring: false,
          nextAt: at(1796427300000),
        },
      ],
      // The one-shot fired: the Stop hook of its turn lists nothing.
      [],
      [
        {
          id: "50fda368",
          schedule: "*/1 * * * *",
          humanSchedule: "Every minute",
          prompt: "say every",
          recurring: true,
          nextAt: at(1796427369491.1064),
        },
      ],
      [],
      // durable is not kept: the session made it session-only.
      [
        {
          id: "5d72cff1",
          schedule: "0 3 * * *",
          humanSchedule: "Every day at 3:00 AM",
          prompt: "say durable",
          recurring: true,
          nextAt: at(1796441400000),
        },
      ],
      [],
    ]);
    expect(started(h)).toEqual([
      { origin: "provider", trigger: "cron" },
      { origin: "provider", trigger: "cron" },
    ]);
  });

  it("workflow.jsonl: a turn a task's end began has no trigger", async () => {
    const { h } = await played("workflow.jsonl");
    expect(started(h)).toEqual([{ origin: "provider" }]);
    expect(snapshots(h)).toEqual([]);
  });

  it("workflow-stoptask.jsonl: a stop with taskId stops that task alone", async () => {
    const { h, sdk } = await played(
      "workflow-stoptask.jsonl",
      async (r, h, ctx) => {
        if (r.action !== "stopTask" || r.taskId === undefined) return;
        h.send("turn.interrupt", { taskId: r.taskId });
        await waitFor(() => ctx.stopped.length === 1, "stopTask");
      },
    );
    expect(sdk.calls[0].stopped).toEqual(["w1148nuji"]);
    expect(sdk.calls[0].interrupts).toBe(0);
    const stops = h.drafts.filter(
      (d) =>
        d.kind === "provider.passthrough" &&
        (d.data as { name: string }).name === "system/task_notification",
    );
    expect(
      (stops[0].data as { raw: Record<string, unknown> }).raw,
    ).toMatchObject({ task_id: "w1148nuji", status: "stopped" });
    expect(h.drafts.some((d) => d.kind === "notice")).toBe(false);
  });

  it("workflow-interrupt-affordance.jsonl: a turn's stop with no turn open stops nothing", async () => {
    const { sdk } = await played(
      "workflow-interrupt-affordance.jsonl",
      (r, h) => {
        if (r.action === "interrupt") h.send("turn.interrupt", {});
      },
    );
    expect(sdk.calls[0].interrupts).toBe(0);
    expect(sdk.calls[0].stopped).toEqual([]);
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
  const both = (
    us: (SDKUserMessage | undefined)[],
    over: Record<string, unknown> = {},
  ) =>
    result(us[us.length - 1], {
      user_message_uuids: us.map((u) => u?.uuid),
      ...over,
    });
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
  const frame = (state: string) => (d: EventDraft) =>
    d.kind === "provider.passthrough" &&
    (d.data as { raw: { state?: string } }).raw.state === state;

  async function running(
    script: (ctx: Ctx) => Promise<void>,
    attachmentsDir?: string,
  ) {
    const sdk = fakeSDK([script]);
    const h = harness(sdk.query);
    h.start(attachmentsDir === undefined ? {} : { attachmentsDir });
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

  it("two messages in one turn", async () => {
    const { h } = await running(async (ctx) => {
      const u1 = await begun(ctx);
      const u2 = await queued(ctx);
      const u3 = await queued(ctx);
      ctx.lifecycle(u2, "started");
      ctx.lifecycle(u3, "started");
      ctx.emit(both([u1, u2, u3]));
      await ctx.next();
    });
    steer(h, "m2");
    steer(h, "m3");
    await h.kind("turn.ended");
    await h.close();
    expect(story(h)).toEqual([
      ["message.user", "m2"],
      ["message.user", "m3"],
      ["turn.ended", "completed"],
    ]);
  });

  it("too late: Claude Code's own turn for it starts and ends as one", async () => {
    const { h } = await running(async (ctx) => {
      const u1 = await begun(ctx);
      const u2 = await queued(ctx);
      ctx.emit(result(u1, { total_cost_usd: 0.1 }));
      ctx.lifecycle(u2, "started");
      ctx.emit(init());
      ctx.emit(requesting(u2));
      ctx.emit(assistant("msg_2", [{ type: "text", text: "also" }]));
      ctx.emit(result(u2, { total_cost_usd: 0.3 }));
      await ctx.next();
    });
    steer(h, "m2");
    await h.kind("turn.ended");
    expect((await h.kind("turn.started")).data).toEqual({ messageId: "m2" });
    const end = (await h.kind("turn.ended")).data;
    expect(end).toMatchObject({ outcome: "completed", costUsd: 0.2 });
    expect(end).not.toHaveProperty("origin");
    await h.close();
    expect(story(h)).toEqual([
      ["turn.ended", "completed"],
      ["turn.started", "m2"],
      ["turn.ended", "completed"],
    ]);
  });

  it("too late with its started frame missed: the result opens and ends the turn", async () => {
    const { h } = await running(async (ctx) => {
      const u1 = await begun(ctx);
      const u2 = await queued(ctx);
      ctx.emit(result(u1));
      ctx.emit(result(u2));
      await ctx.next();
    });
    steer(h, "m2");
    await h.kind("turn.started");
    await h.kind("turn.ended");
    await h.close();
    expect(story(h)).toEqual([
      ["turn.ended", "completed"],
      ["turn.started", "m2"],
      ["turn.ended", "completed"],
    ]);
  });

  it("a message sent before Claude Code's turn for a late one keeps its own end", async () => {
    const { h } = await running(async (ctx) => {
      const u1 = await begun(ctx);
      const u2 = await queued(ctx);
      ctx.emit(result(u1));
      const u3 = await ctx.next();
      ctx.lifecycle(u2, "started");
      ctx.emit(result(u2));
      ctx.lifecycle(u3, "started");
      ctx.emit(result(u3));
      await ctx.next();
    });
    steer(h, "m2");
    await h.kind("turn.ended");
    h.send("message.send", { messageId: "m3", text: "x", origin: "user" });
    await h.kind("turn.ended");
    await h.close();
    expect(story(h)).toEqual([
      ["turn.ended", "completed"],
      ["message.user", "m2"],
      ["turn.ended", "completed"],
    ]);
  });

  it.each([
    ["cancelled ahead of the interrupt", 0],
    ["being read then, cancelled after it", 1],
  ])("a stop gives an unread message back: %s", async (_, refusals) => {
    let uuid = "";
    const { h, sdk } = await running(async (ctx) => {
      ctx.ownQueue.add("a wake-up");
      ctx.onCancel = async (id) =>
        ctx.cancels.length > refusals && ctx.unread.delete(id);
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
    await h.until(frame("queued"), "the message queued");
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
    expect(sdk.calls[0].cancels).toEqual(
      Array.from({ length: refusals + 1 }, () => uuid),
    );
    // What Claude Code queued itself is not the stop's to drop.
    expect([...sdk.calls[0].ownQueue]).toEqual(["a wake-up"]);
  });

  it("a message taken back by a stop runs when it is sent again", async () => {
    const id = "0193a8f2-0000-7000-8000-0000000000b2";
    const uuids: unknown[] = [];
    const { h } = await running(async (ctx) => {
      const u1 = await begun(ctx);
      uuids.push((await queued(ctx))?.uuid);
      await ctx.interrupted();
      ctx.emit(interruptedResult(u1));
      const again = await begun(ctx);
      uuids.push(again?.uuid);
      ctx.emit(result(again));
      await ctx.next();
    });
    steer(h, id);
    steer(h, id); // a repeated command pushes nothing
    await h.until(frame("queued"), "the message queued");
    h.send("turn.interrupt", {});
    await h.kind("turn.ended");
    h.send("message.send", { messageId: id, text: "x", origin: "user" });
    await h.kind("turn.ended");
    await h.close();
    expect(story(h)).toEqual([
      ["message.queued", id],
      ["turn.ended", "interrupted"],
      ["turn.ended", "completed"],
    ]);
    expect(uuids[1]).toBe(id);
    expect(uuids[0]).not.toBe(id);
  });

  it.each(["its own cancel", "silence"])(
    "a stop ends a turn whose message never began at once: %s",
    async (how) => {
      const got = gate();
      const { h, sdk } = await running(async (ctx) => {
        const u1 = await begun(ctx);
        ctx.lifecycle(u1, "started");
        ctx.emit(result(u1));
        const u2 = await ctx.next();
        if (how === "its own cancel")
          ctx.onCancel = async () => {
            ctx.lifecycle(u2, "cancelled");
            return true;
          };
        got.open();
        const u3 = await begun(ctx);
        ctx.emit(result(u3));
        await ctx.next();
      });
      await h.kind("turn.ended");
      h.send("message.send", { messageId: "m2", text: "x", origin: "user" });
      await got.passed;
      h.send("turn.interrupt", {});
      await h.kind("turn.ended");
      h.send("message.send", { messageId: "m3", text: "x", origin: "user" });
      await h.kind("turn.ended");
      // The query runs on: no grace had to close it.
      expect(sdk.calls).toHaveLength(1);
      expect(sdk.calls[0].closed).toBe(false);
      await h.close();
      expect(story(h)).toEqual([
        ["turn.ended", "completed"],
        ["turn.ended", "interrupted"],
        ["turn.ended", "completed"],
      ]);
    },
  );

  it("a cancelled frame of the running message leaves the end to its result", async () => {
    const { h } = await running(async (ctx) => {
      const u1 = await begun(ctx);
      ctx.lifecycle(u1, "started");
      await ctx.interrupted();
      ctx.lifecycle(u1, "cancelled");
      ctx.emit(interruptedResult(u1));
      await ctx.next();
    });
    h.send("turn.interrupt", {});
    expect((await h.kind("turn.ended")).data).toHaveProperty("usage");
    await h.close();
    expect(story(h)).toEqual([["turn.ended", "interrupted"]]);
  });

  it("completed with no turn open: its turn starts and ends", async () => {
    const { h } = await running(async (ctx) => {
      const u1 = await begun(ctx);
      const u2 = await queued(ctx);
      ctx.emit(result(u1));
      ctx.lifecycle(u2, "completed");
      await ctx.next();
    });
    steer(h, "m2");
    await h.kind("turn.started");
    await h.kind("turn.ended");
    await h.close();
    expect(story(h)).toEqual([
      ["turn.ended", "completed"],
      ["turn.started", "m2"],
      ["turn.ended", "completed"],
    ]);
  });

  it.each<[string, () => Promise<boolean>]>([
    ["answers no", async () => false],
    ["fails", () => Promise.reject(new Error("gone"))],
    ["never answers", () => new Promise(() => {})],
  ])(
    "goes back when no word about it comes and the cancel %s",
    async (_, onCancel) => {
      const timers: (() => void)[] = [];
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
          mode: "ask",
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
          setTimer: (fn) => {
            timers.push(fn);
            return () => void timers.splice(timers.indexOf(fn), 1);
          },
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
      send("m2", { whenBusy: "steer" });
      await waitFor(has("turn.ended"), "the turn's end");
      await waitFor(() => sdk.calls[0].cancels.length > 0, "the cancel");
      expect(has("message.queued")()).toBe(false);
      for (const fn of [...timers]) fn();
      await waitFor(has("message.queued"), "the message back");
      await s.shutdown(false);
      expect(drafts.filter((d) => d.kind === "message.queued")).toHaveLength(1);
    },
  );

  it("a message that starts while the session ends: its turn starts and is stopped", async () => {
    const { h, sdk } = await running(async (ctx) => {
      const u1 = await begun(ctx);
      const u2 = await queued(ctx);
      // Claude Code began it before the cancel came.
      ctx.onCancel = async () => {
        ctx.lifecycle(u2, "started");
        return false;
      };
      ctx.emit(result(u1));
      await ctx.interrupted();
      expect(ctx.closed).toBe(false);
      ctx.emit(interruptedResult(u2));
      await ctx.next();
    });
    steer(h, "m2");
    await h.kind("turn.ended");
    h.send("host.shutdown", { reason: "stop", whenIdle: true });
    await h.done;
    expect(sdk.calls[0].interrupts).toBe(1);
    expect(story(h)).toEqual([
      ["turn.ended", "completed"],
      ["turn.started", "m2"],
      ["turn.ended", "interrupted"],
    ]);
  });

  it("a session that ends hands a steered message back", async () => {
    const end = gate();
    const { h } = await running(async (ctx) => {
      const u1 = await begun(ctx);
      await end.passed;
      ctx.emit(result(u1));
      await ctx.next();
    });
    h.send("host.shutdown", { reason: "stop", whenIdle: true });
    steer(h, "m2");
    expect((await h.kind("message.queued")).data).toEqual({ messageId: "m2" });
    end.open();
    await h.done;
  });

  it("a stopped turn takes no steered message", async () => {
    const end = gate();
    const { h } = await running(async (ctx) => {
      const u1 = await begun(ctx);
      await end.passed;
      ctx.emit(interruptedResult(u1));
      await ctx.next();
    });
    h.send("turn.interrupt", {});
    steer(h, "m2");
    await h.kind("message.queued");
    end.open();
    await h.kind("turn.ended");
    await h.close();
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

  it("remove of a message read before its frame came: the frame tells", async () => {
    const started = gate();
    const { h, sdk } = await running(async (ctx) => {
      const u1 = await begun(ctx);
      const u2 = await queued(ctx);
      await ctx.drained();
      ctx.unread.clear();
      ctx.emit(assistant("msg_r", [{ type: "text", text: "read" }]));
      await started.passed;
      ctx.lifecycle(u2, "started");
      ctx.emit(both([u1, u2]));
      await ctx.next();
    });
    steer(h, "m2");
    await h.kind("assistant.text");
    h.send("message.remove", { messageId: "m2" });
    await waitFor(() => sdk.calls[0].cancels.length === 1, "the cancel");
    started.open();
    await h.kind("turn.ended");
    await h.close();
    expect(story(h)).toEqual([
      ["message.user", "m2"],
      ["turn.ended", "completed"],
    ]);
  });

  it("without an open turn it goes back, and Claude Code never gets it", async () => {
    let next: unknown;
    const { h } = await running(async (ctx) => {
      ctx.emit(result(await begun(ctx)));
      const u = await ctx.next();
      next = messageText(u);
      ctx.emit(result(u));
      await ctx.next();
    });
    await h.kind("turn.ended");
    steer(h, "m2");
    expect((await h.kind("message.queued")).data).toEqual({ messageId: "m2" });
    h.send("message.send", { messageId: "m3", text: "x", origin: "user" });
    await h.kind("turn.ended");
    await h.close();
    expect(next).toBe("x");
    expect(story(h)).toEqual([
      ["turn.ended", "completed"],
      ["message.queued", "m2"],
      ["turn.ended", "completed"],
    ]);
    expect(h.drafts.some((d) => d.kind === "notice")).toBe(false);
  });

  it("in a turn Claude Code began itself it goes back, and the turn stays Claude Code's", async () => {
    const end = gate();
    let next: unknown;
    const { h } = await running(async (ctx) => {
      ctx.emit(result(await begun(ctx)));
      selfTurn(ctx, "the build finished");
      await end.passed;
      ctx.emit(result(undefined));
      const u = await ctx.next();
      next = messageText(u);
      ctx.emit(result(u));
      await ctx.next();
    });
    await h.kind("turn.ended");
    await h.kind("turn.started");
    steer(h, "m2");
    expect((await h.kind("message.queued")).data).toEqual({ messageId: "m2" });
    end.open();
    expect((await h.kind("turn.ended")).data).toMatchObject({
      outcome: "completed",
      origin: "provider",
    });
    h.send("message.send", { messageId: "m3", text: "x", origin: "user" });
    await h.kind("turn.ended");
    await h.close();
    expect(next).toBe("x");
  });

  it("a plain message, or one with attachments, in a turn is refused", async () => {
    const end = gate();
    const { h } = await running(async (ctx) => {
      const u1 = await begun(ctx);
      await end.passed;
      ctx.emit(result(u1));
      await ctx.next();
    });
    const cmds = [
      h.send("message.send", { messageId: "m2", text: "x", origin: "user" }),
      h.send("message.send", {
        messageId: "m3",
        text: "x",
        origin: "user",
        whenBusy: "steer",
        attachments: [
          { id: "img-1", name: "a.png", mediaType: "image/png", size: 9 },
        ],
      }),
    ];
    for (const cmd of cmds) {
      const n = await h.kind("notice");
      expect(n.cmd).toBe(cmd);
      expect(n.data).toMatchObject({ code: "sidecar_busy" });
    }
    end.open();
    await h.kind("turn.ended");
    await h.close();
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

  it("gives a held message back when the sidecar ends, in a turn and after it", async () => {
    for (const ended of [false, true]) {
      const { h } = await running(async (ctx) => {
        const u1 = await begun(ctx);
        await queued(ctx);
        if (ended) ctx.emit(result(u1));
        else {
          await ctx.interrupted();
          ctx.emit(interruptedResult(u1));
        }
        await ctx.next();
      });
      steer(h, "m2");
      await h.until(frame("queued"), "the message queued");
      if (ended) await h.kind("turn.ended");
      await h.close();
      expect(story(h)).toContainEqual(["message.queued", "m2"]);
      expect(story(h)).toHaveLength(2);
    }
  });

  it("steered behind a message whose files are read, it goes out after it", async () => {
    const dir = mkdtempSync(join(tmpdir(), "flow-att-"));
    writeFileSync(
      join(dir, "img-1"),
      Buffer.from([0x89, 0x50, 0x4e, 0x47, 0x0d, 0x0a, 0x1a, 0x0a, 7]),
    );
    const got: unknown[] = [];
    const { h } = await running(async (ctx) => {
      ctx.emit(result(await begun(ctx)));
      const u2 = await ctx.next();
      const u3 = await ctx.next();
      got.push(u2?.message.content, u3?.message.content);
      ctx.lifecycle(u3, "started");
      ctx.emit(both([u2, u3]));
      await ctx.next();
    }, dir);
    await h.kind("turn.ended");
    let release = () => {};
    attachmentReads.gate = new Promise<void>((r) => (release = r));
    try {
      h.send("message.send", {
        messageId: "m2",
        text: "look",
        origin: "user",
        attachments: [
          { id: "img-1", name: "a.png", mediaType: "image/png", size: 9 },
        ],
      });
      steer(h, "m3");
      await h.taken();
    } finally {
      attachmentReads.gate = undefined;
      release();
    }
    await h.kind("turn.ended");
    await h.close();
    expect(got[0]).toMatchObject([{ type: "image" }, { text: "look" }]);
    expect(got[1]).toBe("text of m3");
    expect(story(h).slice(1)).toEqual([
      ["message.user", "m3"],
      ["turn.ended", "completed"],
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

describe("schedule triggers and held progress", () => {
  it("a trigger whose turn never opened labels no later turn", async () => {
    const sdk = fakeSDK([
      async (ctx) => {
        const u = await ctx.next();
        ctx.emit(init());
        ctx.emit(requesting(u));
        // A cron fired while the owner's turn ran; no turn of its own follows.
        ctx.emit({
          ...base,
          type: "command_lifecycle",
          command_uuid: "0193a8f2-0000-7000-8000-0000000000aa",
          state: "started",
          wakeup_source: "schedule_wakeup",
        });
        ctx.emit(result(u));
        selfTurn(ctx, "a task ended");
        ctx.emit(result(undefined));
        await ctx.next();
      },
    ]);
    const h = harness(sdk.query);
    h.start();
    h.send("message.send", { messageId: "m1", text: "go", origin: "user" });
    await h.kind("turn.ended");
    expect((await h.kind("turn.started")).data).toEqual({ origin: "provider" });
    await h.kind("turn.ended");
    await h.close();
  });

  it("lets a held task_progress out on a timer once its interval is over", async () => {
    let now = 0;
    const timers: { fn: () => void; ms: number; cancelled: boolean }[] = [];
    const progress = (tokens: number) => ({
      ...base,
      type: "system",
      subtype: "task_progress",
      task_id: "t1",
      tool_use_id: "toolu_T",
      description: "x",
      usage: { total_tokens: tokens, tool_uses: 0, duration_ms: 0 },
    });
    let release: (() => void) | undefined;
    const sdk = fakeSDK([
      async (ctx) => {
        const u = await ctx.next();
        ctx.emit(init());
        ctx.emit(requesting(u));
        ctx.emit(progress(1));
        await new Promise<void>((r) => (release = r));
        ctx.emit(result(u));
        await ctx.next();
      },
    ]);
    const drafts: EventDraft[] = [];
    const s = new Session(
      {
        sessionId: SID,
        resume: false,
        cwd: CWD,
        mode: "ask",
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
        now: () => now,
        setTimer: (fn, ms) => {
          const t = { fn, ms, cancelled: false };
          timers.push(t);
          return () => (t.cancelled = true);
        },
      },
    );
    const sent = () =>
      drafts
        .filter(
          (d) => (d.data as { name?: string }).name === "system/task_progress",
        )
        .map(
          (d) =>
            (d.data as { raw: { usage: { total_tokens: number } } }).raw.usage
              .total_tokens,
        );
    s.handle({
      v: 1,
      id: "c1",
      session: SID,
      kind: "message.send",
      data: { messageId: "m1", text: "go", origin: "user" },
    } as TypedCommand);
    await waitFor(() => sent().length >= 1, "the first progress");
    expect(sent()).toEqual([1]);
    expect(timers).toEqual([]);
    // The next one within 2 s is held: a timer for the rest of the interval.
    now = 500;
    sdk.calls[0].emit(progress(2));
    await waitFor(() => timers.length >= 1, "the timer");
    expect(timers).toHaveLength(1);
    expect(timers[0].ms).toBe(1500);
    expect(sent()).toEqual([1]);
    now = 2000;
    timers[0].fn();
    await waitFor(() => sent().length >= 2, "the held progress");
    expect(sent()).toEqual([1, 2]);
    expect(timers).toHaveLength(1);
    release?.();
    await waitFor(
      () => drafts.some((d) => d.kind === "turn.ended"),
      "the turn's end",
    );
    await s.shutdown(false);
  });
});

describe("context window limit", () => {
  // answered is a main-thread answer whose request read tokens.
  function answered(id: string, tokens: number) {
    const m = assistant(id, [{ type: "text", text: "Hi." }]);
    return { ...m, message: { ...m.message, usage: { input_tokens: tokens } } };
  }

  // turnWith runs one turn: init, then (once the limit was asked for and
  // answered, when wait says so) an answer of tokens and the result.
  async function turnWith(ctx: Ctx, id: string, tokens: number, wait = true) {
    const u = await ctx.next();
    const ask = ctx.contextUsage;
    let answer: Promise<unknown> | undefined;
    if (wait) {
      ctx.contextUsage = () => {
        const p = ask();
        answer = p.catch(() => undefined);
        return p;
      };
    }
    ctx.emit(init());
    if (wait) {
      await waitFor(() => answer !== undefined, "getContextUsage");
      // answer reacts to the answer first, the sidecar's await right after:
      // once this resumes, the sidecar has taken the limit.
      await answer;
      ctx.contextUsage = ask;
    }
    ctx.emit(answered(id, tokens));
    ctx.emit(result(u));
  }

  async function oneTurn(script: (ctx: Ctx) => Promise<void>) {
    const sdk = fakeSDK([
      async (ctx) => {
        await script(ctx);
        await ctx.next();
      },
    ]);
    const h = harness(sdk.query);
    h.start();
    h.send("message.send", { messageId: "m", text: "hi", origin: "user" });
    const updated = await h.kind("context.updated");
    const ended = await h.kind("turn.ended");
    return { sdk, h, updated, ended };
  }

  it("an answer after init carries the auto-compact threshold", async () => {
    const { h, updated, ended } = await oneTurn((ctx) =>
      turnWith(ctx, "msg_1", 1234),
    );
    expect(updated.data).toEqual({ tokens: 1234, limit: 367000 });
    expect((ended.data as { context?: unknown }).context).toEqual({
      tokens: 1234,
      limit: 367000,
    });
    await h.close();
  });

  it("without auto-compact the limit is the model's window", async () => {
    const { h, updated } = await oneTurn((ctx) => {
      ctx.contextUsage = async () =>
        contextUsage({ isAutoCompactEnabled: false });
      return turnWith(ctx, "msg_1", 1234);
    });
    expect(updated.data).toEqual({ tokens: 1234, limit: 400000 });
    await h.close();
  });

  it("an ask that never answers holds no event back", async () => {
    const { sdk, h, updated, ended } = await oneTurn((ctx) => {
      ctx.contextUsage = () => new Promise(() => {});
      return turnWith(ctx, "msg_1", 1234, false);
    });
    expect(updated.data).toEqual({ tokens: 1234 });
    expect((ended.data as { context?: unknown }).context).toEqual({
      tokens: 1234,
    });
    expect(sdk.calls[0].contextQueries).toBe(1);
    await h.close();
  });

  it("a failed ask is logged, with no notice and no limit", async () => {
    const { h, updated, ended } = await oneTurn((ctx) => {
      ctx.contextUsage = () => Promise.reject(new Error("no usage"));
      return turnWith(ctx, "msg_1", 1234);
    });
    expect(updated.data).toEqual({ tokens: 1234 });
    expect((ended.data as { context?: unknown }).context).toEqual({
      tokens: 1234,
    });
    expect(h.stderr()).toContain("context usage failed: no usage");
    expect(h.drafts.some((d) => d.kind === "notice")).toBe(false);
    await h.close();
  });

  it("a model change asks again", async () => {
    const sdk = fakeSDK([
      async (ctx) => {
        await turnWith(ctx, "msg_1", 1000);
        const u = await ctx.next();
        ctx.emit(answered("msg_2", 2000));
        ctx.emit(result(u));
        await ctx.next();
      },
    ]);
    const h = harness(sdk.query);
    h.start();
    h.send("message.send", { messageId: "m1", text: "hi", origin: "user" });
    expect((await h.kind("context.updated")).data).toEqual({
      tokens: 1000,
      limit: 367000,
    });
    await h.kind("turn.ended");
    const ctx = sdk.calls[0];
    ctx.contextUsage = async () =>
      contextUsage({ maxTokens: 1000000, autoCompactThreshold: 967000 });
    h.send("settings.set", { model: "claude-sonnet-5" });
    // While idle, the new limit goes out at once with the last size.
    expect((await h.kind("context.updated")).data).toEqual({
      tokens: 1000,
      limit: 967000,
    });
    expect(ctx.contextQueries).toBe(2);
    expect(ctx.models).toEqual(["claude-sonnet-5"]);
    // The same limit again: nothing goes out.
    h.send("settings.set", { model: "claude-sonnet-5-1" });
    await waitFor(() => ctx.contextQueries === 3, "a third ask");
    await settle(50);
    expect(ctx.models).toEqual(["claude-sonnet-5", "claude-sonnet-5-1"]);
    h.send("message.send", { messageId: "m2", text: "go", origin: "user" });
    expect((await h.kind("context.updated")).data).toEqual({
      tokens: 2000,
      limit: 967000,
    });
    await h.kind("turn.ended");
    await h.close();
    expect(h.drafts.filter((d) => d.kind === "context.updated")).toHaveLength(
      3,
    );
  });

  it("a limit that comes after the answer goes out with the same size", async () => {
    let release: (() => void) | undefined;
    const sdk = fakeSDK([
      async (ctx) => {
        ctx.contextUsage = () =>
          new Promise((r) => (release = () => r(contextUsage())));
        const u = await ctx.next();
        ctx.emit(init());
        ctx.emit(answered("msg_1", 1234));
        await ctx.drained();
        await waitFor(() => release !== undefined, "the ask");
        release?.();
        await waitFor(
          () =>
            h.drafts.filter((d) => d.kind === "context.updated").length === 2,
          "the late limit",
        );
        ctx.emit(result(u));
        await ctx.next();
      },
    ]);
    const h = harness(sdk.query);
    h.start();
    h.send("message.send", { messageId: "m", text: "hi", origin: "user" });
    expect((await h.kind("context.updated")).data).toEqual({ tokens: 1234 });
    expect((await h.kind("context.updated")).data).toEqual({
      tokens: 1234,
      limit: 367000,
    });
    const ended = await h.kind("turn.ended");
    expect((ended.data as { context?: unknown }).context).toEqual({
      tokens: 1234,
      limit: 367000,
    });
    await h.close();
    expect(h.drafts.filter((d) => d.kind === "context.updated")).toHaveLength(
      2,
    );
  });

  it("an answer that is no object is a failed ask, not a rejection", async () => {
    const { h, updated } = await oneTurn((ctx) => {
      ctx.contextUsage = () =>
        Promise.resolve(
          undefined as unknown as SDKControlGetContextUsageResponse,
        );
      return turnWith(ctx, "msg_1", 1234);
    });
    expect(updated.data).toEqual({ tokens: 1234 });
    expect(h.stderr()).toContain("context usage failed");
    await h.close();
  });

  it("of two overlapping asks the later one's limit stays", async () => {
    const pending: ((limit: number) => void)[] = [];
    const sdk = fakeSDK([
      async (ctx) => {
        ctx.contextUsage = () =>
          new Promise((r) =>
            pending.push((t) => r(contextUsage({ autoCompactThreshold: t }))),
          );
        await turnWith(ctx, "msg_1", 1000, false);
        const u = await ctx.next();
        ctx.emit(answered("msg_2", 2000));
        ctx.emit(result(u));
        await ctx.next();
      },
    ]);
    const h = harness(sdk.query);
    h.start();
    h.send("message.send", { messageId: "m1", text: "hi", origin: "user" });
    await h.kind("turn.ended");
    h.send("settings.set", { model: "claude-sonnet-5" });
    await waitFor(() => pending.length === 2, "two asks");
    // The later ask answers first; the earlier one's answer is stale.
    pending[1](500000);
    expect((await h.kind("context.updated")).data).toEqual({
      tokens: 1000,
      limit: 500000,
    });
    pending[0](367000);
    await settle(50);
    h.send("message.send", { messageId: "m2", text: "go", origin: "user" });
    expect((await h.kind("context.updated")).data).toEqual({
      tokens: 2000,
      limit: 500000,
    });
    await h.kind("turn.ended");
    await h.close();
    expect(
      h.drafts.some(
        (d) => (d.data as { limit?: unknown } | undefined)?.limit === 367000,
      ),
    ).toBe(false);
  });

  it("a failed ask after a model change drops the old model's limit", async () => {
    const sdk = fakeSDK([
      async (ctx) => {
        await turnWith(ctx, "msg_1", 1000);
        const u = await ctx.next();
        ctx.emit(answered("msg_2", 2000));
        ctx.emit(result(u));
        await ctx.next();
      },
    ]);
    const h = harness(sdk.query);
    h.start();
    h.send("message.send", { messageId: "m1", text: "hi", origin: "user" });
    expect((await h.kind("context.updated")).data).toEqual({
      tokens: 1000,
      limit: 367000,
    });
    await h.kind("turn.ended");
    const ctx = sdk.calls[0];
    ctx.contextUsage = () => Promise.reject(new Error("no usage"));
    h.send("settings.set", { model: "claude-sonnet-5" });
    expect((await h.kind("context.updated")).data).toEqual({ tokens: 1000 });
    h.send("message.send", { messageId: "m2", text: "go", origin: "user" });
    expect((await h.kind("context.updated")).data).toEqual({ tokens: 2000 });
    const ended = await h.kind("turn.ended");
    expect((ended.data as { context?: unknown }).context).toEqual({
      tokens: 2000,
    });
    await h.close();
    expect(h.stderr()).toContain("context usage failed: no usage");
  });

  // compacted is a compaction down to post tokens.
  function compacted(post: number) {
    return {
      ...base,
      type: "system",
      subtype: "compact_boundary",
      compact_metadata: {
        trigger: "auto",
        pre_tokens: 360000,
        post_tokens: post,
      },
    };
  }

  // limited reports whether a context update with limit went out.
  function limited(h: ReturnType<typeof harness>, limit: number): boolean {
    return h.drafts.some(
      (d) =>
        d.kind === "context.updated" &&
        (d.data as { limit?: number }).limit === limit,
    );
  }

  // overlapping runs a turn whose init asks (A) and whose compaction asks
  // again (B); answer settles the two asks once both are out, h at hand to
  // wait for their effect.
  async function overlapping(
    answer: (
      a: (limit: number) => void,
      b: { resolve: (limit: number) => void; reject: () => void },
      h: ReturnType<typeof harness>,
    ) => Promise<void>,
  ) {
    const asks: {
      resolve: (limit: number) => void;
      reject: () => void;
    }[] = [];
    const sdk = fakeSDK([
      async (ctx) => {
        ctx.contextUsage = () =>
          new Promise((res, rej) =>
            asks.push({
              resolve: (t) => res(contextUsage({ autoCompactThreshold: t })),
              reject: () => rej(new Error("no usage")),
            }),
          );
        const u = await ctx.next();
        ctx.emit(init());
        ctx.emit(answered("msg_1", 1000));
        ctx.emit(compacted(500));
        await ctx.drained();
        await waitFor(() => asks.length === 2, "two asks");
        await answer(asks[0].resolve, asks[1], h);
        ctx.emit(result(u));
        await ctx.next();
      },
    ]);
    const h = harness(sdk.query);
    h.start();
    h.send("message.send", { messageId: "m", text: "hi", origin: "user" });
    const ended = await h.kind("turn.ended");
    await h.close();
    return {
      h,
      ended,
      updates: h.drafts
        .filter((d) => d.kind === "context.updated")
        .map((d) => d.data),
    };
  }

  it("a failed ask leaves an earlier ask's answer standing", async () => {
    const { h, ended, updates } = await overlapping(async (a, b, h) => {
      b.reject();
      await waitFor(
        () => h.stderr().includes("context usage failed: no usage"),
        "the failed ask",
      );
      a(367000);
      await waitFor(() => limited(h, 367000), "the limit out");
    });
    expect(updates).toEqual([
      { tokens: 1000 },
      { tokens: 500 },
      { tokens: 500, limit: 367000 },
    ]);
    expect((ended.data as { context?: unknown }).context).toEqual({
      tokens: 500,
      limit: 367000,
    });
    expect(h.stderr()).toContain("context usage failed: no usage");
  });

  it("of two asks answering in reverse order the later one's limit stays", async () => {
    const { ended, updates } = await overlapping(async (a, b, h) => {
      b.resolve(300000);
      await waitFor(() => limited(h, 300000), "the later limit out");
      a(367000);
      await settle(20);
    });
    expect(updates).toEqual([
      { tokens: 1000 },
      { tokens: 500 },
      { tokens: 500, limit: 300000 },
    ]);
    expect((ended.data as { context?: unknown }).context).toEqual({
      tokens: 500,
      limit: 300000,
    });
  });

  it("a query whose asks keep failing logs it once", async () => {
    const sdk = fakeSDK([
      async (ctx) => {
        ctx.contextUsage = () => Promise.reject(new Error("no usage"));
        await turnWith(ctx, "msg_1", 1000);
        await turnWith(ctx, "msg_2", 2000);
        await ctx.next();
      },
    ]);
    const h = harness(sdk.query);
    h.start();
    h.send("message.send", { messageId: "m1", text: "hi", origin: "user" });
    await h.kind("turn.ended");
    h.send("message.send", { messageId: "m2", text: "go", origin: "user" });
    await h.kind("turn.ended");
    expect(sdk.calls[0].contextQueries).toBe(2);
    await h.close();
    expect(h.stderr().split("context usage failed").length - 1).toBe(1);
  });
});

describe("lead calls", () => {
  const CREATE = "mcp__flow__create_session";
  const WAIT = "mcp__flow__wait_for_sessions";
  const STATUS = "mcp__flow__get_status";
  const END = "mcp__flow__end_session";

  // call plays one tool call through to its end. The owner denies a request;
  // asked tells whether there was one.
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
      (d) => d.kind === "permission.requested" || d.kind === "turn.ended",
      "a request or the turn's end",
    );
    const asked = first.kind === "permission.requested";
    if (asked) {
      expect(first.data).toMatchObject({ requestId: "req_1", tool: name });
      h.send("permission.reply", { requestId: "req_1", decision: "deny" });
      await h.kind("turn.ended");
    }
    await h.close();
    const kinds = h.drafts
      .map((d) => d.kind as string)
      .filter((k) => /^(tool|permission)\./.test(k));
    const finished = h.drafts.find((d) => d.kind === "tool.finished");
    return { asked, answer, kinds, finished };
  }

  const allowed: [string, Record<string, unknown>][] = [
    [CREATE, { prompt: "p", role: "plan-reviewer" }],
    [CREATE, { prompt: "p", role: "reviewer" }],
    [WAIT, { sessions: ["s1"] }],
    [STATUS, { session: "s1" }],
    [END, { session: "s1" }],
  ];

  for (const mode of ["plan", "ask"]) {
    it.each(allowed)(
      `are allowed unasked with a role in ${mode} mode: %s %j`,
      async (name, input) => {
        const c = await call({ ...ROLE, mode }, name, input);
        expect(c.answer).toEqual({ behavior: "allow", updatedInput: input });
        expect(c.kinds).toEqual(["tool.started", "tool.finished"]);
        expect(c.finished?.data).toMatchObject({
          toolId: "toolu_1",
          status: "ok",
        });
      },
    );
  }

  const asking: [
    string,
    Record<string, unknown>,
    string,
    Record<string, unknown>,
    string?,
  ][] = [
    ["no role argument", ROLE, CREATE, { prompt: "p" }],
    ["another role", ROLE, CREATE, { prompt: "p", role: "x" }],
    ["a non-string role", ROLE, CREATE, { prompt: "p", role: 1 }],
    ["a list as role", ROLE, CREATE, { prompt: "p", role: ["reviewer"] }],
    ["another tool", ROLE, "mcp__flow__send_message", { role: "reviewer" }],
    ...allowed
      .filter(([name]) => name !== END)
      .map(([name, input]): (typeof asking)[number] => [
        `a subagent's ${name}`,
        ROLE,
        name,
        input,
        "agent_1",
      ]),
    ...allowed.map(([name, input]): (typeof asking)[number] => [
      `${name} without a session role`,
      {},
      name,
      input,
    ]),
  ];

  for (const [what, over] of [
    ["with a role", ROLE],
    ["without one", {}],
  ] as const) {
    it.each(["plan", "ask", "auto"])(
      `a subagent ends no session, ${what}, in %s mode`,
      async (mode) => {
        const c = await call(
          { ...over, mode },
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
      },
    );
  }

  it.each(asking)(
    "ask the owner: %s",
    async (_, over, name, input, agentID) => {
      const c = await call({ ...over, mode: "plan" }, name, input, agentID);
      expect(c.asked).toBe(true);
      expect(c.answer).toMatchObject({ behavior: "deny" });
    },
  );
});

describe("plan gate", () => {
  const BOTH = ["planner", "plan-reviewer"];
  const REVIEWER = ["plan-reviewer"];
  const deny = (missing: string[]): PermissionResult => ({
    behavior: "deny",
    message: PLAN_UNREVIEWED(missing),
  });
  // ONE is GATED with the plan-reviewer as its only gate.
  const ONE = {
    ...GATED,
    agents: {
      ...GATED.agents,
      planner: { ...GATED.agents.planner, planGate: false },
    },
  };

  const present = async (): Promise<AgentInfo[]> =>
    Object.entries(GATED.agents).map(([name, a]) => ({
      name,
      description: String(a.description),
    }));

  // gated starts a plan-mode session and a turn; the test plays Claude Code.
  // agents answers the check of the defined subagents.
  async function gated(
    over: Record<string, unknown> = GATED,
    agents: Ctx["supportedAgents"] = present,
  ) {
    const taken: SDKUserMessage[] = [];
    const script = async (c: Ctx) => {
      c.supportedAgents = agents;
      for (let u = await c.next(); u !== undefined; u = await c.next())
        taken.push(u);
    };
    const sdk = fakeSDK([script, script]);
    const h = harness(sdk.query);
    h.start({ mode: "plan", ...over });
    let n = 0;
    const g = {
      h,
      ctx: () => sdk.calls[sdk.calls.length - 1],
      async message() {
        const had = taken.length;
        h.send("message.send", {
          messageId: `m${had}`,
          text: "hi",
          origin: "user",
        });
        await waitFor(() => taken.length > had, "the message");
        g.ctx().emit(init());
        if (over.agents === undefined) return;
        // The answer is taken in the microtasks after the call.
        await waitFor(() => g.ctx().agentQueries > 0, "the subagent check");
      },
      async endTurn() {
        g.ctx().emit(result(taken[taken.length - 1]));
        await h.kind("turn.ended");
      },
      call(
        id: string,
        name: string,
        input: Record<string, unknown>,
        parent: string | null = null,
      ) {
        g.ctx().emit({
          ...assistant(`msg_${id}`, [{ type: "tool_use", id, name, input }]),
          parent_tool_use_id: parent,
        });
      },
      // finish gives the call's result and returns its tool.finished status.
      async finish(
        id: string,
        isError = false,
        parent: string | null = null,
        structured: unknown = { status: "completed" },
      ) {
        g.ctx().emit({
          tool_use_result: structured,
          ...base,
          type: "user",
          parent_tool_use_id: parent,
          message: {
            role: "user",
            content: [
              {
                type: "tool_result",
                tool_use_id: id,
                content: "x",
                is_error: isError,
              },
            ],
          },
        });
        const d = await h.until(
          (x) =>
            x.kind === "tool.finished" &&
            (x.data as { toolId: string }).toolId === id,
          `the end of ${id}`,
        );
        return (d.data as { status: string }).status;
      },
      review(
        id: string,
        parent: string | null = null,
        subagent_type = "plan-reviewer",
      ) {
        g.call(id, "Agent", { prompt: "p", subagent_type }, parent);
      },
      // ran completes a call of each subagent; reviewed of both gates.
      async ran(...types: string[]) {
        for (const type of types) {
          const id = `toolu_review${n++}`;
          g.review(id, null, type);
          expect(await g.finish(id)).toBe("ok");
        }
      },
      reviewed: () => g.ran(...BOTH),
      row(id: string) {
        return h.until(
          (d) =>
            d.kind === "tool.started" &&
            (d.data as { toolId: string }).toolId === id,
          `the row of ${id}`,
        );
      },
      // propose asks for a plan; without row its tool call never shows up.
      propose(agentID?: string, row = true) {
        const id = `toolu_plan${n++}`;
        const requestId = `req_${id}`;
        if (row) g.call(id, "ExitPlanMode", {});
        const answer = g.ctx().ask(
          "ExitPlanMode",
          { plan: "# Plan" },
          {
            toolUseID: id,
            requestId,
            ...(agentID !== undefined && { agentID }),
          },
        );
        return { id, requestId, answer };
      },
      proposals: () => h.drafts.filter((d) => d.kind === "plan.proposed"),
      // denied: the plan is refused for the missing subagents, no request of
      // it ever shown; a subagent's (agentID) for being one.
      async denied(missing = BOTH, agentID?: string) {
        const before = g.proposals().length;
        const p = g.propose(agentID);
        expect(await p.answer).toEqual(
          agentID === undefined
            ? deny(missing)
            : { behavior: "deny", message: PLAN_FROM_SUBAGENT },
        );
        expect(await g.finish(p.id, true)).toBe("denied");
        const cmd = h.send("plan.reply", {
          requestId: p.requestId,
          decision: "approved",
        });
        const d = await h.until((x) => x.cmd === cmd, "the reply's notice");
        expect(d.data).toMatchObject({
          code: "sidecar_reply_not_pending",
          params: { reason: "unknown" },
        });
        expect(g.proposals()).toHaveLength(before);
      },
      // passes: the plan reaches the owner, who answers with reply.
      async passes(reply: Record<string, unknown>, agentID?: string) {
        const p = g.propose(agentID);
        const d = await h.kind("plan.proposed");
        expect(d.data).toEqual({
          requestId: p.requestId,
          toolId: p.id,
          plan: "# Plan",
        });
        h.send("plan.reply", { requestId: p.requestId, ...reply });
        const r = await p.answer;
        expect(r?.behavior).toBe(
          reply.decision === "approved" ? "allow" : "deny",
        );
        await g.finish(p.id, reply.decision !== "approved");
      },
      async close() {
        await h.close();
        for (const d of h.drafts) expect(draftErrors(d), d.kind).toEqual([]);
      },
    };
    await g.message();
    return g;
  }
  const rejected = { decision: "rejected", feedback: "Smaller." };

  it("refuses a plan until a reviewer call finished", async () => {
    const g = await gated();
    await g.denied();
    await g.reviewed();
    await g.passes(rejected);
    await g.close();
  });

  it("needs every gate subagent and names the missing ones", async () => {
    expect(PLAN_UNREVIEWED(BOTH)).toBe(
      "ExitPlanMode is refused until these subagents ran in this turn: `planner`, `plan-reviewer`. Call them, then call ExitPlanMode again.",
    );
    const g = await gated();
    await g.denied(["planner", "plan-reviewer"]);
    await g.ran("planner");
    await g.denied(["plan-reviewer"]);
    await g.ran("plan-reviewer");
    // The planner works the objections in.
    await g.ran("planner");
    await g.passes(rejected);
    await g.endTurn();
    await g.message();
    await g.ran("plan-reviewer");
    await g.denied(["planner"]);
    await g.ran("planner");
    await g.passes(rejected);
    await g.close();
  });

  it("does not need a lost gate subagent, the other still", async () => {
    const g = await gated(GATED, async () =>
      (await present()).filter((a) => a.name !== "planner"),
    );
    await g.denied(["plan-reviewer"]);
    await g.ran("plan-reviewer");
    await g.passes(rejected);
    await g.close();
  });

  it("works with one gate subagent", async () => {
    const g = await gated(ONE);
    await g.denied(["plan-reviewer"]);
    await g.ran("plan-reviewer");
    await g.passes(rejected);
    await g.close();
  });

  it("a plan whose row never comes is decided", async () => {
    const g = await gated();
    await g.ran("planner");
    expect(await g.propose(undefined, false).answer).toEqual(deny(REVIEWER));
    // The missing row's wait does not end the wait for a running review: a
    // request made after the plan is past that wait, the plan still held.
    g.review("toolu_r");
    await g.row("toolu_r");
    const p = g.propose(undefined, false);
    let answered = false;
    void p.answer.then(() => (answered = true));
    void g
      .ctx()
      .ask(
        "Bash",
        { command: "ls" },
        { toolUseID: "toolu_b", requestId: "req_b" },
      );
    await g.h.kind("permission.requested");
    expect(answered).toBe(false);
    expect(g.proposals()).toEqual([]);
    g.h.send("permission.reply", { requestId: "req_b", decision: "deny" });
    expect(await g.finish("toolu_r")).toBe("ok");
    expect((await g.h.kind("plan.proposed")).data).toMatchObject({
      requestId: p.requestId,
    });
    await g.close();
  });

  it("a plan waits for a review called before it in the same response", async () => {
    const g = await gated();
    await g.ran("planner");
    const review = (id: string) => ({
      type: "tool_use",
      id,
      name: "Agent",
      input: { prompt: "p", subagent_type: "plan-reviewer" },
    });
    const plan = (id: string) => ({
      type: "tool_use",
      id,
      name: "ExitPlanMode",
      input: {},
    });
    const ask = (id: string) =>
      g
        .ctx()
        .ask(
          "ExitPlanMode",
          { plan: "# Plan" },
          { toolUseID: id, requestId: `req_${id}` },
        );
    // A review that fails.
    g.ctx().emit(assistant("msg_a", [review("toolu_r1"), plan("toolu_p1")]));
    let answered = false;
    const first = ask("toolu_p1");
    void first.then(() => (answered = true));
    await g.row("toolu_p1");
    await g.ctx().drained();
    expect(answered).toBe(false);
    expect(await g.finish("toolu_r1", true)).toBe("error");
    expect(await first).toEqual(deny(REVIEWER));
    // One called after the plan is not waited for.
    g.ctx().emit(assistant("msg_b", [plan("toolu_p2"), review("toolu_r2")]));
    await g.row("toolu_r2");
    expect(await ask("toolu_p2")).toEqual(deny(REVIEWER));
    expect(await g.finish("toolu_r2", true)).toBe("error");
    // One that completes.
    g.ctx().emit(assistant("msg_c", [review("toolu_r3"), plan("toolu_p3")]));
    const third = ask("toolu_p3");
    await g.row("toolu_p3");
    await g.ctx().drained();
    expect(g.proposals()).toEqual([]);
    expect(await g.finish("toolu_r3")).toBe("ok");
    await g.h.kind("plan.proposed");
    g.h.send("plan.reply", { requestId: "req_toolu_p3", ...rejected });
    await third;
    await g.close();
  });

  it("a message that fails to translate decides no held plan", async () => {
    const g = await gated();
    await g.ran("planner");
    g.review("toolu_r");
    const p = g.propose();
    let answered = false;
    void p.answer.then(() => (answered = true));
    await g.row(p.id);
    g.ctx().emit({ ...base, type: "rate_limit_event" });
    await g.h.until(
      (d) =>
        d.kind === "notice" &&
        (d.data as { code: string }).code === "sidecar_translate_failed",
      "the failed message",
    );
    await g.ctx().drained();
    expect(answered).toBe(false);
    expect(g.proposals()).toEqual([]);
    expect(await g.finish("toolu_r")).toBe("ok");
    await g.h.kind("plan.proposed");
    await g.close();
  });

  it("a review counts in a message with several results", async () => {
    const g = await gated();
    const both = async (i: number, isError: boolean) => {
      g.review(`toolu_r${i}`);
      g.call(`toolu_b${i}`, "Bash", { command: "ls" });
      g.ctx().emit({
        ...base,
        type: "user",
        parent_tool_use_id: null,
        message: {
          role: "user",
          content: [
            {
              type: "tool_result",
              tool_use_id: `toolu_r${i}`,
              content: "x",
              is_error: isError,
            },
            {
              type: "tool_result",
              tool_use_id: `toolu_b${i}`,
              content: "x",
            },
          ],
        },
      });
      await g.h.until(
        (d) =>
          d.kind === "tool.finished" &&
          (d.data as { toolId: string }).toolId === `toolu_b${i}`,
        "the results",
      );
    };
    await g.ran("planner");
    await both(1, true);
    await g.denied(REVIEWER);
    await both(2, false);
    await g.passes(rejected);
    await g.close();
  });

  it("an approved plan forgets the review, gated or not", async () => {
    let answer: (a: AgentInfo[]) => void = () => {};
    const g = await gated(GATED, () => new Promise((r) => (answer = r)));
    await g.reviewed();
    await g.passes({ decision: "approved" });
    answer(await present());
    // The check takes its answer in the microtasks before this.
    await new Promise((r) => setImmediate(r));
    await g.denied();
    await g.close();
  });

  it("an owner message that joins a provider turn forgets its review", async () => {
    const g = await gated();
    await g.endTurn();
    g.ctx().emit(init());
    g.ctx().emit(requesting());
    await g.h.kind("turn.started");
    await g.reviewed();
    await g.message();
    await g.denied();
    await g.close();
  });

  it("a refused plan ends denied with no turn open", async () => {
    const g = await gated();
    await g.endTurn();
    await g.denied();
    await g.close();
  });

  it("a failed reviewer call, another subagent's or a nested one does not count", async () => {
    const g = await gated();
    await g.ran("planner");
    g.review("toolu_failed");
    expect(await g.finish("toolu_failed", true)).toBe("error");
    await g.denied(REVIEWER);
    for (const [i, structured] of [
      { status: "async_launched" },
      {},
    ].entries()) {
      g.review(`toolu_launched${i}`);
      expect(
        await g.finish(`toolu_launched${i}`, false, null, structured),
      ).toBe("ok");
      await g.denied(REVIEWER);
    }
    g.call("toolu_outer", "Agent", {
      prompt: "p",
      subagent_type: "implementer",
    });
    g.review("toolu_nested", "toolu_outer");
    expect(await g.finish("toolu_nested", false, "toolu_outer")).toBe("ok");
    await g.denied(REVIEWER);
    expect(await g.finish("toolu_outer")).toBe("ok");
    await g.denied(REVIEWER);
    await g.close();
  });

  it("a review whose result fails to translate holds no plan and does not count", async () => {
    const g = await gated();
    await g.ran("planner");
    const unreadable = [
      (id: string) => ({
        role: "user",
        content: [{ type: "tool_result", tool_use_id: id, content: "x" }, null],
      }),
      () => null,
    ];
    for (const [i, message] of unreadable.entries()) {
      const id = `toolu_r${i}`;
      g.review(id);
      const held = g.propose();
      await g.row(held.id);
      g.ctx().emit({
        ...base,
        type: "user",
        parent_tool_use_id: null,
        message: message(id),
        tool_use_result: { status: "completed" },
      });
      expect(await held.answer).toEqual(deny(REVIEWER));
      await g.denied(REVIEWER);
    }
    await g.reviewed();
    await g.passes(rejected);
    await g.close();
  });

  it("reviews with no turn open count in no turn", async () => {
    const g = await gated();
    await g.endTurn();
    await g.reviewed();
    await g.message();
    await g.denied();
    await g.endTurn();
    await g.reviewed();
    g.ctx().emit(init());
    g.ctx().emit(requesting());
    await g.h.kind("turn.started");
    await g.denied();
    await g.close();
  });

  it("a query that ends with no turn open leaves no review running", async () => {
    const g = await gated();
    await g.endTurn();
    g.review("toolu_r");
    const held = g.propose();
    await g.row(held.id);
    g.ctx().emit(new Error("exited"));
    expect(await held.answer).toEqual({
      behavior: "deny",
      message: "The request was cancelled.",
    });
    await g.message();
    await g.denied();
    expect(g.proposals()).toEqual([]);
    await g.close();
  });

  it("an answered plan, approved or rejected, needs new reviews for the next", async () => {
    const g = await gated();
    await g.reviewed();
    await g.passes(rejected);
    await g.denied();
    await g.reviewed();
    await g.passes({ decision: "approved", mode: "ask" });
    await g.denied();
    await g.reviewed();
    await g.passes({ decision: "approved" });
    await g.denied();
    await g.close();
  });

  it("a subagent's plan is refused and leaves the main thread's reviews", async () => {
    expect(PLAN_FROM_SUBAGENT).toBe(
      "Only the main thread proposes a plan in this session. Return your plan as your answer.",
    );
    const g = await gated();
    await g.reviewed();
    await g.denied(undefined, "agent_1");
    await g.passes(rejected);
    await g.close();
  });

  it("a review counts in its own turn only", async () => {
    const g = await gated();
    // No plan is answered here: that would close the gate by itself.
    await g.reviewed();
    await g.endTurn();
    await g.message();
    await g.denied();
    await g.reviewed();
    // The turn ends with its query.
    g.ctx().emit(new Error("exited"));
    await g.h.kind("turn.ended");
    await g.message();
    await g.denied();
    await g.close();
  });

  it("is off until the subagent check completed", async () => {
    const g = await gated(GATED, () => new Promise<AgentInfo[]>(() => {}));
    await g.passes(rejected);
    await g.close();
    const f = await gated(GATED, () => Promise.reject(new Error("gone")));
    await waitFor(
      () => f.h.stderr().includes("subagent check failed"),
      "the failed check",
    );
    await f.passes(rejected);
    await f.close();
  });

  it("decides after the messages before the plan, and on an abort at once", async () => {
    const sdk = fakeSDK([
      async (ctx) => {
        ctx.supportedAgents = present;
        while ((await ctx.next()) !== undefined);
      },
    ]);
    const spec = parseStartSpec({
      sessionId: SID,
      resume: false,
      cwd: CWD,
      mode: "plan",
      claudeExecutable: "/usr/local/bin/claude",
      settingsPath: "/etc/flow/claude-settings.json",
      ...ONE,
    });
    if (typeof spec === "string") throw new Error(spec);
    const drafts: EventDraft[] = [];
    let release = () => {};
    const gate = new Promise<void>((r) => (release = r));
    let held = false;
    const s = new Session(spec, {
      query: sdk.query,
      emit: async (d) => {
        drafts.push(d);
        if (d.kind === "assistant.text") {
          held = true;
          await gate;
        }
        return true;
      },
      log: () => {},
      env: {},
      stderr: () => {},
      interruptGraceMs: 0,
    });
    s.handle({
      v: 1,
      id: "c1",
      session: SID,
      kind: "message.send",
      data: { messageId: "m", text: "hi", origin: "user" },
    } as TypedCommand);
    await waitFor(() => sdk.calls.length > 0, "the query");
    const ctx = sdk.calls[0];
    ctx.emit(init());
    await waitFor(() => ctx.agentQueries > 0, "the subagent check");
    ctx.emit(
      assistant("msg_r", [
        {
          type: "tool_use",
          id: "toolu_r",
          name: "Agent",
          input: { prompt: "p", subagent_type: "plan-reviewer" },
        },
      ]),
    );
    ctx.emit(assistant("msg_t", [{ type: "text", text: "Waiting." }]));
    await waitFor(() => held, "the held write");
    ctx.emit({
      ...base,
      type: "user",
      parent_tool_use_id: null,
      message: {
        role: "user",
        content: [
          { type: "tool_result", tool_use_id: "toolu_r", content: "fine" },
        ],
      },
      tool_use_result: { status: "completed" },
    });
    ctx.emit(
      assistant("msg_p", [
        { type: "tool_use", id: "toolu_p", name: "ExitPlanMode", input: {} },
      ]),
    );
    const answers: unknown[] = [];
    void ctx
      .ask(
        "ExitPlanMode",
        { plan: "# Plan" },
        { toolUseID: "toolu_p", requestId: "req_p" },
      )
      .then((r) => answers.push(r));
    // Another one is withdrawn while it waits.
    const abort = new AbortController();
    const withdrawn = ctx.options.canUseTool!(
      "ExitPlanMode",
      { plan: "# Old" },
      { signal: abort.signal, toolUseID: "toolu_q", requestId: "req_q" },
    );
    abort.abort();
    expect(await withdrawn).toMatchObject({
      behavior: "deny",
      interrupt: true,
    });
    expect(answers).toEqual([]);
    release();
    await waitFor(
      () =>
        answers.length > 0 || drafts.some((d) => d.kind === "plan.proposed"),
      "the decision",
    );
    expect(answers).toEqual([]);
    await s.shutdown(false);
  });

  it("is off when its subagent did not start", async () => {
    const g = await gated(GATED, async () => []);
    await g.h.until(
      (d) =>
        d.kind === "notice" &&
        (d.data as { code: string }).code === "agents_missing",
      "agents_missing",
    );
    await g.passes(rejected);
    await g.close();
  });

  it("is off in a session without a gate subagent", async () => {
    for (const over of [ROLE, {}]) {
      const g = await gated(over);
      await g.passes(rejected);
      await g.passes(rejected, "agent_1");
      await g.close();
    }
  });
});
