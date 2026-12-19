// The permission callback's three faces (docs/events.md): an ordinary
// permission request, a question (AskUserQuestion) and a plan approval
// (ExitPlanMode) all arrive through canUseTool; each becomes its own event
// kind, and the owner's reply becomes the SDK's PermissionResult.

import { readFileSync } from "node:fs";

import type {
  PermissionResult,
  PermissionUpdate,
} from "@anthropic-ai/claude-agent-sdk";

import type {
  EventDraft,
  PermissionMode,
  PermissionReply,
  PermissionRequested,
  PlanReply,
  Question,
  QuestionReply,
} from "./contract/events.gen.js";
import { toSDKMode } from "./modes.js";
import { displayPath, permissionKind, toolFields } from "./tools.js";
import { obj, str } from "./util.js";

export type RequestKind = "permission" | "question" | "plan";

// REQUEST_SECRET_TOOL is the flow tool server's request_secret as Claude
// names it: the server is registered as "flow" in the start spec, the tool
// is request_secret of backend/internal/mcp. A secret is granted by typing
// it, each time: its request is never allowed for the session and never
// answered without the owner.
export const REQUEST_SECRET_TOOL = "mcp__flow__request_secret";

function isSecretRequest(req: ToolRequest): boolean {
  return req.toolName === REQUEST_SECRET_TOOL;
}

// NAME_RE mirrors nameRE of layout.ValidName (backend/internal/layout): the
// server stores a secret only under such a name, and an attachment's id is one.
export const NAME_RE = /^[a-z0-9][a-z0-9._-]{0,62}$/;

export function validName(s: unknown): boolean {
  return typeof s === "string" && NAME_RE.test(s);
}

// BAD_SECRET_REQUEST is badSecretRequest of the OpenCode adapter
// (backend/internal/opencode) word for word.
export const BAD_SECRET_REQUEST =
  "request_secret needs a name (lowercase letters, digits, `.`, `_`, `-`) and a purpose of at most 1000 characters. Load the tool's schema and call it again with both.";

// MAX_SECRET_PURPOSE bounds a request_secret call's purpose in characters
// (code points, as the OpenCode adapter counts them): one sentence for the
// owner.
const MAX_SECRET_PURPOSE = 1000;

// badSecretRequest: a request_secret call without a valid name or a
// non-empty purpose of at most MAX_SECRET_PURPOSE characters (a model calling
// the deferred tool before loading its schema sends {}). The owner could not
// hand a value over for it, so it is denied at once instead of shown.
export function badSecretRequest(
  toolName: string,
  input: Record<string, unknown>,
): boolean {
  if (toolName !== REQUEST_SECRET_TOOL) return false;
  const purpose = input.purpose;
  return (
    !validName(input.name) ||
    typeof purpose !== "string" ||
    purpose === "" ||
    [...purpose].length > MAX_SECRET_PURPOSE
  );
}

// ToolRequest is one canUseTool call.
export interface ToolRequest {
  requestId: string;
  toolName: string;
  input: Record<string, unknown>;
  toolUseID: string;
  suggestions?: PermissionUpdate[];
  suppressAlwaysAllowRule?: boolean;
  blockedPath?: string;
}

export interface RequestContext {
  cwd: string;
  mode: PermissionMode;
  modeCap?: PermissionMode;
}

// ruleSuggestions are the request's suggestions "allow always" may keep:
// every one but a setMode. Only the owner changes the mode (the picker, a plan
// approval), never a tool's approval; a setMode of a mode Flow has none for
// would leave the session in it.
function ruleSuggestions(req: ToolRequest): PermissionUpdate[] {
  return (req.suggestions ?? []).filter((s) => s.type !== "setMode");
}

export function requestKind(toolName: string): RequestKind {
  if (toolName === "AskUserQuestion") return "question";
  if (toolName === "ExitPlanMode") return "plan";
  return "permission";
}

type Obj = Record<string, unknown>;

// questions are AskUserQuestion's questions with positional ids: q<i> and
// o<j> are unique within the request, whose id is the provider's.
export function questions(input: Obj): Question[] {
  const qs = Array.isArray(input.questions) ? input.questions : [];
  return qs.map((q: unknown, i: number) => {
    const o = obj(q) ?? {};
    const opts = Array.isArray(o.options) ? o.options : [];
    const question: Question = {
      id: `q${i}`,
      text: String(o.question ?? ""),
      multiSelect: o.multiSelect === true,
      options: opts.map((opt: unknown, j: number) => {
        const p = obj(opt) ?? {};
        const option: Question["options"][number] = {
          id: `o${j}`,
          label: String(p.label ?? ""),
        };
        const description = str(p.description);
        if (description !== undefined) option.description = description;
        return option;
      }),
    };
    const header = str(o.header);
    if (header !== undefined) question.header = header;
    return question;
  });
}

// planText is ExitPlanMode's plan. The SDK types no longer list a plan field
// in ExitPlanModeInput (its output has plan and filePath), so the text comes
// from input.plan when present, else from a plan file the input names
// (provisional until a recorded session shows the input).
export function planText(input: Obj): string {
  const plan = str(input.plan);
  if (plan !== undefined) return plan;
  const file = str(input.planFilePath) ?? str(input.filePath);
  if (file !== undefined) {
    try {
      return readFileSync(file, "utf8");
    } catch {
      return "";
    }
  }
  return "";
}

export function requestDraft(
  req: ToolRequest,
  ctx: RequestContext,
): EventDraft {
  switch (requestKind(req.toolName)) {
    case "question":
      return {
        kind: "question.asked",
        data: {
          requestId: req.requestId,
          toolId: req.toolUseID,
          questions: questions(req.input),
        },
      };
    case "plan":
      return {
        kind: "plan.proposed",
        data: {
          requestId: req.requestId,
          toolId: req.toolUseID,
          plan: planText(req.input),
        },
      };
  }
  const fields = toolFields(req.toolName, req.input, ctx.cwd);
  const secret = isSecretRequest(req);
  const data: PermissionRequested = {
    requestId: req.requestId,
    toolId: req.toolUseID,
    tool: req.toolName,
    kind: secret ? "secret" : permissionKind(req.toolName),
    cwd: ctx.cwd,
    input: req.input,
    mode: ctx.mode,
    canAlwaysAllow:
      !secret &&
      ruleSuggestions(req).length > 0 &&
      req.suppressAlwaysAllowRule !== true,
  };
  if (fields.command !== undefined) data.command = fields.command;
  const path =
    req.blockedPath !== undefined
      ? displayPath(req.blockedPath, ctx.cwd)
      : fields.path;
  if (path !== undefined) data.path = path;
  if (ctx.modeCap !== undefined) data.modeCap = ctx.modeCap;
  return { kind: "permission.requested", data };
}

const DENIED = "The user denied this action.";
// planRejection is what the agent hears when the owner sends a plan back, with
// feedback or none. Word for word PlanRejection of backend/internal/adapterkit,
// which the host sends for a plan whose turn has ended.
export function planRejection(feedback: string | undefined): string {
  if (!feedback) return "The owner wants you to keep planning.";
  return "The owner sent the plan back: " + feedback;
}
const NO_ANSWER = "The user did not answer the question.";
// LATE_DECLINED is the host's message for a question declined after its turn
// ended. Word for word QuestionDeclined of backend/internal/adapterkit.
export const LATE_DECLINED =
  "The owner declined to answer your question. Go on with your best judgement.";
const QUESTION_DECLINED =
  "The user declined to answer this question. Do not ask it again; continue with your own judgement, or stop and say what you need.";
// SECRET_DECLINED is what the agent hears when a secret request is declined:
// the tool never runs then. Word for word secretDeclined of the OpenCode
// adapter (backend/internal/opencode).
const SECRET_DECLINED =
  "The secret request was declined. Continue without it or stop; do not ask for it in chat.";

// secretRejection is the deny message of a secret request: the owner's note,
// if any, then SECRET_DECLINED. secretRejection of the OpenCode adapter
// builds the same.
function secretRejection(note: string | undefined): string {
  return note ? `${note}\n\n${SECRET_DECLINED}` : SECRET_DECLINED;
}

export function permissionResult(
  req: ToolRequest,
  reply: PermissionReply,
): PermissionResult {
  switch (reply.decision) {
    case "allow_once":
      return { behavior: "allow", updatedInput: req.input };
    case "allow_always": {
      // A secret request takes no rule: allowed this once only.
      if (isSecretRequest(req))
        return { behavior: "allow", updatedInput: req.input };
      // "Allow for this session": the provider's suggestions but setMode
      // (ruleSuggestions), kept for the session's agent only. Their own
      // destination (often localSettings) would write a settings file into
      // the session's worktree and outlive the session.
      const rules = ruleSuggestions(req);
      return {
        behavior: "allow",
        updatedInput: req.input,
        ...(rules.length > 0 && {
          updatedPermissions: rules.map((s) => ({
            ...s,
            destination: "session" as const,
          })),
        }),
      };
    }
    default:
      return {
        behavior: "deny",
        message: isSecretRequest(req)
          ? secretRejection(reply.message)
          : reply.message || DENIED,
      };
  }
}

// questionResult answers AskUserQuestion (user-input page): updatedInput is
// the input with answers keyed by question text, each the chosen labels
// joined with ", " (free text in place of or after them).
// A decline denies without interrupt: the turn goes on, the agent stops asking.
export function questionResult(
  req: ToolRequest,
  reply: QuestionReply,
): PermissionResult {
  if (reply.declined) return { behavior: "deny", message: QUESTION_DECLINED };
  const qs = questions(req.input);
  const answers: Record<string, string> = {};
  for (const q of qs) {
    const a = reply.answers?.find((x) => x.questionId === q.id);
    const parts: string[] = [];
    for (const id of a?.optionIds ?? []) {
      const label = q.options.find((o) => o.id === id)?.label;
      if (label !== undefined && label !== "") parts.push(label);
    }
    if (a?.text) parts.push(a.text);
    if (parts.length === 0 && reply.text) parts.push(reply.text);
    if (parts.length > 0) answers[q.text] = parts.join(", ");
  }
  if (Object.keys(answers).length === 0)
    return { behavior: "deny", message: NO_ANSWER };
  return { behavior: "allow", updatedInput: { ...req.input, answers } };
}

// answeredAll: r answers every question of req. A dialog may ask about a mock
// and other things at once: one answered in part may leave out the mock.
export function answeredAll(req: ToolRequest, r: PermissionResult): boolean {
  if (r.behavior !== "allow") return false;
  const answers = obj(r.updatedInput?.answers) ?? {};
  return questions(req.input).every((q) => q.text in answers);
}

// PLAN_STAYS is what the agent hears when the plan is approved but the
// session stays in plan (a cap of plan). Word for word planStays of the
// OpenCode adapter (backend/internal/opencode).
const PLAN_STAYS =
  "The owner approved the plan. This session stays in plan mode: do not implement it, end your turn.";

// planResult: approve = allow, with the mode the session continues in as a
// session-scoped setMode update; reject = deny with the owner's feedback
// (provisional: the SDK documents no approval path for ExitPlanMode). An
// approval that keeps plan is denied with PLAN_STAYS: allowing ExitPlanMode
// would tell the agent to implement.
export function planResult(
  req: ToolRequest,
  reply: PlanReply,
): PermissionResult {
  if (reply.decision !== "approved") {
    return { behavior: "deny", message: planRejection(reply.feedback) };
  }
  if (reply.mode === "plan") {
    return { behavior: "deny", message: PLAN_STAYS };
  }
  const result: PermissionResult = {
    behavior: "allow",
    updatedInput: req.input,
  };
  if (reply.mode !== undefined) {
    result.updatedPermissions = [
      { type: "setMode", mode: toSDKMode(reply.mode), destination: "session" },
    ];
  }
  return result;
}
