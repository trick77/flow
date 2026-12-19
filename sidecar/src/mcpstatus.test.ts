import { describe, expect, it } from "vitest";

import { mcpStates, sameStates, withLastDetails } from "./mcpstatus.js";
import type { StartSpec } from "./options.js";

const SPEC: StartSpec["mcpServers"] = {
  flow: { type: "stdio", command: "/opt/flow/bin/flowd", args: ["mcp"] },
  gh: { type: "http", url: "https://gh.example/mcp" },
  zz: { type: "http", url: "https://zz.example/mcp" },
};

describe("mcpStates", () => {
  it("sorts by name, marks central servers, maps tools, errors and unknown statuses", () => {
    expect(
      mcpStates(
        [
          { name: "manual", status: "connected", tools: [] },
          { name: "gh", status: "needs-auth", error: "401", tools: undefined },
          { name: "flow", status: "connected", tools: [{ name: "a" }] },
          { name: "odd", status: "reconnecting" },
          { name: "odd", status: "connected" },
        ],
        SPEC,
      ),
    ).toEqual([
      { name: "flow", status: "connected", central: false, tools: 1 },
      { name: "gh", status: "needs-auth", central: true, error: "401" },
      { name: "manual", status: "connected", central: false, tools: 0 },
      { name: "odd", status: "unknown", central: false },
      { name: "zz", status: "unknown", central: true },
    ]);
  });

  it("without a start spec nothing is central and nothing missing is added", () => {
    expect(mcpStates([{ name: "gh", status: "failed" }], undefined)).toEqual([
      { name: "gh", status: "failed", central: false },
    ]);
  });
});

describe("withLastDetails", () => {
  it("keeps the last error and tools only while the status stays", () => {
    const last = mcpStates(
      [
        { name: "flow", status: "connected", tools: [{ name: "a" }] },
        { name: "gh", status: "failed", error: "401" },
      ],
      SPEC,
    );
    const now = withLastDetails(
      mcpStates(
        [
          { name: "flow", status: "connected" },
          { name: "gh", status: "pending" },
        ],
        SPEC,
      ),
      last,
    );
    expect(now).toEqual([
      { name: "flow", status: "connected", central: false, tools: 1 },
      { name: "gh", status: "pending", central: true },
      { name: "zz", status: "unknown", central: true },
    ]);
    expect(sameStates(now, last)).toBe(false);
    expect(sameStates(withLastDetails(last, last), last)).toBe(true);
  });
});
