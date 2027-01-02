// The session specification the host starts the sidecar with, and the SDK
// options it becomes (docs/processes.md, Claude SDK settings).

import { lstatSync, realpathSync } from "node:fs";
import {
  basename,
  dirname,
  isAbsolute,
  join,
  relative,
  resolve,
  sep,
} from "node:path";

import type {
  AgentDefinition,
  CanUseTool,
  HookCallback,
  HookCallbackMatcher,
  HookEvent,
  McpHttpServerConfig,
  McpStdioServerConfig,
  Options,
  PermissionResult,
  PreToolUseHookInput,
  Settings,
  StopHookInput,
} from "@anthropic-ai/claude-agent-sdk";

import {
  CLAUDE_AUTH_VALUES,
  EFFORT_VALUES,
  PERMISSION_MODE_VALUES,
  type ClaudeAuth,
  type Effort,
  type ModelUsage,
  type PermissionMode,
} from "./contract/events.gen.js";
import type { Admission } from "./admit.js";
import type { BashCwds } from "./cwds.js";
import {
  deny,
  fromSpecMatcher,
  GUARD_HOOK_TIMEOUT_S,
  guardMatcher,
  irreversibleMatcher,
  releasedHere,
  specMatchers,
} from "./guard.js";
import { toSDKMode } from "./modes.js";
import { toolKind } from "./tools.js";
import { isObject, obj } from "./util.js";

// START_KIND is the sidecar's own first command, written by the host before
// any contract command: {"v":1,"id":…,"kind":"sidecar.start","data":StartSpec}.
// It is not a contract kind; only the host and the sidecar speak it.
export const START_KIND = "sidecar.start";

export interface StartSpec {
  // sessionId is Flow's session UUID, also the Claude session id.
  sessionId: string;
  // resume: the session ran before (any earlier host start); the SDK then
  // resumes it instead of creating it.
  resume: boolean;
  // cwd is the agent's working directory: the session's one worktree, or the
  // session directory above several.
  cwd: string;
  mode: PermissionMode;
  modeCap?: PermissionMode;
  model?: string;
  // effort: default (or absent) passes none, so Claude Code uses its own.
  effort?: Effort;
  // claudeAuth only goes into session.started; flowd sets the credential.
  claudeAuth?: ClaudeAuth;
  // claudeExecutable is the image's Claude Code CLI.
  claudeExecutable: string;
  // settingsPath is the shared Flow settings layer,
  // /etc/flow/claude-settings.json.
  settingsPath: string;
  // settings is this session's Flow settings layer (the shared one plus the
  // attribution-off object unless the session keeps the attribution), passed
  // in place of settingsPath.
  settings?: Settings;
  // mcpServers: the flow server (flowd mcp, stdio), as the host configures
  // it, and the project's active central servers (http, url and headers).
  mcpServers?: Record<string, McpStdioServerConfig | McpHttpServerConfig>;
  // additionalDirectories: worktrees outside cwd (a repository added later).
  additionalDirectories?: string[];
  // appendSystemPrompt: the host's note on which directory holds which
  // repository, appended to Claude Code's own system prompt. Flow's note on
  // the environment only.
  appendSystemPrompt?: string;
  // ownerPrompt: the owner's preferences as text (language, standing
  // instructions), appended after appendSystemPrompt.
  ownerPrompt?: string;
  // rolePrompt: the session role's text, appended after ownerPrompt.
  rolePrompt?: string;
  // agents: the subagents the role works with, by subagent_type.
  agents?: Record<string, StartAgent>;
  // subagentPolicy: the model and effort of every subagent call the role
  // did not define (see subagentHook).
  subagentPolicy?: SubagentPolicy;
  // version names the Flow release in CLAUDE_AGENT_SDK_CLIENT_APP.
  version?: string;
  // priorCostUsd: on a resume, the cost of the session's earlier turns (the
  // SDK's total continues from it). Absent: the first turn reports no cost.
  priorCostUsd?: number;
  // priorModelUsage: on a resume, the last turn.ended.modelTotals of those
  // turns (the SDK's modelUsage continues from it). Absent: not known, the
  // first turn lists no models.
  priorModelUsage?: ModelUsage[];
  // attachmentsDir: absolute directory of the session's attachment files,
  // one per attachment, named by its id, no extension.
  attachmentsDir?: string;
  // admitSocket: flowd's socket the Bash hook asks before a shell command
  // runs (admit.ts). Absent: no hook.
  admitSocket?: string;
  // guardSocket: the session host's socket the merge guard asks before a
  // command that may merge, and a spec session's ExitPlanMode hook whether
  // the plan was checked (guard.ts). Absent: no merge guard, a spec
  // session's ExitPlanMode is denied.
  guardSocket?: string;
  // deploySocket: the same socket, asked before a deploy whether this session
  // made the release it names (leadOnlyHook). Absent: Claude Code decides.
  deploySocket?: string;
  // specSession: a spec session, which never commits; its shell commands
  // that would, an unchecked ExitPlanMode and SendMessage are denied
  // (guard.ts, specMatchers).
  specSession?: boolean;
  // chat: a chat (claude.StartSpec.Chat), which answers across all projects
  // and changes nothing outside its own directory. The tools that could are
  // taken from it (buildOptions), and canUseTool (session.ts) decides every
  // call it may make.
  chat?: boolean;
  // fromSpec: a build from an approved spec, which runs in auto, never in
  // plan: its EnterPlanMode is denied (guard.ts, fromSpecMatcher) and a plan
  // the SDK reports is put back to auto (session.ts).
  fromSpec?: boolean;
  // forkOf: a build forked from this spec session, on its first start only
  // (resume false). The query forks the spec session's conversation under
  // sessionId (buildOptions), and priorCostUsd/priorModelUsage are the spec
  // session's: the SDK's totals continue from the forked transcript's.
  forkOf?: string;
}

// START_FIELDS names every StartSpec field (tsc refuses a missing or an extra
// one); parseStartSpec refuses any other name.
const START_FIELDS: Record<keyof StartSpec, true> = {
  sessionId: true,
  resume: true,
  cwd: true,
  mode: true,
  modeCap: true,
  model: true,
  effort: true,
  claudeAuth: true,
  claudeExecutable: true,
  settingsPath: true,
  settings: true,
  mcpServers: true,
  additionalDirectories: true,
  appendSystemPrompt: true,
  ownerPrompt: true,
  rolePrompt: true,
  agents: true,
  subagentPolicy: true,
  version: true,
  priorCostUsd: true,
  priorModelUsage: true,
  attachmentsDir: true,
  admitSocket: true,
  guardSocket: true,
  deploySocket: true,
  specSession: true,
  chat: true,
  fromSpec: true,
  forkOf: true,
};

// StartAgent is one subagent definition; effort is never default (the SDK
// takes low|medium|high|xhigh|max). An empty tools list is a subagent with no
// tools. permissionMode: the mode its own tool calls run in (absent: the
// session's); only acceptEdits, a spec session's mock-writer's. Claude Code
// ignores it under a session in plan: mockWriterHook does the work there.
export interface StartAgent {
  description: string;
  prompt: string;
  model: string;
  effort?: Effort;
  tools?: string[];
  disallowedTools?: string[];
  permissionMode?: "acceptEdits";
}

// AGENT_FIELDS names every StartAgent field, as START_FIELDS does.
const AGENT_FIELDS: Record<keyof StartAgent, true> = {
  description: true,
  prompt: true,
  model: true,
  effort: true,
  tools: true,
  disallowedTools: true,
  permissionMode: true,
};

// SubagentPolicy: inherit lists the subagent types that run on the session's
// model; every other type Flow did not define runs on model. Both at effort,
// when it is absent at the session's on the session's model, else at Claude
// Code's own. With the session itself on model the two come to the same.
export interface SubagentPolicy {
  inherit: string[];
  model: string;
  effort?: Effort;
}

// POLICY_FIELDS names every SubagentPolicy field, as START_FIELDS does.
const POLICY_FIELDS: Record<keyof SubagentPolicy, true> = {
  inherit: true,
  model: true,
  effort: true,
};

// unknownField is the first key of v that fields does not name.
function unknownField(v: object, fields: object): string | undefined {
  return Object.keys(v).find((k) => !Object.hasOwn(fields, k));
}

function isStringArray(v: unknown): v is string[] {
  return Array.isArray(v) && v.every((x) => typeof x === "string");
}

// isAgentEffort: absent, or an effort the SDK takes (default is none).
function isAgentEffort(v: unknown): boolean {
  return (
    v === undefined || (v !== "default" && EFFORT_VALUES.includes(v as Effort))
  );
}

function isStartAgent(v: unknown): boolean {
  if (!isObject(v)) return false;
  return (
    unknownField(v, AGENT_FIELDS) === undefined &&
    typeof v.description === "string" &&
    typeof v.prompt === "string" &&
    typeof v.model === "string" &&
    isAgentEffort(v.effort) &&
    (v.tools === undefined || isStringArray(v.tools)) &&
    (v.disallowedTools === undefined || isStringArray(v.disallowedTools)) &&
    (v.permissionMode === undefined || v.permissionMode === "acceptEdits")
  );
}

function isSubagentPolicy(v: unknown): boolean {
  return (
    isObject(v) &&
    unknownField(v, POLICY_FIELDS) === undefined &&
    isStringArray(v.inherit) &&
    typeof v.model === "string" &&
    isAgentEffort(v.effort)
  );
}

// isModelUsage: the contract's ModelUsage; the host leaves a zero cache count
// and an unreported cost out.
function isModelUsage(v: unknown): boolean {
  return (
    isObject(v) &&
    typeof v.model === "string" &&
    typeof v.inputTokens === "number" &&
    typeof v.outputTokens === "number" &&
    [v.cacheReadTokens, v.cacheWriteTokens, v.costUsd].every(
      (n) => n === undefined || typeof n === "number",
    )
  );
}

function isStringRecord(v: unknown): v is Record<string, string> {
  return isObject(v) && Object.values(v).every((x) => typeof x === "string");
}

// sandboxOff: the settings layer has sandbox.enabled === false.
function sandboxOff(settings: object): boolean {
  const sandbox = (settings as { sandbox?: unknown }).sandbox;
  return (
    sandbox !== null &&
    typeof sandbox === "object" &&
    (sandbox as { enabled?: unknown }).enabled === false
  );
}

// parseStartSpec checks a start command's data; the error names the field.
export function parseStartSpec(v: unknown): StartSpec | string {
  if (v === null || typeof v !== "object" || Array.isArray(v)) return "data";
  const s = v as Record<string, unknown>;
  for (const f of ["sessionId", "cwd", "claudeExecutable", "settingsPath"]) {
    if (typeof s[f] !== "string" || s[f] === "") return f;
  }
  if (typeof s.resume !== "boolean") return "resume";
  if (!PERMISSION_MODE_VALUES.includes(s.mode as PermissionMode)) return "mode";
  if (
    s.modeCap !== undefined &&
    !PERMISSION_MODE_VALUES.includes(s.modeCap as PermissionMode)
  ) {
    return "modeCap";
  }
  if (s.model !== undefined && typeof s.model !== "string") return "model";
  if (s.effort !== undefined && !EFFORT_VALUES.includes(s.effort as Effort)) {
    return "effort";
  }
  if (
    s.claudeAuth !== undefined &&
    !CLAUDE_AUTH_VALUES.includes(s.claudeAuth as ClaudeAuth)
  ) {
    return "claudeAuth";
  }
  // An inline layer replaces the shared file, so it must turn Claude Code's
  // own sandbox off as that file does (claude.BaseSettings): the Flow sandbox
  // is the boundary. A layer without it is refused, never started.
  if (
    s.settings !== undefined &&
    (s.settings === null ||
      typeof s.settings !== "object" ||
      Array.isArray(s.settings) ||
      !sandboxOff(s.settings))
  ) {
    return "settings";
  }
  if (s.mcpServers !== undefined) {
    if (s.mcpServers === null || typeof s.mcpServers !== "object")
      return "mcpServers";
    for (const c of Object.values(s.mcpServers)) {
      if (c === null || typeof c !== "object" || Array.isArray(c))
        return "mcpServers";
      const m = c as Record<string, unknown>;
      if (m.type === "http") {
        if (typeof m.url !== "string" || m.url === "") return "mcpServers";
        if (m.headers !== undefined && !isStringRecord(m.headers))
          return "mcpServers";
        if (m.command !== undefined) return "mcpServers";
        continue;
      }
      if (m.type !== undefined && m.type !== "stdio") return "mcpServers";
      if (typeof m.command !== "string") return "mcpServers";
      if (
        m.args !== undefined &&
        !(Array.isArray(m.args) && m.args.every((a) => typeof a === "string"))
      ) {
        return "mcpServers";
      }
      if (m.env !== undefined && !isStringRecord(m.env)) return "mcpServers";
    }
  }
  if (
    s.additionalDirectories !== undefined &&
    !(
      Array.isArray(s.additionalDirectories) &&
      s.additionalDirectories.every((d) => typeof d === "string")
    )
  ) {
    return "additionalDirectories";
  }
  if (
    s.appendSystemPrompt !== undefined &&
    typeof s.appendSystemPrompt !== "string"
  ) {
    return "appendSystemPrompt";
  }
  if (s.ownerPrompt !== undefined && typeof s.ownerPrompt !== "string") {
    return "ownerPrompt";
  }
  if (s.rolePrompt !== undefined && typeof s.rolePrompt !== "string") {
    return "rolePrompt";
  }
  if (
    s.agents !== undefined &&
    !(isObject(s.agents) && Object.values(s.agents).every(isStartAgent))
  ) {
    return "agents";
  }
  if (s.subagentPolicy !== undefined && !isSubagentPolicy(s.subagentPolicy)) {
    return "subagentPolicy";
  }
  if (s.version !== undefined && typeof s.version !== "string")
    return "version";
  if (s.priorCostUsd !== undefined && typeof s.priorCostUsd !== "number")
    return "priorCostUsd";
  if (
    s.priorModelUsage !== undefined &&
    !(Array.isArray(s.priorModelUsage) && s.priorModelUsage.every(isModelUsage))
  ) {
    return "priorModelUsage";
  }
  if (s.admitSocket !== undefined && typeof s.admitSocket !== "string")
    return "admitSocket";
  if (s.guardSocket !== undefined && typeof s.guardSocket !== "string")
    return "guardSocket";
  if (s.deploySocket !== undefined && typeof s.deploySocket !== "string")
    return "deploySocket";
  if (s.specSession !== undefined && typeof s.specSession !== "boolean")
    return "specSession";
  if (s.chat !== undefined && typeof s.chat !== "boolean") return "chat";
  if (s.fromSpec !== undefined && typeof s.fromSpec !== "boolean")
    return "fromSpec";
  if (
    s.forkOf !== undefined &&
    (typeof s.forkOf !== "string" || s.forkOf === "" || s.resume === true)
  ) {
    return "forkOf";
  }
  // Last, so a known field's own error wins: a mistyped guardSocket must not start a session without its guard.
  const unknown = unknownField(s, START_FIELDS);
  if (unknown !== undefined) return unknown;
  return s as unknown as StartSpec;
}

export interface QueryState {
  resume: boolean;
  mode: PermissionMode;
  model?: string;
  effort?: Effort;
  canUseTool: CanUseTool;
  // lostAgents: the defined subagents the start check found missing, read at
  // every subagent call (see subagentHook).
  lostAgents: () => ReadonlySet<string>;
  // sessionCrons gets the Stop hook's session_crons at the end of every
  // turn: everything scheduled in the session (see stopHook).
  sessionCrons: (crons: unknown[]) => Promise<void>;
  // env is the sidecar's own environment, credentials included (flowd set
  // exactly one); it is passed on and never logged.
  env: Record<string, string | undefined>;
  stderr: (data: string) => void;
  // admission: the query's load admission hooks (Bash), with an admitSocket.
  admission?: Admission;
  // cwds notes where each Bash call runs (cwds.ts).
  cwds?: BashCwds;
  // mockWriter: a spec session's mock-writer runs (mockWriterHook).
  mockWriter?: MockWriterWindow;
}

// systemAppend is what goes after Claude Code's own system prompt: Flow's
// note on the environment, then the owner's preferences, then the session
// role's text, each only when it has content, a blank line between. Empty
// when none has any: the prompt is then Claude Code's own, as before any
// existed.
export function systemAppend(spec: StartSpec): string {
  return [spec.appendSystemPrompt, spec.ownerPrompt, spec.rolePrompt]
    .filter((s): s is string => s !== undefined && s !== "")
    .join("\n\n");
}

// FORK_REFUSED is the reason the model reads when subagentHook refuses a fork.
const FORK_REFUSED =
  "A fork runs on this session's model and effort, which this session's role does not allow. Use a named subagent instead.";

// subagentHook rewrites every subagent call's input. First, it sets the call
// to the foreground of its turn. In this SDK version a subagent call without
// run_in_background runs in the background: the turn's result then arrives
// before the subagent is done, and the subagent's work, its cost and the
// final answer come in a turn Claude Code starts on its own. That turn
// exists in Flow, but the launching turn would read done while the subagent
// works, and the subagent's start and end would fall into different turns,
// which metering does not join. canUseTool is
// never asked for the Agent tool and background: false on an agent definition
// has no effect, so a PreToolUse hook is the place. The matcher is a regex
// that also matches other tools (TaskCreate, TaskStop), so the decision goes
// by the tool's kind; those get no changed input. Not covered: a shell
// command in the background, other background tasks, a SendMessage that
// continues a subagent, a subagent whose definition says background: true (it
// runs in the background whatever the call's input says; Claude Code reports
// it in task_started.is_backgrounded).
//
// In permission modes auto and plan a rewritten call is also allowed: Claude
// Code's classifier reviews the call before the hook runs; a hook that then
// changes the input leaves the review not covering what would run, and the
// call is refused once ("a hook changed this call's input") and repeated by
// the model (measured on Claude Code 2.1.332). The classifier reviews calls
// in plan mode too (measured on prod 2026-12-06, SDK 0.3.337: every Agent
// call in a plan-mode session was refused once with "Classifier unavailable
// ... a hook changed this call's input", then repeated by the model); in
// plan mode without the classifier the allow changes nothing, since a
// subagent launch is not asked for there. The allow answers for the launch
// only: the subagent's tool calls go through the permission mode on their
// own, the definition's permissionMode where it sets one.
// Given up: the classifier's review of a subagent launch's prompt.
// It holds for every type: a repository or user .claude/agents file may take
// a built-in's name (Explore, Plan) with its own tools and permissionMode;
// in plan mode such a launch now starts without the classifier's review.
// Allowing only Flow's own types brought the refusal back for every session
// without a role (they define no types). Every other mode gets the input
// alone, so ask rules and the mode's own checks stay.
//
// Second, with a subagentPolicy, it sets the model and effort Flow chose: the
// session role's composition is fixed, not the main model's to pick. The
// Agent tool's own model and effort fields take precedence over a
// definition's (measured on Claude Code 2.1.332), so a defined type loses
// them and runs on its definition. A type Flow did not define takes the
// policy's effort, or none (see SubagentPolicy); one in the policy's inherit
// loses the model field (the session's applies), every other, a call without
// subagent_type included, gets the policy's model. A fork is refused.
//
// lost names the defined subagents the start check found missing. Claude
// Code has built-ins of some of the same names (Explore): with Flow's
// definition gone, a call of that name runs the built-in, which must not run
// on its own model, so it is treated as a type Flow did not define.
export function subagentHook(
  spec: StartSpec,
  lost: () => ReadonlySet<string>,
): HookCallback {
  return async (input) => {
    if (input.hook_event_name !== "PreToolUse") return {};
    const pre: PreToolUseHookInput = input;
    if (toolKind(pre.tool_name) !== "subagent") return {};
    const ti = pre.tool_input;
    if (ti === null || typeof ti !== "object" || Array.isArray(ti)) return {};
    const updated: Record<string, unknown> = {
      ...(ti as Record<string, unknown>),
      run_in_background: false,
    };
    const policy = spec.subagentPolicy;
    if (policy !== undefined) {
      const type = updated.subagent_type;
      // The Agent tool ignores model and effort for a fork (sdk-tools.d.ts):
      // it always runs on the session's, so the policy cannot steer it.
      if (type === "fork") {
        return deny(FORK_REFUSED);
      }
      if (
        typeof type === "string" &&
        spec.agents !== undefined &&
        Object.hasOwn(spec.agents, type) &&
        !lost().has(type)
      ) {
        delete updated.model;
        delete updated.effort;
      } else if (typeof type === "string" && policy.inherit.includes(type)) {
        delete updated.model;
        if (policy.effort !== undefined) updated.effort = policy.effort;
        else delete updated.effort;
      } else {
        updated.model = policy.model;
        if (policy.effort !== undefined) updated.effort = policy.effort;
        else delete updated.effort;
      }
    }
    const reviewed =
      pre.permission_mode === "auto" || pre.permission_mode === "plan";
    return {
      hookSpecificOutput: {
        hookEventName: "PreToolUse",
        ...(reviewed && {
          permissionDecision: "allow" as const,
        }),
        updatedInput: updated,
      },
    };
  };
}

// onFailure block: with the default (continue) a failed hook lets the call
// go ahead with the model's own input, which runs in the background whenever
// the field was left out.
function subagentMatcher(
  spec: StartSpec,
  lost: () => ReadonlySet<string>,
): HookCallbackMatcher {
  return {
    matcher: "Agent|Task",
    hooks: [subagentHook(spec, lost)],
    onFailure: "block",
  };
}

// DEPLOY starts a deploy.
const DEPLOY = "mcp__flow__deploy";
// DEPLOY_STATUS reads deploys: the targets, or one run. It starts nothing.
export const DEPLOY_STATUS = "mcp__flow__deploy_status";
export const END_SESSION = "mcp__flow__end_session";

// LEAD_ONLY is the flow tools a subagent of any type, Claude Code's own too,
// never calls, each with the reason it reads when refused.
export const LEAD_ONLY: ReadonlyMap<string, string> = new Map([
  [DEPLOY, "Only the lead deploys."],
  [DEPLOY_STATUS, "Only the lead reads deploys."],
  [END_SESSION, "Only the lead ends sessions."],
]);

// leadOnlyHook refuses a subagent the LEAD_ONLY tools and allows the main
// thread's deploy_status in every mode. A hook, since canUseTool is not asked
// for what the auto mode's classifier decides: a deploy it let through would
// run for a subagent Flow gave no disallowedTools (Claude Code's own), and it
// refused the read-only list of targets as "destructive" when that was a
// deploy call without arguments.
//
// In auto it allows the main thread's deploy of a version this session
// released (the host says so, asked at socket): the release passed the owner's
// word already, and an unattended run has nobody to clear a refusal. The
// allow overrides the classifier (measured on Claude Code 2.1.354 with a rule
// that denies every deploy: 5 of 5 ran with the hook, 0 of 5 without). Any
// other deploy, and end_session, is left undecided: the classifier, the rules
// and the owner judge them.
export function leadOnlyHook(socket?: string): HookCallback {
  return async (input, _id, o) => {
    if (input.hook_event_name !== "PreToolUse") return {};
    const reason = LEAD_ONLY.get(input.tool_name);
    if (reason === undefined) return {};
    if (input.agent_id !== undefined) return deny(reason);
    if (input.tool_name === DEPLOY) {
      if (
        socket === undefined ||
        input.permission_mode !== "auto" ||
        !(await releasedHere(socket, input.tool_input, o.signal))
      ) {
        return {};
      }
    } else if (input.tool_name !== DEPLOY_STATUS) return {};
    return {
      hookSpecificOutput: {
        hookEventName: "PreToolUse",
        permissionDecision: "allow",
      },
    };
  };
}

// onFailure block: a failed hook must not let a subagent's call through.
function leadOnlyMatcher(socket?: string): HookCallbackMatcher {
  return {
    matcher: [...LEAD_ONLY.keys()].join("|"),
    hooks: [leadOnlyHook(socket)],
    timeout: GUARD_HOOK_TIMEOUT_S,
    onFailure: "block",
  };
}

// MOCK_WRITER is a spec session's mock subagent (claude.MockWriter).
export const MOCK_WRITER = "mock-writer";

// MockWriterWindow: start opens a mock-writer run's window (the session
// leaves plan for acceptEdits) and resolves once the mode is set; end closes
// it with the call's result and resolves once plan is back. open: a window is
// open now. The session decides whether a window opens. wrote notes a
// mock file written; unseen: one was since the owner's last message
// or answer.
export interface MockWriterWindow {
  start: (toolUseId: string) => Promise<void>;
  end: (toolUseId: string) => Promise<void>;
  open: () => boolean;
  wrote: () => void;
  unseen: () => boolean;
}

// MOCK_WINDOW_ASKS: the calls acceptEdits would run unasked (edits, a
// filesystem command); in a window only the mock-writer's do.
const MOCK_WINDOW_ASKS = "Write|Edit|MultiEdit|NotebookEdit|Bash";

// mockWindowScopeHook keeps a window the mock-writer's: the whole session is
// in acceptEdits meanwhile, so a call of the lead or of another subagent run
// beside it (same message) is asked of the owner, as plan would.
export function mockWindowScopeHook(w: MockWriterWindow): HookCallback {
  return (input) => {
    if (input.hook_event_name !== "PreToolUse" || !w.open()) {
      return Promise.resolve({});
    }
    const pre: PreToolUseHookInput = input;
    if (pre.agent_id !== undefined && pre.agent_type === MOCK_WRITER) {
      return Promise.resolve({});
    }
    return Promise.resolve({
      hookSpecificOutput: {
        hookEventName: "PreToolUse" as const,
        permissionDecision: "ask" as const,
      },
    });
  };
}

// mockWriterHook opens a window at a mock-writer launch and closes it with
// any subagent call's result (the session ignores a call it opened none for).
// Claude Code runs a subagent under a parent in plan in plan, its
// definition's permissionMode ignored (measured on Claude Code 2.1.341: the
// mock-writer got the plan-mode reminder and wrote a plan instead of the
// mock), so the session itself leaves plan while the mock-writer runs. The
// PreToolUse hooks all finish before the launch: the subagent starts in the
// mode set here.
export function mockWriterHook(w: MockWriterWindow): HookCallback {
  return async (input) => {
    if (
      toolKind((input as { tool_name?: string }).tool_name ?? "") !== "subagent"
    ) {
      return {};
    }
    if (input.hook_event_name === "PreToolUse") {
      const ti = input.tool_input;
      if (
        ti !== null &&
        typeof ti === "object" &&
        (ti as Record<string, unknown>).subagent_type === MOCK_WRITER
      ) {
        await w.start(input.tool_use_id);
      }
    } else if (
      input.hook_event_name === "PostToolUse" ||
      input.hook_event_name === "PostToolUseFailure"
    ) {
      // Awaited: a call queued behind the launch runs in plan again.
      await w.end(input.tool_use_id);
    }
    return {};
  };
}

export const MOCK_RUNNING =
  "Flow refused this: the mock is still being written, the owner cannot open it yet. Ask again once the mock-writer has ended.";
export const MOCK_UNSEEN =
  "Flow refused this ExitPlanMode: the owner has not answered the mock yet. Put the mock's preview address in your answer and ask with AskUserQuestion whether it fits or what to change; the plan follows the answer. If the owner declined that question, do not ask again: end your turn and wait for their message.";

// MOCK_DIALOGS: the calls that ask the owner for a verdict.
const MOCK_DIALOGS = "AskUserQuestion|ExitPlanMode";
const MOCK_WRITES = "Write|Edit|MultiEdit";

// mockDialogHook denies a question while a mock-writer runs: the header's
// Preview has the mock only once the run ended, and a question before that
// asks about something the owner cannot open. A plan waits longer, for the
// owner's answer to the mock. Not disallowedTools: a forked build shares the
// tool list (the prompt cache).
export function mockDialogHook(w: MockWriterWindow): HookCallback {
  return (input) => {
    if (
      input.hook_event_name !== "PreToolUse" ||
      !MOCK_DIALOGS.split("|").includes(input.tool_name)
    ) {
      return Promise.resolve({});
    }
    if (w.open()) return Promise.resolve(deny(MOCK_RUNNING));
    return Promise.resolve(
      input.tool_name === "ExitPlanMode" && w.unseen() ? deny(MOCK_UNSEEN) : {},
    );
  };
}

// mockWroteHook notes a file the mock-writer wrote. Not the run's result: a
// run that wrote nothing comes back ok too, and leaves nothing to look at.
export function mockWroteHook(w: MockWriterWindow): HookCallback {
  return (input) => {
    if (
      input.hook_event_name === "PostToolUse" &&
      input.agent_id !== undefined &&
      input.agent_type === MOCK_WRITER
    ) {
      w.wrote();
    }
    return Promise.resolve({});
  };
}

// stopHook hands the Stop hook's session_crons to the session: every prompt
// scheduled in the session (crons, /loop, a wake-up as a one-shot cron), the
// one full list Claude Code gives. A CLI that sends none leaves the session's
// list as it is. It decides nothing: the turn always stops.
export function stopHook(
  sessionCrons: (crons: unknown[]) => Promise<void>,
): HookCallback {
  return async (input) => {
    if (input.hook_event_name !== "Stop") return {};
    const stop: StopHookInput = input;
    const crons: unknown = stop.session_crons;
    if (Array.isArray(crons)) await sessionCrons(crons);
    return {};
  };
}

// admitHooks adds the load admission's matchers after the others.
function admitHooks(
  hooks: Partial<Record<HookEvent, HookCallbackMatcher[]>>,
  admission: Admission | undefined,
): Partial<Record<HookEvent, HookCallbackMatcher[]>> {
  if (admission === undefined) return hooks;
  const out = { ...hooks };
  for (const [event, matchers] of Object.entries(admission.hooks()) as [
    HookEvent,
    HookCallbackMatcher[],
  ][]) {
    out[event] = [...(out[event] ?? []), ...matchers];
  }
  return out;
}

// cwdHooks adds the matcher that notes each Bash call's cwd, last.
function cwdHooks(
  hooks: Partial<Record<HookEvent, HookCallbackMatcher[]>>,
  cwds: BashCwds | undefined,
): Partial<Record<HookEvent, HookCallbackMatcher[]>> {
  if (cwds === undefined) return hooks;
  return {
    ...hooks,
    PreToolUse: [...(hooks.PreToolUse ?? []), cwds.matcher()],
  };
}

// CHAT_REFUSED is what a chat tells the model when a call is not one it may
// make: a chat answers and changes nothing, it starts nothing.
const CHAT_REFUSED =
  "This chat answers questions only: it writes only in its own directory and starts nothing.";

// CHAT_MCP_PREFIX is the name prefix of the one MCP tool server a chat may
// call: its own flow server (flowd mcp with BACKEND_MCP_CHAT). That server
// serves only read-only chat tools, and Flow's server refuses a chat's id for
// every other request kind, so the prefix is enough here; no other server's
// tools run. A name cannot tell the tool x__y of the server flow from one of a
// server flow__x: buildOptions starts only the flow server for a chat, so that
// ambiguity is gone before this rule runs.
const CHAT_MCP_PREFIX = "mcp__flow__";

// chatWriteName is a file name the chat may write and the file route serves: a bare .svg name, never a dot name
// and never one carrying ".." (backend/internal/chats/api.go, the same rule).
const chatWriteName = /^[A-Za-z0-9._-]+\.svg$/;

// chatWrite reports whether target is one bare *.svg file name directly in the chat's working directory cwd,
// exactly what the file route serves: no subdirectory, no .. out of it, and no symlink on the way carries it out
// (the real path of the nearest existing ancestor must stay in the real cwd). What cannot be checked is refused.
export function chatWrite(cwd: string, target: string): boolean {
  const base = resolve(cwd);
  const to = resolve(base, target);
  const name = basename(to);
  if (
    dirname(to) !== base ||
    !chatWriteName.test(name) ||
    name.startsWith(".") ||
    name.includes("..")
  ) {
    return false;
  }
  return realBelow(base, to) !== undefined;
}

// realBelow is where a write to the absolute path to lands, relative to the
// real path of the directory base; undefined when that is outside base, by a
// symlink or by its name, or cannot be checked.
function realBelow(base: string, to: string): string | undefined {
  let real: string;
  try {
    real = realpathSync(base);
  } catch {
    return undefined;
  }
  for (let p = to; ; p = dirname(p)) {
    try {
      // A name that is not there yet is judged by the nearest ancestor that
      // is: a link there would put the name where the link points.
      const landed = join(realpathSync(p), relative(p, to));
      return landed === real || landed.startsWith(real + sep)
        ? relative(real, landed)
        : undefined;
    } catch (err) {
      if (
        (err as NodeJS.ErrnoException).code !== "ENOENT" ||
        p === dirname(p) ||
        // A link to nothing: the write would make its target.
        lstatSync(p, { throwIfNoEntry: false }) !== undefined
      ) {
        return undefined;
      }
    }
  }
}

const SCRATCH = ".scratch";

// scratchWrite reports whether a spec session's call writes a file in the
// session's own scratch directory (docs/processes.md): Claude Code asks for
// every write in plan mode, and the owner has nothing to decide there. Not
// the mocks, which the mock-writer alone writes, nor spec.md, Flow's own.
// The directory is an additional one, or below the working directory of an
// agent that works in the session directory itself.
export function scratchWrite(
  spec: StartSpec,
  toolName: string,
  input: Record<string, unknown>,
): boolean {
  const target = input.file_path;
  if (
    spec.specSession !== true ||
    !MOCK_WRITES.split("|").includes(toolName) ||
    typeof target !== "string" ||
    !isAbsolute(target)
  ) {
    return false;
  }
  const dir =
    spec.additionalDirectories?.find((d) => basename(d) === SCRATCH) ??
    (basename(dirname(resolve(spec.cwd))) === ".sessions" // layout.SessionsRoot
      ? join(spec.cwd, SCRATCH)
      : undefined);
  // A link the agent put in the directory's place leads anywhere.
  if (dir === undefined || realBelow(dirname(dir), dir) !== SCRATCH) {
    return false;
  }
  const below = realBelow(dir, resolve(target));
  return (
    below !== undefined &&
    !["", "mock", "spec.md"].includes(below.split(sep)[0])
  );
}

// chatPermission is a chat's tool rule: the read tools and a skill run,
// ToolSearch runs (Claude Code defers MCP tools; the chat finds them with it)
// and every tool of the chat's own flow server (CHAT_MCP_PREFIX) runs, a write
// of one bare *.svg file name in the chat's own directory runs; everything
// else is refused at once. The one rule of the chat: the PreToolUse hook
// (chatGuardMatcher) and canUseTool (session.ts) both take it, whichever the
// permission mode consults.
export function chatPermission(
  cwd: string,
  toolName: string,
  input: Record<string, unknown>,
): PermissionResult {
  switch (toolName) {
    case "Read":
    case "Grep":
    case "Glob":
    case "Skill":
    case "ToolSearch":
      return { behavior: "allow", updatedInput: input };
    case "Write": {
      const p = input.file_path;
      return typeof p === "string" && chatWrite(cwd, p)
        ? { behavior: "allow", updatedInput: input }
        : { behavior: "deny", message: CHAT_REFUSED };
    }
    default:
      return toolName.startsWith(CHAT_MCP_PREFIX)
        ? { behavior: "allow", updatedInput: input }
        : { behavior: "deny", message: CHAT_REFUSED };
  }
}

// chatGuardMatcher is the PreToolUse hook that holds a chat to its rule
// whatever the permission mode lets through on its own (the SDK's auto-mode
// classifier decides calls without canUseTool; bypassPermissions approves
// every one): a hook is the only gate that runs in every mode. It denies by
// the one rule (chatPermission) and lets the allowed calls pass to the rest of
// the pipeline; onFailure block, so a hook that fails lets nothing through
// either.
export function chatGuardMatcher(cwd: string): HookCallbackMatcher {
  return {
    matcher: ".*",
    onFailure: "block",
    hooks: [
      async (input) => {
        if (input.hook_event_name !== "PreToolUse") return {};
        const pre = input as PreToolUseHookInput;
        const r = chatPermission(cwd, pre.tool_name, obj(pre.tool_input) ?? {});
        return r.behavior === "deny" ? deny(r.message ?? "") : {};
      },
    ],
  };
}

// CHAT_DISALLOWED are the tools a chat never gets, on top of ListAgents: it
// changes nothing and starts nothing. The subagent tool is Agent; Claude Code
// before 2.1.63 named it Task (tools.ts), and MultiEdit is the older
// multi-file edit. Whatever is left runs only as canUseTool (session.ts) lets
// it: Read, Grep, Glob, Skill, ToolSearch, every tool of the chat's own flow
// server and Write inside the chat's own directory.
const CHAT_DISALLOWED = [
  "ListAgents",
  "Bash",
  "Edit",
  "MultiEdit",
  "NotebookEdit",
  "Agent",
  "Task",
  "WebFetch",
  "WebSearch",
];

export function buildOptions(spec: StartSpec, st: QueryState): Options {
  // A chat loads the user settings only: the config sync's skills are
  // there (layout.ClaudeSkills; the image's load anyway), and its directory is its own to write — a
  // project or local .claude in it would be its own hooks at the next start.
  const settingSources: Options["settingSources"] =
    spec.chat === true ? ["user"] : ["user", "project", "local"];
  // A spec session's mock-writer runs open a window out of plan.
  const window =
    spec.specSession === true &&
    spec.agents !== undefined &&
    Object.hasOwn(spec.agents, MOCK_WRITER)
      ? st.mockWriter
      : undefined;
  const mockWriter: HookCallbackMatcher[] =
    window !== undefined
      ? [{ matcher: "Agent|Task", hooks: [mockWriterHook(window)] }]
      : [];
  const mockScope: HookCallbackMatcher[] =
    window !== undefined
      ? [
          { matcher: MOCK_WINDOW_ASKS, hooks: [mockWindowScopeHook(window)] },
          {
            matcher: MOCK_DIALOGS,
            hooks: [mockDialogHook(window)],
            onFailure: "block",
          },
        ]
      : [];
  const mockWrote: HookCallbackMatcher[] =
    window !== undefined
      ? [{ matcher: MOCK_WRITES, hooks: [mockWroteHook(window)] }]
      : [];
  const o: Options = {
    cwd: spec.cwd,
    pathToClaudeCodeExecutable: spec.claudeExecutable,
    // Streaming input with partial messages: deltas live, the process kept
    // across turns.
    includePartialMessages: true,
    settingSources,
    // The flag-settings layer: above user, project and local, below
    // managed. The session's own when the host sends one (it always does:
    // attribution is off unless the owner turned it on).
    settings: spec.settings ?? spec.settingsPath,
    // Claude Code's own system prompt: the SDK's default is a minimal one.
    systemPrompt: { type: "preset", preset: "claude_code" },
    // A chat runs never in plan: that would forbid the one file it writes (its
    // diagram). Its tool calls are decided by canUseTool below, whatever the
    // mode lets through on its own.
    permissionMode:
      spec.chat === true && toSDKMode(st.mode) === "plan"
        ? "auto"
        : toSDKMode(st.mode),
    canUseTool: st.canUseTool,
    // Both names of the subagent tool: Agent, and Task from older Claude
    // Code versions (subagentHook above says why).
    // The merge guard: Claude Code runs matching hooks side by side, so a
    // refused merge may still take an admission ticket; its result releases
    // it (Admission.toolResults).
    hooks: cwdHooks(
      admitHooks(
        {
          PreToolUse: [
            // A chat's own rule first: it decides every call before anything
            // else may (chatGuardMatcher).
            ...(spec.chat === true ? [chatGuardMatcher(spec.cwd)] : []),
            // Every session: what cannot be undone is refused
            // (irreversibleMatcher).
            irreversibleMatcher(),
            ...(spec.guardSocket !== undefined
              ? [guardMatcher(spec.guardSocket)]
              : []),
            ...(spec.specSession === true
              ? specMatchers(spec.guardSocket)
              : []),
            ...(spec.fromSpec === true ? [fromSpecMatcher()] : []),
            subagentMatcher(spec, st.lostAgents),
            // A chat has none of these tools and its own rule above.
            ...(spec.chat === true ? [] : [leadOnlyMatcher(spec.deploySocket)]),
            ...mockWriter,
            ...mockScope,
          ],
          ...(mockWriter.length > 0 && {
            PostToolUse: [...mockWriter, ...mockWrote],
          }),
          ...(mockWriter.length > 0 && { PostToolUseFailure: mockWriter }),
          Stop: [{ hooks: [stopHook(st.sessionCrons)] }],
        },
        st.admission,
      ),
      st.cwds,
    ),
    // A turn's interrupt spares the background tasks (workflows, background
    // agents, shells), as Flow's stop rule says: without it Claude Code kills
    // them with the turn. Each one is stopped on its own (stopTask).
    perTaskStopAffordance: true,
    // env replaces the CLI's environment (typescript reference), so the
    // sidecar's own is spread first.
    env: {
      ...st.env,
      // Flow's settings win over the sidecar's environment: the CLI is the
      // image's, never updated in place (docs/transport.md, "Sandbox layout").
      DISABLE_AUTOUPDATER: "1",
      // Flow is the only channel to a session: background sessions, agent
      // teams and plugins installed behind the owner's back would act
      // outside Flow's view.
      CLAUDE_CODE_DISABLE_AGENT_VIEW: "1",
      CLAUDE_CODE_EXPERIMENTAL_AGENT_TEAMS: "0",
      CLAUDE_CODE_DISABLE_OFFICIAL_MARKETPLACE_AUTOINSTALL: "1",
      // Fixed so no value is inherited from the launching process, and one
      // Anthropic knows: an unknown entrypoint name is refused for the
      // subscriber API credits ("Credit balance is too low").
      CLAUDE_CODE_ENTRYPOINT: "sdk-ts",
      CLAUDE_AGENT_SDK_CLIENT_APP: `flow/${spec.version ?? "dev"}`,
    },
    // Claude Code binds an inbox socket per session in a directory every session
    // of the sandbox shares, and nothing documented stops that. Inbound is
    // refused by the settings layer; without ListAgents a session cannot list
    // the others either. SendMessage stays: it continues the session's own
    // subagents, and one tool serves both (a spec session's hook denies it:
    // guard.ts, specSendHook). A chat loses every tool that could change
    // anything or start anything (CHAT_DISALLOWED).
    disallowedTools: spec.chat === true ? CHAT_DISALLOWED : ["ListAgents"],
    stderr: st.stderr,
    // Without a display the API returns thinking blocks with empty text. Not
    // the thinking option: it would also force --thinking=adaptive over
    // Claude Code's own choice and the user's settings.
    extraArgs: { "thinking-display": "summarized" },
  };
  if (st.model !== undefined) o.model = st.model;
  // The SDK's effort option; thinking and maxThinkingTokens stay Claude
  // Code's (extraArgs above sets only the display).
  if (st.effort !== undefined && st.effort !== "default") {
    o.effort = st.effort;
  }
  if (spec.agents !== undefined && spec.chat !== true) {
    // No maxTurns: it is a soft stop the main model continues past with
    // SendMessage, which runs in the background (subagentHook does not
    // cover it). No background either: a definition's background wins over
    // the call's run_in_background.
    o.agents = Object.fromEntries(
      Object.entries(spec.agents).map(
        ([name, a]): [string, AgentDefinition] => {
          const d: AgentDefinition = {
            description: a.description,
            prompt: a.prompt,
            model: a.model,
          };
          if (a.effort !== undefined && a.effort !== "default") {
            d.effort = a.effort;
          }
          if (a.tools !== undefined) d.tools = a.tools;
          if (a.disallowedTools !== undefined) {
            d.disallowedTools = a.disallowedTools;
          }
          // The subagent's own mode; not under a session in plan
          // (mockWriterHook).
          if (a.permissionMode !== undefined) {
            d.permissionMode = a.permissionMode;
          }
          return [name, d];
        },
      ),
    );
  }
  // The tool servers the spec carries. A chat starts its flow server alone
  // (flowd mcp with BACKEND_MCP_CHAT) and none of the others: only the
  // read-only chat tools can then be offered, and a name cannot be a tool of a
  // server named flow__x where chatPermission's prefix reads its own server's
  // tool x__y. Which of its flow server's tools a chat may call is
  // chatPermission's rule, not this one.
  const servers: StartSpec["mcpServers"] =
    spec.chat === true
      ? spec.mcpServers?.flow !== undefined
        ? { flow: spec.mcpServers.flow }
        : undefined
      : spec.mcpServers;
  if (servers !== undefined) {
    o.mcpServers = servers;
    // initialize, stated rather than left to the default: the servers go over
    // stdin, so an http server's headers and the flow server's
    // BACKEND_MCP_TOKEN stay off Claude Code's command line (argv puts env
    // and headers into --mcp-config, readable in /proc/<pid>/cmdline). The
    // SDK needs Claude Code 2.1.326 or newer for it and ends the session at
    // startup on an older one. The CLI comes from the sandbox image, which
    // pins the SDK's own claudeCodeVersion (pins.test.ts); an existing
    // sandbox here runs 2.1.352.
    o.mcpServersDelivery = "initialize";
  }
  if (spec.additionalDirectories !== undefined) {
    o.additionalDirectories = spec.additionalDirectories;
  }
  const append = systemAppend(spec);
  if (append !== "") {
    // snapshot false: by default Claude Code records the first request's
    // prompt and ignores a different append on a later start of the same
    // session; the note changes when a worktree is added (sdk.d.ts,
    // systemPrompt). The text is the same at every request of one process,
    // so the prompt cache still hits.
    o.systemPrompt = {
      type: "preset",
      preset: "claude_code",
      append,
      snapshot: false,
    };
  }
  // sessionId on the first start, resume afterwards: the SDK refuses both
  // together (without forkSession). A fork's first start resumes the spec
  // session with forkSession, which takes sessionId as the new session's id:
  // the Flow session id stays the SDK's. Once its init came (st.resume) it
  // resumes its own.
  if (st.resume) o.resume = spec.sessionId;
  else if (spec.forkOf !== undefined) {
    o.resume = spec.forkOf;
    o.forkSession = true;
    o.sessionId = spec.sessionId;
  } else o.sessionId = spec.sessionId;
  return o;
}
