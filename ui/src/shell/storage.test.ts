import { renderHook, act } from "@testing-library/react";

import { readStored, STORAGE_KEYS, writeStored } from "./storage";
import { useMediaQuery } from "./useMediaQuery";

describe("storage", () => {
  afterEach(() => window.localStorage.clear());

  it("reads and writes, and gives up quietly when storage refuses", () => {
    writeStored(STORAGE_KEYS.rail, "1");
    expect(readStored(STORAGE_KEYS.rail)).toBe("1");
    const broken = {
      getItem: () => {
        throw new Error("blocked");
      },
      setItem: () => {
        throw new Error("full");
      },
    } as unknown as Storage;
    expect(readStored("k", broken)).toBeNull();
    expect(() => writeStored("k", "v", broken)).not.toThrow();
  });
});

describe("useMediaQuery", () => {
  afterEach(() => vi.unstubAllGlobals());

  it("follows the query's changes and unsubscribes on unmount", () => {
    let matches = false;
    const listeners = new Set<() => void>();
    vi.stubGlobal("matchMedia", () => ({
      get matches() {
        return matches;
      },
      addEventListener: (_: string, fn: () => void) => listeners.add(fn),
      removeEventListener: (_: string, fn: () => void) => listeners.delete(fn),
    }));
    const { result, unmount } = renderHook(() => useMediaQuery("(q)"));
    expect(result.current).toBe(false);
    act(() => {
      matches = true;
      listeners.forEach((fn) => fn());
    });
    expect(result.current).toBe(true);
    unmount();
    expect(listeners.size).toBe(0);
  });
});
