import type { KeyboardEvent as ReactKeyboardEvent } from "react";

import "../logs/logs.css";

// Segment is one row of radio buttons; the arrow keys move between them.
// mark: a dot on one option, with what it says.
export function Segment<T extends string | number>({
  label,
  options,
  value,
  mark,
  size,
  onChange,
}: {
  label: string;
  options: readonly (readonly [T, string])[];
  value: T;
  mark?: { option: T; label: string };
  size?: "sm";
  onChange: (next: T) => void;
}) {
  const onKeyDown = (e: ReactKeyboardEvent<HTMLSpanElement>) => {
    const step =
      e.key === "ArrowRight" || e.key === "ArrowDown"
        ? 1
        : e.key === "ArrowLeft" || e.key === "ArrowUp"
          ? -1
          : 0;
    if (step === 0) return;
    e.preventDefault();
    const i = options.findIndex(([option]) => option === value);
    const next = options[(i + step + options.length) % options.length][0];
    onChange(next);
    e.currentTarget
      .querySelector<HTMLElement>(`[data-value="${String(next)}"]`)
      ?.focus();
  };
  return (
    <span
      className={size === "sm" ? "seg sm" : "seg"}
      role="radiogroup"
      aria-label={label}
      onKeyDown={onKeyDown}
    >
      {options.map(([option, text]) => (
        <button
          key={String(option)}
          type="button"
          role="radio"
          data-value={String(option)}
          aria-checked={value === option}
          tabIndex={value === option ? 0 : -1}
          onClick={() => onChange(option)}
        >
          {text}
          {mark?.option === option && (
            <>
              {" "}
              <i
                className="seg-dot"
                role="img"
                aria-label={mark.label}
                title={mark.label}
              />
            </>
          )}
        </button>
      ))}
    </span>
  );
}
