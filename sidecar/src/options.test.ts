// The MCP servers a start line carries: the stdio flow server and the
// project's central http servers, checked and handed to the SDK. And the hook
// that keeps the lead's tools from subagents.

import type { HookInput } from "@anthropic-ai/claude-agent-sdk";
import { afterEach, beforeEach, describe, expect, it } from "vitest";

import {
  buildOptions,
  parseStartSpec,
  type QueryState,
  type StartSpec,
} from "./options.js";
import { FakeFlowd } from "./testing/flowd.js";

const SID = "0193a8f2-5d1e-7c3a-9b2e-6f1d2a3b4c5d";

const flow = {
  type: "stdio",
  command: "/opt/flow/bin/flowd",
  args: ["mcp"],
  env: { BACKEND_MCP_TOKEN: "t" },
};

const github = {
  type: "http",
  url: "https://api.githubcopilot.com/mcp/",
  headers: { Authorization: "Bearer secret" },
};

function base(over: Record<string, unknown> = {}): Record<string, unknown> {
  return {
    sessionId: SID,
    resume: false,
    cwd: "/w",
    mode: "auto",
    claudeExecutable: "/usr/local/bin/claude",
    settingsPath: "/etc/flow/claude-settings.json",
    ...over,
  };
}

function start(over: Record<string, unknown> = {}): StartSpec {
  const spec = parseStartSpec(base(over));
  if (typeof spec === "string") throw new Error(spec);
  return spec;
}

function state(): QueryState {
  return {
    resume: false,
    mode: "auto",
    canUseTool: async () => ({ behavior: "allow", updatedInput: {} }),
    lostAgents: () => new Set<string>(),
    sessionCrons: async () => {},
    env: {},
    stderr: () => {},
  };
}

describe("start line fields", () => {
  it("refuses an unknown field by its name", () => {
    for (const name of ["guardSokcet", "toString"]) {
      expect(parseStartSpec(base({ [name]: "/run/guard.sock" }))).toBe(name);
    }
  });

  it("refuses an unknown field of an agent or of the subagent policy", () => {
    const helper = { description: "d", prompt: "p", model: "m" };
    expect(
      parseStartSpec(
        base({ agents: { helper: { ...helper, disallowedTool: ["Bash"] } } }),
      ),
    ).toBe("agents");
    expect(
      parseStartSpec(
        base({ subagentPolicy: { inherit: [], model: "m", efort: "low" } }),
      ),
    ).toBe("subagentPolicy");
  });

  it("accepts every field the host writes", () => {
    // The JSON tags of claude.StartSpec (backend/internal/host/claude/start.go).
    const line = {
      sessionId: SID,
      resume: false,
      cwd: "/w",
      mode: "auto",
      modeCap: "auto",
      model: "m",
      effort: "high",
      claudeAuth: "subscription_login",
      claudeExecutable: "/usr/local/bin/claude",
      settingsPath: "/etc/flow/claude-settings.json",
      settings: { sandbox: { enabled: false } },
      mcpServers: { flow: { type: "stdio", command: "/opt/flow/bin/flowd" } },
      additionalDirectories: ["/w2"],
      appendSystemPrompt: "note",
      ownerPrompt: "owner",
      rolePrompt: "role",
      agents: { helper: { description: "d", prompt: "p", model: "m" } },
      subagentPolicy: { inherit: [], model: "m" },
      specSession: true,
      chat: true,
      fromSpec: true,
      forkOf: "0193a8f2-5d1e-7c3a-9b2e-6f1d2a3b4c5e",
      version: "1.0.0",
      priorCostUsd: 1,
      priorModelUsage: [{ model: "m", inputTokens: 1, outputTokens: 1 }],
      attachmentsDir: "/a",
      admitSocket: "/run/admit.sock",
      guardSocket: "/run/guard.sock",
      deploySocket: "/run/guard.sock",
    } satisfies Required<StartSpec>;
    expect(parseStartSpec(line)).toEqual(line);
  });
});

describe("lead only hook", () => {
  const STATUS = "mcp__flow__deploy_status";

  function matcher(over: Record<string, unknown> = {}) {
    return buildOptions(start(over), state()).hooks?.PreToolUse?.find((m) =>
      m.matcher?.split("|").includes(STATUS),
    );
  }

  function call(
    tool: string,
    over: Record<string, unknown>,
    spec: Record<string, unknown> = {},
  ) {
    const hook = matcher(spec)?.hooks[0];
    if (hook === undefined) throw new Error("no lead only hook");
    return hook(
      {
        session_id: SID,
        transcript_path: "/t",
        cwd: "/w",
        hook_event_name: "PreToolUse",
        tool_name: tool,
        tool_input: {},
        tool_use_id: "toolu_1",
        ...over,
      } as HookInput,
      "toolu_1",
      { signal: new AbortController().signal },
    );
  }

  it.each(["plan"])(
    "allows the main thread's deploy_status in mode %s",
    async (permission_mode) => {
      expect(await call(STATUS, { permission_mode })).toEqual({
        hookSpecificOutput: {
          hookEventName: "PreToolUse",
          permissionDecision: "allow",
        },
      });
    },
  );

  // A type Flow does not define: it has no disallowedTools of Flow's.
  it.each([
    ["mcp__flow__deploy", "Only the lead deploys."],
    [STATUS, "Only the lead reads deploys."],
    ["mcp__flow__end_session", "Only the lead ends sessions."],
  ])("refuses a subagent's %s", async (tool, reason) => {
    expect(matcher()?.matcher?.split("|")).toContain(tool);
    expect(
      await call(tool, {
        permission_mode: "auto",
        agent_id: "agent_1",
        agent_type: "general-purpose",
      }),
    ).toEqual({
      hookSpecificOutput: {
        hookEventName: "PreToolUse",
        permissionDecision: "deny",
        permissionDecisionReason: reason,
      },
    });
  });

  it.each(["mcp__flow__deploy", "mcp__flow__end_session"])(
    "leaves the main thread's %s undecided",
    async (tool) => {
      expect(await call(tool, { permission_mode: "auto" })).toEqual({});
    },
  );

  describe("the main thread's deploy with a host to ask", () => {
    let f: FakeFlowd;
    beforeEach(async () => {
      f = await FakeFlowd.start();
    });
    afterEach(async () => {
      await f.stop();
    });
    const target = { server: "s", project: "p", service: "w" };
    const deploy = (over: Record<string, unknown> = {}) =>
      call(
        "mcp__flow__deploy",
        {
          permission_mode: "auto",
          tool_input: { ...target, version: "1.2.3" },
          ...over,
        },
        { deploySocket: f.path },
      );

    it.each([
      ["allows it when the session released it", { released: true }, "allow"],
      ["leaves it undecided when not", { released: false }, undefined],
      ["leaves it undecided on a bad answer", undefined, undefined],
    ])("%s", async (_name, answer, want) => {
      const p = deploy();
      const c = await f.next();
      expect(c.req).toEqual({
        id: "deploy",
        op: "deploy_check",
        deploy: { ...target, version: "1.2.3" },
      });
      c.answer({ id: "deploy", deploy: answer });
      expect(await p).toEqual(
        want === undefined
          ? {}
          : {
              hookSpecificOutput: {
                hookEventName: "PreToolUse",
                permissionDecision: want,
              },
            },
      );
    });

    // Never asked, so the fake host that answers nobody would hang these.
    it.each([
      ["another mode", { permission_mode: "default" }],
      [
        "no version",
        { tool_input: { server: "s", project: "p", service: "w" } },
      ],
      [
        "no service",
        { tool_input: { server: "s", project: "p", version: "1" } },
      ],
    ])("does not ask with %s", async (_name, over) => {
      expect(await deploy(over)).toEqual({});
    });

    it("refuses a subagent's without asking", async () => {
      expect(await deploy({ agent_id: "agent_1" })).toMatchObject({
        hookSpecificOutput: { permissionDecision: "deny" },
      });
    });

    it("leaves it undecided when the host is gone", async () => {
      await f.stop();
      expect(await deploy()).toEqual({});
    });
  });

  it("decides no other tool", async () => {
    for (const over of [{}, { agent_id: "agent_1" }]) {
      expect(await call("mcp__flow__get_status", over)).toEqual({});
    }
  });

  it("blocks the call when it fails", () => {
    expect(matcher()?.onFailure).toBe("block");
  });

  it("is not in a chat", () => {
    expect(matcher({ chat: true })).toBeUndefined();
  });
});

describe("mcpServers", () => {
  it("hands an http server to the SDK unchanged next to flow, over initialize", () => {
    const o = buildOptions(
      start({
        mcpServers: {
          flow,
          github,
          bare: { type: "http", url: "https://x.example/mcp" },
        },
      }),
      state(),
    );
    expect(o.mcpServers).toEqual({
      flow,
      github,
      bare: { type: "http", url: "https://x.example/mcp" },
    });
    expect(o.mcpServersDelivery).toBe("initialize");
  });

  it("refuses an http server without a url, with non-string headers or with a command", () => {
    for (const bad of [
      { type: "http" },
      { type: "http", url: "" },
      { type: "http", url: 1 },
      { type: "http", url: "https://x.example", headers: { A: 1 } },
      { type: "http", url: "https://x.example", headers: ["A"] },
      { type: "http", url: "https://x.example", headers: null },
      { type: "http", url: "https://x.example", command: "/bin/sh" },
    ]) {
      expect(parseStartSpec(base({ mcpServers: { flow, x: bad } }))).toBe(
        "mcpServers",
      );
    }
  });

  it("refuses an unknown type and a stdio server without a command", () => {
    for (const bad of [
      { type: "sse", url: "https://x.example" },
      { type: "stdio" },
      { url: "https://x.example" },
      null,
      "flowd",
    ]) {
      expect(parseStartSpec(base({ mcpServers: { x: bad } }))).toBe(
        "mcpServers",
      );
    }
    expect(
      parseStartSpec(base({ mcpServers: { x: { command: "/bin/tools" } } })),
    ).not.toBe("mcpServers");
  });
});
