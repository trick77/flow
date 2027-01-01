import { readFileSync } from "node:fs";

import type {
  HookCallbackMatcher,
  HookInput,
} from "@anthropic-ai/claude-agent-sdk";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

import {
  BUILD_STAYS_AUTO,
  check,
  GUARD_DEADLINE_MS,
  guardHook,
  IRREVERSIBLE_REFUSED,
  irreversibleHook,
  irreversibleRefuses,
  mayMerge,
  PLAN_UNCHECKED,
  planChecked,
  SPEC_REFUSED,
  SPEC_SEND_REFUSED,
  specGuardHook,
  specPlanHook,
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

// The tools that run a shell command; covers reads a matcher as the SDK does,
// names separated by `|`.
const SHELL_TOOLS = ["Bash", "Monitor"];
const covers = (m: HookCallbackMatcher, name: string): boolean =>
  m.matcher?.split("|").includes(name) === true;

function pre(command: string, toolName = "Bash"): HookInput {
  return {
    hook_event_name: "PreToolUse",
    tool_name: toolName,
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
  vi.useRealTimers();
  await f.stop();
});

// pastDeadline runs ask on a fake clock and runs the guard's deadline out
// once the host has the request, which it never answers.
async function pastDeadline<T>(ask: () => Promise<T>): Promise<T> {
  vi.useFakeTimers({ toFake: ["setTimeout", "clearTimeout"] });
  const p = ask();
  await f.next();
  vi.advanceTimersByTime(GUARD_DEADLINE_MS);
  const v = await p;
  vi.useRealTimers();
  return v;
}

describe("guardHook", () => {
  it.each(SHELL_TOOLS)("denies %s with the host's sentence", async (name) => {
    const p = guardHook(f.path)(pre("gh pr merge 3", name), "tu1", opts());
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

  it.each(SHELL_TOOLS)(
    "never asks for a %s command that cannot merge",
    async (name) => {
      expect(
        await guardHook("/nonexistent.sock")(pre("make", name), "t", opts()),
      ).toEqual({});
    },
  );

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

  // A hook that itself throws or runs into its matcher's timeout must block
  // the call. waits: the hook asks the host, so its matcher gives it longer
  // than the guard's own deadline.
  it.each<[string, object, { matcher: string; waits: boolean }[]]>([
    [
      "a session with a guard socket",
      { guardSocket: "/g.sock" },
      [
        { matcher: "Bash|Monitor", waits: false },
        { matcher: "Bash|Monitor", waits: true },
      ],
    ],
    [
      "a spec session with a mock-writer",
      {
        guardSocket: "/g.sock",
        specSession: true,
        agents: {
          "mock-writer": { description: "d", prompt: "p", model: "inherit" },
        },
      },
      [
        { matcher: "Bash|Monitor", waits: false },
        { matcher: "Bash|Monitor", waits: true },
        { matcher: "Bash|Monitor", waits: false },
        { matcher: "ExitPlanMode", waits: true },
        { matcher: "SendMessage", waits: false },
        { matcher: "AskUserQuestion|ExitPlanMode", waits: false },
      ],
    ],
    [
      "a build from a spec",
      { fromSpec: true },
      [
        { matcher: "Bash|Monitor", waits: false },
        { matcher: "EnterPlanMode", waits: false },
      ],
    ],
  ])("blocks the call when a guard's hook fails: %s", (_, extra, want) => {
    const parsed = parseStartSpec({
      sessionId: "s",
      resume: false,
      cwd: "/w",
      mode: "auto",
      claudeExecutable: "/c",
      settingsPath: "/s",
      ...extra,
    });
    if (typeof parsed === "string") throw new Error(parsed);
    const o = buildOptions(parsed, {
      resume: false,
      mode: "auto",
      canUseTool: () => Promise.resolve({ behavior: "deny", message: "" }),
      lostAgents: () => new Set<string>(),
      sessionCrons: () => Promise.resolve(),
      env: {},
      stderr: () => {},
      mockWriter: {
        start: () => Promise.resolve(),
        end: () => Promise.resolve(),
        open: () => false,
        wrote: () => {},
        unseen: () => false,
      },
    });
    const names = new Set(want.map((w) => w.matcher));
    expect(
      o.hooks?.PreToolUse?.filter((m) => names.has(m.matcher ?? "")).map(
        (m) => ({
          matcher: m.matcher,
          waits: (m.timeout ?? 0) * 1000 > GUARD_DEADLINE_MS,
          onFailure: m.onFailure,
        }),
      ),
    ).toEqual(want.map((w) => ({ ...w, onFailure: "block" })));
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
    // Never answered: the deadline denies.
    const v = await pastDeadline(() =>
      check(f.path, "gh pr merge 1", new AbortController().signal),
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
    "gh -R o/r pr create --fill",
    "gh --repo o/r pr merge 5",
    "gh --repo=o/r release create v1",
    'git -c user.name="A B" commit -m x',
    'GIT_AUTHOR_NAME="A B" git commit -m x',
    'X="a; b" git commit -m x',
    "git \\\n  commit -m x",
    'git "commit" -m x',
    "git --git-dir /w/.git commit -m x",
    "timeout 60 git push",
    "timeout -k 5 60 git push",
    "nice -n 5 git push",
    "timeout --signal KILL 60 git push",
    "sudo --user flow git push",
    "env --unset X git push",
    "nice --adjustment 5 git push",
    "echo 5 | xargs --max-args 1 gh pr merge",
    "setsid -w git push",
    "stdbuf -oL git push",
    "stdbuf --output L git push",
    "ionice -c 3 git push",
    "find . -maxdepth 0 -exec git push \\;",
    "cat <<EOF\ndon't\nEOF\ngit commit -m x",
    "# don't\ngit push",
    'sh -c "true; git commit"',
    'echo "$(git push)"',
    'echo "`git push`"',
    "cat <<EOF\n$(git push)\nEOF",
    "cat <<'EOF'\ndon't\nEOF\ngit push",
    "cat <<'E'\nfoo\\\nE\ngit push\ncat <<'E'\nx\nE",
    "cat <<-E\n\tx\n\tE\ngit push",
    "cat <<A <<B\n1\nA\n2\nB\ngit push",
    "cat <<EOF\nnever closed\ngit push",
    "echo 'open\ngit push",
    "bash <<EOF\ngit push\nEOF",
    "cat <<'EOF' | sh\ngit push\nEOF",
    'echo "$(case x in a) git push;; esac)"',
    "X=$(date) git push",
    "git -C $(pwd) push",
    "$(command -v env) git push",
    "echo a#b; git push",
    "(cd x && (git push))",
    "echo $((1 << 2)); git push",
    "git log > $(mktemp)\ngit push",
    "echo $'it\\'s'; git push",
    "env $(cat .env | xargs) git push",
    "echo $(date)#x; git push",
    "echo a\\ #b; git push",
    "echo ${x/ #/}; git push",
    'echo "${x:-" # "}"; git push',
    "echo ${#x} ${y}#z; git push",
    "env -S 'true; git push'",
    "git -c alias.x='!true; git push' log",
    "git rebase -x 'true; git push' main",
    "git submodule foreach 'true; git push'",
    "cd x && /opt/flow/bin/flowd land 5",
    'echo "$(for f in a; do case $f in a) git push;; esac; done)"',
    ">/dev/null git push",
    "> /dev/null git push",
    "2>>log gh pr merge 7",
    "2>&1 git commit -m x",
    ">&2 git push",
    ">|log git push",
    "&>/dev/null git push",
    "<<<x git commit -F -",
    "{fd}>log git push",
    "X=1 >log sudo 2>log git push",
    "X+=1 git push",
    "coproc git push",
    "coproc NAME { git push; }",
    "function f { git push; }; f",
    "function f() { git push; }; f",
    "git --attr-source HEAD push",
    "tee >(git push)",
    "git subtree push --prefix ui origin main",
    "git commit-tree -m x HEAD^{tree}",
    "git filter-branch --all",
    "git symbolic-ref HEAD refs/heads/x",
    "git symbolic-ref -m why HEAD refs/heads/x",
    "git symbolic-ref --delete refs/x",
    "git branch -f main HEAD",
    "git branch --forc main HEAD",
    "git branch -qD x",
    "git branch --delete x",
    "git branch -m a b",
    "git branch -C a b",
    "git checkout -B main",
    "git checkout -qBmain",
    "git switch -C main",
    "git switch --force-create=main",
    "git fetch . HEAD:main",
    "git fetch --depth 1 origin +main:main",
    "git fetch origin main:refs/remotes/origin/main x:refs/tags/x",
    "git worktree add -B main ../x HEAD",
    "git worktree add -fB main ../x HEAD",
    "find . -maxdepth 0 -exec git add . \\; -exec git commit -m x \\;",
    "find . -exec true {} + -execdir git push \\;",
    "git branch &>log -D x",
    "true &&>log git push",
    "gh workflow run Release",
    "gh workflow -R o/r run Release",
  ])("denies %s", async (cmd) => {
    expect(specRefuses(cmd)).toBe(true);
    expect(await specGuardHook()(pre(cmd), "tu1", opts())).toEqual(deny);
  });

  it.each([
    "git status",
    "git log --grep commit",
    "git merge-base HEAD origin/master",
    "echo git commit",
    "grep -r push src",
    'echo "git push"',
    "if git diff --quiet; then echo git push; fi",
    "for f in commit push; do echo $f; done",
    "command -v git",
    "xargs -n 1 git show",
    "timeout --signal KILL 60 git show",
    "setsid echo git push",
    "find . -name git push",
    "find . -exec grep git push {} +",
    "gh -R o/r run list",
    'git log --grep "fix; commit"',
    'git grep "git commit"',
    "echo \\\\\ngit status",
    "grep -E 'KURS|git push|gh pr|x' notes.txt",
    'grep -E "a|git push" $(git ls-files) | head',
    "python3 - <<'E'\nre.search(r'gh workflow run|gh release create', s)\n(git push)\nE\ngit status",
    "cat <<EOF\na; git push\nEOF",
    "git status # then; git push",
    "for f in *.md; do grep -c 'a|git push' ${f}; done # x",
    ">/dev/null git status",
    "2>&1 git log",
    "> git echo push",
    "grep -E 'a|git push' notes.txt 2>&1",
    "X+=1 git status",
    "coproc git status",
    "function push { git status; }; push",
    "git --attr-source HEAD status",
    "git symbolic-ref --short refs/remotes/origin/HEAD",
    "git symbolic-ref HEAD 2>/dev/null",
    "git branch --format '%(refname)' --merged main",
    "git branch -vv",
    "git branch -uorigin/dev",
    "git branch --sort -committerdate",
    "git checkout -bBugfix",
    "git checkout main -- -B",
    "git switch -cCleanup",
    "git switch --force main",
    "git fetch origin main",
    "git fetch git@host:o/r.git main",
    "git fetch origin --filter blob:none",
    "git fetch origin '+refs/heads/*:refs/remotes/origin/*'",
    "git worktree add ../x",
    "git worktree add -b new ../x",
    "git worktree add -bBugfix ../x",
    "find . -exec git add . \\; -exec git status \\;",
    "find . -exec git status \\; -name push",
    "git branch &>log",
    "gh workflow list",
    "gh workflow view run",
  ])("allows %s", async (cmd) => {
    expect(specRefuses(cmd)).toBe(false);
    expect(await specGuardHook()(pre(cmd), "tu1", opts())).toEqual({});
  });

  it("reads a Monitor's command too", async () => {
    const run = (cmd: string) =>
      specGuardHook()(pre(cmd, "Monitor"), "tu1", opts());
    expect(await run("git push")).toEqual(deny);
    expect(await run("tail -f app.log")).toEqual({});
  });
});

describe("irreversibleHook", () => {
  const deny = {
    hookSpecificOutput: {
      hookEventName: "PreToolUse",
      permissionDecision: "deny",
      permissionDecisionReason: IRREVERSIBLE_REFUSED,
    },
  };

  it.each([
    "git reset --hard",
    "git reset --hard HEAD~1",
    "cd x && git reset --hard",
    "git -C x clean -fd",
    "git clean -f",
    "git clean -xdf",
    "git clean --force -d",
    "git clean -d -f",
    "sudo git stash clear",
    "git stash pop",
    "git stash drop",
    "git stash drop -q",
    "git stash pop 2>&1 | tail -5",
    "git stash drop >/dev/null",
    "git stash drop > out.txt",
    "git stash pop # restore",
    "git stash pop 2>/dev/null",
    "`git stash pop`",
    "git checkout -- .",
    "git checkout .",
    "git checkout HEAD -- .",
    "git restore .",
    "git restore -- .",
    "git restore --staged --worktree .",
    "/usr/bin/git reset --hard",
    "git -c a=b reset --hard",
    "if true; then git clean -f; fi",
    "env -u HOME git stash clear",
    'git -C "/my dir" reset --hard',
    'git -C "/a;b" reset --hard',
    "git --work-tree /w reset --hard",
    "git reset \\\n --hard",
    ">/dev/null git reset --hard",
    "git stash pop >& out.txt",
    "git stash pop >| out.txt",
    "git stash pop &> out.txt",
    "git reset &>log --hard",
    "find . -exec git status \\; -exec git reset --hard \\;",
    "find . -exec git stash pop \\;",
  ])("denies %s", async (cmd) => {
    expect(irreversibleRefuses(cmd)).toBe(true);
    expect(await irreversibleHook()(pre(cmd), "tu1", opts())).toEqual(deny);
  });

  it.each([
    "git stash drop stash@{0}",
    "git stash pop stash@{1}",
    "git stash drop $(git stash list | grep tag | cut -d: -f1)",
    "git stash drop `git stash list | grep tag | cut -d: -f1`",
    "git stash drop stash@{0} 2>&1",
    "git stash pop stash@{1} >/dev/null",
    "git checkout -- a.go",
    "git checkout main",
    "git restore --staged .",
    "git restore --staged a.go",
    "git restore a.go",
    "git reset --soft HEAD~1",
    "git reset --mixed HEAD~1",
    "git reset",
    "git clean -n",
    "git stash",
    "git stash push -u -m tag",
    "git stash list",
    "git stash apply stash@{0}",
    "git status",
    "echo git reset --hard",
    'git log --grep "reset --hard"',
    "git commit -m x",
    'git commit -m "x; git reset --hard"',
    'git stash drop "$(git stash list | head -1 | cut -d: -f1)"',
    "git reset &>log --soft HEAD~1",
    "find . -exec git status \\; -exec git reset --soft HEAD~1 \\;",
  ])("allows %s", async (cmd) => {
    expect(irreversibleRefuses(cmd)).toBe(false);
    expect(await irreversibleHook()(pre(cmd), "tu1", opts())).toEqual({});
  });

  it("reads a Monitor's command too", async () => {
    const run = (cmd: string) =>
      irreversibleHook()(pre(cmd, "Monitor"), "tu1", opts());
    expect(await run("git reset --hard")).toEqual(deny);
    expect(await run("tail -f app.log")).toEqual({});
  });

  it("leaves other tools alone", async () => {
    const write = {
      ...pre("git reset --hard"),
      tool_name: "Write",
    } as HookInput;
    expect(await irreversibleHook()(write, "tu1", opts())).toEqual({});
  });
});

// Every session carries the irreversible guard: a plain one, a spec session
// and a chat.
describe("buildOptions for any session", () => {
  const state = {
    resume: false,
    mode: "auto" as const,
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
    mode: "auto" as const,
    claudeExecutable: "/c",
    settingsPath: "/s",
  };

  it.each([
    ["a plain session", {}],
    ["a spec session", { specSession: true, mode: "plan" }],
    ["a chat", { chat: true }],
  ])("refuses what cannot be undone in %s", async (_name, extra) => {
    const parsed = parseStartSpec({ ...start, ...extra });
    if (typeof parsed === "string") throw new Error(parsed);
    const o = buildOptions(parsed, state);
    for (const name of SHELL_TOOLS) {
      const reasons = await Promise.all(
        (o.hooks?.PreToolUse ?? [])
          .filter((m) => covers(m, name))
          .flatMap((m) => m.hooks)
          .map((h) => h(pre("git reset --hard", name), "tu1", opts())),
      );
      expect(reasons).toContainEqual({
        hookSpecificOutput: {
          hookEventName: "PreToolUse",
          permissionDecision: "deny",
          permissionDecisionReason: IRREVERSIBLE_REFUSED,
        },
      });
    }
  });
});

function tool(name: string, input: object = {}): HookInput {
  return { ...pre(""), tool_name: name, tool_input: input } as HookInput;
}

describe("specPlanHook", () => {
  it("lets ExitPlanMode through once the cycle had a plan check", async () => {
    const p = specPlanHook(f.path)(tool("ExitPlanMode"), "tu1", opts());
    const c = await f.next();
    expect(c.req).toEqual({ id: "plan", op: "plan_check" });
    c.answer({ id: "plan", plan: { checked: true } });
    expect(await p).toEqual({});
  });

  it("fails closed", async () => {
    const unreachable = {
      hookSpecificOutput: {
        permissionDecision: "deny",
        permissionDecisionReason: expect.stringContaining("did not answer"),
      },
    };
    // No socket handed in, none listening.
    for (const s of [undefined, "/nonexistent.sock"]) {
      expect(
        await specPlanHook(s)(tool("ExitPlanMode"), "t", opts()),
      ).toMatchObject(unreachable);
    }
    // The host stopping, an answer without the fact.
    for (const a of [
      { id: "plan", error: "shutting_down" },
      { id: "plan", plan: {} },
    ]) {
      const p = specPlanHook(f.path)(tool("ExitPlanMode"), "t", opts());
      (await f.next()).answer(a);
      expect(await p).toMatchObject(unreachable);
    }
    // Never answered: the deadline.
    expect(
      await pastDeadline(() =>
        specPlanHook(f.path)(tool("ExitPlanMode"), "t", opts()),
      ),
    ).toMatchObject(unreachable);
    expect(
      await pastDeadline(() =>
        planChecked(f.path, new AbortController().signal),
      ),
    ).toBe(undefined);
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
    effort: "high",
    disallowedTools: ["Agent"],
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
      effort: "high",
      disallowedTools: ["Agent"],
    });
    // The irreversible guard's and the spec guard's.
    const bash = o.hooks?.PreToolUse?.filter((m) =>
      SHELL_TOOLS.every((name) => covers(m, name)),
    );
    expect(bash).toHaveLength(2);
    expect(
      await bash![1].hooks[0](pre("git commit -m x"), "tu1", opts()),
    ).toMatchObject({
      hookSpecificOutput: {
        permissionDecision: "deny",
        permissionDecisionReason: SPEC_REFUSED,
      },
    });
  });

  it("guards a spec session's ExitPlanMode and SendMessage", async () => {
    const parsed = parseStartSpec({
      ...start,
      specSession: true,
      guardSocket: f.path,
    });
    if (typeof parsed === "string") throw new Error(parsed);
    const o = buildOptions(parsed, state);
    const of = (name: string) =>
      o.hooks?.PreToolUse?.filter((m) => m.matcher === name) ?? [];
    expect(of("ExitPlanMode")).toHaveLength(1);
    expect(of("SendMessage")).toHaveLength(1);
    const p = of("ExitPlanMode")[0].hooks[0](
      tool("ExitPlanMode"),
      "tu1",
      opts(),
    );
    (await f.next()).answer({ id: "plan", plan: { checked: false } });
    expect(await p).toMatchObject({
      hookSpecificOutput: { permissionDecisionReason: PLAN_UNCHECKED },
    });
    expect(
      await of("SendMessage")[0].hooks[0](tool("SendMessage"), "t", opts()),
    ).toMatchObject({
      hookSpecificOutput: { permissionDecisionReason: SPEC_SEND_REFUSED },
    });
  });

  // A build, a build forked from the spec session among them (its start
  // carries forkOf, no specSession), has none of the spec guards.
  it.each([["a forked build", { forkOf: "spec1", guardSocket: "/g.sock" }]])(
    "leaves %s without them",
    (_name, extra) => {
      const parsed = parseStartSpec({ ...start, ...extra });
      if (typeof parsed === "string") throw new Error(parsed);
      const o = buildOptions(parsed, state);
      for (const m of ["ExitPlanMode", "SendMessage"]) {
        expect(o.hooks?.PreToolUse?.some((h) => h.matcher === m)).toBe(false);
      }
      // A guard socket alone brings the merge guard's shell hook, never the
      // spec guard's; the irreversible guard's is there either way.
      expect(
        o.hooks?.PreToolUse?.filter((h) =>
          SHELL_TOOLS.every((name) => covers(h, name)),
        ).length,
      ).toBe("guardSocket" in extra ? 2 : 1);
    },
  );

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

// A build from a spec stays in auto: its EnterPlanMode is denied, a forked
// one's too (its tool list is the spec session's). Any other start has no
// such hook.
describe("buildOptions for a build from a spec", () => {
  const state = {
    resume: false,
    mode: "auto" as const,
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
    mode: "auto" as const,
    claudeExecutable: "/c",
    settingsPath: "/s",
  };
  const enterPlan = (extra: object) => {
    const parsed = parseStartSpec({ ...start, ...extra });
    if (typeof parsed === "string") throw new Error(parsed);
    return (
      buildOptions(parsed, state).hooks?.PreToolUse?.filter(
        (m) => m.matcher === "EnterPlanMode",
      ) ?? []
    );
  };

  it.each([["a build from a spec", { fromSpec: true }]])(
    "denies %s its EnterPlanMode",
    async (_name, extra) => {
      const m = enterPlan(extra);
      expect(m).toHaveLength(1);
      expect(
        await m[0].hooks[0](tool("EnterPlanMode"), "t", opts()),
      ).toMatchObject({
        hookSpecificOutput: {
          permissionDecision: "deny",
          permissionDecisionReason: BUILD_STAYS_AUTO,
        },
      });
      expect(await m[0].hooks[0](tool("Write"), "t", opts())).toEqual({});
    },
  );

  it("leaves any other build without it, refuses a fromSpec that is no boolean", () => {
    expect(enterPlan({})).toEqual([]);
    expect(parseStartSpec({ ...start, fromSpec: "yes" })).toBe("fromSpec");
  });
});
