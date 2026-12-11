// Mapping tests: SDK messages and callbacks in, Flow drafts out. Every
// mapping here rests on the SDK's documentation and its type definitions;
// a test named "[docs only]" still needs a recorded real session to confirm
// the SDK actually sends that shape (contract tests replace the synthetic
// fixtures with recordings).

import { mkdtempSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";

import type {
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
  ToolStarted,
  TurnEnded,
} from "./contract/events.gen.js";
import {
  CAP,
  LINE_BUDGET,
  byteLength,
  cutThinking,
  fitDraft,
  goSize,
} from "./limits.js";
import {
  permissionResult,
  planResult,
  planText,
  questionResult,
  requestDraft,
  type ToolRequest,
} from "./requests.js";
import { draftErrors, fixtureLines } from "./testing/schema.js";
import { displayPath, toolKind } from "./tools.js";
import {
  IMAGE_DATA_OMITTED,
  Translator,
  withoutImageData,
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
  opts: { isError?: boolean; structured?: unknown; parent?: string } = {},
): SDKUserMessage {
  const m: SDKUserMessage = {
    type: "user",
    uuid: U,
    session_id: SID,
    parent_tool_use_id: opts.parent ?? null,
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
        if (c.in.type === "stream_event") tr.seedStreamMessage("msg_01");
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

  it("a long thinking block is cut and flagged", () => {
    const long = "x".repeat(3000);
    const out = valid(
      translator().translate(
        assistant("msg_A", [{ type: "thinking", thinking: long }]),
      ).drafts,
    );
    expect(out).toEqual([
      {
        kind: "assistant.thinking",
        data: {
          blockId: "msg_A:0",
          text: cutThinking(long).text,
          truncated: true,
        },
      },
    ]);
  });

  it("a subagent's thinking is dropped and still counts as a block", () => {
    const out = valid(
      translator().translate(
        assistant(
          "msg_A",
          [
            { type: "thinking", thinking: "hm" },
            { type: "text", text: "Hello" },
          ],
          "toolu_A",
        ),
      ).drafts,
    );
    expect(out).toEqual([
      {
        kind: "assistant.text",
        data: { blockId: "msg_A:1", text: "Hello" },
        parentTool: "toolu_A",
      },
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

  it("an unknown stream event of a subagent keeps its parent tool", () => {
    const tr = translator();
    const m = {
      ...stream({ type: "content_block_hologram", index: 0 }),
      parent_tool_use_id: "toolu_A",
    };
    const out = valid(tr.translate(m).drafts);
    expect(out).toHaveLength(1);
    expect(out[0].kind).toBe("provider.passthrough");
    expect(out[0].parentTool).toBe("toolu_A");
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
});

describe("tools", () => {
  it("maps tool names to kinds", () => {
    const want: Record<string, string> = {
      Read: "read",
      Edit: "edit",
      MultiEdit: "edit",
      Write: "write",
      Grep: "search",
      Glob: "search",
      Bash: "bash",
      WebFetch: "web",
      WebSearch: "web",
      TodoWrite: "todo",
      TaskCreate: "todo",
      TaskUpdate: "todo",
      Agent: "subagent",
      Task: "subagent",
      AskUserQuestion: "question",
      ExitPlanMode: "plan",
      mcp__flow__create_session: "mcp",
      Workbench: "other",
    };
    for (const [name, kind] of Object.entries(want))
      expect(toolKind(name), name).toBe(kind);
  });

  it("shows a path relative to the working directory, a sibling worktree's absolute", () => {
    const cwd = "/home/flow/work/.sessions/s/api";
    expect(displayPath(`${cwd}/main.go`, cwd)).toBe("main.go");
    expect(displayPath("/home/flow/work/.sessions/s/web/a.ts", cwd)).toBe(
      "/home/flow/work/.sessions/s/web/a.ts",
    );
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
          id: "toolu_E2",
          name: "Bash",
          input: { command: "sleep 1" },
        },
        {
          type: "tool_use",
          id: "toolu_E3",
          name: "Bash",
          input: { command: "sleep 999" },
        },
        {
          type: "tool_use",
          id: "toolu_E4",
          name: "Read",
          input: { file_path: "/x" },
        },
        {
          type: "tool_use",
          id: "toolu_E5",
          name: "Bash",
          input: { command: "rm -rf /" },
        },
      ]),
    );
    const err = (id: string, text: string, t = turn()) =>
      valid(tr.translate(toolResult(id, text, { isError: true }), t).drafts)[0]
        .data as Record<string, unknown>;
    expect(err("toolu_E1", 'Exit code 2\n6:  "scripts": {')).toMatchObject({
      status: "error",
      result: { exitCode: 2 },
    });
    expect(err("toolu_E2", "Exit code 144")).toMatchObject({
      status: "error",
      result: { exitCode: 144 },
    });
    const timedOut = err("toolu_E3", "Command timed out");
    expect(timedOut.status).toBe("error");
    expect(timedOut).not.toHaveProperty("result");
    const read = err("toolu_E4", "Exit code 1\nno such file");
    expect(read.status).toBe("error");
    expect(read).not.toHaveProperty("result.exitCode");
    const denied = err(
      "toolu_E5",
      "Exit code 1\n",
      turn({ denied: new Set(["toolu_E5"]) }),
    );
    expect(denied.status).toBe("denied");
    expect(denied).not.toHaveProperty("result");
  });

  it("[docs only] a shell that ran gh pr create names the pull request it opened", () => {
    let now = 1000;
    const tr = translator({ now: () => now });
    tr.translate(
      assistant("msg_PR", [
        {
          type: "tool_use",
          id: "toolu_PR",
          name: "Bash",
          input: { command: "cd apps/api && gh pr create --fill" },
        },
        {
          type: "tool_use",
          id: "toolu_PX",
          name: "Bash",
          input: { command: "gh pr create --fill" },
        },
      ]),
    );
    const pr =
      "Creating pull request\n\nhttps://github.com/trick77/flow/pull/89\n";
    now = 2500;
    const done = valid(tr.translate(toolResult("toolu_PR", pr), turn()).drafts);
    expect(done[0].data).toEqual({
      toolId: "toolu_PR",
      status: "ok",
      output: pr,
      result: { pullRequest: { repo: "trick77/flow", number: 89 } },
      durationMs: 1500,
    });
    // A create that failed names no pull request: the URL ended up in an
    // error's output, so it is not one this row opened.
    now = 3000;
    const failed = valid(
      tr.translate(toolResult("toolu_PX", pr, { isError: true }), turn())
        .drafts,
    );
    expect(failed[0].data).toEqual({
      toolId: "toolu_PX",
      status: "error",
      output: pr,
      durationMs: 2000,
    });
    // The same with an exit code: the error carries only that.
    tr.translate(
      assistant("msg_PY", [
        {
          type: "tool_use",
          id: "toolu_PY",
          name: "Bash",
          input: { command: "gh pr create --fill" },
        },
      ]),
    );
    now = 3500;
    const exited = valid(
      tr.translate(
        toolResult("toolu_PY", "Exit code 1\n" + pr, { isError: true }),
        turn(),
      ).drafts,
    );
    expect(exited[0].data).toEqual({
      toolId: "toolu_PY",
      status: "error",
      output: "Exit code 1\n" + pr,
      result: { exitCode: 1 },
      durationMs: 500,
    });
  });

  it("[docs only] edit, write and search facts from the structured output", () => {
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
          id: "toolu_W",
          name: "Write",
          input: { file_path: "/tmp/b.go" },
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
    expect(
      facts("toolu_W", {
        type: "create",
        content: "x\ny\n",
        structuredPatch: [],
      }).result,
    ).toEqual({
      created: true,
      added: 3,
      removed: 0,
    });
    const grep = facts("toolu_G", {
      numFiles: 2,
      numMatches: 7,
      filenames: [],
    });
    expect(grep.result).toEqual({ matches: 7 });
    expect(grep.rawResult).toBeUndefined();
  });

  it("[docs only] an MCP tool's structured result travels as rawResult", () => {
    const tr = translator();
    tr.translate(
      assistant("msg_M", [
        {
          type: "tool_use",
          id: "toolu_M",
          name: "mcp__flow__list_sessions",
          input: {},
        },
      ]),
    );
    const d = valid(
      tr.translate(
        toolResult("toolu_M", [{ type: "text", text: "2" }], {
          structured: { n: 2 },
        }),
        turn(),
      ).drafts,
    );
    expect(d[0].data).toMatchObject({
      status: "ok",
      output: "2",
      rawResult: { n: 2 },
    });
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

  it("closes tools still open at the turn's end as interrupted", () => {
    const tr = translator();
    tr.translate(
      assistant("msg_O", [
        {
          type: "tool_use",
          id: "toolu_O",
          name: "Read",
          input: { file_path: "/x" },
        },
      ]),
    );
    const out = valid(
      tr.translate(
        result({ subtype: "error_during_execution", errors: [] }),
        turn({ interrupted: true }),
      ).drafts,
    );
    expect(out.map((d) => d.kind)).toEqual(["tool.finished", "turn.ended"]);
    expect(out[0].data).toMatchObject({
      toolId: "toolu_O",
      status: "interrupted",
    });
    expect(out[1].data).toMatchObject({ outcome: "interrupted" });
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
    });
    expect(out[3].data).toEqual({ toolId: "toolu_A", elapsedMs: 1200 });
    expect(out[4].data).toMatchObject({
      name: "system/task_progress",
      raw: { usage: { total_tokens: 1, tool_uses: 1, duration_ms: 1200 } },
    });
    expect(out[5].data).toEqual({ toolId: "toolu_N", elapsedMs: 500 });
  });

  // progressOf replays a recording's task messages at their recorded times
  // and returns the task_progress pass-throughs, each with its time.
  function progressOf(name: string) {
    const recs = fixtureLines<{ t?: number; msg?: SDKMessage }>(
      `mapping/claude-schedules/${name}`,
    );
    let now = 0;
    const tr = translator({ now: () => now });
    const out: { t: number; d: EventDraft; before?: string }[] = [];
    for (const r of recs) {
      const m = r.msg;
      if (r.t === undefined || m?.type !== "system") continue;
      if (!String(m.subtype).startsWith("task_")) continue;
      now = r.t;
      const drafts = valid(tr.translate(m).drafts);
      drafts.forEach((d, i) => {
        const data = d.data as { name?: string };
        if (data.name !== "system/task_progress") return;
        const next = drafts[i + 1]?.data as { name?: string } | undefined;
        out.push({ t: r.t as number, d, before: next?.name });
      });
    }
    return { recs, out };
  }

  it("passes a workflow's task_progress through with its usage, under its call", () => {
    const { out } = progressOf("workflow.jsonl");
    expect(out.length).toBeGreaterThan(0);
    for (const { d } of out) {
      expect(d.parentTool).toBe("toolu_01X1tS7JG4Zffrced9XedSa1");
      const raw = (d.data as { raw: Record<string, unknown> }).raw;
      expect(raw.usage).toMatchObject({
        total_tokens: expect.any(Number) as number,
        tool_uses: expect.any(Number) as number,
        duration_ms: expect.any(Number) as number,
      });
      expect(raw).not.toHaveProperty("workflow_progress");
      expect(raw.task_id).toBe("w8xclgdg6");
    }
  });

  it("keeps a big workflow's task_progress whole: the agents' list is left out", () => {
    const tr = translator();
    const agents = Array.from({ length: 48 }, (_, i) => ({
      type: "workflow_agent",
      index: i + 1,
      label: `Agent ${i + 1}: ${"look at the thing ".repeat(4)}`,
      agentId: `a${i}`,
      model: "claude-haiku-5-5",
      state: i % 3 === 0 ? "done" : "start",
      startedAt: 1796426414782,
      queuedAt: 1796426414779,
      attempt: 1,
      promptPreview: "p".repeat(150),
      resultPreview: "r".repeat(150),
      promptFramed: true,
      lastProgressAt: 1796426414782,
    }));
    const m = {
      type: "system",
      subtype: "task_progress",
      task_id: "w1",
      run_id: "r1",
      tool_use_id: "toolu_W",
      description: "d".repeat(2000),
      usage: { total_tokens: 10, tool_uses: 48, duration_ms: 9000 },
      last_tool_name: "Agent 48",
      summary: "s".repeat(800),
      workflow_progress: agents,
      uuid: U,
      session_id: SID,
    } as unknown as SDKMessage;
    // The message as it came would pass the cap.
    expect(JSON.stringify(m).length).toBeGreaterThan(16 * 1024);
    const ds = valid(tr.translate(m).drafts);
    const p = ds.find(
      (d) => (d.data as { name?: string }).name === "system/task_progress",
    );
    expect(p?.parentTool).toBe("toolu_W");
    const data = p?.data as {
      raw: Record<string, unknown>;
      rawTruncated?: boolean;
    };
    expect(data.rawTruncated).toBeUndefined();
    expect(data.raw).toEqual({
      type: "system",
      subtype: "task_progress",
      task_id: "w1",
      run_id: "r1",
      tool_use_id: "toolu_W",
      usage: { total_tokens: 10, tool_uses: 48, duration_ms: 9000 },
      uuid: U,
      session_id: SID,
      summary: "s".repeat(500),
      last_tool_name: "Agent 48",
    });
  });

  it("passes a workflow's end through without its per-agent progress", () => {
    const tr = translator();
    const agents = Array.from({ length: 60 }, (_, i) => ({
      type: "workflow_agent",
      index: i + 1,
      label: `Agent ${String(i + 1)}`,
      agentId: `a${String(i).padStart(16, "0")}`,
      model: "claude-haiku-5-5",
      state: "done",
      startedAt: 1796426414782,
      queuedAt: 1796426414779,
      attempt: 1,
      promptPreview: "p".repeat(150),
      resultPreview: "r".repeat(150),
      promptFramed: true,
      lastProgressAt: 1796426415868,
      tokens: 21780,
      toolCalls: 0,
      durationMs: 1086,
    }));
    const m = {
      type: "system",
      subtype: "task_notification",
      task_id: "w1",
      run_id: "r1",
      tool_use_id: "toolu_W",
      status: "completed",
      output_file: "/tmp/w1.output",
      summary: 'Dynamic workflow "sixty" completed',
      usage: { total_tokens: 1306800, tool_uses: 0, duration_ms: 65000 },
      ambient: false,
      workflow_progress: agents,
      uuid: U,
      session_id: SID,
    } as unknown as SDKMessage;
    // The message as it came would pass the cap.
    expect(JSON.stringify(m).length).toBeGreaterThan(CAP);
    const ds = valid(tr.translate(m).drafts);
    expect(ds).toHaveLength(1);
    expect(ds[0].kind).toBe("provider.passthrough");
    expect(ds[0].parentTool).toBe("toolu_W");
    const data = ds[0].data as {
      name: string;
      raw: Record<string, unknown>;
      rawTruncated?: boolean;
    };
    expect(data.name).toBe("system/task_notification");
    expect(data.rawTruncated).toBeUndefined();
    expect(byteLength(JSON.stringify(data.raw))).toBeLessThan(CAP);
    expect(data.raw).toEqual({
      type: "system",
      subtype: "task_notification",
      task_id: "w1",
      run_id: "r1",
      tool_use_id: "toolu_W",
      status: "completed",
      summary: 'Dynamic workflow "sixty" completed',
      usage: { total_tokens: 1306800, tool_uses: 0, duration_ms: 65000 },
      output_file: "/tmp/w1.output",
      ambient: false,
      uuid: U,
      session_id: SID,
    });
  });

  it("clips a task end's summary and reason below the size cap", () => {
    const tr = translator();
    const m = {
      type: "system",
      subtype: "task_notification",
      task_id: "a1",
      run_id: "r1",
      tool_use_id: "toolu_A",
      status: "failed",
      summary: "s".repeat(20_000),
      reason: "r".repeat(20_000),
      uuid: U,
      session_id: SID,
    } as unknown as SDKMessage;
    expect(JSON.stringify(m).length).toBeGreaterThan(CAP);
    const ds = valid(tr.translate(m).drafts);
    expect(ds).toHaveLength(1);
    const data = ds[0].data as {
      name: string;
      raw: Record<string, unknown>;
      rawTruncated?: boolean;
    };
    expect(data.name).toBe("system/task_notification");
    expect(data.rawTruncated).toBeUndefined();
    expect(data.raw.summary).toBe("s".repeat(4000));
    expect(data.raw.reason).toBe("r".repeat(500));
    expect(data.raw.status).toBe("failed");
  });

  it("passes a workflow's start through without its prompt, under its call", () => {
    const tr = translator();
    const m = {
      type: "system",
      subtype: "task_started",
      task_id: "w1",
      run_id: "r1",
      tool_use_id: "toolu_W",
      description: "d".repeat(600),
      task_type: "local_workflow",
      workflow_name: "spec",
      is_backgrounded: true,
      ambient: false,
      skip_transcript: false,
      owned_by_subagent: false,
      prompt: "s".repeat(CAP + 1),
      uuid: U,
      session_id: SID,
    } as unknown as SDKMessage;
    expect(JSON.stringify(m).length).toBeGreaterThan(CAP);
    const ds = valid(tr.translate(m).drafts);
    expect(ds).toHaveLength(1);
    expect(ds[0].kind).toBe("provider.passthrough");
    expect(ds[0].parentTool).toBe("toolu_W");
    const data = ds[0].data as {
      name: string;
      raw: Record<string, unknown>;
      rawTruncated?: boolean;
    };
    expect(data.name).toBe("system/task_started");
    expect(data.rawTruncated).toBeUndefined();
    expect(data.raw).toEqual({
      type: "system",
      subtype: "task_started",
      task_id: "w1",
      run_id: "r1",
      tool_use_id: "toolu_W",
      description: "d".repeat(500),
      task_type: "local_workflow",
      workflow_name: "spec",
      is_backgrounded: true,
      ambient: false,
      skip_transcript: false,
      owned_by_subagent: false,
      uuid: U,
      session_id: SID,
    });
  });

  it("passes a task_updated through with its patch's status fields only", () => {
    const tr = translator();
    const m = {
      type: "system",
      subtype: "task_updated",
      task_id: "t1",
      run_id: "r1",
      patch: {
        status: "failed",
        description: "d".repeat(600),
        end_time: 1796426415868,
        total_paused_ms: 12,
        error: "e".repeat(CAP + 1),
        is_backgrounded: true,
      },
      uuid: U,
      session_id: SID,
    } as unknown as SDKMessage;
    const ds = valid(tr.translate(m).drafts);
    expect(ds).toHaveLength(1);
    expect(ds[0].kind).toBe("provider.passthrough");
    expect(ds[0].parentTool).toBeUndefined();
    const data = ds[0].data as {
      name: string;
      raw: Record<string, unknown>;
      rawTruncated?: boolean;
    };
    expect(data.name).toBe("system/task_updated");
    expect(data.rawTruncated).toBeUndefined();
    expect(data.raw).toEqual({
      type: "system",
      subtype: "task_updated",
      task_id: "t1",
      run_id: "r1",
      patch: {
        status: "failed",
        description: "d".repeat(500),
        end_time: 1796426415868,
        error: "e".repeat(4000),
        is_backgrounded: true,
      },
      uuid: U,
      session_id: SID,
    });
  });

  it.each([
    ["four-byte characters", "😀"],
    ["control characters", String.fromCharCode(1)],
    ["lone surrogates", String.fromCharCode(0xd83d)],
  ])("keeps task texts of %s below the size cap", (_name, ch) => {
    const tr = translator();
    const long = ch.repeat(5000);
    const ids = { task_id: "t1", run_id: "r1", uuid: U, session_id: SID };
    for (const m of [
      {
        type: "system",
        subtype: "task_notification",
        ...ids,
        status: "failed",
        summary: long,
        reason: long,
      },
      {
        type: "system",
        subtype: "task_updated",
        ...ids,
        patch: { status: "failed", description: long, error: long },
      },
    ]) {
      const ds = valid(tr.translate(m as unknown as SDKMessage).drafts);
      expect(ds).toHaveLength(1);
      expect(ds[0].data, m.subtype).not.toHaveProperty("rawTruncated");
    }
  });

  it.each([
    ["ids of a usual length", "t1", 2000],
    ["an id that takes the summary's room", "t".repeat(6000), undefined],
  ])("keeps the biggest task end below the size cap: %s", (_name, id, kept) => {
    const tr = translator();
    const ctrl = String.fromCharCode(1);
    const m = {
      type: "system",
      subtype: "task_notification",
      task_id: id,
      run_id: "01993f5e-7a52-7000-8000-000000000000",
      tool_use_id: "toolu_01ABCDEFGHJKMNPQRSTUVWXY",
      status: "completed",
      reason: ctrl.repeat(5000),
      summary: ctrl.repeat(5000),
      usage: {
        total_tokens: Number.MAX_SAFE_INTEGER,
        tool_uses: Number.MAX_SAFE_INTEGER,
        duration_ms: Number.MAX_SAFE_INTEGER,
        models: "m".repeat(CAP),
      },
      duration_ms: Number.MAX_SAFE_INTEGER,
      output_file: `/${"p".repeat(1021)}`,
      skip_transcript: false,
      ambient: false,
      synthetic: false,
      uuid: U,
      session_id: SID,
    };
    const ds = valid(tr.translate(m as unknown as SDKMessage).drafts);
    expect(ds).toHaveLength(1);
    const data = ds[0].data as { raw: Record<string, unknown> };
    expect(data).not.toHaveProperty("rawTruncated");
    expect(data.raw.output_file).toBe(m.output_file);
    expect(data.raw.usage).not.toHaveProperty("models");
    const summary = data.raw.summary as string;
    if (kept === undefined) expect(summary.length).toBeLessThan(2000);
    else expect(summary).toBe(ctrl.repeat(kept));
  });

  it("leaves an output file's path out of a task end when it is too long", () => {
    const m = {
      type: "system",
      subtype: "task_notification",
      task_id: "t1",
      status: "completed",
      summary: "done",
      output_file: `/${"p".repeat(CAP)}`,
      uuid: U,
      session_id: SID,
    };
    const ds = valid(translator().translate(m as unknown as SDKMessage).drafts);
    expect(ds[0].data).not.toHaveProperty("rawTruncated");
    expect(ds[0].data).not.toHaveProperty("raw.output_file");
    expect(ds[0].data).toHaveProperty("raw.summary", "done");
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
    // The flush counts as sent: the next one within 2 s is held again.
    now = 2500;
    expect(progress(4)).toHaveLength(0);
    tr.endQuery();
    expect(tr.progressDue()).toBeUndefined();
  });

  it("throttles task_progress pass-throughs per task and always sends the last", () => {
    const { recs, out } = progressOf("workflow-interrupt-affordance.jsonl");
    const task = "wn76cqjme";
    const progress = recs.filter(
      (r) =>
        r.msg?.type === "system" &&
        r.msg.subtype === "task_progress" &&
        r.msg.task_id === task,
    );
    const sent = out.filter(
      ({ d }) => (d.data as { raw: { task_id: string } }).raw.task_id === task,
    );
    expect(progress).toHaveLength(17);
    expect(sent.length).toBeLessThan(progress.length);
    // Each sent on its own message at least 2 s after the one before; the
    // held one goes out right before the task's notification.
    const own = sent.filter((s) => s.before !== "system/task_notification");
    for (let i = 1; i < own.length; i++) {
      expect(own[i].t - own[i - 1].t).toBeGreaterThanOrEqual(2000);
    }
    const last = sent[sent.length - 1];
    expect(last.before).toBe("system/task_notification");
    expect((last.d.data as { raw: { uuid: string } }).raw.uuid).toBe(
      (progress[progress.length - 1].msg as { uuid: string }).uuid,
    );
  });

  it("names the type a subagent call asked for and never reports it in the background", () => {
    const tr = translator();
    const start = (id: string, name: string, input: Record<string, unknown>) =>
      valid(
        tr.translate(
          assistant(`msg_${id}`, [{ type: "tool_use", id, name, input }]),
        ).drafts,
      )[0].data as ToolStarted;

    const agent = start("toolu_S", "Agent", {
      description: "Find the schema",
      prompt: "p",
      subagent_type: "Explore",
      run_in_background: true,
    });
    // The hook runs every subagent call in the foreground, whatever the
    // call asked for, so the flag the model wrote is not reported.
    expect(agent).toMatchObject({ kind: "subagent", agentType: "Explore" });
    expect(agent).not.toHaveProperty("background");

    // The old name of the tool carries the type too.
    const inline = start("toolu_T", "Task", {
      prompt: "p",
      subagent_type: "general-purpose",
    });
    expect(inline.agentType).toBe("general-purpose");

    // The type is cut to the contract's bound on a code point, at 100 UTF-8
    // bytes: the hundredth byte falls inside an "ä" that is left out.
    const long = `x${"ä".repeat(60)}`;
    const cut = start("toolu_L", "Task", { prompt: "p", subagent_type: long });
    expect(cut.agentType).toBe(`x${"ä".repeat(49)}`);

    // A tool of another kind carries neither, even with the same field names
    // in its input.
    const shell = start("toolu_B", "Bash", {
      command: "true",
      run_in_background: true,
      subagent_type: "Explore",
    });
    expect(shell).not.toHaveProperty("agentType");
    expect(shell).not.toHaveProperty("background");

    // A type of another JSON type is ignored.
    const odd = start("toolu_N", "Agent", { prompt: "p", subagent_type: 7 });
    expect(odd).not.toHaveProperty("agentType");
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
      "claude-opus-5-5": {
        inputTokens: 1,
        outputTokens: 1,
        cacheReadInputTokens: 0,
        cacheCreationInputTokens: 0,
        webSearchRequests: 0,
        costUSD: opus,
        contextWindow: 1,
        maxOutputTokens: 1,
      },
      "claude-haiku-4-5": {
        inputTokens: 1,
        outputTokens: 1,
        cacheReadInputTokens: 0,
        cacheCreationInputTokens: 0,
        webSearchRequests: 0,
        costUSD: haiku,
        contextWindow: 1,
        maxOutputTokens: 1,
      },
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

  it("a total a hair below the prior sum after a resume is no spend, not a reset", () => {
    const tr = translator({ resumed: true, prior: 0.3 });
    const first = valid(
      tr.translate(result({ total_cost_usd: 0.29999999999999993 }), turn())
        .drafts,
    );
    expect(first[0].data).toMatchObject({ costUsd: 0 });
    const second = valid(
      tr.translate(result({ total_cost_usd: 0.35 }), turn()).drafts,
    );
    expect(second[0].data).toMatchObject({ costUsd: 0.05 });
  });

  it("[docs only] a resume without the earlier cost reports none for its first turn", () => {
    const tr = new Translator({
      cwd: CWD,
      mode: () => "auto",
      resumed: true,
      now: () => 0,
    });
    expect(
      tr.translate(result({ total_cost_usd: 2 }), turn()).drafts[0].data,
    ).not.toHaveProperty("costUsd");
    expect(
      tr.translate(result({ total_cost_usd: 2.5 }), turn()).drafts[0].data,
    ).toMatchObject({ costUsd: 0.5 });
  });

  it("[docs only] models per turn: the deltas of the cumulative modelUsage, growth only", () => {
    const tr = translator();
    const first = valid(
      tr.translate(
        result({
          total_cost_usd: 0.3,
          modelUsage: {
            "claude-opus-5-5": entry(100, 40, 1000, 100, 0.25),
            "claude-haiku-4-5": entry(10, 5, 50, 5, 0.05),
          },
        }),
        turn(),
      ).drafts,
    );
    // From an empty snapshot, the totals are the turn's.
    expect(first[0].data).toMatchObject({
      model: "claude-opus-5-5",
      models: [
        {
          model: "claude-opus-5-5",
          inputTokens: 100,
          outputTokens: 40,
          cacheReadTokens: 1000,
          cacheWriteTokens: 100,
          costUsd: 0.25,
        },
        {
          model: "claude-haiku-4-5",
          inputTokens: 10,
          outputTokens: 5,
          cacheReadTokens: 50,
          cacheWriteTokens: 5,
          costUsd: 0.05,
        },
      ],
    });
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
    )[0].data as { models: { model: string }[] };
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
    expect(second.models.map((m) => m.model)).toEqual([
      "claude-opus-5-5",
      "claude-sonnet-5",
    ]);
    expect(second.models[0]).not.toHaveProperty("cacheWriteTokens");
    expect(second.models[1]).not.toHaveProperty("cacheReadTokens");
    expect(second.models[1]).not.toHaveProperty("cacheWriteTokens");
  });

  it("[docs only] a reset of the model totals counts from zero", () => {
    const tr = translator();
    tr.translate(
      result({
        total_cost_usd: 0.3,
        modelUsage: { "claude-opus-5-5": entry(100, 40, 1000, 100, 0.25) },
      }),
      turn(),
    );
    // /clear resets the SDK's totals: the current values are the turn's.
    const d = valid(
      tr.translate(
        result({
          total_cost_usd: 0.05,
          modelUsage: { "claude-opus-5-5": entry(20, 8, 200, 0, 0.05) },
        }),
        turn(),
      ).drafts,
    )[0].data;
    expect(d).toMatchObject({
      costUsd: 0.05,
      models: [
        {
          model: "claude-opus-5-5",
          inputTokens: 20,
          outputTokens: 8,
          cacheReadTokens: 200,
          costUsd: 0.05,
        },
      ],
    });
    // The reset makes the entry with the largest cost the turn's model.
    expect(d).toMatchObject({ model: "claude-opus-5-5" });
  });

  it("a reset counts every model from zero, not only the one that dropped", () => {
    const tr = translator();
    tr.translate(
      result({
        total_cost_usd: 5.01,
        modelUsage: {
          "claude-opus-5-5": entry(1000, 40, 0, 0, 5),
          "claude-haiku-4-5": entry(100, 10, 0, 0, 0.01),
        },
      }),
      turn(),
    );
    // /clear: opus dropped below its snapshot, haiku happens to lie above
    // its old one. The restarted totals speak for every model.
    const d = valid(
      tr.translate(
        result({
          total_cost_usd: 0.12,
          modelUsage: {
            "claude-opus-5-5": entry(50, 0, 0, 0, 0.1),
            "claude-haiku-4-5": entry(150, 20, 0, 0, 0.02),
          },
        }),
        turn(),
      ).drafts,
    )[0].data;
    expect(d).toMatchObject({
      models: [
        { model: "claude-opus-5-5", inputTokens: 50, costUsd: 0.1 },
        {
          model: "claude-haiku-4-5",
          inputTokens: 150,
          outputTokens: 20,
          costUsd: 0.02,
        },
      ],
    });
  });

  it("a single counter below its baseline while the cost total rose is no restart", () => {
    const tr = translator();
    tr.translate(
      result({
        total_cost_usd: 5.01,
        modelUsage: {
          "claude-opus-5-5": entry(2000000, 40, 0, 0, 5),
          "claude-haiku-4-5": entry(100, 10, 500000, 0, 0.01),
        },
      }),
      turn(),
    );
    // The SDK recounted haiku's cache reads by ten while the total cost kept
    // rising: no restart. That field's growth is 0, nothing of the session's
    // lifetime usage lands in the turn, and opus, unchanged, has no entry.
    const d = valid(
      tr.translate(
        result({
          total_cost_usd: 5.02,
          modelUsage: {
            "claude-opus-5-5": entry(2000000, 40, 0, 0, 5),
            "claude-haiku-4-5": entry(100, 10, 499990, 0, 0.01),
          },
        }),
        turn(),
      ).drafts,
    )[0].data;
    expect(d).toMatchObject({ costUsd: 0.01 });
    expect(d).not.toHaveProperty("models");
    expect(d).not.toHaveProperty("model");
  });

  it("a result without modelUsage keeps the snapshot for the next turn", () => {
    const tr = translator();
    tr.translate(
      result({
        total_cost_usd: 3,
        modelUsage: { "claude-opus-5-5": entry(100000, 40, 0, 0, 3) },
      }),
      turn(),
    );
    // An interrupted result can carry an empty modelUsage: that is no
    // baseline for the next turn, so it keeps the earlier one.
    const interrupted = valid(
      tr.translate(
        result({
          subtype: "error_during_execution",
          is_error: true,
          errors: [],
          total_cost_usd: 3,
          modelUsage: {},
        }),
        turn(),
      ).drafts,
    )[0].data;
    expect(interrupted).not.toHaveProperty("models");
    expect(interrupted).not.toHaveProperty("model");
    const next = valid(
      tr.translate(
        result({
          total_cost_usd: 3.05,
          modelUsage: { "claude-opus-5-5": entry(101000, 40, 0, 0, 3.05) },
        }),
        turn(),
      ).drafts,
    )[0].data;
    expect(next).toMatchObject({
      model: "claude-opus-5-5",
      models: [
        {
          model: "claude-opus-5-5",
          inputTokens: 1000,
          outputTokens: 0,
          costUsd: 0.05,
        },
      ],
    });
  });

  it("after a reset the turn's model is the entry with the largest cost", () => {
    const tr = translator();
    tr.translate(
      result({
        total_cost_usd: 0.25,
        modelUsage: { "claude-opus-5-5": entry(0, 40, 0, 0, 0.25) },
      }),
      turn(),
    );
    const d = valid(
      tr.translate(
        result({
          total_cost_usd: 0.06,
          modelUsage: {
            "claude-opus-5-5": entry(0, 8, 0, 0, 0.05),
            "claude-sonnet-5": entry(0, 5, 0, 0, 0.01),
          },
        }),
        turn(),
      ).drafts,
    )[0].data;
    expect(d).toMatchObject({ model: "claude-opus-5-5" });
  });

  it("an entry keeps its costUsd at no cost growth, as 0", () => {
    const tr = translator();
    tr.translate(
      result({
        total_cost_usd: 0.5,
        modelUsage: { "claude-opus-5-5": entry(1000, 10, 0, 0, 0.5) },
      }),
      turn(),
    );
    const d = valid(
      tr.translate(
        result({
          total_cost_usd: 0.5,
          modelUsage: { "claude-opus-5-5": entry(1200, 10, 0, 0, 0.5) },
        }),
        turn(),
      ).drafts,
    )[0].data;
    expect(d).toMatchObject({
      models: [{ model: "claude-opus-5-5", inputTokens: 200, costUsd: 0 }],
    });
  });

  it("an entry without some SDK fields reports zeros", () => {
    const tr = translator();
    const d = valid(
      tr.translate(
        result({
          total_cost_usd: 0.11,
          modelUsage: {
            "claude-opus-5-5": {
              inputTokens: 10,
              outputTokens: 5,
              costUSD: 0.1,
            },
            "claude-haiku-4-5": {
              outputTokens: 3,
              cacheCreationInputTokens: 2,
              costUSD: 0.01,
            },
          },
        }),
        turn(),
      ).drafts,
    )[0].data;
    expect(d).toMatchObject({
      models: [
        {
          model: "claude-opus-5-5",
          inputTokens: 10,
          outputTokens: 5,
          costUsd: 0.1,
        },
        {
          model: "claude-haiku-4-5",
          inputTokens: 0,
          outputTokens: 3,
          cacheWriteTokens: 2,
          costUsd: 0.01,
        },
      ],
    });
  });

  it("[docs only] a resume without the earlier modelUsage reports no models for its first turn", () => {
    const tr = translator({ resumed: true, prior: 0.3 });
    const first = valid(
      tr.translate(
        result({
          total_cost_usd: 0.5,
          modelUsage: {
            "claude-opus-5-5": entry(50, 20, 500, 0, 0.18),
            "claude-haiku-4-5": entry(5, 2, 0, 0, 0.02),
          },
        }),
        turn(),
      ).drafts,
    )[0].data;
    expect(first).not.toHaveProperty("models");
    // The cost is known, the split across the session's models is not.
    expect(first).toMatchObject({ costUsd: 0.2, model: "claude-opus-5-5" });
    const second = valid(
      tr.translate(
        result({
          total_cost_usd: 0.6,
          modelUsage: {
            "claude-opus-5-5": entry(60, 25, 500, 0, 0.22),
            "claude-haiku-4-5": entry(5, 2, 0, 0, 0.02),
          },
        }),
        turn(),
      ).drafts,
    )[0].data;
    expect(second).toMatchObject({
      costUsd: 0.1,
      model: "claude-opus-5-5",
      models: [
        {
          model: "claude-opus-5-5",
          inputTokens: 10,
          outputTokens: 5,
          costUsd: 0.04,
        },
      ],
    });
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
    expect(
      ended({
        total_cost_usd: 0.3,
        modelUsage: {
          opus: entry(100, 40, 1000, 100, 0.25),
          haiku: entry(10, 5, 0, 0, 0.05),
        },
      }).modelTotals,
    ).toHaveLength(2);
    // The second one lists only opus: haiku did nothing and keeps its entry.
    const second = ended({
      total_cost_usd: 0.4,
      modelUsage: { opus: entry(120, 50, 1500, 100, 0.35) },
    });
    expect(second.models).toHaveLength(1);
    expect(second.modelTotals).toEqual([
      {
        model: "opus",
        inputTokens: 120,
        outputTokens: 50,
        cacheReadTokens: 1500,
        cacheWriteTokens: 100,
        costUsd: 0.35,
      },
      {
        model: "haiku",
        inputTokens: 10,
        outputTokens: 5,
        cacheReadTokens: 0,
        cacheWriteTokens: 0,
        costUsd: 0.05,
      },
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
    expect(d.models).toEqual([
      {
        model: "fable",
        inputTokens: 6,
        outputTokens: 466,
        cacheReadTokens: 49371,
        cacheWriteTokens: 1576,
        costUsd: 0.051515,
      },
      {
        model: "sonnet",
        inputTokens: 4,
        outputTokens: 1230,
        cacheReadTokens: 6801,
        cacheWriteTokens: 4526,
        costUsd: 0.0265663,
      },
    ]);
  });

  it("a costed turn without a modelUsage after the baseline's leaves the baseline fitting", () => {
    // The earlier turns cost more than the baseline's models add up to.
    const tr = translator({
      resumed: true,
      prior: 0.25,
      priorModels: MEASURED_PRIOR,
    });
    const d = valid(tr.translate(result(MEASURED_RESULT), turn()).drafts)[0]
      .data as TurnEnded;
    expect(d.costUsd).toBe(0.0654491);
    expect(d.models).toMatchObject([
      { model: "fable", inputTokens: 6, outputTokens: 466 },
      { model: "sonnet", inputTokens: 4, outputTokens: 1230 },
    ]);
  });

  const { sonnet, haiku } = MEASURED_RESULT.modelUsage;
  it.each([
    ["lacks a model", { fable: entry(10, 1087, 86076, 12718, 0.262) }],
    [
      "has fewer input tokens",
      { fable: entry(3, 1087, 86076, 12718, 0.262), sonnet, haiku },
    ],
    [
      "has fewer output tokens",
      { fable: entry(10, 620, 86076, 12718, 0.262), sonnet, haiku },
    ],
    [
      "has fewer cache reads",
      { fable: entry(10, 1087, 36704, 12718, 0.262), sonnet, haiku },
    ],
    [
      "has fewer cache writes",
      { fable: entry(10, 1087, 86076, 11141, 0.262), sonnet, haiku },
    ],
    [
      "has a lower model cost",
      { fable: entry(10, 1087, 86076, 12718, 0.21), sonnet, haiku },
    ],
  ])(
    "a resumed session whose first modelUsage does not fit the baseline (%s) lists no models, then counts on",
    (_, modelUsage) => {
      const tr = translator({
        resumed: true,
        prior: 0.2373678,
        priorModels: MEASURED_PRIOR,
      });
      const ended = (over: Record<string, unknown>) =>
        valid(tr.translate(result(over), turn()).drafts)[0].data as TurnEnded;
      const first = ended({ total_cost_usd: 0.3154491, modelUsage });
      expect(first).toMatchObject({ costUsd: 0.0780813 });
      expect(first).not.toHaveProperty("models");
      // Adopted as it is: nothing of the old baseline is left.
      const f = modelUsage.fable;
      expect(first.modelTotals?.map((m) => m.model)).toEqual(
        Object.keys(modelUsage),
      );
      expect(first.modelTotals?.[0]).toEqual({
        model: "fable",
        inputTokens: f.inputTokens,
        outputTokens: f.outputTokens,
        cacheReadTokens: f.cacheReadInputTokens,
        cacheWriteTokens: f.cacheCreationInputTokens,
        costUsd: f.costUSD,
      });
      const second = ended({
        total_cost_usd: 0.4154491,
        modelUsage: {
          ...modelUsage,
          fable: entry(
            f.inputTokens + 10,
            f.outputTokens + 100,
            f.cacheReadInputTokens + 500,
            f.cacheCreationInputTokens,
            f.costUSD + 0.1,
          ),
        },
      });
      expect(second.models).toEqual([
        {
          model: "fable",
          inputTokens: 10,
          outputTokens: 100,
          cacheReadTokens: 500,
          costUsd: 0.1,
        },
      ]);
    },
  );

  it("a baseline model without a cost stays without one after a resume", () => {
    const tr = translator({
      resumed: true,
      prior: 0,
      priorModels: [{ model: "free", inputTokens: 10, outputTokens: 5 }],
    });
    const d = valid(
      tr.translate(
        result({
          total_cost_usd: 0,
          modelUsage: {
            free: { ...entry(12, 6, 0, 0, 0), costUSD: undefined },
          },
        }),
        turn(),
      ).drafts,
    )[0].data as TurnEnded;
    expect(d.models).toEqual([
      { model: "free", inputTokens: 2, outputTokens: 1 },
    ]);
    expect(d.modelTotals).toEqual([
      {
        model: "free",
        inputTokens: 12,
        outputTokens: 6,
        cacheReadTokens: 0,
        cacheWriteTokens: 0,
      },
    ]);
  });

  it("only the first snapshot after a resume is checked, a result without one is passed over", () => {
    const tr = translator({
      resumed: true,
      prior: 0.2373678,
      priorModels: MEASURED_PRIOR,
    });
    const ended = (over: Record<string, unknown>) =>
      valid(tr.translate(result(over), turn()).drafts)[0].data as TurnEnded;
    expect(ended({ total_cost_usd: 0.25, modelUsage: {} })).not.toHaveProperty(
      "models",
    );
    expect(ended(MEASURED_RESULT).models).toHaveLength(2);
    // Sonnet and haiku are missing: no longer looked at.
    expect(
      ended({
        total_cost_usd: 0.32,
        modelUsage: { fable: entry(20, 1087, 86076, 12718, 0.9) },
      }).models,
    ).toMatchObject([{ model: "fable", inputTokens: 10 }]);
  });

  it("a resumed session's first turn lists no models when the earlier usage is not known", () => {
    const tr = translator({ resumed: true, prior: 0.2373678 });
    const d = valid(tr.translate(result(MEASURED_RESULT), turn()).drafts)[0]
      .data;
    expect(d).toMatchObject({ costUsd: 0.0780813 });
    expect(d).not.toHaveProperty("models");
  });

  it("a resumed session with no earlier work lists its first result as it is", () => {
    const tr = translator({ resumed: true, prior: 0, priorModels: [] });
    const d = valid(
      tr.translate(
        result({
          total_cost_usd: 0.3,
          modelUsage: { haiku: entry(10, 5, 0, 0, 0.3) },
        }),
        turn(),
      ).drafts,
    )[0].data;
    expect(d).toMatchObject({
      models: [
        { model: "haiku", inputTokens: 10, outputTokens: 5, costUsd: 0.3 },
      ],
    });
  });

  it("a resumed session whose first total fell below the earlier cost counts from zero, the earlier usage aside", () => {
    const tr = translator({
      resumed: true,
      prior: 0.2373678,
      priorModels: MEASURED_PRIOR,
    });
    const d = valid(
      tr.translate(
        result({
          total_cost_usd: 0.05,
          modelUsage: { fable: entry(10, 700, 0, 0, 0.05) },
        }),
        turn(),
      ).drafts,
    )[0].data as TurnEnded;
    expect(d).toMatchObject({ costUsd: 0.05, model: "fable" });
    expect(d.models).toEqual([
      { model: "fable", inputTokens: 10, outputTokens: 700, costUsd: 0.05 },
    ]);
  });

  it("a resumed session lists nothing until a result has set the baseline", () => {
    const tr = translator({ resumed: true, prior: 0.3 });
    // An interrupted result can carry an empty modelUsage: it sets no
    // baseline, whatever the earlier cost was.
    const first = valid(
      tr.translate(
        result({
          subtype: "error_during_execution",
          is_error: true,
          errors: [],
          total_cost_usd: 0.3,
          modelUsage: {},
        }),
        turn({ interrupted: true }),
      ).drafts,
    )[0].data;
    expect(first).not.toHaveProperty("models");
    // The first result with a modelUsage is the session's baseline: its SDK
    // totals hold the earlier work, so the turn lists no models either.
    const adopted = valid(
      tr.translate(
        result({
          total_cost_usd: 3.05,
          modelUsage: { "claude-opus-5-5": entry(100000, 0, 0, 0, 3.05) },
        }),
        turn(),
      ).drafts,
    )[0].data;
    expect(adopted).not.toHaveProperty("models");
    // Only the next result is the turn's own work.
    const third = valid(
      tr.translate(
        result({
          total_cost_usd: 3.1,
          modelUsage: { "claude-opus-5-5": entry(101000, 0, 0, 0, 3.1) },
        }),
        turn(),
      ).drafts,
    )[0].data;
    expect(third).toMatchObject({
      costUsd: 0.05,
      models: [{ model: "claude-opus-5-5", inputTokens: 1000, costUsd: 0.05 }],
    });
  });

  it("a resumed session whose first total fell below the earlier cost reports that result's models", () => {
    const tr = translator({ resumed: true, prior: 0.3 });
    // The total restarted (/clear before the resume): the snapshot is this
    // turn's own work, not the session's earlier work.
    const first = valid(
      tr.translate(
        result({
          total_cost_usd: 0.05,
          modelUsage: { "claude-opus-5-5": entry(1000, 40, 0, 0, 0.05) },
        }),
        turn(),
      ).drafts,
    )[0].data;
    expect(first).toMatchObject({
      costUsd: 0.05,
      model: "claude-opus-5-5",
      models: [
        {
          model: "claude-opus-5-5",
          inputTokens: 1000,
          outputTokens: 40,
          costUsd: 0.05,
        },
      ],
    });
  });

  it("a resumed session whose earlier turns reported no cost lists its first result as the turn's work", () => {
    // An earlier turn the host ended (an expired question) reported nothing:
    // the first result's totals hold its work, and the turn's cost is that
    // whole total, so its models are too.
    const tr = translator({ resumed: true, prior: 0 });
    const first = valid(
      tr.translate(
        result({
          total_cost_usd: 0.3,
          modelUsage: { "claude-opus-5-5": entry(100000, 40, 0, 0, 0.3) },
        }),
        turn(),
      ).drafts,
    )[0].data;
    expect(first).toMatchObject({
      costUsd: 0.3,
      model: "claude-opus-5-5",
      models: [
        {
          model: "claude-opus-5-5",
          inputTokens: 100000,
          outputTokens: 40,
          costUsd: 0.3,
        },
      ],
    });
  });

  it("a resumed session with no earlier cost has no baseline once a result billed a cost without models", () => {
    const tr = translator({ resumed: true, prior: 0 });
    const first = valid(
      tr.translate(
        result({
          subtype: "error_during_execution",
          is_error: true,
          errors: [],
          total_cost_usd: 0.3,
          modelUsage: {},
        }),
        turn({ interrupted: true }),
      ).drafts,
    )[0].data;
    expect(first).toMatchObject({ costUsd: 0.3 });
    expect(first).not.toHaveProperty("models");
    // The 0.3 is billed: this result's totals hold it, so they only become
    // the baseline.
    const adopted = valid(
      tr.translate(
        result({
          total_cost_usd: 3.05,
          modelUsage: { "claude-opus-5-5": entry(100000, 0, 0, 0, 3.05) },
        }),
        turn(),
      ).drafts,
    )[0].data;
    expect(adopted).toMatchObject({ costUsd: 2.75 });
    expect(adopted).not.toHaveProperty("models");
  });

  it("a session that was not resumed reports its first result as the turn's work", () => {
    const tr = translator();
    const first = valid(
      tr.translate(
        result({
          total_cost_usd: 0.3,
          modelUsage: { "claude-haiku-4-5": entry(10, 5, 0, 0, 0.3) },
        }),
        turn(),
      ).drafts,
    )[0].data;
    expect(first).toMatchObject({
      model: "claude-haiku-4-5",
      models: [
        {
          model: "claude-haiku-4-5",
          inputTokens: 10,
          outputTokens: 5,
          costUsd: 0.3,
        },
      ],
    });
  });

  it("a cost restart without a usable modelUsage empties the baseline", () => {
    const tr = translator();
    tr.translate(
      result({
        total_cost_usd: 5,
        modelUsage: { "claude-opus-5-5": entry(1000, 40, 0, 0, 5) },
      }),
      turn(),
    );
    // /clear, and the result carries no modelUsage: the old entries belong to
    // totals that no longer exist.
    const restart = result({ total_cost_usd: 0.5 }) as unknown as Record<
      string,
      unknown
    >;
    delete restart.modelUsage;
    const cleared = valid(
      tr.translate(restart as unknown as SDKMessage, turn()).drafts,
    )[0].data;
    expect(cleared).not.toHaveProperty("models");
    const next = valid(
      tr.translate(
        result({
          total_cost_usd: 6.5,
          modelUsage: { "claude-opus-5-5": entry(1500, 0, 0, 0, 6) },
        }),
        turn(),
      ).drafts,
    )[0].data;
    expect(next).toMatchObject({
      costUsd: 6,
      model: "claude-opus-5-5",
      models: [
        {
          model: "claude-opus-5-5",
          inputTokens: 1500,
          outputTokens: 0,
          costUsd: 6,
        },
      ],
    });
  });

  it("[docs only] a zeroed or crashed result reports no models", () => {
    const tr = translator();
    const crashes = [
      { total_cost_usd: 0, modelUsage: {} },
      {
        startup_failure_reason: "crash",
        total_cost_usd: 0.3,
        modelUsage: { "claude-opus-5-5": entry(100, 40, 0, 0, 0.3) },
      },
    ];
    for (const over of crashes) {
      const d = valid(
        tr.translate(
          result({
            subtype: "error_during_execution",
            is_error: true,
            errors: [],
            ...over,
          }),
          turn(),
        ).drafts,
      )[0].data;
      expect(d).not.toHaveProperty("models");
      expect(d).not.toHaveProperty("model");
      expect(d).not.toHaveProperty("costUsd");
    }
  });

  it("[docs only] error subtypes become error codes", () => {
    const codes: [string, Record<string, unknown>, string][] = [
      ["max turns", { subtype: "error_max_turns", errors: [] }, "max_turns"],
      ["budget", { subtype: "error_max_budget_usd", errors: [] }, "budget"],
      [
        "execution",
        { subtype: "error_during_execution", errors: [] },
        "execution",
      ],
      ["API error", { is_error: true }, "provider_error"],
    ];
    for (const [name, over, code] of codes) {
      const d = valid(translator().translate(result(over), turn()).drafts)[0];
      expect(d.data, name).toMatchObject({ outcome: "error", errorCode: code });
    }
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

  it("[docs only] a result for another message passes through", () => {
    const tr = translator();
    const t = tr.translate(
      result({
        user_message_uuid: "11111111-1111-4111-8111-111111111111",
        user_message_uuids: ["11111111-1111-4111-8111-111111111111"],
      }),
      turn(),
    );
    expect(t.endsTurn).toBe(false);
    expect(valid(t.drafts)[0]).toMatchObject({
      kind: "provider.passthrough",
      data: { name: "result" },
    });
    expect(
      tr.translate(result({ user_message_uuids: [U] }), turn()).endsTurn,
    ).toBe(true);
  });
});

describe("system messages and signals", () => {
  const base = { uuid: U, session_id: SID };

  it("init names the tools and MCP servers only when it lists them", () => {
    const init = (over: Record<string, unknown>) =>
      valid(
        translator().translate({
          ...base,
          type: "system",
          subtype: "init",
          model: "claude-opus-5-5",
          permissionMode: "default",
          cwd: "/w",
          ...over,
        } as unknown as SDKMessage).drafts,
      )[0]?.data as Record<string, unknown>;
    const listed = init({
      tools: ["Read", "mcp__flow__preview"],
      mcp_servers: [{ name: "flow", status: "connected" }],
    });
    expect(listed.tools).toEqual(["Read", "mcp__flow__preview"]);
    expect(listed.mcpServers).toEqual(["flow"]);
    for (const bare of [init({}), init({ tools: [], mcp_servers: [] })]) {
      expect(bare).not.toHaveProperty("tools");
      expect(bare).not.toHaveProperty("mcpServers");
    }
  });

  it("[docs only] api_retry, rate limits and auth errors are notices", () => {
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
    ]);
    expect(out.map((d) => (d.data as { code: string }).code)).toEqual([
      "api_retry",
      "rate_limited",
      "rate_limit_warning",
      "auth_required",
    ]);
    expect(out[0].data).toMatchObject({
      params: { attempt: "1", errorStatus: "529", error: "overloaded" },
    });
  });

  it("[docs only] a rate limit warning carries the surpassed threshold, if any", () => {
    const tr = translator();
    const params = (info: {
      utilization?: number;
      surpassedThreshold?: number;
    }) =>
      (
        valid(
          tr.translate({
            ...base,
            type: "rate_limit_event",
            rate_limit_info: { status: "allowed_warning", ...info },
          }).drafts,
        )[0].data as { params: unknown }
      ).params;
    expect(params({ surpassedThreshold: 0.75 })).toEqual({
      surpassedThreshold: "0.75",
    });
    expect(params({ utilization: 0.9 })).toEqual({ utilization: "0.9" });
  });

  it("[docs only] an allowed rate-limit status and an unknown subtype pass through", () => {
    const tr = translator();
    const out = valid([
      ...tr.translate({
        ...base,
        type: "rate_limit_event",
        rate_limit_info: { status: "allowed" },
      }).drafts,
      ...tr.translate({
        ...base,
        type: "system",
        subtype: "session_state_changed",
        state: "idle",
      }).drafts,
    ]);
    expect(out.map((d) => (d.data as { name: string }).name)).toEqual([
      "rate_limit_event",
      "system/session_state_changed",
    ]);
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

  it("an SDK mode Flow has no mode for (default, dontAsk) changes nothing", () => {
    for (const permissionMode of ["default", "dontAsk"] as const) {
      const tr = translator({ mode: "plan" });
      expect(
        tr.translate({
          ...base,
          type: "system",
          subtype: "status",
          status: null,
          permissionMode,
        }).drafts,
      ).toEqual([]);
    }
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
    expect(
      permissionResult(r, { requestId: "req_9", decision: "deny" }),
    ).toEqual({
      behavior: "deny",
      message:
        "The secret request was declined. Continue without it or stop; do not ask for it in chat.",
    });
    expect(
      permissionResult(r, {
        requestId: "req_9",
        decision: "deny",
        message: "not now",
      }),
    ).toEqual({
      behavior: "deny",
      message:
        "not now\n\nThe secret request was declined. Continue without it or stop; do not ask for it in chat.",
    });

    const other = req(
      "mcp__flow__list_projects",
      {},
      {
        suggestions: [
          {
            ...suggestions[0],
            rules: [{ toolName: "mcp__flow__list_projects" }],
          },
        ],
      },
    );
    expect(
      valid([requestDraft(other, { cwd: CWD, mode: "auto" })])[0].data,
    ).toMatchObject({ kind: "mcp", canAlwaysAllow: true });
  });

  it("[docs only] no always-allow when the SDK suppresses the rule", () => {
    const d = requestDraft(
      req(
        "Edit",
        { file_path: `${CWD}/x.go` },
        {
          suggestions: [
            {
              type: "addRules",
              rules: [{ toolName: "Edit" }],
              behavior: "allow",
              destination: "session",
            },
          ],
          suppressAlwaysAllowRule: true,
        },
      ),
      { cwd: CWD, mode: "plan", modeCap: "plan" },
    );
    expect(valid([d])[0].data).toMatchObject({
      kind: "edit",
      path: "x.go",
      canAlwaysAllow: false,
      modeCap: "plan",
    });
  });

  // Only the owner changes the mode: "allow always" never passes a setMode
  // on, whichever mode it names, and a request whose only suggestion is one
  // offers no "always".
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

  it("offers no always-allow when setMode is the only suggestion", () => {
    const r = req(
      "Edit",
      { file_path: `${CWD}/x.go` },
      {
        suggestions: [
          { type: "setMode", mode: "acceptEdits", destination: "session" },
        ],
      },
    );
    expect(
      valid([requestDraft(r, { cwd: CWD, mode: "auto" })])[0].data,
    ).toMatchObject({ canAlwaysAllow: false });
    expect(
      permissionResult(r, { requestId: "req_9", decision: "allow_always" }),
    ).toEqual({ behavior: "allow", updatedInput: r.input });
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
    const declined = {
      behavior: "deny",
      message:
        "The user declined to answer this question. Do not ask it again; continue with your own judgement, or stop and say what you need.",
    };
    const res = questionResult(r, { requestId: "req_9", declined: true });
    expect(res).toEqual(declined);
    expect(res).not.toHaveProperty("interrupt");
    const withAnswers = questionResult(r, {
      requestId: "req_9",
      declined: true,
      answers: [{ questionId: "q0", optionIds: ["o0"] }],
      text: "SHA",
    });
    expect(withAnswers).toEqual(declined);
  });

  it("[docs only] question without answers or text denies as unanswered", () => {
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
    expect(questionResult(r, { requestId: "req_9" })).toEqual({
      behavior: "deny",
      message: "The user did not answer the question.",
    });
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
      message: "split step 2",
    });
  });

  it("a plan approved in plan (a cap of plan) keeps the agent planning", () => {
    const r = req("ExitPlanMode", { plan: "# Plan" });
    expect(
      planResult(r, { requestId: "req_9", decision: "approved", mode: "plan" }),
    ).toEqual({
      behavior: "deny",
      message:
        "The owner approved the plan. This session stays in plan mode: do not implement it, end your turn.",
    });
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

  it("shortens a tool input only past the line limit, as the first part of its JSON", () => {
    const tr = translator();
    const small = valid(
      tr.translate(
        assistant("msg_Y", [
          {
            type: "tool_use",
            id: "toolu_Y",
            name: "Write",
            input: { file_path: "/a", content: "x".repeat(100_000) },
          },
        ]),
      ).drafts,
    );
    expect((small[0].data as { input: unknown }).input).toMatchObject({
      file_path: "/a",
    });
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

  it("caps a pass-through raw as the first 16 KiB of its JSON", () => {
    const tr = translator();
    const pt = valid(
      tr.translate({
        type: "system",
        subtype: "novel",
        blob: "x".repeat(100_000),
        uuid: U,
        session_id: SID,
      } as unknown as SDKMessage).drafts,
    )[0].data as { raw: string; rawTruncated: boolean };
    expect(pt.rawTruncated).toBe(true);
    expect(byteLength(pt.raw)).toBe(CAP);
  });

  it("keeps every line under the host's limit, measured as Go re-encodes it", () => {
    const text = "<&>".repeat(400_000);
    const line =
      fitDraft({
        kind: "assistant.text",
        data: { blockId: "b", text },
      }) ?? "";
    expect(goSize(line)).toBeLessThanOrEqual(LINE_BUDGET);
    expect(draftErrors(JSON.parse(line))).toEqual([]);
  });

  it("review 10: an oversized tool row shortens its summary first and always flags a changed input", () => {
    const huge = "<".repeat(400_000);
    // The command alone is over the limit: cutting it is enough, the input
    // (small) stays as it was.
    const a = JSON.parse(
      fitDraft({
        kind: "tool.started",
        data: {
          toolId: "t",
          name: "Bash",
          kind: "bash",
          command: huge,
          input: { n: 1 },
        },
      }) ?? "",
    ) as {
      data: { command: string; input: unknown; inputTruncated?: boolean };
    };
    expect(byteLength(a.data.command)).toBeLessThanOrEqual(CAP);
    expect(a.data.input).toEqual({ n: 1 });
    expect(a.data.inputTruncated).toBeUndefined();
    // Input and an unknown big field: whatever changes the input sets the flag.
    const b = JSON.parse(
      fitDraft({
        kind: "tool.started",
        data: {
          toolId: "t",
          name: "X",
          kind: "other",
          input: { a: huge, b: huge, c: huge },
        },
      }) ?? "",
    ) as EventDraft;
    expect(goSize(JSON.stringify(b))).toBeLessThanOrEqual(LINE_BUDGET);
    expect(b.data).toMatchObject({ inputTruncated: true });
    expect(draftErrors(b)).toEqual([]);
  });

  it("review 10: a request is never swapped for a notice; a notice keeps the command id", () => {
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

describe("review findings in the translator", () => {
  const echoed = (uuid: string, over: Record<string, unknown> = {}) =>
    result({ user_message_uuid: uuid, user_message_uuids: [uuid], ...over });

  it("review 2: a zeroed error result moves no totals; the next turn's cost is its own", () => {
    const tr = translator();
    tr.translate(echoed(U, { total_cost_usd: 0.5 }), turn());
    const crash = tr.translate(
      echoed(U, {
        subtype: "error_during_execution",
        is_error: true,
        errors: ["x"],
        total_cost_usd: 0,
      }),
      turn(),
    ).drafts;
    expect(crash.at(-1)?.data).not.toHaveProperty("costUsd");
    const next = tr.translate(
      echoed(U, { total_cost_usd: 0.6 }),
      turn(),
    ).drafts;
    expect(next.at(-1)?.data).toMatchObject({ costUsd: 0.1 });
  });

  it("review 3: a foreign result moves no totals; its spend lands in the next turn that ends", () => {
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

  it("review 4: once the CLI stamps frames, an unstamped result is foreign unless zeroed", () => {
    const tr = translator();
    tr.translate({
      ...assistant("msg_s", [{ type: "text", text: "x" }]),
      user_message_uuid: U,
    });
    expect(tr.translate(result(), turn()).endsTurn).toBe(false);
    expect(
      tr.translate(
        result({
          subtype: "error_during_execution",
          is_error: true,
          errors: [],
          total_cost_usd: 0,
        }),
        turn(),
      ).endsTurn,
    ).toBe(true);
    // A CLI that never stamps: the unstamped result is the running turn's.
    expect(translator().translate(result(), turn()).endsTurn).toBe(true);
  });

  it("an unstamped result before Claude Code started the turn's message is foreign unless zeroed", () => {
    // A fresh process that has stamped nothing yet: without the lifecycle's
    // word this result would be the turn's.
    const tr = translator();
    const early = tr.translate(
      result({ total_cost_usd: 0, duration_ms: 10 }),
      turn({ unstarted: true }),
    );
    expect(early.endsTurn).toBe(false);
    expect(early.drafts.map((d) => d.kind)).toEqual(["provider.passthrough"]);
    // A crash or startup failure before the message started still ends it.
    expect(
      tr.translate(
        result({
          subtype: "error_during_execution",
          is_error: true,
          errors: [],
          total_cost_usd: 0,
        }),
        turn({ unstarted: true }),
      ).endsTurn,
    ).toBe(true);
    expect(tr.translate(result(), turn({ unstarted: false })).endsTurn).toBe(
      true,
    );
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
    const zero = result({
      ...notice,
      subtype: "error_during_execution",
      is_error: true,
      errors: [],
      total_cost_usd: 0,
    });
    expect(translator().translate(zero, turn()).endsTurn).toBe(false);
    // A crashed worker's zeroed result, with no origin, still ends it.
    const crash = result({
      subtype: "error_during_execution",
      is_error: true,
      errors: [],
      total_cost_usd: 0,
    });
    expect(translator().translate(crash, turn()).endsTurn).toBe(true);
    // One stamped with the turn's message is its own, whatever its origin.
    expect(translator().translate(echoed(U, notice), turn()).endsTurn).toBe(
      true,
    );
    // A turn Claude Code began for the notification ends with it.
    expect(
      translator().translate(
        result(notice),
        turn({ provider: true, uuids: new Set() }),
      ).endsTurn,
    ).toBe(true);
  });

  it("review 8: two streams at once keep their own message ids", () => {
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

  it("review 9: after a resume, Task changes are not emitted until a whole list arrives", () => {
    const tr = new Translator({
      cwd: CWD,
      mode: () => "auto",
      resumed: true,
      now: () => 0,
    });
    tr.translate(
      assistant("msg_u", [
        {
          type: "tool_use",
          id: "toolu_U",
          name: "TaskUpdate",
          input: { taskId: "7", status: "completed" },
        },
      ]),
    );
    const upd = tr.translate(
      toolResult("toolu_U", "ok", {
        structured: { success: true, taskId: "7", updatedFields: ["status"] },
      }),
      turn(),
    ).drafts;
    expect(upd.map((d) => d.kind)).toEqual(["tool.finished"]);
    tr.translate(
      assistant("msg_l", [
        { type: "tool_use", id: "toolu_L", name: "TaskList", input: {} },
      ]),
    );
    const list = valid(
      tr.translate(
        toolResult("toolu_L", "1 task", {
          structured: {
            tasks: [
              { id: "7", subject: "Ship", status: "completed", blockedBy: [] },
            ],
          },
        }),
        turn(),
      ).drafts,
    );
    expect(list[1]).toEqual({
      kind: "todo.updated",
      data: { items: [{ id: "7", text: "Ship", status: "completed" }] },
    });
  });

  it("review 11 and 12: a user message's other blocks and a subagent's todo update keep the parent tool", () => {
    const tr = translator();
    const m = toolResult("toolu_q", "ok", { parent: "toolu_A" });
    (m.message.content as unknown[]).push({ type: "text", text: "note" });
    const out = tr.translate(m, turn()).drafts;
    expect(out.map((d) => [d.kind, d.parentTool])).toEqual([
      ["tool.finished", "toolu_A"],
      ["provider.passthrough", "toolu_A"],
    ]);
    // The todo update follows the open tool's parent when the result has none.
    tr.translate(
      assistant(
        "msg_t",
        [
          {
            type: "tool_use",
            id: "toolu_C2",
            name: "TaskCreate",
            input: { subject: "S", description: "d" },
          },
        ],
        "toolu_A",
      ),
    );
    const created = tr.translate(
      toolResult("toolu_C2", "ok", {
        structured: { task: { id: "1", subject: "S" } },
      }),
      turn(),
    ).drafts;
    expect(created.map((d) => [d.kind, d.parentTool])).toEqual([
      ["tool.finished", "toolu_A"],
      ["todo.updated", "toolu_A"],
    ]);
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

  it("only a request status that names no message, once the CLI stamps, is one", () => {
    const tr = translator();
    expect(tr.selfStarted(status("requesting"))).toBe(false);
    stamped(tr);
    init(tr);
    expect(tr.selfStarted(status("requesting"))).toBe(true);
    expect(
      tr.selfStarted(status("requesting", { user_message_uuids: [] })),
    ).toBe(true);
    expect(
      tr.selfStarted(status("requesting", { user_message_uuids: [U] })),
    ).toBe(false);
    expect(tr.selfStarted(status("requesting", { user_message_uuid: U }))).toBe(
      false,
    );
    expect(tr.selfStarted(status("compacting"))).toBe(false);
    expect(tr.selfStarted(status(null))).toBe(false);
    expect(
      tr.selfStarted({
        type: "system",
        subtype: "init",
        uuid: U,
        session_id: SID,
      } as unknown as SDKMessage),
    ).toBe(false);
  });

  it("a status counts only with an init since the last result", () => {
    const tr = translator();
    stamped(tr);
    // A stray status, no init before it: it would open a turn nothing ends.
    expect(tr.selfStarted(status("requesting"))).toBe(false);
    init(tr);
    expect(tr.selfStarted(status("requesting"))).toBe(true);
    // The result closes what the init began: a status after it is stray.
    tr.translate(result({ user_message_uuids: [U] }), turn());
    expect(tr.selfStarted(status("requesting"))).toBe(false);
  });

  it("asking changes nothing", () => {
    const tr = translator();
    expect(
      tr.selfStarted(status("requesting", { user_message_uuids: [U] })),
    ).toBe(false);
    expect(tr.selfStarted(status("requesting"))).toBe(false);
  });

  it("its unstamped result ends it with its own cost and models", () => {
    const tr = translator();
    const mu = (cost: number) => ({
      "claude-opus-5-5": {
        inputTokens: cost * 1000,
        outputTokens: cost * 100,
        cacheReadInputTokens: 0,
        cacheCreationInputTokens: 0,
        webSearchRequests: 0,
        costUSD: cost,
        contextWindow: 1,
        maxOutputTokens: 1,
      },
    });
    stamped(tr);
    tr.translate(
      result({
        user_message_uuids: [U],
        total_cost_usd: 0.3,
        modelUsage: mu(0.3),
      }),
      turn(),
    );
    const t = tr.translate(
      result({ total_cost_usd: 0.5, modelUsage: mu(0.5) }),
      turn({ uuids: new Set(), provider: true }),
    );
    expect(t.endsTurn).toBe(true);
    const ended = valid(t.drafts).at(-1);
    expect(ended?.kind).toBe("turn.ended");
    expect(ended?.data).toMatchObject({
      outcome: "completed",
      origin: "provider",
      costUsd: 0.2,
      provider: "claude",
      model: "claude-opus-5-5",
      models: [
        {
          model: "claude-opus-5-5",
          inputTokens: 200,
          outputTokens: 20,
          costUsd: 0.2,
        },
      ],
    });
  });

  it("the end of a turn a message joined is not marked", () => {
    const tr = translator();
    stamped(tr);
    const t = tr.translate(
      result({ user_message_uuids: [U] }),
      turn({ provider: false }),
    );
    expect(t.endsTurn).toBe(true);
    const ended = valid(t.drafts).at(-1);
    expect(ended?.kind).toBe("turn.ended");
    expect(ended?.data).not.toHaveProperty("origin");
  });

  it("a stamped result is not its own", () => {
    const tr = translator();
    stamped(tr);
    const t = tr.translate(
      result({ user_message_uuid: U, user_message_uuids: [U] }),
      turn({ uuids: new Set(), provider: true }),
    );
    expect(t.endsTurn).toBe(false);
    expect(valid(t.drafts)[0]).toMatchObject({
      kind: "provider.passthrough",
      data: { name: "result" },
    });
  });
});

describe("user messages passed through", () => {
  const png = Buffer.from([0x89, 0x50, 0x4e, 0x47, 0x0d, 0x0a, 0x1a, 0x0a, 7]);
  const data = png.toString("base64");
  const image = {
    type: "image",
    source: { type: "base64", media_type: "image/png", data },
  };

  it("carry no image bytes: a replay with an image after its turn ended", () => {
    const tr = translator();
    const replay = {
      type: "user",
      uuid: U,
      session_id: SID,
      parent_tool_use_id: null,
      isReplay: true,
      message: {
        role: "user",
        content: [image, { type: "text", text: "look" }],
      },
    } as unknown as SDKMessage;
    const drafts = valid(tr.translate(replay, undefined).drafts);
    expect(drafts).toHaveLength(1);
    expect(drafts[0].kind).toBe("provider.passthrough");
    const line = JSON.stringify(drafts[0]);
    expect(line).not.toContain(data);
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

  it("strip images nested in tool_result content too", () => {
    const m = {
      type: "user",
      uuid: U,
      session_id: SID,
      parent_tool_use_id: null,
      message: {
        role: "user",
        content: [{ type: "tool_result", tool_use_id: "t", content: [image] }],
      },
    } as unknown as SDKUserMessage;
    const out = withoutImageData(m);
    expect(JSON.stringify(out)).not.toContain(data);
    expect(JSON.stringify(m)).toContain(data);
    expect(JSON.stringify(out)).toContain(`"bytes":${png.length}`);
  });
});

describe("how a passed-through message shows", () => {
  const base = { uuid: U, session_id: SID };
  const shown = (m: object) =>
    valid(translator().translate(m as SDKMessage).drafts).map((d) => [
      d.kind,
      (d.data as { display?: string }).display,
    ]);
  const user = (content: unknown) =>
    shown({
      ...base,
      type: "user",
      parent_tool_use_id: null,
      message: { role: "user", content },
    });
  const text = (t: string) => ({ type: "text", text: t });
  const MARKER = "[Request interrupted by user]";
  const hidden = [["provider.passthrough", "hidden"]];
  const row = [["provider.passthrough", "row"]];

  it("hides a queued command's lifecycle", () => {
    for (const state of ["started", "completed"]) {
      expect(
        shown({ ...base, type: "command_lifecycle", command_uuid: U, state }),
      ).toEqual(hidden);
    }
  });

  it("hides a rate limit check that passed; a refusal or warning is a notice", () => {
    const limit = (status: string) =>
      shown({ ...base, type: "rate_limit_event", rate_limit_info: { status } });
    expect(limit("allowed")).toEqual(hidden);
    expect(limit("allowed_warning")).toEqual([["notice", undefined]]);
    expect(limit("rejected")).toEqual([["notice", undefined]]);
    // A status Flow does not know, and an event over the cap.
    expect(limit("brand_new")).toEqual(hidden);
    expect(
      shown({
        ...base,
        type: "rate_limit_event",
        rate_limit_info: { status: "allowed", extra: "x".repeat(CAP) },
      }),
    ).toEqual(hidden);
  });

  it("hides a user message that is only the interrupt marker", () => {
    expect(user(MARKER)).toEqual(hidden);
    expect(user([text(` ${MARKER}\n`)])).toEqual(hidden);
    expect(
      user([text(MARKER), text("[Request interrupted by user for tool use]")]),
    ).toEqual(hidden);
    // What is left of a message beside its tool result.
    expect(
      user([
        { type: "tool_result", tool_use_id: "t", content: "x" },
        text(MARKER),
      ]),
    ).toEqual([["tool.finished", undefined], ...hidden]);
  });

  it("keeps the row of a user message with anything else in it", () => {
    expect(user([text(MARKER), text("and more")])).toEqual(row);
    expect(user(`${MARKER} and more`)).toEqual(row);
    expect(user([text(MARKER), { type: "document" }])).toEqual(row);
    expect(user([])).toEqual(row);
    expect(user("")).toEqual(row);
    // Over the cap: the marker cannot be read.
    expect(
      shown({
        ...base,
        type: "user",
        parent_tool_use_id: null,
        message: { role: "user", content: MARKER },
        extra: "x".repeat(CAP),
      }),
    ).toEqual(row);
  });

  it("marks the live thinking estimate, also one over the cap", () => {
    const estimate = {
      ...base,
      type: "system",
      subtype: "thinking_tokens",
      estimated_tokens: 120,
    };
    const thinking = [["provider.passthrough", "thinking"]];
    expect(shown(estimate)).toEqual(thinking);
    expect(shown({ ...estimate, extra: "x".repeat(CAP) })).toEqual(thinking);
  });

  describe("one thinking estimate per phase", () => {
    const estimate = (n: number) =>
      ({
        ...base,
        type: "system",
        subtype: "thinking_tokens",
        estimated_tokens: n,
      }) as unknown as SDKMessage;
    const turn = () => ({
      uuids: new Set<string>(),
      interrupted: false,
      denied: new Set<string>(),
    });
    const kinds = (
      t: Translator,
      m: SDKMessage,
      of?: ReturnType<typeof turn>,
    ) => valid(t.translate(m, of).drafts).map((d) => d.kind);

    it("drops the estimates after a phase's first", () => {
      const t = translator();
      const a = turn();
      expect(kinds(t, estimate(2), a)).toEqual(["provider.passthrough"]);
      expect(kinds(t, estimate(5), a)).toEqual([]);
      expect(kinds(t, estimate(9), a)).toEqual([]);
    });

    it("logs one again once the agent did something else", () => {
      const t = translator();
      const a = turn();
      kinds(t, estimate(2), a);
      expect(
        kinds(t, assistant("msg_A", [{ type: "text", text: "hi" }]), a),
      ).toContain("assistant.text");
      expect(kinds(t, estimate(3), a)).toEqual(["provider.passthrough"]);
      expect(kinds(t, estimate(4), a)).toEqual([]);
    });

    it("stays in the phase through the CLI's bookkeeping and live frames", () => {
      const t = translator();
      const a = turn();
      kinds(t, estimate(2), a);
      expect(
        kinds(
          t,
          {
            ...base,
            type: "rate_limit_event",
            rate_limit_info: { status: "allowed" },
          } as unknown as SDKMessage,
          a,
        ),
      ).toEqual(["provider.passthrough"]);
      expect(
        kinds(
          t,
          {
            ...base,
            type: "tool_progress",
            tool_use_id: "toolu_1",
            parent_tool_use_id: null,
            elapsed_time_seconds: 1,
          } as unknown as SDKMessage,
          a,
        ),
      ).toEqual(["tool.progress"]);
      expect(kinds(t, estimate(3), a)).toEqual([]);
    });

    it("logs one for each turn", () => {
      const t = translator();
      expect(kinds(t, estimate(2), turn())).toEqual(["provider.passthrough"]);
      expect(kinds(t, estimate(2), turn())).toEqual(["provider.passthrough"]);
    });
  });

  it("leaves every other message its row", () => {
    expect(
      shown({ ...base, type: "system", subtype: "workspace_indexed" }),
    ).toEqual(row);
    expect(
      shown({ ...base, type: "command_lifecycle", subtype: "other" }),
    ).toEqual(row);
  });
});

describe("context window", () => {
  const base = { uuid: U, session_id: SID };

  function answer(
    id: string,
    usage: Record<string, number>,
    parent: string | null = null,
  ): SDKAssistantMessage {
    const m = assistant(id, [{ type: "text", text: "Hi." }], parent);
    (m.message as unknown as { usage: unknown }).usage = usage;
    return m;
  }

  function compacted(post: number): SDKMessage {
    return {
      ...base,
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

  it("only a changed value goes out", () => {
    const tr = translator();
    const usage = { input_tokens: 10, cache_read_input_tokens: 90 };
    tr.translate(answer("msg_1", usage), turn());
    const same = valid(tr.translate(answer("msg_1", usage), turn()).drafts);
    expect(same.map((d) => d.kind)).toEqual(["assistant.text"]);
    const changed = valid(
      tr.translate(
        answer("msg_2", { input_tokens: 20, cache_read_input_tokens: 90 }),
        turn(),
      ).drafts,
    );
    expect(changed.at(-1)).toEqual({
      kind: "context.updated",
      data: { tokens: 110 },
    });
    expect(changed.filter((d) => d.kind === "context.updated")).toHaveLength(1);
  });

  it("a subagent's answer and an answer without usage never report", () => {
    const tr = translator();
    const sub = valid(
      tr.translate(answer("msg_s", { input_tokens: 500 }, "toolu_1"), turn())
        .drafts,
    );
    expect(sub.some((d) => d.kind === "context.updated")).toBe(false);
    const bare = valid(
      tr.translate(assistant("msg_b", [{ type: "text", text: "x" }]), turn())
        .drafts,
    );
    expect(bare.some((d) => d.kind === "context.updated")).toBe(false);
    const zero = valid(
      tr.translate(answer("msg_z", { input_tokens: 0 }), turn()).drafts,
    );
    expect(zero.some((d) => d.kind === "context.updated")).toBe(false);
  });

  it("carries the limit only while the closure knows one", () => {
    let limit: number | undefined = 367000.4;
    const tr = translator({ contextLimit: () => limit });
    const known = valid(
      tr.translate(answer("msg_1", { input_tokens: 100 }), turn()).drafts,
    );
    expect(known.at(-1)).toEqual({
      kind: "context.updated",
      data: { tokens: 100, limit: 367000 },
    });
    limit = undefined;
    const unknown = valid(
      tr.translate(answer("msg_2", { input_tokens: 200 }), turn()).drafts,
    );
    expect(unknown.at(-1)).toEqual({
      kind: "context.updated",
      data: { tokens: 200 },
    });
    expect(unknown.at(-1)?.data).not.toHaveProperty("limit");
  });

  it("a compaction reports the size after it", () => {
    const tr = translator({ contextLimit: () => 367000 });
    const out = valid(tr.translate(compacted(42000)).drafts);
    expect(out.map((d) => d.kind)).toEqual(["notice", "context.updated"]);
    expect(out[1]).toEqual({
      kind: "context.updated",
      data: { tokens: 42000, limit: 367000 },
    });
    const none = valid(tr.translate(compacted(0)).drafts);
    expect(none.map((d) => d.kind)).toEqual(["notice"]);
  });

  it("a changed limit reports the last size again, an unchanged one nothing", () => {
    let limit: number | undefined;
    const tr = translator({ contextLimit: () => limit });
    // No size known yet: a limit alone says nothing.
    limit = 367000;
    expect(tr.contextLimitChanged()).toBeUndefined();
    limit = undefined;
    tr.translate(answer("msg_1", { input_tokens: 100 }), turn());
    expect(tr.contextLimitChanged()).toBeUndefined();
    limit = 367000;
    expect(valid([tr.contextLimitChanged()!])).toEqual([
      { kind: "context.updated", data: { tokens: 100, limit: 367000 } },
    ]);
    expect(tr.contextLimitChanged()).toBeUndefined();
    // The same size under another limit is a change for an answer too.
    limit = 967000;
    const out = valid(
      tr.translate(answer("msg_2", { input_tokens: 100 }), turn()).drafts,
    );
    expect(out.at(-1)).toEqual({
      kind: "context.updated",
      data: { tokens: 100, limit: 967000 },
    });
    expect(tr.contextLimitChanged()).toBeUndefined();
    const ended = valid(tr.translate(result(), turn()).drafts).at(-1);
    expect((ended?.data as { context?: unknown }).context).toEqual({
      tokens: 100,
      limit: 967000,
    });
  });

  it("turn.ended carries the last value, none when nothing was reported", () => {
    const quiet = translator();
    const bare = valid(quiet.translate(result(), turn()).drafts).at(-1);
    expect(bare?.kind).toBe("turn.ended");
    expect(bare?.data).not.toHaveProperty("context");

    const tr = translator({ contextLimit: () => 400000 });
    tr.translate(answer("msg_1", { input_tokens: 100 }), turn());
    tr.translate(compacted(50), turn());
    tr.endQuery();
    const ended = valid(tr.translate(result(), turn()).drafts).at(-1);
    expect(ended?.kind).toBe("turn.ended");
    expect((ended?.data as { context?: unknown }).context).toEqual({
      tokens: 50,
      limit: 400000,
    });
  });
});
