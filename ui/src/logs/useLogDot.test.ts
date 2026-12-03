import { act, renderHook, waitFor } from "@testing-library/react";

import { json, routeFetch } from "../test/routeFetch";
import { SEEN_KEY, useLogDot } from "./useLogDot";

const page = (id?: number) =>
  json(200, {
    records:
      id === undefined
        ? []
        : [
            {
              id,
              at: "2026-12-03T10:00:00Z",
              level: "WARN",
              area: "server",
              msg: "m",
              attrs: {},
            },
          ],
    more: false,
  });

describe("useLogDot", () => {
  afterEach(() => {
    vi.unstubAllGlobals();
    window.localStorage.clear();
  });

  it("asks for the newest warning and compares it with the seen id", async () => {
    window.localStorage.setItem(SEEN_KEY, "5");
    const calls = routeFetch({ "GET /api/logs": page(7) });
    const { result } = renderHook(() => useLogDot(0));
    expect(calls[0].url).toBe("/api/logs?level=warn&limit=1");
    await waitFor(() => expect(result.current.unseen).toBe(true));

    act(() => result.current.markSeen(7));
    expect(result.current.unseen).toBe(false);
    expect(window.localStorage.getItem(SEEN_KEY)).toBe("7");
    // Never back.
    act(() => result.current.markSeen(3));
    expect(window.localStorage.getItem(SEEN_KEY)).toBe("7");
  });

  it("is not unseen when the newest warning was seen", async () => {
    window.localStorage.setItem(SEEN_KEY, "7");
    const calls = routeFetch({ "GET /api/logs": page(7) });
    const { result } = renderHook(() => useLogDot(0));
    await waitFor(() => expect(calls).toHaveLength(1));
    await act(async () => {});
    expect(result.current.unseen).toBe(false);
  });

  it("turns on for an alert from the stream above the seen id", async () => {
    window.localStorage.setItem(SEEN_KEY, "7");
    routeFetch({ "GET /api/logs": page() });
    const { result, rerender } = renderHook(({ id }) => useLogDot(id), {
      initialProps: { id: 0 },
    });
    await act(async () => {});
    expect(result.current.unseen).toBe(false);
    rerender({ id: 9 });
    expect(result.current.unseen).toBe(true);
  });

  it("counts nothing seen without a stored id, and ignores a failed read", async () => {
    routeFetch({ "GET /api/logs": json(500, { code: "internal" }) });
    const { result, rerender } = renderHook(({ id }) => useLogDot(id), {
      initialProps: { id: 0 },
    });
    await act(async () => {});
    expect(result.current.unseen).toBe(false);
    rerender({ id: 1 });
    expect(result.current.unseen).toBe(true);
  });
});
