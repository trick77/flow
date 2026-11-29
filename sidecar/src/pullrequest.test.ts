import { describe, expect, it } from "vitest";

import { fixtureLines } from "./testing/schema.js";
import { pullRequestRef } from "./tools.js";

interface Case {
  case: string;
  command: string;
  output: string;
  out: { repo: string; number: number } | null;
}

// One fixture for both adapters: the Go rule
// (backend/internal/adapterkit/pullrequest.go) reads the same lines.
const cases = fixtureLines<Case>("pullrequest.jsonl");

describe("shared pull request fixture", () => {
  it("names the pull request gh pr create printed, and nothing else", () => {
    for (const c of cases) {
      expect(pullRequestRef(c.command, c.output), c.case).toEqual(
        c.out ?? undefined,
      );
    }
  });

  it("covers both a match and a command that names nothing", () => {
    expect(cases.some((c) => c.out !== null)).toBe(true);
    expect(cases.some((c) => c.out === null)).toBe(true);
  });
});
