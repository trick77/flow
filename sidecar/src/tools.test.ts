import { describe, expect, it } from "vitest";

import {
  fixtureLines,
  fixtureText,
  type FixtureText,
} from "./testing/schema.js";
import { inputFacts, lineDiff, subagentFields } from "./tools.js";

describe("lineDiff", () => {
  it("counts the lines outside the common ones", () => {
    expect(lineDiff("a\nb\nc", "a\nx\nc")).toEqual({ added: 1, removed: 1 });
    expect(lineDiff("a\nc", "a\nb1\nb2\nc")).toEqual({ added: 2, removed: 0 });
    expect(lineDiff("a\nb\nc\nd", "a\nd")).toEqual({ added: 0, removed: 2 });
    expect(lineDiff("x\na\ny\nb\nz", "a\nq\nb")).toEqual({
      added: 1,
      removed: 3,
    });
    expect(lineDiff("", "a\nb\n")).toEqual({ added: 2, removed: 0 });
    expect(lineDiff("same", "same")).toEqual({ added: 0, removed: 0 });
  });

  it("counts every line left after head and tail when the diff is too large", () => {
    const old = Array.from({ length: 1001 }, (_, i) => `o${i}`);
    const neu = Array.from({ length: 1001 }, (_, i) => `n${i}`);
    neu[500] = "o500";
    expect(
      lineDiff(["h", ...old, "t"].join("\n"), ["h", ...neu, "t"].join("\n")),
    ).toEqual({ added: 1001, removed: 1001 });
  });
});

describe("inputFacts", () => {
  it("reads an edit's lines off its strings", () => {
    expect(
      inputFacts("Edit", { old_string: "a\nb", new_string: "a\nc\nd" }),
    ).toEqual({ added: 2, removed: 1 });
    expect(
      inputFacts("MultiEdit", {
        edits: [
          { old_string: "a", new_string: "b" },
          { old_string: "c", new_string: "c\nd" },
        ],
      }),
    ).toEqual({ added: 2, removed: 1 });
    expect(inputFacts("Edit", { old_string: "a" })).toBeUndefined();
  });

  it("counts a write's content as added", () => {
    expect(inputFacts("Write", { content: "a\nb\n" })).toEqual({
      added: 2,
      removed: 0,
    });
    expect(inputFacts("Write", { content: "a\nb" })).toEqual({
      added: 2,
      removed: 0,
    });
    expect(inputFacts("Write", { content: "" })).toEqual({
      added: 0,
      removed: 0,
    });
    expect(inputFacts("NotebookEdit", { new_source: "x" })).toBeUndefined();
  });
});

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
