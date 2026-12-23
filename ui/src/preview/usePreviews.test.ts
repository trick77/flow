import { act, renderHook } from "@testing-library/react";

import * as api from "../api";
import type { Preview, PreviewList } from "../api/types.gen";
import { forgetReads } from "../shell/lastRead";
import {
  IDLE_POLL_MS,
  POLL_MS,
  retryDelay,
  usePreviews,
  usePreviewsReadState,
  warmPreviews,
  type PreviewsState,
} from "./usePreviews";

vi.mock("../api", { spy: true });

const list = (...ports: number[]): PreviewList => ({
  items: ports.map((port): Preview => ({
    port,
    url: `https://p-${port}`,
    listening: true,
  })),
});
const notSetUp = () => new api.ApiError("not_implemented", 501);
const reads = vi.mocked(api.listPreviews);
const tick = (ms = 0) =>
  act(async () => {
    await vi.advanceTimersByTimeAsync(ms);
  });

// mount records the state of every render.
function mount(id = "s1", on = true) {
  const seen: PreviewsState[] = [];
  const view = renderHook(
    ({ enabled }) => {
      const { state } = usePreviews(id, enabled);
      const read = usePreviewsReadState(id);
      seen.push(state);
      return { state, read };
    },
    { initialProps: { enabled: on } },
  );
  return { ...view, seen };
}
const itemsOf = (s: PreviewsState) =>
  s.kind === "ready" ? s.items : undefined;

describe("usePreviews' last answer", () => {
  beforeEach(() => {
    vi.useFakeTimers();
    reads.mockReset();
  });
  afterEach(() => {
    vi.useRealTimers();
  });

  it("shows at once in the next view, which reads again", async () => {
    reads.mockImplementation(async () => list(5173));
    const first = mount();
    expect(first.seen[0].kind).toBe("loading");
    expect(first.result.current.read).toBe("reading");
    await tick();
    expect(first.result.current.read).toBe("answered");
    const items = itemsOf(first.result.current.state);
    first.unmount();

    const next = mount();
    // Not a read of its own yet: a card does not take it for one.
    expect(next.result.current.state).toEqual({
      kind: "ready",
      items: list(5173).items,
      reads: 0,
    });
    expect(itemsOf(next.result.current.state)).toBe(items);
    expect(reads).toHaveBeenCalledTimes(2);
    await tick();
    expect(next.result.current.state).toMatchObject({ reads: 1 });
    expect(itemsOf(next.result.current.state)).toBe(items);
    reads.mockImplementation(async () => list(8080));
    await tick(POLL_MS);
    expect(itemsOf(next.result.current.state)).toEqual(list(8080).items);
    expect(mount("s2").result.current.state.kind).toBe("loading");
  });

  it("shows once a view is enabled, never loading first", async () => {
    reads.mockImplementation(async () => list(5173));
    warmPreviews("s1");
    warmPreviews("s1");
    await tick();
    expect(reads).toHaveBeenCalledTimes(1);
    const { result, rerender } = mount("s1", false);
    expect(result.current.state.kind).toBe("loading");
    rerender({ enabled: true });
    expect(result.current.state).toMatchObject({ kind: "ready", reads: 0 });
    expect(reads).toHaveBeenCalledTimes(2);
  });

  it("reads again over a held off, and stops at its own", async () => {
    reads.mockRejectedValue(notSetUp());
    warmPreviews("s1");
    await tick();
    const first = mount();
    expect(first.result.current).toEqual({
      state: { kind: "off" },
      read: "answered",
    });
    await tick();
    expect(reads).toHaveBeenCalledTimes(2);
    await tick(2 * IDLE_POLL_MS);
    expect(reads).toHaveBeenCalledTimes(2);
    first.unmount();

    reads.mockImplementation(async () => list(5173));
    const next = mount();
    expect(next.result.current.state.kind).toBe("off");
    await tick();
    expect(next.result.current.state).toMatchObject({ kind: "ready" });
    await tick(POLL_MS);
    expect(reads).toHaveBeenCalledTimes(4);
  });

  it("is failed while none is held, and polls on", async () => {
    reads.mockRejectedValueOnce(new Error("down"));
    reads.mockImplementation(async () => list(5173));
    const { result } = mount();
    await tick();
    expect(result.current.read).toBe("failed");
    await tick(retryDelay(1));
    expect(result.current.read).toBe("answered");
  });

  it("goes with its session, a read on its way too", async () => {
    reads.mockImplementation(async () => list(5173));
    const first = mount();
    await tick();
    let answer!: (l: PreviewList) => void;
    reads.mockReturnValueOnce(new Promise((r) => (answer = r)));
    await tick(POLL_MS);
    act(() => forgetReads("s1"));
    expect(first.result.current.read).toBe("reading");
    await act(async () => answer(list(8080)));
    expect(itemsOf(first.result.current.state)).toEqual(list(8080).items);
    expect(first.result.current.read).toBe("reading");
    first.unmount();
    expect(mount().result.current.state.kind).toBe("loading");
  });
});
