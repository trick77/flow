import type {
  ClaudeAuth,
  Effort,
  PermissionMode,
  ProviderCapabilities,
} from "../api/types.gen";

// The composer namespace's name and one-line hint of each permission mode.
export const modeKeys = {
  plan: { label: "modePlan", hint: "modePlanHint" },
  ask: { label: "modeAsk", hint: "modeAskHint" },
  accept_edits: { label: "modeAcceptEdits", hint: "modeAcceptEditsHint" },
  auto: { label: "modeAuto", hint: "modeAutoHint" },
  full_access: { label: "modeFullAccess", hint: "modeFullAccessHint" },
} as const satisfies Record<PermissionMode, { label: string; hint: string }>;

// modeHintKey is a mode's hint for an agent, following what the agent
// declares: an auto that asks nothing, a plan without an approval step, a
// plan that still runs commands.
// Unknown capabilities (a catalog that did not load) give auto and plan no
// hint: one agent's promise ("risky ones ask") must not show for another.
// The other modes mean the same for every agent and keep theirs.
export function modeHintKey(
  mode: PermissionMode,
  caps: ProviderCapabilities | undefined,
):
  | (typeof modeKeys)[PermissionMode]["hint"]
  | "modeAutoHintNothingAsks"
  | "modePlanHintNoApproval"
  | "modePlanHintCommandsRun"
  | undefined {
  if (mode === "auto" || mode === "plan") {
    if (caps === undefined) return undefined;
    if (mode === "auto" && !caps.autoAsks) return "modeAutoHintNothingAsks";
    if (mode === "plan") {
      if (!caps.planApproval) return "modePlanHintNoApproval";
      if (!caps.planReadOnly) return "modePlanHintCommandsRun";
    }
  }
  return modeKeys[mode].hint;
}

// The composer namespace's name of each effort; default is the agent's own.
export const effortKeys = {
  default: "effortDefault",
  low: "effortLow",
  medium: "effortMedium",
  high: "effortHigh",
  xhigh: "effortXhigh",
  max: "effortMax",
} as const satisfies Record<Effort, string>;

export const authKeys = {
  subscription_token: "authSubscriptionToken",
  subscription_login: "authSubscriptionLogin",
  api_key: "authApiKey",
} as const satisfies Record<ClaudeAuth, string>;
