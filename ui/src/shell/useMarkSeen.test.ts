import { act, renderHook } from "@testing-library/react";

import { useMarkSeen } from "./useMarkSeen";

type Props = Parameters<typeof useMarkSeen>[0];

describe("useMarkSeen", () => {
  const fetchMock = vi.fn<typeof fetch>();

  beforeEach(() => {
    vi.useFakeTimers();
    fetchMock.mockReset();
    fetchMock.mockResolvedValue(new Response(null, { status: 204 }));
    vi.stubGlobal("fetch", fetchMock);
    vi.spyOn(document, "hasFocus").mockReturnValue(true);
  });

  afterEach(() => {
    vi.useRealTimers();
    vi.unstubAllGlobals();
    vi.restoreAllMocks();
  });

  const seqs = () =>
    fetchMock.mock.calls.map((c) => JSON.parse(String(c[1]?.body)).seq);

  function hook(over: Partial<Props> = {}) {
    const props: Props = {
      sessionId: "s1",
      lastSeq: 3,
      unseen: true,
      shown: true,
      onSeen: vi.fn(),
      ...over,
    };
    const r = renderHook((p: Props) => useMarkSeen(p), { initialProps: props });
    return { ...r, props };
  }

  it("marks once per interval, with the newest seq", async () => {
    const { rerender, props } = hook();
    rerender({ ...props, lastSeq: 4 });
    rerender({ ...props, lastSeq: 5 });
    expect(fetchMock).not.toHaveBeenCalled();
    await act(async () => vi.advanceTimersByTime(1000));
    expect(fetchMock.mock.calls[0][0]).toBe("/api/sessions/s1/seen");
    expect(seqs()).toEqual([5]);
    expect(props.onSeen).toHaveBeenCalledTimes(1);
  });

  it("drops a pending mark when the session is left", async () => {
    const { rerender, props } = hook();
    await act(async () => vi.advanceTimersByTime(500));
    rerender({ ...props, shown: false });
    await act(async () => vi.advanceTimersByTime(1000));
    expect(fetchMock).not.toHaveBeenCalled();
  });
});
