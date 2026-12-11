import { CONTEXT_FULL, CONTEXT_WARN } from "../composer/contextMeter";
import "./system.css";

export type MeterTone = "ok" | "warn" | "full";

// meterTone is the fill's tone by the share used, on the context meter's
// thresholds.
export function meterTone(ratio: number): MeterTone {
  if (ratio >= CONTEXT_FULL) return "full";
  if (ratio >= CONTEXT_WARN) return "warn";
  return "ok";
}

// Meter is a share of a whole as a thin track with a fill, toned at the
// context meter's thresholds. Without a whole (max 0 or below) it draws
// nothing.
export function Meter({
  value,
  max,
  label,
}: {
  value: number;
  max: number;
  label: string;
}) {
  if (!(max > 0)) return null;
  const now = Math.min(max, Math.max(0, Number.isFinite(value) ? value : 0));
  const ratio = now / max;
  return (
    <div
      className="sys-meter"
      role="meter"
      aria-label={label}
      aria-valuemin={0}
      aria-valuemax={max}
      aria-valuenow={now}
      data-tone={meterTone(ratio)}
    >
      <span style={{ width: `${ratio * 100}%` }} />
    </div>
  );
}
