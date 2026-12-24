import { useEffect, useLayoutEffect, useRef, type RefObject } from "react";

import { UNSEEN } from "../composer/useShiftTabToggle";
import { isComposingKey } from "./composingKey";

// onScreen: the element is rendered, in a view the owner sees. A hidden view
// stays mounted with its popups, and CSS alone hides some.
export function onScreen(el: Element): boolean {
  if (el.closest(UNSEEN)) return false;
  // jsdom has no checkVisibility.
  return typeof el.checkVisibility !== "function" || el.checkVisibility();
}

// useEscapeClose closes a popup on Escape wherever the focus is: a click on
// its text, and in Safari one on its button, leaves the focus on body, out of
// reach of the popup's own onKeyDown. A key another handler took is left to
// it. close is undefined while the popup is closed.
export function useEscapeClose(
  root: RefObject<HTMLElement | null>,
  close: (() => void) | undefined,
) {
  const latest = useRef(close);
  useLayoutEffect(() => {
    latest.current = close;
  });
  const open = close !== undefined;
  useEffect(() => {
    if (!open) return;
    const onKey = (e: KeyboardEvent) => {
      if (e.key !== "Escape" || e.defaultPrevented || e.repeat) return;
      if (isComposingKey(e)) return;
      if (!root.current || !onScreen(root.current)) return;
      e.preventDefault();
      latest.current?.();
    };
    document.addEventListener("keydown", onKey);
    return () => document.removeEventListener("keydown", onKey);
  }, [open, root]);
}
