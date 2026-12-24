import {
  act,
  fireEvent,
  render,
  screen,
  waitFor,
  within,
} from "@testing-library/react";

import type { LogRecord, Project } from "../api/types.gen";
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
  mcpServerIds: [],
  color: "teal",
});

const NOW = new Date().toISOString();

const rec = (id: number, over: Partial<LogRecord> = {}): LogRecord => ({
  id,
  at: NOW,
  level: "INFO",
  area: "server",
  msg: `message ${id}`,
  attrs: {},
  ...over,
});

const page = (records: LogRecord[], more = false) =>
  json(200, { records, more });

const params = (c: FetchCall) =>
  Object.fromEntries(new URL(c.url, "http://x").searchParams);

const messages = () =>
  [...document.querySelectorAll(".log-msg")].map((e) => e.textContent);

function renderPage(): {
  rerender: (p: object) => void;
} {
  const props = {
    projects: [proj("pa", "alpha"), proj("pb", "beta")],
    logRev: 0,
  };
  const view = render(<LogPage {...props} />);
  return {
    rerender: (p: object) => view.rerender(<LogPage {...props} {...p} />),
  };
}

const rowButton = (text: string) =>
  screen.getByText(text).closest("button") as HTMLButtonElement;

describe("LogPage", () => {
  afterEach(() => {
    vi.unstubAllGlobals();
    Reflect.deleteProperty(navigator, "clipboard");
  });

  it("lists the records", async () => {
    const calls = routeFetch({
      "GET /api/logs": page([
        rec(9, { level: "ERROR", msg: "boom", project: "pa" }),
        rec(8),
      ]),
    });
    renderPage();
    expect(params(calls[0])).toEqual({ limit: "200" });
    await screen.findByRole("list", { name: en.list });
    expect(within(rowButton("boom")).getByText("project=alpha")).toBeVisible();
  });

  it("reads the list again on a new record after its first read failed", async () => {
    routeFetch({
      "GET /api/logs": [json(500, { code: "internal" }), page([rec(1)])],
    });
    const view = renderPage();
    await screen.findByText(resources.en.errors.internal);
    view.rerender({ logRev: 1 });
    await screen.findByText("message 1");
    expect(screen.queryByText(resources.en.errors.internal)).toBeNull();
  });

  it("reads again from the top when a filter changes", async () => {
    const calls = routeFetch({ "GET /api/logs": page([rec(1)]) });
    renderPage();
    await screen.findByText("message 1");
    fireEvent.click(screen.getByRole("radio", { name: en.levelWarn }));
    await waitFor(() => expect(calls).toHaveLength(2));
    expect(params(calls[1])).toEqual({ level: "warn", limit: "200" });
  });

  it("expands a record and copies it as one line", async () => {
    const write = vi.fn(async () => undefined);
    Object.defineProperty(navigator, "clipboard", {
      value: { writeText: write },
      configurable: true,
    });
    routeFetch({
      "GET /api/logs": page([
        rec(5, { msg: "started", attrs: { took: "2s" } }),
      ]),
    });
    renderPage();
    const row = await waitFor(() => rowButton("started"));
    fireEvent.click(row);
    const item = row.closest("li") as HTMLElement;
    await act(async () => {
      fireEvent.click(within(item).getByRole("button", { name: en.copy }));
    });
    expect(write).toHaveBeenCalledWith(`${NOW} INFO server started took=2s`);
  });

  it("folds a janitor pass and lists its members when expanded", async () => {
    const jan = (id: number, sandbox: string) =>
      rec(id, {
        area: "janitor",
        msg: "janitor",
        sandbox,
        attrs: { run_id: "r1", releases_removed: "1", freed_bytes: "2000000" },
      });
    routeFetch({ "GET /api/logs": page([jan(3, "sb-a"), jan(2, "sb-b")]) });
    renderPage();
    const row = await waitFor(() => rowButton(en.janitorPass));
    fireEvent.click(row);
    const members = row.closest("li")!.querySelectorAll(".log-member");
    expect(members).toHaveLength(2);
    expect(members[0].textContent).toContain("sb-a");
  });

  it("loads older records below", async () => {
    const calls = routeFetch({
      "GET /api/logs": [page([rec(9), rec(8)], true), page([rec(7)], false)],
    });
    renderPage();
    fireEvent.click(await screen.findByRole("button", { name: en.loadOlder }));
    await screen.findByText("message 7");
    expect(params(calls[1])).toEqual({ before: "8", limit: "200" });
    expect(messages()).toEqual(["message 9", "message 8", "message 7"]);
  });

  it("follows a burst on logRev without a gap", async () => {
    const calls = routeFetch({
      "GET /api/logs": [
        page([rec(4)]),
        page([rec(5), rec(6, { level: "WARN" })], true),
        page([rec(7)], false),
      ],
    });
    const { rerender } = renderPage();
    await screen.findByText("message 4");
    rerender({ logRev: 1 });
    await screen.findByText("message 7");
    expect(calls.slice(1).map(params)).toEqual([
      { after: "4", limit: "200" },
      { after: "6", limit: "200" },
    ]);
    expect(messages()).toEqual([7, 6, 5, 4].map((i) => `message ${i}`));
  });
});
