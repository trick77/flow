import { useCallback, useEffect, useRef } from "react";
import { createPortal } from "react-dom";
import { useTranslation } from "react-i18next";

import { SIDEBAR_ID } from "../shell/drawer";
import { Icon } from "../shell/Icon";
import type { Notice } from "./useSessionActions";

// Toast is the notice after a row's action, floating over the app (bottom
// right; on narrow screens at the top, over the drawer) rather than in the
// sidebar, so the rail shows it too. The action's icon in a tile, a title
// line (what was done, or that it failed) and the full text below it (the
// session's title, or why it failed), wrapped, never cut; its Undo while the
// action can be taken back. Escape or the close button dismisses it; an
// error, which stays until dismissed, Escape from anywhere. Each showing
// (notice.seq) enters anew: the animation replays, an error is announced
// again.
//
// Focus in the toast as it leaves is not dropped on the page's body: it
// goes to the next toast's close button, or to the sidebar's first row when
// none follows.

// root is the toast around a control inside it.
const root = (el: HTMLElement) => el.closest<HTMLElement>(".sb-toast");

export function Toast({
  notice,
  onDismiss,
}: {
  notice: Notice | null;
  onDismiss: () => void;
}) {
  const { t } = useTranslation("sidebar");
  const error = notice?.error === true;
  // Focus was in the toast that went; the next showing takes it.
  const inside = useRef(false);

  // leaving notes whether focus is in the toast, then acts.
  const leaving = (box: HTMLElement | null, then: () => void) => {
    inside.current = box?.contains(document.activeElement) === true;
    then();
  };

  // track notes, as a showing's toast leaves the page (dismissed, ended,
  // replaced by the next showing), whether focus was in it.
  const track = useCallback((box: HTMLDivElement | null) => {
    if (box === null) return;
    return () => {
      inside.current = box.contains(document.activeElement);
    };
  }, []);

  const showing = notice === null ? null : (notice.seq ?? 0);
  useEffect(() => {
    if (!inside.current) return;
    inside.current = false;
    const to =
      showing === null
        ? document.querySelector<HTMLElement>(
            `#${SIDEBAR_ID} nav.sb-list .srow`,
          )
        : document.querySelector<HTMLElement>(".sb-toast .close");
    to?.focus();
  }, [showing]);

  // An error notice goes on Escape wherever focus is. The event goes on:
  // a drawer or dialog open at the same time closes too. An Escape another
  // handler took (a drawer, dialog or menu prevents its default) leaves the
  // error up; the next one dismisses it. Composing or a held key does
  // nothing; Escape inside the toast is its own handler's.
  useEffect(() => {
    if (!error) return;
    const onKey = (e: KeyboardEvent) => {
      if (e.key !== "Escape" || e.defaultPrevented) return;
      if (e.isComposing || e.repeat) return;
      if (e.target instanceof Element && e.target.closest(".sb-toast")) return;
      onDismiss();
    };
    document.addEventListener("keydown", onKey);
    return () => document.removeEventListener("keydown", onKey);
  }, [error, onDismiss]);

  if (!notice) return null;
  const undo = notice.undo;
  return createPortal(
    <div
      key={notice.seq ?? 0}
      ref={track}
      className={notice.error ? "sb-toast is-error" : "sb-toast"}
      role={notice.error ? "alert" : "status"}
      onKeyDown={(e) => {
        if (e.key !== "Escape") return;
        e.stopPropagation();
        leaving(e.currentTarget, onDismiss);
      }}
    >
      <div className="tile">
        <Icon name={notice.icon} />
      </div>
      <div className="text">
        <div className="tt">{notice.title}</div>
        {notice.body !== "" && <div className="tx">{notice.body}</div>}
        {undo && (
          <div className="acts">
            <button
              type="button"
              className="undo"
              onClick={(e) => leaving(root(e.currentTarget), undo)}
            >
              {t("undo")}
            </button>
          </div>
        )}
      </div>
      <button
        type="button"
        className="close"
        aria-label={t("dismiss")}
        title={t("dismiss")}
        onClick={(e) => leaving(root(e.currentTarget), onDismiss)}
      >
        <Icon name="x" />
      </button>
    </div>,
    document.body,
  );
}
