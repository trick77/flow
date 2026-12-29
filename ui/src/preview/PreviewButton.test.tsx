import { act, fireEvent, render, screen, within } from "@testing-library/react";

import type { Preview } from "../api/types.gen";
import { SEP } from "../i18n/middot";
import { resources } from "../i18n/resources";
import { Notifications, resetNotices } from "../notify";
import {
  PreviewAskNotice,
  PreviewButton,
  type PreviewFile,
  type PreviewGroup,
} from "./PreviewButton";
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

const page: PreviewFile = {
  label: "a.html",
  path: "/web/a.html",
  image: false,
  version: "v1",
};
const image = (n: number): PreviewFile => ({
  label: `s${n}.png`,
  path: `/s${n}.png`,
  title: `Shot ${n}`,
  image: true,
  version: "v1",
});
// answer is a group of files written at hh:mm of the tests' day.
const answer = (
  key: string,
  files: PreviewFile[],
  at = "14:05",
): PreviewGroup => ({
  key,
  at: new Date(`2026-12-05T${at}:00`).toISOString(),
  files,
});
const newest = (g: PreviewGroup): PreviewGroup => ({ ...g, latest: true });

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
    renderButton({ groups: [answer("a", [page])] });
    await flush();
    fireEvent.click(previewButton());
    await flush();
    expect(win.location.href).toBe("https://t.example/a");
    expect(calls).toContain(`POST ${ticketURL(0)}?to=%2Fweb%2Fa.html`);
  });

  it("shows the list for a lone file while the ports cannot be read", async () => {
    serve(() => ({ status: 500, body: { code: "internal" } }));
    const open = vi.spyOn(window, "open");
    renderButton({ groups: [newest(answer("a", [page]))] });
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

describe("PreviewButton's list of files", () => {
  const latest = newest(answer("b", [image(1), page, image(2)]));
  const older = answer("a", [image(3)], "13:40");
  const oldest = answer("0", [image(4), { ...page, path: "/b.html" }], "13:12");

  // view is the button under its session's provider.
  const view = (groups: PreviewGroup[]) => (
    <PreviewProvider sessionId="s1" enabled>
      <PreviewButton sessionId="s1" sandboxWarm groups={groups} />
    </PreviewProvider>
  );
  async function openList(groups: PreviewGroup[], ports = [vite]) {
    vi.setSystemTime(new Date("2026-12-05T15:00:00"));
    serve(list(ports));
    const { rerender } = render(view(groups));
    await flush();
    fireEvent.click(previewButton());
    return (next: PreviewGroup[]) => rerender(view(next));
  }
  const entries = () =>
    screen.getAllByRole("menuitem").map((e) => e.textContent);
  const olderRow = `13:40${SEP}1 image`;
  const oldestRow = `13:12${SEP}1 image${SEP}1 file`;

  it("shows the ports, the latest answer open, older ones folded", async () => {
    await openList([latest, older, oldest]);
    const shown = [
      expect.stringContaining(":5173"),
      "Shot 1s1.png",
      "Shot 2s2.png",
      expect.stringContaining("/web/a.html"),
      olderRow,
    ];
    expect(entries()).toEqual([...shown, oldestRow]);
    expect(
      screen.getByRole("group", { name: `${en.latestAnswer}${SEP}14:05` }),
    ).toBeVisible();
    const toggle = screen.getByRole("menuitem", { name: /^13:40/ });
    expect(toggle).toHaveAttribute("aria-expanded", "false");
    fireEvent.click(toggle);
    expect(toggle).toHaveAttribute("aria-expanded", "true");
    expect(entries()).toEqual([...shown, "Shot 3s3.png", oldestRow]);
    fireEvent.click(toggle);
    expect(entries()).toEqual([...shown, oldestRow]);
  });

  it("leaves the latest answer open below the mock pages", async () => {
    await openList([{ key: "mocks", files: [page] }, latest, older]);
    expect(screen.getByRole("group", { name: en.mockPages })).toHaveTextContent(
      "a.html",
    );
    expect(
      screen.getByRole("group", { name: `${en.latestAnswer}${SEP}14:05` }),
    ).toBeVisible();
    expect(screen.getByRole("menuitem", { name: /^13:40/ })).toBeVisible();
  });

  it("folds an older answer when the latest one is all mock pages", async () => {
    await openList([{ key: "mocks", files: [page] }, older]);
    expect(entries()).toEqual([
      expect.stringContaining(":5173"),
      expect.stringContaining("/web/a.html"),
      olderRow,
    ]);
    expect(screen.queryByText(new RegExp(en.latestAnswer))).toBeNull();
  });

  it("moves through tiles and folded rows with the arrow keys", async () => {
    await openList([newest(answer("b", [image(1)])), older]);
    const [port, tile, toggle] = screen.getAllByRole("menuitem");
    expect(port).toHaveFocus();
    fireEvent.keyDown(port, { key: "ArrowDown" });
    expect(tile).toHaveFocus();
    fireEvent.keyDown(tile, { key: "ArrowDown" });
    expect(toggle).toHaveFocus();
  });

  it("opens a tile's group in the viewer, the list closed", async () => {
    await openList([latest, older]);
    fireEvent.click(screen.getByRole("menuitem", { name: /Shot 2/ }));
    expect(screen.queryByRole("menu")).toBeNull();
    const dialog = screen.getByRole("dialog", { name: /Shot 2/ });
    expect(dialog).toHaveTextContent("2 / 2");
    fireEvent.keyDown(dialog, { key: "Escape" });
    expect(previewButton()).toHaveFocus();
  });

  it("keeps hearing keys when a new answer folds the focused tile away", async () => {
    const update = await openList([latest]);
    screen.getByRole("menuitem", { name: /Shot 1/ }).focus();
    update([
      newest(answer("c", [image(5)], "14:30")),
      { ...latest, latest: false },
    ]);
    expect(entries()).toContain(`14:05${SEP}2 images${SEP}1 file`);
    expect(screen.getByRole("menu")).toContainElement(
      document.activeElement as HTMLElement,
    );
  });

  it("opens a lone image in the viewer, no tab", async () => {
    const open = vi.spyOn(window, "open");
    await openList([answer("a", [image(1)])], []);
    expect(previewButton().title).toBe(
      en.viewOne.replace("{{target}}", "Shot 1"),
    );
    expect(screen.queryByRole("menu")).toBeNull();
    expect(screen.getByRole("dialog", { name: /Shot 1/ })).toBeVisible();
    expect(open).not.toHaveBeenCalled();
    // A double click opens it once: the ports are read again once.
    fireEvent.click(previewButton());
    await flush();
    expect(fetch).toHaveBeenCalledTimes(2);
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
