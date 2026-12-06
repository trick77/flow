import {
  useCallback,
  useEffect,
  useId,
  useLayoutEffect,
  useRef,
  useState,
  type ReactNode,
} from "react";
import { createPortal } from "react-dom";
import { useTranslation } from "react-i18next";

import type { SessionSummary } from "../api/types.gen";
import { formatDateTime } from "../i18n/format";

// How long the pointer (or the focus) rests on a row before its card shows.
export const RECAP_CARD_DELAY = 500;

// The card keeps this far inside the viewport, and this far beside the row.
const EDGE = 8;
const GAP = 14;

interface Shown {
  session: SessionSummary;
  project?: string;
  el: HTMLElement;
  left: number;
  top: number;
}

// useRecapCard is the sidebar's one hover card: show(session, el) arms it for
// a row or rail tile, hide() drops it. The card appears after
// RECAP_CARD_DELAY at rest and goes with the pointer, on Escape, on any
// scroll, on a press, and when the row leaves the list. A portal on the body:
// the sidebar and .app clip their overflow.
export function useRecapCard(enabled: boolean): {
  show: (session: SessionSummary, el: HTMLElement, project?: string) => void;
  hide: () => void;
  // describedBy: the card's id while it shows this session, for the row's
  // aria-describedby.
  describedBy: (sessionId: string) => string | undefined;
  card: ReactNode;
} {
  const { t } = useTranslation("sidebar");
  const id = useId();
  const [shown, setShown] = useState<Shown | null>(null);
  const timer = useRef<number | undefined>(undefined);
  // The session the timer runs for or the card shows: a second show for it
  // (focus after mouseenter) changes nothing.
  const armed = useRef<string | null>(null);
  const cardRef = useRef<HTMLDivElement>(null);

  const clear = useCallback(() => {
    window.clearTimeout(timer.current);
    timer.current = undefined;
  }, []);

  const hide = useCallback(() => {
    clear();
    armed.current = null;
    setShown(null);
  }, [clear]);

  const show = useCallback(
    (session: SessionSummary, el: HTMLElement, project?: string) => {
      if (!enabled || armed.current === session.id) return;
      clear();
      armed.current = session.id;
      setShown(null);
      timer.current = window.setTimeout(() => {
        timer.current = undefined;
        // The row left the list while the timer ran.
        if (!el.isConnected) {
          armed.current = null;
          return;
        }
        const r = el.getBoundingClientRect();
        setShown({ session, project, el, left: r.right + GAP, top: r.top });
      }, RECAP_CARD_DELAY);
    },
    [enabled, clear],
  );

  // The timer goes with the sidebar.
  useEffect(() => clear, [clear]);

  // Kept inside the viewport: measured once it is laid out, before paint.
  useLayoutEffect(() => {
    const card = cardRef.current;
    if (!shown || !card) return;
    const max = window.innerHeight - card.offsetHeight - EDGE;
    card.style.top = `${Math.max(EDGE, Math.min(shown.top, max))}px`;
  }, [shown]);

  const el = shown?.el;
  useEffect(() => {
    if (!el) return;
    const onKey = (e: KeyboardEvent) => {
      if (e.key === "Escape") hide();
    };
    window.addEventListener("keydown", onKey);
    window.addEventListener("scroll", hide, true);
    window.addEventListener("mousedown", hide);
    // The row left the list (a fold, a new session list, the rail toggled):
    // the card goes with it.
    const gone = new MutationObserver(() => {
      if (!el.isConnected) hide();
    });
    gone.observe(document.body, { childList: true, subtree: true });
    return () => {
      window.removeEventListener("keydown", onKey);
      window.removeEventListener("scroll", hide, true);
      window.removeEventListener("mousedown", hide);
      gone.disconnect();
    };
  }, [el, hide]);

  const describedBy = (sessionId: string) =>
    shown?.session.id === sessionId ? id : undefined;

  let card: ReactNode = null;
  if (shown) {
    const s = shown.session;
    card = createPortal(
      <div
        ref={cardRef}
        id={id}
        className="recap-card"
        role="tooltip"
        style={{
          left: shown.left,
          top: shown.top,
          maxWidth: `calc(100vw - ${shown.left}px - ${EDGE}px)`,
        }}
      >
        <p className="rc-title">
          {shown.project !== undefined
            ? t("railSession", { project: shown.project, title: s.title })
            : s.title}
        </p>
        {s.recap && <p className="rc-text">{s.recap}</p>}
        {s.recapAt && (
          <p className="rc-meta">
            {t("recapUpdated", {
              ns: "shell",
              at: formatDateTime(new Date(s.recapAt)),
            })}
          </p>
        )}
      </div>,
      document.body,
    );
  }
  return { show, hide, describedBy, card };
}
