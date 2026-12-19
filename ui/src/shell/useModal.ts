import {
  useEffect,
  useRef,
  type KeyboardEvent as ReactKeyboardEvent,
  type MouseEvent,
  type PointerEvent,
} from "react";

import { isComposingKey } from "./composingKey";

type Key = KeyboardEvent | ReactKeyboardEvent;

const FOCUSABLE =
  "a[href], button:not(:disabled), input:not(:disabled), textarea:not(:disabled), select:not(:disabled), [tabindex]";

// focusables is what Tab stops at in root: no unchecked radio or inactive tab
// (tabindex -1, the arrow keys reach it), nothing inert or hidden.
export function focusables(root: HTMLElement): HTMLElement[] {
  return [...root.querySelectorAll<HTMLElement>(FOCUSABLE)].filter(
    (el) =>
      el.getAttribute("tabindex") !== "-1" &&
      el.closest("[inert]") === null &&
      // jsdom has no checkVisibility.
      el.checkVisibility?.({ visibilityProperty: true }) !== false,
  );
}

// trapTab keeps Tab going round root, from outside it into it. Not left to
// the browser between the ends: Safari's Tab passes over buttons and so out
// of the dialog.
export function trapTab(e: Key, root: HTMLElement | null): void {
  const all = root ? focusables(root) : [];
  if (all.length === 0) return;
  const active = document.activeElement;
  const at = all.indexOf(active as HTMLElement);
  const next = e.shiftKey ? (at < 0 ? all.length : at) - 1 : at + 1;
  if (at >= 0 && all[next]) {
    // A popup inside closes on Tab, its items with it: the browser goes on
    // from where it was.
    const popup = active?.closest('[role="menu"], [role="dialog"]');
    if (popup && popup !== root) return;
  }
  e.preventDefault();
  (all[next] ?? all[e.shiftKey ? all.length - 1 : 0]).focus();
}

// useModal is a modal dialog over a scrim: focus goes to first on open and
// back to where it was on close, Tab stays inside, Escape and a click on the
// scrim call onClose. dialog, onKeyDown and tabIndex={-1} (a click on plain
// text then keeps the focus inside) go on the dialog, scrim on the element
// around it.
export function useModal<
  D extends HTMLElement = HTMLDivElement,
  F extends HTMLElement = HTMLButtonElement,
>(onClose: () => void) {
  const dialog = useRef<D>(null);
  const first = useRef<F>(null);

  useEffect(() => {
    const root = dialog.current;
    const before = document.activeElement;
    first.current?.focus();
    return () => {
      // The owner may have put the focus somewhere on closing.
      const at = document.activeElement;
      if (at && at !== document.body && !root?.contains(at)) return;
      if (before instanceof HTMLElement && before.isConnected) before.focus();
    };
  }, []);

  // A menu or popup inside takes its Escape first and stops it.
  const onKeyDown = (e: Key) => {
    if (e.key === "Tab" && !e.defaultPrevented) trapTab(e, dialog.current);
    if (e.key !== "Escape" || isComposingKey(e)) return;
    e.preventDefault();
    e.stopPropagation();
    onClose();
  };

  // The focus may be outside (its button went, something behind took it):
  // the keys are heard on the document then, before anything behind hears
  // them. Those of another modal or of a notice are theirs.
  useEffect(() => {
    const onDocKey = (e: KeyboardEvent) => {
      const at = e.target;
      if (e.defaultPrevented) return;
      if (at instanceof Element && at.closest('[aria-modal="true"], .sb-toast'))
        return;
      onKeyDown(e);
    };
    document.addEventListener("keydown", onDocKey, true);
    return () => document.removeEventListener("keydown", onDocKey, true);
  });

  // Whether the press began and the release ended on the scrim itself.
  const pressed = useRef(false);
  const released = useRef(false);
  const scrim = {
    // The press must not take the focus out of the dialog.
    onMouseDown: (e: MouseEvent) => {
      if (e.target === e.currentTarget) e.preventDefault();
    },
    onPointerDown: (e: PointerEvent) => {
      pressed.current = e.target === e.currentTarget;
    },
    onPointerUp: (e: PointerEvent) => {
      released.current = e.target === e.currentTarget;
    },
    // On the click, not the press: closed on the press the scrim is gone
    // before a tap's click, which then lands on what is behind it. A text
    // selection dragged out of the dialog, or a press released in it, clicks
    // the scrim too (the ends' common ancestor) and must not close it.
    onClick: (e: MouseEvent) => {
      const close =
        e.target === e.currentTarget && pressed.current && released.current;
      pressed.current = false;
      released.current = false;
      if (close) onClose();
    },
  };

  return { dialog, first, onKeyDown, scrim };
}
