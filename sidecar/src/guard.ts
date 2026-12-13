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

// Spec guard (docs/architecture.md, "Session kind"): a spec session writes a
// checked plan and never commits; its Bash calls that commit, push, merge,
// tag, rewrite or set aside history, or run `gh pr`/`gh release` are denied,
// in every mode and for its subagents, without asking anyone. In spirit the
// implementer's git denies of the OpenCode adapter
// (backend/internal/opencode/modes.go, implementerGit), narrowed to what
// publishes or moves history: a spec session's mock files are its own. It
// stops a slip, it is not a boundary: a command behind a variable, `sh -c`,
// `eval` or an alias, `gh api`, a git option with a separate value other
// than -C and -c, a wrapper not in SPEC_WRAPPERS (`nice`, `timeout`) or a
// wrapper option with a separate value it does not list passes.

export const SPEC_REFUSED =
  "A spec session never commits, pushes, merges, tags or opens a pull request: this command is refused. Leave the plan to the owner; another session builds it.";

// SPEC_GIT are the git subcommands a spec session is refused, also in their
// read-only forms (`git stash list`, `git tag`), as the implementer's denies.
const SPEC_GIT: ReadonlySet<string> = new Set([
  "commit",
  "push",
  "pull",
  "merge",
  "rebase",
  "reset",
  "stash",
  "tag",
  "cherry-pick",
  "revert",
  "am",
  "update-ref",
]);

// SPEC_GH are the gh commands a spec session is refused, every subcommand.
const SPEC_GH: ReadonlySet<string> = new Set(["pr", "release"]);

// SPEC_KEYWORDS are the shell's reserved words that may stand before a
// command in one simple command as specRefuses splits them (`then git push`,
// `do git commit`); `if`/`while`/`until` take a command too. `time` is a
// wrapper below: it takes options.
const SPEC_KEYWORDS: ReadonlySet<string> = new Set([
  "!",
  "{",
  "if",
  "then",
  "else",
  "elif",
  "while",
  "until",
  "do",
]);

// SPEC_WRAPPERS are commands that run the command after them, with the
// options of theirs that take a separate value, so `sudo -u root git push`
// reaches git.
const SPEC_WRAPPERS: ReadonlyMap<string, ReadonlySet<string>> = new Map([
  ["env", new Set(["-u", "-C", "-S"])],
  ["sudo", new Set(["-u", "-g", "-h", "-p", "-C", "-D", "-r", "-t", "-U"])],
  ["nohup", new Set<string>()],
  ["command", new Set<string>()],
  ["exec", new Set(["-a"])],
  ["time", new Set(["-f", "-o"])],
  ["xargs", new Set(["-I", "-n", "-L", "-P", "-d", "-E", "-s", "-a"])],
]);

// specRefuses reports whether one of the command's simple commands (split
// at ;, &, |, newlines, parentheses and backquotes; leading VAR=value words,
// shell keywords and wrappers with their options skipped) runs git with a
// SPEC_GIT subcommand, after git's options (-C and -c with their value), or
// gh with a SPEC_GH one. git and gh by path count too. Quotes are not
// parsed: a quoted separator may make a quoted command count, never hide a
// plain one.
export function specRefuses(command: string): boolean {
  for (const part of command.split(/[;&|\n()`]|\$\(/)) {
    const words = part.split(/\s+/).filter((w) => w !== "");
    let i = 0;
    for (;;) {
      const w = words[i];
      if (w === undefined) break;
      if (/^[A-Za-z_][A-Za-z0-9_]*=/.test(w) || SPEC_KEYWORDS.has(w)) {
        i++;
        continue;
      }
      const valued = SPEC_WRAPPERS.get(w.split("/").pop() ?? "");
      if (valued === undefined) break;
      i++;
      while (i < words.length && words[i].startsWith("-")) {
        i += valued.has(words[i]) ? 2 : 1;
      }
    }
    const name = words[i]?.split("/").pop();
    i++;
    if (name === "gh") {
      if (SPEC_GH.has(words[i] ?? "")) return true;
      continue;
    }
    if (name !== "git") continue;
    while (i < words.length && words[i].startsWith("-")) {
      i += words[i] === "-C" || words[i] === "-c" ? 2 : 1;
    }
    if (SPEC_GIT.has(words[i] ?? "")) return true;
  }
  return false;
}

// specGuardHook denies the Bash calls specRefuses while on() holds: a spec
// session the owner continued into building (its cap lifted) is no longer
// guarded, from the next call on, without a restart of the query.
export function specGuardHook(on: () => boolean = () => true): HookCallback {
  return (input): Promise<HookJSONOutput> => {
    if (
      input.hook_event_name !== "PreToolUse" ||
      input.tool_name !== "Bash" ||
      !on()
    ) {
      return Promise.resolve({});
    }
    const command = str(obj(input.tool_input)?.command);
    if (command === undefined || !specRefuses(command)) {
      return Promise.resolve({});
    }
    return Promise.resolve({
      hookSpecificOutput: {
        hookEventName: "PreToolUse",
        permissionDecision: "deny",
        permissionDecisionReason: SPEC_REFUSED,
      },
    });
  };
}

// specGuardMatcher is the spec guard's matcher; a failed hook blocks the call.
export function specGuardMatcher(on?: () => boolean): HookCallbackMatcher {
  return { matcher: "Bash", hooks: [specGuardHook(on)], onFailure: "block" };
}

// SPEC_CONTINUED is what the agent hears beside the approval of its plan
// when the owner continues the spec session here: ExitPlanMode allowed says
// to implement, but the session's role text still says it never commits.
export const SPEC_CONTINUED =
  "The owner continued this spec session into building: the spec rules are lifted, implement the approved plan here; commits and pushes are allowed.";

// continueNoteHook adds SPEC_CONTINUED to the result of the ExitPlanMode
// call whose approval continued the session: due() says so once.
export function continueNoteHook(due: () => boolean): HookCallback {
  return (input): Promise<HookJSONOutput> => {
    if (
      input.hook_event_name !== "PostToolUse" ||
      input.tool_name !== "ExitPlanMode" ||
      !due()
    ) {
      return Promise.resolve({});
    }
    return Promise.resolve({
      hookSpecificOutput: {
        hookEventName: "PostToolUse",
        additionalContext: SPEC_CONTINUED,
      },
    });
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
