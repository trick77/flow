import {
  useEffect,
  useRef,
  useState,
  type Dispatch,
  type KeyboardEvent,
  type RefObject,
  type SetStateAction,
} from "react";

// The items of a menu: menuitem, menuitemcheckbox and menuitemradio. A
// disabled one takes no focus.
const ITEM = '[role^="menuitem"]:not(:disabled)';

// A popup's open state held outside (one of several rows' menus, say).
export type PopupState = [boolean, Dispatch<SetStateAction<boolean>>];

// usePopup is a popup's open state: a mousedown outside wrap closes it,
// unless a touch that started inside sent it.
// state: held outside, else the hook holds its own. portal: a popup put
// outside wrap (createPortal) counts as inside too; a pointerdown closes
// then, a tap sends it before any mouse event.
export function usePopup({
  state,
  portal,
}: {
  state?: PopupState;
  portal?: RefObject<HTMLElement | null>;
} = {}): [
  boolean,
  Dispatch<SetStateAction<boolean>>,
  RefObject<HTMLDivElement | null>,
] {
  const own = useState(false);
  const [open, setOpen] = state ?? own;
  const wrap = useRef<HTMLDivElement>(null);
  // The newest setter: one held outside may change on every render.
  const close = useRef(setOpen);
  useEffect(() => {
    close.current = setOpen;
  });
  useEffect(() => {
    if (!open) return;
    const inside = (e: Event) => {
      const at = e.target as Node;
      return !!(wrap.current?.contains(at) || portal?.current?.contains(at));
    };
    if (portal) {
      const onDown = (e: Event) => {
        if (!inside(e)) close.current(false);
      };
      document.addEventListener("pointerdown", onDown);
      return () => document.removeEventListener("pointerdown", onDown);
    }
    // A touch is judged where it started: iOS sends a tap's mousedown after
    // the touch ends, and a keyboard shut by the tap may have shifted the
    // page meanwhile, so the mousedown can land outside a popup tapped
    // inside.
    let touchedInside = false;
    const onPointer = (e: PointerEvent) => {
      touchedInside = e.pointerType !== "mouse" && inside(e);
    };
    const onDown = (e: Event) => {
      const taken = touchedInside;
      touchedInside = false;
      if (!taken && !inside(e)) close.current(false);
    };
    document.addEventListener("pointerdown", onPointer);
    document.addEventListener("mousedown", onDown);
    return () => {
      document.removeEventListener("pointerdown", onPointer);
      document.removeEventListener("mousedown", onDown);
    };
  }, [open, portal]);
  return [open, setOpen, wrap];
}

// useMenu is a menu button's popup: opening it focuses the first item, a
// mousedown outside wrap closes it. onKeyDown goes on wrap: Escape closes
// only the menu (not a drawer around it) and puts the focus back on the
// button, Up and Down move between the items. buttonRef: a button ref owned
// outside, else the hook makes its own (button). state: the open state
// held outside. portal: the menu is put outside wrap (keys still reach
// wrap through React's tree).
export function useMenu({
  buttonRef,
  state,
  portal = false,
}: {
  buttonRef?: RefObject<HTMLButtonElement | null>;
  state?: PopupState;
  portal?: boolean;
} = {}) {
  const menu = useRef<HTMLDivElement>(null);
  const [open, setOpen, wrap] = usePopup({
    state,
    portal: portal ? menu : undefined,
  });
  const own = useRef<HTMLButtonElement>(null);
  const button = buttonRef ?? own;

  useEffect(() => {
    if (open) menu.current?.querySelector<HTMLElement>(ITEM)?.focus();
  }, [open]);

  const onKeyDown = (e: KeyboardEvent<HTMLDivElement>) => {
    if (!open) return;
    if (e.key === "Escape") {
      e.preventDefault();
      e.stopPropagation();
      setOpen(false);
      button.current?.focus();
      return;
    }
    if (e.key !== "ArrowDown" && e.key !== "ArrowUp") return;
    const items = [
      ...(menu.current?.querySelectorAll<HTMLElement>(ITEM) ?? []),
    ];
    if (items.length === 0) return;
    e.preventDefault();
    const i = items.indexOf(document.activeElement as HTMLElement);
    const step = e.key === "ArrowDown" ? 1 : -1;
    items[(i + step + items.length) % items.length].focus();
  };

  return { open, setOpen, wrap, menu, button, onKeyDown };
}
