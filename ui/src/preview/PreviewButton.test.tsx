import { act, fireEvent, render, screen, within } from "@testing-library/react";

import type { Preview } from "../api/types.gen";
import { resources } from "../i18n/resources";
import { Notifications, resetNotices } from "../notify";
import { PreviewAskNotice, PreviewButton } from "./PreviewButton";
import { PreviewProvider } from "./PreviewContext";
import { POLL_MS, RETRY_MS } from "./usePreviews";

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

const list =
  (items: Preview[], more?: Handler): Handler =>
  (method, url) => {
    if (method === "GET" && url === LIST) {
      return { status: 200, body: { items } };
    }
    if (more) return more(method, url);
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

  it("opens a lone port at once, a double click one tab", async () => {
    const calls = serve(list([vite], () => ticket("https://t.example/5173")));
    const win = fakeWindow();
    const open = vi
      .spyOn(window, "open")
      .mockReturnValue(win as unknown as Window);
    renderButton();
    await flush();
    expect(previewButton()).not.toHaveAttribute("aria-haspopup");
    fireEvent.click(previewButton());
    fireEvent.click(previewButton());
    expect(screen.queryByRole("menu")).toBeNull();
    await flush();
    expect(open).toHaveBeenCalledTimes(1);
    expect(win.location.href).toBe("https://t.example/5173");
    expect(calls).toContain(`POST ${ticketURL(5173)}`);
    // The ports are read again.
    expect(gets(calls)).toHaveLength(2);
  });

  it("opens again while an earlier open still hangs", async () => {
    serve(list([vite], () => new Promise<Answer>(() => {})));
    const open = vi
      .spyOn(window, "open")
      .mockReturnValue(fakeWindow() as unknown as Window);
    renderButton();
    await flush();
    fireEvent.click(previewButton());
    await tick(1000);
    fireEvent.click(previewButton());
    expect(open).toHaveBeenCalledTimes(2);
  });

  it("shows the list while only an earlier view read the ports", async () => {
    serve(list([vite]));
    const first = renderButton({ sessionId: "s1" });
    await flush();
    first.unmount();
    let answer: (a: Answer) => void = () => {};
    serve(() => new Promise<Answer>((done) => (answer = done)));
    const open = vi.spyOn(window, "open");
    renderButton();
    await flush();
    fireEvent.click(previewButton());
    expect(screen.getByRole("menuitem", { name: /:5173/ })).toBeVisible();
    expect(open).not.toHaveBeenCalled();
    answer({ status: 200, body: { items: [api] } });
    await flush();
    expect(screen.getByRole("menuitem", { name: /:8081/ })).toBeVisible();
  });

  it("says of a lone port that it belongs to no session", async () => {
    serve(list([api]));
    renderButton();
    await flush();
    expect(previewButton().title).toContain(":8081");
    expect(previewButton().title).toContain(en.sharedHint);
  });

  it("opens a lone file at once", async () => {
    const calls = serve(list([], () => ticket("https://t.example/a")));
    const win = fakeWindow();
    vi.spyOn(window, "open").mockReturnValue(win as unknown as Window);
    renderButton({ files: [{ label: "a.html", path: "/web/a.html" }] });
    await flush();
    fireEvent.click(previewButton());
    await flush();
    expect(win.location.href).toBe("https://t.example/a");
    expect(calls).toContain(`POST ${ticketURL(0)}?to=%2Fweb%2Fa.html`);
  });

  it("shows the list for a lone file while the ports cannot be read", async () => {
    serve(() => ({ status: 500, body: { code: "internal" } }));
    const open = vi.spyOn(window, "open");
    renderButton({ files: [{ label: "a.html", path: "/web/a.html" }] });
    await tick(RETRY_MS);
    fireEvent.click(previewButton());
    expect(screen.getByRole("menuitem", { name: /a\.html/ })).toBeVisible();
    expect(screen.getByText(en.readFailed)).toBeVisible();
    expect(open).not.toHaveBeenCalled();
  });

  it("shows the list with an asked target still pending", async () => {
    serve(list([vite]));
    const open = vi.spyOn(window, "open");
    const ask = { port: 0, to: "/web/a.html" };
    const tree = (enabled: boolean) => (
      <PreviewProvider sessionId="s1" enabled={enabled} ask={ask}>
        <input />
        <PreviewButton sessionId="s1" sandboxWarm={enabled} />
      </PreviewProvider>
    );
    // The sandbox starts while the owner types: the list does not pop up.
    const { rerender } = render(tree(false));
    await flush();
    screen.getByRole("textbox").focus();
    rerender(tree(true));
    await flush();
    expect(screen.queryByRole("menu")).toBeNull();
    fireEvent.click(previewButton());
    expect(open).not.toHaveBeenCalled();
    expect(screen.getAllByRole("menuitem")[0]).toHaveTextContent(
      en.asked.replace("{{target}}", "/web/a.html"),
    );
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
    await flush();
    expect(win.close).toHaveBeenCalled();
    expect(screen.getByRole("alert")).toHaveTextContent(en.openFailed);
    expect(screen.getByRole("alert")).toHaveTextContent(
      resources.en.errors.session_archived,
    );
  });

  it("closes on Escape, focus back on the button", async () => {
    serve(list([vite, api]));
    renderButton();
    await flush();
    fireEvent.click(previewButton());
    const row = screen.getByRole("menuitem", { name: /:5173/ });
    fireEvent.keyDown(row, { key: "Escape" });
    expect(screen.queryByRole("menu")).toBeNull();
    expect(previewButton()).toHaveFocus();
  });

  it("goes and asks nothing while the sandbox does not run", async () => {
    const calls = serve(list([vite]));
    const { container, rerender, props } = renderButton();
    await flush();
    expect(previewButton()).toBeInTheDocument();
    rerender(<PreviewButton {...props} sandboxWarm={false} />);
    await tick(POLL_MS * 3);
    expect(container).toBeEmptyDOMElement();
    expect(calls).toHaveLength(1);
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
