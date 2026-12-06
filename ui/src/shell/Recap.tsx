import { useEffect, useId, useRef, useState, type KeyboardEvent } from "react";
import { useTranslation } from "react-i18next";

import type { SessionSummary } from "../api/types.gen";
import { formatDateTime } from "../i18n/format";
import { Icon } from "./Icon";

// RecapBar is the session's recap under the header: one line, opening a
// panel with the whole recap. pinned: the sandbox is down, the timeline
// cannot be read, so the panel starts open and stands in the page instead of
// floating over it.
export function RecapBar({
  session,
  pinned = false,
}: {
  session: SessionSummary;
  pinned?: boolean;
}) {
  const { t } = useTranslation("shell");
  const [open, setOpen] = useState(pinned);
  // The panel opens when the sandbox goes down; it stays open when the
  // sandbox comes back.
  const [wasPinned, setWasPinned] = useState(pinned);
  if (pinned !== wasPinned) {
    setWasPinned(pinned);
    if (pinned) setOpen(true);
  }
  const wrap = useRef<HTMLDivElement>(null);
  const button = useRef<HTMLButtonElement>(null);
  const panelId = useId();

  // Floating: a mousedown outside closes it.
  const floating = open && !pinned;
  useEffect(() => {
    if (!floating) return;
    const onDown = (e: MouseEvent) => {
      if (!wrap.current?.contains(e.target as Node)) setOpen(false);
    };
    document.addEventListener("mousedown", onDown);
    return () => document.removeEventListener("mousedown", onDown);
  }, [floating]);

  if (!session.recap) return null;

  // Floating: Escape closes only the panel and puts the focus back on the
  // button.
  const onKeyDown = (e: KeyboardEvent<HTMLDivElement>) => {
    if (!floating || e.key !== "Escape") return;
    e.preventDefault();
    e.stopPropagation();
    setOpen(false);
    button.current?.focus();
  };

  return (
    <div className="recap-bar">
      <div className="recap-in" ref={wrap} onKeyDown={onKeyDown}>
        <button
          ref={button}
          type="button"
          className="recap-btn"
          aria-expanded={open}
          aria-controls={panelId}
          onClick={() => setOpen((o) => !o)}
        >
          <Icon name="list" />
          <span className="lbl">{t("recap")}</span>
          <span className="txt">{session.recap}</span>
          <span className="chev" />
        </button>
        {open && (
          <div
            id={panelId}
            className={pinned ? "recap-pop inline" : "recap-pop"}
            role="region"
            aria-label={t("recap")}
          >
            <p className="recap-text">{session.recap}</p>
            {session.recapAt && (
              <p className="recap-meta">
                {t("recapUpdated", {
                  at: formatDateTime(new Date(session.recapAt)),
                })}
              </p>
            )}
          </div>
        )}
      </div>
    </div>
  );
}
