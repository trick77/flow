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

// usePopup is a popup's open state: a mousedown outside wrap closes it.
export function usePopup(): [
  boolean,
  Dispatch<SetStateAction<boolean>>,
  RefObject<HTMLDivElement | null>,
] {
  const [open, setOpen] = useState(false);
  const wrap = useRef<HTMLDivElement>(null);
  useEffect(() => {
    if (!open) return;
    const onDown = (e: MouseEvent) => {
      if (!wrap.current?.contains(e.target as Node)) setOpen(false);
    };
    document.addEventListener("mousedown", onDown);
    return () => document.removeEventListener("mousedown", onDown);
  }, [open]);
  return [open, setOpen, wrap];
}

// useMenu is a menu button's popup: opening it focuses the first item, a
// mousedown outside wrap closes it. onKeyDown goes on wrap: Escape closes
// only the menu (not a drawer around it) and puts the focus back on the
// button, Up and Down move between the items. buttonRef: a button ref owned
// outside, else the hook makes its own (button).
export function useMenu({
  buttonRef,
}: {
  buttonRef?: RefObject<HTMLButtonElement | null>;
} = {}) {
  const [open, setOpen, wrap] = usePopup();
  const own = useRef<HTMLButtonElement>(null);
  const button = buttonRef ?? own;
  const menu = useRef<HTMLDivElement>(null);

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
