import { describe, expect, it } from "vitest";

import { flowToolTarget, mcpName, words } from "./toolName";

describe("mcpName", () => {
  it("knows Flow's tools in Claude's form", () => {
    expect(mcpName("mcp__flow__wait_for_sessions")).toEqual({
      flow: "wait_for_sessions",
    });
  });

  it("knows Flow's tools in OpenCode's form", () => {
    expect(mcpName("flow_create_session")).toEqual({ flow: "create_session" });
  });

  it("reads another server's tool as server and tool", () => {
    expect(mcpName("mcp__github__create_issue")).toEqual({
      server: "github",
      tool: "create_issue",
    });
  });

  it("leaves a Flow server tool it does not know as a plain MCP tool", () => {
    expect(mcpName("mcp__flow__new_thing")).toEqual({
      server: "flow",
      tool: "new_thing",
    });
  });

  it("is undefined for any other tool", () => {
    expect(mcpName("Bash")).toBeUndefined();
    expect(mcpName("flow_unknown")).toBeUndefined();
    expect(mcpName("read")).toBeUndefined();
  });
});

describe("words", () => {
  it("splits snake and kebab names", () => {
    expect(words("create_issue")).toBe("create issue");
    expect(words("list-pull-requests")).toBe("list pull requests");
  });

  it("splits camel names", () => {
    expect(words("getDiagnostics")).toBe("get diagnostics");
  });
});

describe("flowToolTarget", () => {
  it("names a new session by its title and a secret by its name", () => {
    expect(flowToolTarget("create_session", { title: " Fix login " })).toBe(
      "Fix login",
    );
    expect(flowToolTarget("request_secret", { name: "GITHUB_TOKEN" })).toBe(
      "GITHUB_TOKEN",
    );
  });

  it("names nothing for other tools or input it cannot read", () => {
    expect(
      flowToolTarget("wait_for_sessions", { sessions: ["a"] }),
    ).toBeUndefined();
    expect(flowToolTarget("create_session", { title: "" })).toBeUndefined();
    expect(flowToolTarget("create_session", '{"title":')).toBeUndefined();
  });
});
