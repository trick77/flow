import { act, fireEvent, render, screen, within } from "@testing-library/react";

import type { Preview } from "../api/types.gen";
import { resources } from "../i18n/resources";
import { Notifications, resetNotices } from "../notify";
import { PreviewAskNotice, PreviewButton } from "./PreviewButton";
import { PreviewProvider } from "./PreviewContext";
import { POLL_MS } from "./usePreviews";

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

beforeEach(() => {
  vi.useFakeTimers();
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
  it("shows the one listening port and polls while shown", async () => {
    const calls = serve(list([vite]));
    const { rerender, props } = renderButton();
    await flush();
    expect(previewButton()).toHaveTextContent(`${en.button}:5173`);
    await tick(POLL_MS);
    expect(gets(calls)).toHaveLength(2);
    rerender(<PreviewButton {...props} shown={false} />);
    await tick(POLL_MS * 3);
    expect(gets(calls)).toHaveLength(2);
  });

  it("renders nothing with previews off, reading once", async () => {
    const calls = serve(() => ({
      status: 501,
      body: { code: "not_implemented" },
    }));
    const { container } = renderButton();
    await tick(POLL_MS * 3);
    expect(container).toBeEmptyDOMElement();
    expect(gets(calls)).toHaveLength(1);
  });

  it("opens a port in a new tab without an opener", async () => {
    const calls = serve(
      list([vite, api], (method, url) => {
        if (method === "POST" && url === ticketURL(8081)) {
          return ticket("https://t.example/8081");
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
    const rows = within(
      screen.getByRole("menu", { name: en.listLabel }),
    ).getAllByRole("menuitem");
    expect(rows).toHaveLength(2);
    fireEvent.click(rows[1]);
    expect(open).toHaveBeenCalledWith("", "_blank");
    expect(win.opener).toBeNull();
    await flush();
    expect(win.location.href).toBe("https://t.example/8081");
    expect(screen.queryByRole("menu")).toBeNull();
    expect(calls).toContain(`POST ${ticketURL(8081)}`);
  });

  it("closes the tab and says so when the ticket is refused", async () => {
    serve(
      list([vite], () => ({ status: 409, body: { code: "session_archived" } })),
    );
    const win = fakeWindow();
    vi.spyOn(window, "open").mockReturnValue(win as unknown as Window);
    renderButton();
    await flush();
    fireEvent.click(previewButton());
    fireEvent.click(screen.getByRole("menuitem", { name: /:5173/ }));
    await flush();
    expect(win.close).toHaveBeenCalled();
    expect(screen.getByRole("alert")).toHaveTextContent(en.openFailed);
  });

  it("checks the typed port, adds it and opens it", async () => {
    const posted: unknown[] = [];
    serve(
      list([vite], (method, url, body) => {
        if (method === "POST" && url === LIST) {
          posted.push(body);
          return {
            status: 201,
            body: { port: 8080, url: "https://preview-s1-8080.example.com/" },
          };
        }
        if (method === "POST" && url === ticketURL(8080)) {
          return ticket("https://t.example/8080");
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
    const submit = screen.getByRole("button", { name: en.openPort });
    fireEvent.change(field, { target: { value: "65536" } });
    fireEvent.click(submit);
    expect(screen.getByRole("alert")).toHaveTextContent(en.portInvalid);
    expect(open).not.toHaveBeenCalled();
    fireEvent.change(field, { target: { value: "8080" } });
    fireEvent.click(submit);
    await flush();
    expect(posted).toEqual([{ port: 8080 }]);
    expect(win.location.href).toBe("https://t.example/8080");
  });

  it("closes on Escape, focus back on the button", async () => {
    serve(list([vite]));
    renderButton();
    await flush();
    fireEvent.click(previewButton());
    const row = screen.getByRole("menuitem", { name: /:5173/ });
    fireEvent.keyDown(row, { key: "Escape" });
    expect(screen.queryByRole("menu")).toBeNull();
    expect(previewButton()).toHaveFocus();
  });

  it("shows a muted chip with Requests while the sandbox does not run", async () => {
    serve((method, url) => {
      if (method === "GET" && url.startsWith("/api/sessions/s1/preview-log")) {
        return {
          status: 200,
          body: {
            log: "l1",
            items: [
              {
                seq: 3,
                at: "2026-12-05T09:00:00Z",
                method: "GET",
                path: "/",
                port: 5173,
                status: 503,
                durationMs: 2,
              },
            ],
          },
        };
      }
      throw new Error(`no answer for ${method} ${url}`);
    });
    renderButton({ sandboxWarm: false });
    await flush();
    expect(previewButton()).toHaveClass("pv-btn-idle");
    fireEvent.click(previewButton());
    fireEvent.click(screen.getByRole("menuitem", { name: /^Requests/ }));
    await flush();
    expect(
      screen.getByRole("dialog", { name: en.requestsTitle }),
    ).toBeInTheDocument();
  });
});

describe("PreviewAskNotice", () => {
  it("says that the ask waits for the sandbox", async () => {
    serve(list([]));
    render(
      <PreviewProvider
        sessionId="s1"
        enabled={false}
        ask={{ port: 0, to: "/web/a.html" }}
      >
        <PreviewAskNotice sessionId="s1" />
      </PreviewProvider>,
    );
    await flush();
    expect(screen.getByRole("status")).toHaveTextContent(
      en.needsSandboxFor.replace("{{target}}", "/web/a.html"),
    );
  });
});
