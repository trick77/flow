import type { KeyboardEvent } from "react";

import { listboxKey, nextOption } from "./listbox";

const key = (k: string, over: Partial<KeyboardEvent> = {}) =>
  ({
    key: k,
    preventDefault: vi.fn(),
    stopPropagation: vi.fn(),
    nativeEvent: { isComposing: false },
    ...over,
  }) as unknown as KeyboardEvent;

describe("nextOption", () => {
  it("wraps, skips refused options and starts from none", () => {
    expect(nextOption(2, 1, 3)).toBe(0);
    expect(nextOption(0, -1, 3)).toBe(2);
    expect(nextOption(0, 1, 4, (i) => i !== 1)).toBe(2);
    expect(nextOption(0, 1, 3, () => false)).toBe(0);
    expect(nextOption(-1, 1, 3)).toBe(0);
    expect(nextOption(-1, -1, 3)).toBe(1);
    expect(nextOption(0, 1, 0)).toBe(-1);
  });
});

describe("listboxKey", () => {
  const opts = () => ({
    count: 3,
    current: 1,
    enabled: (i: number) => i !== 2,
    onActive: vi.fn(),
    onPick: vi.fn(),
  });

  it("moves, picks an enabled option and leaves other keys", () => {
    const o = opts();
    expect(listboxKey(key("ArrowDown"), o)).toBe(true);
    expect(o.onActive).toHaveBeenCalledWith(0);
    expect(listboxKey(key("Enter"), o)).toBe(true);
    expect(o.onPick).toHaveBeenCalledWith(1);
    expect(listboxKey(key("Enter"), { ...o, current: 2 })).toBe(true);
    expect(o.onPick).toHaveBeenCalledTimes(1);
    expect(listboxKey(key("Tab"), o)).toBe(false);
    // Without onClose Escape is the caller's.
    expect(listboxKey(key("Escape"), o)).toBe(false);
    const onClose = vi.fn();
    const esc = key("Escape");
    expect(listboxKey(esc, { ...o, onClose })).toBe(true);
    expect(onClose).toHaveBeenCalled();
    expect(esc.stopPropagation).toHaveBeenCalled();
  });
});
