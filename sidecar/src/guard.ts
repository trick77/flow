// Merge guard (docs/course.md, "Course and merge guard"): before a
// Bash call that may merge runs, the PreToolUse hook asks the session host
// over its own socket (op course_check) and denies the call with the host's
// sentence when a stamp is missing. Only an orchestrator or spec session's
// host hands the socket in the start spec (guardSocket); a spec session's
// course has no review or gate, so its host lets every merge through at once
// (the spec guard below refuses them).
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

import { byteLength, MAX_LINE } from "./limits.js";
import {
  commandParts,
  commandTexts,
  joinLines,
  type Part,
  shellWords,
} from "./shell.js";
import { obj, setTimer, str } from "./util.js";

// GUARD_DEADLINE_MS: the host reads git in every worktree (bounded at 5 s)
// before it answers.
export const GUARD_DEADLINE_MS = 30_000;
// GUARD_HOOK_TIMEOUT_S: the matcher's own limit, past the deadline.
export const GUARD_HOOK_TIMEOUT_S = GUARD_DEADLINE_MS / 1000 + 30;
const MAX_ANSWER = 16 << 10;

const UNREACHABLE =
  "Flow's merge guard could not check this command (the session host did not answer). Run it again; if this repeats, tell the owner.";
const TOO_LONG =
  "Flow's merge guard cannot check a command this long. Run the merge or push as a command of its own.";

// mayMerge is the cheap prefilter: false only for a command that can name
// none of `gh … merge`, `git … push` and `flowd land`. It must never be false for a command
// the host's Merging reads as a merge (contract/fixtures/merge.jsonl), so the
// words are looked for with quotes, backslashes and joined lines taken out too
// (`git pu\⏎sh`, `git "push"`).
export function mayMerge(command: string): boolean {
  return [command, joinLines(command).replace(/["'\\]/g, "")].some(
    (c) =>
      (/\bgh\b/.test(c) && /\bmerge\b/.test(c)) ||
      (/\bgit\b/.test(c) && /\bpush\b/.test(c)) ||
      (/\bflowd\b/.test(c) && /\bland\b/.test(c)),
  );
}

export interface Verdict {
  deny: boolean;
  reason?: string;
}

// askHost sends one request line to the host at socket and resolves with its
// answer, or undefined on any failure: no socket, the host gone, a bad or
// error answer, the abort, GUARD_DEADLINE_MS.
function askHost(
  socket: string,
  line: string,
  signal: AbortSignal,
): Promise<Record<string, unknown> | undefined> {
  return new Promise((resolve) => {
    if (signal.aborted) {
      resolve(undefined);
      return;
    }
    let done = false;
    let buf = "";
    const conn = createConnection(socket);
    const finish = (a: Record<string, unknown> | undefined): void => {
      if (done) return;
      done = true;
      cancel();
      signal.removeEventListener("abort", onAbort);
      conn.destroy();
      resolve(a);
    };
    const onAbort = (): void => finish(undefined);
    const cancel = setTimer(() => finish(undefined), GUARD_DEADLINE_MS);
    signal.addEventListener("abort", onAbort, { once: true });
    conn.on("error", () => finish(undefined));
    conn.on("close", () => finish(undefined));
    conn.setEncoding("utf8");
    conn.on("connect", () => {
      conn.write(line);
    });
    conn.on("data", (chunk: string) => {
      buf += chunk;
      const i = buf.indexOf("\n");
      if (i < 0) {
        if (buf.length > MAX_ANSWER) finish(undefined);
        return;
      }
      let a: Record<string, unknown> | undefined;
      try {
        a = obj(JSON.parse(buf.slice(0, i)));
      } catch {
        a = undefined;
      }
      finish(a !== undefined && str(a.error) === undefined ? a : undefined);
    });
  });
}

// check asks the host at socket; a deny with UNREACHABLE on any failure. cwd
// is where the command starts: the host checks the gate of the repository
// it merges in ("": unknown, every repository's).
export async function check(
  socket: string,
  command: string,
  signal: AbortSignal,
  cwd = "",
): Promise<Verdict> {
  const unreachable: Verdict = { deny: true, reason: UNREACHABLE };
  // The whole command goes to the host: a merge after a long heredoc must not
  // fall off a cut. One past the host's line limit is denied, not cut.
  const line =
    JSON.stringify({
      id: "guard",
      op: "course_check",
      check: { command, ...(cwd !== "" && { cwd }) },
    }) + "\n";
  if (byteLength(line) > MAX_LINE) {
    return { deny: true, reason: TOO_LONG };
  }
  const c = obj((await askHost(socket, line, signal))?.check);
  if (c === undefined) return unreachable;
  return c.deny === true
    ? { deny: true, reason: str(c.reason) ?? UNREACHABLE }
    : { deny: false };
}

// guardHook denies a Bash call the host refuses; subagents' calls too, a
// merge is a merge whoever runs it.
export function guardHook(socket: string): HookCallback {
  return async (input, _id, o): Promise<HookJSONOutput> => {
    if (input.hook_event_name !== "PreToolUse") return {};
    if (input.tool_name !== "Bash") return {};
    const command = str(obj(input.tool_input)?.command);
    if (command === undefined || !mayMerge(command)) return {};
    const v = await check(socket, command, o.signal, input.cwd);
    return v.deny ? deny(v.reason ?? UNREACHABLE) : {};
  };
}

// Spec guard (docs/processes.md, Session kind): a spec session writes a
// checked plan and never commits; its Bash calls that commit, push, merge,
// tag, rewrite or set aside history, or run `gh pr`/`gh release` are denied,
// in every mode and for its subagents, without asking anyone. In spirit the
// implementer's git denies of the OpenCode adapter
// (backend/internal/opencode/modes.go, implementerGit), narrowed to what
// publishes or moves history: a spec session's mock files are its own. It
// stops a slip, it is not a boundary: a command behind a variable, `sh -c`,
// `eval` or an alias, `gh api`, a wrapper not in SPEC_WRAPPERS or a wrapper
// option with a separate value it does not list passes.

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
  ["nice", new Set(["-n"])],
  ["timeout", new Set(["-s", "-k"])],
]);

// GIT_VALUED are git's own options that take the next word as their value.
const GIT_VALUED: ReadonlySet<string> = new Set([
  "-C",
  "-c",
  "--git-dir",
  "--work-tree",
  "--namespace",
  "--super-prefix",
  "--config-env",
]);

export interface SimpleCommand {
  name: string;
  args: string[];
  // subst is true when the part was cut at a command substitution opening
  // (`$(` or an opening backquote) right after its last word: its output is
  // one more argument the split does not show.
  subst: boolean;
}

// QUOTING are the commands that take quoted text and stdin as data, never as
// a command line to run, with the shell words that stand like one. A list of
// those that do run it (a shell, eval, ssh, flock, tmux, …) has no end, so
// every command not named here counts as one.
const QUOTING: ReadonlySet<string> = new Set([
  ..."grep egrep fgrep rg cat head tail wc sort uniq cut tr sed jq diff".split(
    " ",
  ),
  ..."echo printf tee ls cd pwd test [ [[ true false : sleep mkdir".split(" "),
  ..."export for case in esac fi done } python python3".split(" "),
]);

// QUOTING_GIT likewise for git's subcommands, QUOTING_GH for gh's groups:
// `git rebase -x`, `git submodule foreach`, `git bisect run` and `gh alias`
// run text.
const QUOTING_GIT: ReadonlySet<string> = new Set(
  "add blame branch checkout commit diff fetch grep log ls-files merge-base restore rev-list rev-parse show stash status switch tag".split(
    " ",
  ),
);
const QUOTING_GH: ReadonlySet<string> = new Set(
  "api issue pr release repo run search workflow".split(" "),
);

// SEPARATORS is what commandParts splits at.
const SEPARATORS = /[;&|\n()`]/;

// quotes reports whether the simple command takes its text as data only.
function quotes({ name, args }: SimpleCommand): boolean {
  if (name === "gh") return QUOTING_GH.has(ghGroup(args) ?? "");
  if (name !== "git") return QUOTING.has(name);
  const g = gitSub(args);
  if (g === undefined || !QUOTING_GIT.has(g.sub)) return false;
  // `git -c alias.x='!…'` runs its value.
  const own = args.slice(0, args.length - g.rest.length - 1);
  return !own.some((w) => SEPARATORS.test(w));
}

// simpleCommands reads the command's simple commands as the shell does
// (commandTexts), so a pattern or a message that only names a command is
// none. That holds for a line of commands that take text as data (quotes);
// one with any other command, or that does not read so, is split at every
// separator too, quoted ones included (commandParts): a quoted command may
// then count, a plain one never hides.
export function simpleCommands(command: string): SimpleCommand[] {
  const texts = commandTexts(command);
  if (texts === undefined) return commandsOf(commandParts(command));
  const out = commandsOf(texts.map((text) => ({ text, subst: false })));
  // `env -S "…"` runs its value, which commandsOf skips as an option's.
  const splits = texts.some((t) => /\benv\s[^]*-(\w*S|-split-string)/.test(t));
  return !splits && out.every(quotes)
    ? out
    : [...out, ...commandsOf(commandParts(command))];
}

// commandsOf are the parts' commands, with leading VAR=value words, shell
// keywords and wrappers with their options skipped: name is the command
// word's basename (git by path is git), args the words after it, quotes taken
// off. A part with no command word is left out.
function commandsOf(parts: Part[]): SimpleCommand[] {
  const out: SimpleCommand[] = [];
  for (const { text, subst } of parts) {
    const words = shellWords(text);
    let i = 0;
    for (;;) {
      const w = words[i];
      if (w === undefined) break;
      if (/^[A-Za-z_][A-Za-z0-9_]*=/.test(w) || SPEC_KEYWORDS.has(w)) {
        i++;
        continue;
      }
      const wrapper = w.split("/").pop() ?? "";
      const valued = SPEC_WRAPPERS.get(wrapper);
      if (valued === undefined) break;
      i++;
      while (i < words.length && words[i].startsWith("-")) {
        i += valued.has(words[i]) ? 2 : 1;
      }
      if (wrapper === "timeout") i++; // its duration
    }
    const name = words[i]?.split("/").pop();
    if (name === undefined) continue;
    out.push({ name, args: words.slice(i + 1), subst });
  }
  return out;
}

// gitSub skips git's own options in args (GIT_VALUED with their value) and
// returns the subcommand and the words after it; undefined when none is left.
export function gitSub(
  args: string[],
): { sub: string; rest: string[] } | undefined {
  let i = 0;
  while (i < args.length && args[i].startsWith("-")) {
    i += GIT_VALUED.has(args[i]) ? 2 : 1;
  }
  const sub = args[i];
  return sub === undefined ? undefined : { sub, rest: args.slice(i + 1) };
}

// ghGroup is gh's command group in args (pr, release), after its flags
// (`gh -R owner/name pr create`); undefined when there is none.
function ghGroup(args: string[]): string | undefined {
  let i = 0;
  while (i < args.length && args[i].startsWith("-")) {
    i += args[i] === "-R" || args[i] === "--repo" ? 2 : 1;
  }
  return args[i];
}

// specRefuses reports whether one of the command's simple commands runs git
// with a SPEC_GIT subcommand, after git's options, or gh with a SPEC_GH one.
export function specRefuses(command: string): boolean {
  for (const { name, args } of simpleCommands(command)) {
    if (name === "gh") {
      if (SPEC_GH.has(ghGroup(args) ?? "")) return true;
      continue;
    }
    if (name === "flowd" && args[0] === "land") return true;
    if (name !== "git") continue;
    if (SPEC_GIT.has(gitSub(args)?.sub ?? "")) return true;
  }
  return false;
}

// specGuardHook denies the Bash calls specRefuses.
export function specGuardHook(): HookCallback {
  return (input): Promise<HookJSONOutput> => {
    if (input.hook_event_name !== "PreToolUse" || input.tool_name !== "Bash") {
      return Promise.resolve({});
    }
    const command = str(obj(input.tool_input)?.command);
    if (command === undefined || !specRefuses(command)) {
      return Promise.resolve({});
    }
    return Promise.resolve(deny(SPEC_REFUSED));
  };
}

// specGuardMatcher is the spec guard's matcher; a failed hook blocks the call.
export function specGuardMatcher(): HookCallbackMatcher {
  return { matcher: "Bash", hooks: [specGuardHook()], onFailure: "block" };
}

// Irreversible guard: every session and its subagents, in every mode, has
// its Bash calls denied, without asking anyone, that cannot be taken back:
// `git reset --hard`, `git clean -f`, `git stash clear`, a `git stash pop` or
// `drop` with no stash entry named (a redirection or a comment names none, a
// command substitution counts as one), `git checkout .` and `git restore .` on
// the worktree. They wipe uncommitted work, and the stash stack is shared
// between all sessions in a clone: a bare pop or drop takes another
// session's entry. A hook, not a permissions.deny rule: Claude Code's prefix
// rules do not catch `git -C x reset --hard` or a wrapper. It stops a slip,
// it is not a boundary: the same commands pass as past the spec guard (a
// variable, `sh -c`, `eval`, an alias, a wrapper not in SPEC_WRAPPERS).

export const IRREVERSIBLE_REFUSED =
  "This git command cannot be undone (it wipes uncommitted work or stash entries other sessions may own): it is refused. Do it narrower (name the files, or the stash entry as stash@{n}), or ask the owner to run it in a terminal.";

// namesEntry reports whether the words after `git stash pop` or `drop` name
// a stash entry: a word that is no option, before a comment, with
// redirections (`2>&1`, `>/dev/null`, `> out.txt` with its target) skipped.
// A part cut at a command substitution (subst) counts as naming one.
function namesEntry(words: string[], subst: boolean): boolean {
  for (let i = 0; i < words.length; i++) {
    const w = words[i];
    if (w.startsWith("#")) return false;
    if (/^\d*[<>]/.test(w)) {
      if (/^\d*(<|>>?)$/.test(w)) i++;
      continue;
    }
    if (!w.startsWith("-")) return true;
  }
  return subst;
}

// gitIrreversible reports whether git's subcommand sub with the words rest
// after it is one irreversibleRefuses denies; subst as in SimpleCommand.
function gitIrreversible(sub: string, rest: string[], subst: boolean): boolean {
  switch (sub) {
    case "reset":
      return rest.includes("--hard");
    case "clean":
      return rest.some(
        (w) => w === "--force" || /^-[A-Za-z]*f[A-Za-z]*$/.test(w),
      );
    case "stash": {
      const [op, ...more] = rest;
      if (op === "clear") return true;
      if (op !== "pop" && op !== "drop") return false;
      return !namesEntry(more, subst);
    }
    case "checkout":
      return rest.includes(".");
    case "restore": {
      if (!rest.includes(".")) return false;
      const staged = rest.includes("--staged") || rest.includes("-S");
      const worktree = rest.includes("--worktree") || rest.includes("-W");
      return !staged || worktree;
    }
    default:
      return false;
  }
}

// irreversibleRefuses reports whether one of the command's simple commands
// runs git with a subcommand that cannot be undone (see above).
export function irreversibleRefuses(command: string): boolean {
  for (const { name, args, subst } of simpleCommands(command)) {
    if (name !== "git") continue;
    const g = gitSub(args);
    if (g !== undefined && gitIrreversible(g.sub, g.rest, subst)) return true;
  }
  return false;
}

// irreversibleHook denies the Bash calls irreversibleRefuses.
export function irreversibleHook(): HookCallback {
  return (input): Promise<HookJSONOutput> => {
    if (input.hook_event_name !== "PreToolUse" || input.tool_name !== "Bash") {
      return Promise.resolve({});
    }
    const command = str(obj(input.tool_input)?.command);
    if (command === undefined || !irreversibleRefuses(command)) {
      return Promise.resolve({});
    }
    return Promise.resolve(deny(IRREVERSIBLE_REFUSED));
  };
}

// irreversibleMatcher is the irreversible guard's matcher; a failed hook
// blocks the call.
export function irreversibleMatcher(): HookCallbackMatcher {
  return { matcher: "Bash", hooks: [irreversibleHook()], onFailure: "block" };
}

// The spec guard's two course rules (docs/course.md, "Course and merge
// guard"), both broken in production while they were role text only: an
// ExitPlanMode with no ended plan reviewer session call in the course's
// current cycle (a short
// "plan for the mock" the owner approved, which Flow then offered to build),
// and Claude Code's SendMessage, which continues a finished subagent: the
// mock-writer's write window opens only at an Agent launch
// (options.ts, mockWriterHook), so a continued mock-writer ran in plan, in the
// background, every edit refused, and no mock round counted. Not
// disallowedTools: a build forked from the spec session shares its tool list
// (the prompt cache). Flow's MCP send_message is another tool and stays: it
// asks the review session to check again.

export const PLAN_UNCHECKED =
  "Flow refused this ExitPlanMode: no plan check ran for this plan. A mock needs no ExitPlanMode: brief the mock-writer directly, then ask about it with AskUserQuestion, its preview address in your answer. A plan goes to the plan check first (create_session with role plan-reviewer, then wait_for_sessions), then ExitPlanMode.";
const PLAN_UNREACHABLE =
  "Flow could not check whether this plan had its plan check (the session host did not answer). Call ExitPlanMode again; if this repeats, tell the owner.";
export const SPEC_SEND_REFUSED =
  "A change to the mock is a new mock-writer run: brief it with the directory and the files to change.";

const MAX_UNRATED = 40; // refs named: as many as the host reads verdicts

// planUnrated is what the agent hears while objections of the plan check have
// no verdict yet, each named as a VERDICTS line names it.
export function planUnrated(refs: string[]): string {
  const more = refs.length - MAX_UNRATED;
  const named =
    refs.slice(0, MAX_UNRATED).join(", ") +
    (more > 0 ? ` and ${more} more` : "");
  return `Flow refused this ExitPlanMode: these plan check objections have no verdict yet: ${named}. Write in your own text \`VERDICTS: <n>\`, then per line \`<session id> <k> taken\`, \`<session id> <k> rejected → <why not>\` or \`<session id> <k> = <session id> <k>\` (the same point as another). Verdicts already given stand, only these are missing. Then ExitPlanMode again.`;
}

// planChecked asks the host whether a plan reviewer session call ended in
// the course's current cycle and which objections have no verdict yet (op
// plan_check); undefined on any failure. tool is the ExitPlanMode call: the
// host answers once it has that call and so the text before it. A checked
// answer without unrated is a failure: a host that does not know the field
// must not switch the guard off.
export async function planChecked(
  socket: string,
  tool: string | undefined,
  signal: AbortSignal,
): Promise<{ checked: boolean; unrated: string[] } | undefined> {
  const plan = tool === undefined ? undefined : { tool };
  const line = JSON.stringify({ id: "plan", op: "plan_check", plan }) + "\n";
  const p = obj((await askHost(socket, line, signal))?.plan);
  if (p?.checked === false) return { checked: false, unrated: [] };
  if (p?.checked !== true || !Array.isArray(p.unrated)) return undefined;
  const refs: unknown[] = p.unrated;
  const unrated = refs.filter((r) => typeof r === "string");
  return unrated.length === refs.length
    ? { checked: true, unrated }
    : undefined;
}

// releasedHere asks the host whether the deploy with that input is of a
// release this session made (op deploy_check); false on any failure and for
// an input that names no full target and version: nothing is allowed then.
export async function releasedHere(
  socket: string,
  input: unknown,
  signal: AbortSignal,
): Promise<boolean> {
  const i = obj(input);
  const deploy = {
    server: str(i?.server),
    project: str(i?.project),
    service: str(i?.service),
    version: str(i?.version),
  };
  if (Object.values(deploy).some((v) => v === undefined || v === "")) {
    return false;
  }
  const line =
    JSON.stringify({ id: "deploy", op: "deploy_check", deploy }) + "\n";
  if (byteLength(line) > MAX_LINE) return false;
  const d = obj((await askHost(socket, line, signal))?.deploy);
  return d?.released === true;
}

export function deny(reason: string): HookJSONOutput {
  return {
    hookSpecificOutput: {
      hookEventName: "PreToolUse",
      permissionDecision: "deny",
      permissionDecisionReason: reason,
    },
  };
}

// specPlanHook denies an ExitPlanMode the host reports no plan check for, or
// objections without a verdict. Fail closed like the merge guard: no socket,
// no answer or the deadline deny too. The host answers facts: a reviewer call
// that ended, refused, failed or not yet answered, counts as a check (the
// role text: one retry, then ask the owner; the course shows the check
// missing), one still in flight does not.
// A subagent's call is asked about without its id: the course never sees it
// begin, the host would wait for it in vain. Nor is it held for a verdict,
// which is the main thread's to give: canUseTool refuses it
// (PLAN_FROM_SUBAGENT).
export function specPlanHook(socket: string | undefined): HookCallback {
  return async (input, toolUseID, o): Promise<HookJSONOutput> => {
    if (input.hook_event_name !== "PreToolUse") return {};
    if (input.tool_name !== "ExitPlanMode") return {};
    const main = input.agent_id === undefined;
    const id = main ? (toolUseID ?? input.tool_use_id) : undefined;
    const plan =
      socket === undefined
        ? undefined
        : await planChecked(socket, id, o.signal);
    if (plan === undefined) return deny(PLAN_UNREACHABLE);
    if (!plan.checked) return deny(PLAN_UNCHECKED);
    return main && plan.unrated.length > 0
      ? deny(planUnrated(plan.unrated))
      : {};
  };
}

// specSendHook denies Claude Code's SendMessage, in every mode, the lead's
// and a subagent's.
export function specSendHook(): HookCallback {
  return (input): Promise<HookJSONOutput> =>
    Promise.resolve(
      input.hook_event_name === "PreToolUse" &&
        input.tool_name === "SendMessage"
        ? deny(SPEC_SEND_REFUSED)
        : {},
    );
}

// specMatchers are a spec session's PreToolUse guards: its shell, its
// ExitPlanMode (asking the host at socket) and SendMessage. A failed hook
// blocks the call.
export function specMatchers(
  socket: string | undefined,
): HookCallbackMatcher[] {
  return [
    specGuardMatcher(),
    {
      matcher: "ExitPlanMode",
      hooks: [specPlanHook(socket)],
      timeout: GUARD_HOOK_TIMEOUT_S,
      onFailure: "block",
    },
    { matcher: "SendMessage", hooks: [specSendHook()], onFailure: "block" },
  ];
}

export const BUILD_STAYS_AUTO =
  "Flow refused EnterPlanMode: this session builds an approved spec and stays in auto. Build the plan you were given.";

// fromSpecMatcher denies EnterPlanMode in a build from a spec, which runs in
// auto, never in plan (the owner's rule). Not disallowedTools: a build forked
// from its spec session shares that session's tool list (the prompt cache,
// see above). A failed hook blocks the call.
export function fromSpecMatcher(): HookCallbackMatcher {
  return {
    matcher: "EnterPlanMode",
    hooks: [
      (input): Promise<HookJSONOutput> =>
        Promise.resolve(
          input.hook_event_name === "PreToolUse" &&
            input.tool_name === "EnterPlanMode"
            ? deny(BUILD_STAYS_AUTO)
            : {},
        ),
    ],
    onFailure: "block",
  };
}

// guardMatcher blocks the call when the hook itself fails: fail closed.
export function guardMatcher(socket: string): HookCallbackMatcher {
  return {
    matcher: "Bash",
    hooks: [guardHook(socket)],
    timeout: GUARD_HOOK_TIMEOUT_S,
    onFailure: "block",
  };
}
