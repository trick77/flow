import { act, renderHook } from "@testing-library/react";

import { STORAGE_KEYS } from "../shell/storage";
import { useFolds } from "./useFolds";

describe("useFolds", () => {
  afterEach(() => window.localStorage.clear());

  it("folds by default only where asked, toggles and keeps it", () => {
    const { result, unmount } = renderHook(() => useFolds());
    expect(result.current.isFolded("section:needs")).toBe(false);
    expect(result.current.isFolded("settled", true)).toBe(true);
    act(() => result.current.toggle("settled", true));
    act(() => result.current.toggle("project:pa"));
    expect(result.current.isFolded("settled", true)).toBe(false);
    expect(result.current.isFolded("project:pa")).toBe(true);
    expect(
      JSON.parse(window.localStorage.getItem(STORAGE_KEYS.folds) ?? ""),
    ).toEqual({ settled: false, "project:pa": true });
    unmount();
    // A new mount reads what the last one stored.
    const again = renderHook(() => useFolds()).result;
    expect(again.current.isFolded("settled", true)).toBe(false);
    expect(again.current.isFolded("project:pa")).toBe(true);
  });

  it("reads anything unparseable as nothing folded", () => {
    for (const bad of ["{", "[true]", "null", '"x"', '{"a":"yes"}']) {
      window.localStorage.setItem(STORAGE_KEYS.folds, bad);
      const { result, unmount } = renderHook(() => useFolds());
      expect(result.current.isFolded("a")).toBe(false);
      expect(result.current.isFolded("a", true)).toBe(true);
      unmount();
    }
  });
});
