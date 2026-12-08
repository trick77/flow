import { act, fireEvent, render, screen, within } from "@testing-library/react";

import type { Preview } from "../api/types.gen";
import { resources } from "../i18n/resources";
import { Notifications, resetNotices } from "../notify";
import { PreviewAskNotice, PreviewButton } from "./PreviewButton";
import { PreviewProvider } from "./PreviewContext";
import { PreviewRequestsDialog } from "./PreviewRequests";
import { POLL_MS, RETRY_MAX_MS, RETRY_MS, retryDelay } from "./usePreviews";

const en = resources.en.preview;

const LIST = "/api/sessions/s1/previews";
const ticketURL = (port: number) => `/api/sessions/s1/previews/${port}/ticket`;

const vite: Preview = {
  port: 5173,
  url: "https://preview-s1-5173.example.com/",
  listening: true,
  process: "node",
};
const api: Preview = {
  port: 8081,
  url: "https://preview-s1-8081.example.com/",
  listening: true,
  shared: true,
  process: "api",
};
const silent: Preview = {
  port: 3000,
  url: "https://preview-s1-3000.example.com/",
  listening: false,
};

const stray: Preview = {
  port: 8765,
  url: "https://preview-s1-8765.example.com/",
  listening: true,
  stray: true,
  process: "python3",
};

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

const list =
  (items: Preview[], more?: Handler): Handler =>
  (method, url, body) => {
    if (method === "GET" && url === LIST) {
      return { status: 200, body: { items } };
    }
    if (more) return more(method, url, body);
    throw new Error(`no answer for ${method} ${url}`);
  };

const ticket = (url: string): Answer => ({
  status: 200,
  body: { url, expiresAt: "2026-12-05T10:00:00Z" },
});

function fakeWindow() {
  return { opener: {} as unknown, location: { href: "" }, close: vi.fn() };
}

type Props = Parameters<typeof PreviewButton>[0];
function renderButton(over: Partial<Props> = {}) {
  const props: Props = { sessionId: "s1", sandboxWarm: true, ...over };
  return { ...render(<PreviewButton {...props} />), props };
}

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
  // Failures and the ask's notice show in the app's notices.
  render(<Notifications />);
});
afterEach(() => {
  act(() => resetNotices());
  vi.useRealTimers();
  vi.unstubAllGlobals();
  vi.restoreAllMocks();
});

const gets = (calls: string[]) => calls.filter((c) => c === `GET ${LIST}`);
const previewButton = () =>
  screen.getByRole("button", { name: new RegExp(`^${en.button}`) });

describe("PreviewButton", () => {
  it("shows the one listening port by number", async () => {
    serve(list([vite, silent]));
    renderButton();
    await flush();
    const b = previewButton();
    expect(b).toHaveTextContent(`${en.button}:5173`);
    expect(b).toHaveAttribute("aria-haspopup", "menu");
    expect(b).toHaveAttribute("aria-expanded", "false");
  });

  it("shows the count with several ports, files counted like ports", async () => {
    serve(list([vite, api]));
    const { rerender, props } = renderButton();
    await flush();
    expect(previewButton()).toHaveTextContent(`${en.button}2`);
    rerender(
      <PreviewButton
        {...props}
        files={[{ label: "Report", path: "/out/report.html" }]}
      />,
    );
    expect(previewButton()).toHaveTextContent(`${en.button}3`);
  });

  it("leaves a stray out of its rows and count", async () => {
    serve(list([vite, stray]));
    const one = renderButton();
    await flush();
    expect(previewButton()).toHaveTextContent(`${en.button}:5173`);
    fireEvent.click(previewButton());
    const rows = within(
      screen.getByRole("menu", { name: en.listLabel }),
    ).getAllByRole("menuitem");
    expect(rows).toHaveLength(1);
    expect(rows[0]).toHaveTextContent(":5173");
    one.unmount();

    serve(list([stray]));
    renderButton();
    await flush();
    expect(previewButton()).toHaveClass("pv-btn-idle");
    fireEvent.click(previewButton());
    expect(screen.getByText(en.nothingRunning)).toBeInTheDocument();
  });

  it("reads the ports again once it opened one", async () => {
    const calls = serve(
      list([vite], (method, url) => {
        if (method === "POST" && url === ticketURL(5173)) {
          return ticket("https://t.example/5173");
        }
        throw new Error(`no answer for ${method} ${url}`);
      }),
    );
    vi.spyOn(window, "open").mockReturnValue(fakeWindow() as unknown as Window);
    renderButton();
    await flush();
    expect(gets(calls)).toHaveLength(1);
    fireEvent.click(previewButton());
    fireEvent.click(screen.getByRole("menuitem", { name: /:5173/ }));
    await flush();
    expect(gets(calls)).toHaveLength(2);
  });

  it("is muted with nothing listening, listing a port that waits", async () => {
    serve(list([silent]));
    renderButton();
    await flush();
    const b = previewButton();
    expect(b).toHaveClass("pv-btn-idle");
    expect(b.textContent).toBe(en.button);
    expect(b.querySelector(".pv-dot")).toBeNull();
    fireEvent.click(b);
    const rows = within(
      screen.getByRole("menu", { name: en.listLabel }),
    ).getAllByRole("menuitem");
    expect(rows).toHaveLength(1);
    expect(rows[0]).toHaveTextContent(":3000");
    expect(rows[0]).toHaveTextContent(en.notListening);
    expect(screen.queryByText(en.nothingRunning)).toBeNull();
  });

  it("says nothing runs when there is nothing at all", async () => {
    serve(list([]));
    renderButton();
    await flush();
    fireEvent.click(previewButton());
    expect(screen.getByText(en.nothingRunning)).toBeInTheDocument();
    expect(screen.getByRole("textbox", { name: en.portField })).toBeVisible();
  });

  it("renders nothing with previews off or a cold sandbox", async () => {
    const calls = serve(() => ({
      status: 501,
      body: { code: "not_implemented" },
    }));
    const b = renderButton({
      files: [{ label: "Report", path: "/out/report.html" }],
    });
    await flush();
    expect(b.container).toBeEmptyDOMElement();
    await tick(POLL_MS * 3);
    expect(gets(calls)).toHaveLength(1);
    b.unmount();

    const none = serve(list([vite]));
    const c = renderButton({ sandboxWarm: false });
    await tick(POLL_MS * 2);
    expect(c.container).toBeEmptyDOMElement();
    expect(gets(none)).toEqual([]);
  });

  it("polls every 3 s while shown and warm and the page visible", async () => {
    const calls = serve(list([vite]));
    const { rerender, props } = renderButton();
    await flush();
    expect(gets(calls)).toHaveLength(1);
    await tick(POLL_MS - 1);
    expect(gets(calls)).toHaveLength(1);
    await tick(1);
    expect(gets(calls)).toHaveLength(2);

    hidden = true;
    act(() => {
      document.dispatchEvent(new Event("visibilitychange"));
    });
    await tick(POLL_MS * 3);
    expect(gets(calls)).toHaveLength(2);
    hidden = false;
    act(() => {
      document.dispatchEvent(new Event("visibilitychange"));
    });
    await flush();
    expect(gets(calls)).toHaveLength(3);

    rerender(<PreviewButton {...props} shown={false} />);
    await tick(POLL_MS * 3);
    expect(gets(calls)).toHaveLength(3);
    expect(screen.queryByRole("button")).toBeNull();
    rerender(<PreviewButton {...props} shown />);
    await flush();
    expect(gets(calls)).toHaveLength(4);
  });

  it("says a read error in its list and reads again on Try again", async () => {
    let answer: Answer = { status: 503, body: { code: "sandbox_unavailable" } };
    const calls = serve(() => answer);
    const { container } = renderButton();
    await flush();
    // One failure is a blip: nothing shown yet; the second says so.
    expect(container).toBeEmptyDOMElement();
    await tick(RETRY_MS);
    expect(gets(calls)).toHaveLength(2);
    fireEvent.click(previewButton());
    expect(screen.getByRole("alert")).toHaveTextContent(en.readFailed);
    answer = { status: 200, body: { items: [vite] } };
    fireEvent.click(screen.getByRole("button", { name: en.retry }));
    await flush();
    expect(gets(calls)).toHaveLength(3);
    expect(previewButton()).toHaveTextContent(":5173");
    expect(screen.queryByText(en.readFailed)).toBeNull();
  });

  it("keeps reading after failures, backing off up to 30 s", async () => {
    let answer: Answer = { status: 503, body: { code: "sandbox_unavailable" } };
    const calls = serve(() => answer);
    renderButton();
    await flush();
    expect(gets(calls)).toHaveLength(1);
    // 3 s, 6 s, 12 s, 24 s, then 30 s.
    for (const [wait, n] of [
      [3000, 2],
      [6000, 3],
      [12000, 4],
      [24000, 5],
      [30000, 6],
      [30000, 7],
    ] as const) {
      await tick(wait - 1);
      expect(gets(calls)).toHaveLength(n - 1);
      await tick(1);
      expect(gets(calls)).toHaveLength(n);
    }
    expect(retryDelay(10)).toBe(30000);
    // A success resets it: the next read comes after the normal poll.
    answer = { status: 200, body: { items: [vite] } };
    await tick(30000);
    expect(previewButton()).toHaveTextContent(":5173");
    const after = gets(calls).length;
    answer = { status: 503, body: { code: "sandbox_unavailable" } };
    await tick(POLL_MS);
    expect(gets(calls)).toHaveLength(after + 1);
    // One failure after a success keeps the button as it was.
    expect(previewButton()).toHaveTextContent(":5173");
    await tick(RETRY_MS);
    expect(gets(calls)).toHaveLength(after + 2);
    expect(previewButton()).not.toHaveTextContent(":5173");
  });

  it("stops reading for good when previews are off", async () => {
    const calls = serve(() => ({
      status: 501,
      body: { code: "not_implemented" },
    }));
    const { container } = renderButton();
    await flush();
    await tick(RETRY_MAX_MS * 2);
    expect(gets(calls)).toHaveLength(1);
    expect(container).toBeEmptyDOMElement();
  });

  it("lists files and listening ports, opens one in a new tab and closes", async () => {
    let release: (a: Answer) => void = () => {};
    const calls = serve(
      list([vite, api, silent], (method, url) => {
        if (method === "POST" && url === ticketURL(8081)) {
          return new Promise<Answer>((r) => {
            release = r;
          });
        }
        throw new Error(`no answer for ${method} ${url}`);
      }),
    );
    const win = fakeWindow();
    const open = vi
      .spyOn(window, "open")
      .mockReturnValue(win as unknown as Window);
    renderButton({ files: [{ label: "Report", path: "/out/report.html" }] });
    await flush();
    fireEvent.click(previewButton());
    expect(previewButton()).toHaveAttribute("aria-expanded", "true");
    const menu = screen.getByRole("menu", { name: en.listLabel });
    const rows = within(menu).getAllByRole("menuitem");
    expect(rows).toHaveLength(4);
    expect(rows[0]).toHaveFocus();
    // A port that does not listen yet stays listed, marked.
    expect(rows[3]).toHaveTextContent(":3000");
    expect(rows[3]).toHaveTextContent(en.notListening);
    expect(rows[2]).not.toHaveTextContent(en.notListening);
    expect(rows[0]).toHaveTextContent("Report");
    expect(rows[0]).toHaveTextContent("/out/report.html");
    // A port is an identifier: never 8'081.
    expect(rows[1]).toHaveTextContent(":5173");
    expect(rows[1]).toHaveTextContent("node");
    expect(within(rows[1]).queryByText(en.shared)).toBeNull();
    expect(rows[2]).toHaveTextContent(":8081");
    expect(within(rows[2]).getByText(en.shared)).toHaveAttribute(
      "title",
      en.sharedHint,
    );
    for (const r of rows) expect(r).toHaveTextContent(en.open);

    fireEvent.keyDown(rows[0], { key: "ArrowDown" });
    expect(rows[1]).toHaveFocus();
    fireEvent.keyDown(rows[1], { key: "ArrowUp" });
    // Up from the first row wraps to the popup's last row, Requests, under
    // the list.
    fireEvent.keyDown(rows[0], { key: "ArrowUp" });
    const requests = screen.getByRole("menuitem", {
      name: new RegExp(`^${en.requests}`),
    });
    expect(requests).toHaveFocus();
    fireEvent.keyDown(requests, { key: "ArrowUp" });
    expect(rows[3]).toHaveFocus();

    fireEvent.click(rows[2]);
    expect(open).toHaveBeenCalledWith("", "_blank");
    expect(win.opener).toBeNull();
    await act(async () => {
      release(ticket("https://t.example/8081"));
      await vi.advanceTimersByTimeAsync(0);
    });
    expect(win.location.href).toBe("https://t.example/8081");
    expect(screen.queryByRole("menu")).toBeNull();
    expect(previewButton()).toHaveFocus();
    expect(calls).toContain(`POST ${ticketURL(8081)}`);
  });

  it("opens a file through port 0 with its path", async () => {
    const calls = serve(
      list([vite], (method, url) => {
        if (method === "POST" && url.startsWith(ticketURL(0))) {
          return ticket("https://t.example/f");
        }
        throw new Error(`no answer for ${method} ${url}`);
      }),
    );
    vi.spyOn(window, "open").mockReturnValue(fakeWindow() as unknown as Window);
    renderButton({ files: [{ label: "Report", path: "/out/r.html" }] });
    await flush();
    fireEvent.click(previewButton());
    fireEvent.click(screen.getByRole("menuitem", { name: /Report/ }));
    await flush();
    expect(calls).toContain(`POST ${ticketURL(0)}?to=%2Fout%2Fr.html`);
  });

  it("says a blocked tab or a refused ticket in the list", async () => {
    serve(
      list([vite, api], (method, url) => {
        if (method === "POST" && url === ticketURL(8081)) {
          return { status: 409, body: { code: "session_archived" } };
        }
        throw new Error(`no answer for ${method} ${url}`);
      }),
    );
    const open = vi.spyOn(window, "open").mockReturnValue(null);
    renderButton();
    await flush();
    fireEvent.click(previewButton());
    fireEvent.click(screen.getByRole("menuitem", { name: /:5173/ }));
    await flush();
    expect(screen.getByRole("alert")).toHaveTextContent(en.popupBlocked);
    expect(
      screen.getByRole("menu", { name: en.listLabel }),
    ).toBeInTheDocument();

    const win = fakeWindow();
    open.mockReturnValue(win as unknown as Window);
    fireEvent.click(screen.getByRole("menuitem", { name: /:8081/ }));
    await flush();
    expect(win.close).toHaveBeenCalled();
    const alerts = screen.getAllByRole("alert");
    const refused = alerts[alerts.length - 1];
    expect(refused).toHaveTextContent(en.openFailed);
    expect(refused).toHaveTextContent(resources.en.errors.session_archived);
    // Closing the notice is no press outside the list: it stays open.
    const close = within(refused).getByRole("button", {
      name: resources.en.notify.dismiss,
    });
    fireEvent.mouseDown(close);
    fireEvent.click(close);
    expect(screen.queryByRole("alert")).toBeNull();
    expect(
      screen.getByRole("menu", { name: en.listLabel }),
    ).toBeInTheDocument();
  });

  it("checks the typed port, adds it, opens it inside the submit", async () => {
    const posted: unknown[] = [];
    let release: (a: Answer) => void = () => {};
    const calls = serve(
      list([vite], (method, url, body) => {
        if (method === "POST" && url === LIST) {
          posted.push(body);
          return {
            status: 201,
            body: { port: 8080, url: "https://preview-s1-8080.example.com/" },
          };
        }
        if (method === "POST" && url === ticketURL(8080)) {
          return new Promise<Answer>((r) => {
            release = r;
          });
        }
        throw new Error(`no answer for ${method} ${url}`);
      }),
    );
    const win = fakeWindow();
    const open = vi
      .spyOn(window, "open")
      .mockReturnValue(win as unknown as Window);
    renderButton();
    await flush();
    fireEvent.click(previewButton());
    const field = screen.getByRole("textbox", { name: en.portField });
    expect(field).toHaveAttribute("placeholder", en.portPlaceholder);
    const submit = screen.getByRole("button", { name: en.openPort });
    for (const bad of ["0", "65536", "abc", ""]) {
      fireEvent.change(field, { target: { value: bad } });
      fireEvent.click(submit);
      // Said at the field, not in the notices.
      const alert = screen.getByRole("alert");
      expect(alert).toHaveTextContent(en.portInvalid);
      expect(alert.closest(".sb-toast")).toBeNull();
      expect(field).toHaveAttribute("aria-invalid", "true");
      expect(field).toHaveAttribute("aria-describedby", alert.id);
    }
    expect(open).not.toHaveBeenCalled();
    fireEvent.change(field, { target: { value: "8080" } });
    expect(screen.queryByRole("alert")).toBeNull();
    expect(field).toHaveAttribute("aria-invalid", "false");
    // Arrows in the field stay in the field.
    act(() => field.focus());
    fireEvent.keyDown(field, { key: "ArrowDown" });
    expect(field).toHaveFocus();
    fireEvent.click(submit);
    expect(open).toHaveBeenCalledTimes(1);
    await flush();
    expect(posted).toEqual([{ port: 8080 }]);
    await act(async () => {
      release(ticket("https://t.example/8080"));
      await vi.advanceTimersByTimeAsync(0);
    });
    expect(win.location.href).toBe("https://t.example/8080");
    expect(gets(calls)).toHaveLength(2);
    expect(screen.queryByRole("menu")).toBeNull();
  });

  it("closes on Escape and on a click outside, focus back on the button", async () => {
    serve(list([vite]));
    render(
      <>
        <PreviewButton sessionId="s1" sandboxWarm />
        <p>outside</p>
      </>,
    );
    await flush();
    fireEvent.click(previewButton());
    const row = screen.getByRole("menuitem", { name: /:5173/ });
    expect(row).toHaveFocus();
    fireEvent.keyDown(row, { key: "Escape" });
    expect(screen.queryByRole("menu")).toBeNull();
    expect(previewButton()).toHaveFocus();

    fireEvent.click(previewButton());
    expect(
      screen.getByRole("menu", { name: en.listLabel }),
    ).toBeInTheDocument();
    act(() => (document.activeElement as HTMLElement).blur());
    fireEvent.mouseDown(screen.getByText("outside"));
    expect(screen.queryByRole("menu")).toBeNull();
    await tick(0);
    expect(previewButton()).toHaveFocus();

    // The button toggles it.
    fireEvent.click(previewButton());
    fireEvent.mouseDown(previewButton());
    fireEvent.click(previewButton());
    expect(screen.queryByRole("menu")).toBeNull();
  });
});

describe("PreviewButton while the sandbox does not run", () => {
  const LOG = "/api/sessions/s1/preview-log?tail=1";
  const TAIL = "/api/sessions/s1/preview-log?tail=200";
  const req = {
    seq: 3,
    at: "2026-12-05T09:00:00Z",
    method: "GET",
    path: "/",
    port: 5173,
    status: 503,
    durationMs: 2,
  };
  const logOf = (items: unknown[]): Answer => ({
    status: 200,
    body: { log: items.length ? "l1" : "", items },
  });
  const logs = (calls: string[]) =>
    calls.filter((c) => c.includes("/preview-log"));

  it("shows a muted chip whose list opens the Requests dialog", async () => {
    const calls = serve((method, url) => {
      if (method === "GET" && url.startsWith("/api/sessions/s1/preview-log")) {
        return logOf([req]);
      }
      throw new Error(`no answer for ${method} ${url}`);
    });
    render(
      <PreviewProvider sessionId="s1" enabled={false}>
        <PreviewButton sessionId="s1" sandboxWarm={false} />
        <PreviewRequestsDialog sessionId="s1" />
      </PreviewProvider>,
    );
    await flush();
    expect(logs(calls)).toEqual([`GET ${LOG}`]);
    expect(gets(calls)).toEqual([]);
    const b = previewButton();
    expect(b).toHaveClass("pv-btn-idle");
    expect(b.textContent).toBe(en.button);
    expect(b).toHaveAttribute("title", en.sandboxDown);
    fireEvent.click(b);
    expect(b).toHaveAttribute("aria-expanded", "true");
    // No port list, no port field: just Requests.
    expect(screen.queryByRole("menu", { name: en.listLabel })).toBeNull();
    expect(screen.queryByRole("textbox")).toBeNull();
    expect(screen.queryByRole("status")).toBeNull();
    const rows = within(
      screen.getByRole("menu", { name: en.requestsTitle }),
    ).getAllByRole("menuitem");
    expect(rows).toHaveLength(1);
    expect(rows[0]).toHaveTextContent(en.requests);
    expect(rows[0]).toHaveFocus();
    fireEvent.click(rows[0]);
    await flush();
    expect(screen.queryByRole("menu")).toBeNull();
    expect(
      screen.getByRole("dialog", { name: en.requestsTitle }),
    ).toBeInTheDocument();
    expect(calls).toContain(`GET ${TAIL}`);
  });

  it("opens the dialog in place without a provider", async () => {
    serve((method, url) => {
      if (method === "GET" && url.startsWith("/api/sessions/s1/preview-log")) {
        return logOf([req]);
      }
      throw new Error(`no answer for ${method} ${url}`);
    });
    renderButton({ sandboxWarm: false });
    await flush();
    fireEvent.click(previewButton());
    fireEvent.click(screen.getByRole("menuitem", { name: /^Requests/ }));
    await flush();
    expect(
      screen.getByRole("dialog", { name: en.requestsTitle }),
    ).toBeInTheDocument();
  });

  it("renders nothing with an empty log or previews off, reading once", async () => {
    const empty = serve(() => logOf([]));
    const a = renderButton({ sandboxWarm: false });
    await tick(POLL_MS * 3);
    expect(a.container).toBeEmptyDOMElement();
    expect(logs(empty)).toEqual([`GET ${LOG}`]);
    a.unmount();

    const off = serve(() => ({
      status: 501,
      body: { code: "not_implemented" },
    }));
    const b = renderButton({ sandboxWarm: false });
    await tick(POLL_MS * 3);
    expect(b.container).toBeEmptyDOMElement();
    expect(logs(off)).toEqual([`GET ${LOG}`]);
  });

  it("reads again when shown again, and gives way to the warm button", async () => {
    let warm = false;
    const calls = serve((method, url) => {
      if (method === "GET" && url === LOG) return logOf([req]);
      if (method === "GET" && url === LIST && warm) {
        return { status: 200, body: { items: [vite] } };
      }
      throw new Error(`no answer for ${method} ${url}`);
    });
    const { rerender, props } = renderButton({ sandboxWarm: false });
    await flush();
    expect(previewButton()).toHaveClass("pv-btn-idle");
    rerender(<PreviewButton {...props} shown={false} />);
    expect(screen.queryByRole("button")).toBeNull();
    rerender(<PreviewButton {...props} shown />);
    await flush();
    expect(logs(calls)).toHaveLength(2);
    expect(previewButton()).toHaveClass("pv-btn-idle");

    warm = true;
    rerender(<PreviewButton {...props} sandboxWarm />);
    await flush();
    expect(previewButton()).toHaveTextContent(`${en.button}:5173`);
    expect(previewButton()).not.toHaveClass("pv-btn-idle");
    await tick(POLL_MS * 2);
    expect(logs(calls)).toHaveLength(2);
  });
});

describe("PreviewAskNotice", () => {
  it("says once, outside the button, that the ask waits for the sandbox", async () => {
    serve(list([]));
    render(
      <PreviewProvider
        sessionId="s1"
        enabled={false}
        ask={{ port: 0, to: "/web/a.html" }}
      >
        <PreviewButton sessionId="s1" sandboxWarm={false} />
        <PreviewAskNotice sessionId="s1" />
      </PreviewProvider>,
    );
    await flush();
    const notices = screen.getAllByRole("status");
    expect(notices).toHaveLength(1);
    expect(notices[0]).toHaveClass("sb-toast");
    expect(notices[0]).toHaveTextContent(
      en.needsSandboxFor.replace("{{target}}", "/web/a.html"),
    );
    // It waits for the owner.
    await tick(10_000);
    expect(screen.getByRole("status")).toBe(notices[0]);
    fireEvent.click(
      within(notices[0]).getByRole("button", {
        name: resources.en.notify.dismiss,
      }),
    );
    expect(screen.queryByRole("status")).toBeNull();
  });

  it("stays off the stack while its session is not shown", async () => {
    serve(list([]));
    const tree = (shown: boolean) => (
      <PreviewProvider sessionId="s1" enabled={false} ask={{ port: 3000 }}>
        <PreviewAskNotice sessionId="s1" shown={shown} />
      </PreviewProvider>
    );
    const { rerender } = render(tree(false));
    await flush();
    expect(screen.queryByRole("status")).toBeNull();
    rerender(tree(true));
    expect(screen.getByRole("status")).toHaveTextContent(
      en.needsSandboxFor.replace(
        "{{target}}",
        en.port.replace("{{port}}", "3000"),
      ),
    );
    rerender(tree(false));
    expect(screen.queryByRole("status")).toBeNull();
  });
});
