import {
  useCallback,
  useEffect,
  useId,
  useLayoutEffect,
  useRef,
  useState,
  type KeyboardEvent,
} from "react";
import { createPortal } from "react-dom";
import { useTranslation } from "react-i18next";

import { readPreviewLog } from "../api/client";
import type { PreviewRequest } from "../api/types.gen";
import { formatNumber, formatTimeSeconds } from "../i18n/format";
import { usePreviewSession } from "./PreviewContext";
import { POLL_MS } from "./usePreviews";
import "./preview.css";

// FIRST_TAIL: the first read's rows; later reads follow with after.
export const FIRST_TAIL = 200;
// MAX_ROWS bounds what the dialog keeps, the server's own ring size.
const MAX_ROWS = 5000;
// A list scrolled within this of its bottom follows new rows.
const STICK_PX = 24;

const FOCUSABLE =
  'a[href], button:not(:disabled), input:not(:disabled), [tabindex]:not([tabindex="-1"])';

function statusClass(status: number): string {
  if (status >= 500) return "pvr-st pvr-st-5";
  if (status >= 400) return "pvr-st pvr-st-4";
  return "pvr-st";
}

// PreviewRequestsDialog shows the Requests dialog while the session's
// PreviewProvider holds it open. The session view renders it, beside the
// header rather than in it: the dialog outlives the list and the Preview
// button (gone while the sandbox does not run).
export function PreviewRequestsDialog({ sessionId }: { sessionId: string }) {
  const shared = usePreviewSession();
  if (!shared || shared.sessionId !== sessionId || !shared.requestsOpen) {
    return null;
  }
  return (
    <PreviewRequests sessionId={sessionId} onClose={shared.closeRequests} />
  );
}

// PreviewRequests is the dialog of the requests through the session's
// preview hosts, newest at the bottom: the last FIRST_TAIL first, then
// polled every POLL_MS with the last seq seen; "Errors only" reads the
// server's errors ring the same way. Escape, the close button and a click
// beside it close it.
export function PreviewRequests({
  sessionId,
  onClose,
}: {
  sessionId: string;
  onClose: () => void;
}) {
  const { t } = useTranslation("preview");
  const titleId = `${useId()}-title`;
  const dialog = useRef<HTMLDivElement>(null);
  const scroller = useRef<HTMLDivElement>(null);
  const closeBtn = useRef<HTMLButtonElement>(null);
  const stick = useRef(true);
  const [items, setItems] = useState<PreviewRequest[] | null>(null);
  const [failed, setFailed] = useState(false);
  const [errorsOnly, setErrorsOnly] = useState(false);
  const [retry, setRetry] = useState(0);

  // Focus moves in on open and back to where it was on close.
  useEffect(() => {
    const before = document.activeElement;
    closeBtn.current?.focus();
    return () => {
      if (before instanceof HTMLElement && before.isConnected) before.focus();
    };
  }, []);

  useEffect(() => {
    let live = true;
    let last = 0;
    // held is the name of the log the rows came from (null: none read yet).
    let held: string | null = null;
    let timer: ReturnType<typeof setTimeout> | undefined;
    // errorsOnly reads the server's errors ring: an error the recent ring
    // lost stays there. seq is shared, so after works in both.
    const poll = () => {
      const read =
        last > 0
          ? readPreviewLog(sessionId, last, 0, errorsOnly)
          : readPreviewLog(sessionId, 0, FIRST_TAIL, errorsOnly);
      read.then(
        (log) => {
          if (!live) return;
          setFailed(false);
          if (held !== null && log.log !== held) {
            // Another log (Flow restarted, the log was made again): its
            // seqs start over, the rows held mean nothing. Read its tail.
            held = null;
            last = 0;
            setItems(null);
            stick.current = true;
            poll();
            return;
          }
          held = log.log;
          const fresh = log.items.filter((e) => e.seq > last);
          if (fresh.length > 0) last = fresh[fresh.length - 1].seq;
          setItems((prev) => {
            const all = [...(prev ?? []), ...fresh];
            return all.length > MAX_ROWS ? all.slice(-MAX_ROWS) : all;
          });
          timer = setTimeout(poll, POLL_MS);
        },
        () => {
          if (!live) return;
          setFailed(true);
          timer = setTimeout(poll, POLL_MS);
        },
      );
    };
    poll();
    return () => {
      live = false;
      clearTimeout(timer);
    };
  }, [sessionId, retry, errorsOnly]);

  // New rows keep the list at its bottom unless the reader scrolled up.
  useLayoutEffect(() => {
    const el = scroller.current;
    if (el && stick.current) el.scrollTop = el.scrollHeight;
  }, [items]);

  const onScroll = useCallback(() => {
    const el = scroller.current;
    if (!el) return;
    stick.current = el.scrollHeight - el.scrollTop - el.clientHeight < STICK_PX;
  }, []);

  const onKeyDown = (e: KeyboardEvent<HTMLDivElement>) => {
    if (e.key === "Escape") {
      e.preventDefault();
      e.stopPropagation();
      onClose();
      return;
    }
    if (e.key !== "Tab") return;
    // The trap: Tab cycles through the dialog's own controls.
    const els = Array.from(
      dialog.current?.querySelectorAll<HTMLElement>(FOCUSABLE) ?? [],
    );
    e.preventDefault();
    if (els.length === 0) return;
    const at = els.indexOf(document.activeElement as HTMLElement);
    const next = e.shiftKey
      ? (at - 1 + els.length) % els.length
      : (at + 1) % els.length;
    els[next].focus();
  };

  return createPortal(
    <div
      className="pvr-scrim"
      onMouseDown={(e) => {
        if (e.target === e.currentTarget) onClose();
      }}
    >
      <div
        ref={dialog}
        className="pvr"
        role="dialog"
        aria-modal="true"
        aria-labelledby={titleId}
        onKeyDown={onKeyDown}
      >
        <div className="pvr-h">
          <h2 className="pvr-title" id={titleId}>
            {t("requestsTitle")}
          </h2>
          <button
            type="button"
            className="btn sm pvr-toggle"
            aria-pressed={errorsOnly}
            onClick={() => {
              // The other ring is read from scratch.
              stick.current = true;
              setItems(null);
              setFailed(false);
              setErrorsOnly(!errorsOnly);
            }}
          >
            {t("requestsErrorsOnly")}
          </button>
          <button
            ref={closeBtn}
            type="button"
            className="btn sm"
            onClick={onClose}
          >
            {t("requestsClose")}
          </button>
        </div>
        {failed && (
          <div className="pv-empty pvr-err" role="alert">
            <span>{t("requestsFailed")}</span>
            <button
              type="button"
              className="btn sm"
              onClick={() => {
                setFailed(false);
                setItems(null);
                setRetry((n) => n + 1);
              }}
            >
              {t("retry")}
            </button>
          </div>
        )}
        <div ref={scroller} className="pvr-body" onScroll={onScroll}>
          {items && items.length === 0 && (
            <p className="pv-empty pvr-none">
              {errorsOnly ? t("requestsErrorsEmpty") : t("requestsEmpty")}
            </p>
          )}
          {items && items.length > 0 && (
            <table className="pvr-table">
              <thead>
                <tr>
                  <th className="pvr-time">{t("colTime")}</th>
                  <th className="pvr-method">{t("colMethod")}</th>
                  <th className="pvr-port">{t("colPort")}</th>
                  <th className="pvr-path">{t("colPath")}</th>
                  <th className="pvr-status">{t("colStatus")}</th>
                  <th className="pvr-ms">{t("colDuration")}</th>
                </tr>
              </thead>
              <tbody>
                {items.map((e) => (
                  <tr key={e.seq}>
                    <td className="pvr-time mono">
                      {formatTimeSeconds(new Date(e.at))}
                    </td>
                    <td className="pvr-method mono">{e.method}</td>
                    <td className="pvr-port mono">
                      {e.port === 0
                        ? t("filesPort")
                        : t("port", { port: String(e.port) })}
                    </td>
                    <td className="pvr-path mono" title={e.path}>
                      {e.path}
                    </td>
                    <td className={`pvr-status mono ${statusClass(e.status)}`}>
                      {e.status}
                    </td>
                    <td className="pvr-ms mono">
                      {formatNumber(e.durationMs, {
                        maximumFractionDigits: e.durationMs < 10 ? 1 : 0,
                      })}
                    </td>
                  </tr>
                ))}
              </tbody>
            </table>
          )}
        </div>
      </div>
    </div>,
    document.body,
  );
}
