// Mapping tests: SDK messages and callbacks in, Flow drafts out. Every
// mapping here rests on the SDK's documentation and its type definitions;
// a test named "[docs only]" still needs a recorded real session to confirm
// the SDK actually sends that shape (contract tests replace the synthetic
// fixtures with recordings).

import { mkdtempSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";

import type {
  HookInput,
  SDKAssistantMessage,
  SDKMessage,
  SDKPartialAssistantMessage,
  SDKResultMessage,
  SDKUserMessage,
} from "@anthropic-ai/claude-agent-sdk";
import { describe, expect, it } from "vitest";

import type {
  EventDraft,
  ModelUsage,
  PermissionMode,
  TurnEnded,
  TurnWork,
  TurnWorkAdded,
} from "./contract/events.gen.js";
import { BashCwds, MAX_CWDS } from "./cwds.js";
import { CAP, LINE_BUDGET, byteLength, fitDraft, goSize } from "./limits.js";
import {
  LATE_DECLINED,
  permissionResult,
  planRejection,
  planResult,
  planText,
  questionResult,
  requestDraft,
  type ToolRequest,
} from "./requests.js";
import { draftErrors, fixtureLines } from "./testing/schema.js";
import { toolKind } from "./tools.js";
import {
  DOCUMENT_DATA_OMITTED,
  IMAGE_DATA_OMITTED,
  MAX_BLOCK_COUNTS,
  MAX_CALLS,
  MAX_WORK,
  Translator,
  type Turn,
} from "./translate.js";

const CWD = "/home/flow/work/.sessions/flaky";
const SID = "0193a8f2-5d1e-7c3a-9b2e-6f1d2a3b4c5d";
const U = "00000000-0000-4000-8000-000000000000" as SDKUserMessage["uuid"] &
  string;

function translator(
  opts: {
    now?: () => number;
    mode?: PermissionMode;
    prior?: number;
    resumed?: boolean;
    priorModels?: ModelUsage[];
    contextLimit?: () => number | undefined;
  } = {},
) {
  return new Translator({
    cwd: CWD,
    claudeAuth: "subscription_token",
    mode: () => opts.mode ?? "auto",
    priorCostUsd: opts.prior ?? 0,
    resumed: opts.resumed,
    priorModelUsage: opts.priorModels,
    contextLimit: opts.contextLimit,
    now: opts.now ?? (() => 0),
  });
}

function turn(over: Partial<Turn> = {}): Turn {
  return {
    uuids: new Set([U]),
    interrupted: false,
    denied: new Set(),
    ...over,
  };
}

function valid(drafts: EventDraft[]): EventDraft[] {
  for (const d of drafts)
    expect(draftErrors(d), JSON.stringify(d).slice(0, 300)).toEqual([]);
  return drafts;
}

function assistant(
  id: string,
  content: unknown[],
  parent: string | null = null,
): SDKAssistantMessage {
  return {
    type: "assistant",
    uuid: U,
    session_id: SID,
    parent_tool_use_id: parent,
    message: {
      id,
      role: "assistant",
      content,
    } as unknown as SDKAssistantMessage["message"],
  };
}

function toolResult(
  toolId: string,
  content: unknown,
  opts: { isError?: boolean; structured?: unknown } = {},
): SDKUserMessage {
  const m: SDKUserMessage = {
    type: "user",
    uuid: U,
    session_id: SID,
    parent_tool_use_id: null,
    message: {
      role: "user",
      content: [
        {
          type: "tool_result",
          tool_use_id: toolId,
          content,
          is_error: opts.isError ?? false,
        } as never,
      ],
    },
  };
  if (opts.structured !== undefined) m.tool_use_result = opts.structured;
  return m;
}

function stream(event: unknown): SDKPartialAssistantMessage {
  return {
    type: "stream_event",
    uuid: U,
    session_id: SID,
    parent_tool_use_id: null,
    event: event as SDKPartialAssistantMessage["event"],
  };
}

function result(over: Record<string, unknown> = {}): SDKResultMessage {
  return {
    type: "result",
    subtype: "success",
    uuid: U,
    session_id: SID,
    duration_ms: 1000,
    duration_api_ms: 800,
    is_error: false,
    num_turns: 1,
    result: "Done.",
    stop_reason: "end_turn",
    total_cost_usd: 0.1,
    usage: { input_tokens: 10, output_tokens: 5 },
    modelUsage: {},
    permission_denials: [],
    ...over,
  } as unknown as SDKResultMessage;
}

interface MappingCase {
  case: string;
  in: Record<string, unknown>;
  out: EventDraft[];
}

describe("contract/fixtures/mapping/claude.jsonl", () => {
  for (const c of fixtureLines<MappingCase>("mapping/claude.jsonl")) {
    it(`[docs only] ${c.case}`, () => {
      let drafts: EventDraft[];
      if (c.in.callback === "canUseTool") {
        const o = c.in.options as Record<string, unknown>;
        const req: ToolRequest = {
          requestId: String(o.requestId),
          toolName: String(c.in.toolName),
          input: c.in.input as Record<string, unknown>,
          toolUseID: String(o.toolUseID),
          ...(o.suggestions !== undefined && {
            suggestions: o.suggestions as never,
          }),
        };
        drafts = [requestDraft(req, { cwd: CWD, mode: "auto" })];
      } else {
        const tr = translator();
        // The fixtures are single messages: the state a stream would have
        // built is seeded (the open stream message, an interrupt).
        if (c.in.type === "stream_event") {
          tr.translate(
            stream({ type: "message_start", message: { id: "msg_01" } }),
          );
        }
        const t = turn({ interrupted: c.case.includes("interrupted") });
        drafts = tr.translate(c.in as unknown as SDKMessage, t).drafts;
      }
      expect(valid(drafts)).toEqual(c.out);
    });
  }
});

describe("assistant text and thinking", () => {
  it("[docs only] deltas and the durable block share message id : stream index", () => {
    const tr = translator();
    const out = [
      ...tr.translate(
        stream({ type: "message_start", message: { id: "msg_A" } }),
      ).drafts,
      ...tr.translate(
        stream({
          type: "content_block_start",
          index: 0,
          content_block: { type: "thinking" },
        }),
      ).drafts,
      ...tr.translate(
        stream({
          type: "content_block_delta",
          index: 0,
          delta: { type: "thinking_delta", thinking: "hm" },
        }),
      ).drafts,
      ...tr.translate(
        assistant("msg_A", [
          { type: "thinking", thinking: "hm", signature: "s" },
        ]),
      ).drafts,
      ...tr.translate(
        stream({
          type: "content_block_delta",
          index: 1,
          delta: { type: "text_delta", text: "Hel" },
        }),
      ).drafts,
      ...tr.translate(
        stream({
          type: "content_block_delta",
          index: 1,
          delta: { type: "text_delta", text: "lo" },
        }),
      ).drafts,
      ...tr.translate(assistant("msg_A", [{ type: "text", text: "Hello" }]))
        .drafts,
      ...tr.translate(stream({ type: "message_stop" })).drafts,
    ];
    expect(valid(out)).toEqual([
      { kind: "assistant.thinking", data: { blockId: "msg_A:0", text: "hm" } },
      {
        kind: "assistant.text_delta",
        data: { blockId: "msg_A:1", text: "Hel" },
      },
      {
        kind: "assistant.text_delta",
        data: { blockId: "msg_A:1", text: "lo" },
      },
      { kind: "assistant.text", data: { blockId: "msg_A:1", text: "Hello" } },
    ]);
  });

  it("[docs only] an unknown stream event and an unknown block pass through", () => {
    const tr = translator();
    const out = valid([
      ...tr.translate(stream({ type: "content_block_hologram", index: 0 }))
        .drafts,
      ...tr.translate(
        assistant("msg_B", [{ type: "redacted_thinking", data: "x" }]),
      ).drafts,
    ]);
    expect(out.map((d) => (d.data as { name: string }).name)).toEqual([
      "stream_event/content_block_hologram",
      "assistant/redacted_thinking",
    ]);
  });

  it("[docs only] an assistant error is a notice and the turn's error code", () => {
    const tr = translator();
    const t = turn();
    const m = {
      ...assistant("msg_E", [{ type: "text", text: "API Error" }]),
      error: "rate_limit" as const,
    };
    const out = valid(tr.translate(m, t).drafts);
    expect(out[1]).toEqual({
      kind: "notice",
      data: {
        code: "rate_limited",
        level: "warning",
        params: { error: "rate_limit" },
      },
    });
    const end = valid(tr.translate(result({ is_error: true }), t).drafts);
    expect(end.at(-1)?.data).toMatchObject({
      outcome: "error",
      errorCode: "rate_limit",
    });
  });

  it.each([
    ["authentication_failed", "auth_required"],
    ["oauth_org_not_allowed", "auth_required"],
    ["cloud_credential_error", "auth_required"],
    ["server_error", "provider_error"],
  ] as const)(
    "[docs only] assistant error %s is the notice %s",
    (error, code) => {
      const m = {
        ...assistant("msg_E", [{ type: "text", text: "API Error" }]),
        error,
      };
      expect(valid(translator().translate(m, turn()).drafts)[1]).toEqual({
        kind: "notice",
        data: { code, level: "error", params: { error } },
      });
    },
  );
});

describe("tools", () => {
  it("maps tool names to kinds", () => {
    const want: Record<string, string> = {
      Read: "read",
      Edit: "edit",
      Write: "write",
      Grep: "search",
      Bash: "bash",
      WebFetch: "web",
      TodoWrite: "todo",
      TaskCreate: "todo",
      Agent: "subagent",
      AskUserQuestion: "question",
      ExitPlanMode: "plan",
      mcp__flow__create_session: "mcp",
      Workbench: "other",
    };
    for (const [name, kind] of Object.entries(want))
      expect(toolKind(name), name).toBe(kind);
  });

  it("[docs only] times a call from tool_use to tool_result", () => {
    let now = 1000;
    const tr = translator({ now: () => now });
    const start = valid(
      tr.translate(
        assistant("msg_T", [
          {
            type: "tool_use",
            id: "toolu_B1",
            name: "Bash",
            input: { command: "make check", description: "Run the gate" },
          },
        ]),
      ).drafts,
    );
    expect(start[0].data).toEqual({
      toolId: "toolu_B1",
      name: "Bash",
      kind: "bash",
      command: "make check",
      description: "Run the gate",
      input: { command: "make check", description: "Run the gate" },
    });
    now = 3500;
    const done = valid(
      tr.translate(
        toolResult("toolu_B1", "ok", {
          structured: { stdout: "ok", stderr: "", interrupted: false },
        }),
        turn(),
      ).drafts,
    );
    expect(done).toEqual([
      {
        kind: "tool.finished",
        data: {
          toolId: "toolu_B1",
          status: "ok",
          output: "ok",
          durationMs: 2500,
        },
      },
    ]);
  });

  it("[docs only] result status: error, denied, interrupted", () => {
    const tr = translator();
    const t = turn({ denied: new Set(["toolu_D"]) });
    expect(
      tr.translate(toolResult("toolu_X", "boom", { isError: true }), t)
        .drafts[0].data,
    ).toMatchObject({
      status: "error",
    });
    expect(
      tr.translate(toolResult("toolu_D", "denied", { isError: true }), t)
        .drafts[0].data,
    ).toMatchObject({
      status: "denied",
    });
    expect(
      tr.translate(
        toolResult("toolu_I", "x", { isError: true }),
        turn({ interrupted: true }),
      ).drafts[0].data,
    ).toMatchObject({ status: "interrupted" });
  });

  it("[docs only] a Bash error starting with Exit code N carries that exit code", () => {
    const tr = translator();
    tr.translate(
      assistant("msg_E", [
        {
          type: "tool_use",
          id: "toolu_E1",
          name: "Bash",
          input: { command: "grep -n scripts package.json" },
        },
        {
          type: "tool_use",
          id: "toolu_E4",
          name: "Read",
          input: { file_path: "/x" },
        },
      ]),
    );
    const err = (id: string, text: string) =>
      valid(
        tr.translate(toolResult(id, text, { isError: true }), turn()).drafts,
      )[0].data as Record<string, unknown>;
    expect(err("toolu_E1", 'Exit code 2\n6:  "scripts": {')).toMatchObject({
      status: "error",
      result: { exitCode: 2 },
    });
    const read = err("toolu_E4", "Exit code 1\nno such file");
    expect(read.status).toBe("error");
    expect(read).not.toHaveProperty("result.exitCode");
  });

  it("a Bash call's tool.finished carries the cwd its hook saw", () => {
    const cwds = new BashCwds();
    const tr = new Translator({
      cwd: CWD,
      mode: () => "auto",
      bashCwd: (id) => cwds.take(id),
    });
    const hook = (id: string, tool: string, cwd: string) =>
      cwds.saw(
        {
          hook_event_name: "PreToolUse",
          tool_name: tool,
          tool_input: {},
          tool_use_id: id,
          session_id: "s",
          transcript_path: "/t",
          cwd,
        } as HookInput,
        id,
      );
    tr.translate(
      assistant("msg_W", [
        {
          type: "tool_use",
          id: "toolu_W1",
          name: "Bash",
          input: { command: "cd ../ship && git push" },
        },
        {
          type: "tool_use",
          id: "toolu_W2",
          name: "Bash",
          input: { command: "ls" },
        },
        {
          type: "tool_use",
          id: "toolu_W3",
          name: "Read",
          input: { file_path: "/x" },
        },
      ]),
    );
    hook("toolu_W1", "Bash", "/w/s/flow");
    hook("toolu_W3", "Read", "/w/s/flow");
    const fin = (id: string) =>
      valid(tr.translate(toolResult(id, "ok"), turn()).drafts)[0]
        .data as Record<string, unknown>;
    expect(fin("toolu_W1")).toMatchObject({ cwd: "/w/s/flow" });
    // No hook saw it, or no shell call: none.
    expect(fin("toolu_W2")).not.toHaveProperty("cwd");
    expect(fin("toolu_W3")).not.toHaveProperty("cwd");
    // Taken with its end: none left over.
    expect(cwds.take("toolu_W1")).toBeUndefined();
  });

  it("forgets the oldest cwd beyond its bound", () => {
    const cwds = new BashCwds();
    for (let i = 0; i <= MAX_CWDS; i++) {
      cwds.saw(
        {
          hook_event_name: "PreToolUse",
          tool_name: "Bash",
          tool_input: {},
          tool_use_id: `t${i}`,
          session_id: "s",
          transcript_path: "/t",
          cwd: `/d${i}`,
        } as HookInput,
        undefined,
      );
    }
    expect(cwds.take("t0")).toBeUndefined();
    expect(cwds.take(`t${MAX_CWDS}`)).toBe(`/d${MAX_CWDS}`);
  });

  it("[docs only] edit and search facts from the structured output", () => {
    const tr = translator();
    tr.translate(
      assistant("msg_F", [
        {
          type: "tool_use",
          id: "toolu_E",
          name: "Edit",
          input: { file_path: `${CWD}/a.go` },
        },
        {
          type: "tool_use",
          id: "toolu_G",
          name: "Grep",
          input: { pattern: "x" },
        },
      ]),
    );
    const patch = [
      {
        oldStart: 1,
        oldLines: 2,
        newStart: 1,
        newLines: 3,
        lines: [" a", "-b", "+c", "+d"],
      },
    ];
    const facts = (id: string, structured: unknown) =>
      valid(
        tr.translate(toolResult(id, "done", { structured }), turn()).drafts,
      )[0].data as {
        result?: unknown;
        rawResult?: unknown;
      };
    expect(facts("toolu_E", { structuredPatch: patch }).result).toEqual({
      added: 2,
      removed: 1,
    });
    const grep = facts("toolu_G", {
      numFiles: 2,
      numMatches: 7,
      filenames: [],
    });
    expect(grep.result).toEqual({ matches: 7 });
    expect(grep.rawResult).toBeUndefined();
  });

  it("a subagent's edit without structured output counts its lines from the input", () => {
    const tr = translator();
    tr.translate(
      assistant(
        "msg_SA",
        [
          {
            type: "tool_use",
            id: "toolu_SE",
            name: "Edit",
            input: {
              file_path: `${CWD}/a.go`,
              old_string: "a\nb",
              new_string: "a\nc\nd",
            },
          },
          {
            type: "tool_use",
            id: "toolu_SW",
            name: "Write",
            input: { file_path: `${CWD}/b.go`, content: "x\ny\nz\n" },
          },
        ],
        "toolu_AGENT",
      ),
    );
    const finished = (id: string, isError = false) => {
      const m = toolResult(id, "done", { isError });
      m.parent_tool_use_id = "toolu_AGENT";
      return valid(tr.translate(m, turn()).drafts)[0].data as {
        result?: unknown;
      };
    };
    expect(finished("toolu_SE").result).toEqual({ added: 2, removed: 1 });
    expect(finished("toolu_SW", true).result).toBeUndefined();
  });

  it("[docs only] a server tool and its result inside the assistant message", () => {
    const tr = translator();
    const out = valid(
      tr.translate(
        assistant("msg_S", [
          {
            type: "server_tool_use",
            id: "srvtoolu_1",
            name: "web_search",
            input: { query: "incus" },
          },
          {
            type: "web_search_tool_result",
            tool_use_id: "srvtoolu_1",
            content: [{ type: "web_search_result", url: "u" }],
          },
        ]),
        turn(),
      ).drafts,
    );
    expect(out.map((d) => d.kind)).toEqual(["tool.started", "tool.finished"]);
    expect(out[0].data).toMatchObject({ kind: "web" });
    expect(out[1].data).toMatchObject({
      status: "ok",
      rawResult: [{ type: "web_search_result", url: "u" }],
    });
  });

  it("[docs only] the TaskCreate/TaskUpdate generation keeps the todo list", () => {
    const tr = translator();
    tr.translate(
      assistant("msg_K", [
        {
          type: "tool_use",
          id: "toolu_C",
          name: "TaskCreate",
          input: {
            subject: "Run make check",
            description: "d",
            activeForm: "Running make check",
          },
        },
      ]),
    );
    const created = valid(
      tr.translate(
        toolResult("toolu_C", "ok", {
          structured: { task: { id: "1", subject: "Run make check" } },
        }),
        turn(),
      ).drafts,
    );
    expect(created[1]).toEqual({
      kind: "todo.updated",
      data: {
        items: [
          {
            id: "1",
            text: "Run make check",
            activeText: "Running make check",
            status: "pending",
          },
        ],
      },
    });
    tr.translate(
      assistant("msg_K2", [
        {
          type: "tool_use",
          id: "toolu_U",
          name: "TaskUpdate",
          input: { taskId: "1", status: "in_progress" },
        },
      ]),
    );
    const updated = valid(
      tr.translate(
        toolResult("toolu_U", "ok", {
          structured: { success: true, taskId: "1", updatedFields: ["status"] },
        }),
        turn(),
      ).drafts,
    );
    expect(updated[1].data).toEqual({
      items: [
        {
          id: "1",
          text: "Run make check",
          activeText: "Running make check",
          status: "in_progress",
        },
      ],
    });
  });

  // Before, a TaskCreate closed without its result stayed in the todo list's
  // creating map for the process's life.
  it("a TaskCreate closed without its result is forgotten", () => {
    const tr = translator();
    tr.translate(
      assistant("msg_K", [
        {
          type: "tool_use",
          id: "toolu_C",
          name: "TaskCreate",
          input: { subject: "Run make check", description: "d" },
        },
      ]),
    );
    const creating = (
      tr as unknown as { todos: { creating: Map<string, unknown> } }
    ).todos.creating;
    expect(creating.size).toBe(1);
    tr.closeOpenTools();
    expect(creating.size).toBe(0);
  });

  // Before, every assistant message id the process saw stayed counted.
  it("block counts are bounded and go with the query", () => {
    const tr = translator();
    const counts = (tr as unknown as { blockCounts: Map<string, number> })
      .blockCounts;
    for (let i = 0; i < MAX_BLOCK_COUNTS + 10; i++) {
      tr.translate(
        assistant(`msg_${i}`, [{ type: "text", text: "x" }]),
        turn(),
      );
    }
    expect(counts.size).toBe(MAX_BLOCK_COUNTS);
    // The newest still counts on: its next block is its second.
    const last = `msg_${MAX_BLOCK_COUNTS + 9}`;
    const next = valid(
      tr.translate(assistant(last, [{ type: "text", text: "y" }]), turn())
        .drafts,
    );
    expect(next[0].data).toMatchObject({ blockId: `${last}:1` });
    tr.endQuery();
    expect(counts.size).toBe(0);
  });
});

describe("subagents", () => {
  it("[docs only] the Agent call, its nested tools, progress and task bookends", () => {
    const tr = translator();
    const out = valid([
      ...tr.translate(
        assistant("msg_P", [
          {
            type: "tool_use",
            id: "toolu_A",
            name: "Agent",
            input: {
              description: "Find the schema",
              prompt: "p",
              subagent_type: "Explore",
              run_in_background: true,
            },
          },
        ]),
      ).drafts,
      ...tr.translate({
        type: "system",
        subtype: "task_started",
        task_id: "t1",
        tool_use_id: "toolu_A",
        description: "Find the schema",
        uuid: U,
        session_id: SID,
      }).drafts,
      ...tr.translate(
        assistant(
          "msg_Q",
          [
            {
              type: "tool_use",
              id: "toolu_N",
              name: "Glob",
              input: { pattern: "**/*.sql" },
            },
          ],
          "toolu_A",
        ),
      ).drafts,
      ...tr.translate({
        type: "system",
        subtype: "task_progress",
        task_id: "t1",
        tool_use_id: "toolu_A",
        description: "Find the schema",
        usage: { total_tokens: 1, tool_uses: 1, duration_ms: 1200 },
        uuid: U,
        session_id: SID,
      }).drafts,
      ...tr.translate({
        type: "tool_progress",
        tool_use_id: "toolu_N",
        tool_name: "Glob",
        parent_tool_use_id: "toolu_A",
        elapsed_time_seconds: 0.5,
        uuid: U,
        session_id: SID,
      }).drafts,
    ]);
    expect(out.map((d) => [d.kind, d.parentTool])).toEqual([
      ["tool.started", undefined],
      ["provider.passthrough", "toolu_A"],
      ["tool.started", "toolu_A"],
      ["tool.progress", undefined],
      ["provider.passthrough", "toolu_A"],
      ["tool.progress", "toolu_A"],
    ]);
    expect(out[0].data).toMatchObject({
      kind: "subagent",
      description: "Find the schema",
      agentType: "Explore",
    });
    // The hook runs every subagent call in the foreground, whatever the
    // call asked for, so the flag the model wrote is not reported.
    expect(out[0].data).not.toHaveProperty("background");
    expect(out[3].data).toEqual({ toolId: "toolu_A", elapsedMs: 1200 });
    expect(out[4].data).toMatchObject({
      name: "system/task_progress",
      raw: { usage: { total_tokens: 1, tool_uses: 1, duration_ms: 1200 } },
    });
    expect(out[5].data).toEqual({ toolId: "toolu_N", elapsedMs: 500 });
  });

  describe("a live background task's calls at the turn end", () => {
    // setup: toolu_B runs under toolu_A, whose task t1 is live; the launching
    // call has its result when the task runs in the background.
    const setup = (background: boolean) => {
      const clock = { now: 0 };
      const tr = translator({ now: () => clock.now });
      const send = (m: SDKMessage) =>
        valid(tr.translate(m, turn()).drafts).map((d) => {
          const data = d.data as Record<string, unknown>;
          return [d.kind, data.toolId ?? data.name, data.status];
        });
      const task = (subtype: string, over: Record<string, unknown> = {}) =>
        send({
          type: "system",
          subtype,
          task_id: "t1",
          uuid: U,
          session_id: SID,
          ...over,
        } as unknown as SDKMessage);
      const call = (id: string, name: string, parent?: string) =>
        send(
          assistant(
            `msg_${id}`,
            [{ type: "tool_use", id, name, input: {} }],
            parent,
          ),
        );
      call("toolu_A", "Agent");
      task("task_started", { tool_use_id: "toolu_A", description: "d" });
      if (background) send(toolResult("toolu_A", "launched"));
      call("toolu_B", "Bash", "toolu_A");
      return { tr, clock, send, task, call };
    };
    const interrupted = (id: string) => ["tool.finished", id, "interrupted"];

    it("a result leaves a live background task's calls open", () => {
      const s = setup(true);
      // A subagent of the task's own, its launching call still open.
      s.call("toolu_N", "Agent", "toolu_A");
      s.call("toolu_C", "Bash", "toolu_N");
      expect(s.send(result()).map((d) => d[0])).toEqual(["turn.ended"]);
      s.clock.now = 700;
      const { drafts } = s.tr.translate(toolResult("toolu_B", "ok"));
      expect(drafts).toHaveLength(1);
      expect(drafts[0]).toMatchObject({
        kind: "tool.finished",
        parentTool: "toolu_A",
        data: { toolId: "toolu_B", status: "ok", durationMs: 700 },
      });
    });

    it("a result closes a foreground subagent's calls", () => {
      const s = setup(false);
      expect(s.send(result())).toEqual([
        interrupted("toolu_A"),
        interrupted("toolu_B"),
        ["turn.ended", undefined, undefined],
      ]);
    });

    it.each([
      ["task_notification", { status: "stopped", summary: "" }],
      ["task_updated", { patch: { status: "killed" } }],
    ])("the task's end by %s closes them first", (subtype, over) => {
      const s = setup(true);
      s.send(result());
      expect(s.task(subtype, over)).toEqual([
        interrupted("toolu_B"),
        ["provider.passthrough", `system/${subtype}`, undefined],
      ]);
      expect(s.tr.endQuery()).toEqual([]);
    });
  });

  it("lets a held task_progress out once its interval is over", () => {
    let now = 0;
    const tr = translator({ now: () => now });
    const progress = (tokens: number) =>
      tr.translate({
        type: "system",
        subtype: "task_progress",
        task_id: "t1",
        description: "x",
        usage: { total_tokens: tokens, tool_uses: 0, duration_ms: 0 },
        uuid: U,
        session_id: SID,
      }).drafts;
    expect(progress(1)).toHaveLength(1);
    expect(tr.progressDue()).toBeUndefined();
    now = 500;
    expect(progress(2)).toHaveLength(0);
    now = 900;
    expect(progress(3)).toHaveLength(0);
    expect(tr.progressDue()).toBe(2000);
    now = 1999;
    expect(tr.flushProgress()).toEqual([]);
    now = 2000;
    const out = tr.flushProgress();
    expect(out).toHaveLength(1);
    expect(
      (out[0].data as { raw: { usage: { total_tokens: number } } }).raw.usage
        .total_tokens,
    ).toBe(3);
    expect(tr.progressDue()).toBeUndefined();
  });
});

describe("turn results", () => {
  // entry is one model's cumulative modelUsage entry, in the SDK's fields.
  const entry = (
    input: number,
    output: number,
    cacheRead: number,
    cacheWrite: number,
    cost: number,
  ) => ({
    inputTokens: input,
    outputTokens: output,
    cacheReadInputTokens: cacheRead,
    cacheCreationInputTokens: cacheWrite,
    webSearchRequests: 0,
    costUSD: cost,
    contextWindow: 1,
    maxOutputTokens: 1,
  });

  it("[docs only] cost is the delta of the cumulative total, usage per turn, model by cost", () => {
    const tr = translator();
    const mu = (opus: number, haiku: number) => ({
      "claude-opus-5-5": entry(1, 1, 0, 0, opus),
      "claude-haiku-4-5": entry(1, 1, 0, 0, haiku),
    });
    const first = valid(
      tr.translate(
        result({ total_cost_usd: 0.3, modelUsage: mu(0.25, 0.05) }),
        turn(),
      ).drafts,
    );
    expect(first[0].data).toMatchObject({
      costUsd: 0.3,
      provider: "claude",
      model: "claude-opus-5-5",
    });
    // The second turn ran mostly on haiku: its delta decides.
    const second = valid(
      tr.translate(
        result({ total_cost_usd: 0.5, modelUsage: mu(0.27, 0.23) }),
        turn(),
      ).drafts,
    );
    expect(second[0].data).toMatchObject({
      costUsd: 0.2,
      model: "claude-haiku-4-5",
    });
    // /clear resets the running total.
    const third = valid(
      tr.translate(result({ total_cost_usd: 0.04 }), turn()).drafts,
    );
    expect(third[0].data).toMatchObject({ costUsd: 0.04 });
  });

  it("[docs only] models per turn: the deltas of the cumulative modelUsage, growth only", () => {
    const tr = translator();
    tr.translate(
      result({
        total_cost_usd: 0.3,
        modelUsage: {
          "claude-opus-5-5": entry(100, 40, 1000, 100, 0.25),
          "claude-haiku-4-5": entry(10, 5, 50, 5, 0.05),
        },
      }),
      turn(),
    );
    // The second turn: haiku did nothing (no entry), sonnet ran for the first
    // time (its values are from zero, so full).
    const second = valid(
      tr.translate(
        result({
          total_cost_usd: 0.5,
          modelUsage: {
            "claude-opus-5-5": entry(110, 45, 1200, 100, 0.27),
            "claude-haiku-4-5": entry(10, 5, 50, 5, 0.05),
            "claude-sonnet-5": entry(20, 5, 0, 0, 0.01),
          },
        }),
        turn(),
      ).drafts,
    )[0].data as TurnEnded;
    expect(second).toMatchObject({
      costUsd: 0.2,
      model: "claude-opus-5-5",
      models: [
        {
          model: "claude-opus-5-5",
          inputTokens: 10,
          outputTokens: 5,
          cacheReadTokens: 200,
          costUsd: 0.02,
        },
        {
          model: "claude-sonnet-5",
          inputTokens: 20,
          outputTokens: 5,
          costUsd: 0.01,
        },
      ],
    });
    expect(second.models).toHaveLength(2);
  });

  // Measured on a live session: the first turn, and the first result of the
  // SDK process that resumed it, which counts on from there. The split of the
  // second cost across the models is made up; its sum is the measured total.
  const MEASURED_PRIOR: ModelUsage[] = [
    {
      model: "fable",
      inputTokens: 4,
      outputTokens: 621,
      cacheReadTokens: 36705,
      cacheWriteTokens: 11142,
      costUsd: 0.210485,
    },
    {
      model: "sonnet",
      inputTokens: 6,
      outputTokens: 1217,
      cacheReadTokens: 8344,
      cacheWriteTokens: 5494,
      costUsd: 0.0267514,
    },
    { model: "haiku", inputTokens: 1219, outputTokens: 19, costUsd: 0.0001314 },
  ];
  const MEASURED_RESULT = {
    total_cost_usd: 0.3154491,
    modelUsage: {
      fable: entry(10, 1087, 86076, 12718, 0.262),
      sonnet: entry(10, 2447, 15145, 10020, 0.0533177),
      haiku: entry(1219, 19, 0, 0, 0.0001314),
    },
  };

  it("a turn carries the totals after its result, every model's, and none without a snapshot", () => {
    const tr = translator();
    const ended = (over: Record<string, unknown>) =>
      valid(tr.translate(result(over), turn()).drafts)[0].data as TurnEnded;
    ended({
      total_cost_usd: 0.3,
      modelUsage: {
        opus: entry(100, 40, 1000, 100, 0.25),
        haiku: entry(10, 5, 0, 0, 0.05),
      },
    });
    // The second one lists only opus: haiku did nothing and keeps its entry.
    const second = ended({
      total_cost_usd: 0.4,
      modelUsage: { opus: entry(120, 50, 1500, 100, 0.35) },
    });
    expect(second.models).toHaveLength(1);
    expect(second.modelTotals).toMatchObject([
      { model: "opus", inputTokens: 120, costUsd: 0.35 },
      { model: "haiku", inputTokens: 10, costUsd: 0.05 },
    ]);
    expect(ended({ total_cost_usd: 0.4, modelUsage: {} })).not.toHaveProperty(
      "modelTotals",
    );
  });

  it("a resumed session's first turn lists its own models when the earlier usage is known", () => {
    const tr = translator({
      resumed: true,
      prior: 0.2373678,
      priorModels: MEASURED_PRIOR,
    });
    const d = valid(tr.translate(result(MEASURED_RESULT), turn()).drafts)[0]
      .data as TurnEnded;
    expect(d).toMatchObject({ costUsd: 0.0780813, model: "fable" });
    // Haiku did nothing since: no entry.
    expect(d.models).toMatchObject([
      { model: "fable", inputTokens: 6, costUsd: 0.051515 },
      { model: "sonnet", inputTokens: 4, costUsd: 0.0265663 },
    ]);
    expect(d.models).toHaveLength(2);
  });

  it.each([
    ["max turns", { subtype: "error_max_turns", errors: [] }, "max_turns"],
    ["budget", { subtype: "error_max_budget_usd", errors: [] }, "budget"],
    [
      "execution",
      { subtype: "error_during_execution", errors: [] },
      "execution",
    ],
    [
      "structured output retries",
      { subtype: "error_max_structured_output_retries", errors: [] },
      "structured_output_retries",
    ],
    ["API error", { is_error: true }, "provider_error"],
  ])("[docs only] error subtype %s becomes an error code", (_, over, code) => {
    const d = valid(translator().translate(result(over), turn()).drafts)[0];
    expect(d.data).toMatchObject({ outcome: "error", errorCode: code });
  });

  it("a result for any of the turn's messages ends it, unless its own is unread or unsent", () => {
    const steered = "11111111-1111-4111-8111-111111111111";
    const uuids = new Set([U, steered]);
    const ends = (answered: string[], over: Partial<Turn>) =>
      translator().translate(
        result({ user_message_uuids: answered }),
        turn({ uuids, ...over }),
      ).endsTurn;
    expect(ends([U, steered], {})).toBe(true);
    expect(ends([steered], {})).toBe(true);
    expect(ends([steered], { unread: U })).toBe(false);
    expect(ends([steered], { unread: U, interrupted: true })).toBe(true);
    expect(ends([U, steered], { unread: U })).toBe(true);
    expect(ends([U, steered], { unsent: 1 })).toBe(false);
    expect(ends([U, steered], { unsent: 0 })).toBe(true);
  });
});

describe("system messages and signals", () => {
  const base = { uuid: U, session_id: SID };

  it("[docs only] api_retry, rate limits, auth errors and a failed compaction are notices", () => {
    const tr = translator();
    const out = valid([
      ...tr.translate({
        ...base,
        type: "system",
        subtype: "api_retry",
        attempt: 1,
        max_retries: 10,
        retry_delay_ms: 500,
        error_status: 529,
        error: "overloaded",
      }).drafts,
      ...tr.translate({
        ...base,
        type: "rate_limit_event",
        rate_limit_info: {
          status: "rejected",
          resetsAt: 1764000000,
          rateLimitType: "five_hour",
        },
      }).drafts,
      ...tr.translate({
        ...base,
        type: "rate_limit_event",
        rate_limit_info: { status: "allowed_warning", utilization: 0.9 },
      }).drafts,
      ...tr.translate({
        ...base,
        type: "auth_status",
        isAuthenticating: false,
        output: [],
        error: "token expired",
      }).drafts,
      ...tr.translate({
        ...base,
        type: "system",
        subtype: "status",
        status: null,
        compact_result: "failed",
        compact_error: "too long",
      }).drafts,
    ]);
    expect(out.map((d) => (d.data as { code: string }).code)).toEqual([
      "api_retry",
      "rate_limited",
      "rate_limit_warning",
      "auth_required",
      "context_compaction_failed",
    ]);
    expect(out.at(-1)?.data).toMatchObject({ params: { error: "too long" } });
  });

  it("passes a warning's other limit windows on, hidden, beside the notice", () => {
    const out = valid(
      translator().translate({
        ...base,
        type: "rate_limit_event",
        rate_limit_info: {
          status: "allowed_warning",
          rateLimitType: "seven_day",
          surpassedThreshold: 0.75,
          unifiedWindows: {
            seven_day: { status: "allowed_warning", utilization: 0.8 },
            seven_day_overage_included: {
              status: "allowed",
              utilization: 0.97,
            },
          },
        } as never,
      }).drafts,
    );
    expect(out.map((d) => d.kind)).toEqual(["notice", "provider.passthrough"]);
    // The named window's own reading, not only the threshold it passed.
    expect(out[0].data).toMatchObject({ params: { utilization: "0.8" } });
    expect(out[1].data).toMatchObject({
      name: "rate_limit_event",
      display: "hidden",
      raw: {
        rate_limit_info: {
          unifiedWindows: { seven_day_overage_included: { utilization: 0.97 } },
        },
      },
    });
  });

  it("[docs only] a mode change the CLI reports becomes session.settings", () => {
    const tr = translator({ mode: "plan" });
    const out = valid(
      tr.translate({
        ...base,
        type: "system",
        subtype: "status",
        status: null,
        permissionMode: "auto",
      }).drafts,
    );
    expect(out).toEqual([{ kind: "session.settings", data: { mode: "auto" } }]);
    expect(
      tr.translate({
        ...base,
        type: "system",
        subtype: "status",
        status: "requesting",
      }).drafts,
    ).toEqual([]);
  });
});

describe("permission callback", () => {
  const req = (
    toolName: string,
    input: Record<string, unknown>,
    extra: Partial<ToolRequest> = {},
  ): ToolRequest => ({
    requestId: "req_9",
    toolName,
    input,
    toolUseID: "toolu_9",
    ...extra,
  });

  it("[docs only] allow once, allow for the session with the suggestions scoped to it, deny with a message", () => {
    const suggestions = [
      {
        type: "addRules" as const,
        rules: [{ toolName: "Bash", ruleContent: "go test:*" }],
        behavior: "allow" as const,
        destination: "localSettings" as const,
      },
    ];
    const r = req("Bash", { command: "go test ./..." }, { suggestions });
    expect(
      permissionResult(r, { requestId: "req_9", decision: "allow_once" }),
    ).toEqual({ behavior: "allow", updatedInput: r.input });
    expect(
      permissionResult(r, { requestId: "req_9", decision: "allow_always" }),
    ).toEqual({
      behavior: "allow",
      updatedInput: r.input,
      updatedPermissions: [{ ...suggestions[0], destination: "session" }],
    });
    expect(
      permissionResult(r, {
        requestId: "req_9",
        decision: "deny",
        message: "not now",
      }),
    ).toEqual({ behavior: "deny", message: "not now" });
    expect(
      permissionResult(r, { requestId: "req_9", decision: "deny" }),
    ).toEqual({ behavior: "deny", message: "The user denied this action." });
  });

  it("a request_secret call is a secret request, allowed once only", () => {
    const suggestions = [
      {
        type: "addRules" as const,
        rules: [{ toolName: "mcp__flow__request_secret" }],
        behavior: "allow" as const,
        destination: "localSettings" as const,
      },
    ];
    const input = { name: "GITHUB_TOKEN", purpose: "push the branch" };
    const r = req("mcp__flow__request_secret", input, { suggestions });
    const d = requestDraft(r, { cwd: CWD, mode: "auto" });
    expect(valid([d])[0].data).toMatchObject({
      tool: "mcp__flow__request_secret",
      kind: "secret",
      input,
      canAlwaysAllow: false,
    });
    expect(
      permissionResult(r, { requestId: "req_9", decision: "allow_always" }),
    ).toEqual({ behavior: "allow", updatedInput: input });
  });

  // Only the owner changes the mode: "allow always" never passes a setMode
  // on, whichever mode it names.
  it("drops setMode from what allow always keeps", () => {
    const rule = {
      type: "addRules" as const,
      rules: [{ toolName: "Edit" }],
      behavior: "allow" as const,
      destination: "localSettings" as const,
    };
    const r = req(
      "Edit",
      { file_path: `${CWD}/x.go` },
      {
        suggestions: [
          { type: "setMode", mode: "acceptEdits", destination: "session" },
          rule,
          { type: "setMode", mode: "auto", destination: "session" },
        ],
      },
    );
    expect(
      valid([requestDraft(r, { cwd: CWD, mode: "auto" })])[0].data,
    ).toMatchObject({ canAlwaysAllow: true });
    expect(
      permissionResult(r, { requestId: "req_9", decision: "allow_always" }),
    ).toEqual({
      behavior: "allow",
      updatedInput: r.input,
      updatedPermissions: [{ ...rule, destination: "session" }],
    });
  });

  it("[docs only] question answers keyed by question text, labels joined, free text", () => {
    const r = req("AskUserQuestion", {
      questions: [
        {
          question: "Which cache key?",
          header: "Cache",
          multiSelect: false,
          options: [
            { label: "SHA", description: "" },
            { label: "SHA + config", description: "" },
          ],
        },
        {
          question: "Which checks?",
          header: "Checks",
          multiSelect: true,
          options: [
            { label: "lint", description: "" },
            { label: "test", description: "" },
          ],
        },
      ],
    });
    const res = questionResult(r, {
      requestId: "req_9",
      answers: [
        { questionId: "q0", optionIds: ["o1"] },
        { questionId: "q1", optionIds: ["o0", "o1"], text: "and vet" },
      ],
    });
    expect(res).toEqual({
      behavior: "allow",
      updatedInput: {
        ...r.input,
        answers: {
          "Which cache key?": "SHA + config",
          "Which checks?": "lint, test, and vet",
        },
      },
    });
    const typed = questionResult(r, { requestId: "req_9", text: "skip both" });
    expect(typed).toMatchObject({
      updatedInput: {
        answers: {
          "Which cache key?": "skip both",
          "Which checks?": "skip both",
        },
      },
    });
  });

  it("[docs only] question declined denies without interrupt, wins over answers", () => {
    const r = req("AskUserQuestion", {
      questions: [
        {
          question: "Which cache key?",
          header: "Cache",
          multiSelect: false,
          options: [{ label: "SHA", description: "" }],
        },
      ],
    });
    const res = questionResult(r, {
      requestId: "req_9",
      declined: true,
      answers: [{ questionId: "q0", optionIds: ["o0"] }],
      text: "SHA",
    });
    expect(res).toMatchObject({ behavior: "deny" });
    expect(res).not.toHaveProperty("interrupt");
  });

  it("[docs only] plan approval sets the next mode for the session; rejection keeps planning", () => {
    const r = req("ExitPlanMode", { plan: "# Plan" });
    expect(
      planResult(r, {
        requestId: "req_9",
        decision: "approved",
        mode: "auto",
      }),
    ).toEqual({
      behavior: "allow",
      updatedInput: r.input,
      updatedPermissions: [
        { type: "setMode", mode: "auto", destination: "session" },
      ],
    });
    expect(
      planResult(r, {
        requestId: "req_9",
        decision: "rejected",
        feedback: "split step 2",
      }),
    ).toEqual({
      behavior: "deny",
      message: "The owner sent the plan back: split step 2",
    });
  });

  // Word for word adapterkit.PlanRejection (TestPlanRejection pins the Go side):
  // the agent hears a rejection the same whichever provider runs it, and the host
  // sends the Go one for a plan whose turn has ended.
  it("a plan sent back is told as adapterkit.PlanRejection words it", () => {
    const r = req("ExitPlanMode", { plan: "# Plan" });
    expect(planResult(r, { requestId: "req_9", decision: "rejected" })).toEqual(
      {
        behavior: "deny",
        message: "The owner wants you to keep planning.",
      },
    );
    expect(planRejection("split step 2")).toBe(
      "The owner sent the plan back: split step 2",
    );
  });

  // Word for word adapterkit.QuestionDeclined (TestQuestionDeclined pins the Go
  // side): the host's late decline is told from an answer by this text alone.
  it("the late decline is adapterkit.QuestionDeclined", () => {
    expect(LATE_DECLINED).toBe(
      "The owner declined to answer your question. Go on with your best judgement.",
    );
  });

  it("a plan approved in plan (a cap of plan) keeps the agent planning", () => {
    const r = req("ExitPlanMode", { plan: "# Plan" });
    expect(
      planResult(r, { requestId: "req_9", decision: "approved", mode: "plan" }),
    ).toMatchObject({ behavior: "deny" });
  });

  it("[docs only] a plan without a plan field is read from the plan file the input names", () => {
    const dir = mkdtempSync(join(tmpdir(), "flow-sidecar-"));
    const file = join(dir, "plan.md");
    writeFileSync(file, "# From the file");
    expect(planText({ planFilePath: file })).toBe("# From the file");
    expect(planText({})).toBe("");
  });
});

describe("size limits", () => {
  it("cuts long tool output to head and tail within 16 KiB", () => {
    const tr = translator();
    const text = "a".repeat(20_000) + "ü".repeat(10_000) + "z".repeat(20_000);
    const d = valid(tr.translate(toolResult("toolu_L", text), turn()).drafts)[0]
      .data as { output: string; outputTruncated: boolean };
    expect(d.outputTruncated).toBe(true);
    expect(byteLength(d.output)).toBeLessThanOrEqual(CAP);
    expect(d.output.startsWith("aaa")).toBe(true);
    expect(d.output.endsWith("zzz")).toBe(true);
  });

  it("shortens a tool input past the line limit as the first part of its JSON", () => {
    const tr = translator();
    const [big] = tr.translate(
      assistant("msg_Z", [
        {
          type: "tool_use",
          id: "toolu_Z",
          name: "Write",
          input: { file_path: "/a", content: "<x>".repeat(1_000_000) },
        },
      ]),
    ).drafts;
    const line = fitDraft(big) ?? "";
    expect(goSize(line)).toBeLessThanOrEqual(LINE_BUDGET);
    const d = JSON.parse(line) as EventDraft;
    expect(draftErrors(d)).toEqual([]);
    const data = d.data as {
      input: string;
      inputTruncated: boolean;
      toolId: string;
    };
    expect(data).toMatchObject({ toolId: "toolu_Z", inputTruncated: true });
    expect(data.input.startsWith('{"file_path":"/a"')).toBe(true);
  });

  it("a request is never swapped for a notice; a notice keeps the command id", () => {
    const many = Array.from({ length: 200_000 }, (_, i) => `k${i}`);
    expect(
      fitDraft({
        kind: "permission.requested",
        data: {
          requestId: "r",
          tool: "X",
          kind: "other",
          mode: "auto",
          canAlwaysAllow: false,
          input: many,
        },
      }),
    ).toBeUndefined();
    const n = JSON.parse(
      fitDraft({
        kind: "todo.updated",
        cmd: "c-1",
        data: { items: many.map((text) => ({ text, status: "pending" })) },
      }) ?? "",
    ) as EventDraft;
    expect(n).toMatchObject({
      kind: "notice",
      cmd: "c-1",
      data: { code: "draft_too_large" },
    });
  });
});

describe("a turn's work", () => {
  const LANES = [
    "inputTokens",
    "outputTokens",
    "cacheReadTokens",
    "cacheWriteTokens",
    "cacheWrite1hTokens",
  ] as const;

  function setup() {
    const clock = { now: 0 };
    const tr = translator({ now: () => clock.now });
    const send = (m: SDKMessage, t = turn()) =>
      valid(tr.translate(m, t).drafts);
    return {
      clock,
      tr,
      send,
      // end is the work of a turn ended by the result.
      end: (over: Record<string, unknown> = {}) => {
        const last = send(result(over)).at(-1);
        expect(last?.kind).toBe("turn.ended");
        return (last!.data as TurnEnded).work;
      },
    };
  }

  function call(
    id: string,
    usage: Record<string, unknown>,
    opts: { model?: string; parent?: string; content?: unknown[] } = {},
  ): SDKAssistantMessage {
    const m = assistant(
      id,
      opts.content ?? [{ type: "text", text: "x" }],
      opts.parent ?? null,
    );
    Object.assign(m.message, { model: opts.model ?? "opus", usage });
    return m;
  }

  const tool = (id: string, name: string) => ({
    type: "tool_use",
    id,
    name,
    input: {},
  });

  const task = (
    subtype: string,
    id: string,
    over: Record<string, unknown> = {},
  ) =>
    ({
      type: "system",
      subtype,
      task_id: id,
      description: "d",
      uuid: U,
      session_id: SID,
      ...over,
    }) as unknown as SDKMessage;

  const fork = (id: string, toolId?: string) =>
    task("task_started", id, {
      tool_use_id: toolId,
      task_type: "local_agent",
      skip_transcript: true,
    });

  const at = (ms: number) => new Date(ms).toISOString();
  const none = {
    inputTokens: 0,
    outputTokens: 0,
    cacheReadTokens: 0,
    cacheWriteTokens: 0,
  };

  const sums = (work: TurnEnded["work"]) =>
    LANES.map((k) => (work ?? []).reduce((n, e) => n + (e[k] ?? 0), 0));

  it("counts a message once, whatever the number of its frames", () => {
    const s = setup();
    const usage = {
      input_tokens: 10,
      output_tokens: 5,
      cache_read_input_tokens: 300,
      cache_creation_input_tokens: 40,
      cache_creation: { ephemeral_1h_input_tokens: 30 },
    };
    for (const now of [1000, 2000, 3000]) {
      s.clock.now = now;
      s.send(call("msg_1", usage));
    }
    expect(s.end()).toEqual([
      {
        at: at(1000),
        model: "opus",
        inputTokens: 10,
        outputTokens: 5,
        cacheReadTokens: 300,
        cacheWriteTokens: 40,
        cacheWrite1hTokens: 30,
      },
    ]);
  });

  it("keeps the highest value any frame showed", () => {
    const s = setup();
    const start = (id: string) =>
      stream({
        type: "message_start",
        message: {
          id,
          model: "opus",
          usage: { input_tokens: 10, output_tokens: 8 },
        },
      });
    const delta = (n: number) =>
      stream({ type: "message_delta", usage: { output_tokens: n } });
    s.clock.now = 500;
    s.send(start("msg_1"));
    s.clock.now = 900;
    s.send(call("msg_1", { input_tokens: 10, output_tokens: 8 }));
    s.send(delta(70));
    s.send(stream({ type: "message_stop" }));
    s.send(start("msg_2"));
    s.send(delta(3));
    expect(s.end()).toMatchObject([
      { at: at(500), inputTokens: 10, outputTokens: 70 },
      { at: at(900), inputTokens: 10, outputTokens: 8 },
    ]);
  });

  it("leaves out messages without a model call or tokens, and an empty list", () => {
    const s = setup();
    s.send(call("msg_1", { input_tokens: 5 }, { model: "<synthetic>" }));
    s.send(call("msg_2", {}));
    s.send(assistant("msg_3", [{ type: "text", text: "x" }]));
    expect(s.end()).toBeUndefined();
  });

  it("main thread calls stay apart; a subagent's and its nested agent's add up per model", () => {
    const s = setup();
    const steps: SDKMessage[] = [
      call(
        "msg_1",
        { input_tokens: 1 },
        { content: [tool("toolu_A", "Agent")] },
      ),
      call(
        "msg_2",
        { input_tokens: 10, output_tokens: 1 },
        { parent: "toolu_A", model: "sonnet" },
      ),
      call(
        "msg_3",
        { input_tokens: 20, output_tokens: 2 },
        {
          parent: "toolu_A",
          model: "sonnet",
          content: [tool("toolu_N", "Agent")],
        },
      ),
      call(
        "msg_4",
        { input_tokens: 40, output_tokens: 4 },
        { parent: "toolu_N", model: "sonnet" },
      ),
      call(
        "msg_5",
        { input_tokens: 80, output_tokens: 8 },
        { parent: "toolu_N", model: "haiku" },
      ),
      toolResult("toolu_A", "done"),
      call("msg_6", { input_tokens: 2 }),
    ];
    steps.forEach((m, i) => {
      s.clock.now = (i + 1) * 1000;
      s.send(m);
    });
    expect(s.end()).toEqual([
      { ...none, at: at(1000), model: "opus", inputTokens: 1 },
      {
        ...none,
        at: at(2000),
        model: "sonnet",
        parentTool: "toolu_A",
        inputTokens: 70,
        outputTokens: 7,
      },
      {
        ...none,
        at: at(5000),
        model: "haiku",
        parentTool: "toolu_A",
        inputTokens: 80,
        outputTokens: 8,
      },
      { ...none, at: at(7000), model: "opus", inputTokens: 2 },
    ]);
  });

  it("a forked skill is an entry with its run time on its caller's model", () => {
    const s = setup();
    s.send(
      call(
        "msg_1",
        {},
        { content: [tool("toolu_A", "Agent"), tool("toolu_M", "Skill")] },
      ),
    );
    s.send(
      call(
        "msg_2",
        {},
        {
          parent: "toolu_A",
          model: "sonnet",
          content: [tool("toolu_S", "Skill")],
        },
      ),
    );
    s.clock.now = 1000;
    s.send(fork("t_sub", "toolu_S"));
    s.clock.now = 2000;
    s.send(fork("t_main", "toolu_M"));
    s.clock.now = 3000;
    s.send(fork("t_open", "toolu_M"));
    // A subagent's calls do arrive: it is no unseen task.
    s.send(
      task("task_started", "t_seen", {
        tool_use_id: "toolu_A",
        task_type: "local_agent",
      }),
    );
    s.clock.now = 6000;
    s.send(task("task_updated", "t_sub", { patch: { status: "running" } }));
    s.clock.now = 7000;
    s.send(task("task_updated", "t_sub", { patch: { status: "completed" } }));
    s.clock.now = 9000;
    for (const id of ["t_sub", "t_main"]) {
      s.send(
        task("task_notification", id, {
          status: "completed",
          summary: "",
          output_file: "",
        }),
      );
    }
    s.clock.now = 10000;
    expect(s.end()).toEqual([
      {
        ...none,
        at: at(1000),
        model: "sonnet",
        parentTool: "toolu_A",
        unseenMs: 6000,
      },
      { ...none, at: at(2000), model: "opus", unseenMs: 7000 },
      { ...none, at: at(3000), model: "opus", unseenMs: 7000 },
    ]);
    expect(s.end()).toBeUndefined();
  });

  it("a forked skill whose call is unknown takes the last call's model, else is left out", () => {
    const s = setup();
    s.send(fork("t_1"));
    s.send(call("msg_1", { input_tokens: 1 }, { model: "sonnet" }));
    s.send(call("msg_2", { input_tokens: 1 }));
    s.send(fork("t_2"));
    s.tr.endQuery();
    s.clock.now = 5000;
    expect(s.end()?.filter((e) => e.unseenMs !== undefined)).toEqual([
      { ...none, at: at(0), model: "opus", unseenMs: 1 },
    ]);
  });

  it("a result that ends no turn, or a zeroed one, keeps the calls for the next turn end", () => {
    const s = setup();
    s.send(call("msg_1", { input_tokens: 1 }));
    const foreign = s.tr.translate(
      result({ user_message_uuid: "22222222-2222-4222-8222-222222222222" }),
      turn(),
    );
    expect(foreign.endsTurn).toBe(false);
    s.send(call("msg_2", { input_tokens: 2 }));
    expect(
      s.end({
        subtype: "error_during_execution",
        is_error: true,
        errors: [],
        total_cost_usd: 0,
      }),
    ).toBeUndefined();
    s.send(call("msg_3", { input_tokens: 4 }));
    const own = { user_message_uuid: U };
    expect(s.end(own)?.map((e) => e.inputTokens)).toEqual([1, 2, 4]);
    // A late frame of a reported call does not count it again.
    s.send(call("msg_3", { input_tokens: 4 }));
    s.send(call("msg_4", { input_tokens: 8 }));
    expect(s.end(own)?.map((e) => e.inputTokens)).toEqual([8]);
  });

  it.each([MAX_CALLS + 300])(
    "%i calls of alternating agents and models fit the cap with every token",
    (n) => {
      const s = setup();
      const want = [0, 0, 0, 0, 0];
      for (let i = 0; i < n; i++) {
        s.clock.now = i;
        const lanes = [i + 1, 2 * i, 3 * i, 5 * i, 4 * i];
        lanes.forEach((v, k) => (want[k] += v));
        s.send(
          call(
            `msg_${i}`,
            {
              input_tokens: lanes[0],
              output_tokens: lanes[1],
              cache_read_input_tokens: lanes[2],
              cache_creation_input_tokens: lanes[3],
              cache_creation: { ephemeral_1h_input_tokens: lanes[4] },
            },
            {
              model: i % 2 === 0 ? "opus" : "sonnet",
              ...(i % 100 === 50 && { parent: "toolu_A" }),
            },
          ),
        );
      }
      const work = s.end();
      expect(work?.length).toBeLessThanOrEqual(MAX_WORK);
      expect(sums(work)).toEqual(want);
      expect(work?.[0].at).toBe(at(0));
    },
  );

  // Two models by turns: no entry has a neighbour of its own model.
  it.each([
    { n: 1200, models: ["opus"], most: 4 },
    { n: MAX_CALLS * 3, models: ["opus", "sonnet"], most: 32 },
  ])(
    "$n calls on $models.length models merge evenly over the turn",
    ({ n, models, most }) => {
      const s = setup();
      for (let i = 0; i < n; i++) {
        s.clock.now = i;
        const model = models[i % models.length];
        s.send(
          call(`msg_${i}`, { input_tokens: 1, output_tokens: 2 }, { model }),
        );
      }
      const work = s.end() ?? [];
      expect(work.length).toBeLessThanOrEqual(MAX_WORK);
      expect(sums(work)).toEqual([n, 2 * n, 0, 0, 0]);
      expect(Math.max(...work.map((e) => e.inputTokens))).toBeLessThanOrEqual(
        most,
      );
      // A call a millisecond: no stretch of the turn is without an entry.
      const times = [...work.map((e) => Date.parse(e.at)), n];
      expect(times[0]).toBe(0);
      const gaps = times.slice(1).map((t, i) => t - times[i]);
      expect(Math.min(...gaps)).toBeGreaterThan(0);
      expect(Math.max(...gaps)).toBeLessThanOrEqual(most * models.length);
    },
  );

  it("past the cap only the oldest neighbours of one model merge", () => {
    const s = setup();
    for (let i = 0; i < MAX_WORK + 1; i++) {
      s.clock.now = i;
      s.send(
        call(
          `msg_${i}`,
          { input_tokens: i + 1 },
          { model: i === 0 ? "sonnet" : "opus" },
        ),
      );
    }
    const work = s.end();
    expect(work).toHaveLength(MAX_WORK);
    expect(work?.slice(0, 3)).toMatchObject([
      { at: at(0), model: "sonnet", inputTokens: 1 },
      { at: at(1), model: "opus", inputTokens: 5 },
      { at: at(3), model: "opus", inputTokens: 4 },
    ]);
  });

  describe("while it runs", () => {
    // works are the lists of the drafts' turn.work.
    const works = (drafts: EventDraft[]) =>
      drafts
        .filter((d) => d.kind === "turn.work")
        .map((d) => (d.data as TurnWorkAdded).work);
    const flush = (s: ReturnType<typeof setup>) => {
      const d = s.tr.workAdded();
      return d === undefined ? undefined : works(valid([d]))[0];
    };
    const start = (id: string, usage: Record<string, unknown>) =>
      stream({ type: "message_start", message: { id, model: "opus", usage } });
    const delta = (n: number) =>
      stream({ type: "message_delta", usage: { output_tokens: n } });
    const stop = stream({ type: "message_stop" });
    // perKey adds up the lanes per (parentTool, model).
    const perKey = (work: TurnEnded["work"]) => {
      const out: Record<string, number[]> = {};
      for (const e of work ?? []) {
        const key = `${e.parentTool ?? ""}/${e.model}`;
        const had = out[key] ?? LANES.map(() => 0);
        out[key] = LANES.map((k, i) => had[i] + (e[k] ?? 0));
      }
      return out;
    };

    it("a complete main thread call is in exactly one turn.work, right after the tool's end, and in turn.ended", () => {
      const s = setup();
      s.send(
        call(
          "msg_1",
          { input_tokens: 10, output_tokens: 5 },
          { content: [tool("toolu_1", "Read"), tool("toolu_2", "Read")] },
        ),
      );
      const first = s.send(toolResult("toolu_1", "a"));
      expect(first.map((d) => d.kind)).toEqual(["tool.finished", "turn.work"]);
      const entry = {
        ...none,
        at: at(0),
        model: "opus",
        inputTokens: 10,
        outputTokens: 5,
      };
      expect(works(first)).toEqual([[entry]]);
      expect(works(s.send(toolResult("toolu_2", "b")))).toEqual([]);
      expect(flush(s)).toBeUndefined();
      expect(s.end()).toEqual([entry]);
    });

    it("a subagent's entry carries only its growth, and the sums meet turn.ended's", () => {
      const s = setup();
      const sub = (id: string, n: number, model = "sonnet") =>
        s.send(
          call(
            id,
            { input_tokens: n, output_tokens: 2 * n },
            { parent: "toolu_A", model },
          ),
        );
      const all: TurnWork[] = [];
      s.send(
        call(
          "msg_1",
          { input_tokens: 1 },
          { content: [tool("toolu_A", "Agent")] },
        ),
      );
      s.clock.now = 1000;
      sub("msg_2", 10);
      const one = flush(s) ?? [];
      all.push(...one);
      expect(one).toMatchObject([
        { model: "opus", inputTokens: 1 },
        { at: at(1000), parentTool: "toolu_A", inputTokens: 10 },
      ]);
      s.clock.now = 2000;
      sub("msg_2", 15); // a late frame raises it
      sub("msg_3", 20);
      sub("msg_4", 7, "haiku");
      // A nested tool's end reports nothing.
      s.send(
        call(
          "msg_5",
          { input_tokens: 3 },
          {
            parent: "toolu_A",
            model: "haiku",
            content: [tool("toolu_N", "Read")],
          },
        ),
      );
      expect(works(s.send(toolResult("toolu_N", "x")))).toEqual([]);
      const two = works(s.send(toolResult("toolu_A", "done")))[0];
      all.push(...two);
      expect(two).toEqual([
        {
          ...none,
          at: at(1000),
          model: "sonnet",
          parentTool: "toolu_A",
          inputTokens: 25,
          outputTokens: 50,
        },
        {
          ...none,
          at: at(2000),
          model: "haiku",
          parentTool: "toolu_A",
          inputTokens: 10,
          outputTokens: 14,
        },
      ]);
      expect(flush(s)).toBeUndefined();
      expect(perKey(all)).toEqual(perKey(s.end()));
    });

    it("a streaming call waits for its end; a broken off one for the next call", () => {
      const s = setup();
      s.send(start("msg_1", { input_tokens: 10, output_tokens: 1 }));
      s.send(
        call(
          "msg_1",
          { input_tokens: 10, output_tokens: 1 },
          { content: [tool("toolu_1", "Read")] },
        ),
      );
      // A tool may end while its message still streams.
      expect(works(s.send(toolResult("toolu_1", "x")))).toEqual([]);
      s.send(delta(70));
      expect(flush(s)).toBeUndefined();
      s.send(stop);
      expect(flush(s)).toMatchObject([{ inputTokens: 10, outputTokens: 70 }]);
      s.send(start("msg_2", { input_tokens: 20 }));
      expect(flush(s)).toBeUndefined();
      s.send(start("msg_3", { input_tokens: 40 }));
      expect(flush(s)).toMatchObject([{ inputTokens: 20 }]);
      expect(s.end()?.map((e) => e.inputTokens)).toEqual([10, 20, 40]);
    });

    it("a late frame of a reported call shows only in turn.ended", () => {
      const s = setup();
      s.send(call("msg_1", { output_tokens: 5 }));
      expect(flush(s)).toMatchObject([{ outputTokens: 5 }]);
      s.send(call("msg_1", { output_tokens: 9 }));
      expect(flush(s)).toBeUndefined();
      expect(s.end()).toMatchObject([{ outputTokens: 9 }]);
    });

    it("a forked skill waits for turn.ended", () => {
      const s = setup();
      s.send(call("msg_1", {}, { content: [tool("toolu_S", "Skill")] }));
      s.send(fork("t_1", "toolu_S"));
      s.send(fork("t_2", "toolu_S"));
      s.clock.now = 4000;
      s.send(task("task_updated", "t_1", { patch: { status: "completed" } }));
      expect(works(s.send(toolResult("toolu_S", "x")))).toEqual([]);
      expect(flush(s)).toBeUndefined();
      s.clock.now = 5000;
      expect(s.end()?.map((e) => e.unseenMs)).toEqual([4000, 5000]);
    });

    it("none goes out with the turn's result, one with the end of a lost turn's tools", () => {
      const zero = {
        subtype: "error_during_execution",
        is_error: true,
        errors: [],
        total_cost_usd: 0,
      };
      for (const over of [{}, zero]) {
        const s = setup();
        s.send(
          call(
            "msg_1",
            { input_tokens: 1 },
            { content: [tool("toolu_1", "Bash")] },
          ),
        );
        expect(s.send(result(over)).map((d) => d.kind)).toEqual([
          "tool.finished",
          "turn.ended",
        ]);
      }
      const s = setup();
      s.send(
        call(
          "msg_1",
          { input_tokens: 1 },
          { content: [tool("toolu_1", "Bash")] },
        ),
      );
      expect(valid(s.tr.closeOpenTools()).map((d) => d.kind)).toEqual([
        "tool.finished",
        "turn.work",
      ]);
    });

    it("a tool that ends with no turn open keeps the work for the next one", () => {
      const s = setup();
      s.send(
        call(
          "msg_1",
          { input_tokens: 1 },
          { content: [tool("toolu_1", "Bash")] },
        ),
      );
      const { drafts } = s.tr.translate(toolResult("toolu_1", "x"));
      expect(works(drafts)).toEqual([]);
      expect(flush(s)).toMatchObject([{ inputTokens: 1 }]);
    });

    it("the next turn starts clean", () => {
      const s = setup();
      const sub = (id: string, n: number) =>
        s.send(call(id, { input_tokens: n }, { parent: "toolu_A" }));
      s.send(call("msg_1", { input_tokens: 1 }));
      sub("msg_2", 10);
      expect(flush(s)).toHaveLength(2);
      s.send(call("msg_3", { input_tokens: 2 })); // never reported
      expect(sums(s.end())[0]).toBe(13);
      expect(flush(s)).toBeUndefined();
      // The same subagent goes on in the background: less than before counts.
      sub("msg_4", 4);
      s.send(call("msg_5", { input_tokens: 8 }));
      expect(flush(s)).toMatchObject([
        { inputTokens: 8 },
        { parentTool: "toolu_A", inputTokens: 4 },
      ]);
      expect(sums(s.end())[0]).toBe(12);
    });

    it("calls folded past the cap are reported once and stay in turn.ended", () => {
      const s = setup();
      const n = MAX_CALLS * 2;
      let got = 0;
      for (let i = 0; i < n; i++) {
        s.clock.now = i;
        s.send(
          call(
            `msg_${i}`,
            { input_tokens: 1 },
            i % 10 === 5 ? { parent: "toolu_A" } : {},
          ),
        );
        // The first ones are reported before they fold, the rest after.
        if (i !== 99 && i !== n - 1) continue;
        const work = flush(s);
        expect(work?.length).toBeLessThanOrEqual(MAX_WORK);
        got += sums(work)[0];
        expect(got).toBe(i + 1);
      }
      expect(sums(s.end())[0]).toBe(n);
    });
  });
});

describe("which turn a result belongs to", () => {
  const echoed = (uuid: string, over: Record<string, unknown> = {}) =>
    result({ user_message_uuid: uuid, user_message_uuids: [uuid], ...over });
  const zeroed = {
    subtype: "error_during_execution",
    is_error: true,
    errors: [],
    total_cost_usd: 0,
  };

  it("a zeroed error result moves no totals; the next turn's cost is its own", () => {
    const tr = translator();
    tr.translate(echoed(U, { total_cost_usd: 0.5 }), turn());
    const crash = tr.translate(echoed(U, zeroed), turn()).drafts;
    expect(crash.at(-1)?.data).not.toHaveProperty("costUsd");
    const next = tr.translate(
      echoed(U, { total_cost_usd: 0.6 }),
      turn(),
    ).drafts;
    expect(next.at(-1)?.data).toMatchObject({ costUsd: 0.1 });
  });

  it("a foreign result moves no totals; its spend lands in the next turn that ends", () => {
    const tr = translator();
    tr.translate(echoed(U, { total_cost_usd: 0.5 }), turn());
    const foreign = tr.translate(
      echoed("22222222-2222-4222-8222-222222222222", { total_cost_usd: 0.7 }),
      turn(),
    );
    expect(foreign.endsTurn).toBe(false);
    expect(
      tr.translate(echoed(U, { total_cost_usd: 0.8 }), turn()).drafts.at(-1)
        ?.data,
    ).toMatchObject({
      costUsd: 0.3,
    });
  });

  it("once the CLI stamps frames, an unstamped result is foreign unless zeroed", () => {
    const tr = translator();
    tr.translate({
      ...assistant("msg_s", [{ type: "text", text: "x" }]),
      user_message_uuid: U,
    });
    expect(tr.translate(result(), turn()).endsTurn).toBe(false);
    expect(tr.translate(result(zeroed), turn()).endsTurn).toBe(true);
    // A CLI that never stamps: the unstamped result is the running turn's.
    expect(translator().translate(result(), turn()).endsTurn).toBe(true);
  });

  it("an unstamped result of a task notification's run never ends the owner's turn", () => {
    const notice = { origin: { kind: "task-notification" } };
    // Measured (Claude Code 2.1.341): no stamp, num_turns 0, zero usage.
    const early = translator().translate(
      result({ ...notice, total_cost_usd: 0, num_turns: 0 }),
      turn(),
    );
    expect(early.endsTurn).toBe(false);
    expect(early.drafts.map((d) => d.kind)).toEqual(["provider.passthrough"]);
    // Zeroed too: it is the notification run's error, not the owner's.
    expect(
      translator().translate(result({ ...notice, ...zeroed }), turn()).endsTurn,
    ).toBe(false);
    // One stamped with the turn's message is its own, whatever its origin.
    expect(translator().translate(echoed(U, notice), turn()).endsTurn).toBe(
      true,
    );
  });

  it("two streams at once keep their own message ids", () => {
    const tr = translator();
    const ev = (parent: string | null, event: unknown) => ({
      ...stream(event),
      parent_tool_use_id: parent,
    });
    tr.translate(
      ev(null, { type: "message_start", message: { id: "msg_main" } }),
    );
    tr.translate(
      ev("toolu_A", { type: "message_start", message: { id: "msg_sub" } }),
    );
    const sub = tr.translate(
      ev("toolu_A", {
        type: "content_block_delta",
        index: 0,
        delta: { type: "text_delta", text: "s" },
      }),
    ).drafts[0];
    tr.translate(ev("toolu_A", { type: "message_stop" }));
    const main = tr.translate(
      ev(null, {
        type: "content_block_delta",
        index: 2,
        delta: { type: "text_delta", text: "m" },
      }),
    ).drafts[0];
    expect(sub.data).toMatchObject({ blockId: "msg_sub:0" });
    expect(main.data).toMatchObject({ blockId: "msg_main:2" });
  });
});

describe("turns Claude Code begins itself", () => {
  const status = (
    s: string | null,
    over: Record<string, unknown> = {},
  ): SDKMessage =>
    ({
      type: "system",
      subtype: "status",
      status: s,
      uuid: U,
      session_id: SID,
      ...over,
    }) as unknown as SDKMessage;
  // stamped is a frame that shows the CLI stamps its frames.
  const stamped = (tr: Translator) =>
    tr.translate(status("requesting", { user_message_uuids: [U] }), turn());
  // init is the frame Claude Code sends right before the status of a turn it
  // begins itself.
  const init = (tr: Translator) =>
    tr.translate({
      type: "system",
      subtype: "init",
      model: "claude-opus-5-5",
      permissionMode: "default",
      cwd: "/w",
      uuid: U,
      session_id: SID,
    } as unknown as SDKMessage);

  it("only a request status that names no message, after an init, once the CLI stamps, is one", () => {
    const tr = translator();
    expect(tr.selfStarted(status("requesting"))).toBe(false);
    stamped(tr);
    // A stray status, no init before it: it would open a turn nothing ends.
    expect(tr.selfStarted(status("requesting"))).toBe(false);
    init(tr);
    expect(tr.selfStarted(status("requesting"))).toBe(true);
    expect(
      tr.selfStarted(status("requesting", { user_message_uuids: [U] })),
    ).toBe(false);
    expect(tr.selfStarted(status("compacting"))).toBe(false);
    // The result closes what the init began: a status after it is stray.
    tr.translate(result({ user_message_uuids: [U] }), turn());
    expect(tr.selfStarted(status("requesting"))).toBe(false);
  });
});

describe("passed-through messages", () => {
  const base = { uuid: U, session_id: SID };

  it("carry no image bytes: a replay with an image after its turn ended", () => {
    const png = Buffer.from([0x89, 0x50, 0x4e, 0x47, 0x0d, 0x0a, 0x1a, 0x0a]);
    const data = png.toString("base64");
    const replay = {
      ...base,
      type: "user",
      parent_tool_use_id: null,
      isReplay: true,
      message: {
        role: "user",
        content: [
          {
            type: "image",
            source: { type: "base64", media_type: "image/png", data },
          },
          { type: "text", text: "look" },
        ],
      },
    } as unknown as SDKMessage;
    const drafts = valid(translator().translate(replay, undefined).drafts);
    expect(drafts).toHaveLength(1);
    expect(drafts[0].kind).toBe("provider.passthrough");
    expect(JSON.stringify(drafts[0])).not.toContain(data);
    const raw = (drafts[0].data as { raw: SDKUserMessage }).raw;
    expect(raw.message.content).toEqual([
      {
        type: "image",
        source: {
          type: "base64",
          media_type: "image/png",
          data: IMAGE_DATA_OMITTED,
          bytes: png.length,
        },
      },
      { type: "text", text: "look" },
    ]);
  });

  it("carry no document bytes: a replay with a PDF after its turn ended", () => {
    const pdf = Buffer.from("%PDF-1.4\n1 0 obj\n");
    const data = pdf.toString("base64");
    const replay = {
      ...base,
      type: "user",
      parent_tool_use_id: null,
      isReplay: true,
      message: {
        role: "user",
        content: [
          {
            type: "document",
            source: { type: "base64", media_type: "application/pdf", data },
            title: "spec.pdf",
          },
          { type: "text", text: "look" },
        ],
      },
    } as unknown as SDKMessage;
    const drafts = valid(translator().translate(replay, undefined).drafts);
    expect(drafts).toHaveLength(1);
    expect(drafts[0].kind).toBe("provider.passthrough");
    // The base64 is not in the emitted event, the user's text is.
    expect(JSON.stringify(drafts[0])).not.toContain(data);
    expect(JSON.stringify(drafts[0])).toContain("look");
    const raw = (drafts[0].data as { raw: SDKUserMessage }).raw;
    expect(raw.message.content).toEqual([
      {
        type: "document",
        source: {
          type: "base64",
          media_type: "application/pdf",
          data: DOCUMENT_DATA_OMITTED,
          bytes: pdf.length,
        },
        title: "spec.pdf",
      },
      { type: "text", text: "look" },
    ]);
  });

  const MARKER = "[Request interrupted by user]";
  const user = (content: unknown) => ({
    ...base,
    type: "user",
    parent_tool_use_id: null,
    message: { role: "user", content },
  });
  it.each([
    [
      "a queued command's lifecycle",
      { type: "command_lifecycle", command_uuid: U, state: "started" },
      "provider.passthrough",
      "hidden",
    ],
    [
      "system/permission_denied",
      { ...base, type: "system", subtype: "permission_denied" },
      "provider.passthrough",
      "hidden",
    ],
    [
      "a user message that is only the interrupt marker",
      user(MARKER),
      "provider.passthrough",
      "hidden",
    ],
    [
      "a user message with more than the marker",
      user(`${MARKER} and more`),
      "provider.passthrough",
      "row",
    ],
  ])("shows %s", (_, m, kind, display) => {
    const out = valid(
      translator().translate({ ...base, ...m } as SDKMessage).drafts,
    );
    expect(
      out.map((d) => [d.kind, (d.data as { display?: string }).display]),
    ).toEqual([[kind, display]]);
  });

  it("logs one thinking estimate per phase and turn", () => {
    const estimate = (n: number) =>
      ({
        ...base,
        type: "system",
        subtype: "thinking_tokens",
        estimated_tokens: n,
      }) as unknown as SDKMessage;
    const t = translator();
    const kinds = (m: SDKMessage, of: Turn) =>
      valid(t.translate(m, of).drafts).map((d) => d.kind);
    const a = turn();
    expect(kinds(estimate(2), a)).toEqual(["provider.passthrough"]);
    expect(kinds(estimate(5), a)).toEqual([]);
    // The agent did something else: a new phase.
    expect(
      kinds(assistant("msg_A", [{ type: "text", text: "hi" }]), a),
    ).toContain("assistant.text");
    expect(kinds(estimate(3), a)).toEqual(["provider.passthrough"]);
    expect(kinds(estimate(2), turn())).toEqual(["provider.passthrough"]);
  });
});

describe("context window", () => {
  function answer(
    id: string,
    usage: Record<string, number>,
  ): SDKAssistantMessage {
    const m = assistant(id, [{ type: "text", text: "Hi." }]);
    (m.message as unknown as { usage: unknown }).usage = usage;
    return m;
  }

  function compacted(post: number): SDKMessage {
    return {
      uuid: U,
      session_id: SID,
      type: "system",
      subtype: "compact_boundary",
      compact_metadata: {
        trigger: "auto",
        pre_tokens: 360000,
        post_tokens: post,
      },
    } as unknown as SDKMessage;
  }

  it("a main-thread answer reports its input as the last draft", () => {
    const tr = translator();
    const out = valid(
      tr.translate(
        answer("msg_1", {
          input_tokens: 10,
          cache_creation_input_tokens: 200,
          cache_read_input_tokens: 3000,
          output_tokens: 50,
        }),
        turn(),
      ).drafts,
    );
    expect(out).toEqual([
      { kind: "assistant.text", data: { blockId: "msg_1:0", text: "Hi." } },
      { kind: "context.updated", data: { tokens: 3210 } },
    ]);
  });

  it("a compaction reports the size after it, and turn.ended the last value", () => {
    const tr = translator({ contextLimit: () => 400000 });
    const bare = valid(tr.translate(result(), turn()).drafts).at(-1);
    expect(bare?.data).not.toHaveProperty("context");
    tr.translate(answer("msg_1", { input_tokens: 100 }), turn());
    const out = valid(tr.translate(compacted(50), turn()).drafts);
    expect(out).toEqual([
      expect.objectContaining({ kind: "notice" }),
      { kind: "context.updated", data: { tokens: 50, limit: 400000 } },
    ]);
    tr.endQuery();
    const ended = valid(tr.translate(result(), turn()).drafts).at(-1);
    expect(ended?.kind).toBe("turn.ended");
    expect((ended!.data as { context?: unknown }).context).toEqual({
      tokens: 50,
      limit: 400000,
    });
  });
});
