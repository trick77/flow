// Merge guard (docs/architecture.md, "Course and merge guard"): before a
// Bash call that may merge runs, the PreToolUse hook asks the session host
// over its own socket (op course_check) and denies the call with the host's
// sentence when a stamp is missing. Only an orchestrator session's host hands
// the socket in the start spec (guardSocket).
//
// Fail closed, unlike admission: a command that may merge and gets no answer
// (no socket, host gone, a bad answer, the deadline) is denied; the agent can
// run it again. Every other command never asks. The guard is a lock on the
// standard paths (gh pr merge, git push to the default branch, --no-verify),
// not on everything a shell can do: the host decides what merges
// (internal/course, Merging), mayMerge only spares it the commands that
// cannot.

import { createConnection } from "node:net";

import type {
  HookCallback,
  HookCallbackMatcher,
  HookJSONOutput,
} from "@anthropic-ai/claude-agent-sdk";

import { obj, str } from "./util.js";

// GUARD_DEADLINE_MS: the host reads git in every worktree (bounded at 5 s)
// before it answers.
export const GUARD_DEADLINE_MS = 30_000;
// MAX_LINE: the host's request line limit (event.MaxLine).
const MAX_LINE = 1 << 20;
const MAX_ANSWER = 16 << 10;

const UNREACHABLE =
  "Flow's merge guard could not check this command (the session host did not answer). Run it again; if this repeats, tell the owner.";
const TOO_LONG =
  "Flow's merge guard cannot check a command this long. Run the merge or push as a command of its own.";

// mayMerge is the cheap prefilter: false only for a command that can name
// neither `gh … merge` nor `git … push`. It must never be false for a command
// the host's Merging reads as a merge (contract/fixtures/merge.jsonl).
export function mayMerge(command: string): boolean {
  return (
    (/\bgh\b/.test(command) && /\bmerge\b/.test(command)) ||
    (/\bgit\b/.test(command) && /\bpush\b/.test(command))
  );
}

export interface Verdict {
  deny: boolean;
  reason?: string;
}

// check asks the host at socket; a deny with UNREACHABLE on any failure. cwd
// is where the command starts: the host checks the gate of the repository
// it merges in ("": unknown, every repository's).
export function check(
  socket: string,
  command: string,
  signal: AbortSignal,
  deadlineMs = GUARD_DEADLINE_MS,
  cwd = "",
): Promise<Verdict> {
  const unreachable: Verdict = { deny: true, reason: UNREACHABLE };
  return new Promise((resolve) => {
    if (signal.aborted) {
      resolve(unreachable);
      return;
    }
    // The whole command goes to the host: a merge after a long heredoc must not
    // fall off a cut. One past the host's line limit is denied, not cut.
    const line =
      JSON.stringify({
        id: "guard",
        op: "course_check",
        check: { command, ...(cwd !== "" && { cwd }) },
      }) + "\n";
    if (Buffer.byteLength(line) > MAX_LINE) {
      resolve({ deny: true, reason: TOO_LONG });
      return;
    }
    let done = false;
    let buf = "";
    const conn = createConnection(socket);
    const finish = (v: Verdict): void => {
      if (done) return;
      done = true;
      clearTimeout(t);
      signal.removeEventListener("abort", onAbort);
      conn.destroy();
      resolve(v);
    };
    const onAbort = (): void => finish(unreachable);
    const t = setTimeout(() => finish(unreachable), deadlineMs);
    t.unref();
    signal.addEventListener("abort", onAbort, { once: true });
    conn.on("error", () => finish(unreachable));
    conn.on("close", () => finish(unreachable));
    conn.setEncoding("utf8");
    conn.on("connect", () => {
      conn.write(line);
    });
    conn.on("data", (chunk: string) => {
      buf += chunk;
      const i = buf.indexOf("\n");
      if (i < 0) {
        if (buf.length > MAX_ANSWER) finish(unreachable);
        return;
      }
      let a: Record<string, unknown> | undefined;
      try {
        a = obj(JSON.parse(buf.slice(0, i)));
      } catch {
        a = undefined;
      }
      const c = obj(a?.check);
      if (a === undefined || str(a.error) !== undefined || c === undefined) {
        finish(unreachable);
        return;
      }
      finish(
        c.deny === true
          ? { deny: true, reason: str(c.reason) ?? UNREACHABLE }
          : { deny: false },
      );
    });
  });
}

// guardHook denies a Bash call the host refuses; subagents' calls too, a
// merge is a merge whoever runs it.
export function guardHook(socket: string, deadlineMs?: number): HookCallback {
  return async (input, _id, o): Promise<HookJSONOutput> => {
    if (input.hook_event_name !== "PreToolUse") return {};
    if (input.tool_name !== "Bash") return {};
    const command = str(obj(input.tool_input)?.command);
    if (command === undefined || !mayMerge(command)) return {};
    const v = await check(socket, command, o.signal, deadlineMs, input.cwd);
    if (!v.deny) return {};
    return {
      hookSpecificOutput: {
        hookEventName: "PreToolUse",
        permissionDecision: "deny",
        permissionDecisionReason: v.reason,
      },
    };
  };
}

// guardMatcher blocks the call when the hook itself fails: fail closed.
export function guardMatcher(
  socket: string,
  deadlineMs?: number,
): HookCallbackMatcher {
  return {
    matcher: "Bash",
    hooks: [guardHook(socket, deadlineMs)],
    timeout: Math.ceil((deadlineMs ?? GUARD_DEADLINE_MS) / 1000) + 30,
    onFailure: "block",
  };
}
