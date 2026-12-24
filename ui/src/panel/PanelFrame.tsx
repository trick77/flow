import {
  useEffect,
  useLayoutEffect,
  useRef,
  useState,
  type CSSProperties,
  type KeyboardEvent,
  type PointerEvent,
  type ReactNode,
} from "react";
import { useTranslation } from "react-i18next";

import { Icon } from "../shell/Icon";
import { useEscapeClose } from "../shell/useEscapeClose";
import { readStored, STORAGE_KEYS, writeStored } from "../shell/storage";
import { clampWidth, PANEL_MIN, panelMax } from "./diff";
import "./panel.css";

export const PANEL_ID = "review-panel";

// ResizeHandle is the panel's left edge: drag it, or focus it and use Left
// (wider), Right (narrower), Home and End.
function ResizeHandle({
  width,
  max,
  onWidth,
  onDone,
}: {
  width: number;
  max: number;
  onWidth: (w: number) => void;
  onDone: (w: number) => void;
}) {
  const { t } = useTranslation("panel");
  const drag = useRef<{ x: number; w: number; last: number } | null>(null);
  const down = (e: PointerEvent<HTMLDivElement>) => {
    if (e.button !== 0) return;
    e.preventDefault();
    drag.current = { x: e.clientX, w: width, last: width };
    e.currentTarget.setPointerCapture?.(e.pointerId);
  };
  const move = (e: PointerEvent<HTMLDivElement>) => {
    const d = drag.current;
    if (!d) return;
    d.last = d.w + (d.x - e.clientX);
    onWidth(d.last);
  };
  const up = () => {
    const d = drag.current;
    drag.current = null;
    if (d) onDone(d.last);
  };
  const key = (e: KeyboardEvent<HTMLDivElement>) => {
    const next =
      e.key === "ArrowLeft"
        ? width + 16
        : e.key === "ArrowRight"
          ? width - 16
          : e.key === "Home"
            ? PANEL_MIN
            : e.key === "End"
              ? max
              : null;
    if (next === null) return;
    e.preventDefault();
    onDone(next);
  };
  return (
    <div
      className="rp-resize"
      role="separator"
      aria-orientation="vertical"
      aria-label={t("resize")}
      aria-controls={PANEL_ID}
      aria-valuemin={PANEL_MIN}
      aria-valuemax={max}
      aria-valuenow={width}
      tabIndex={0}
      onPointerDown={down}
      onPointerMove={move}
      onPointerUp={up}
      onPointerCancel={up}
      onKeyDown={key}
    />
  );
}

// PanelFrame is the right panel around its view (diff or plan): the title,
// the view's header actions, the close button. Its width is the owner's
// (remembered in this browser, one for every view); on narrow screens it
// covers the session (CSS), and while it overlays (overlay) it takes focus
// and Escape closes it.
export function PanelFrame({
  label,
  title,
  actions,
  onClose,
  overlay = false,
  narrow = false,
  children,
}: {
  label: string;
  title: string;
  actions?: ReactNode;
  onClose: () => void;
  overlay?: boolean;
  narrow?: boolean;
  children: ReactNode;
}) {
  const { t } = useTranslation("panel");
  const panel = useRef<HTMLElement>(null);
  const closeBtn = useRef<HTMLButtonElement>(null);

  // The centre's width bounds the panel's.
  const [room, setRoom] = useState(() => window.innerWidth);
  useLayoutEffect(() => {
    const measure = () =>
      setRoom(panel.current?.parentElement?.clientWidth || window.innerWidth);
    measure();
    window.addEventListener("resize", measure);
    return () => window.removeEventListener("resize", measure);
  }, []);
  const [stored, setStored] = useState(() =>
    readStored(STORAGE_KEYS.panelWidth),
  );
  const [dragging, setDragging] = useState<number | null>(null);
  const width = clampWidth(dragging ?? stored, room);
  const setDone = (w: number) => {
    const v = String(clampWidth(w, room));
    setDragging(null);
    setStored(v);
    writeStored(STORAGE_KEYS.panelWidth, v);
  };

  useEffect(() => {
    if (overlay) closeBtn.current?.focus();
  }, [overlay]);

  useEscapeClose(panel, overlay ? onClose : undefined);
  const onKeyDown = (e: KeyboardEvent<HTMLElement>) => {
    if (overlay && e.key === "Escape") {
      e.preventDefault();
      e.stopPropagation();
      onClose();
    }
  };

  const style = { "--panel-w": `${width}px` } as CSSProperties;
  return (
    <aside
      ref={panel}
      id={PANEL_ID}
      className="rpanel"
      aria-label={label}
      style={style}
      onKeyDown={onKeyDown}
    >
      {!narrow && (
        <ResizeHandle
          width={width}
          max={panelMax(room)}
          onWidth={(w) => setDragging(w)}
          onDone={setDone}
        />
      )}
      <div className="rp-h">
        <h2 className="rp-title">{title}</h2>
        <span className="hdr-spacer" />
        {actions}
        <button
          ref={closeBtn}
          type="button"
          className="icon-btn"
          aria-label={t("close")}
          title={t("close")}
          onClick={onClose}
        >
          <Icon name="x" />
        </button>
      </div>
      <div className="rp-body">{children}</div>
    </aside>
  );
}
