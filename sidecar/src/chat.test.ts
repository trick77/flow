// A chat: the start line's chat flag, the options it starts with, and the tool
// calls it may make (session.ts chatPermission). It answers across all
// projects and changes nothing outside its own directory.

import {
  mkdirSync,
  realpathSync,
  rmSync,
  symlinkSync,
  writeFileSync,
} from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";

import type {
  HookCallback,
  HookInput,
  PermissionResult,
} from "@anthropic-ai/claude-agent-sdk";
import { afterEach, beforeEach, describe, expect, it } from "vitest";

import type { PermissionMode } from "./contract/events.gen.js";
import {
  buildOptions,
  chatPermission,
  chatWrite,
  parseStartSpec,
  type QueryState,
  type StartSpec,
} from "./options.js";

const SID = "0193a8f2-5d1e-7c3a-9b2e-6f1d2a3b4c5d";

// start is a chat's start line data as the host writes it (claude.NewStartSpec):
// no subagents, but fields a hostile host would send too.
function start(over: Record<string, unknown> = {}): StartSpec {
  const spec = parseStartSpec({
    sessionId: SID,
    resume: false,
    cwd: CHAT,
    mode: "auto",
    claudeExecutable: "/usr/local/bin/claude",
    settingsPath: "/etc/flow/claude-settings.json",
    chat: true,
    ...over,
  });
  if (typeof spec === "string") throw new Error(spec);
  return spec;
}

function state(mode: PermissionMode = "plan"): QueryState {
  return {
    resume: false,
    mode,
    canUseTool: async () => ({ behavior: "allow", updatedInput: {} }),
    lostAgents: () => new Set<string>(),
    sessionCrons: async () => {},
    env: {},
    stderr: () => {},
  };
}

let root = "";
let CHAT = "";
beforeEach(() => {
  root = join(
    tmpdir(),
    `flow-chat-${process.pid}-${Math.random().toString(36).slice(2)}`,
  );
  mkdirSync(join(root, "chat"), { recursive: true });
  root = realpathSync(root); // /tmp is a link on some systems
  CHAT = join(root, "chat");
});
afterEach(() => rmSync(root, { force: true, recursive: true }));

describe("parseStartSpec", () => {
  it("takes chat as a boolean and refuses any other", () => {
    expect(start({ chat: true })).toMatchObject({ chat: true });
    expect(start({ chat: false })).toMatchObject({ chat: false });
    for (const bad of ["yes", 1, null, {}]) {
      expect(parseStartSpec({ ...base(), chat: bad })).toBe("chat");
    }
  });
});

function base(): Record<string, unknown> {
  return {
    sessionId: SID,
    resume: false,
    cwd: "/w",
    mode: "auto",
    claudeExecutable: "/usr/local/bin/claude",
    settingsPath: "/etc/flow/claude-settings.json",
  };
}

describe("buildOptions for a chat", () => {
  // A chat with the fields a host might still send: the flow tool server it
  // carries is kept, the subagents are dropped.
  const spec = () =>
    start({
      mcpServers: {
        flow: {
          type: "stdio",
          command: "/opt/flow/bin/flowd",
          args: ["mcp"],
        },
      },
      agents: {
        implementer: {
          description: "Implements a briefed change",
          prompt: "You implement.",
          model: "m",
        },
      },
    });

  it("takes away every tool that could change anything or start anything", () => {
    const o = buildOptions(spec(), state());
    for (const name of [
      "ListAgents",
      "Bash",
      "Edit",
      "MultiEdit",
      "NotebookEdit",
      "Agent",
      "Task",
      "WebFetch",
      "WebSearch",
    ]) {
      expect(o.disallowedTools).toContain(name);
    }
  });

  it("runs no subagents, loads the skills, and never in plan", () => {
    const o = buildOptions(spec(), state("plan"));
    expect(o.agents).toBeUndefined();
    expect(o.settingSources).toEqual(["user"]);
    expect(o.permissionMode).not.toBe("plan");
  });

  it("carries the flow tool server, and none when the spec has none", () => {
    const flow = {
      type: "stdio",
      command: "/opt/flow/bin/flowd",
      args: ["mcp"],
    };
    expect(buildOptions(spec(), state()).mcpServers).toEqual({ flow });
    expect(buildOptions(start(), state()).mcpServers).toBeUndefined();
  });

  it("starts the flow server alone: any other server goes, one without it starts none", () => {
    const flow = {
      type: "stdio",
      command: "/opt/flow/bin/flowd",
      args: ["mcp"],
    };
    const other = {
      type: "stdio",
      command: "/opt/other/bin/tools",
      args: [],
    };
    const both = start({ mcpServers: { flow, other } });
    expect(buildOptions(both, state()).mcpServers).toEqual({ flow });
    const onlyOther = start({ mcpServers: { other } });
    expect(buildOptions(onlyOther, state()).mcpServers).toBeUndefined();
  });

  it("keeps the settings sources a session has", () => {
    const plain = parseStartSpec(base());
    if (typeof plain === "string") throw new Error(plain);
    expect(buildOptions(plain, state()).settingSources).toEqual([
      "user",
      "project",
      "local",
    ]);
  });
});

describe("chatPermission", () => {
  it("lets the read tools, a skill and ToolSearch run", () => {
    for (const name of ["Read", "Grep", "Glob", "Skill", "ToolSearch"]) {
      expect(chatPermission(CHAT, name, { x: 1 })).toEqual({
        behavior: "allow",
        updatedInput: { x: 1 },
      });
    }
  });

  it("lets every tool of the chat's own flow server run", () => {
    for (const name of ["mcp__flow__flow_status", "mcp__flow__usage_costs"]) {
      expect(chatPermission(CHAT, name, { x: 1 })).toEqual({
        behavior: "allow",
        updatedInput: { x: 1 },
      });
    }
  });

  it("writes one bare .svg file name in the chat's own directory", () => {
    for (const p of [join(CHAT, "diagram.svg"), "diagram.svg"]) {
      expect(chatPermission(CHAT, "Write", { file_path: p })).toMatchObject({
        behavior: "allow",
      });
    }
  });

  it("refuses any other name: settings, a subdirectory, another kind, a dot name", () => {
    for (const p of [
      join(CHAT, ".claude", "settings.json"),
      join(CHAT, "sub", "x.svg"),
      join(CHAT, "x.html"),
      join(CHAT, ".x.svg"),
      join(CHAT, "..svg"),
      join(CHAT, "a..svg"),
      CHAT,
    ]) {
      expect(chatPermission(CHAT, "Write", { file_path: p })).toMatchObject({
        behavior: "deny",
      });
    }
  });

  it("refuses a write anywhere else: absolute, .. or without a path", () => {
    for (const p of [
      "/tmp/evil.svg",
      join(CHAT, "..", "evil.svg"),
      join(CHAT, "a", "..", "..", "evil.svg"),
      undefined,
    ]) {
      const r: PermissionResult = chatPermission(CHAT, "Write", {
        file_path: p,
      });
      expect(r).toMatchObject({ behavior: "deny" });
      expect(r).toHaveProperty("message");
    }
  });

  it("refuses a write a symlink carries out of the directory", () => {
    const out = join(root, "out");
    mkdirSync(out);
    writeFileSync(join(out, "kept.svg"), "<svg/>");
    symlinkSync(out, join(CHAT, "link.svg"));
    symlinkSync(out, join(CHAT, "self"));
    expect(
      chatPermission(CHAT, "Write", { file_path: join(CHAT, "link.svg") }),
    ).toMatchObject({ behavior: "deny" });
    expect(chatWrite(CHAT, join(CHAT, "self"))).toBe(false);
    // A link to nothing yet: the write would make its target.
    symlinkSync(join(out, "new.svg"), join(CHAT, "new.svg"));
    expect(chatWrite(CHAT, join(CHAT, "new.svg"))).toBe(false);
  });

  it("denies every other tool at once, no request of any kind", () => {
    for (const [name, input] of [
      ["Bash", { command: "ls" }],
      ["Edit", { file_path: "f", old_string: "a", new_string: "b" }],
      ["Agent", { prompt: "go" }],
      ["Task", { prompt: "go" }],
      ["mcp__other__x", { prompt: "go" }],
      ["mcp__flow", { prompt: "go" }],
      ["mcp__flowx__y", { prompt: "go" }],
      ["TodoWrite", { todos: [] }],
      ["WebFetch", { url: "https://example.com" }],
    ] as [string, Record<string, unknown>][]) {
      const r: PermissionResult = chatPermission(CHAT, name, input);
      expect(r).toMatchObject({ behavior: "deny" });
      expect(r).toHaveProperty("message");
      expect(r).not.toHaveProperty("updatedInput");
    }
  });
});

describe("chatGuardMatcher", () => {
  // pre is a PreToolUse hook input as the SDK sends it.
  const pre = (toolName: string, input: Record<string, unknown>): HookInput =>
    ({
      hook_event_name: "PreToolUse",
      tool_name: toolName,
      tool_input: input,
      tool_use_id: "tu1",
      session_id: SID,
      transcript_path: "/t",
      cwd: CHAT,
    }) as HookInput;
  const opts = () => ({ signal: new AbortController().signal });

  // chatHook is the PreToolUse hook buildOptions carries for a chat: the hard
  // gate, in every permission mode.
  const chatHook = (): HookCallback => {
    const o = buildOptions(start(), state());
    const m = o.hooks?.PreToolUse?.find((h) => h.matcher === ".*");
    if (m === undefined) throw new Error("no chat guard hook");
    expect(m.onFailure).toBe("block");
    return m.hooks[0];
  };

  it("buildOptions carries it for a chat and none for any other session", () => {
    const chat = buildOptions(start(), state());
    expect(chat.hooks?.PreToolUse?.some((h) => h.matcher === ".*")).toBe(true);
    const plain = parseStartSpec(base());
    if (typeof plain === "string") throw new Error(plain);
    const other = buildOptions(plain, state());
    expect(other.hooks?.PreToolUse?.some((h) => h.matcher === ".*")).toBe(
      false,
    );
  });

  it("denies every tool but the read ones and a write of one bare svg", async () => {
    const hook = chatHook();
    for (const [name, input] of [
      ["Bash", { command: "ls" }],
      ["Edit", { file_path: "f", old_string: "a", new_string: "b" }],
      ["mcp__other__x", { prompt: "go" }],
      ["Write", { file_path: "/elsewhere/evil.svg", content: "x" }],
      ["Write", { file_path: join(CHAT, "..", "evil.svg"), content: "x" }],
      [
        "Write",
        { file_path: join(CHAT, ".claude", "settings.json"), content: "x" },
      ],
      ["Write", { file_path: join(CHAT, "sub", "x.svg"), content: "x" }],
      ["Write", { file_path: join(CHAT, "x.html"), content: "x" }],
      ["Write", { file_path: join(CHAT, ".x.svg"), content: "x" }],
    ] as [string, Record<string, unknown>][]) {
      expect(await hook(pre(name, input), "tu1", opts())).toMatchObject({
        hookSpecificOutput: {
          hookEventName: "PreToolUse",
          permissionDecision: "deny",
        },
      });
    }
  });

  it("does not deny the read tools, a skill, ToolSearch, the flow tools or a write inside", async () => {
    const hook = chatHook();
    for (const [name, input] of [
      ["Read", { file_path: "/work/p/repo/f.go" }],
      ["Grep", { pattern: "x" }],
      ["Glob", { pattern: "*" }],
      ["Skill", { skill: "diagram-design" }],
      ["ToolSearch", { query: "costs" }],
      ["mcp__flow__flow_status", {}],
      ["Write", { file_path: join(CHAT, "diagram.svg"), content: "<svg/>" }],
    ] as [string, Record<string, unknown>][]) {
      expect(await hook(pre(name, input), "tu1", opts())).toEqual({});
    }
  });

  it("denies a write a symlink carries out of the directory", async () => {
    const out = join(root, "out");
    mkdirSync(out);
    writeFileSync(join(out, "kept.svg"), "<svg/>");
    symlinkSync(out, join(CHAT, "link.svg"));
    const hook = chatHook();
    expect(
      await hook(
        pre("Write", { file_path: join(CHAT, "link.svg") }),
        "tu1",
        opts(),
      ),
    ).toMatchObject({
      hookSpecificOutput: { permissionDecision: "deny" },
    });
  });
});

describe("chatWrite", () => {
  it("takes one bare .svg name directly in the directory, judged by its real path", () => {
    expect(chatWrite(CHAT, join(CHAT, "a.svg"))).toBe(true);
    expect(chatWrite(CHAT, "a.svg")).toBe(true);
    expect(chatWrite(CHAT, "sub/a.svg")).toBe(false);
    expect(chatWrite(CHAT, join(CHAT, "gone", "a.svg"))).toBe(false);
    expect(chatWrite(CHAT, join(CHAT, "a.html"))).toBe(false);
    expect(chatWrite(CHAT, join(CHAT, ".a.svg"))).toBe(false);
    expect(chatWrite(CHAT, "/elsewhere/a.svg")).toBe(false);
    expect(chatWrite(CHAT, "../a.svg")).toBe(false);
  });
});
