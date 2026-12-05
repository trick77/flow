import { act, fireEvent, render, screen, within } from "@testing-library/react";

import type { PreviewRequest } from "../api/types.gen";
import { resources } from "../i18n/resources";
import { PreviewButton } from "./PreviewButton";
import { PreviewProvider } from "./PreviewContext";
import {
  FIRST_TAIL,
  PreviewRequests,
  PreviewRequestsDialog,
} from "./PreviewRequests";
import { POLL_MS } from "./usePreviews";

const en = resources.en.preview;

const LOG = "/api/sessions/s1/preview-log";

type Answer = { status: number; body: unknown };
type Handler = (method: string, url: string) => Answer | Promise<Answer>;

function serve(handler: Handler) {
  const calls: string[] = [];
  vi.stubGlobal(
    "fetch",
    vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const method = init?.method ?? "GET";
      const url = String(input);
      calls.push(`${method} ${url}`);
      const a = await handler(method, url);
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

const flush = () =>
  act(async () => {
    await vi.advanceTimersByTimeAsync(0);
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
  vi.restoreAllMocks();
});

const rows = () => screen.getAllByRole("row").slice(1);

describe("PreviewRequests", () => {
  it("shows the rows, an error's status coloured", async () => {
    serve(() => ({
      status: 200,
      body: {
        items: [
          req(1, "/"),
          req(2, "/src/main.tsx", 502),
          req(3, "/missing", 404),
        ],
      },
    }));
    render(<PreviewRequests sessionId="s1" onClose={() => {}} />);
    await flush();
    const dialog = screen.getByRole("dialog", { name: en.requestsTitle });
    expect(dialog).toHaveAttribute("aria-modal", "true");
    expect(rows()).toHaveLength(3);
    const bad = within(rows()[1]);
    expect(bad.getByText("/src/main.tsx")).toHaveAttribute(
      "title",
      "/src/main.tsx",
    );
    expect(bad.getByText("502")).toHaveClass("pvr-st-5");
    expect(within(rows()[2]).getByText("404")).toHaveClass("pvr-st-4");
    expect(within(rows()[0]).getByText("200")).not.toHaveClass("pvr-st-4");
    expect(within(rows()[0]).getByText(":5173")).toBeInTheDocument();
  });

  it("reads the server's errors ring on the toggle, from scratch", async () => {
    const calls = serve((_, url) => {
      if (url === `${LOG}?tail=${FIRST_TAIL}`) {
        return {
          status: 200,
          body: { items: [req(1, "/"), req(2, "/a", 500), req(3, "/b")] },
        };
      }
      if (url === `${LOG}?tail=${FIRST_TAIL}&errors=true`) {
        // An old error the recent ring lost, and the recent one.
        return {
          status: 200,
          body: { items: [req(1, "/old", 502), req(2, "/a", 500)] },
        };
      }
      if (url === `${LOG}?after=2&errors=true`) {
        return { status: 200, body: { items: [req(9, "/new", 404)] } };
      }
      return { status: 200, body: { items: [] } };
    });
    const last = () => calls[calls.length - 1];
    render(<PreviewRequests sessionId="s1" onClose={() => {}} />);
    await flush();
    expect(rows()).toHaveLength(3);
    const toggle = screen.getByRole("button", { name: en.requestsErrorsOnly });
    expect(toggle).toHaveAttribute("aria-pressed", "false");
    fireEvent.click(toggle);
    expect(toggle).toHaveAttribute("aria-pressed", "true");
    await flush();
    expect(last()).toBe(`GET ${LOG}?tail=${FIRST_TAIL}&errors=true`);
    expect(rows()).toHaveLength(2);
    expect(within(rows()[0]).getByText("/old")).toBeInTheDocument();
    await tick(POLL_MS);
    expect(last()).toBe(`GET ${LOG}?after=2&errors=true`);
    expect(rows()).toHaveLength(3);
    expect(within(rows()[2]).getByText("/new")).toBeInTheDocument();

    fireEvent.click(toggle);
    await flush();
    expect(last()).toBe(`GET ${LOG}?tail=${FIRST_TAIL}`);
    expect(rows()).toHaveLength(3);
    expect(within(rows()[0]).getByText("/")).toBeInTheDocument();
  });

  it("reads the tail first, then polls after the last seq", async () => {
    const calls = serve((_, url) => {
      if (url === `${LOG}?tail=${FIRST_TAIL}`) {
        return { status: 200, body: { items: [req(7, "/"), req(8, "/x")] } };
      }
      if (url === `${LOG}?after=8`) {
        return { status: 200, body: { items: [req(9, "/y", 503)] } };
      }
      return { status: 200, body: { items: [] } };
    });
    render(<PreviewRequests sessionId="s1" onClose={() => {}} />);
    await flush();
    expect(calls).toEqual([`GET ${LOG}?tail=${FIRST_TAIL}`]);
    await tick(POLL_MS);
    expect(calls[1]).toBe(`GET ${LOG}?after=8`);
    expect(rows()).toHaveLength(3);
    await tick(POLL_MS);
    expect(calls[2]).toBe(`GET ${LOG}?after=9`);
    expect(rows()).toHaveLength(3);
  });

  it("says so when empty and when the read fails", async () => {
    let fail = false;
    serve(() =>
      fail
        ? { status: 500, body: { code: "internal" } }
        : { status: 200, body: { items: [] } },
    );
    render(<PreviewRequests sessionId="s1" onClose={() => {}} />);
    await flush();
    expect(screen.getByText(en.requestsEmpty)).toBeInTheDocument();
    fail = true;
    await tick(POLL_MS);
    expect(screen.getByRole("alert")).toHaveTextContent(en.requestsFailed);
  });

  it("opens from the Preview menu, which it closes", async () => {
    serve((_, url) =>
      url === "/api/sessions/s1/previews"
        ? { status: 200, body: { items: [] } }
        : { status: 200, body: { items: [req(1, "/")] } },
    );
    render(<PreviewButton sessionId="s1" sandboxWarm />);
    await flush();
    const button = screen.getByRole("button", {
      name: new RegExp(`^${en.button}`),
    });
    fireEvent.click(button);
    const row = screen.getByRole("menuitem", {
      name: new RegExp(`^${en.requests}`),
    });
    expect(row).toHaveTextContent(en.requestsShow);
    fireEvent.click(row);
    expect(screen.queryByRole("menu")).toBeNull();
    await flush();
    expect(screen.getByRole("dialog")).toBeInTheDocument();
    expect(rows()).toHaveLength(1);
    fireEvent.keyDown(screen.getByRole("dialog"), { key: "Escape" });
    expect(screen.queryByRole("dialog")).toBeNull();
    expect(button).toHaveAttribute("aria-expanded", "false");
    expect(button).toHaveFocus();
  });

  it("reads the tail again when the log is another one (seqs start over)", async () => {
    // Flow restarted between two reads: the new log's seqs start at 1.
    let name = "aaaa";
    const calls = serve((_, url) => {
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
    await flush();
    expect(rows()).toHaveLength(2);
    name = "bbbb";
    await tick(POLL_MS);
    expect(calls.slice(-2)).toEqual([
      `GET ${LOG}?after=8`,
      `GET ${LOG}?tail=${FIRST_TAIL}`,
    ]);
    expect(rows()).toHaveLength(1);
    expect(within(rows()[0]).getByText("/new")).toBeInTheDocument();
    await tick(POLL_MS);
    expect(calls[calls.length - 1]).toBe(`GET ${LOG}?after=1`);
  });

  it("stays open under the provider when the button goes (sandbox stops)", async () => {
    // The button's cold read (tail=1) finds nothing: no chip stands in.
    serve((_, url) =>
      url === "/api/sessions/s1/previews"
        ? { status: 200, body: { items: [] } }
        : url === `${LOG}?tail=1`
          ? { status: 200, body: { log: "", items: [] } }
          : { status: 200, body: { log: "aaaa", items: [req(1, "/")] } },
    );
    const view = (warm: boolean) => (
      <PreviewProvider sessionId="s1" enabled={warm}>
        <PreviewButton sessionId="s1" sandboxWarm={warm} />
        <PreviewRequestsDialog sessionId="s1" />
      </PreviewProvider>
    );
    const { rerender } = render(view(true));
    await flush();
    const button = screen.getByRole("button", {
      name: new RegExp(`^${en.button}`),
    });
    fireEvent.click(button);
    fireEvent.click(
      screen.getByRole("menuitem", { name: new RegExp(`^${en.requests}`) }),
    );
    expect(screen.queryByRole("menu")).toBeNull();
    await flush();
    expect(screen.getByRole("dialog")).toBeInTheDocument();
    rerender(view(false));
    await flush();
    expect(
      screen.queryByRole("button", { name: new RegExp(`^${en.button}`) }),
    ).toBeNull();
    expect(screen.getByRole("dialog")).toBeInTheDocument();
    expect(rows()).toHaveLength(1);
    fireEvent.click(screen.getByRole("button", { name: en.requestsClose }));
    expect(screen.queryByRole("dialog")).toBeNull();
  });

  it("closes on Escape and on the close button", async () => {
    serve(() => ({ status: 200, body: { items: [] } }));
    const onClose = vi.fn();
    render(<PreviewRequests sessionId="s1" onClose={onClose} />);
    await flush();
    const close = screen.getByRole("button", { name: en.requestsClose });
    expect(close).toHaveFocus();
    fireEvent.keyDown(screen.getByRole("dialog"), { key: "Escape" });
    expect(onClose).toHaveBeenCalledTimes(1);
    fireEvent.click(close);
    expect(onClose).toHaveBeenCalledTimes(2);
  });
});
