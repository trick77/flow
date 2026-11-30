// The session specification the host starts the sidecar with, and the SDK
// options it becomes (docs/architecture.md, "Claude SDK settings").

import type {
  CanUseTool,
  HookCallback,
  HookCallbackMatcher,
  McpStdioServerConfig,
  Options,
  PreToolUseHookInput,
  Settings,
} from "@anthropic-ai/claude-agent-sdk";

import {
  CLAUDE_AUTH_VALUES,
  EFFORT_VALUES,
  PERMISSION_MODE_VALUES,
  type ClaudeAuth,
  type Effort,
  type PermissionMode,
} from "./contract/events.gen.js";
import { allowsFullAccess, toSDKMode } from "./modes.js";
import { toolKind } from "./tools.js";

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
  // mcpServers: the flow server (flowd mcp), as the host configures it.
  mcpServers?: Record<string, McpStdioServerConfig>;
  // env is added over the sidecar's own environment for Claude Code.
  env?: Record<string, string>;
  // additionalDirectories: worktrees outside cwd (a repository added later).
  additionalDirectories?: string[];
  // appendSystemPrompt: the host's note on which directory holds which
  // repository, appended to Claude Code's own system prompt. Flow's note on
  // the environment only.
  appendSystemPrompt?: string;
  // ownerPrompt: the owner's preferences as text (language, standing
  // instructions), appended after appendSystemPrompt.
  ownerPrompt?: string;
  // version names the Flow release in CLAUDE_AGENT_SDK_CLIENT_APP.
  version?: string;
  // priorCostUsd: on a resume, the cost of the session's earlier turns (the
  // SDK's total continues from it). Absent: the first turn reports no cost.
  priorCostUsd?: number;
}

function isStringRecord(v: unknown): v is Record<string, string> {
  return (
    v !== null &&
    typeof v === "object" &&
    !Array.isArray(v) &&
    Object.values(v).every((x) => typeof x === "string")
  );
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
  if (s.env !== undefined && !isStringRecord(s.env)) return "env";
  if (s.mcpServers !== undefined) {
    if (s.mcpServers === null || typeof s.mcpServers !== "object")
      return "mcpServers";
    for (const c of Object.values(s.mcpServers)) {
      const m = c as Record<string, unknown>;
      if (typeof m?.command !== "string") return "mcpServers";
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
  if (s.version !== undefined && typeof s.version !== "string")
    return "version";
  if (s.priorCostUsd !== undefined && typeof s.priorCostUsd !== "number")
    return "priorCostUsd";
  return s as unknown as StartSpec;
}

export interface QueryState {
  resume: boolean;
  // modeCap is the session's cap now (a settings.set may have moved it).
  modeCap?: PermissionMode;
  mode: PermissionMode;
  model?: string;
  effort?: Effort;
  canUseTool: CanUseTool;
  // env is the sidecar's own environment, credentials included (flowd set
  // exactly one); it is passed on and never logged.
  env: Record<string, string | undefined>;
  stderr: (data: string) => void;
}

// systemAppend is what goes after Claude Code's own system prompt: Flow's
// note on the environment, then the owner's preferences, each only when it
// has content, a blank line between. Empty when neither has any: the prompt
// is then Claude Code's own, as before either existed.
export function systemAppend(spec: StartSpec): string {
  return [spec.appendSystemPrompt, spec.ownerPrompt]
    .filter((s): s is string => s !== undefined && s !== "")
    .join("\n\n");
}

// foregroundSubagent sets every subagent call's input to the foreground of
// its turn. In this SDK version a subagent call without run_in_background
// runs in the background: the turn's result then arrives before the subagent
// is done, and the subagent's work, its cost and the final answer come in a
// turn Claude Code starts on its own. Flow's turn model has no turn for that:
// the status reads done while work runs, spend and changed files land in no
// turn, a stop has no effect. canUseTool is never asked for the Agent tool and
// background: false on an agent definition has no effect, so a PreToolUse
// hook is the place. The matcher is a regex that also matches other tools
// (TaskCreate, TaskStop), so the decision goes by the tool's kind; those get
// no changed input. The hook returns updatedInput alone, no permission
// decision: Claude Code applies the input without one, and an allow would
// skip a check the permission mode would otherwise make. Not covered: a
// shell command in the background, other background tasks, a SendMessage
// that continues a subagent, a subagent whose definition says
// background: true (it runs in the background whatever the call's input
// says; Claude Code reports it in task_started.is_backgrounded).
export const foregroundSubagent: HookCallback = async (input) => {
  if (input.hook_event_name !== "PreToolUse") return {};
  const pre: PreToolUseHookInput = input;
  if (toolKind(pre.tool_name) !== "subagent") return {};
  const ti = pre.tool_input;
  if (ti === null || typeof ti !== "object" || Array.isArray(ti)) return {};
  return {
    hookSpecificOutput: {
      hookEventName: "PreToolUse",
      updatedInput: {
        ...(ti as Record<string, unknown>),
        run_in_background: false,
      },
    },
  };
};

// onFailure block: with the default (continue) a failed hook lets the call
// go ahead with the model's own input, which runs in the background whenever
// the field was left out.
function subagentMatcher(): HookCallbackMatcher {
  return {
    matcher: "Agent|Task",
    hooks: [foregroundSubagent],
    onFailure: "block",
  };
}

export function buildOptions(spec: StartSpec, st: QueryState): Options {
  const o: Options = {
    cwd: spec.cwd,
    pathToClaudeCodeExecutable: spec.claudeExecutable,
    // Streaming input with partial messages: deltas live, the process kept
    // across turns.
    includePartialMessages: true,
    settingSources: ["user", "project", "local"],
    // The flag-settings layer: above user, project and local, below
    // managed. The session's own when the host sends one (it always does:
    // attribution is off unless the owner turned it on).
    settings: spec.settings ?? spec.settingsPath,
    // Claude Code's own system prompt: the SDK's default is a minimal one.
    systemPrompt: { type: "preset", preset: "claude_code" },
    permissionMode: toSDKMode(st.mode),
    // bypassPermissions is refused later unless allowed at the start.
    allowDangerouslySkipPermissions: allowsFullAccess(st.modeCap),
    canUseTool: st.canUseTool,
    // Both names of the subagent tool: Agent, and Task from older Claude
    // Code versions (foregroundSubagent above says why).
    hooks: { PreToolUse: [subagentMatcher()] },
    // env replaces the CLI's environment (typescript reference), so the
    // sidecar's own is spread first.
    env: {
      ...st.env,
      ...spec.env,
      // Flow's settings win over both environments above: the CLI is the
      // image's, never updated in place (docs/architecture.md, settings).
      DISABLE_AUTOUPDATER: "1",
      CLAUDE_CODE_ENTRYPOINT: "flow",
      CLAUDE_AGENT_SDK_CLIENT_APP: `flow/${spec.version ?? "dev"}`,
    },
    stderr: st.stderr,
  };
  if (st.model !== undefined) o.model = st.model;
  // The SDK's effort option; thinking and maxThinkingTokens stay Claude
  // Code's (adaptive where the model has it).
  if (st.effort !== undefined && st.effort !== "default") {
    o.effort = st.effort;
  }
  if (spec.mcpServers !== undefined) o.mcpServers = spec.mcpServers;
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
  // together (without forkSession).
  if (st.resume) o.resume = spec.sessionId;
  else o.sessionId = spec.sessionId;
  return o;
}
