import type { CourseStep } from "../api/types.gen";
import "./course.css";

// Dot is a step's mark: a check when done, a sign for what wants a look.
export function Dot({ state }: { state: CourseStep["state"] }) {
  const glyph =
    state === "stale" || state === "overridden"
      ? "!"
      : state === "missing" || state === "refused" || state === "failed"
        ? "×"
        : "";
  return (
    <span className="cs-dot" aria-hidden="true">
      {state === "done" ? (
        <svg viewBox="0 0 24 24">
          <path d="M5 12.5l4.5 4.5L19 7.5" />
        </svg>
      ) : (
        glyph
      )}
    </span>
  );
}

// MarkKind is what a step's or a result line's mark says: done, waits on
// the owner, runs, does not happen (skip), still to come (pending), a review
// finding, a run that failed.
export type MarkKind =
  "done" | "wait" | "run" | "skip" | "pending" | "finding" | "failed";

// Mark draws a MarkKind at a size: a filled check, a ring and dot, a
// breathing ring, a struck ring, an empty ring, a grey dot, a red cross.
export function Mark({
  kind,
  size = 16,
  className = "st-mk",
}: {
  kind: MarkKind;
  size?: number;
  className?: string;
}) {
  if (kind === "run")
    return (
      <span
        className={`${className} st-run`}
        style={{ width: size, height: size }}
        aria-hidden="true"
      />
    );
  return (
    <svg
      className={className}
      width={size}
      height={size}
      style={{ width: size, height: size }}
      viewBox="0 0 16 16"
      aria-hidden="true"
    >
      {kind === "done" && (
        <>
          <circle className="st-ok" cx="8" cy="8" r="7" fill="#5fa97a" />
          <path
            d="M4.9 8.3l2.1 2.1 4.2-4.5"
            fill="none"
            stroke="#1b1b1a"
            strokeWidth="1.8"
            strokeLinecap="round"
            strokeLinejoin="round"
          />
        </>
      )}
      {kind === "wait" && (
        <>
          <circle
            cx="8"
            cy="8"
            r="6.4"
            fill="none"
            stroke="#e0b46a"
            strokeWidth="1.6"
          />
          <circle cx="8" cy="8" r="3" fill="#e0b46a" />
        </>
      )}
      {kind === "skip" && (
        <>
          <circle
            cx="8"
            cy="8"
            r="6.2"
            fill="none"
            stroke="#3a3a37"
            strokeWidth="1.5"
          />
          <path
            d="M5.4 8h5.2"
            stroke="#6f6d66"
            strokeWidth="1.5"
            strokeLinecap="round"
          />
        </>
      )}
      {kind === "pending" && (
        <circle
          cx="8"
          cy="8"
          r="6.2"
          fill="none"
          stroke="#4b4a46"
          strokeWidth="1.5"
        />
      )}
      {kind === "finding" && <circle cx="8" cy="8" r="3" fill="#9c9a92" />}
      {kind === "failed" && (
        <>
          <circle cx="8" cy="8" r="7" fill="#d9534f" />
          <path
            d="M5.6 5.6l4.8 4.8M10.4 5.6l-4.8 4.8"
            stroke="#1b1b1a"
            strokeWidth="1.8"
            strokeLinecap="round"
          />
        </>
      )}
    </svg>
  );
}
