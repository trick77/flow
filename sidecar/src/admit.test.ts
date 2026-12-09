import { mkdirSync, mkdtempSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";

import type {
  HookCallback,
  HookCallbackMatcher,
  HookEvent,
  HookInput,
  HookJSONOutput,
  SDKMessage,
} from "@anthropic-ai/claude-agent-sdk";
import { afterEach, beforeEach, describe, expect, it } from "vitest";

import { admit, Admission, repoOf, type SetTimer } from "./admit.js";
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
    ["garbage", "not json"],
    ["no object", "[true]"],
    ["canceled", JSON.stringify({ error: "canceled" })],
    ["admitted not true", JSON.stringify({ admitted: "yes" })],
  ])("lets the call run on a bad answer: %s", async (_, line) => {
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
    } finally {
      rmSync(root, { recursive: true, force: true });
    }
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
    a.taskMessage(
      taskMessage("task_notification", "b1", { status: "stopped" }),
    );
    await c1.closed;
    expect(c1.reportedDone()).toBe(true);
  });

  it("releases a heavy background command whose end came before its launch's PostToolUse", async () => {
    const c = await admitted("tu1", true);
    a.taskMessage(taskMessage("task_notification", "b1", { status: "failed" }));
    await run("PostToolUse", post("tu1", { backgroundTaskId: "b1" }));
    await c.closed;
    expect(c.reportedDone()).toBe(true);
  });

  it("releases a light background command at launch", async () => {
    const c = await admitted("tu1", false);
    await run("PostToolUse", post("tu1", { backgroundTaskId: "b1" }));
    await c.closed;
    // Only its launch ran so far.
    expect(c.reportedDone()).toBe(false);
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
