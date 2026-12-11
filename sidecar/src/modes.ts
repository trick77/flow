// Flow's permission modes and the SDK's (docs/architecture.md, "Mode
// mapping").

import type { PermissionMode as SDKPermissionMode } from "@anthropic-ai/claude-agent-sdk";

import type { PermissionMode } from "./contract/events.gen.js";

const TO_SDK: Record<PermissionMode, SDKPermissionMode> = {
  plan: "plan",
  auto: "auto",
};

export function toSDKMode(m: PermissionMode): SDKPermissionMode {
  return TO_SDK[m];
}

// fromSDKMode is the Flow mode of an SDK mode; default, acceptEdits,
// bypassPermissions and dontAsk have none.
export function fromSDKMode(m: string | undefined): PermissionMode | undefined {
  for (const [flow, sdk] of Object.entries(TO_SDK)) {
    if (sdk === m) return flow as PermissionMode;
  }
  return undefined;
}
