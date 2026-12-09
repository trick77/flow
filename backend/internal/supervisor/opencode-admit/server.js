// Flow's load admission for OpenCode (docs/architecture.md, "Load admission"): before a shell call runs, the
// execute.before hook asks flowd over flowd.sock (op admit, the session named in the request: every OpenCode session
// runs in the one opencode serve unit) and keeps the connection (the ticket) open while the command runs. A command
// that finished writes {"done":true} before the close, so flowd learns its weight; any other end just closes.
//
// flowd writes this file and the config that loads it (supervisor/prepare.go); OpenCode runs it in its own Bun, so
// only node: built-ins, no build step. It never stops a call: any error, its own deadline and a refusal let the call
// go on at once. OpenCode awaits execute.before without a timeout and tells it of no interrupt, so the events below
// end a waiting admit too (measured on opencode 2.4.5: session.tool.failed and session.execution.interrupted arrive
// while the hook waits), and the host sends admit.cancel after its interrupt.

import { readFile, stat } from "node:fs/promises";
import { createConnection } from "node:net";
import { basename, dirname, join, resolve, sep } from "node:path";

// DEADLINE_MS: the hook's own limit. flowd admits at 10 min the latest.
export const DEADLINE_MS = 11 * 60_000;
// MAX_COMMAND caps the command sent: flowd keys on its first 200 normalized characters, and a heredoc must not
// outgrow flowd's line limit. MAX_ANSWER bounds the answer line read.
const MAX_COMMAND = 4096;
const MAX_ANSWER = 4096;
// MAX_EXITED bounds the shell ends remembered for a background launch whose execute.after is still to come.
const MAX_EXITED = 256;
// MAX_PARENTS bounds the subagent sessions remembered; MAX_DEPTH the parents followed up to the root.
const MAX_PARENTS = 1024;
const MAX_DEPTH = 16;
const DONE_LINE = '{"done":true}\n';

// ENDS are the events that end tickets or waits, and those that tell a subagent session's parent.
export const ENDS = [
  "session.created",
  "session.deleted",
  "session.tool.success",
  "session.tool.failed",
  "session.execution.succeeded",
  "session.execution.interrupted",
  "session.execution.failed",
  "shell.exited",
  "shell.deleted",
];

// admit asks flowd at socket and resolves with the ticket ({heavy, done(), close()}) once admitted; null at once on
// any error, a refusal, the deadline or signal, the connection then closed.
export function admit(socket, req, signal, deadlineMs) {
  return new Promise((resolveTicket) => {
    if (signal.aborted) {
      resolveTicket(null);
      return;
    }
    let settled = false;
    let buf = "";
    const conn = createConnection(socket);
    const finish = (t) => {
      if (settled) return;
      settled = true;
      clearTimeout(timer);
      signal.removeEventListener("abort", onAbort);
      // Never half-close: flowd reads any end of the stream as the caller gone.
      if (t === null) conn.destroy();
      resolveTicket(t);
    };
    const onAbort = () => finish(null);
    const timer = setTimeout(() => finish(null), deadlineMs);
    signal.addEventListener("abort", onAbort, { once: true });
    // For the connection's whole life: a ticket held for minutes may fail.
    conn.on("error", () => finish(null));
    conn.on("close", () => finish(null));
    conn.setEncoding("utf8");
    conn.on("connect", () => {
      conn.write(
        JSON.stringify({
          op: "admit",
          session: req.session,
          origin: req.origin,
          toolId: req.toolId,
          command: req.command.slice(0, MAX_COMMAND),
          repo: req.repo,
        }) + "\n",
      );
    });
    conn.on("data", (chunk) => {
      if (settled) return;
      buf += chunk;
      const i = buf.indexOf("\n");
      if (i < 0) {
        if (buf.length > MAX_ANSWER) finish(null);
        return;
      }
      let a;
      try {
        a = JSON.parse(buf.slice(0, i));
      } catch {
        a = undefined;
      }
      // Canceled: the session's interrupt stops the command, there is nothing to hold. A bad answer: the call goes on.
      if (a === null || typeof a !== "object" || a.admitted !== true) {
        finish(null);
        return;
      }
      // A ticket never keeps serve alive.
      conn.unref();
      let ended = false;
      finish({
        heavy: a.heavy === true,
        close() {
          if (ended) return;
          ended = true;
          conn.destroy();
        },
        done() {
          if (ended) return;
          ended = true;
          // flowd closes on reading it; the stream's end is the fallback.
          conn.end(DONE_LINE);
        },
      });
    });
  });
}

// LEAD_CD is a command's leading `cd <dir> &&`/`;`, the directory unquoted in group 1, 2 or 3. WORKTREE_GITDIR: a
// linked worktree's .git file points into its main repository's .git/worktrees.
const LEAD_CD = /^\s*cd\s+(?:"([^"]*)"|'([^']*)'|([^\s;&|]+))\s*(?:&&|;)/;
const WORKTREE_GITDIR = `${sep}.git${sep}worktrees${sep}`;

// commandDir is where a command runs its check: cwd, or the directory of its leading cd chain (flowd strips that from
// the key, so the repo must come from it). A target with an expansion stays unresolved: cwd.
export function commandDir(cwd, command) {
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

// repoOf is the repository of a working directory, as flowd keys a command: the name of the nearest directory holding
// .git, or for a linked worktree (.git a file pointing into another repository's .git/worktrees) that main repository's
// name, so every worktree shares one table entry; "" outside any.
export async function repoOf(cwd) {
  let dir = cwd;
  for (;;) {
    const git = join(dir, ".git");
    let isFile;
    try {
      isFile = (await stat(git)).isFile();
    } catch {
      // not here
    }
    if (isFile !== undefined) {
      if (isFile) {
        try {
          const m = /^gitdir:\s*(.+)$/m.exec(await readFile(git, "utf8"));
          const gd = m ? resolve(dir, m[1].trim()) : "";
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

// Admission holds one plugin instance's waits and tickets. A shell call's ticket lives from execute.before to
// execute.after (which also comes for a call its interrupt killed, with status error); a call moved to the background
// keeps its ticket, light or heavy, until its shell exits: it still runs, overlaps others and is learnt from. Only a command that ran to its end
// reports done. The events end what the hooks miss: a call's failure or its session's end aborts its wait and closes
// its foreground ticket.
//
// A subagent's call runs in a session OpenCode created under the Flow session's (session.created with parentID), whose
// id is OpenCode's own and names no Flow session: flowd is asked under the root of its parents, so the call is held
// and shown as the Flow session's; its own id goes along as origin, so the root's interrupt (admit.cancel) does not end
// its waits. A child created before this plugin loaded is asked under its own id: flowd admits that at once.
export class Admission {
  constructor({ socket, directory = "", deadlineMs = DEADLINE_MS }) {
    this.socket = socket;
    this.directory = directory;
    this.deadlineMs = deadlineMs;
    // waiting and running by call id, each with its session; background by shell id; exited: shell id to status;
    // parents: subagent session id to its parent's.
    this.waiting = new Map();
    this.running = new Map();
    this.background = new Map();
    this.exited = new Map();
    this.parents = new Map();
  }

  // root is the session a call of session counts for: the top of its parents.
  root(session) {
    let s = session;
    for (let i = 0; i < MAX_DEPTH && this.parents.has(s); i++) s = this.parents.get(s);
    return s;
  }

  async before(e) {
    try {
      if (e?.tool !== "shell" || typeof this.socket !== "string" || this.socket === "") return;
      const command = e.input?.command;
      const id = e.id;
      const session = e.sessionID;
      if (typeof command !== "string" || typeof id !== "string" || typeof session !== "string") return;
      const abort = new AbortController();
      this.waiting.get(id)?.abort.abort();
      const wait = { session, abort };
      this.waiting.set(id, wait);
      try {
        const workdir = typeof e.input.workdir === "string" ? e.input.workdir : "";
        const dir = workdir !== "" ? resolve(this.directory || "/", workdir) : this.directory;
        const repo = dir ? await repoOf(commandDir(dir, command)) : "";
        // Counted as the root's, canceled with its own session's interrupt (origin).
        const t = await admit(
          this.socket,
          { session: this.root(session), origin: session, toolId: id, command, repo },
          abort.signal,
          this.deadlineMs,
        );
        if (t === null) return;
        if (abort.signal.aborted) {
          t.close();
          return;
        }
        this.running.get(id)?.ticket.close();
        this.running.set(id, { session, ticket: t });
      } finally {
        if (this.waiting.get(id) === wait) this.waiting.delete(id);
      }
    } catch {
      // never in the call's way
    }
  }

  after(e) {
    try {
      if (e?.tool !== "shell") return;
      const r = this.running.get(e.id);
      if (r === undefined) return;
      this.running.delete(e.id);
      const t = r.ticket;
      if (e.status !== "completed") {
        t.close();
        return;
      }
      const md = e.result?.metadata;
      const shell = md?.status === "running" && typeof md.shellID === "string" ? md.shellID : "";
      if (shell === "") {
        t.done();
      } else if (this.exited.has(shell)) {
        this.endShell(t, this.exited.get(shell));
        this.exited.delete(shell);
      } else {
        this.background.get(shell)?.close();
        this.background.set(shell, t);
      }
    } catch {
      // never in the call's way
    }
  }

  event(ev) {
    const data = ev?.data;
    if (data === null || typeof data !== "object") return;
    switch (ev.type) {
      case "session.created":
        if (typeof data.sessionID === "string" && typeof data.parentID === "string" && data.parentID !== "") {
          this.parents.set(data.sessionID, data.parentID);
          if (this.parents.size > MAX_PARENTS) this.parents.delete(this.parents.keys().next().value);
        }
        break;
      case "session.deleted":
        this.parents.delete(data.sessionID);
        break;
      case "session.tool.success":
        this.waiting.get(data.id)?.abort.abort();
        break;
      case "session.tool.failed":
        this.waiting.get(data.id)?.abort.abort();
        this.closeRunning(data.id);
        break;
      case "session.execution.succeeded":
      case "session.execution.interrupted":
      case "session.execution.failed":
        // The session's turn is over: nothing of it waits or runs in the foreground any more. Background shells
        // run on.
        for (const w of this.waiting.values()) if (w.session === data.sessionID) w.abort.abort();
        for (const [id, r] of this.running) if (r.session === data.sessionID) this.closeRunning(id);
        break;
      case "shell.exited":
      case "shell.deleted": {
        const status = ev.type === "shell.exited" ? data.status : "deleted";
        const t = this.background.get(data.id);
        if (t !== undefined) {
          this.background.delete(data.id);
          this.endShell(t, status);
          break;
        }
        // A command that ends at once may report it before its execute.after.
        this.exited.set(data.id, status);
        if (this.exited.size > MAX_EXITED) this.exited.delete(this.exited.keys().next().value);
        break;
      }
    }
  }

  closeRunning(id) {
    const r = this.running.get(id);
    if (r === undefined) return;
    this.running.delete(id);
    r.ticket.close();
  }

  endShell(t, status) {
    if (status === "exited") t.done();
    else t.close();
  }

  // follow feeds the events of an async iterable to event until it ends.
  async follow(events) {
    try {
      for await (const ev of events) this.event(ev);
    } catch {
      // the hooks still release; only the backstop is gone
    }
  }
}

export default {
  id: "flow-admit",
  setup(ctx) {
    const a = new Admission({ socket: ctx.options?.socket, directory: ctx.location?.directory });
    const quiet = (p) => Promise.resolve(p).catch(() => {});
    quiet(ctx.tool.hook("execute.before", (e) => a.before(e)));
    quiet(ctx.tool.hook("execute.after", (e) => a.after(e)));
    try {
      void a.follow(ctx.event.subscribe({ types: ENDS }));
    } catch {
      // no events: the hooks alone
    }
  },
};
