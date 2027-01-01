import { act, renderHook } from "@testing-library/react";

import { useFolds } from "./useFolds";

describe("useFolds", () => {
  afterEach(() => window.localStorage.clear());

  it("folds by default only where asked, toggles, keeps and forgets it", () => {
    const { result, unmount } = renderHook(() => useFolds());
    expect(result.current.isFolded("section:needs")).toBe(false);
    expect(result.current.isFolded("settled", true)).toBe(true);
    act(() => result.current.toggle("settled", true));
    act(() => result.current.toggle("project:pa"));
    unmount();
    // A new mount reads what the last one stored.
    const again = renderHook(() => useFolds()).result;
    expect(again.current.isFolded("settled", true)).toBe(false);
    expect(again.current.isFolded("project:pa")).toBe(true);
    act(() => again.current.forget(["project:pa"]));
    expect(again.current.isFolded("project:pa")).toBe(false);
  });

  it("keeps the folds another tab stored meanwhile", () => {
    const one = renderHook(() => useFolds()).result;
    const two = renderHook(() => useFolds()).result;
    // What a tab opened now shows folded.
    const stored = () => {
      const { result, unmount } = renderHook(() => useFolds());
      const { keys, isFolded } = result.current;
      unmount();
      return keys.filter((k) => isFolded(k)).sort();
    };
    act(() => one.current.toggle("project:a"));
    act(() => two.current.toggle("project:b"));
    expect(stored()).toEqual(["project:a", "project:b"]);
    act(() => one.current.unfold("project:c"));
    expect(stored()).toEqual(["project:a", "project:b"]);
    act(() => one.current.forget(["project:a"]));
    expect(stored()).toEqual(["project:b"]);
  });
});
