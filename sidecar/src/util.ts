// Readers for the SDK's loosely typed fields.

// obj is v as a plain object, or undefined for null, arrays and scalars.
export function obj(v: unknown): Record<string, unknown> | undefined {
  return v !== null && typeof v === "object" && !Array.isArray(v)
    ? (v as Record<string, unknown>)
    : undefined;
}

// str is v as a non-empty string, else undefined.
export function str(v: unknown): string | undefined {
  return typeof v === "string" && v !== "" ? v : undefined;
}

// numOf is an SDK number field, or undefined when it is missing or not finite.
export function numOf(v: unknown): number | undefined {
  return typeof v === "number" && Number.isFinite(v) ? v : undefined;
}
