import {
  useEffect,
  useId,
  useLayoutEffect,
  useRef,
  useState,
  type KeyboardEvent,
  type ReactNode,
} from "react";
import { createPortal } from "react-dom";
import { useTranslation } from "react-i18next";

import { previewImageUrl } from "../api";
import { formatNumber } from "../i18n/format";
import { Icon } from "../shell/Icon";
import { onScreen } from "../shell/useEscapeClose";
import { useModal } from "../shell/useModal";
import { useOpenPreview } from "./useOpenPreview";
import "./preview.css";

// ViewerImage is an image of the session's directory: to its path, label its
// filename, title what the agent called it.
export interface ViewerImage {
  to: string;
  title?: string;
  label: string;
}

// PreviewImage loads one image of the session, missing in its place when it
// does not load. An <img> asks only once: another epoch (the sandbox turned
// warm) asks again for one that has not loaded. One still on its way is asked
// for anew too: its answer can come from before the sandbox ran.
function PreviewImage({
  sessionId,
  to,
  epoch,
  alt,
  lazy = false,
  missing,
}: {
  sessionId: string;
  to: string;
  epoch: number;
  alt: string;
  lazy?: boolean;
  missing: ReactNode;
}) {
  const [asked, setAsked] = useState(epoch);
  const [state, setState] = useState<"loading" | "loaded" | "failed">(
    "loading",
  );
  if (epoch !== asked && state !== "loaded") {
    setAsked(epoch);
    setState("loading");
  }
  if (state === "failed") return missing;
  return (
    <img
      key={asked}
      src={previewImageUrl(sessionId, to)}
      alt={alt}
      loading={lazy ? "lazy" : undefined}
      decoding="async"
      onLoad={() => setState("loaded")}
      onError={() => setState("failed")}
    />
  );
}

// ImageMissing stands where an image did not load; children: what more there
// is room for.
function ImageMissing({ children }: { children?: ReactNode }) {
  const { t } = useTranslation("preview");
  return (
    <span className="pv-miss">
      <Icon name="image" />
      {children}
      <span className="pv-miss-t">{t("imageFailed")}</span>
    </span>
  );
}

// ImageTile is an image as a thumbnail over its title and filename, the
// filename alone without a title. more: the images not shown, this one
// among them, counted over the thumbnail.
export function ImageTile({
  sessionId,
  image,
  epoch,
  more = 0,
  role,
  onOpen,
}: {
  sessionId: string;
  image: ViewerImage;
  epoch: number;
  more?: number;
  // role: as an entry of a menu, its arrow keys reach it.
  role?: "menuitem";
  // onOpen gets the tile, for the viewer to give the focus back to.
  onOpen: (tile: HTMLButtonElement) => void;
}) {
  const { t } = useTranslation("preview");
  const { to, title, label } = image;
  return (
    <button
      type="button"
      className="pv-th"
      role={role}
      title={to}
      aria-label={
        more > 0
          ? t("moreImages", { count: more, n: formatNumber(more) })
          : undefined
      }
      onClick={(e) => onOpen(e.currentTarget)}
    >
      <span className="pv-th-img">
        <PreviewImage
          key={`${sessionId}:${to}`}
          sessionId={sessionId}
          to={to}
          epoch={epoch}
          alt=""
          lazy
          missing={<ImageMissing />}
        />
        {more > 0 && (
          <span className="pv-th-more">
            {t("moreCount", { n: formatNumber(more) })}
          </span>
        )}
      </span>
      {title === undefined ? (
        <span className="pv-th-cap mono">{label}</span>
      ) : (
        <>
          <span className="pv-th-cap">{title}</span>
          <span className="pv-th-file mono">{label}</span>
        </>
      )}
    </button>
  );
}

// ImageViewer shows the images it was opened with one at a time, over the
// page. The arrow keys and the buttons step through them, stopping at the
// ends; Escape, the close button and a click beside the image close it.
export function ImageViewer({
  sessionId,
  images,
  start,
  epoch,
  view,
  onClose,
  onGone,
}: {
  sessionId: string;
  images: readonly ViewerImage[];
  start: number;
  epoch: number;
  // view: the session view it was opened in; onGone: that left the screen.
  view: Element | null;
  onClose: () => void;
  onGone: () => void;
}) {
  const { t } = useTranslation("preview");
  const name = useId();
  const { dialog, first, onKeyDown, scrim } = useModal(onClose);
  const preview = useOpenPreview(sessionId);
  const [index, setIndex] = useState(start);
  // The view stays mounted while a page shows over it (the browser's back):
  // the viewer, outside it, has to go by itself. Hiding renders the provider
  // again, and this with it.
  useEffect(() => {
    if (view && !onScreen(view)) onGone();
  });
  const last = images.length - 1;
  const step = (by: number) =>
    setIndex((i) => Math.min(last, Math.max(0, i + by)));

  // A button disabled under the focus hears no more keys: the other one
  // takes it.
  const prev = useRef<HTMLButtonElement>(null);
  const next = useRef<HTMLButtonElement>(null);
  useLayoutEffect(() => {
    const at = document.activeElement;
    if (at === prev.current && index === 0) next.current?.focus();
    if (at === next.current && index === last) prev.current?.focus();
  }, [index, last]);

  const onKeys = (e: KeyboardEvent) => {
    const arrow = e.key === "ArrowLeft" || e.key === "ArrowRight";
    // With a modifier it is the browser's (Alt+Left: back).
    if (!arrow || e.altKey || e.ctrlKey || e.metaKey || e.shiftKey) {
      onKeyDown(e);
      return;
    }
    e.preventDefault();
    e.stopPropagation();
    step(e.key === "ArrowLeft" ? -1 : 1);
  };

  const { to, title, label } = images[index];
  const several = last > 0;
  const open = () => void preview.open(0, to);
  const names = (
    <>
      <span className={title === undefined ? "pv-vw-cap mono" : "pv-vw-cap"}>
        {title ?? label}
      </span>
      {title !== undefined && <span className="pv-vw-file mono">{label}</span>}
    </>
  );
  return createPortal(
    <div className="pv-vw-scrim" {...scrim}>
      <div
        ref={dialog}
        className="pv-vw"
        tabIndex={-1}
        role="dialog"
        aria-modal="true"
        aria-labelledby={name}
        onKeyDown={onKeys}
      >
        <div className="pv-vw-bar">
          <div className="pv-vw-names" id={name} aria-live="polite">
            {names}
          </div>
          {several && (
            <span className="pv-vw-n">
              {t("viewerCount", {
                n: formatNumber(index + 1),
                total: formatNumber(images.length),
              })}
            </span>
          )}
          <button type="button" className="btn sm" onClick={open}>
            <Icon name="external" />
            {t("open")}
          </button>
          <button
            ref={first}
            type="button"
            className="icon-btn"
            aria-label={t("viewerClose")}
            title={t("viewerClose")}
            onClick={onClose}
          >
            <Icon name="x" />
          </button>
        </div>
        <div className="pv-vw-stage">
          {several && (
            <button
              ref={prev}
              type="button"
              className="pv-vw-nav"
              aria-label={t("viewerPrevious")}
              title={t("viewerPrevious")}
              disabled={index === 0}
              onClick={() => step(-1)}
            >
              <span className="chev" aria-hidden="true" />
            </button>
          )}
          <div className="pv-vw-img">
            {/* Keyed by its place: paging back to it asks for it again. */}
            <PreviewImage
              key={index}
              sessionId={sessionId}
              to={to}
              epoch={epoch}
              alt={title ?? label}
              missing={
                <div className="pv-vw-miss">
                  <ImageMissing>{names}</ImageMissing>
                  <button type="button" className="btn sm" onClick={open}>
                    <Icon name="external" />
                    {t("open")}
                  </button>
                </div>
              }
            />
          </div>
          {several && (
            <button
              ref={next}
              type="button"
              className="pv-vw-nav next"
              aria-label={t("viewerNext")}
              title={t("viewerNext")}
              disabled={index === last}
              onClick={() => step(1)}
            >
              <span className="chev" aria-hidden="true" />
            </button>
          )}
        </div>
        {several && <p className="pv-vw-keys">{t("viewerKeys")}</p>}
      </div>
    </div>,
    document.body,
  );
}
