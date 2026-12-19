// Readers for the SDK's loosely typed fields.

// isObject: v is a plain object, no null, array or scalar.
export function isObject(v: unknown): v is Record<string, unknown> {
  return v !== null && typeof v === "object" && !Array.isArray(v);
}

// obj is v as a plain object, else undefined.
export function obj(v: unknown): Record<string, unknown> | undefined {
  return isObject(v) ? v : undefined;
}

// str is v as a non-empty string, else undefined.
export function str(v: unknown): string | undefined {
  return typeof v === "string" && v !== "" ? v : undefined;
}

// numOf is an SDK number field, or undefined when it is missing or not finite.
export function numOf(v: unknown): number | undefined {
  return typeof v === "number" && Number.isFinite(v) ? v : undefined;
}

// errorText is a caught error's message.
export function errorText(err: unknown): string {
  return err instanceof Error ? err.message : String(err);
}

// setTimer runs fn after ms and returns its cancel. A deadline, grace or
// wait never keeps the sidecar alive: stdin does.
export function setTimer(fn: () => void, ms: number): () => void {
  const t = setTimeout(fn, ms);
  t.unref();
  return () => clearTimeout(t);
}
