import {
  useEffect,
  useLayoutEffect,
  useRef,
  type KeyboardEvent as ReactKeyboardEvent,
  type RefObject,
} from "react";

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

// useFloatingClose closes a floating panel: a mousedown outside wrap, or
// Escape, which puts the focus back on the button. It returns wrap's
// onKeyDown: Escape pressed inside closes only the panel. wrap, button and
// setOpen are stable (refs, a state setter).
export function useFloatingClose(
  wrap: RefObject<HTMLElement | null>,
  button: RefObject<HTMLElement | null>,
  floating: boolean,
  setOpen: (open: boolean) => void,
): (e: ReactKeyboardEvent) => void {
  useEffect(() => {
    if (!floating) return;
    const onDown = (e: MouseEvent) => {
      if (!wrap.current?.contains(e.target as Node)) setOpen(false);
    };
    document.addEventListener("mousedown", onDown);
    return () => document.removeEventListener("mousedown", onDown);
  }, [floating, wrap, setOpen]);
  const close = () => {
    setOpen(false);
    button.current?.focus();
  };
  useEscapeClose(wrap, floating ? close : undefined);
  return (e) => {
    if (!floating || e.key !== "Escape") return;
    e.preventDefault();
    e.stopPropagation();
    close();
  };
}
