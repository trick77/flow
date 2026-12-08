import { describe, expect, it } from "vitest";

import {
  byteLength,
  capJSON,
  cutHeadTail,
  cutThinking,
  THINKING_CAP,
} from "./limits.js";
import { fixtureLines } from "./testing/schema.js";
import { displayPath } from "./tools.js";
import {
  compactNotification,
  compactProgress,
  compactStarted,
  compactUpdated,
} from "./translate.js";

const FNS = [
  "cutHeadTail",
  "capJSON",
  "displayPath",
  "cutThinking",
  "taskText",
  "taskSummary",
] as const;

interface Case {
  case: string;
  fn: (typeof FNS)[number];
  in: unknown;
  cwd?: string;
  max?: number;
  out: unknown;
  truncated?: boolean;
}

// One fixture for both adapters: the Go rules (backend/internal/adapterkit/limits.go, tasks.go) read the same lines.
const cases = fixtureLines<Case>("limits.jsonl");

// joined is a long text as the fixture writes it: pieces, each with the number of times it stands.
function joined(pieces: unknown): string {
  return (pieces as [string, number][]).map(([s, n]) => s.repeat(n)).join("");
}

describe("shared limit fixtures", () => {
  it("cover every rule", () => {
    for (const fn of FNS) {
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

  it.each(cases.filter((c) => c.fn === "cutThinking"))(
    "keep cutThinking: $case",
    (c) => {
      const r = cutThinking(joined(c.in));
      expect(r).toEqual({ text: joined(c.out), truncated: c.truncated });
      // The mark is a paragraph of its own, once.
      expect(r.text.split("\n\n…\n\n")).toHaveLength(c.truncated ? 2 : 1);
      expect(byteLength(r.text)).toBeLessThanOrEqual(THINKING_CAP);
    },
  );

  it("keep taskText", () => {
    for (const c of cases) {
      if (c.fn !== "taskText") continue;
      const text = joined(c.in);
      const want = joined(c.out);
      const message = {
        description: text,
        workflow_name: text,
        summary: text,
        last_tool_name: text,
        reason: text,
        patch: { description: text },
      } as never;
      expect(compactStarted(message), c.case).toEqual({
        description: want,
        workflow_name: want,
      });
      expect(compactProgress(message), c.case).toEqual({
        summary: want,
        last_tool_name: want,
      });
      expect(compactUpdated(message).patch, c.case).toEqual({
        description: want,
      });
      expect(compactNotification(message).reason, c.case).toBe(want);
    }
  });

  it("keep taskSummary", () => {
    for (const c of cases) {
      if (c.fn !== "taskSummary") continue;
      const text = joined(c.in);
      const want = joined(c.out);
      const message = { summary: text, patch: { error: text } } as never;
      expect(compactNotification(message).summary, c.case).toBe(want);
      expect(compactUpdated(message).patch, c.case).toEqual({ error: want });
    }
  });
});
