import { useEffect, useRef } from "react";
import type { KeyboardEvent as ReactKeyboardEvent } from "react";
import { formatNumber } from "../i18n/format";

// tabId and panelId tie the tabs to their panel. Only the selected tab's
// content is rendered, so all tabs share the one panel and its label follows
// the selection.
export const tabId = (idBase: string, tab: string) => `${idBase}-tab-${tab}`;
export const panelId = (idBase: string) => `${idBase}-panel`;

// Tabs is an underline tab bar: one tab focusable at a time, the arrow keys
// move and activate (wrapping), Home and End jump to the ends. A tab whose
// tuple carries alert text shows a dot and the text for screen readers; one
// with a count shows it as a pill after the label, like the sidebar's.
export function Tabs<T extends string>({
  label,
  idBase,
  tabs,
  value,
  onChange,
}: {
  label: string;
  idBase: string;
  tabs: readonly (readonly [T, string, string?, number?])[];
  value: T;
  onChange: (next: T) => void;
}) {
  const bar = useRef<HTMLDivElement>(null);
  // A narrow bar scrolls sideways: keep the selected tab in view, also when a
  // stored selection restores one past the bar's edge. Only the bar moves:
  // scrollIntoView would scroll the page vertically too.
  useEffect(() => {
    const host = bar.current;
    const el = host?.querySelector<HTMLElement>(`[data-tab="${value}"]`);
    if (!host || !el || host.clientWidth === 0) return;
    const left =
      el.getBoundingClientRect().left -
      host.getBoundingClientRect().left +
      host.scrollLeft;
    const right = left + el.offsetWidth;
    if (left < host.scrollLeft) host.scrollLeft = left;
    else if (right > host.scrollLeft + host.clientWidth)
      host.scrollLeft = right - host.clientWidth;
  }, [value]);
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
      ref={bar}
      className="up-tabs"
      role="tablist"
      aria-label={label}
      onKeyDown={onKeyDown}
    >
      {tabs.map(([tab, text, alert, count]) => (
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
          {count !== undefined && (
            <>
              {" "}
              <span className="up-tab-n">{formatNumber(count)}</span>
            </>
          )}
          {alert && (
            <>
              <span className="up-tab-dot" aria-hidden="true" />
              <span className="up-sr">{alert}</span>
            </>
          )}
        </button>
      ))}
    </div>
  );
}
