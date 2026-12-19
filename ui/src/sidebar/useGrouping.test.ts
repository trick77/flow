import { act, renderHook, waitFor } from "@testing-library/react";

import { STORAGE_KEYS } from "../shell/storage";
import { useGrouping } from "./useGrouping";

type Answer = { status: number; body?: unknown };

function serve(get: Answer[], patch: (Answer | Promise<Answer>)[] = []) {
  const calls: string[] = [];
  vi.stubGlobal(
    "fetch",
    vi.fn(async (_input: RequestInfo | URL, init?: RequestInit) => {
      const method = init?.method ?? "GET";
      calls.push(`${method} ${init?.body ?? ""}`.trim());
      const a = await (method === "PATCH" ? patch.shift() : get.shift());
      if (!a) throw new Error("no answer");
      return new Response(a.body ? JSON.stringify(a.body) : null, {
        status: a.status,
      });
    }),
  );
  return calls;
}

const profile = (sidebarGrouping: string) => ({
  status: 200,
  body: {
    gitName: "",
    gitEmail: "",
    timeZone: "Europe/Zurich",
    sidebarGrouping,
    configSync: { state: "never" },
  },
});

describe("useGrouping", () => {
  afterEach(() => {
    vi.unstubAllGlobals();
    window.localStorage.clear();
  });

  it("starts from this browser's copy, then takes the profile's", async () => {
    window.localStorage.setItem(STORAGE_KEYS.grouping, "project");
    serve([profile("status")]);
    const { result } = renderHook(() => useGrouping());
    expect(result.current[0]).toBe("project");
    await waitFor(() => expect(result.current[0]).toBe("status"));
  });

  it("saves a choice to the profile", async () => {
    const calls = serve([profile("status")], [profile("project")]);
    const { result } = renderHook(() => useGrouping());
    await waitFor(() => expect(calls).toHaveLength(1));
    act(() => result.current[1]("project"));
    expect(result.current[0]).toBe("project");
    await waitFor(() =>
      expect(calls).toContain('PATCH {"sidebarGrouping":"project"}'),
    );
  });

  it("keeps a refused choice through the next profile read, until a choice saves", async () => {
    const calls = serve(
      [profile("status"), profile("status"), profile("status")],
      [{ status: 500, body: { code: "internal" } }, profile("project")],
    );
    const { result, rerender } = renderHook(
      ({ rev }) => useGrouping(rev),
      { initialProps: { rev: 0 } },
    );
    await waitFor(() => expect(calls).toHaveLength(1));
    act(() => result.current[1]("project"));
    await waitFor(() => expect(calls).toHaveLength(2));
    rerender({ rev: 1 });
    await waitFor(() => expect(calls).toHaveLength(3));
    await act(async () => {});
    expect(result.current[0]).toBe("project");
    // Saved: the profile is in charge again.
    act(() => result.current[1]("project"));
    await waitFor(() => expect(calls).toHaveLength(4));
    await act(async () => {});
    rerender({ rev: 2 });
    await waitFor(() => expect(result.current[0]).toBe("status"));
  });

  it("never lets an older profile read override a newer choice", async () => {
    let answer: (a: Answer) => void = () => {};
    const pending = new Promise<Answer>((r) => {
      answer = r;
    });
    serve([pending as unknown as Answer], [profile("project")]);
    const { result } = renderHook(() => useGrouping());
    act(() => result.current[1]("project"));
    // The read asked before the choice answers with the old value.
    await act(async () => answer(profile("status")));
    expect(result.current[0]).toBe("project");
  });
});
