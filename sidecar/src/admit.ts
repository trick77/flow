// Load admission (docs/architecture.md, "Load admission"): before a Bash
// call runs, the PreToolUse hook asks flowd over flowd.sock whether it may
// start, and keeps the connection (the ticket) open while the command runs;
// closing it is the release, from which flowd learns the command's weight.
// flowd identifies the session from this process's cgroup.
//
// It never stops a call: any error (no socket, flowd down, a bad answer), the
// hook's own deadline and an interrupt all let the call run at once. The
// hook never returns updatedInput: in auto and plan a call whose input a hook
// changed is refused (see subagentHook).

import { readFile, stat } from "node:fs/promises";
import { createConnection } from "node:net";
import { basename, dirname, join, resolve, sep } from "node:path";

import type {
  HookCallback,
  HookCallbackMatcher,
  HookEvent,
  HookInput,
  HookJSONOutput,
  PermissionResult,
  SDKMessage,
} from "@anthropic-ai/claude-agent-sdk";

import { obj, str } from "./util.js";

// ADMIT_DEADLINE_MS: the hook's own limit. flowd admits at 10 min the
// latest; past that the call runs without its answer. Below the matcher's
// timeout: a hook Claude Code aborts blocks the call (measured on Claude
// Code 2.1.337: without a matcher timeout it aborts at 600 s, and the call
// is not executed, onFailure continue or not).
export const ADMIT_DEADLINE_MS = 11 * 60_000;
const MATCHER_TIMEOUT_S = 3600;

// MAX_COMMAND caps the command sent: flowd keys on its first 200
// normalized characters, and a heredoc must not outgrow flowd's line limit.
const MAX_COMMAND = 4096;
// MAX_ANSWER bounds the answer line read.
const MAX_ANSWER = 4096;
// MAX_ENDED bounds the task ends remembered for a PostToolUse still to come.
const MAX_ENDED = 256;

// RESULT_GRACE_MS: how long a call's result waits for its PostToolUse before
// its ticket is just closed.
const RESULT_GRACE_MS = 10_000;

// DONE_LINE tells flowd the command really finished, so it learns from the
// run; a plain close (refused, swept, gone) releases without learning.
const DONE_LINE = '{"done":true}\n';
// END_STATES: the task_updated states that end a background task.
const END_STATES = ["completed", "failed", "killed"];

// Ticket is one admitted command: heavy as flowd counts it. done releases a
// command that finished, close any other; the first of them counts.
export interface Ticket {
  heavy: boolean;
  done(): void;
  close(): void;
}

export interface AdmitRequest {
  toolId: string;
  command: string;
  repo: string;
}

export type SetTimer = (fn: () => void, ms: number) => () => void;

function setTimer(fn: () => void, ms: number): () => void {
  const t = setTimeout(fn, ms);
  // A deadline or grace never keeps the sidecar alive.
  t.unref();
  return () => clearTimeout(t);
}

// admit asks flowd at socket and resolves with the ticket once admitted;
// null at once on any error, on a refusal, at the deadline or on signal, the
// connection then closed.
export function admit(
  socket: string,
  req: AdmitRequest,
  signal: AbortSignal,
  deadlineMs: number,
  timer: SetTimer = setTimer,
): Promise<Ticket | null> {
  return new Promise((resolve) => {
    if (signal.aborted) {
      resolve(null);
      return;
    }
    let done = false;
    let buf = "";
    const conn = createConnection(socket);
    // Never half-close: flowd reads any end of the stream as the caller gone.
    const close = (): void => {
      conn.destroy();
    };
    const finish = (t: Ticket | null): void => {
      if (done) return;
      done = true;
      cancel();
      signal.removeEventListener("abort", onAbort);
      if (t === null) close();
      resolve(t);
    };
    const onAbort = (): void => finish(null);
    const cancel = timer(() => finish(null), deadlineMs);
    signal.addEventListener("abort", onAbort, { once: true });
    // For the connection's whole life: a ticket held for minutes may fail.
    conn.on("error", () => finish(null));
    conn.on("close", () => finish(null));
    conn.setEncoding("utf8");
    conn.on("connect", () => {
      conn.write(
        JSON.stringify({
          op: "admit",
          toolId: req.toolId,
          command: req.command.slice(0, MAX_COMMAND),
          repo: req.repo,
        }) + "\n",
      );
    });
    conn.on("data", (chunk: string) => {
      if (done) return;
      buf += chunk;
      const i = buf.indexOf("\n");
      if (i < 0) {
        if (buf.length > MAX_ANSWER) finish(null);
        return;
      }
      let a: Record<string, unknown> | undefined;
      try {
        a = obj(JSON.parse(buf.slice(0, i)));
      } catch {
        a = undefined;
      }
      // Canceled (an interrupt, admit.cancel): the interrupt stops the command,
      // there is nothing to hold. A bad answer: the call runs.
      if (a?.admitted !== true) {
        finish(null);
        return;
      }
      // A ticket never keeps the sidecar alive.
      conn.unref();
      let ended = false;
      finish({
        heavy: a.heavy === true,
        close: () => {
          if (ended) return;
          ended = true;
          close();
        },
        done: () => {
          if (ended) return;
          ended = true;
          // flowd closes on reading it; the stream's end is the fallback.
          conn.end(DONE_LINE);
        },
      });
    });
  });
}

// LEAD_CD is a command's leading `cd <dir> &&`/`;`, the directory unquoted in
// group 1, 2 or 3.
const LEAD_CD = /^\s*cd\s+(?:"([^"]*)"|'([^']*)'|([^\s;&|]+))\s*(?:&&|;)/;
// WORKTREE_GITDIR: a linked worktree's .git file points into its main
// repository's .git/worktrees.
const WORKTREE_GITDIR = `${sep}.git${sep}worktrees${sep}`;

// commandDir is where a command runs its check: cwd, or the directory of its
// leading cd chain (flowd strips that from the key, so the repo must come
// from it; a multi-repo session's cwd is in no repository). A target with an
// expansion stays unresolved: cwd.
export function commandDir(cwd: string, command: string): string {
  let dir = cwd;
  let rest = command;
  for (let m = LEAD_CD.exec(rest); m !== null; m = LEAD_CD.exec(rest)) {
    const target = m[1] ?? m[2] ?? m[3] ?? "";
    if (target === "" || /[$`~*?]/.test(target)) return cwd;
    dir = resolve(dir, target);
    rest = rest.slice(m[0].length);
  }
  return dir;
}

// repoOf is the repository of a working directory, as flowd keys a command:
// the name of the nearest directory holding .git, or for a linked worktree
// (.git a file pointing into another repository's .git/worktrees) that main
// repository's name, so every worktree shares one table entry; "" outside
// any.
export async function repoOf(cwd: string): Promise<string> {
  let dir = cwd;
  for (;;) {
    const git = join(dir, ".git");
    let isFile: boolean | undefined;
    try {
      isFile = (await stat(git)).isFile();
    } catch {
      // not here
    }
    if (isFile !== undefined) {
      if (isFile) {
        try {
          const m = /^gitdir:\s*(.+)$/m.exec(await readFile(git, "utf8"));
          const gd = m?.[1] === undefined ? "" : resolve(dir, m[1].trim());
          const i = gd.indexOf(WORKTREE_GITDIR);
          if (i > 0) return basename(gd.slice(0, i));
        } catch {
          // unreadable: the directory's own name
        }
      }
      return basename(dir);
    }
    const up = dirname(dir);
    if (up === dir) return "";
    dir = up;
  }
}

// Running is a call's ticket until its PostToolUse, with the request that
// got it. subagent: the call is a subagent's (its hook input carried an
// agent_id).
interface Running {
  t: Ticket;
  req: AdmitRequest;
  subagent: boolean;
}

export interface AdmissionOptions {
  deadlineMs?: number;
  timer?: SetTimer;
}

// Admission holds one query's tickets. A call's ticket lives from its
// PreToolUse to its PostToolUse; one that launched a background task moves
// to the task until the task's end message (no hook fires then), light or
// heavy: the command still runs in the session's unit, so flowd must count
// it as overlapping others, and learns from it once it completes. Only a finished command (PostToolUse
// of a call run in the foreground, a task that completed) reports done;
// every other release just closes. A call that never gets its PostToolUse
// (refused, failed, interrupted, denied by another hook) is released by the
// refusal, the failure hook, its result (toolResults) or the end of its turn. close ends them all: the query is gone, and
// its background tasks with it.
export class Admission {
  private readonly socket: string;
  private readonly deadlineMs: number;
  private readonly timer: SetTimer | undefined;
  // running: by tool use id. background: by task id.
  private readonly running = new Map<string, Running>();
  private readonly background = new Map<string, Ticket>();
  // ended: tasks whose end came while no ticket waited for it, the latest
  // MAX_ENDED, each with whether it completed.
  private readonly ended = new Map<string, boolean>();
  // closing aborts the admits still waiting when the query goes.
  private readonly closing = new AbortController();

  constructor(socket: string, o: AdmissionOptions = {}) {
    this.socket = socket;
    this.deadlineMs = o.deadlineMs ?? ADMIT_DEADLINE_MS;
    this.timer = o.timer;
  }

  // hooks are the matchers this query adds. The callbacks check the tool
  // name themselves: the matcher is a pattern.
  hooks(): Partial<Record<HookEvent, HookCallbackMatcher[]>> {
    const released: HookCallback = async (input) => {
      if (
        (input.hook_event_name === "PostToolUseFailure" ||
          input.hook_event_name === "PermissionDenied") &&
        input.tool_name === "Bash"
      ) {
        this.release(input.tool_use_id);
      }
      return {};
    };
    return {
      PreToolUse: [
        {
          matcher: "Bash",
          timeout: MATCHER_TIMEOUT_S,
          hooks: [(input, id, o) => this.pre(input, id, o.signal)],
        },
      ],
      PostToolUse: [
        { matcher: "Bash", hooks: [async (input) => this.post(input)] },
      ],
      PostToolUseFailure: [{ matcher: "Bash", hooks: [released] }],
      PermissionDenied: [{ matcher: "Bash", hooks: [released] }],
    };
  }

  private async pre(
    input: HookInput,
    toolUseID: string | undefined,
    signal: AbortSignal,
  ): Promise<HookJSONOutput> {
    try {
      if (input.hook_event_name !== "PreToolUse") return {};
      if (input.tool_name !== "Bash") return {};
      const id = toolUseID ?? input.tool_use_id;
      const command = str(obj(input.tool_input)?.command);
      if (command === undefined || this.closing.signal.aborted) return {};
      const repo = await repoOf(commandDir(input.cwd, command));
      await this.hold(
        { toolId: id, command, repo },
        input.agent_id !== undefined,
        signal,
      );
    } catch {
      // never in the call's way
    }
    return {};
  }

  // hold admits a call and keeps its ticket as running; it never fails.
  private async hold(
    req: AdmitRequest,
    subagent: boolean,
    signal: AbortSignal,
  ): Promise<void> {
    if (this.closing.signal.aborted) return;
    const both = AbortSignal.any([signal, this.closing.signal]);
    const t = await admit(this.socket, req, both, this.deadlineMs, this.timer);
    if (t === null) return;
    if (both.aborted) {
      t.close();
      return;
    }
    this.running.get(req.toolId)?.t.close();
    this.running.set(req.toolId, { t, req, subagent });
  }

  // prompted wraps the permission prompt of a call (canUseTool, after its
  // PreToolUse): a call holding a ticket gives it up while the owner decides,
  // for it does not run yet, and is admitted again once allowed, before the
  // allow goes back. That admit never stops the call either: an error or its
  // deadline lets it run. A denied call never runs and holds nothing.
  async prompted(
    toolUseId: string,
    signal: AbortSignal,
    ask: () => Promise<PermissionResult>,
  ): Promise<PermissionResult> {
    const held = this.running.get(toolUseId);
    if (held === undefined) return ask();
    this.running.delete(toolUseId);
    held.t.close();
    const answer = await ask();
    if (answer.behavior !== "allow") return answer;
    try {
      await this.hold(held.req, held.subagent, signal);
    } catch {
      // never in the call's way
    }
    return answer;
  }

  private post(input: HookInput): HookJSONOutput {
    if (input.hook_event_name !== "PostToolUse") return {};
    if (input.tool_name !== "Bash") return {};
    const t = this.running.get(input.tool_use_id)?.t;
    if (t === undefined) return {};
    this.running.delete(input.tool_use_id);
    const response = obj(input.tool_response);
    const task = str(response?.backgroundTaskId);
    if (task === undefined) {
      // Run to its end, unless cut short.
      if (response?.interrupted === true) t.close();
      else t.done();
    } else if (this.closing.signal.aborted) {
      t.close();
    } else if (this.ended.has(task)) {
      if (this.ended.get(task) === true) t.done();
      else t.close();
      this.ended.delete(task);
    } else {
      this.background.get(task)?.close();
      this.background.set(task, t);
    }
    return {};
  }

  // release ends a call's ticket that gets no PostToolUse (refused).
  release(toolUseId: string): void {
    this.running.get(toolUseId)?.t.close();
    this.running.delete(toolUseId);
  }

  // toolResults ends the tickets of calls whose result came back without a
  // PostToolUse, after RESULT_GRACE_MS (the hook may still be on its way): a
  // call another PreToolUse hook denied gets none of the release hooks, and
  // a subagent's call would otherwise outlive its turn.
  toolResults(m: SDKMessage): void {
    if (m.type !== "user") return;
    const content = obj((m as Record<string, unknown>).message)?.content;
    if (!Array.isArray(content)) return;
    for (const c of content) {
      const b = obj(c);
      const id = str(b?.tool_use_id);
      if (b?.type !== "tool_result" || id === undefined) continue;
      const r = this.running.get(id);
      if (r === undefined) continue;
      (this.timer ?? setTimer)(() => {
        if (this.running.get(id) === r) this.release(id);
      }, RESULT_GRACE_MS);
    }
  }

  // taskMessage ends a background task's ticket on its end: its
  // task_notification, or a task_updated to an end state. Only a task that
  // completed reports done: a stopped, killed or failed one was cut short.
  taskMessage(m: SDKMessage): void {
    if (m.type !== "system") return;
    const raw = m as Record<string, unknown>;
    const id = str(raw.task_id);
    if (id === undefined) return;
    let status: string;
    if (raw.subtype === "task_notification") status = String(raw.status);
    else if (raw.subtype === "task_updated")
      status = String(obj(raw.patch)?.status);
    else return;
    if (raw.subtype === "task_updated" && !END_STATES.includes(status)) return;
    const completed = status === "completed";
    const t = this.background.get(id);
    if (t !== undefined) {
      if (completed) t.done();
      else t.close();
      this.background.delete(id);
      return;
    }
    // A command that ends at once may report it before its PostToolUse.
    this.ended.delete(id);
    this.ended.set(id, completed);
    if (this.ended.size > MAX_ENDED) {
      this.ended.delete(this.ended.keys().next().value as string);
    }
  }

  // turnEnded releases the calls still counted as running: the turn's own
  // are done. A subagent's call keeps its ticket until its PostToolUse or
  // failure (a background subagent outlives the turn), background tasks
  // theirs (a turn's interrupt spares them).
  turnEnded(): void {
    for (const [id, r] of this.running) {
      if (r.subagent) continue;
      r.t.close();
      this.running.delete(id);
    }
  }

  // close releases everything and lets no admit through any more.
  close(): void {
    this.closing.abort();
    for (const r of this.running.values()) r.t.close();
    this.running.clear();
    for (const t of this.background.values()) t.close();
    this.background.clear();
    this.ended.clear();
  }
}
