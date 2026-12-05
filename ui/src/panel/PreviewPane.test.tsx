import { act, fireEvent, render, screen, within } from "@testing-library/react";

import type { ErrorCode, Preview } from "../api/types.gen";
import { resources } from "../i18n/resources";
import { parsePort, PreviewPane } from "./PreviewPane";
import { POLL_MS } from "./usePreviews";

const en = resources.en.panel;

const LIST = "/api/sessions/s1/previews";
const ticketURL = (port: number) => `/api/sessions/s1/previews/${port}/ticket`;

const items: Preview[] = [
  {
    port: 5173,
    url: "https://flow-s1-5173.example.com/",
    listening: true,
    process: "node",
  },
  {
    port: 8081,
    url: "https://flow-s1-8081.example.com/",
    listening: true,
    shared: true,
    process: "api",
  },
  { port: 3000, url: "https://flow-s1-3000.example.com/", listening: false },
];

type Answer = { status: number; body: unknown };
type Handler = (
  method: string,
  url: string,
  body?: unknown,
) => Answer | Promise<Answer>;

function serve(handler: Handler) {
  const calls: string[] = [];
  vi.stubGlobal(
    "fetch",
    vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const method = init?.method ?? "GET";
      const url = String(input);
      calls.push(`${method} ${url}`);
      const body =
        typeof init?.body === "string" ? JSON.parse(init.body) : undefined;
      const a = await handler(method, url, body);
      return new Response(JSON.stringify(a.body), { status: a.status });
    }),
  );
  return calls;
}

const listOK: Handler = (method, url) => {
  if (method === "GET" && url === LIST) return { status: 200, body: { items } };
  throw new Error(`no answer for ${method} ${url}`);
};

const renderError = vi.fn((code: ErrorCode, onRetry: () => void) => (
  <button type="button" onClick={onRetry}>
    {`error:${code}`}
  </button>
));

function renderPane(over: Partial<Parameters<typeof PreviewPane>[0]> = {}) {
  const props = {
    sessionId: "s1",
    active: true,
    sandboxDown: false,
    renderError,
    ...over,
  };
  return { ...render(<PreviewPane {...props} />), props };
}

// flush lets the fetch promises settle (fake timers).
const flush = () =>
  act(async () => {
    await vi.advanceTimersByTimeAsync(0);
  });
const tick = (ms: number) =>
  act(async () => {
    await vi.advanceTimersByTimeAsync(ms);
  });

let hidden = false;
beforeAll(() => {
  Object.defineProperty(document, "hidden", {
    configurable: true,
    get: () => hidden,
  });
});
beforeEach(() => {
  vi.useFakeTimers();
  hidden = false;
});
afterEach(() => {
  vi.useRealTimers();
  vi.unstubAllGlobals();
  vi.restoreAllMocks();
  renderError.mockClear();
});

const gets = (calls: string[]) => calls.filter((c) => c === `GET ${LIST}`);

describe("parsePort", () => {
  it("takes 1 to 65535, digits only", () => {
    expect(parsePort(" 8080 ")).toBe(8080);
    expect(parsePort("1")).toBe(1);
    expect(parsePort("65535")).toBe(65535);
    for (const bad of ["", "0", "65536", "99999", "-1", "80.5", "1e3", "abc"]) {
      expect(parsePort(bad)).toBeNull();
    }
  });
});

describe("PreviewPane", () => {
  it("lists the ports raw, with process, shared and not listening", async () => {
    serve(listOK);
    renderPane();
    expect(screen.getByRole("status")).toHaveTextContent(en.previewLoading);
    await flush();
    const list = screen.getByRole("list", { name: en.portsLabel });
    const rows = within(list).getAllByRole("listitem");
    expect(rows).toHaveLength(3);
    expect(rows[0]).toHaveTextContent("5173");
    expect(rows[0]).toHaveTextContent("node");
    expect(within(rows[0]).queryByText(en.shared)).toBeNull();
    expect(within(rows[0]).queryByText(en.notListening)).toBeNull();
    // A port is an identifier: never 8'081.
    expect(within(rows[1]).getByText("8081")).toBeInTheDocument();
    expect(within(rows[1]).getByText(en.shared)).toBeInTheDocument();
    expect(within(rows[2]).getByText(en.notListening)).toBeInTheDocument();
    expect(
      within(rows[2]).getByRole("button", { name: "Open port 3000 here" }),
    ).toBeInTheDocument();
    expect(
      within(rows[2]).getByRole("button", {
        name: "Open port 3000 in a new tab",
      }),
    ).toBeInTheDocument();
  });

  it("says when nothing listens yet", async () => {
    serve(() => ({ status: 200, body: { items: [] } }));
    renderPane();
    await flush();
    expect(screen.getByText(en.previewEmpty)).toBeInTheDocument();
    expect(screen.getByRole("textbox", { name: en.portField })).toBeVisible();
  });

  it("polls every 3 s while active and visible, stops when hidden or inactive", async () => {
    const calls = serve(listOK);
    const { rerender, props } = renderPane();
    await flush();
    expect(gets(calls)).toHaveLength(1);
    await tick(POLL_MS - 1);
    expect(gets(calls)).toHaveLength(1);
    await tick(1);
    expect(gets(calls)).toHaveLength(2);
    await tick(POLL_MS);
    expect(gets(calls)).toHaveLength(3);

    // The page is hidden: no reads until it shows again, then one at once.
    hidden = true;
    act(() => {
      document.dispatchEvent(new Event("visibilitychange"));
    });
    await tick(POLL_MS * 3);
    expect(gets(calls)).toHaveLength(3);
    hidden = false;
    act(() => {
      document.dispatchEvent(new Event("visibilitychange"));
    });
    await flush();
    expect(gets(calls)).toHaveLength(4);

    // The tab is switched away.
    rerender(<PreviewPane {...props} active={false} />);
    await tick(POLL_MS * 3);
    expect(gets(calls)).toHaveLength(4);
    rerender(<PreviewPane {...props} active />);
    await flush();
    expect(gets(calls)).toHaveLength(5);
  });

  it("says previews are off on not_implemented and stops asking", async () => {
    const calls = serve(() => ({
      status: 501,
      body: { code: "not_implemented" },
    }));
    renderPane();
    await flush();
    expect(screen.getByText(en.previewOff)).toBeInTheDocument();
    await tick(POLL_MS * 3);
    expect(gets(calls)).toHaveLength(1);
  });

  it("hands errors and a stopped sandbox to the panel's error, retry reads again", async () => {
    let answer: Answer = { status: 500, body: { code: "internal" } };
    const calls = serve(() => answer);
    const { rerender, props } = renderPane();
    await flush();
    const retry = screen.getByRole("button", { name: "error:internal" });
    // An error stops the polling.
    await tick(POLL_MS * 2);
    expect(gets(calls)).toHaveLength(1);
    answer = { status: 200, body: { items } };
    fireEvent.click(retry);
    await flush();
    expect(gets(calls)).toHaveLength(2);
    expect(screen.getByRole("list", { name: en.portsLabel })).toBeVisible();

    rerender(<PreviewPane {...props} sandboxDown />);
    expect(
      screen.getByRole("button", { name: "error:sandbox_unavailable" }),
    ).toBeInTheDocument();
    await tick(POLL_MS * 2);
    expect(gets(calls)).toHaveLength(2);
  });

  it("opens the new tab inside the click, before the ticket arrives", async () => {
    let release: (a: Answer) => void = () => {};
    serve((method, url) => {
      if (method === "POST" && url === ticketURL(5173)) {
        return new Promise<Answer>((r) => {
          release = r;
        });
      }
      return listOK(method, url);
    });
    const win = {
      opener: {} as unknown,
      location: { href: "" },
      close: vi.fn(),
    };
    const open = vi
      .spyOn(window, "open")
      .mockReturnValue(win as unknown as Window);
    renderPane();
    await flush();
    fireEvent.click(
      screen.getByRole("button", { name: "Open port 5173 in a new tab" }),
    );
    expect(open).toHaveBeenCalledWith("", "_blank");
    expect(win.opener).toBeNull();
    expect(win.location.href).toBe("");
    await act(async () => {
      release({
        status: 200,
        body: { url: "https://t.example/x", expiresAt: "2026-12-04T10:00:00Z" },
      });
      await vi.advanceTimersByTimeAsync(0);
    });
    expect(win.location.href).toBe("https://t.example/x");
    expect(win.close).not.toHaveBeenCalled();
    expect(open).toHaveBeenCalledTimes(1);
  });

  it("closes the new tab and says why when the ticket is refused", async () => {
    serve((method, url) => {
      if (method === "POST" && url === ticketURL(8081)) {
        return { status: 409, body: { code: "session_archived" } };
      }
      return listOK(method, url);
    });
    const win = { opener: null, location: { href: "" }, close: vi.fn() };
    vi.spyOn(window, "open").mockReturnValue(win as unknown as Window);
    renderPane();
    await flush();
    fireEvent.click(
      screen.getByRole("button", { name: "Open port 8081 in a new tab" }),
    );
    await flush();
    expect(win.close).toHaveBeenCalled();
    expect(screen.getByRole("alert")).toHaveTextContent(en.openFailed);
    expect(screen.getByRole("alert")).toHaveTextContent(
      resources.en.errors.session_archived,
    );
  });

  it("says a blocked new tab and does not open it again later", async () => {
    const calls = serve(listOK);
    const open = vi.spyOn(window, "open").mockReturnValue(null);
    renderPane();
    await flush();
    fireEvent.click(
      screen.getByRole("button", { name: "Open port 5173 in a new tab" }),
    );
    await flush();
    expect(open).toHaveBeenCalledTimes(1);
    expect(screen.getByRole("alert")).toHaveTextContent(en.openFailed);
    expect(screen.getByRole("alert")).toHaveTextContent(en.popupBlocked);
    expect(calls).not.toContain(`POST ${ticketURL(5173)}`);
  });

  it("checks the typed port, opens it and reads the list again", async () => {
    const posted: unknown[] = [];
    const calls = serve((method, url, body) => {
      if (method === "POST" && url === LIST) {
        posted.push(body);
        return {
          status: 201,
          body: { port: 8080, url: "https://flow-s1-8080.example.com/" },
        };
      }
      return listOK(method, url);
    });
    renderPane();
    await flush();
    const field = screen.getByRole("textbox", { name: en.portField });
    const submit = screen.getByRole("button", { name: en.openByNumber });
    for (const bad of ["0", "65536", "abc", ""]) {
      fireEvent.change(field, { target: { value: bad } });
      fireEvent.click(submit);
      expect(screen.getByRole("alert")).toHaveTextContent(en.portInvalid);
      expect(field).toHaveAttribute("aria-invalid", "true");
    }
    expect(posted).toEqual([]);
    fireEvent.change(field, { target: { value: "8080" } });
    expect(screen.queryByRole("alert")).toBeNull();
    fireEvent.click(submit);
    await flush();
    expect(posted).toEqual([{ port: 8080 }]);
    expect(field).toHaveValue("");
    expect(gets(calls)).toHaveLength(2);
  });

  it("shows a port in a frame, reloads with a fresh ticket, goes back", async () => {
    let n = 0;
    const calls = serve((method, url) => {
      if (method === "POST" && url === ticketURL(5173)) {
        n++;
        return {
          status: 200,
          body: { url: `https://t.example/${n}`, expiresAt: "x" },
        };
      }
      return listOK(method, url);
    });
    renderPane();
    await flush();
    fireEvent.click(
      screen.getByRole("button", { name: "Open port 5173 here" }),
    );
    expect(screen.getByRole("status")).toHaveTextContent(en.frameLoading);
    await flush();
    const frame = screen.getByTitle("Preview of port 5173");
    expect(frame.tagName).toBe("IFRAME");
    expect(frame).toHaveAttribute("src", "https://t.example/1");
    expect(frame).toHaveAttribute(
      "sandbox",
      "allow-scripts allow-same-origin allow-forms allow-popups allow-modals allow-downloads",
    );
    expect(screen.getByLabelText(en.previewUrl)).toHaveTextContent(
      "https://flow-s1-5173.example.com/",
    );
    // No list reads behind the frame.
    await tick(POLL_MS * 2);
    expect(gets(calls)).toHaveLength(1);

    fireEvent.click(screen.getByRole("button", { name: en.reloadPreview }));
    await flush();
    expect(screen.getByTitle("Preview of port 5173")).toHaveAttribute(
      "src",
      "https://t.example/2",
    );

    fireEvent.click(screen.getByRole("button", { name: en.backToList }));
    expect(screen.queryByTitle("Preview of port 5173")).toBeNull();
    await flush();
    expect(gets(calls)).toHaveLength(2);
    expect(screen.getByRole("list", { name: en.portsLabel })).toBeVisible();
  });

  it("says a refused frame ticket and retries it", async () => {
    let refuse = true;
    serve((method, url) => {
      if (method === "POST" && url === ticketURL(5173)) {
        return refuse
          ? { status: 503, body: { code: "sandbox_unavailable" } }
          : {
              status: 200,
              body: { url: "https://t.example/ok", expiresAt: "x" },
            };
      }
      return listOK(method, url);
    });
    renderPane();
    await flush();
    fireEvent.click(
      screen.getByRole("button", { name: "Open port 5173 here" }),
    );
    await flush();
    expect(screen.getByRole("alert")).toHaveTextContent(en.openFailed);
    refuse = false;
    fireEvent.click(screen.getByRole("button", { name: en.retry }));
    await flush();
    expect(screen.getByTitle("Preview of port 5173")).toHaveAttribute(
      "src",
      "https://t.example/ok",
    );
  });
});
