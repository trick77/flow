import {
  useCallback,
  useEffect,
  useLayoutEffect,
  useMemo,
  useRef,
} from "react";
import { createPortal } from "react-dom";
import { useTranslation } from "react-i18next";

import { SIDEBAR_ID } from "../shell/drawer";
import { Icon } from "../shell/Icon";
import { clear, show, useNotices, type Notice, type NoticeView } from "./store";

import "./notify.css";

// Notifications is the stack of notices floating over the app (bottom
// right; on narrow screens at the top, over the drawer), newest at the
// bottom, at most MAX at once: older ones wait until room frees up. Each
// toast: the icon in a tile, a title line (what was done, or that it
// failed) and the full text below it, wrapped, never cut; its Undo while
// the action can be taken back, then its other actions. Escape, the close
// button or a click anywhere but its actions dismisses it; the newest error, which stays until
// dismissed, goes on Escape from anywhere. Each showing (notice.seq)
// enters anew: the animation replays, an error is announced again.
//
// Focus in a toast as it leaves is not dropped on the page's body: it goes
// to the close button of the toast that took its place, else of the newest
// toast, or to the sidebar's first row when none is left.

const MAX = 3;

// shown is the part of the stack on screen: at most MAX, the oldest without
// an Undo waiting first. An Undo is never hidden while it can be taken
// (only more than MAX of them cut the oldest).
function shown(all: NoticeView[]): NoticeView[] {
  let cut = all.length - MAX;
  if (cut <= 0) return all;
  const kept = all.filter((v) => {
    if (cut === 0 || v.notice.undo !== undefined) return true;
    cut -= 1;
    return false;
  });
  return kept.slice(-MAX);
}

// root is the toast around a control inside it.
const root = (el: HTMLElement) => el.closest<HTMLElement>(".sb-toast");

// onControl is whether target is a button of a toast, or the row around an
// Undo: closing an archive's notice sends it, so a tap that just misses the
// Undo must not close.
const onControl = (target: EventTarget) =>
  target instanceof Element && target.closest("button, .has-undo") !== null;

// Channel is a slot fed from a component's state (a row's actions): it
// renders in the same commit as the state that made it, so the code that
// acted can put focus on its Undo at once; the store gets it too, which
// keeps its place among the other notices. The channel keeps its own time:
// the slot has none. onDismiss may be a new function each render.
export interface Channel {
  id: string;
  notice: Notice | null;
  onDismiss: () => void;
}

export function Notifications({ channel }: { channel?: Channel } = {}) {
  const stored = useNotices();
  const all = useChannel(stored, channel);
  const visible = shown(all);
  // The toast that went with focus inside; the next render places focus.
  const inside = useRef<string | null>(null);

  // note records that the toast id leaves with focus in box; had: focus
  // was in it until the press that closes it.
  const note = useCallback(
    (id: string, box: HTMLElement | null, had = false) => {
      if (had || box?.contains(document.activeElement)) inside.current = id;
    },
    [],
  );

  const keys = visible.map((v) => `${v.id}:${v.notice.seq ?? 0}`).join(" ");
  useEffect(() => {
    const id = inside.current;
    if (id === null) return;
    inside.current = null;
    const toasts = [
      ...document.querySelectorAll<HTMLElement>(".notify-stack .sb-toast"),
    ];
    const box =
      toasts.find((t) => t.dataset.notice === id) ??
      toasts[toasts.length - 1] ??
      null;
    const to =
      box === null
        ? document.querySelector<HTMLElement>(
            `#${SIDEBAR_ID} nav.sb-list .srow`,
          )
        : box.querySelector<HTMLElement>(".close");
    to?.focus();
  }, [keys]);

  // The newest error goes on Escape wherever focus is. The event goes on:
  // a drawer or dialog open at the same time closes too. An Escape another
  // handler took (a drawer, dialog or menu prevents its default) leaves the
  // error up; the next one dismisses it. Composing or a held key does
  // nothing; Escape inside a toast is its own handler's.
  const newestError = [...visible]
    .reverse()
    .find((v) => v.notice.error === true);
  const dismissError = newestError?.dismiss;
  useEffect(() => {
    if (dismissError === undefined) return;
    const onKey = (e: KeyboardEvent) => {
      if (e.key !== "Escape" || e.defaultPrevented) return;
      if (e.isComposing || e.repeat) return;
      if (e.target instanceof Element && e.target.closest(".sb-toast")) return;
      dismissError();
    };
    document.addEventListener("keydown", onKey);
    return () => document.removeEventListener("keydown", onKey);
  }, [dismissError]);

  if (visible.length === 0) return null;
  return createPortal(
    <div className="notify-stack">
      {visible.map((v) => (
        <Toast key={`${v.id}:${v.notice.seq ?? 0}`} view={v} note={note} />
      ))}
    </div>,
    document.body,
  );
}

// useChannel lays the channel's current notice over the stored stack and
// feeds the store with it.
function useChannel(stored: NoticeView[], channel?: Channel): NoticeView[] {
  const id = channel?.id ?? null;
  const notice = channel?.notice ?? null;
  const dismiss = channel?.onDismiss;
  // The store's copy reaches the latest onDismiss through a ref.
  const latest = useRef(dismiss);
  useLayoutEffect(() => {
    latest.current = dismiss;
  });

  useLayoutEffect(() => {
    if (id === null) return;
    if (notice) {
      show(id, notice, { ms: null, onDismiss: () => latest.current?.() });
    } else {
      clear(id);
    }
  }, [id, notice]);
  useEffect(() => {
    if (id === null) return;
    return () => clear(id);
  }, [id]);

  const view = useMemo(
    () =>
      id === null || notice === null || dismiss === undefined
        ? null
        : { id, notice, dismiss },
    [id, notice, dismiss],
  );
  if (id === null) return stored;
  if (view === null) return stored.filter((v) => v.id !== id);
  return stored.some((v) => v.id === id)
    ? stored.map((v) => (v.id === id ? view : v))
    : [...stored, view];
}

function Toast({
  view,
  note,
}: {
  view: NoticeView;
  note: (id: string, box: HTMLElement | null, had?: boolean) => void;
}) {
  const { t } = useTranslation("notify");
  const { id, notice, dismiss } = view;

  // The mouse press a click on the toast ends: whether it began on a control,
  // and whether focus was in the toast (the press itself blurs it).
  const press = useRef({ control: false, focused: false });

  // leaving notes whether focus is in the toast, then acts.
  const leaving = (box: HTMLElement | null, then: () => void) => {
    note(id, box);
    then();
  };

  // track notes, as this showing leaves the page (dismissed, ended,
  // replaced by the next showing), whether focus was in it.
  const track = useCallback(
    (box: HTMLDivElement | null) => {
      if (box === null) return;
      return () => note(id, box);
    },
    [id, note],
  );

  const undo = notice.undo;
  const actions = notice.actions ?? [];
  return (
    <div
      ref={track}
      data-notice={id}
      className={notice.error ? "sb-toast is-error" : "sb-toast"}
      role={notice.error ? "alert" : "status"}
      onKeyDown={(e) => {
        if (e.key !== "Escape") return;
        e.stopPropagation();
        leaving(e.currentTarget, dismiss);
      }}
      onMouseDown={(e) => {
        press.current = {
          control: onControl(e.target),
          focused: e.currentTarget.contains(document.activeElement),
        };
      }}
      onClick={(e) => {
        const { control, focused } = press.current;
        press.current = { control: false, focused: false };
        // The buttons act for themselves. A press on one let go beside it
        // was called off: its click lands on what holds both.
        if (control || onControl(e.target)) return;
        // A double click's second half hits the toast that took the closed
        // one's place.
        if (e.detail > 1) return;
        // A drag that marked text to copy ends in a click too.
        const marked = window.getSelection();
        if (
          marked !== null &&
          !marked.isCollapsed &&
          (e.currentTarget.contains(marked.anchorNode) ||
            e.currentTarget.contains(marked.focusNode))
        )
          return;
        note(id, e.currentTarget, focused);
        dismiss();
      }}
    >
      <div className="tile">
        <Icon name={notice.icon} />
      </div>
      <div className="text">
        <div className="tt">{notice.title}</div>
        {notice.body !== "" && <div className="tx">{notice.body}</div>}
        {(undo || actions.length > 0) && (
          <div className={undo ? "acts has-undo" : "acts"}>
            {undo && (
              <button
                type="button"
                className="undo"
                onClick={(e) => leaving(root(e.currentTarget), undo)}
              >
                {t("undo")}
              </button>
            )}
            {actions.map((a, i) => (
              <button
                key={i}
                type="button"
                className="act"
                onClick={(e) => leaving(root(e.currentTarget), a.run)}
              >
                {a.label}
              </button>
            ))}
          </div>
        )}
      </div>
      <button
        type="button"
        className="close"
        aria-label={t("dismiss")}
        title={t("dismiss")}
        onClick={(e) => leaving(root(e.currentTarget), dismiss)}
      >
        <Icon name="x" />
      </button>
    </div>
  );
}
