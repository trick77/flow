import { mkdirSync, mkdtempSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";

import type {
  HookCallback,
  HookCallbackMatcher,
  HookEvent,
  HookInput,
  HookJSONOutput,
  PermissionResult,
  SDKMessage,
} from "@anthropic-ai/claude-agent-sdk";
import { afterEach, beforeEach, describe, expect, it } from "vitest";

import {
  admit,
  Admission,
  commandDir,
  repoOf,
  type SetTimer,
} from "./admit.js";
import { FakeFlowd } from "./testing/flowd.js";

// manualTimer is a deadline that runs out only when the test says.
function manualTimer() {
  const pending = new Set<() => void>();
  const set: SetTimer = (fn) => {
    pending.add(fn);
    return () => pending.delete(fn);
  };
  return {
    set,
    fire: () => {
      for (const f of [...pending]) {
        pending.delete(f);
        f();
      }
    },
  };
}

const REQ = { toolId: "tu1", command: "make check", repo: "flow" };

let f: FakeFlowd;
let tm: ReturnType<typeof manualTimer>;
beforeEach(async () => {
  f = await FakeFlowd.start();
  tm = manualTimer();
});
afterEach(async () => {
  await f.stop();
});

describe("admit", () => {
  it("is admitted at once and releases on close", async () => {
    const p = admit(f.path, REQ, new AbortController().signal, 1, tm.set);
    const c = await f.next();
    expect(c.req).toEqual({ op: "admit", ...REQ });
    c.answer({ admitted: true, waitedMs: 0, heavy: true });
    const t = await p;
    expect(t?.heavy).toBe(true);
    expect(c.isClosed()).toBe(false);
    t?.close();
    // A later done changes nothing: the first release counts.
    t?.done();
    await c.closed;
    expect(c.reportedDone()).toBe(false);
  });

  it("reports a finished command done, then closes", async () => {
    const p = admit(f.path, REQ, new AbortController().signal, 1, tm.set);
    const c = await f.next();
    c.answer({ admitted: true, waitedMs: 0, heavy: true });
    const t = await p;
    t?.done();
    t?.close();
    await c.closed;
    expect(c.reportedDone()).toBe(true);
  });

  it("waits while flowd holds the command", async () => {
    let resolved = false;
    const p = admit(f.path, REQ, new AbortController().signal, 1, tm.set);
    void p.then(() => (resolved = true));
    const c = await f.next();
    // flowd has the request and has not answered: the caller still waits.
    expect(resolved).toBe(false);
    c.answer({ admitted: true, waitedMs: 1200 });
    const t = await p;
    // No heavy field: light.
    expect(t?.heavy).toBe(false);
    t?.close();
    await c.closed;
  });

  it("gives up at its deadline and closes", async () => {
    const p = admit(f.path, REQ, new AbortController().signal, 1, tm.set);
    const c = await f.next();
    tm.fire();
    expect(await p).toBeNull();
    await c.closed;
  });

  it("gives up on its signal and closes", async () => {
    const ac = new AbortController();
    const p = admit(f.path, REQ, ac.signal, 1, tm.set);
    const c = await f.next();
    ac.abort();
    expect(await p).toBeNull();
    await c.closed;
  });

  it("lets the call run at once without flowd", async () => {
    // The deadline never runs out here: null comes from the failed dial.
    const p = admit(
      join(tmpdir(), "no-such-flowd.sock"),
      REQ,
      new AbortController().signal,
      1,
      tm.set,
    );
    expect(await p).toBeNull();
  });

  it.each([
    // Its interrupt stops the call: nothing to hold.
    ["canceled", JSON.stringify({ error: "canceled" })],
    // A bad answer: the call runs.
    ["garbage", "not json"],
    ["no object", "[true]"],
    ["admitted not true", JSON.stringify({ admitted: "yes" })],
  ])("returns at once with no ticket on: %s", async (_, line) => {
    const p = admit(f.path, REQ, new AbortController().signal, 1, tm.set);
    const c = await f.next();
    c.answer(line);
    expect(await p).toBeNull();
    await c.closed;
  });

  it("lets the call run when flowd closes without an answer", async () => {
    const p = admit(f.path, REQ, new AbortController().signal, 1, tm.set);
    await f.next();
    await f.stop();
    expect(await p).toBeNull();
    f = await FakeFlowd.start();
  });
});

describe("repoOf", () => {
  it("names the directory holding .git, file or directory", async () => {
    const root = mkdtempSync(join(tmpdir(), "repo"));
    try {
      mkdirSync(join(root, "flow", "sidecar", "src"), { recursive: true });
      writeFileSync(join(root, "flow", ".git"), "gitdir: /elsewhere\n");
      expect(await repoOf(join(root, "flow", "sidecar", "src"))).toBe("flow");
      mkdirSync(join(root, "ship", ".git"), { recursive: true });
      expect(await repoOf(join(root, "ship"))).toBe("ship");
      // A linked worktree counts as its main repository: relative or absolute
      // gitdir.
      const wt = join(root, "ship", ".claude", "worktrees", "agent-1");
      mkdirSync(wt, { recursive: true });
      writeFileSync(
        join(wt, ".git"),
        `gitdir: ${join(root, "ship", ".git", "worktrees", "agent-1")}\n`,
      );
      expect(await repoOf(wt)).toBe("ship");
      const wt2 = join(root, "loom-wt");
      mkdirSync(wt2);
      writeFileSync(join(wt2, ".git"), "gitdir: ../loom/.git/worktrees/x\n");
      expect(await repoOf(wt2)).toBe("loom");
    } finally {
      rmSync(root, { recursive: true, force: true });
    }
  });
});

describe("commandDir", () => {
  it.each([
    ["make check", "/s"],
    ["cd riptide && make check", "/s/riptide"],
    ["cd /a/b; cd c && make", "/a/b/c"],
    ['cd "x y" && make', "/s/x y"],
    ["cd $HOME/x && make", "/s"],
    ["cd ~/x && make", "/s"],
    ["cd x", "/s"],
  ])("%s runs in %s", (command, dir) => {
    expect(commandDir("/s", command)).toBe(dir);
  });
});

type Hooks = Partial<Record<HookEvent, HookCallbackMatcher[]>>;

function hook(hooks: Hooks, event: HookEvent): HookCallback {
  const m = hooks[event]?.[0];
  if (m === undefined) throw new Error(`no ${event} hook`);
  return m.hooks[0];
}

const BASE = { session_id: "s", transcript_path: "/t", cwd: "/" };

function pre(tool: string, id: string, command = "make check"): HookInput {
  return {
    ...BASE,
    hook_event_name: "PreToolUse",
    tool_name: tool,
    tool_input: { command },
    tool_use_id: id,
  } as HookInput;
}

function post(id: string, response: Record<string, unknown> = {}): HookInput {
  return {
    ...BASE,
    hook_event_name: "PostToolUse",
    tool_name: "Bash",
    tool_input: { command: "make check" },
    tool_response: { stdout: "", stderr: "", interrupted: false, ...response },
    tool_use_id: id,
  } as HookInput;
}

function event(
  name: "PostToolUseFailure" | "PermissionDenied",
  id: string,
): HookInput {
  return {
    ...BASE,
    hook_event_name: name,
    tool_name: "Bash",
    tool_input: { command: "make check" },
    tool_use_id: id,
    error: "x",
    reason: "x",
  } as HookInput;
}

function taskMessage(subtype: string, id: string, over = {}): SDKMessage {
  return {
    type: "system",
    subtype,
    task_id: id,
    ...over,
  } as unknown as SDKMessage;
}

describe("Admission", () => {
  let a: Admission;
  let hooks: Hooks;
  const outputs: HookJSONOutput[] = [];
  const signal = new AbortController().signal;

  beforeEach(() => {
    a = new Admission(f.path, { timer: tm.set });
    hooks = a.hooks();
    outputs.length = 0;
  });
  afterEach(() => {
    // The hooks never change a call: in auto and plan a changed input is
    // refused.
    for (const o of outputs) expect(o).toEqual({});
    a.close();
  });

  const run = async (event: HookEvent, input: HookInput, id?: string) => {
    const o = await hook(hooks, event)(input, id, { signal });
    outputs.push(o);
    return o;
  };

  // admitted runs a Bash call's PreToolUse to its admission.
  const admitted = async (id: string, heavy: boolean) => {
    const p = run("PreToolUse", pre("Bash", id), id);
    const c = await f.next();
    expect(c.req.toolId).toBe(id);
    c.answer({ admitted: true, waitedMs: 0, heavy });
    await p;
    return c;
  };

  it("registers its matchers for Bash, with a timeout above its deadline", () => {
    expect(hooks.PreToolUse?.[0]).toMatchObject({
      matcher: "Bash",
      timeout: 3600,
    });
    for (const e of [
      "PostToolUse",
      "PostToolUseFailure",
      "PermissionDenied",
    ] as const) {
      expect(hooks[e]?.[0].matcher).toBe("Bash");
    }
  });

  it("releases at PostToolUse", async () => {
    const c = await admitted("tu1", true);
    expect(c.isClosed()).toBe(false);
    await run("PostToolUse", post("tu1"));
    await c.closed;
    expect(c.reportedDone()).toBe(true);
    // Cut short: not a run to learn from.
    const c2 = await admitted("tu2", true);
    await run("PostToolUse", post("tu2", { interrupted: true }));
    await c2.closed;
    expect(c2.reportedDone()).toBe(false);
  });

  it("holds a heavy background command until its task ends", async () => {
    const c1 = await admitted("tu1", true);
    await run("PostToolUse", post("tu1", { backgroundTaskId: "b1" }));
    const c2 = await admitted("tu2", true);
    await run("PostToolUse", post("tu2", { backgroundTaskId: "b2" }));
    // A turn's end and other tasks' messages leave them.
    a.turnEnded();
    a.taskMessage(
      taskMessage("task_updated", "b1", { patch: { status: "running" } }),
    );
    a.taskMessage(taskMessage("task_notification", "other"));
    // b2 ends: its end proves the earlier messages were taken.
    a.taskMessage(
      taskMessage("task_updated", "b2", { patch: { status: "completed" } }),
    );
    await c2.closed;
    expect(c2.reportedDone()).toBe(true);
    expect(c1.isClosed()).toBe(false);
    // Stopped: cut short, not a run to learn from.
    a.taskMessage(
      taskMessage("task_notification", "b1", { status: "stopped" }),
    );
    await c1.closed;
    expect(c1.reportedDone()).toBe(false);
  });

  it.each([
    ["task_notification", { status: "completed" }, true],
    ["task_notification", { status: "failed" }, false],
    ["task_notification", { status: "stopped" }, false],
    ["task_updated", { patch: { status: "completed" } }, true],
    ["task_updated", { patch: { status: "failed" } }, false],
    ["task_updated", { patch: { status: "killed" } }, false],
  ])(
    "reports a background task done only when it completed: %s %o",
    async (subtype, over, done) => {
      const c = await admitted("tu1", true);
      await run("PostToolUse", post("tu1", { backgroundTaskId: "b1" }));
      a.taskMessage(taskMessage(subtype, "b1", over));
      await c.closed;
      expect(c.reportedDone()).toBe(done);
    },
  );

  it.each([
    [{ status: "completed" }, true],
    [{ status: "failed" }, false],
  ])(
    "releases a heavy background command whose end came before its launch's PostToolUse: %o",
    async (over, done) => {
      const c = await admitted("tu1", true);
      a.taskMessage(taskMessage("task_notification", "b1", over));
      await run("PostToolUse", post("tu1", { backgroundTaskId: "b1" }));
      await c.closed;
      expect(c.reportedDone()).toBe(done);
    },
  );

  it("holds a light background command until its task ends too", async () => {
    // Still running in the unit: it overlaps others, and once it completes
    // flowd learns its weight (a check run only in the background).
    const c = await admitted("tu1", false);
    await run("PostToolUse", post("tu1", { backgroundTaskId: "b1" }));
    const c2 = await admitted("tu2", false);
    await run("PostToolUse", post("tu2"));
    await c2.closed;
    expect(c.isClosed()).toBe(false);
    a.taskMessage(
      taskMessage("task_notification", "b1", { status: "completed" }),
    );
    await c.closed;
    expect(c.reportedDone()).toBe(true);
  });

  it("closes a call's ticket once its result came without a PostToolUse", async () => {
    // Denied by another PreToolUse hook: none of the release hooks fire.
    const c1 = await admitted("tu1", true);
    const c2 = await admitted("tu2", true);
    const result = (id: string) =>
      ({
        type: "user",
        message: {
          role: "user",
          content: [{ type: "tool_result", tool_use_id: id, content: "x" }],
        },
      }) as unknown as SDKMessage;
    a.toolResults(result("tu1"));
    a.toolResults(result("tu2"));
    // tu2's PostToolUse comes within the grace: a finished run.
    await run("PostToolUse", post("tu2"));
    await c2.closed;
    expect(c1.isClosed()).toBe(false);
    tm.fire();
    await c1.closed;
    expect([c1.reportedDone(), c2.reportedDone()]).toEqual([false, true]);
  });

  it("closes every ticket when the query goes", async () => {
    const c1 = await admitted("tu1", true);
    await run("PostToolUse", post("tu1", { backgroundTaskId: "b1" }));
    const c2 = await admitted("tu2", true);
    a.close();
    await c1.closed;
    await c2.closed;
    expect([c1.reportedDone(), c2.reportedDone()]).toEqual([false, false]);
    // No admit after that.
    await run("PreToolUse", pre("Bash", "tu3"), "tu3");
  });

  it("releases a call that gets no PostToolUse", async () => {
    const c1 = await admitted("tu1", true);
    await run("PostToolUseFailure", event("PostToolUseFailure", "tu1"));
    await c1.closed;
    const c2 = await admitted("tu2", true);
    await run("PermissionDenied", event("PermissionDenied", "tu2"));
    await c2.closed;
    const c3 = await admitted("tu3", true);
    a.release("tu3");
    await c3.closed;
    const c4 = await admitted("tu4", true);
    a.turnEnded();
    await c4.closed;
    // None of them finished: flowd learns nothing from them.
    for (const c of [c1, c2, c3, c4]) expect(c.reportedDone()).toBe(false);
  });

  it("keeps a subagent's call past the turn's end until its own release", async () => {
    const sub = async (id: string) => {
      const p = run("PreToolUse", { ...pre("Bash", id), agent_id: "ag1" }, id);
      const c = await f.next();
      c.answer({ admitted: true, waitedMs: 0, heavy: true });
      await p;
      return c;
    };
    const s1 = await sub("tu1");
    const s2 = await sub("tu2");
    const own = await admitted("tu3", true);
    a.turnEnded();
    await own.closed;
    expect([s1.isClosed(), s2.isClosed()]).toEqual([false, false]);
    await run("PostToolUse", post("tu1"));
    await s1.closed;
    expect(s1.reportedDone()).toBe(true);
    await run("PostToolUseFailure", event("PostToolUseFailure", "tu2"));
    await s2.closed;
    expect(s2.reportedDone()).toBe(false);
    // One still running when the query goes.
    const s3 = await sub("tu4");
    a.turnEnded();
    a.close();
    await s3.closed;
    expect(s3.reportedDone()).toBe(false);
  });

  describe("a permission prompt", () => {
    const ALLOW: PermissionResult = { behavior: "allow", updatedInput: {} };
    const DENY: PermissionResult = { behavior: "deny", message: "no" };
    const asked = () => {
      let answer!: (r: PermissionResult) => void;
      const p = new Promise<PermissionResult>((r) => (answer = r));
      return { ask: () => p, answer };
    };

    it("releases the ticket while the owner decides and admits again on allow", async () => {
      const c1 = await admitted("tu1", true);
      const q = asked();
      let back = false;
      const p = a.prompted("tu1", signal, q.ask).then((r) => {
        back = true;
        return r;
      });
      await c1.closed;
      expect(c1.reportedDone()).toBe(false);
      q.answer(ALLOW);
      const c2 = await f.next();
      expect(c2.req).toEqual(c1.req);
      // The allow waits for the admission.
      expect(back).toBe(false);
      c2.answer({ admitted: true, waitedMs: 0, heavy: true });
      expect(await p).toEqual(ALLOW);
      await run("PostToolUse", post("tu1"));
      await c2.closed;
      expect(c2.reportedDone()).toBe(true);
    });

    it("leaves a denied call without a ticket", async () => {
      const c1 = await admitted("tu1", true);
      const q = asked();
      const p = a.prompted("tu1", signal, q.ask);
      await c1.closed;
      q.answer(DENY);
      expect(await p).toEqual(DENY);
      // No second admit: the next request flowd sees is the next call's.
      const c2 = await admitted("tu2", false);
      expect(c2.req.toolId).toBe("tu2");
    });

    it("allows at the second admit's deadline or on a bad answer", async () => {
      await admitted("tu1", true);
      const p1 = a.prompted("tu1", signal, async () => ALLOW);
      const c1 = await f.next();
      tm.fire();
      expect(await p1).toEqual(ALLOW);
      await c1.closed;
      await admitted("tu2", true);
      const p2 = a.prompted("tu2", signal, async () => ALLOW);
      const c2 = await f.next();
      c2.answer({ error: "canceled" });
      expect(await p2).toEqual(ALLOW);
      await c2.closed;
    });

    it("only asks for a call without a ticket", async () => {
      expect(await a.prompted("tu9", signal, async () => ALLOW)).toEqual(ALLOW);
      const c = await admitted("tu1", false);
      expect(c.req.toolId).toBe("tu1");
    });
  });

  it("leaves other tools alone", async () => {
    await run("PreToolUse", pre("Read", "tu1"), "tu1");
    await run("PreToolUse", pre("Bash", "tu2", ""), "tu2");
    // The first request flowd sees is the next Bash call's.
    const c = await admitted("tu3", false);
    expect(c.req.toolId).toBe("tu3");
  });

  it("lets the call run when the hook's deadline runs out", async () => {
    const p = run("PreToolUse", pre("Bash", "tu1"), "tu1");
    const c = await f.next();
    tm.fire();
    expect(await p).toEqual({});
    await c.closed;
  });

  it("lets the call run on an interrupt", async () => {
    const ac = new AbortController();
    const p = hook(hooks, "PreToolUse")(pre("Bash", "tu1"), "tu1", {
      signal: ac.signal,
    });
    const c = await f.next();
    ac.abort();
    outputs.push(await p);
    await c.closed;
  });

  it("lets the call run at once without flowd", async () => {
    const gone = new Admission(join(tmpdir(), "no-such-flowd.sock"), {
      timer: tm.set,
    });
    const o = await hook(gone.hooks(), "PreToolUse")(
      pre("Bash", "tu1"),
      "tu1",
      { signal },
    );
    outputs.push(o);
    gone.close();
  });
});
