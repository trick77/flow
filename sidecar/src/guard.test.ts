import { readFileSync } from "node:fs";

import type { HookInput } from "@anthropic-ai/claude-agent-sdk";
import { afterEach, beforeEach, describe, expect, it } from "vitest";

import {
  check,
  guardHook,
  mayMerge,
  SPEC_CONTINUED,
  SPEC_REFUSED,
  specGuardHook,
  specRefuses,
} from "./guard.js";
import { buildOptions, parseStartSpec } from "./options.js";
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

describe("specGuardHook", () => {
  const deny = {
    hookSpecificOutput: {
      hookEventName: "PreToolUse",
      permissionDecision: "deny",
      permissionDecisionReason: SPEC_REFUSED,
    },
  };

  it.each([
    "git commit -m x",
    "git push",
    "gh pr create --fill",
    "gh release create v1",
    "cd app && git commit -am x",
    "git -C app -c user.name=x commit -m y",
    "git --no-pager stash list",
    "GIT_AUTHOR_NAME=x /usr/bin/git tag v1",
    "make check; git rebase -i origin/master",
    "git merge feature",
    "git reset --hard HEAD~1",
    "(git cherry-pick abc)",
    "if git diff --quiet; then git push; fi",
    "if git diff --quiet; then :; else git commit -am x; fi",
    "if false; then :; elif git push; then :; fi",
    "for f in a b; do git commit -am x; done",
    "while true; do git push; done",
    "until git push; do :; done",
    "if git push; then :; fi",
    "time git commit -m x",
    "time -p git commit -m x",
    "! git push",
    "{ git push; }",
    "env GIT_DIR=.git git push",
    "env -u HOME git push",
    "sudo -u root git push",
    "/usr/bin/sudo git tag v1",
    "nohup git push &",
    "command git commit -m x",
    "exec git push",
    "echo abc | xargs git cherry-pick",
    "ls | xargs -I {} git commit -m {}",
    "sudo env X=1 nohup gh pr merge 1",
  ])("denies %s", async (cmd) => {
    expect(specRefuses(cmd)).toBe(true);
    expect(await specGuardHook()(pre(cmd), "tu1", opts())).toEqual(deny);
  });

  it.each([
    "git status",
    "git diff",
    "ls",
    "git log --grep commit",
    "git merge-base HEAD origin/master",
    "echo git commit",
    "gh run list",
    "grep -r push src",
    'echo "git push"',
    "if git diff --quiet; then echo git push; fi",
    "for f in commit push; do echo $f; done",
    "time git status",
    "env git log",
    "sudo -u root git diff",
    "command -v git",
    "xargs -n 1 git show",
  ])("allows %s", async (cmd) => {
    expect(specRefuses(cmd)).toBe(false);
    expect(await specGuardHook()(pre(cmd), "tu1", opts())).toEqual({});
  });

  it("leaves other tools alone", async () => {
    const write = { ...pre("git commit"), tool_name: "Write" } as HookInput;
    expect(await specGuardHook()(write, "tu1", opts())).toEqual({});
  });
});

// Only a spec session's start puts the spec guard among the PreToolUse
// hooks, and a definition's permissionMode reaches the SDK's definition.
describe("buildOptions for a spec session", () => {
  const state = {
    resume: false,
    mode: "plan" as const,
    canUseTool: () =>
      Promise.resolve({ behavior: "deny" as const, message: "" }),
    lostAgents: () => new Set<string>(),
    sessionCrons: () => Promise.resolve(),
    env: {},
    stderr: () => {},
  };
  const start = {
    sessionId: "s",
    resume: false,
    cwd: "/w",
    mode: "plan" as const,
    claudeExecutable: "/c",
    settingsPath: "/s",
  };
  const mockWriter = {
    description: "d",
    prompt: "p",
    model: "inherit",
    tools: ["Read", "Write"],
    permissionMode: "acceptEdits" as const,
  };

  it("guards a spec session's shell and keeps the mock-writer's mode", async () => {
    const parsed = parseStartSpec({
      ...start,
      specSession: true,
      agents: { "mock-writer": mockWriter },
    });
    if (typeof parsed === "string") throw new Error(parsed);
    const o = buildOptions(parsed, state);
    expect(o.agents?.["mock-writer"]).toEqual({
      description: "d",
      prompt: "p",
      model: "inherit",
      tools: ["Read", "Write"],
      permissionMode: "acceptEdits",
    });
    const bash = o.hooks?.PreToolUse?.filter((m) => m.matcher === "Bash");
    expect(bash).toHaveLength(1);
    expect(
      await bash![0].hooks[0](pre("git commit -m x"), "tu1", opts()),
    ).toMatchObject({ hookSpecificOutput: { permissionDecision: "deny" } });
  });

  it("lets the guard go and notes the continue once, as the session says", async () => {
    const parsed = parseStartSpec({ ...start, specSession: true });
    if (typeof parsed === "string") throw new Error(parsed);
    let guarded = true;
    let due = true;
    const o = buildOptions(parsed, {
      ...state,
      specGuarded: () => guarded,
      continueNoteDue: () => {
        const d = due;
        due = false;
        return d;
      },
    });
    const bash = o.hooks?.PreToolUse?.find((m) => m.matcher === "Bash");
    const commit = () => bash!.hooks[0](pre("git commit -m x"), "tu1", opts());
    expect(await commit()).toMatchObject({
      hookSpecificOutput: { permissionDecision: "deny" },
    });
    guarded = false;
    expect(await commit()).toEqual({});
    const exit = o.hooks?.PostToolUse?.find(
      (m) => m.matcher === "ExitPlanMode",
    );
    const post = {
      ...pre(""),
      hook_event_name: "PostToolUse",
      tool_name: "ExitPlanMode",
      tool_input: {},
      tool_response: {},
    } as HookInput;
    expect(await exit!.hooks[0](post, "tu1", opts())).toEqual({
      hookSpecificOutput: {
        hookEventName: "PostToolUse",
        additionalContext: SPEC_CONTINUED,
      },
    });
    expect(await exit!.hooks[0](post, "tu1", opts())).toEqual({});
  });

  it("leaves a build session without it", () => {
    const parsed = parseStartSpec(start);
    if (typeof parsed === "string") throw new Error(parsed);
    const o = buildOptions(parsed, { ...state, continueNoteDue: () => true });
    expect(o.hooks?.PreToolUse?.some((m) => m.matcher === "Bash")).toBe(false);
    expect(o.hooks?.PostToolUse).toBeUndefined();
  });

  it("refuses another subagent mode and a specSession that is no boolean", () => {
    expect(
      parseStartSpec({
        ...start,
        agents: { a: { ...mockWriter, permissionMode: "bypassPermissions" } },
      }),
    ).toBe("agents");
    expect(parseStartSpec({ ...start, specSession: "yes" })).toBe(
      "specSession",
    );
  });
});
