import type { KeyboardEvent } from "react";

import { isComposingKey } from "./composingKey";

// nextOption is the option step away from current among count, wrapping at
// either end and skipping the ones enabled refuses; current when none other
// qualifies, -1 with no options.
export function nextOption(
  current: number,
  step: 1 | -1,
  count: number,
  enabled: (i: number) => boolean = () => true,
): number {
  if (count === 0) return -1;
  let i = current;
  for (let n = 0; n < count; n++) {
    i = (((i + step) % count) + count) % count;
    if (enabled(i)) return i;
  }
  return current;
}

// listboxKey is the keys of a field that drives a listbox by its active
// option (aria-activedescendant): Up and Down move (onActive with the next
// option), Enter picks the active one (not mid-composition), Escape closes
// when onClose is given, and goes no further. True when it took the key; the
// caller handles the rest (Tab, its own keys).
export function listboxKey(
  e: KeyboardEvent,
  o: {
    count: number;
    current: number;
    enabled?: (i: number) => boolean;
    onActive: (i: number) => void;
    onPick: (i: number) => void;
    onClose?: () => void;
  },
): boolean {
  switch (e.key) {
    case "ArrowDown":
    case "ArrowUp": {
      e.preventDefault();
      const next = nextOption(
        o.current,
        e.key === "ArrowDown" ? 1 : -1,
        o.count,
        o.enabled,
      );
      if (next >= 0) o.onActive(next);
      return true;
    }
    case "Enter":
      if (isComposingKey(e)) return true;
      e.preventDefault();
      if (
        o.current >= 0 &&
        o.current < o.count &&
        (o.enabled?.(o.current) ?? true)
      ) {
        o.onPick(o.current);
      }
      return true;
    case "Escape":
      if (!o.onClose) return false;
      e.preventDefault();
      e.stopPropagation();
      o.onClose();
      return true;
  }
  return false;
}
