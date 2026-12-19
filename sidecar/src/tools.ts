// Claude Code tools as Flow sees them: the tool row's kind and summary
// fields, the permission card's kind, the result facts, and the todo list the
// sidecar keeps for both tool generations (docs/events.md, "Claude Agent SDK
// → Flow"). Input and output shapes follow the SDK's sdk-tools.d.ts.

import { isAbsolute, relative } from "node:path";

import type {
  PermissionKind,
  TodoItem,
  TodoStatus,
  ToolKind,
  ToolResult,
  ToolStarted,
} from "./contract/events.gen.js";
import { headBytes } from "./limits.js";
import { joinLines } from "./shell.js";
import { numOf, obj, str } from "./util.js";

const KINDS: Record<string, ToolKind> = {
  Read: "read",
  Edit: "edit",
  MultiEdit: "edit",
  NotebookEdit: "edit",
  Write: "write",
  Grep: "search",
  Glob: "search",
  Bash: "bash",
  WebFetch: "web",
  WebSearch: "web",
  web_search: "web",
  web_fetch: "web",
  TodoWrite: "todo",
  TaskCreate: "todo",
  TaskUpdate: "todo",
  TaskGet: "todo",
  TaskList: "todo",
  // The subagent tool is Agent; Claude Code before 2.1.63 named it Task
  // (subagents page).
  Agent: "subagent",
  Task: "subagent",
  AskUserQuestion: "question",
  ExitPlanMode: "plan",
};

export function toolKind(name: string): ToolKind {
  if (name.startsWith("mcp__")) return "mcp";
  return KINDS[name] ?? "other";
}

export function permissionKind(name: string): PermissionKind {
  switch (toolKind(name)) {
    case "bash":
      return "command";
    case "edit":
      return "edit";
    case "write":
      return "write";
    case "read":
    case "search":
      return "read";
    case "web":
      return "web";
    case "mcp":
      return "mcp";
    default:
      return "other";
  }
}

type Input = Record<string, unknown>;

// displayPath is a path relative to the agent's working directory when it lies
// inside it, else as given (a sibling worktree's path stays absolute).
export function displayPath(p: string, cwd: string): string {
  if (!isAbsolute(p) || cwd === "") return p;
  const rel = relative(cwd, p);
  if (rel === "" || rel.startsWith("..") || isAbsolute(rel)) return p;
  return rel;
}

// toolFields are the summary fields of a tool row taken from its input.
export function toolFields(
  name: string,
  input: Input,
  cwd: string,
): Pick<ToolStarted, "path" | "command" | "pattern" | "url" | "description"> {
  const out: Pick<
    ToolStarted,
    "path" | "command" | "pattern" | "url" | "description"
  > = {};
  const path =
    str(input.file_path) ?? str(input.notebook_path) ?? str(input.path);
  if (path !== undefined) out.path = displayPath(path, cwd);
  const kind = toolKind(name);
  if (kind === "bash") {
    const command = str(input.command);
    if (command !== undefined) out.command = command;
  }
  if (kind === "search") {
    const pattern = str(input.pattern);
    if (pattern !== undefined) out.pattern = pattern;
  }
  if (kind === "web") {
    const url = str(input.url);
    if (url !== undefined) out.url = url;
  }
  if (kind === "bash" || kind === "subagent") {
    const description = str(input.description);
    if (description !== undefined) out.description = description;
  }
  return out;
}

// AGENT_TYPE_MAX is the contract's bound for a subagent call's type (100 UTF-8 bytes): the field names a choice the
// agent made, not free text a reader needs whole.
const AGENT_TYPE_MAX = 100;

// subagentFields are the fields only a subagent call carries, read off the input as the call made it (before it is
// capped for the event): the type the call asked for. No background flag: the PreToolUse hook in options.ts sets the
// call's input to the foreground, so the run_in_background the model wrote says nothing about how the call ran. A
// subagent whose definition says background: true still runs in the background and is not reported here.
export function subagentFields(
  name: string,
  input: Input,
): Pick<ToolStarted, "agentType"> {
  const out: Pick<ToolStarted, "agentType"> = {};
  if (toolKind(name) !== "subagent") return out;
  const agentType = str(input.subagent_type);
  if (agentType !== undefined)
    out.agentType = headBytes(agentType, AGENT_TYPE_MAX);
  return out;
}

// Kinds whose structured result the sidecar reads into ToolResult facts; for
// every other tool (unknown, MCP) the structured result travels as rawResult.
const STRUCTURED: ReadonlySet<ToolKind> = new Set([
  "read",
  "edit",
  "write",
  "search",
  "bash",
  "web",
  "todo",
  "subagent",
  "question",
  "plan",
]);

export function hasStructuredResult(kind: ToolKind): boolean {
  return STRUCTURED.has(kind);
}

// patchCounts sums added and removed lines of a structuredPatch
// (FileEditOutput, FileWriteOutput).
function patchCounts(
  patch: unknown,
): { added: number; removed: number } | undefined {
  if (!Array.isArray(patch)) return undefined;
  let added = 0;
  let removed = 0;
  for (const hunk of patch) {
    const lines = obj(hunk)?.lines;
    if (!Array.isArray(lines)) continue;
    for (const l of lines) {
      if (typeof l !== "string") continue;
      if (l.startsWith("+")) added++;
      else if (l.startsWith("-")) removed++;
    }
  }
  return { added, removed };
}

// PR_CREATE is the command whose output names a pull request: gh prints
// the new pull request's URL, the one thing a tool row can show about it.
// The words must begin a segment, so a command line that merely mentions
// them (echo "gh pr create", gh pr view) does not count.
const PR_CREATE = "gh pr create";

// PR_EXISTS is gh's own message when the branch already has a pull request:
// the create opened none, and the URL it prints after the message is the
// existing one's. A masked exit (| tail, || true, ; git status) still leaves
// the row successful, so only the output tells that no pull request was
// opened. It is matched as gh words it, on one line: any text merely holding
// "already exists" would also catch git's fatal message about a branch of
// that name before the create, which leaves the create's own pull request in
// place.
const PR_EXISTS = /^a pull request for branch .* already exists/m;

// PR_URL is the pull request page gh prints. Owner and repo take GitHub's
// characters, and the number starts with a digit other than 0: gh never pads
// it, and a padded number would name a different pull request. It is anchored
// at the line's start: pullRequestRef trims the line and reads only a URL
// that stands alone on it.
const PR_URL =
  /^https:\/\/github\.com\/([A-Za-z0-9._-]+)\/([A-Za-z0-9._-]+)\/pull\/([1-9][0-9]*)/;

// PR_MAX_DIGITS bounds a pull request number: GitHub's are far shorter, and
// a longer run of digits names no pull request a reader could open.
const PR_MAX_DIGITS = 9;

// trimBlanks trims a space, a tab and a carriage return from both ends of a
// line. No \s: the Go rule reads the same three, so the two adapters must
// split the same edges.
function trimBlanks(s: string): string {
  return s.replace(/^[ \t\r]+/, "").replace(/[ \t\r]+$/, "");
}

// SHELL_SEPARATORS split a command line at least as often as the shell does:
// a single & (a command in the background) separates its commands too, and
// an empty segment between two is dropped.
const SHELL_SEPARATORS = /[&|;\n]/;

// pullRequestRef reads the pull request a shell command created: the command
// line and the tool's output text in, the repository ("owner/name") and the
// number out, undefined when the command did not run gh pr create or its
// output names no pull request. The last pull request URL that stands alone on
// its line is the one the command created: the line, trimmed of spaces, tabs
// and carriage return, begins with it and holds no whitespace after it. gh
// prints the created pull request's URL on a line of its own, while gh pr
// view, --json and prose print a URL inside a line. An earlier command of the
// same line (gh pr view 12 --json url && gh pr create --fill) may print
// another. An output matching gh's already-exists message names none. The Go
// rule (backend/internal/adapterkit/pullrequest.go) is the same.
export function pullRequestRef(
  command: string,
  output: string,
): { repo: string; number: number } | undefined {
  if (!runsPRCreate(command)) return undefined;
  if (PR_EXISTS.test(output)) return undefined;
  let ref: { repo: string; number: number; digits: number } | undefined;
  for (const line of output.split("\n")) {
    const t = trimBlanks(line);
    const m = PR_URL.exec(t);
    if (m === null || /[ \t\r]/.test(t.slice(m[0].length))) continue;
    ref = {
      repo: `${m[1]}/${m[2]}`,
      number: Number(m[3]),
      digits: m[3].length,
    };
  }
  if (ref === undefined || ref.digits > PR_MAX_DIGITS) return undefined;
  return { repo: ref.repo, number: ref.number };
}

// runsPRCreate reports whether some segment of the command line runs
// gh pr create: a shell runs the segments split at &&, ||, ;, | and the
// newlines one after another, so a multi-line command line holds one command
// per line.
function runsPRCreate(command: string): boolean {
  for (const seg of joinLines(command).split(SHELL_SEPARATORS)) {
    if (startsPRCreate(seg)) return true;
  }
  return false;
}

// COMMAND_KEYWORDS begin a command body or prefix one: the command itself
// follows them in the same segment.
const COMMAND_KEYWORDS = new Set([
  "if",
  "elif",
  "while",
  "until",
  "then",
  "do",
  "else",
  "!",
  "{",
  "time",
]);

// ASSIGNMENT is a shell variable assignment, NAME=value: NAME is an
// identifier (a letter or _ first, then letters, digits and _).
const ASSIGNMENT = /^[A-Za-z_][A-Za-z0-9_]*=/;

// FIRST_WORD is a segment's first word with the blanks after it: blanks
// inside closed quotes belong to the word.
const FIRST_WORD =
  /^((?:"(?:[^"\\]|\\[^])*"|'[^']*'|\\[^]|[^ \t\r"'\\])+)(?:[ \t\r]+|$)/;

// startsPRCreate reports whether the segment's command is gh pr create once
// what may stand in front of it is dropped: the opening parentheses of a
// subshell, environment assignments (GH_TOKEN=$T gh pr create: the shell
// hands the command its environment), and the keywords that begin a command
// body (if ok; then gh pr create). It is read off the words, not by parsing
// the shell. The blanks it trims and splits at are a space, a tab and a
// carriage return, as in the Go rule.
function startsPRCreate(seg: string): boolean {
  let s = seg.replace(/^[ \t\r(]+/, "");
  for (;;) {
    const m = FIRST_WORD.exec(s);
    if (m === null) break;
    if (!COMMAND_KEYWORDS.has(m[1]) && !ASSIGNMENT.test(m[1])) break;
    s = s.slice(m[0].length).replace(/^[ \t\r(]+/, "");
  }
  if (!s.startsWith(PR_CREATE)) return false;
  const rest = s.slice(PR_CREATE.length);
  // The words must be words: gh pr create2 or gh pr creators is another
  // command.
  return rest === "" || /^[ \t\r]/.test(rest);
}

// resultFacts reads the facts of a tool row from the tool's structured
// output (the user message's tool_use_result).
export function resultFacts(
  name: string,
  output: unknown,
): ToolResult | undefined {
  const o = obj(output);
  if (o === undefined) return undefined;
  const r: ToolResult = {};
  switch (toolKind(name)) {
    case "edit": {
      const c = patchCounts(o.structuredPatch);
      if (c !== undefined) Object.assign(r, c);
      break;
    }
    case "write": {
      if (o.type === "create") r.created = true;
      else if (o.type === "update") r.created = false;
      // A new file's structuredPatch may be empty: count its content instead.
      const c = patchCounts(o.structuredPatch);
      if (c !== undefined && c.added + c.removed > 0) Object.assign(r, c);
      else if (o.type === "create" && typeof o.content === "string") {
        r.added = o.content === "" ? 0 : o.content.split("\n").length;
        r.removed = 0;
      }
      break;
    }
    case "search": {
      const n =
        numOf(o.numMatches) ?? numOf(o.totalMatches) ?? numOf(o.numFiles);
      if (n !== undefined) r.matches = n;
      break;
    }
  }
  return Object.keys(r).length > 0 ? r : undefined;
}

// MAX_DIFF_CELLS bounds the line diff of an edit: beyond it the lines left
// after the common head and tail all count as changed.
const MAX_DIFF_CELLS = 1_000_000;

// splitLines splits text into its lines; a final newline ends the last line,
// it opens none.
function splitLines(s: string): string[] {
  if (s === "") return [];
  const lines = s.split("\n");
  if (lines[lines.length - 1] === "") lines.pop();
  return lines;
}

// lineDiff counts the lines a change from a to b adds and removes: the lines
// outside their longest common subsequence, as a patch counts them.
export function lineDiff(
  a: string,
  b: string,
): { added: number; removed: number } {
  const x = splitLines(a);
  const y = splitLines(b);
  let head = 0;
  while (head < x.length && head < y.length && x[head] === y[head]) head++;
  let tail = 0;
  while (
    tail < x.length - head &&
    tail < y.length - head &&
    x[x.length - 1 - tail] === y[y.length - 1 - tail]
  )
    tail++;
  const xs = x.slice(head, x.length - tail);
  const ys = y.slice(head, y.length - tail);
  let common = 0;
  if (
    xs.length > 0 &&
    ys.length > 0 &&
    xs.length * ys.length <= MAX_DIFF_CELLS
  ) {
    // One row of the LCS table at a time.
    let prev = new Array<number>(ys.length + 1).fill(0);
    for (const l of xs) {
      const row = new Array<number>(ys.length + 1).fill(0);
      for (let j = 0; j < ys.length; j++) {
        row[j + 1] = l === ys[j] ? prev[j] + 1 : Math.max(prev[j + 1], row[j]);
      }
      prev = row;
    }
    common = prev[ys.length];
  }
  return { added: ys.length - common, removed: xs.length - common };
}

// inputFacts reads the lines an edit or write changed from the call's input:
// Claude Code gives a subagent's calls no tool_use_result, so their rows and
// the unit figures have only the input to go by. A replace_all counts once
// (its number of places is not known); a write counts its content as added,
// whether or not it replaced a file.
export function inputFacts(
  name: string,
  input: unknown,
): ToolResult | undefined {
  const i = obj(input);
  if (i === undefined) return undefined;
  switch (name) {
    case "Edit": {
      if (typeof i.old_string !== "string" || typeof i.new_string !== "string")
        return undefined;
      return lineDiff(i.old_string, i.new_string);
    }
    case "MultiEdit": {
      if (!Array.isArray(i.edits)) return undefined;
      const r = { added: 0, removed: 0 };
      for (const e of i.edits) {
        const o = obj(e);
        if (
          typeof o?.old_string !== "string" ||
          typeof o.new_string !== "string"
        )
          return undefined;
        const c = lineDiff(o.old_string, o.new_string);
        r.added += c.added;
        r.removed += c.removed;
      }
      return r;
    }
    case "Write":
      if (typeof i.content !== "string") return undefined;
      return { added: splitLines(i.content).length, removed: 0 };
  }
  return undefined;
}

// Todo keeps the session's todo list: TodoWrite replaces it, the Task tools
// change it item by item (todo-tracking page; TaskCreate's id arrives in its
// result, TaskCreateOutput.task.id). The list lives in this process only:
// after a resume it is not known (Flow is translation only, it reads no
// Claude Code task files), so Task tool changes are tracked but not emitted
// until a whole list arrives (TaskList's result, or TodoWrite). Emitting the
// partial list would replace the owner's list with its few known items.
export class TodoList {
  private items: TodoItem[] = [];
  private creating = new Map<string, TodoItem>();
  private complete: boolean;

  // complete: the list is known from its start (a fresh session).
  constructor(complete = true) {
    this.complete = complete;
  }

  snapshot(): TodoItem[] {
    return this.items.map((i) => ({ ...i }));
  }

  // fromTodoWrite replaces the list with TodoWrite's input; false when the
  // input is not a todo list.
  fromTodoWrite(input: Input): boolean {
    if (!Array.isArray(input.todos)) return false;
    const items: TodoItem[] = [];
    for (const t of input.todos) {
      const o = obj(t);
      const text = str(o?.content);
      const status = todoStatus(o?.status);
      if (o === undefined || text === undefined || status === undefined)
        continue;
      const item: TodoItem = { text, status };
      const active = str(o.activeForm);
      if (active !== undefined) item.activeText = active;
      items.push(item);
    }
    this.items = items;
    this.complete = true;
    return true;
  }

  // started notes a Task tool call; the list changes when its result arrives.
  started(toolId: string, name: string, input: Input): void {
    if (name !== "TaskCreate") return;
    const text = str(input.subject);
    if (text === undefined) return;
    const item: TodoItem = { text, status: "pending" };
    const active = str(input.activeForm);
    if (active !== undefined) item.activeText = active;
    this.creating.set(toolId, item);
  }

  // forget drops a TaskCreate whose result never comes (its call was closed
  // without one).
  forget(toolId: string): void {
    this.creating.delete(toolId);
  }

  // finished applies a successful Task tool call; true when the list changed.
  finished(
    toolId: string,
    name: string,
    input: Input,
    output: unknown,
    ok: boolean,
  ): boolean {
    const pending = this.creating.get(toolId);
    this.creating.delete(toolId);
    if (!ok) return false;
    const o = obj(output);
    switch (name) {
      case "TaskCreate": {
        const task = obj(o?.task);
        const id = str(task?.id);
        if (pending === undefined || id === undefined) return false;
        this.items.push({ id, ...pending });
        return this.complete;
      }
      case "TaskUpdate": {
        const id = str(input.taskId);
        if (id === undefined || o?.success === false) return false;
        const i = this.items.findIndex((t) => t.id === id);
        // An id this process never saw: nothing to change, nothing made up.
        if (i < 0) return false;
        if (input.status === "deleted") {
          this.items.splice(i, 1);
          return this.complete;
        }
        const item = this.items[i];
        const status = todoStatus(input.status);
        if (status !== undefined) item.status = status;
        const subject = str(input.subject);
        if (subject !== undefined) item.text = subject;
        const active = str(input.activeForm);
        if (active !== undefined) item.activeText = active;
        return this.complete;
      }
      case "TaskList": {
        // TaskListOutput carries the whole list: it rebuilds one that this
        // process did not see grow (a resumed session).
        if (!Array.isArray(o?.tasks)) return false;
        const known = new Map(this.items.map((t) => [t.id, t]));
        const items: TodoItem[] = [];
        for (const t of o.tasks) {
          const to = obj(t);
          const id = str(to?.id);
          const text = str(to?.subject);
          const status = todoStatus(to?.status);
          if (id === undefined || text === undefined || status === undefined)
            continue;
          const item: TodoItem = { id, text, status };
          const active = known.get(id)?.activeText;
          if (active !== undefined) item.activeText = active;
          items.push(item);
        }
        this.items = items;
        this.complete = true;
        return true;
      }
    }
    return false;
  }
}

function todoStatus(v: unknown): TodoStatus | undefined {
  return v === "pending" || v === "in_progress" || v === "completed"
    ? v
    : undefined;
}
