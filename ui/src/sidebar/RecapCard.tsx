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
import { useSessionTitle } from "../shell/sessionTitle";

// How long the pointer (or the focus) rests on a row before its card shows.
export const RECAP_CARD_DELAY = 500;

// The card keeps this far inside the viewport, and this far beside the
// sidebar.
const EDGE = 8;
const GAP = 6;

// The session, not its summary: the card renders the current one from the
// list.
interface Shown {
  id: string;
  project?: string;
  el: HTMLElement;
  left: number;
  top: number;
}

// The session the timer runs for or the card shows (a second show for it,
// focus after mouseenter, changes nothing), its project, and the card once
// it is placed.
interface State {
  armed: string | null;
  project?: string;
  shown: Shown | null;
}

const EMPTY: State = { armed: null, shown: null };

// useRecapCard is the sidebar's one hover card: show(session, el) arms it for
// a row or rail tile, hide() drops it. The card appears after
// RECAP_CARD_DELAY at rest beside the sidebar and goes with the pointer, on
// Escape, on a scroll that moves the row, on a press, and when the row or its
// session leaves the list. Without project (a full row, which shows the title
// already) it shows only while the session has a recap. A portal on the body:
// the sidebar and .app clip their overflow.
export function useRecapCard(
  enabled: boolean,
  sessions: readonly SessionSummary[],
): {
  show: (session: SessionSummary, el: HTMLElement, project?: string) => void;
  hide: () => void;
  // describedBy: the card's id while it shows this session, for the row's
  // aria-describedby.
  describedBy: (sessionId: string) => string | undefined;
  card: ReactNode;
} {
  const { t } = useTranslation("sidebar");
  const titleOf = useSessionTitle();
  const id = useId();
  const [state, setState] = useState<State>(EMPTY);
  const { armed, shown } = state;
  const timer = useRef<number | undefined>(undefined);
  const cardRef = useRef<HTMLDivElement>(null);

  const clear = useCallback(() => {
    window.clearTimeout(timer.current);
    timer.current = undefined;
  }, []);

  const hide = useCallback(() => {
    clear();
    setState(EMPTY);
  }, [clear]);

  const show = useCallback(
    (session: SessionSummary, el: HTMLElement, project?: string) => {
      if (!enabled || armed === session.id) return;
      clear();
      setState({ armed: session.id, project, shown: null });
      timer.current = window.setTimeout(() => {
        timer.current = undefined;
        // The row left the list while the timer ran.
        if (!el.isConnected) {
          setState(EMPTY);
          return;
        }
        // Beside the sidebar, not the row: a row beside the list's
        // scrollbar ends short of the sidebar's edge.
        const side = (el.closest(".sidebar") ?? el).getBoundingClientRect();
        const top = el.getBoundingClientRect().top;
        const placed = {
          id: session.id,
          project,
          el,
          left: side.right + GAP,
          top,
        };
        setState((s) => (s.armed === session.id ? { ...s, shown: placed } : s));
      }, RECAP_CARD_DELAY);
    },
    [enabled, armed, clear],
  );

  // The current summary: a card shows what the list says now. A session gone
  // from the list, or a full row's session without a recap, shows none, and
  // is dropped for good: armed or shown, it does not come back by itself
  // when the list has it again, and a new show for it starts over.
  const live =
    armed !== null ? sessions.find((s) => s.id === armed) : undefined;
  const qualifies = !!live && (state.project !== undefined || !!live.recap);
  if (armed !== null && !qualifies) setState(EMPTY);

  // The timer goes with the armed session and with the sidebar.
  useEffect(() => {
    if (armed === null) clear();
  }, [armed, clear]);
  useEffect(() => clear, [clear]);

  const visible =
    shown && live && qualifies ? { ...shown, session: live } : null;

  // Kept inside the viewport: measured once it is laid out, before paint.
  useLayoutEffect(() => {
    const card = cardRef.current;
    if (!shown || !card) return;
    const max = window.innerHeight - card.offsetHeight - EDGE;
    card.style.top = `${Math.max(EDGE, Math.min(shown.top, max))}px`;
  });

  // Listening only while the card shows: a card the list took away leaves
  // nothing behind.
  const el = visible?.el;
  useEffect(() => {
    if (!el) return;
    const onKey = (e: KeyboardEvent) => {
      if (e.key === "Escape") hide();
    };
    // Only a scroll that moves the row: the open session's timeline scrolls
    // itself on every new output.
    const onScroll = (e: Event) => {
      if (e.target instanceof Node && e.target.contains(el)) hide();
    };
    window.addEventListener("keydown", onKey);
    window.addEventListener("scroll", onScroll, true);
    window.addEventListener("mousedown", hide);
    // The row left the list while its session stays (a fold, a cut list,
    // the rail toggled): the card goes with it.
    const gone = new MutationObserver(() => {
      if (!el.isConnected) hide();
    });
    gone.observe(document.body, { childList: true, subtree: true });
    return () => {
      window.removeEventListener("keydown", onKey);
      window.removeEventListener("scroll", onScroll, true);
      window.removeEventListener("mousedown", hide);
      gone.disconnect();
    };
  }, [el, hide]);

  const describedBy = (sessionId: string) =>
    visible?.session.id === sessionId ? id : undefined;

  let card: ReactNode = null;
  if (visible) {
    const s = visible.session;
    card = createPortal(
      <div
        ref={cardRef}
        id={id}
        className="recap-card"
        role="tooltip"
        style={{
          left: visible.left,
          top: visible.top,
          maxWidth: `calc(100vw - ${visible.left}px - ${EDGE}px)`,
        }}
      >
        <p className="rc-title">
          {visible.project !== undefined
            ? t("railSession", { project: visible.project, title: titleOf(s) })
            : titleOf(s)}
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
