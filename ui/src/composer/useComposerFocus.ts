import {
  useCallback,
  useEffect,
  useRef,
  useState,
  type RefCallback,
  type RefObject,
} from "react";

// Touch devices: a focused box opens the on-screen keyboard over half the
// conversation.
const TOUCH = "(pointer: coarse)";

// Focus held by something the owner works in: a dialog, a menu, another field.
const HOLDS =
  '[role="dialog"], [role="menu"], [aria-modal="true"], input, textarea, select, [contenteditable="true"]';

// useComposerBox is the composer's box for useComposerFocus: the ref to read
// it by, the ref to hand to the textarea, and whether it is there. A box
// often comes after its view (a catalog still loading): the focus waits for
// it.
export function useComposerBox(): [
  RefObject<HTMLTextAreaElement | null>,
  RefCallback<HTMLTextAreaElement>,
  boolean,
] {
  const input = useRef<HTMLTextAreaElement | null>(null);
  const [there, setThere] = useState(false);
  const set = useCallback((el: HTMLTextAreaElement | null) => {
    input.current = el;
    setThere(el !== null);
  }, []);
  return [input, set, there];
}

// useComposerFocus puts the focus in the composer's box when `at` becomes a
// value (at mount too) and leaves it alone while `at` is undefined. Not on
// touch devices, and not while a dialog, a menu or another field holds the
// focus. The view's place is the timeline's to decide: the focus scrolls
// nothing. opener: what held the focus when the view was asked for; while it
// is set, the focus moved to anything else since stays there.
export function useComposerFocus(
  input: RefObject<HTMLTextAreaElement | null>,
  at: string | undefined,
  opener?: RefObject<Element | null>,
): void {
  useEffect(() => {
    if (at === undefined) return;
    const box = input.current;
    if (!box) return;
    if (
      typeof window.matchMedia === "function" &&
      window.matchMedia(TOUCH).matches
    )
      return;
    const active = document.activeElement;
    if (active === box) return;
    // A field of a view just hidden or left still counts as the active
    // element: it holds nothing.
    if (active && !active.closest("[hidden], [inert]")) {
      if (active.closest(HOLDS)) return;
      const from = opener?.current;
      if (from && active !== from && active !== document.body) return;
    }
    box.focus({ preventScroll: true });
  }, [input, at, opener]);
}
