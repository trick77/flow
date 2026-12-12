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
});
