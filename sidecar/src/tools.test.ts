import { describe, expect, it } from "vitest";

import { fixtureLines } from "./testing/schema.js";
import { subagentFields } from "./tools.js";

interface Case {
  case: string;
  // A text and how often it stands.
  in: [string, number];
  out: [string, number];
}

// One fixture for both adapters: the Go rule
// (backend/internal/opencode/tools.go) reads the same lines.
const cases = fixtureLines<Case>("agenttype.jsonl");

describe("shared agent type fixture", () => {
  it("has cases", () => {
    expect(cases.length).toBeGreaterThan(0);
  });

  it.each(cases)("$case", (c) => {
    const type = c.in[0].repeat(c.in[1]);
    expect(subagentFields("Agent", { subagent_type: type }).agentType).toBe(
      c.out[0].repeat(c.out[1]),
    );
  });
});
