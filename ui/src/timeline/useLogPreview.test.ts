import { act, renderHook, waitFor } from "@testing-library/react";

import * as api from "../api";
import { mk } from "../test/flowEvents";
import { json, routeFetch } from "../test/routeFetch";
import { previewLimit, useLogPreview } from "./useLogPreview";

const text = (seq: number, t: string) =>
  mk("assistant.text", { blockId: `b${seq}`, text: t }, { seq, turn: "t-2" });

// The page: the end of a turn begun before it (a finished call whose start
// is not in the page), then a whole turn.
const page = [
  mk(
    "tool.finished",
    { toolId: "x", status: "ok" },
    { seq: 4997, turn: "t-1" },
  ),
  text(4998, "the turn before"),
  mk(
    "turn.ended",
    { outcome: "completed", durationMs: 1000 },
    { seq: 4999, turn: "t-1" },
  ),
  mk("turn.started", {}, { seq: 5000, turn: "t-2" }),
  text(5001, "the last answer"),
];

afterEach(() => {
  vi.unstubAllGlobals();
  vi.restoreAllMocks();
});

describe("useLogPreview", () => {
  it("folds the log's end for a long session until the read-back ended", async () => {
    const calls = routeFetch({
      "GET /api/sessions/s1/log": json(200, { events: page, lastSeq: 5001 }),
    });
    const { result, rerender } = renderHook(
      ({ ended }) => useLogPreview("s1", 5001, true, ended, 0),
      { initialProps: { ended: false } },
    );
    await waitFor(() => expect(result.current).toBeDefined());
    expect(calls[0].url).toBe(
      `/api/sessions/s1/log?before=5002&limit=${previewLimit}`,
    );
    const shown = JSON.stringify(result.current?.items);
    expect(shown).toContain("the turn before");
    expect(shown).toContain("the last answer");
    rerender({ ended: true });
    expect(result.current).toBeUndefined();
  });

  // The reveal's timers may show the read-back at the log's start: the
  // preview stays until the read-back holds the page's end.
  it("stays while the read-back is short of the page's end", async () => {
    routeFetch({
      "GET /api/sessions/s1/log": json(200, { events: page, lastSeq: 5001 }),
    });
    const { result, rerender } = renderHook(
      ({ readSeq }) => useLogPreview("s1", 5001, true, false, readSeq),
      { initialProps: { readSeq: 0 } },
    );
    await waitFor(() => expect(result.current).toBeDefined());
    rerender({ readSeq: 5000 });
    expect(result.current).toBeDefined();
    rerender({ readSeq: 5001 });
    expect(result.current).toBeUndefined();
  });

  it("asks nothing for a short log, a read-back done or no seq", () => {
    const calls = routeFetch({});
    renderHook(() => useLogPreview("s1", 1999, true, false, 0));
    renderHook(() => useLogPreview("s1", 9000, false, false, 0));
    renderHook(() => useLogPreview("s1", 9000, true, true, 0));
    renderHook(() => useLogPreview("s1", undefined, true, false, 0));
    expect(calls).toEqual([]);
  });

  it("leaves no preview when the read fails", async () => {
    const failure = Promise.reject(new Error("sandbox_unavailable"));
    failure.catch(() => {});
    const read = vi
      .spyOn(api, "readSessionLogBefore")
      .mockReturnValue(failure as never);
    const { result } = renderHook(() =>
      useLogPreview("s1", 5001, true, false, 0),
    );
    expect(read).toHaveBeenCalledTimes(1);
    // The hook's handlers were chained first: settled before this await ends.
    await act(async () => {
      await failure.then(
        () => {},
        () => {},
      );
      await Promise.resolve();
    });
    expect(result.current).toBeUndefined();
  });

  it("asks once per view, whatever the summary's seq does after", async () => {
    const calls = routeFetch({
      "GET /api/sessions/s1/log": json(200, { events: page, lastSeq: 5001 }),
    });
    const { result, rerender } = renderHook(
      ({ seq }) => useLogPreview("s1", seq, true, false, 0),
      { initialProps: { seq: 5001 } },
    );
    await waitFor(() => expect(result.current).toBeDefined());
    const before = result.current;
    rerender({ seq: 5100 });
    expect(calls).toHaveLength(1);
    expect(result.current).toBe(before);
  });
});
