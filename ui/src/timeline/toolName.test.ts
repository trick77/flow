import { describe, expect, it } from "vitest";

import { flowToolTarget, mcpName, words } from "./toolName";

describe("mcpName", () => {
  it.each([
    ["mcp__flow__wait_for_sessions", { flow: "wait_for_sessions" }],
    ["flow_create_session", { flow: "create_session" }],
    ["mcp__github__create_issue", { server: "github", tool: "create_issue" }],
    ["mcp__flow__new_thing", { server: "flow", tool: "new_thing" }],
    ["Bash", undefined],
    ["flow_unknown", undefined],
  ])("reads %s", (name, want) => {
    expect(mcpName(name)).toEqual(want);
  });
});

describe("words", () => {
  it("splits snake and kebab names", () => {
    expect(words("create_issue")).toBe("create issue");
    expect(words("list-pull-requests")).toBe("list pull requests");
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
});
