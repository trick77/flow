import { renderHook, waitFor } from "@testing-library/react";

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

  it("asks nothing for a short log, a read-back done or no seq", () => {
    const calls = routeFetch({});
    renderHook(() => useLogPreview("s1", 1999, true, false, 0));
    renderHook(() => useLogPreview("s1", 9000, false, false, 0));
    renderHook(() => useLogPreview("s1", 9000, true, true, 0));
    renderHook(() => useLogPreview("s1", undefined, true, false, 0));
    expect(calls).toEqual([]);
  });
});
