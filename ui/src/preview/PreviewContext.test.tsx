import { act, render } from "@testing-library/react";
import { useEffect } from "react";

import {
  PreviewProvider,
  usePreviewSession,
  type PreviewSession,
} from "./PreviewContext";
import { IDLE_POLL_MS, POLL_MS, retryDelay } from "./usePreviews";

const LIST = "/api/sessions/s1/previews";

function serve() {
  const calls: string[] = [];
  vi.stubGlobal(
    "fetch",
    vi.fn(async (input: RequestInfo | URL) => {
      calls.push(String(input));
      return new Response(JSON.stringify({ items: [] }), { status: 200 });
    }),
  );
  return () => calls.filter((c) => c === LIST).length;
}

let session: PreviewSession | null = null;
function Probe() {
  const s = usePreviewSession();
  useEffect(() => {
    session = s;
  });
  return null;
}

const tick = (ms: number) =>
  act(async () => {
    await vi.advanceTimersByTimeAsync(ms);
  });

beforeEach(() => {
  vi.useFakeTimers();
  session = null;
});
afterEach(() => {
  vi.useRealTimers();
  vi.unstubAllGlobals();
});

describe("PreviewProvider", () => {
  it("reads seldom unless the list is open", async () => {
    const gets = serve();
    render(
      <PreviewProvider sessionId="s1" enabled>
        <Probe />
      </PreviewProvider>,
    );
    await tick(0);
    await tick(IDLE_POLL_MS - 1);
    expect(gets()).toBe(1);
    act(() => session?.openList());
    await tick(0);
    expect(gets()).toBe(2);
    await tick(POLL_MS);
    expect(gets()).toBe(3);
  });

  it("counts its reads on through an error", async () => {
    let fail = false;
    vi.stubGlobal(
      "fetch",
      vi.fn(async () =>
        fail
          ? new Response(JSON.stringify({ code: "internal" }), { status: 500 })
          : new Response(JSON.stringify({ items: [] }), { status: 200 }),
      ),
    );
    render(
      <PreviewProvider sessionId="s1" enabled>
        <Probe />
      </PreviewProvider>,
    );
    await tick(0);
    act(() => session?.openList());
    await tick(0);
    expect(session?.state).toMatchObject({ kind: "ready", reads: 2 });
    fail = true;
    await tick(POLL_MS);
    await tick(retryDelay(1));
    expect(session?.state.kind).toBe("error");
    const epoch = session?.imageEpoch ?? 0;
    fail = false;
    await tick(retryDelay(2));
    expect(session?.state).toMatchObject({ kind: "ready", reads: 3 });
    // What kept images away can be over too.
    expect(session?.imageEpoch).toBe(epoch + 1);
  });

  it("shows an ask once: closing the list ends it", async () => {
    serve();
    const done = vi.fn();
    const ask = { port: 0, to: "/web/a.html" };
    render(
      <PreviewProvider sessionId="s1" enabled ask={ask} onAskDone={done}>
        <Probe />
      </PreviewProvider>,
    );
    await tick(0);
    expect(session?.ask).toBe(ask);
    act(() => session?.closeList());
    expect(session?.ask).toBeNull();
    expect(done).toHaveBeenCalledTimes(1);
  });

  it("holds an ask as a notice until the sandbox runs", async () => {
    serve();
    const ask = { port: 0, to: "/web/a.html" };
    const tree = (enabled: boolean) => (
      <PreviewProvider sessionId="s1" enabled={enabled} ask={ask}>
        <Probe />
      </PreviewProvider>
    );
    const { rerender } = render(tree(false));
    await tick(0);
    expect(session?.listOpen).toBe(false);
    expect(session?.notice).toEqual({ ask });
    rerender(tree(true));
    await tick(0);
    expect(session?.listOpen).toBe(true);
  });
});
