// The sidecar's two streams, both newline-delimited JSON (docs/architecture.md,
// "Sidecar stdio"): commands arrive on stdin, one Command per line; Flow
// events leave on stdout as EventDraft lines, which the host numbers and logs.
// The types are generated from contract/events.schema.json.

import {
  COMMAND_KINDS,
  SIDECAR_COMMAND_KINDS,
  type CommandKind,
  type TypedCommand,
} from "./contract/events.gen.js";

// VERSION is the contract's major version this build speaks.
export const VERSION = 1;

// decodeCommand types one parsed stdin line whose version and id the caller
// has checked. A command of a kind this build does not know, or one the host
// should not have forwarded, is skipped (null) rather than failing the stream.
export function decodeCommand(o: Record<string, unknown>): TypedCommand | null {
  const kind = o.kind as CommandKind;
  if (!COMMAND_KINDS.includes(kind) || !SIDECAR_COMMAND_KINDS.includes(kind)) {
    return null;
  }
  return o as unknown as TypedCommand;
}
