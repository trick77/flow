import { useEffect, useLayoutEffect, useRef, type RefObject } from "react";

// An open popup keeps the key: Safari and Firefox leave the focus on body
// when a button that opened one is clicked.
export const POPUP =
  '[aria-modal="true"], [role="dialog"], [role="alertdialog"], [role="menu"]';

// A view whose composer the owner cannot use: under a page, left for one on
// the stage, or that one until it shows whole (App.tsx, SessionView.tsx).
// While one gives way to the other both listen.
export const UNSEEN = "[hidden], [inert], .staged, .filling";

// useShiftTabToggle lets Shift+Tab switch a composer's setting (a session's
// mode, a new session's kind: spec or build) with the focus on nothing,
// as after a click into the timeline. A focused control keeps the key for
// moving back, the composer's own field switches in its own handler, which
// runs first. Only while the composer's view is on screen (a page such as
// Settings hides it, mounted) and no popup is open; a held key switches once.
// toggle reports whether it had something to switch to; without it the key
// does what it always does.
export function useShiftTabToggle(
  root: RefObject<HTMLElement | null>,
  toggle: () => boolean,
) {
  const latest = useRef(toggle);
  // Before the browser takes the next key: a quick second press sees this
  // render's state, not the one before.
  useLayoutEffect(() => {
    latest.current = toggle;
  });
  useEffect(() => {
    const onKey = (e: KeyboardEvent) => {
      if (
        e.key !== "Tab" ||
        !e.shiftKey ||
        e.ctrlKey ||
        e.altKey ||
        e.metaKey ||
        e.isComposing ||
        e.defaultPrevented
      )
        return;
      const active = document.activeElement;
      if (active && active !== document.body) return;
      const view = root.current?.closest<HTMLElement>(".view");
      if (!view || view.closest(UNSEEN)) return;
      if (document.querySelector(POPUP)) return;
      // Held after a switch: neither flip again nor move the focus.
      if (e.repeat) e.preventDefault();
      else if (latest.current()) e.preventDefault();
    };
    window.addEventListener("keydown", onKey);
    return () => window.removeEventListener("keydown", onKey);
  }, [root]);
}
