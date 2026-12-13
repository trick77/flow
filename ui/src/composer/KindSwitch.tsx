import { useRef, type KeyboardEvent } from "react";
import { useTranslation } from "react-i18next";

import type { SessionKind } from "../api/types.gen";
import { Icon, type IconName } from "../shell/Icon";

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
export function KindSwitch({
  kind,
  disabled = false,
  onChange,
}: {
  kind: SessionKind;
  disabled?: boolean;
  onChange: (kind: SessionKind) => void;
}) {
  const { t } = useTranslation("composer");
  const tabs = useRef<(HTMLButtonElement | null)[]>([]);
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
  return (
    <div className="kind">
      <div
        className="kind-in"
        role="tablist"
        aria-label={t("kindLabel")}
        aria-keyshortcuts="Shift+Tab"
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
            className={`kind-tab kind-${k.kind}`}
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
      <p className="kind-hint">
        {t(kind === "spec" ? "kindSpecHint" : "kindBuildHint")}
      </p>
    </div>
  );
}
