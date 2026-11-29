import { describe, expect, it } from "vitest";

import { capJSON, cutHeadTail } from "./limits.js";
import { fixtureLines } from "./testing/schema.js";
import { displayPath } from "./tools.js";

interface Case {
  case: string;
  fn: "cutHeadTail" | "capJSON" | "displayPath";
  in: unknown;
  cwd?: string;
  max?: number;
  out: unknown;
  truncated?: boolean;
}

// One fixture for both adapters: the Go rules (backend/internal/adapterkit/limits.go) read the same lines.
const cases = fixtureLines<Case>("limits.jsonl");

describe("shared limit fixtures", () => {
  it("cover every rule", () => {
    for (const fn of ["cutHeadTail", "capJSON", "displayPath"]) {
      expect(
        cases.some((c) => c.fn === fn),
        fn,
      ).toBe(true);
    }
  });

  it("keep cutHeadTail", () => {
    for (const c of cases) {
      if (c.fn !== "cutHeadTail") continue;
      const r = cutHeadTail(c.in as string, c.max);
      expect(r.text, c.case).toBe(c.out);
      expect(r.truncated, c.case).toBe(c.truncated);
    }
  });

  it("keep capJSON", () => {
    for (const c of cases) {
      if (c.fn !== "capJSON") continue;
      const r = capJSON(c.in, c.max);
      expect(r.value, c.case).toEqual(c.out);
      expect(r.truncated, c.case).toBe(c.truncated);
    }
  });

  it("keep displayPath", () => {
    for (const c of cases) {
      if (c.fn !== "displayPath") continue;
      expect(displayPath(c.in as string, c.cwd ?? ""), c.case).toBe(c.out);
    }
  });
});
