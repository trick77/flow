import { act, fireEvent, render, screen, within } from "@testing-library/react";

import type { PreviewRequest } from "../api/types.gen";
import { resources } from "../i18n/resources";
import { FIRST_TAIL, PreviewRequests } from "./PreviewRequests";
import { POLL_MS } from "./usePreviews";

const en = resources.en.preview;

const LOG = "/api/sessions/s1/preview-log";

type Answer = { status: number; body: unknown };

function serve(handler: (url: string) => Answer) {
  const calls: string[] = [];
  vi.stubGlobal(
    "fetch",
    vi.fn(async (input: RequestInfo | URL) => {
      const url = String(input);
      calls.push(url);
      const a = handler(url);
      return new Response(JSON.stringify(a.body), { status: a.status });
    }),
  );
  return calls;
}

const req = (seq: number, path: string, status = 200): PreviewRequest => ({
  seq,
  at: "2026-12-05T10:00:00Z",
  method: "GET",
  path,
  port: 5173,
  status,
  durationMs: 12.4,
});

const tick = (ms: number) =>
  act(async () => {
    await vi.advanceTimersByTimeAsync(ms);
  });

beforeEach(() => {
  vi.useFakeTimers();
});
afterEach(() => {
  vi.useRealTimers();
  vi.unstubAllGlobals();
});

const rows = () => screen.getAllByRole("row").slice(1);

describe("PreviewRequests", () => {
  it("reads the tail first, then polls after the last seq", async () => {
    const calls = serve((url) => {
      if (url === `${LOG}?tail=${FIRST_TAIL}`) {
        return { status: 200, body: { items: [req(7, "/"), req(8, "/x")] } };
      }
      if (url === `${LOG}?after=8`) {
        return { status: 200, body: { items: [req(9, "/y", 503)] } };
      }
      return { status: 200, body: { items: [] } };
    });
    render(<PreviewRequests sessionId="s1" onClose={() => {}} />);
    await tick(0);
    expect(rows()).toHaveLength(2);
    await tick(POLL_MS);
    expect(calls[1]).toBe(`${LOG}?after=8`);
    expect(rows()).toHaveLength(3);
    expect(within(rows()[2]).getByText("503")).toBeInTheDocument();
  });

  it("reads the server's errors ring on the toggle", async () => {
    const calls = serve((url) =>
      url === `${LOG}?tail=${FIRST_TAIL}&errors=true`
        ? { status: 200, body: { items: [req(1, "/old", 502)] } }
        : { status: 200, body: { items: [req(1, "/"), req(2, "/b")] } },
    );
    render(<PreviewRequests sessionId="s1" onClose={() => {}} />);
    await tick(0);
    fireEvent.click(
      screen.getByRole("button", { name: en.requestsErrorsOnly }),
    );
    await tick(0);
    expect(calls[calls.length - 1]).toBe(
      `${LOG}?tail=${FIRST_TAIL}&errors=true`,
    );
    expect(rows()).toHaveLength(1);
  });

  it("reads the tail again when the log is another one (seqs start over)", async () => {
    // Flow restarted between two reads: the new log's seqs start at 1.
    let name = "aaaa";
    serve((url) => {
      if (name === "aaaa") {
        return {
          status: 200,
          body: { log: name, items: [req(7, "/old-a"), req(8, "/old-b")] },
        };
      }
      if (url === `${LOG}?tail=${FIRST_TAIL}`) {
        return { status: 200, body: { log: name, items: [req(1, "/new")] } };
      }
      return { status: 200, body: { log: name, items: [] } };
    });
    render(<PreviewRequests sessionId="s1" onClose={() => {}} />);
    await tick(0);
    name = "bbbb";
    await tick(POLL_MS);
    expect(rows()).toHaveLength(1);
    expect(within(rows()[0]).getByText("/new")).toBeInTheDocument();
  });

  it("closes on Escape", async () => {
    serve(() => ({ status: 200, body: { items: [] } }));
    const onClose = vi.fn();
    render(<PreviewRequests sessionId="s1" onClose={onClose} />);
    await tick(0);
    fireEvent.keyDown(screen.getByRole("dialog"), { key: "Escape" });
    expect(onClose).toHaveBeenCalledTimes(1);
  });
});
