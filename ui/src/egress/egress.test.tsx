import {
  act,
  fireEvent,
  render,
  renderHook,
  screen,
  waitFor,
  within,
} from "@testing-library/react";

import type {
  EgressAsk,
  EgressLogEntry,
  EgressOverview,
  EgressRule,
  EgressUnapproved,
  Project,
} from "../api/types.gen";
import { resources } from "../i18n/resources";
import {
  json,
  routeFetch,
  type Answer,
  type FetchCall,
} from "../test/routeFetch";
import { AskBanner } from "./AskBanner";
import { NetworkPage } from "./NetworkPage";
import { NetworkSection } from "./NetworkSection";
import { useEgressAsks } from "./useEgressAsks";
import { useEgressUnseen } from "./useEgressUnseen";

const en = resources.en.egress;

const overview = (o: Partial<EgressOverview> = {}): EgressOverview => ({
  enabled: true,
  mode: "ask",
  state: "locked",
  checkedAt: "2026-12-11T10:05:00Z",
  today: { connections: 1284, blocked: 3, waiting: 1 },
  allowed: 1,
  blocked: 1,
  builtin: [{ pattern: "github.com", why: "git, gh" }],
  own: [],
  merge: [],
  ...o,
});

const ask = (id: string, o: Partial<EgressAsk> = {}): EgressAsk => ({
  id,
  host: `${id}.example`,
  port: 443,
  askedAt: "2026-12-11T10:00:00Z",
  expiresAt: "2026-12-11T10:10:00Z",
  ...o,
});

const rules: EgressRule[] = [
  {
    id: "1",
    kind: "host",
    pattern: "api.stripe.com",
    verdict: "allow",
    projectId: "p1",
    createdAt: "2026-12-10T10:00:00Z",
  },
  {
    id: "2",
    kind: "host",
    pattern: "paste.rs",
    verdict: "deny",
    projectId: "p1",
    createdAt: "2026-12-10T10:00:00Z",
  },
  {
    id: "3",
    kind: "host",
    pattern: "intake.example",
    verdict: "deny",
    asked: true,
    createdAt: "2026-12-10T10:00:00Z",
  },
];

const log: EgressLogEntry[] = [
  {
    host: "w.example",
    port: 443,
    result: "waiting",
    projectIds: ["p1"],
    count: 2,
    firstSeen: "2026-12-11T09:00:00Z",
    lastSeen: "2026-12-11T10:00:00Z",
    ruleable: true,
  },
];

const entry = (host: string, o: Partial<EgressLogEntry> = {}) => ({
  ...log[0],
  host,
  ...o,
});

const unapproved = (o: Partial<EgressUnapproved> = {}): EgressUnapproved => ({
  entries: log,
  total: log.length,
  unseen: 0,
  through: "2026-12-11T09:00:00Z",
  ...o,
});

const projects = [{ id: "p1", name: "loom" }] as Project[];

afterEach(() => {
  vi.unstubAllGlobals();
  vi.restoreAllMocks();
});

describe("useEgressAsks", () => {
  it("reads again when a question with a pattern arrives", async () => {
    const pattern = "sa*.example.net";
    const calls = routeFetch({
      "GET /api/egress/asks": [
        json(200, [ask("a")]),
        json(200, [ask("a", { pattern }), ask("b", { pattern })]),
      ],
    });
    const { result } = renderHook(() => useEgressAsks());
    await waitFor(() => expect(result.current.asks).toHaveLength(1));
    act(() =>
      result.current.follower.onEvent({
        kind: "egress.asked",
        egressAsk: ask("b", { pattern }),
      }),
    );
    await waitFor(() => expect(result.current.asks[0]?.pattern).toBe(pattern));
    expect(calls).toHaveLength(2);
  });

  it("reads on reopen and keeps a frame that came during the read", async () => {
    let resolve: (r: Response) => void = () => {};
    const calls = routeFetch({
      "GET /api/egress/asks": [
        json(200, [ask("a")]),
        () =>
          new Promise<Response>((r) => {
            resolve = r;
          }) as unknown as Response,
      ],
    });
    const { result } = renderHook(() => useEgressAsks());
    await waitFor(() => expect(result.current.asks).toHaveLength(1));
    act(() => result.current.follower.onOpen());
    await waitFor(() => expect(calls).toHaveLength(2));
    act(() =>
      result.current.follower.onEvent({
        kind: "egress.asked",
        egressAsk: ask("c"),
      }),
    );
    act(() => resolve(json(200, [ask("b")])));
    await waitFor(() =>
      expect(result.current.asks.map((a) => a.id)).toEqual(["b", "c"]),
    );
  });

  it("reads again on egress.described and counts it", async () => {
    const calls = routeFetch({
      "GET /api/egress/asks": [
        json(200, [ask("a")]),
        json(200, [ask("a", { description: "Payments API" })]),
      ],
    });
    const { result } = renderHook(() => useEgressAsks());
    await waitFor(() => expect(result.current.asks).toHaveLength(1));
    expect(result.current.described).toBe(0);
    act(() => result.current.follower.onEvent({ kind: "egress.described" }));
    await waitFor(() =>
      expect(result.current.asks[0].description).toBe("Payments API"),
    );
    expect(result.current.described).toBe(1);
    expect(calls).toHaveLength(2);
  });

  it("counts a reopen as described, the first open not", async () => {
    const calls = routeFetch({ "GET /api/egress/asks": json(200, []) });
    const { result } = renderHook(() => useEgressAsks());
    act(() => result.current.follower.onOpen());
    expect(result.current.described).toBe(0);
    act(() => result.current.follower.onOpen());
    expect(result.current.described).toBe(1);
    await waitFor(() => expect(calls).toHaveLength(3));
  });
});

describe("useEgressUnseen", () => {
  it("reads on mount and reopen, egress.unseen sets the count", async () => {
    const calls = routeFetch({
      "GET /api/egress/unseen": [
        json(200, { count: 2 }),
        json(200, { count: 4 }),
      ],
    });
    const { result } = renderHook(() => useEgressUnseen());
    await waitFor(() => expect(result.current.count).toBe(2));
    act(() => result.current.follower.onOpen());
    await waitFor(() => expect(result.current.count).toBe(4));
    expect(calls).toHaveLength(2);
    act(() =>
      result.current.follower.onEvent({
        kind: "egress.unseen",
        egressUnseen: 5,
      }),
    );
    expect(result.current.count).toBe(5);
    // The server drops a zero.
    act(() => result.current.follower.onEvent({ kind: "egress.unseen" }));
    expect(result.current.count).toBe(0);
    act(() => result.current.follower.onEvent({ kind: "egress.described" }));
    expect(result.current.count).toBe(0);
  });

  it("lets a frame during a read win over its answer", async () => {
    const held: ((r: Response) => void)[] = [];
    const hold = () =>
      new Promise<Response>((r) => {
        held.push(r);
      }) as unknown as Response;
    routeFetch({ "GET /api/egress/unseen": hold });
    // answer hands a held read its answer and lets it run through.
    const answer = async (i: number, count: number) =>
      act(async () => {
        held[i](json(200, { count }));
        for (let n = 0; n < 20; n++) await Promise.resolve();
      });
    const { result } = renderHook(() => useEgressUnseen());
    await waitFor(() => expect(held).toHaveLength(1));
    // Without a frame the same steps take the answer in.
    await answer(0, 7);
    expect(result.current.count).toBe(7);
    act(() => result.current.follower.onOpen());
    await waitFor(() => expect(held).toHaveLength(2));
    act(() =>
      result.current.follower.onEvent({
        kind: "egress.unseen",
        egressUnseen: 3,
      }),
    );
    await answer(1, 9);
    expect(result.current.count).toBe(3);
  });
});

describe("AskBanner", () => {
  it("answers the ask shown, and keeps it when the answer fails", async () => {
    const calls = routeFetch({
      "POST /api/egress/asks/a": [json(500, { code: "internal" }), json(204)],
    });
    const answered = vi.fn();
    render(
      <AskBanner
        asks={[ask("a", { projectName: "loom", sessionTitle: "Fix login" })]}
        onAnswered={answered}
      />,
    );
    const banner = screen.getByRole("alert", { name: en.asks });
    expect(banner).toHaveTextContent("a.example:443");
    fireEvent.click(within(banner).getByRole("button", { name: en.always }));
    await waitFor(() =>
      expect(banner.querySelector(".page-error")).not.toBeNull(),
    );
    expect(answered).not.toHaveBeenCalled();
    fireEvent.click(within(banner).getByRole("button", { name: en.hour }));
    await waitFor(() => expect(answered).toHaveBeenCalledWith("a"));
    expect(calls.map((c) => c.body)).toEqual([
      { answer: "always" },
      { answer: "hour" },
    ]);
  });

  it("offers the suggested pattern only when the ask has one", async () => {
    const calls = routeFetch({ "POST /api/egress/asks/a": json(204) });
    const answered = vi.fn();
    const { rerender } = render(
      <AskBanner asks={[ask("b")]} onAnswered={answered} />,
    );
    expect(screen.getAllByRole("button")).toHaveLength(3);
    const label = "Always allow sa*.blob.example.net";
    rerender(
      <AskBanner
        asks={[ask("a", { pattern: "sa*.blob.example.net" })]}
        onAnswered={answered}
      />,
    );
    fireEvent.click(screen.getByRole("button", { name: label }));
    await waitFor(() => expect(answered).toHaveBeenCalledWith("a"));
    expect(calls.map((c) => c.body)).toEqual([{ answer: "pattern" }]);
  });

  it("makes the pattern the primary answer when the ask has one", async () => {
    const calls = routeFetch({
      "POST /api/egress/asks/a": json(204),
      "POST /api/egress/asks/b": json(204),
    });
    const answered = vi.fn();
    render(
      <AskBanner
        asks={[ask("a", { pattern: "*.ipverse.net" }), ask("b")]}
        onAnswered={answered}
      />,
    );
    const banner = screen.getByRole("alert", { name: en.asks });
    const primary = within(banner).getByRole("button", {
      name: "Always allow *.ipverse.net",
    });
    expect(primary).toHaveClass("btn", "sm", "primary");
    fireEvent.click(primary);
    await waitFor(() => expect(answered).toHaveBeenCalledWith("a"));
    fireEvent.click(within(banner).getByRole("button", { name: en.onlyHost }));
    await waitFor(() => expect(answered).toHaveBeenCalledTimes(2));
    expect(calls.map((c) => c.body)).toEqual([
      { answer: "pattern" },
      { answer: "always" },
    ]);
  });

  it("counts from the moment a question arrives, not from the mount", () => {
    vi.useFakeTimers();
    try {
      vi.setSystemTime("2026-12-11T09:00:00Z");
      const { rerender } = render(
        <AskBanner asks={[]} onAnswered={() => {}} />,
      );
      vi.setSystemTime("2026-12-11T10:00:00Z");
      rerender(<AskBanner asks={[ask("a")]} onAnswered={() => {}} />);
      const shown = () => document.querySelector(".eg-left");
      expect(shown()).toHaveTextContent("10:00");
      act(() => void vi.advanceTimersByTime(1000));
      expect(shown()).toHaveTextContent("9:59");
    } finally {
      vi.useRealTimers();
    }
  });

  it("shows the description of the ask shown, none without one", () => {
    const { rerender } = render(
      <AskBanner
        asks={[ask("a", { description: "Payments API" }), ask("b")]}
        onAnswered={() => {}}
      />,
    );
    const banner = screen.getByRole("alert", { name: en.asks });
    expect(banner.querySelector(".eg-banner-what")).toHaveTextContent(
      "Payments API",
    );
    rerender(<AskBanner asks={[ask("b")]} onAnswered={() => {}} />);
    expect(banner.querySelector(".eg-banner-what")).toBeNull();
  });
});

describe("NetworkSection", () => {
  it("sets the mode and says when that fails", async () => {
    const calls = routeFetch({
      "GET /api/egress": json(200, overview()),
      "PUT /api/egress/mode": [
        json(200, overview({ mode: "strict" })),
        json(500, { code: "internal" }),
      ],
    });
    render(<NetworkSection waiting={1} onManage={() => {}} />);
    await screen.findByText(/Today: 1'284 connections/);
    expect(screen.getByRole("radio", { name: /Ask/ })).toBeChecked();
    fireEvent.click(screen.getByRole("radio", { name: /Strict/ }));
    await waitFor(() =>
      expect(screen.getByRole("radio", { name: /Strict/ })).toBeChecked(),
    );
    fireEvent.click(screen.getByRole("radio", { name: /Off/ }));
    await screen.findByText(en.modeFailed);
    expect(calls.filter((c) => c.method === "PUT").map((c) => c.body)).toEqual([
      { mode: "strict" },
      { mode: "off" },
    ]);
  });

  it("never lets an older read overwrite a newer one or the mode just set", async () => {
    const held: ((r: Response) => void)[] = [];
    const hold = () =>
      new Promise<Response>((r) => {
        held.push(r);
      }) as unknown as Response;
    routeFetch({
      "GET /api/egress": [hold, hold, hold],
      "PUT /api/egress/mode": json(200, overview({ mode: "strict" })),
    });
    const view = (waiting: number) => (
      <NetworkSection waiting={waiting} onManage={() => {}} />
    );
    const { rerender } = render(view(0));
    await waitFor(() => expect(held).toHaveLength(1));
    rerender(view(1));
    await waitFor(() => expect(held).toHaveLength(2));
    const today = (connections: number) =>
      json(200, overview({ today: { connections, blocked: 0, waiting: 0 } }));
    act(() => {
      held[1](today(22));
      held[0](today(11));
    });
    await screen.findByText(/Today: 22 connections/);
    expect(screen.queryByText(/Today: 11 connections/)).toBeNull();

    // A read under way when the owner picks another mode.
    rerender(view(2));
    await waitFor(() => expect(held).toHaveLength(3));
    fireEvent.click(screen.getByRole("radio", { name: /Strict/ }));
    await screen.findByText(/Today: 1'284 connections/);
    await act(async () => held[2](today(33)));
    expect(screen.queryByText(/Today: 33 connections/)).toBeNull();
    expect(screen.getByRole("radio", { name: /Strict/ })).toBeChecked();
  });

  it("marks unseen unapproved hosts by the way to the lists", async () => {
    routeFetch({ "GET /api/egress": json(200, overview()) });
    const { rerender } = render(
      <NetworkSection waiting={0} unseen={3} onManage={() => {}} />,
    );
    const manage = (await screen.findByText(en.manage)).closest("button")!;
    expect(manage).toHaveTextContent("3 new unapproved hosts");
    expect(manage.querySelectorAll(".log-dot")).toHaveLength(1);
    rerender(<NetworkSection waiting={0} unseen={0} onManage={() => {}} />);
    expect(manage).not.toHaveTextContent("unapproved");
    expect(manage.querySelector(".log-dot")).toBeNull();
  });
});

describe("NetworkPage", () => {
  const routes = (more: Record<string, Answer | Answer[]> = {}) =>
    routeFetch({
      "GET /api/egress": json(200, overview()),
      "GET /api/egress/rules": json(200, rules),
      "GET /api/egress/log": json(200, log),
      "GET /api/egress/unapproved": json(200, unapproved()),
      "POST /api/egress/seen": json(204),
      "DELETE /api/egress/rules/1": json(204),
      "POST /api/egress/rules": (c) =>
        (c.body as { pattern: string }).pattern === "bad.example"
          ? json(400, { code: "invalid_request", field: "pattern" })
          : json(201, rules[0]),
      ...more,
    });

  // The page opens on Unapproved; the rule tests start on Allowed. Shown,
  // Unapproved posts its seen mark: the tests count only rule posts.
  const openAllowed = async () =>
    fireEvent.click(await screen.findByRole("tab", { name: /Allowed/ }));
  const isRulePost = (c: FetchCall) =>
    c.method === "POST" && c.url === "/api/egress/rules";

  it("removes behind a confirm and adds by hand", async () => {
    const calls = routes();
    render(<NetworkPage projects={projects} onSettings={() => {}} />);
    await openAllowed();
    const row = (await screen.findByText("api.stripe.com")).closest("tr")!;
    fireEvent.click(
      within(row).getByRole("button", { name: "Remove api.stripe.com" }),
    );
    expect(calls.some((c) => c.method === "DELETE")).toBe(false);
    fireEvent.click(
      within(within(row).getByRole("alertdialog")).getByRole("button", {
        name: en.remove,
      }),
    );
    await waitFor(() =>
      expect(calls.some((c) => c.method === "DELETE")).toBe(true),
    );

    // Add by hand: a refusal says why; a good one goes through.
    const host = screen.getByRole("textbox", { name: en.addHost });
    fireEvent.change(host, { target: { value: "bad.example" } });
    fireEvent.click(screen.getByRole("button", { name: en.allow }));
    await screen.findByText(resources.en.errors.invalid_request);
    fireEvent.change(host, { target: { value: "ok.example" } });
    fireEvent.change(screen.getByRole("textbox", { name: en.addPort }), {
      target: { value: "8443" },
    });
    fireEvent.click(screen.getByRole("button", { name: en.allow }));
    await waitFor(() => expect(host).toHaveValue(""));
    expect(calls.filter(isRulePost).map((c) => c.body)).toEqual([
      { pattern: "bad.example", verdict: "allow" },
      { pattern: "ok.example", verdict: "allow", port: 8443 },
    ]);
  });

  it("merges sibling rules into their pattern, on their verdict's tab only", async () => {
    const calls = routeFetch({
      "GET /api/egress": json(
        200,
        overview({
          merge: [
            { pattern: "sa*.blob.example.net", verdict: "allow", count: 6 },
          ],
        }),
      ),
      "GET /api/egress/rules": json(200, rules),
      "GET /api/egress/log": json(200, log),
      "GET /api/egress/unapproved": json(200, unapproved()),
      "POST /api/egress/rules": json(201, rules[0]),
    });
    render(<NetworkPage projects={projects} onSettings={() => {}} />);
    await openAllowed();
    await screen.findByText("api.stripe.com");
    const line = screen.getByText("sa*.blob.example.net").closest("div")!;
    expect(line).toHaveTextContent("6 rules fit");
    fireEvent.click(within(line).getByRole("button", { name: en.merge }));
    await waitFor(() =>
      expect(calls.filter(isRulePost).map((c) => c.body)).toEqual([
        { pattern: "sa*.blob.example.net", verdict: "allow" },
      ]),
    );
    fireEvent.click(screen.getByRole("tab", { name: /Blocked 2/ }));
    expect(screen.queryByText("sa*.blob.example.net")).toBeNull();
  });

  it("refuses an IPv6 net and a bad port before sending a block", async () => {
    const calls = routes();
    render(<NetworkPage projects={projects} onSettings={() => {}} />);
    await openAllowed();
    await screen.findByText("api.stripe.com");
    fireEvent.click(screen.getByRole("tab", { name: /Blocked 2/ }));
    expect(screen.getByText("paste.rs")).toBeInTheDocument();
    // Answered for a question no session named: no project, still not by hand.
    expect(screen.getByText("intake.example").closest("tr")).toHaveTextContent(
      en.howAskedSandbox,
    );
    const host = screen.getByRole("textbox", { name: en.addHost });
    fireEvent.change(host, { target: { value: "2001:db8::/32" } });
    fireEvent.click(screen.getByRole("button", { name: en.block }));
    expect(screen.getByText(en.ipv6)).toBeInTheDocument();
    fireEvent.change(host, { target: { value: "a.example" } });
    fireEvent.change(screen.getByRole("textbox", { name: en.addPort }), {
      target: { value: "99999" },
    });
    fireEvent.click(screen.getByRole("button", { name: en.block }));
    expect(screen.getByText(en.invalidPattern)).toBeInTheDocument();
    expect(calls.some(isRulePost)).toBe(false);
  });

  it("allows from Recent for the project that asked", async () => {
    const calls = routes();
    render(<NetworkPage projects={projects} onSettings={() => {}} />);
    await openAllowed();
    await screen.findByText("api.stripe.com");
    fireEvent.click(screen.getByRole("tab", { name: /Recent 1/ }));
    const waiting = screen.getByText("w.example").closest("tr")!;
    fireEvent.click(within(waiting).getByRole("button", { name: en.allow }));
    await waitFor(() => expect(calls.filter(isRulePost)).toHaveLength(1));
    expect(calls.find(isRulePost)?.body).toEqual({
      pattern: "w.example",
      port: 443,
      verdict: "allow",
      projectId: "p1",
    });
  });

  it("shows the descriptions there are and reads again when rev changes", async () => {
    const said = (s: string) => ({ description: s });
    const calls = routeFetch({
      "GET /api/egress": json(
        200,
        overview({
          builtin: [
            { pattern: "github.com", why: "git, gh", ...said("Code hosting") },
            { pattern: "pypi.org", why: "pip" },
          ],
        }),
      ),
      "GET /api/egress/rules": json(200, [
        { ...rules[0], ...said("Payments API") },
        { ...rules[0], id: "4", pattern: "plain.example" },
      ]),
      "GET /api/egress/log": json(200, [
        { ...log[0], ...said("Waiting host") },
        { ...log[0], host: "quiet.example" },
      ]),
      "GET /api/egress/unapproved": json(200, unapproved()),
    });
    const { rerender } = render(
      <NetworkPage projects={projects} rev="0:0" onSettings={() => {}} />,
    );
    const what = (text: string) =>
      screen.getByText(text).closest("tr, li")!.querySelector(".eg-what");

    await openAllowed();
    const stripe = (await screen.findByText("api.stripe.com")).closest("tr")!;
    expect(stripe.querySelector(".eg-what")).toHaveTextContent("Payments API");
    expect(what("plain.example")).toBeNull();

    fireEvent.click(screen.getByRole("tab", { name: /Recent 2/ }));
    expect(what("w.example")).toHaveTextContent("Waiting host");
    expect(what("quiet.example")).toBeNull();

    fireEvent.click(screen.getByRole("tab", { name: /Built-in 2/ }));
    expect(what("github.com")).toHaveTextContent("Code hosting");
    expect(screen.getByText("git, gh")).toBeInTheDocument();
    expect(what("pypi.org")).toBeNull();

    const reads = () =>
      calls.filter((c) => c.url.split("?")[0] === "/api/egress/rules").length;
    expect(reads()).toBe(1);
    rerender(
      <NetworkPage projects={projects} rev="0:1" onSettings={() => {}} />,
    );
    await waitFor(() => expect(reads()).toBe(2));
  });

  it("never lets an older read overwrite a newer one", async () => {
    const held: ((r: Response) => void)[] = [];
    const hold = () =>
      new Promise<Response>((r) => {
        held.push(r);
      }) as unknown as Response;
    routeFetch({
      "GET /api/egress": json(200, overview()),
      "GET /api/egress/rules": [hold, hold],
      "GET /api/egress/log": json(200, log),
      "GET /api/egress/unapproved": json(200, unapproved()),
    });
    const { rerender } = render(
      <NetworkPage projects={projects} rev="0" onSettings={() => {}} />,
    );
    await waitFor(() => expect(held).toHaveLength(1));
    rerender(<NetworkPage projects={projects} rev="1" onSettings={() => {}} />);
    await waitFor(() => expect(held).toHaveLength(2));
    // Both answers in one go, the older one last: through the same steps,
    // its result lands after the newer one's, before the page renders.
    act(() => {
      held[1](json(200, [{ ...rules[0], pattern: "second.example" }]));
      held[0](json(200, [{ ...rules[0], pattern: "first.example" }]));
    });
    await openAllowed();
    await screen.findByText("second.example");
    expect(screen.queryByText("first.example")).toBeNull();
  });

  const seen = (calls: FetchCall[]) =>
    calls
      .filter((c) => c.method === "POST" && c.url === "/api/egress/seen")
      .map((c) => c.body);
  const tab = (name: RegExp) => screen.getByRole("tab", { name });
  const hostsShown = () =>
    screen
      .getAllByRole("row")
      .slice(1)
      .map((r) => r.querySelector(".eg-host")?.textContent);

  it("lists the unapproved hosts in the server's order, rules only for nameable ones", async () => {
    const calls = routes({
      "GET /api/egress/unapproved": json(
        200,
        unapproved({
          entries: [
            entry("w.example"),
            entry("203.0.113.7", {
              result: "refused",
              ruleable: false,
              projectIds: [],
            }),
            entry("buildhost", { result: "unlisted", ruleable: false }),
            entry("a.example", { result: "refused" }),
          ],
          total: 600,
        }),
      ),
    });
    render(<NetworkPage projects={projects} onSettings={() => {}} />);
    await screen.findByText("w.example");
    expect(tab(/Unapproved 600/)).toHaveAttribute("aria-selected", "true");
    expect(hostsShown()).toEqual([
      "w.example",
      "203.0.113.7",
      "buildhost",
      "a.example",
    ]);
    const buttons = (host: string) =>
      within(screen.getByText(host).closest("tr")!)
        .queryAllByRole("button")
        .map((b) => b.textContent);
    expect(buttons("203.0.113.7")).toEqual([]);
    expect(buttons("buildhost")).toEqual([]);
    expect(buttons("a.example")).toEqual([en.allow, en.block]);
    expect(screen.getByText(/Showing 4 of 600\./)).toBeInTheDocument();
    await waitFor(() =>
      expect(seen(calls)).toEqual([{ through: "2026-12-11T09:00:00Z" }]),
    );

    const filter = screen.getByRole("searchbox", { name: en.filter });
    fireEvent.change(filter, { target: { value: "build" } });
    expect(hostsShown()).toEqual(["buildhost"]);
    fireEvent.change(filter, { target: { value: "loom" } });
    expect(hostsShown()).toEqual(["w.example", "buildhost", "a.example"]);
    fireEvent.change(filter, { target: { value: "nowhere" } });
    expect(screen.getByText(en.nothing)).toBeInTheDocument();
  });

  it("opens on Unapproved without unseen hosts, and a later read does not switch", async () => {
    routes({
      "GET /api/egress/unapproved": [
        json(200, unapproved()),
        json(
          200,
          unapproved({
            entries: [entry("n.example"), ...log],
            total: 2,
            unseen: 1,
            through: "2026-12-11T10:30:00Z",
          }),
        ),
      ],
    });
    const { rerender } = render(
      <NetworkPage projects={projects} rev="0" onSettings={() => {}} />,
    );
    await screen.findByText("w.example");
    expect(tab(/Unapproved 1/)).toHaveAttribute("aria-selected", "true");
    expect(screen.getByText(en.unapprovedNote)).toBeInTheDocument();
    fireEvent.click(tab(/Allowed/));
    rerender(<NetworkPage projects={projects} rev="1" onSettings={() => {}} />);
    await screen.findByRole("tab", { name: /Unapproved 2/ });
    expect(tab(/Allowed/)).toHaveAttribute("aria-selected", "true");
  });

  it("marks seen only in a visible window, each mark once", async () => {
    let visibility: DocumentVisibilityState = "hidden";
    vi.spyOn(document, "visibilityState", "get").mockImplementation(
      () => visibility,
    );
    const show = () =>
      act(() => {
        visibility = "visible";
        document.dispatchEvent(new Event("visibilitychange"));
      });
    const later = "2026-12-11T10:30:00Z";
    const calls = routes({
      "GET /api/egress/unapproved": [
        json(200, unapproved({ unseen: 1 })),
        json(200, unapproved({ entries: [entry("w.example", { count: 5 })] })),
        json(
          200,
          unapproved({
            entries: [entry("n.example", { firstSeen: later }), ...log],
            total: 2,
            unseen: 1,
            through: later,
          }),
        ),
        json(
          200,
          unapproved({
            entries: [entry("n.example", { count: 9 }), ...log],
            total: 2,
            through: later,
          }),
        ),
      ],
    });
    const { rerender } = render(
      <NetworkPage projects={projects} rev="0" onSettings={() => {}} />,
    );
    // Opened on Unapproved in a hidden window: nothing is marked.
    await screen.findByText("w.example");
    expect(seen(calls)).toEqual([]);
    show();
    await waitFor(() =>
      expect(seen(calls)).toEqual([{ through: "2026-12-11T09:00:00Z" }]),
    );

    // The same mark again: not posted twice.
    rerender(<NetworkPage projects={projects} rev="1" onSettings={() => {}} />);
    await waitFor(() =>
      expect(screen.getByText("w.example").closest("tr")).toHaveTextContent(
        "5",
      ),
    );
    expect(seen(calls)).toHaveLength(1);

    // A new host while hidden: shown, not marked until the window shows.
    visibility = "hidden";
    rerender(<NetworkPage projects={projects} rev="2" onSettings={() => {}} />);
    await screen.findByText("n.example");
    expect(seen(calls)).toHaveLength(1);
    show();
    await waitFor(() => expect(seen(calls)).toHaveLength(2));
    expect(seen(calls)[1]).toEqual({ through: later });

    rerender(<NetworkPage projects={projects} rev="3" onSettings={() => {}} />);
    await waitFor(() =>
      expect(screen.getByText("n.example").closest("tr")).toHaveTextContent(
        "9",
      ),
    );
    expect(seen(calls)).toHaveLength(2);
  });

  it("allows an unapproved host and drops it from the list", async () => {
    const calls = routes({
      "GET /api/egress/unapproved": [
        json(200, unapproved({ unseen: 1 })),
        json(200, unapproved({ entries: [], total: 0 })),
      ],
    });
    render(<NetworkPage projects={projects} onSettings={() => {}} />);
    const row = (await screen.findByText("w.example")).closest("tr")!;
    fireEvent.click(within(row).getByRole("button", { name: en.allow }));
    await screen.findByText(en.emptyUnapproved);
    expect(screen.queryByText("w.example")).toBeNull();
    expect(tab(/Unapproved 0/)).toHaveAttribute("aria-selected", "true");
    expect(
      calls.find((c) => c.url === "/api/egress/rules" && c.method === "POST")
        ?.body,
    ).toEqual({
      pattern: "w.example",
      port: 443,
      verdict: "allow",
      projectId: "p1",
    });
  });

  // The generated names one pattern shares, under the domain of the names
  // themselves (Group in decide.go).
  const genHost = (n: number) =>
    `a0119a4fb6d6bb0${n}64e70e569004.dns4.ipverse.net`;
  const gen = (n: number, o: Partial<EgressLogEntry> = {}) =>
    entry(genHost(n), {
      pattern: "*.ipverse.net",
      count: 1,
      projectIds: ["p1"],
      ...o,
    });

  it("stands the generated names of one domain as one row and allows its pattern", async () => {
    const calls = routes({
      "GET /api/egress/unapproved": [
        json(
          200,
          unapproved({
            entries: [
              gen(1),
              entry("plain.example"),
              gen(2, { projectIds: [], count: 2 }),
              gen(3, { count: 4, lastSeen: "2026-12-11T10:30:00Z" }),
            ],
            total: 4,
          }),
        ),
        json(200, unapproved({ entries: [entry("plain.example")], total: 1 })),
      ],
    });
    render(<NetworkPage projects={projects} onSettings={() => {}} />);
    await screen.findByText("plain.example");
    // One group row where its first entry stood: the count, the union of the
    // projects, the sum and the newest last. No Block on it.
    expect(hostsShown()).toEqual(["*.ipverse.net", "plain.example"]);
    const row = screen.getByText("3 hosts").closest("tr")!;
    expect(row).toHaveTextContent("loom");
    expect(within(row).getAllByRole("cell")[3]).toHaveTextContent("7");
    expect(within(row).queryByRole("button", { name: en.block })).toBeNull();

    // Opened: its hosts below it, each with Allow and Block.
    const toggle = within(row).getByRole("button", {
      name: en.groupShow.replace("{{pattern}}", "*.ipverse.net"),
    });
    expect(toggle).toHaveAttribute("aria-expanded", "false");
    fireEvent.click(toggle);
    expect(toggle).toHaveAttribute("aria-expanded", "true");
    expect(hostsShown()).toEqual([
      "*.ipverse.net",
      genHost(1),
      genHost(2),
      genHost(3),
      "plain.example",
    ]);
    for (const host of [genHost(1), genHost(2), genHost(3)]) {
      const r = screen.getByText(host).closest("tr")!;
      expect(
        within(r).getByRole("button", { name: en.allow }),
      ).toBeInTheDocument();
      expect(
        within(r).getByRole("button", { name: en.block }),
      ).toBeInTheDocument();
    }

    // Allow takes the pattern; the reload without them drops the row.
    fireEvent.click(
      within(row).getByRole("button", {
        name: en.allowPattern.replace("{{pattern}}", "*.ipverse.net"),
      }),
    );
    await waitFor(() => expect(calls.filter(isRulePost)).toHaveLength(1));
    expect(calls.find(isRulePost)?.body).toEqual({
      pattern: "*.ipverse.net",
      port: 443,
      verdict: "allow",
    });
    await waitFor(() => expect(screen.queryByText("3 hosts")).toBeNull());
    expect(screen.queryByText(genHost(1))).toBeNull();
  });

  it("keeps a lone patterned entry a host row; the Recent tab does not group", async () => {
    routes({
      "GET /api/egress/log": json(200, [gen(1), gen(2)]),
      "GET /api/egress/unapproved": json(
        200,
        unapproved({ entries: [gen(1), entry("plain.example")], total: 2 }),
      ),
    });
    render(<NetworkPage projects={projects} onSettings={() => {}} />);
    await screen.findByText("plain.example");
    const lone = screen.getByText(genHost(1)).closest("tr")!;
    expect(
      within(lone).getByRole("button", { name: en.allow }),
    ).toBeInTheDocument();
    expect(
      within(lone).getByRole("button", { name: en.block }),
    ).toBeInTheDocument();
    expect(
      screen.queryByRole("button", {
        name: en.groupShow.replace("{{pattern}}", "*.ipverse.net"),
      }),
    ).toBeNull();
    // Recent shows the same names as hosts, one row each.
    fireEvent.click(tab(/Recent 2/));
    expect(hostsShown()).toEqual([genHost(1), genHost(2)]);
  });
});
