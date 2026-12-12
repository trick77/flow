import type { CourseStep } from "../api/types.gen";
import "./course.css";

// Dot is a step's mark: a check when stamped, a sign for what wants a look.
export function Dot({ state }: { state: CourseStep["state"] }) {
  const glyph =
    state === "stale" || state === "overridden"
      ? "!"
      : state === "missing" || state === "refused"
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
