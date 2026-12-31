import {
  useEffect,
  useId,
  useLayoutEffect,
  useRef,
  type FocusEvent,
  type KeyboardEvent,
} from "react";
import { useTranslation } from "react-i18next";

import type { SessionKind } from "../api/types.gen";
import { Icon, type IconName } from "../shell/Icon";
import { useMediaQuery } from "../shell/useMediaQuery";
import { usePopup } from "../shell/useMenu";
import { KIND_INFO_SHEET, KindInfo } from "./KindInfo";

const KINDS = [
  { kind: "spec", icon: "file", label: "kindSpec" },
  { kind: "build", icon: "edit", label: "kindBuild" },
] as const satisfies readonly {
  kind: SessionKind;
  icon: IconName;
  label: string;
}[];

// KindSwitch picks what a new session is: a spec session or a build one. Tabs
// as the WAI pattern has them: one tab stop, the arrows move and select.
// The (i) beside it explains both; it stays usable while the tabs are not.
export function KindSwitch({
  kind,
  disabled = false,
  hidden = false,
  onChange,
}: {
  kind: SessionKind;
  disabled?: boolean;
  // The view around it is hidden (kept mounted): an open panel closes.
  hidden?: boolean;
  onChange: (kind: SessionKind) => void;
}) {
  const { t } = useTranslation("composer");
  const tabs = useRef<(HTMLButtonElement | null)[]>([]);
  // The (i) beside the switch and the panel it opens: a click outside the
  // row, and outside the sheet's layer when it is one, closes it.
  const panelId = useId();
  const info = useRef<HTMLButtonElement>(null);
  const layer = useRef<HTMLDivElement>(null);
  const sheet = useMediaQuery(KIND_INFO_SHEET);
  const [open, setOpen, wrap] = usePopup({
    portal: sheet ? layer : undefined,
  });
  // A close that leaves the focus where it is: the view went hidden, or the
  // focus moved on out of the popover.
  const quiet = useRef(false);
  const closeQuietly = () => {
    quiet.current = true;
    setOpen(false);
  };
  // The view stays mounted while another one shows: the panel goes with it.
  useLayoutEffect(() => {
    if (!hidden || !open) return;
    quiet.current = true;
    setOpen(false);
  }, [hidden, open, setOpen]);
  // Every other close puts the focus back on the (i). A click outside closes
  // on its mousedown, whose own focus change comes after: a click on nothing
  // focusable drops the focus to the page, so it goes back to the (i) once
  // more; a click on a field keeps it.
  const wasOpen = useRef(false);
  useEffect(() => {
    const closed = wasOpen.current && !open;
    wasOpen.current = open;
    if (!closed) return;
    if (quiet.current) {
      quiet.current = false;
      return;
    }
    const button = info.current;
    button?.focus();
    const later = setTimeout(() => {
      const at = document.activeElement;
      if (at === null || at === document.body) button?.focus();
    });
    return () => clearTimeout(later);
  }, [open]);
  const onKeyDown = (e: KeyboardEvent<HTMLDivElement>) => {
    const at = KINDS.findIndex((k) => k.kind === kind);
    let next: number;
    if (e.key === "ArrowRight") next = (at + 1) % KINDS.length;
    else if (e.key === "ArrowLeft")
      next = (at - 1 + KINDS.length) % KINDS.length;
    else if (e.key === "Home") next = 0;
    else if (e.key === "End") next = KINDS.length - 1;
    else return;
    e.preventDefault();
    if (disabled) return;
    onChange(KINDS[next].kind);
    tabs.current[next]?.focus();
  };
  // The popover is not modal and lies over the composer: Tab out of it, onto
  // a control outside the row, closes it. A focus going nowhere (a click on
  // plain text, the window losing focus) does not. The sheet traps Tab.
  const onBlur = (e: FocusEvent<HTMLDivElement>) => {
    if (sheet || !open) return;
    const to = e.relatedTarget;
    if (to instanceof Node && !wrap.current?.contains(to)) closeQuietly();
  };
  const shown = open && !hidden;
  return (
    <div className="kind">
      <div className="kind-row" ref={wrap} onBlur={onBlur}>
        <div
          className="seg kind-in"
          role="tablist"
          aria-label={t("kindLabel")}
          onKeyDown={onKeyDown}
        >
          {KINDS.map((k, i) => (
            <button
              key={k.kind}
              ref={(el) => {
                tabs.current[i] = el;
              }}
              type="button"
              role="tab"
              className={`kind-${k.kind}`}
              aria-selected={kind === k.kind}
              tabIndex={kind === k.kind ? 0 : -1}
              disabled={disabled}
              onClick={() => onChange(k.kind)}
            >
              <Icon name={k.icon} />
              <span>{t(k.label)}</span>
            </button>
          ))}
        </div>
        <button
          ref={info}
          type="button"
          className="icon-btn lg kind-i"
          aria-label={t("kindInfoOpen")}
          aria-expanded={shown}
          aria-controls={panelId}
          onClick={() => setOpen((o) => !o)}
        >
          <Icon name="info" />
        </button>
        {shown && (
          <KindInfo
            id={panelId}
            sheet={sheet}
            kind={kind}
            anchor={wrap}
            portal={layer}
            onClose={() => setOpen(false)}
          />
        )}
      </div>
      <p className="kind-hint">
        {t(kind === "spec" ? "kindSpecHint" : "kindBuildHint")}
      </p>
    </div>
  );
}
