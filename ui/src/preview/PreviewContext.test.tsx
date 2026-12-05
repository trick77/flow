import { act, render } from "@testing-library/react";
import { useEffect } from "react";

import {
  PreviewProvider,
  usePreviewSession,
  type PreviewSession,
} from "./PreviewContext";
import { IDLE_POLL_MS, POLL_MS } from "./usePreviews";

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
  it("reads seldom unless the list is open or a card watches the ports", async () => {
    const gets = serve();
    render(
      <PreviewProvider sessionId="s1" enabled>
        <Probe />
      </PreviewProvider>,
    );
    await tick(0);
    expect(gets()).toBe(1);
    await tick(POLL_MS * 2);
    expect(gets()).toBe(1);
    await tick(IDLE_POLL_MS - POLL_MS * 2);
    expect(gets()).toBe(2);

    // The list opens: read at once, then often.
    act(() => session?.openList());
    await tick(0);
    expect(gets()).toBe(3);
    await tick(POLL_MS);
    expect(gets()).toBe(4);
    act(() => session?.closeList());
    await tick(0);
    const closed = gets();
    await tick(POLL_MS * 2);
    expect(gets()).toBe(closed);

    // A card with a port on screen.
    let stop: () => void = () => {};
    act(() => {
      stop = session?.watchPorts() ?? stop;
    });
    await tick(0);
    const watched = gets();
    await tick(POLL_MS);
    expect(gets()).toBe(watched + 1);
    act(() => stop());
    await tick(0);
    const after = gets();
    await tick(POLL_MS * 2);
    expect(gets()).toBe(after);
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
    expect(session?.listOpen).toBe(true);
    expect(session?.ask).toBe(ask);
    act(() => session?.closeList());
    expect(session?.listOpen).toBe(false);
    expect(session?.ask).toBeNull();
    expect(done).toHaveBeenCalledTimes(1);
    act(() => session?.openList());
    expect(session?.ask).toBeNull();
  });

  describe("an ask while the sandbox does not run", () => {
    const ask = { port: 0, to: "/web/a.html" };
    const tree = (enabled: boolean) => (
      <PreviewProvider sessionId="s1" enabled={enabled} ask={ask}>
        <Probe />
      </PreviewProvider>
    );

    it("waits as a notice and opens the list once the sandbox runs", async () => {
      serve();
      const { rerender } = render(tree(false));
      await tick(0);
      expect(session?.listOpen).toBe(false);
      expect(session?.notice).toEqual({ ask });
      rerender(tree(true));
      await tick(0);
      expect(session?.notice).toBeNull();
      expect(session?.listOpen).toBe(true);
      expect(session?.ask).toBe(ask);
    });

    it("does not take the focus from a field: the asked row waits", async () => {
      serve();
      const field = document.createElement("textarea");
      document.body.append(field);
      field.focus();
      try {
        const { rerender } = render(tree(false));
        await tick(0);
        rerender(tree(true));
        await tick(0);
        expect(session?.notice).toBeNull();
        expect(session?.listOpen).toBe(false);
        act(() => session?.openList());
        expect(session?.ask).toBe(ask);
      } finally {
        field.remove();
      }
    });

    it("stays closed once the notice was dismissed", async () => {
      serve();
      const { rerender } = render(tree(false));
      await tick(0);
      act(() => session?.dismissNotice());
      expect(session?.notice).toBeNull();
      rerender(tree(true));
      await tick(0);
      expect(session?.listOpen).toBe(false);
    });

    it("treats a card's +n more the same", async () => {
      serve();
      const { rerender } = render(
        <PreviewProvider sessionId="s1" enabled={false}>
          <Probe />
        </PreviewProvider>,
      );
      act(() => session?.openList());
      expect(session?.listOpen).toBe(false);
      expect(session?.notice).toEqual({ ask: null });
      rerender(
        <PreviewProvider sessionId="s1" enabled>
          <Probe />
        </PreviewProvider>,
      );
      await tick(0);
      expect(session?.listOpen).toBe(true);
    });
  });
});
