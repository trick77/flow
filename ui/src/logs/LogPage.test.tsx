import {
  act,
  fireEvent,
  render,
  screen,
  waitFor,
  within,
} from "@testing-library/react";

import type { LogRecord, Project } from "../api/types.gen";
import { formatDate, formatTime } from "../i18n/format";
import { resources } from "../i18n/resources";
import { json, routeFetch, type FetchCall } from "../test/routeFetch";
import { LogPage } from "./LogPage";

const en = resources.en.logs;

const proj = (id: string, name: string): Project => ({
  id,
  name,
  repos: [],
  setup: { state: "none", repos: [] },
  createdAt: "2026-11-20T10:00:00Z",
  defaultModel: "",
  color: "teal",
});

const NOW = new Date().toISOString();
const OLD = "2026-11-20T09:30:00Z";

const rec = (id: number, over: Partial<LogRecord> = {}): LogRecord => ({
  id,
  at: NOW,
  level: "INFO",
  area: "server",
  msg: `message ${id}`,
  attrs: {},
  ...over,
});

const jan = (id: number, sandbox: string, over: Partial<LogRecord> = {}) =>
  rec(id, {
    area: "janitor",
    msg: "janitor",
    sandbox,
    project: "pa",
    attrs: { run: "r1", releases_removed: "1", freed_bytes: "2000000" },
    ...over,
  });

const page = (records: LogRecord[], more = false) =>
  json(200, { records, more });

const params = (c: FetchCall) =>
  Object.fromEntries(new URL(c.url, "http://x").searchParams);

function renderPage(over: Partial<Parameters<typeof LogPage>[0]> = {}): {
  markSeen: ReturnType<typeof vi.fn>;
  rerender: (p: object) => void;
} {
  const markSeen = vi.fn();
  const props = {
    projects: [proj("pa", "alpha"), proj("pb", "beta")],
    logRev: 0,
    logAlertId: 0,
    markSeen,
    nav: <span>nav</span>,
    ...over,
  };
  const view = render(<LogPage {...props} />);
  return {
    markSeen,
    rerender: (p: object) => view.rerender(<LogPage {...props} {...p} />),
  };
}

// deferredFetch answers a call at once when answer returns a Response for its
// query, and otherwise holds it until a test resolves it from waiting (in
// call order).
function deferredFetch(answer: (q: URLSearchParams) => Response | null) {
  const urls: string[] = [];
  const waiting: ((r: Response) => void)[] = [];
  vi.stubGlobal(
    "fetch",
    vi.fn((input: RequestInfo | URL) => {
      urls.push(String(input));
      const now = answer(new URL(String(input), "http://x").searchParams);
      if (now) return Promise.resolve(now);
      return new Promise<Response>((res) => waiting.push(res));
    }),
  );
  return { urls, waiting };
}

const rowButton = (text: string) =>
  screen.getByText(text).closest("button") as HTMLButtonElement;

describe("LogPage", () => {
  afterEach(() => {
    vi.unstubAllGlobals();
    vi.useRealTimers();
    Reflect.deleteProperty(navigator, "clipboard");
  });

  it("lists the records newest first under day lines and marks them seen", async () => {
    // The day line compares against the clock at render: pin it to NOW so a
    // run across midnight still reads "today". Only Date: findBy*/waitFor keep
    // their real timers.
    vi.useFakeTimers({ toFake: ["Date"] });
    vi.setSystemTime(NOW);
    const calls = routeFetch({
      "GET /api/logs": page([
        rec(9, {
          level: "ERROR",
          msg: "boom",
          project: "pa",
          attrs: { err: "x" },
        }),
        rec(8, { level: "WARN", at: OLD }),
      ]),
    });
    const { markSeen } = renderPage();
    expect(params(calls[0])).toEqual({ limit: "200" });
    const list = await screen.findByRole("list", { name: en.list });
    expect(within(list).getByText(en.today)).toBeInTheDocument();
    expect(
      within(list).getByText(formatDate(new Date(OLD))),
    ).toBeInTheDocument();
    const boom = rowButton("boom");
    expect(boom).toHaveAttribute("aria-expanded", "false");
    expect(within(boom).getByText("ERROR")).toHaveClass("lvl-error");
    expect(
      within(boom).getByText(formatTime(new Date(NOW))),
    ).toBeInTheDocument();
    expect(within(boom).getByText("project=alpha err=x")).toBeInTheDocument();
    expect(within(rowButton("message 8")).getByText("WARN")).toHaveClass(
      "lvl-warn",
    );
    // markSeen runs in a passive effect, flushed after the commit findByRole
    // saw: wait for it.
    await waitFor(() => expect(markSeen).toHaveBeenCalledWith(9));
  });

  it("says when nothing is logged", async () => {
    routeFetch({ "GET /api/logs": page([]) });
    renderPage();
    expect(await screen.findByText(en.empty)).toBeInTheDocument();
  });

  it("shows a failed read", async () => {
    routeFetch({ "GET /api/logs": json(500, { code: "internal" }) });
    renderPage();
    expect(await screen.findByRole("alert")).toHaveTextContent(
      resources.en.errors.internal,
    );
  });

  it("reads again from the top when a filter changes", async () => {
    const calls = routeFetch({ "GET /api/logs": page([rec(1)]) });
    renderPage();
    await screen.findByText("message 1");

    fireEvent.click(screen.getByRole("radio", { name: en.levelWarn }));
    await waitFor(() => expect(calls).toHaveLength(2));
    expect(params(calls[1])).toEqual({ level: "warn", limit: "200" });
    expect(screen.getByRole("radio", { name: en.levelWarn })).toHaveAttribute(
      "aria-checked",
      "true",
    );
    await screen.findByText("message 1");

    fireEvent.click(screen.getByRole("button", { name: "janitor" }));
    await waitFor(() => expect(calls).toHaveLength(3));
    expect(params(calls[2])).toMatchObject({ area: "janitor" });

    fireEvent.change(screen.getByRole("combobox", { name: en.project }), {
      target: { value: "pb" },
    });
    await waitFor(() => expect(calls).toHaveLength(4));
    expect(params(calls[3])).toMatchObject({ project: "pb" });
    expect(screen.getByRole("option", { name: "beta" })).toBeInTheDocument();
  });

  it("debounces the search", async () => {
    vi.useFakeTimers();
    const calls = routeFetch({ "GET /api/logs": page([rec(1)]) });
    renderPage();
    await act(async () => {});
    const box = screen.getByRole("searchbox", { name: en.search });
    fireEvent.change(box, { target: { value: "s" } });
    fireEvent.change(box, { target: { value: "sand" } });
    await act(async () => {
      vi.advanceTimersByTime(299);
    });
    expect(calls).toHaveLength(1);
    await act(async () => {
      vi.advanceTimersByTime(1);
    });
    expect(calls).toHaveLength(2);
    expect(params(calls[1])).toMatchObject({ q: "sand" });
  });

  it("expands a record and copies it as one line", async () => {
    const write = vi.fn(async () => undefined);
    Object.defineProperty(navigator, "clipboard", {
      value: { writeText: write },
      configurable: true,
    });
    const r = rec(5, {
      msg: "started",
      sandbox: "sb-1",
      attrs: { took: "2s" },
    });
    routeFetch({ "GET /api/logs": page([r]) });
    renderPage();
    const row = await waitFor(() => rowButton("started"));
    fireEvent.click(row);
    expect(row).toHaveAttribute("aria-expanded", "true");
    const item = row.closest("li") as HTMLElement;
    expect(item.querySelector(".log-attrs")?.textContent).toBe(
      "sandbox=sb-1\ntook=2s",
    );
    await act(async () => {
      fireEvent.click(within(item).getByRole("button", { name: en.copy }));
    });
    expect(write).toHaveBeenCalledWith(
      `${NOW} INFO server started sandbox=sb-1 took=2s`,
    );
    expect(
      within(item).getByRole("button", { name: en.copied }),
    ).toBeInTheDocument();
  });

  it("folds a janitor pass and lists its members when expanded", async () => {
    // Local times: two on 20.11.2026, one late the day before, within an hour.
    const atA = new Date(2026, 10, 20, 0, 40).toISOString();
    const atB = new Date(2026, 10, 20, 0, 20).toISOString();
    const atC = new Date(2026, 10, 19, 23, 50).toISOString();
    routeFetch({
      "GET /api/logs": page([
        jan(3, "sb-a", { at: atA }),
        jan(2, "sb-b", {
          at: atB,
          level: "WARN",
          msg: "janitor: sandbox not reached",
          project: "gone",
        }),
        jan(1, "sb-c", { at: atC }),
      ]),
    });
    renderPage();
    const row = await waitFor(() => rowButton(en.janitorPass));
    expect(within(row).getByText("WARN")).toBeInTheDocument();
    expect(row.textContent).toContain("3 sandboxes");
    fireEvent.click(row);
    const item = row.closest("li") as HTMLElement;
    const members = item.querySelectorAll(".log-member");
    expect(members).toHaveLength(3);
    expect(members[0].textContent).toContain("sb-a");
    expect(members[0].textContent).toContain("alpha");
    expect(members[0].textContent).toContain("1 release removed, 2.0 MB freed");
    expect(members[1].textContent).toContain("not reached");
    // Each member shows its bare time; a day line, once, comes before the
    // first member of the earlier day.
    const times = [...members].map(
      (m) => m.querySelector(".log-time")?.textContent,
    );
    expect(times).toEqual(["00:40", "00:20", "23:50"]);
    const dayLines = item.querySelectorAll(".log-member-day");
    expect(dayLines).toHaveLength(1);
    expect(dayLines[0].textContent).toBe("19.11.2026");
    expect(dayLines[0].nextElementSibling).toBe(members[2]);
  });

  it("shows no day line in a pass of one day", async () => {
    routeFetch({
      "GET /api/logs": page([
        jan(3, "sb-a", { at: new Date(2026, 10, 20, 14, 5).toISOString() }),
        jan(2, "sb-b", { at: new Date(2026, 10, 20, 13, 40).toISOString() }),
      ]),
    });
    renderPage();
    const row = await waitFor(() => rowButton(en.janitorPass));
    fireEvent.click(row);
    const item = row.closest("li") as HTMLElement;
    const times = [...item.querySelectorAll(".log-member .log-time")].map(
      (e) => e.textContent,
    );
    expect(times).toEqual(["14:05", "13:40"]);
    expect(item.querySelector(".log-member-day")).toBeNull();
  });

  it("loads older records below", async () => {
    const calls = routeFetch({
      "GET /api/logs": [page([rec(9), rec(8)], true), page([rec(7)], false)],
    });
    renderPage();
    fireEvent.click(await screen.findByRole("button", { name: en.loadOlder }));
    await screen.findByText("message 7");
    expect(params(calls[1])).toEqual({ before: "8", limit: "200" });
    const msgs = [...document.querySelectorAll(".log-msg")].map(
      (e) => e.textContent,
    );
    expect(msgs).toEqual(["message 9", "message 8", "message 7"]);
    expect(screen.queryByRole("button", { name: en.loadOlder })).toBeNull();
  });

  it("follows the log on every logRev and marks new alerts seen", async () => {
    const calls = routeFetch({
      "GET /api/logs": [
        page([rec(4)]),
        page([rec(5, { level: "WARN" }), rec(6, { level: "WARN" })]),
      ],
    });
    const { markSeen, rerender } = renderPage();
    await screen.findByText("message 4");
    await act(async () => {});
    expect(markSeen).not.toHaveBeenCalled();
    rerender({ logRev: 1, logAlertId: 6 });
    await screen.findByText("message 6");
    expect(params(calls[1])).toEqual({ after: "4", limit: "200" });
    const msgs = [...document.querySelectorAll(".log-msg")].map(
      (e) => e.textContent,
    );
    expect(msgs).toEqual(["message 6", "message 5", "message 4"]);
    await waitFor(() => expect(markSeen).toHaveBeenCalledWith(6));
  });

  it("follows a burst larger than one page without a gap", async () => {
    const calls = routeFetch({
      "GET /api/logs": [
        page([rec(4)]),
        page([rec(5), rec(6)], true),
        page([rec(7), rec(8)], true),
        page([rec(9)], false),
      ],
    });
    const { rerender } = renderPage();
    await screen.findByText("message 4");
    rerender({ logRev: 1 });
    await screen.findByText("message 9");
    expect(calls.slice(1).map(params)).toEqual([
      { after: "4", limit: "200" },
      { after: "6", limit: "200" },
      { after: "8", limit: "200" },
    ]);
    const msgs = [...document.querySelectorAll(".log-msg")].map(
      (e) => e.textContent,
    );
    expect(msgs).toEqual([9, 8, 7, 6, 5, 4].map((i) => `message ${i}`));
  });

  it("runs one follow read at a time and one more round for frames during it", async () => {
    const urls: string[] = [];
    const waiting: ((r: Response) => void)[] = [];
    vi.stubGlobal(
      "fetch",
      vi.fn((input: RequestInfo | URL) => {
        urls.push(String(input));
        if (urls.length === 1) return Promise.resolve(page([rec(4)]));
        return new Promise<Response>((res) => waiting.push(res));
      }),
    );
    const after = (u: string) =>
      new URL(u, "http://x").searchParams.get("after");
    const { rerender } = renderPage();
    await screen.findByText("message 4");

    rerender({ logRev: 1 });
    await waitFor(() => expect(urls).toHaveLength(2));
    rerender({ logRev: 2 });
    rerender({ logRev: 3 });
    await act(async () => {});
    expect(urls).toHaveLength(2);
    expect(after(urls[1])).toBe("4");

    await act(async () => waiting[0](page([rec(5)])));
    await screen.findByText("message 5");
    // One more round for the frames that came during the first.
    await waitFor(() => expect(urls).toHaveLength(3));
    expect(after(urls[2])).toBe("5");
    await act(async () => waiting[1](page([])));
    await act(async () => {});
    expect(urls).toHaveLength(3);
  });

  it("marks nothing seen under an area filter", async () => {
    const { urls, waiting } = deferredFetch((p) =>
      p.get("area") === "auth"
        ? page([rec(3, { area: "auth", level: "WARN", msg: "auth warn" })])
        : null,
    );
    const { markSeen } = renderPage();
    await waitFor(() => expect(urls).toHaveLength(1));
    fireEvent.click(screen.getByRole("button", { name: "auth" }));
    await screen.findByText("auth warn");
    // The unfiltered read (with a newer sandboxes warning) answers late.
    await act(async () =>
      waiting[0](page([rec(5, { area: "sandboxes", level: "WARN" })])),
    );
    await act(async () => {});
    expect(screen.queryByText("message 5")).toBeNull();
    expect(markSeen).not.toHaveBeenCalled();
  });

  it("reads from the top when a frame comes to an empty list", async () => {
    const top = Array.from({ length: 200 }, (_, i) => rec(300 - i));
    const calls = routeFetch({
      "GET /api/logs": [page([rec(1)]), page([]), page(top, true)],
    });
    const { rerender } = renderPage();
    await screen.findByText("message 1");
    fireEvent.click(screen.getByRole("button", { name: "sandboxes" }));
    await screen.findByText(en.emptyFiltered);
    rerender({ logRev: 1 });
    await screen.findByText("message 300");
    expect(params(calls[2])).toEqual({ area: "sandboxes", limit: "200" });
    expect(document.querySelectorAll(".log-msg")).toHaveLength(200);
    expect(
      screen.getByRole("button", { name: en.loadOlder }),
    ).toBeInTheDocument();
  });

  it("follows a frame that came during the first read once it is shown", async () => {
    const { urls, waiting } = deferredFetch(() => null);
    const { rerender } = renderPage();
    await waitFor(() => expect(urls).toHaveLength(1));
    rerender({ logRev: 1 });
    await act(async () => {});
    expect(urls).toHaveLength(1);
    await act(async () => waiting[0](page([rec(4)])));
    await screen.findByText("message 4");
    await waitFor(() => expect(urls).toHaveLength(2));
    expect(new URL(urls[1], "http://x").searchParams.get("after")).toBe("4");
    await act(async () => waiting[1](page([rec(5)])));
    await screen.findByText("message 5");
  });

  it("clears a failed read once Load older succeeds", async () => {
    routeFetch({
      "GET /api/logs": [
        page([rec(9), rec(8)], true),
        json(500, { code: "internal" }),
        page([rec(7)], false),
      ],
    });
    renderPage();
    const older = await screen.findByRole("button", { name: en.loadOlder });
    fireEvent.click(older);
    expect(await screen.findByRole("alert")).toHaveTextContent(
      resources.en.errors.internal,
    );
    fireEvent.click(screen.getByRole("button", { name: en.loadOlder }));
    await screen.findByText("message 7");
    expect(screen.queryByRole("alert")).toBeNull();
  });
});
