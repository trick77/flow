import {
  useEffect,
  useId,
  useLayoutEffect,
  useRef,
  useState,
  type KeyboardEvent,
} from "react";
import { useTranslation } from "react-i18next";

import { timeOf } from "../course/model";
import { formatDateTime } from "../i18n/format";
import { WayMeta, type WayView } from "./Way";

// Recap is a session's own recap as the work order shows it. pinned: the
// sandbox is down, the timeline cannot be read, so the narrow form's panel
// starts open and stands in the page instead of floating over it. way: how
// the session was started, a line of the meta above the time.
export interface Recap {
  text?: string;
  at?: string;
  pinned?: boolean;
  way?: WayView;
}

function Meta({
  at,
  way,
  inline = false,
}: {
  at?: string;
  way?: WayView;
  inline?: boolean;
}) {
  const { t } = useTranslation("shell");
  if (!at && !way) return null;
  return (
    <div className="recap-meta">
      {way && <WayMeta view={way} inline={inline} />}
      {at && (
        <div>{t("recapUpdated", { at: formatDateTime(new Date(at)) })}</div>
      )}
    </div>
  );
}

// The lines the closed note shows: --recap-lines, .recap-text.clamp's
// line-clamp (4; 1 in a short column, 6 where the column has room); this
// where the style does not say.
const RECAP_LINES = 4;

// clamped says whether the recap's text runs past the closed note's lines:
// clamped, the paragraph's full height over the height it shows; open, its
// height over those lines. Zero height is a hidden note (a narrow pane, a
// hidden view): that says nothing, nor does a line height that is not known.
export function clamped(el: HTMLElement): boolean | undefined {
  if (el.clientHeight === 0) return undefined;
  if (el.classList.contains("clamp"))
    return el.scrollHeight > el.clientHeight + 1;
  const style = getComputedStyle(el);
  const line = parseFloat(style.lineHeight);
  if (!(line > 0)) return undefined;
  const lines =
    parseInt(style.getPropertyValue("--recap-lines")) || RECAP_LINES;
  return el.clientHeight > line * lines + 1;
}

// RecapNote is the recap on top of the column beside the stream, on a pane
// wide enough for it: four lines (six where the column grants them), "Show
// more" for the rest when there is any.
// It opens by itself when the sandbox goes down (pinned), as the narrow
// line's panel does: the stream cannot be read then.
export function RecapNote({ recap }: { recap: Recap }) {
  const { t } = useTranslation("shell");
  const pinned = recap.pinned ?? false;
  const [open, setOpen] = useState(pinned);
  const [wasPinned, setWasPinned] = useState(pinned);
  if (pinned !== wasPinned) {
    setWasPinned(pinned);
    if (pinned) setOpen(true);
  }
  // A new text closes the note again: the owner opened the old one, and a
  // new one that fits the lines it shows takes the button away with the note
  // still open. Pinned, it stays open.
  const [wasText, setWasText] = useState(recap.text);
  if (recap.text !== wasText) {
    setWasText(recap.text);
    setOpen(pinned);
  }
  const [more, setMore] = useState(false);
  const text = useRef<HTMLParagraphElement>(null);
  const textId = useId();
  // Measured again when the text, its box or the open state changes, and
  // when web fonts finish loading: a clamped paragraph keeps its height when
  // a font swap rewraps it, the ResizeObserver does not see that.
  useLayoutEffect(() => {
    const el = text.current;
    if (!el) return;
    let live = true;
    const measure = () => {
      if (!live) return;
      const c = clamped(el);
      if (c !== undefined) setMore(c);
    };
    measure();
    const ro =
      typeof ResizeObserver === "undefined"
        ? undefined
        : new ResizeObserver(measure);
    ro?.observe(el);
    const fonts = "fonts" in document ? document.fonts : undefined;
    fonts?.ready.then(measure, () => {});
    fonts?.addEventListener?.("loadingdone", measure);
    return () => {
      live = false;
      ro?.disconnect();
      fonts?.removeEventListener?.("loadingdone", measure);
    };
  }, [recap.text, open]);
  // No recap yet, a column already (the slip): the way stands alone on top.
  if (!recap.text)
    return recap.way ? (
      <div className="recap-way-only">
        <Meta way={recap.way} />
      </div>
    ) : null;
  const foot = more || recap.at || recap.way;
  return (
    <aside
      className={open ? "recap-note open" : "recap-note"}
      aria-label={t("recap")}
    >
      <span className="recap-lbl">{t("recap")}</span>
      <div className="recap-note-in">
        <p
          ref={text}
          id={textId}
          className={open ? "recap-text" : "recap-text clamp"}
        >
          {recap.text}
        </p>
      </div>
      {foot && (
        <div className="recap-foot">
          {more && (
            <button
              type="button"
              className="thought-more recap-more"
              aria-expanded={open}
              aria-controls={textId}
              onClick={() => setOpen((o) => !o)}
            >
              {open ? t("recapLess") : t("recapMore")}
              <span className="chev" aria-hidden="true" />
            </button>
          )}
          <Meta at={recap.at} way={recap.way} />
        </div>
      )}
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
          <Meta at={recap.at} way={recap.way} inline />
        </div>
      )}
    </div>
  );
}
