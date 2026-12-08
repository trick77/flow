import { describe, expect, it } from "vitest";

import {
  fixtureLines,
  fixtureText,
  type FixtureText,
} from "./testing/schema.js";
import { subagentFields } from "./tools.js";

interface Case {
  case: string;
  in: FixtureText;
  out: FixtureText;
}

// One fixture for both adapters: the Go rule
// (backend/internal/opencode/tools.go) reads the same lines.
const cases = fixtureLines<Case>("agenttype.jsonl");

describe("shared agent type fixture", () => {
  it("has cases", () => {
    expect(cases.length).toBeGreaterThan(0);
  });

  it.each(cases)("$case", (c) => {
    const type = fixtureText(c.in);
    expect(subagentFields("Agent", { subagent_type: type }).agentType).toBe(
      fixtureText(c.out),
    );
  });
});
