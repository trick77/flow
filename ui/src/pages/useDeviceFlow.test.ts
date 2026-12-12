import { act, renderHook } from "@testing-library/react";

import { forgetDeviceFlow, useDeviceFlow } from "./useDeviceFlow";

const T0 = Date.parse("2026-11-27T10:00:00Z");

const json = (status: number, body?: unknown) =>
  new Response(body === undefined ? null : JSON.stringify(body), { status });

const device = () => ({
  userCode: "ABCD-1234",
  verificationUri: "https://github.com/login/device",
  expiresAt: new Date(T0 + 15 * 60_000).toISOString(),
  expiresInSeconds: 900,
  intervalSeconds: 5,
});

// serve answers the start with `start` and each poll with the next of
// `polls` (pending once they run out; an Error is a request that got no
// answer); polls records when each poll came.
function serve(
  start: Response | (() => Promise<Response>),
  polls: (Response | Error)[],
) {
  const pollTimes: number[] = [];
  vi.stubGlobal(
    "fetch",
    vi.fn(async (input: RequestInfo | URL) => {
      const url = String(input);
      if (url === "/api/connections/github/device") {
        return typeof start === "function" ? start() : start;
      }
      if (url === "/api/connections/github/device/poll") {
        pollTimes.push(Date.now() - T0);
        const next = polls.shift() ?? json(200, { state: "pending" });
        if (next instanceof Error) throw next;
        return next;
      }
      throw new Error("unexpected " + url);
    }),
  );
  return pollTimes;
}

beforeEach(() => {
  vi.useFakeTimers();
  vi.setSystemTime(T0);
  forgetDeviceFlow();
});

afterEach(() => {
  vi.useRealTimers();
  vi.unstubAllGlobals();
});

const advance = (ms: number) => act(() => vi.advanceTimersByTimeAsync(ms));

async function started(onConnected = vi.fn()) {
  const hook = renderHook(() => useDeviceFlow(onConnected));
  await act(async () => {
    hook.result.current.start();
  });
  return hook;
}

describe("useDeviceFlow", () => {
  it("polls at the server's interval and lengthens it on a slow-down", async () => {
    const times = serve(json(200, device()), [
      json(200, { state: "slow_down" }),
      json(200, { state: "pending", intervalSeconds: 20 }),
      json(200, { state: "pending", intervalSeconds: 3 }),
    ]);
    await started();
    await advance(4999);
    expect(times).toEqual([]);
    await advance(1);
    expect(times).toEqual([5000]);
    // 5 s more after a bare slow-down, then the server's 20 s; a shorter
    // interval later never speeds it up.
    await advance(50_000);
    expect(times).toEqual([5000, 15_000, 35_000, 55_000]);
  });

  it("stops on success and hands over the connection", async () => {
    const onConnected = vi.fn();
    const times = serve(json(200, device()), [
      json(200, { state: "connected", login: "octo-user" }),
    ]);
    const { result } = await started(onConnected);
    await advance(5000);
    expect(result.current.state.phase).toBe("connected");
    expect(onConnected).toHaveBeenCalledWith({
      state: "connected",
      login: "octo-user",
      available: true,
    });
    await advance(60_000);
    expect(times).toHaveLength(1);
  });

  it.each([
    [{ state: "disconnected" }, 200, "denied"],
    [{ state: "expired" }, 200, "expired"],
    [{ code: "conflict" }, 409, "failed"],
  ])("stops polling on %o", async (body, status, phase) => {
    const times = serve(json(200, device()), [json(status, body)]);
    const { result } = await started();
    await advance(5000);
    expect(result.current.state.phase).toBe(phase);
    await advance(30_000);
    expect(times).toHaveLength(1);
  });

  it("retries a lost answer at the same interval", async () => {
    const times = serve(json(200, device()), [new TypeError("network")]);
    const { result } = await started();
    await advance(10_000);
    expect(times).toEqual([5000, 10_000]);
    expect(result.current.state.phase).toBe("waiting");
  });

  it("cancel stops polling and drops a start still under way", async () => {
    const times = serve(json(200, device()), []);
    const { result } = await started();
    await advance(5000);
    act(() => result.current.cancel());
    expect(result.current.state.phase).toBe("idle");
    await advance(30_000);
    expect(times).toEqual([5000]);

    let answer: (r: Response) => void = () => undefined;
    serve(() => new Promise<Response>((r) => (answer = r)), []);
    act(() => result.current.start());
    act(() => result.current.cancel());
    await act(async () => answer(json(200, device())));
    expect(result.current.state.phase).toBe("idle");
  });
});
