import { useEffect, useId, useRef, useState, type KeyboardEvent } from "react";
import { useTranslation } from "react-i18next";

import { errorCode, getSessionRecap } from "../api";
import type { ErrorCode, SessionRecap, SessionSummary } from "../api/types.gen";
import { formatDateTime, formatNumber } from "../i18n/format";
import { Icon } from "./Icon";

// RecapEntries loads and lists a session's recap entries, oldest first. rev:
// reload when it changes (the summary's recapAt).
export function RecapEntries({
  sessionId,
  rev,
}: {
  sessionId: string;
  rev?: string;
}) {
  const { t } = useTranslation("shell");
  const [recap, setRecap] = useState<SessionRecap | null>(null);
  const [error, setError] = useState<ErrorCode | null>(null);

  useEffect(() => {
    // A reload keeps the entries shown until its answer; only the newest
    // answer counts.
    let live = true;
    getSessionRecap(sessionId).then(
      (r) => {
        if (!live) return;
        setError(null);
        setRecap(r);
      },
      (err: unknown) => {
        if (live) setError(errorCode(err));
      },
    );
    return () => {
      live = false;
    };
  }, [sessionId, rev]);

  if (error) {
    return (
      <p className="recap-note" role="alert">
        {t(error, { ns: "errors" })}
      </p>
    );
  }
  if (recap === null) {
    return <p className="recap-note">{t("recapLoading")}</p>;
  }
  if (recap.entries.length === 0) return null;
  return (
    <>
      <h3 className="recap-h">
        {t("recapEntries", {
          count: recap.entries.length,
          n: formatNumber(recap.entries.length),
        })}
      </h3>
      <ol className="recap-entries">
        {recap.entries.map((e) => (
          <li key={`${e.fromSeq}-${e.toSeq}`} className="recap-entry">
            <time dateTime={e.createdAt}>
              {formatDateTime(new Date(e.createdAt))}
            </time>
            <span>{e.text}</span>
          </li>
        ))}
      </ol>
    </>
  );
}

// RecapBar is the session's recap under the header: one line, opening a
// panel with the whole recap and its entries. pinned: the sandbox is down,
// the timeline cannot be read, so the panel starts open and stands in the
// page instead of floating over it.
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
            <RecapEntries sessionId={session.id} rev={session.recapAt} />
          </div>
        )}
      </div>
    </div>
  );
}
