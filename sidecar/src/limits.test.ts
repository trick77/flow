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

// The same inputs and expected texts as TestCutThinking in
// backend/internal/adapterkit/limits_test.go: the two rules agree byte for byte.
describe("cutThinking", () => {
  const line = "0123456789abcde";
  const lines = (n: number) => `${line}\n`.repeat(n);
  const x = (n: number) => "x".repeat(n);
  const bom = String.fromCodePoint(0xfeff); // 3 bytes
  const table: [name: string, input: string, want: string, cut: boolean][] = [
    ["short", "a thought\n", "a thought\n", false],
    ["at the cap", x(2048), x(2048), false],
    [
      "line boundaries",
      lines(200),
      lines(62) + line + "\n\n…\n\n" + lines(64),
      true,
    ],
    [
      "fence open in the head",
      "```go\n" + lines(100) + "```\n" + lines(100),
      "```go\n" + lines(62) + line + "\n```\n\n…\n\n" + lines(64),
      true,
    ],
    [
      "fence open in the tail",
      lines(100) + "  ```go\n" + lines(100) + "```\n",
      lines(62) + line + "\n\n…\n\n```\n" + lines(64) + "```\n",
      true,
    ],
    [
      "one fence around all",
      "```\n" + lines(200) + "```",
      "```\n" + lines(62) + line + "\n```\n\n…\n\n```\n" + lines(63) + "```",
      true,
    ],
    [
      "tilde fence",
      "~~~\n" + lines(100) + "~~~\n" + lines(100),
      "~~~\n" + lines(62) + line + "\n~~~\n\n…\n\n" + lines(64),
      true,
    ],
    [
      "four backticks",
      "````md\n```go\n" + lines(100) + "```\n````\n" + lines(100),
      "````md\n```go\n" + lines(61) + line + "\n````\n\n…\n\n" + lines(64),
      true,
    ],
    [
      "fence indented four spaces",
      "    ```go\n" + lines(200),
      "    ```go\n" + lines(62) + line + "\n\n…\n\n" + lines(64),
      true,
    ],
    [
      "closer indented four spaces",
      "```go\n" + lines(10) + "    ```\n" + lines(200),
      "```go\n" +
        lines(10) +
        "    ```\n" +
        lines(51) +
        line +
        "\n\n…\n\n" +
        lines(64),
      true,
    ],
    [
      "opener indented with a tab",
      "\t```go\n" + lines(200),
      "\t```go\n" + lines(62) + line + "\n```\n\n…\n\n```\n" + lines(63),
      true,
    ],
    [
      "backticks inside a tilde fence",
      "~~~\n```go\n" + lines(200),
      "~~~\n```go\n" + lines(61) + line + "\n~~~\n\n…\n\n~~~\n" + lines(64),
      true,
    ],
    [
      "closer as the tail's first line",
      "```go\n" + lines(200) + "```\n" + lines(63),
      "```go\n" + lines(62) + line + "\n```\n\n…\n\n" + lines(63),
      true,
    ],
    [
      "closer cut by the head",
      "```go\n" + lines(30) + "```" + " ".repeat(600) + "\n" + lines(100),
      "```go\n" + lines(29) + line + "\n```\n\n…\n\n" + lines(97),
      true,
    ],
    [
      "opener cut by the tail",
      lines(100) + "```" + "y".repeat(600) + "\n" + lines(28) + "```\n",
      lines(62) + line + "\n\n…\n\n```\n" + lines(28) + "```\n",
      true,
    ],
    [
      "closer cut by the tail",
      lines(100) +
        "```\n" +
        lines(10) +
        "```" +
        " ".repeat(600) +
        "\n" +
        lines(28),
      lines(62) + line + "\n\n…\n\n" + lines(28),
      true,
    ],
    [
      "tail starts with a byte order mark",
      lines(100) + bom + lines(64),
      lines(62) + line + "\n\n…\n\n" + bom + lines(64),
      true,
    ],
    [
      "marker longer than the cap",
      "`".repeat(3000),
      "\n\n…\n\n" + "`".repeat(2041),
      true,
    ],
    [
      "long line between short ones",
      "Intro.\n" + x(3000) + "\nDone.",
      "Intro.\n" + x(1013) + "\n\n…\n\n" + x(1015) + "\nDone.",
      true,
    ],
    [
      "multi-byte long line between short ones",
      "Intro.\n" + "ä".repeat(2000) + "\nDone.",
      "Intro.\n" + "ä".repeat(506) + "\n\n…\n\n" + "ä".repeat(508) + "\nDone.",
      true,
    ],
    [
      "opener as the head's last line",
      lines(63) + "```markdown\n" + lines(100) + "```\n" + lines(100),
      lines(62) + line + "\n\n…\n\n" + lines(64),
      true,
    ],
    ["one long line", x(3000), x(1020) + "\n\n…\n\n" + x(1021), true],
    [
      "multi-byte runes",
      "ä".repeat(2000),
      "ä".repeat(510) + "\n\n…\n\n" + "ä".repeat(510),
      true,
    ],
    [
      "newline at the ends only",
      "\n" + x(3000) + "\n",
      "\n" + x(1019) + "\n\n…\n\n" + x(1020) + "\n",
      true,
    ],
  ];
  it.each(table)("%s", (_name, input, want, cut) => {
    const r = cutThinking(input);
    expect(r).toEqual({ text: want, truncated: cut });
    // The mark is a paragraph of its own, once.
    expect(r.text.split("\n\n…\n\n")).toHaveLength(cut ? 2 : 1);
    expect(byteLength(r.text)).toBeLessThanOrEqual(THINKING_CAP);
  });
});
