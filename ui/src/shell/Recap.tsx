import { useEffect, useId, useRef, useState, type KeyboardEvent } from "react";
import { useTranslation } from "react-i18next";

import { timeOf } from "../course/model";
import { formatDateTime } from "../i18n/format";

// Recap is a session's own recap as the work order shows it. pinned: the
// sandbox is down, the timeline cannot be read, so the narrow form's panel
// starts open and stands in the page instead of floating over it.
export interface Recap {
  text?: string;
  at?: string;
  pinned?: boolean;
}

function Meta({ at }: { at?: string }) {
  const { t } = useTranslation("shell");
  if (!at) return null;
  return (
    <p className="recap-meta">
      {t("recapUpdated", { at: formatDateTime(new Date(at)) })}
    </p>
  );
}

// RecapNote is the recap in the stream's right margin, whole: on a pane wide
// enough for the margins.
export function RecapNote({ recap }: { recap: Recap }) {
  const { t } = useTranslation("shell");
  if (!recap.text) return null;
  return (
    <aside className="recap-note" aria-label={t("recap")}>
      <span className="recap-lbl">{t("recap")}</span>
      <div className="recap-note-in">
        <p className="recap-text">{recap.text}</p>
        <Meta at={recap.at} />
      </div>
    </aside>
  );
}

// RecapLine is the recap above the stream on a narrow pane: two lines,
// opening a panel with the whole recap.
export function RecapLine({ recap }: { recap: Recap }) {
  const { t } = useTranslation("shell");
  const pinned = recap.pinned ?? false;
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

  // Floating: a mousedown outside closes it; pinned, it stays.
  const floating = open && !pinned;
  useEffect(() => {
    if (!floating) return;
    const onDown = (e: MouseEvent) => {
      if (!wrap.current?.contains(e.target as Node)) setOpen(false);
    };
    document.addEventListener("mousedown", onDown);
    return () => document.removeEventListener("mousedown", onDown);
  }, [floating]);

  if (!recap.text) return null;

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
    <div className="recap-line" ref={wrap} onKeyDown={onKeyDown}>
      <button
        ref={button}
        type="button"
        className="recap-btn"
        aria-expanded={open}
        aria-controls={panelId}
        onClick={() => setOpen((o) => !o)}
      >
        <span className="recap-clamp">
          <span className="recap-lbl">{t("recap")}</span>
          {recap.text}
        </span>
        {recap.at && <span className="recap-at">{timeOf(recap.at)}</span>}
        <span className="chev" aria-hidden="true" />
      </button>
      {open && (
        <div
          id={panelId}
          className={pinned ? "recap-pop inline" : "recap-pop"}
          role="region"
          aria-label={t("recap")}
        >
          <p className="recap-text">{recap.text}</p>
          <Meta at={recap.at} />
        </div>
      )}
    </div>
  );
}
