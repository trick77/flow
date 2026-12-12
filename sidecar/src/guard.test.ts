import { readFileSync } from "node:fs";

import type { HookInput } from "@anthropic-ai/claude-agent-sdk";
import { afterEach, beforeEach, describe, expect, it } from "vitest";

import { check, guardHook, mayMerge } from "./guard.js";
import { FakeFlowd } from "./testing/flowd.js";

interface MergeCase {
  case: string;
  command: string;
  out: object | null;
}

// The shared fixture the host's Merging is held to: every merge it reads
// must pass the prefilter, or the host is never asked.
const cases: MergeCase[] = readFileSync(
  new URL("../../contract/fixtures/merge.jsonl", import.meta.url),
  "utf8",
)
  .split("\n")
  .filter((l) => l.trim() !== "")
  .map((l) => JSON.parse(l) as MergeCase);

describe("mayMerge", () => {
  it.each(cases.filter((c) => c.out !== null))("asks for $case", (c) => {
    expect(mayMerge(c.command)).toBe(true);
  });
  it("spares the commands that cannot merge", () => {
    for (const c of ["git status", "gh pr view 3"]) {
      expect(mayMerge(c)).toBe(false);
    }
  });
});

function pre(command: string): HookInput {
  return {
    hook_event_name: "PreToolUse",
    tool_name: "Bash",
    tool_input: { command },
    tool_use_id: "tu1",
    session_id: "s",
    transcript_path: "/t",
    cwd: "/w",
  } as HookInput;
}

const opts = () => ({ signal: new AbortController().signal });

let f: FakeFlowd;
beforeEach(async () => {
  f = await FakeFlowd.start();
});
afterEach(async () => {
  await f.stop();
});

describe("guardHook", () => {
  it("denies with the host's sentence", async () => {
    const p = guardHook(f.path)(pre("gh pr merge 3"), "tu1", opts());
    const c = await f.next();
    // The hook's cwd goes along: the host checks the gate of the repository
    // the command merges in.
    expect(c.req).toEqual({
      id: "guard",
      op: "course_check",
      check: { command: "gh pr merge 3", cwd: "/w" },
    });
    c.answer({ id: "guard", check: { deny: true, reason: "no review" } });
    expect(await p).toEqual({
      hookSpecificOutput: {
        hookEventName: "PreToolUse",
        permissionDecision: "deny",
        permissionDecisionReason: "no review",
      },
    });
  });

  it("never asks for a command that cannot merge", async () => {
    expect(
      await guardHook("/nonexistent.sock")(pre("make"), "t", opts()),
    ).toEqual({});
  });

  it("fails closed", async () => {
    const out = await guardHook("/nonexistent.sock")(
      pre("git push origin x:master"),
      "t",
      opts(),
    );
    expect(out).toMatchObject({
      hookSpecificOutput: { permissionDecision: "deny" },
    });
    // An old host's answer to an op it does not know. Without a cwd none is
    // sent.
    const p = check(f.path, "gh pr merge 1", new AbortController().signal);
    const c = await f.next();
    expect(c.req).toEqual({
      id: "guard",
      op: "course_check",
      check: { command: "gh pr merge 1" },
    });
    c.answer({ id: "guard", error: "invalid" });
    expect((await p).deny).toBe(true);
  });

  it("sends the whole command, a merge after a long heredoc included", async () => {
    const cmd = `git commit -F- <<EOF\n${"x".repeat(40 << 10)}\nEOF\ngh pr merge 5`;
    const p = guardHook(f.path)(pre(cmd), "tu1", opts());
    const c = await f.next();
    expect(c.req).toMatchObject({ check: { command: cmd } });
    c.answer({ id: "guard", check: {} });
    expect(await p).toEqual({});
  });

  it("denies a command past the host's line limit unasked", async () => {
    const v = await check(
      "/nonexistent.sock",
      `gh pr merge 5 # ${"x".repeat(1 << 20)}`,
      new AbortController().signal,
    );
    expect(v).toMatchObject({
      deny: true,
      reason: expect.stringContaining("this long"),
    });
  });

  it("denies at the deadline", async () => {
    // Never answered: the deadline denies, whether the request got out or not.
    const v = await check(
      f.path,
      "gh pr merge 1",
      new AbortController().signal,
      1,
    );
    expect(v.deny).toBe(true);
  });
});
