import type { KeyboardEvent as ReactKeyboardEvent } from "react";

// tabId and panelId tie the tabs to their panel. Only the selected tab's
// content is rendered, so all tabs share the one panel and its label follows
// the selection.
export const tabId = (idBase: string, tab: string) => `${idBase}-tab-${tab}`;
export const panelId = (idBase: string) => `${idBase}-panel`;

// Tabs is an underline tab bar: one tab focusable at a time, the arrow keys
// move and activate (wrapping), Home and End jump to the ends.
export function Tabs<T extends string>({
  label,
  idBase,
  tabs,
  value,
  onChange,
}: {
  label: string;
  idBase: string;
  tabs: readonly (readonly [T, string])[];
  value: T;
  onChange: (next: T) => void;
}) {
  const onKeyDown = (e: ReactKeyboardEvent<HTMLDivElement>) => {
    const i = tabs.findIndex(([tab]) => tab === value);
    const n = tabs.length;
    const j =
      e.key === "ArrowRight"
        ? (i + 1) % n
        : e.key === "ArrowLeft"
          ? (i - 1 + n) % n
          : e.key === "Home"
            ? 0
            : e.key === "End"
              ? n - 1
              : -1;
    if (j < 0) return;
    e.preventDefault();
    const next = tabs[j][0];
    onChange(next);
    e.currentTarget.querySelector<HTMLElement>(`[data-tab="${next}"]`)?.focus();
  };
  return (
    <div
      className="up-tabs"
      role="tablist"
      aria-label={label}
      onKeyDown={onKeyDown}
    >
      {tabs.map(([tab, text]) => (
        <button
          key={tab}
          type="button"
          role="tab"
          className="up-tab"
          id={tabId(idBase, tab)}
          data-tab={tab}
          aria-selected={tab === value}
          aria-controls={panelId(idBase)}
          tabIndex={tab === value ? 0 : -1}
          onClick={() => onChange(tab)}
        >
          {text}
        </button>
      ))}
    </div>
  );
}
