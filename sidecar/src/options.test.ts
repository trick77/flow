// The MCP servers a start line carries: the stdio flow server and the
// project's central http servers, checked and handed to the SDK.

import { describe, expect, it } from "vitest";

import {
  buildOptions,
  parseStartSpec,
  type QueryState,
  type StartSpec,
} from "./options.js";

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

  it("gives a chat only its flow server", () => {
    const o = buildOptions(
      start({ chat: true, mcpServers: { flow, github } }),
      state(),
    );
    expect(o.mcpServers).toEqual({ flow });
  });
});
