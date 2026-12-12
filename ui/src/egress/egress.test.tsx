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
  AppEvent,
  EgressAsk,
  EgressLogEntry,
  EgressOverview,
  EgressRule,
  Project,
} from "../api/types.gen";
import { formatDateTime } from "../i18n/format";
import { resources } from "../i18n/resources";
import { json, routeFetch } from "../test/routeFetch";
import { AskBanner, focusAskBanner, left } from "./AskBanner";
import { DeleteRulesNote } from "./DeleteRulesNote";
import { NetworkPage } from "./NetworkPage";
import { NetworkSection } from "./NetworkSection";
import { applyAskEvent, joinFollowers, useEgressAsks } from "./useEgressAsks";

const en = resources.en.egress;

const overview = (o: Partial<EgressOverview> = {}): EgressOverview => ({
  enabled: true,
  mode: "ask",
  state: "locked",
  checkedAt: "2026-12-11T10:05:00Z",
  today: { connections: 1284, blocked: 3, waiting: 1 },
  allowed: 1,
  blocked: 2,
  builtin: [{ pattern: "github.com", why: "git, gh" }],
  own: [{ address: "203.0.113.9", name: "flow.example.com" }],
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
    lastUsed: "2026-12-11T09:00:00Z",
  },
  {
    id: "2",
    kind: "host",
    pattern: "paste.rs",
    port: 8443,
    verdict: "deny",
    projectId: "p1",
    createdAt: "2026-12-10T10:00:00Z",
  },
  {
    id: "3",
    kind: "net",
    pattern: "198.51.100.0/24",
    verdict: "deny",
    fromEnv: true,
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
    lastSeen: "2026-12-11T10:00:00Z",
    ruleable: true,
  },
  {
    host: "github.com",
    port: 443,
    result: "builtin",
    projectIds: [],
    count: 40,
    lastSeen: "2026-12-11T09:00:00Z",
    ruleable: true,
  },
  {
    host: "93.184.216.34",
    port: 443,
    result: "refused",
    projectIds: [],
    count: 1,
    lastSeen: "2026-12-11T08:00:00Z",
    ruleable: false,
  },
];

const projects = [{ id: "p1", name: "loom" }] as Project[];

afterEach(() => {
  vi.unstubAllGlobals();
  vi.useRealTimers();
});

describe("applyAskEvent", () => {
  it("adds once, in order, and settles", () => {
    const b = ask("b", { askedAt: "2026-12-11T10:01:00Z" });
    let list = applyAskEvent([], { kind: "egress.asked", egressAsk: b });
    list = applyAskEvent(list, { kind: "egress.asked", egressAsk: ask("a") });
    list = applyAskEvent(list, { kind: "egress.asked", egressAsk: b });
    expect(list.map((a) => a.id)).toEqual(["a", "b"]);
    const same = applyAskEvent(list, {
      kind: "egress.settled",
      egressAskId: "x",
    });
    expect(same).toBe(list);
    list = applyAskEvent(list, { kind: "egress.settled", egressAskId: "a" });
    expect(list.map((a) => a.id)).toEqual(["b"]);
    expect(applyAskEvent(list, { kind: "session.updated" } as AppEvent)).toBe(
      list,
    );
  });
});

describe("useEgressAsks", () => {
  it("reads on mount and on reopen, follows the frames", async () => {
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
    // A reopen reads again; a frame during the read is applied on top.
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
    act(() => result.current.drop("b"));
    expect(result.current.asks.map((a) => a.id)).toEqual(["c"]);
    act(() =>
      result.current.follower.onEvent({ kind: "session.updated" } as AppEvent),
    );
    expect(result.current.asks.map((a) => a.id)).toEqual(["c"]);
  });

  it("joins followers", () => {
    const a = { onEvent: vi.fn(), onOpen: vi.fn() };
    const b = { onEvent: vi.fn(), onOpen: vi.fn() };
    const j = joinFollowers(a, b);
    j.onOpen();
    j.onEvent({ kind: "egress.settled" });
    expect(
      [a.onOpen, b.onOpen, a.onEvent, b.onEvent].map(
        (f) => f.mock.calls.length,
      ),
    ).toEqual([1, 1, 1, 1]);
  });
});

describe("AskBanner", () => {
  it("counts down", () => {
    const at = Date.parse("2026-12-11T10:10:00Z");
    expect(left("2026-12-11T10:10:00Z", at - 112_000)).toBe("1:52");
    expect(left("2026-12-11T10:10:00Z", at + 5_000)).toBe("0:00");
  });

  it("names the session and answers", async () => {
    const calls = routeFetch({
      "POST /api/egress/asks/a": [json(500, { code: "internal" }), json(204)],
    });
    const answered = vi.fn();
    render(
      <AskBanner
        asks={[
          ask("a", {
            projectId: "p1",
            projectName: "loom",
            sessionTitle: "Fix login",
          }),
          ask("b"),
        ]}
        onAnswered={answered}
      />,
    );
    const banner = screen.getByRole("alert", { name: en.asks });
    expect(banner).toHaveTextContent("loom › Fix login wants to reach");
    expect(banner).toHaveTextContent("a.example:443");
    expect(banner).toHaveTextContent("+1");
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

  it("says the sandbox when no session named itself, nothing without asks", () => {
    const { rerender } = render(
      <AskBanner asks={[ask("a")]} onAnswered={() => {}} />,
    );
    expect(screen.getByRole("alert")).toHaveTextContent(
      "The sandbox wants to reach",
    );
    expect(screen.getByRole("alert")).toHaveTextContent(en.askDetailSandbox);
    rerender(<AskBanner asks={[]} onAnswered={() => {}} />);
    expect(screen.queryByRole("alert")).toBeNull();
  });

  it("takes the focus itself, not an answer, and without a banner nothing", () => {
    focusAskBanner();
    const { rerender } = render(
      <AskBanner asks={[ask("a")]} onAnswered={() => {}} />,
    );
    focusAskBanner();
    expect(screen.getByRole("alert")).toHaveFocus();
    rerender(<AskBanner asks={[]} onAnswered={() => {}} />);
    expect(() => focusAskBanner()).not.toThrow();
  });
});

describe("NetworkSection", () => {
  it("shows the state, counts and own address, sets the mode", async () => {
    const calls = routeFetch({
      "GET /api/egress": json(200, overview()),
      "PUT /api/egress/mode": [
        json(200, overview({ mode: "strict" })),
        json(500, { code: "internal" }),
      ],
    });
    const manage = vi.fn();
    render(<NetworkSection waiting={1} onManage={manage} />);
    await screen.findByText(/Today: 1'284 connections/);
    expect(screen.getByText(/Egress lock/)).toHaveClass("pill-ok");
    expect(
      screen.getByText(
        `Checked ${formatDateTime(new Date("2026-12-11T10:05:00Z"))}.`,
        { exact: false },
      ),
    ).toBeInTheDocument();
    expect(screen.getByText("203.0.113.9")).toBeInTheDocument();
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
    fireEvent.click(screen.getByRole("button", { name: /Manage hosts/ }));
    expect(manage).toHaveBeenCalled();
  });

  it("checks the lock now: busy, then the fresh state and time", async () => {
    const calls = routeFetch({
      "GET /api/egress": json(200, overview()),
      "POST /api/egress/check": [
        json(
          200,
          overview({ state: "not_locked", checkedAt: "2026-12-11T10:30:00Z" }),
        ),
        json(503, { code: "sandbox_unavailable" }),
      ],
    });
    render(<NetworkSection waiting={0} onManage={() => {}} />);
    const button = await screen.findByRole("button", { name: en.checkNow });
    fireEvent.click(button);
    expect(screen.getByRole("button", { name: en.checking })).toBeDisabled();
    expect(await screen.findByText(/not locked/)).toHaveClass("pill-sun");
    expect(
      screen.getByText(
        `Checked ${formatDateTime(new Date("2026-12-11T10:30:00Z"))}.`,
        { exact: false },
      ),
    ).toBeInTheDocument();
    fireEvent.click(screen.getByRole("button", { name: en.checkNow }));
    await screen.findByText(
      "Could not check now: The sandbox is not reachable right now.",
    );
    // The last state stands.
    expect(screen.getByText(/not locked/)).toHaveClass("pill-sun");
    expect(screen.getByRole("button", { name: en.checkNow })).toBeEnabled();
    expect(calls.filter((c) => c.method === "POST")).toHaveLength(2);
  });

  it("offers no check while the switch is off", async () => {
    routeFetch({
      "GET /api/egress": json(200, overview({ enabled: false, state: "off" })),
    });
    render(<NetworkSection waiting={0} onManage={() => {}} />);
    await screen.findByText(/Today:/);
    expect(
      screen.queryByRole("button", { name: en.checkNow }),
    ).not.toBeInTheDocument();
  });

  it("offers a retry when the overview fails", async () => {
    routeFetch({
      "GET /api/egress": [
        json(500, { code: "internal" }),
        json(200, overview({ state: "not_locked", own: [] })),
      ],
    });
    render(<NetworkSection waiting={0} onManage={() => {}} />);
    fireEvent.click(await screen.findByRole("button", { name: en.retry }));
    expect(await screen.findByText(/not locked/)).toHaveClass("pill-sun");
  });
});

describe("NetworkPage", () => {
  const routes = () =>
    routeFetch({
      "GET /api/egress": json(200, overview()),
      "GET /api/egress/rules": json(200, rules),
      "GET /api/egress/log": json(200, log),
      "DELETE /api/egress/rules/1": json(204),
      "POST /api/egress/rules": (c) =>
        (c.body as { pattern: string }).pattern === "bad.example"
          ? json(400, { code: "invalid_request", field: "pattern" })
          : json(201, rules[0]),
    });

  it("checks the lock now in its header, the lists kept", async () => {
    routeFetch({
      "GET /api/egress": json(200, overview()),
      "GET /api/egress/rules": json(200, rules),
      "GET /api/egress/log": json(200, log),
      "POST /api/egress/check": json(200, overview({ state: "proxy_down" })),
    });
    render(<NetworkPage projects={projects} onSettings={() => {}} />);
    await screen.findByText("api.stripe.com");
    fireEvent.click(screen.getByRole("button", { name: en.checkNow }));
    expect(await screen.findByText(/no way out/)).toBeInTheDocument();
    expect(screen.getByText("api.stripe.com")).toBeInTheDocument();
  });

  it("lists, removes behind a confirm and adds by hand", async () => {
    const calls = routes();
    const settings = vi.fn();
    render(<NetworkPage projects={projects} onSettings={settings} />);
    const row = (await screen.findByText("api.stripe.com")).closest("tr")!;
    expect(row).toHaveTextContent("loom");
    fireEvent.click(
      within(row).getByRole("button", { name: "Remove api.stripe.com" }),
    );
    const confirm = within(row).getByRole("alertdialog");
    expect(confirm).toHaveTextContent(
      "Remove api.stripe.com for the whole sandbox? The next connection from any project asks you again.",
    );
    fireEvent.click(within(confirm).getByRole("button", { name: en.cancel }));
    expect(within(row).queryByRole("alertdialog")).toBeNull();
    fireEvent.click(
      within(row).getByRole("button", { name: "Remove api.stripe.com" }),
    );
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
    expect(calls.filter((c) => c.method === "POST").map((c) => c.body)).toEqual(
      [
        { pattern: "bad.example", verdict: "allow" },
        { pattern: "ok.example", verdict: "allow", port: 8443 },
      ],
    );
    fireEvent.click(screen.getByRole("button", { name: /Settings/ }));
    expect(settings).toHaveBeenCalled();
  });

  it("shows blocked hosts, addresses and Flow's own; refuses IPv6", async () => {
    const calls = routes();
    render(<NetworkPage projects={projects} onSettings={() => {}} />);
    await screen.findByText("api.stripe.com");
    fireEvent.click(screen.getByRole("tab", { name: /Blocked 3/ }));
    const fromEnv = screen.getByText("198.51.100.0/24").closest("tr")!;
    expect(fromEnv).toHaveTextContent(en.address);
    expect(fromEnv).toHaveTextContent(en.howFromEnv);
    expect(screen.getByText("203.0.113.9").closest("tr")).toHaveTextContent(
      "Flow's own address, from flow.example.com",
    );
    expect(screen.getByText("paste.rs").closest("tr")).toHaveTextContent(
      "port 8443",
    );
    fireEvent.click(screen.getByRole("button", { name: "Unblock paste.rs" }));
    expect(screen.getByRole("alertdialog")).toHaveTextContent(
      "Unblock paste.rs for the whole sandbox?",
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
    // The filter narrows the list.
    fireEvent.change(screen.getByRole("searchbox"), {
      target: { value: "paste" },
    });
    expect(screen.queryByText("198.51.100.0/24")).toBeNull();
    fireEvent.change(screen.getByRole("searchbox"), {
      target: { value: "nothing-like-it" },
    });
    expect(screen.getByText(en.nothing)).toBeInTheDocument();
    expect(calls.some((c) => c.method === "POST")).toBe(false);
  });

  it("answers from Recent and shows the built-in list", async () => {
    const calls = routes();
    render(<NetworkPage projects={projects} onSettings={() => {}} />);
    await screen.findByText("api.stripe.com");
    fireEvent.click(screen.getByRole("tab", { name: /Recent 3/ }));
    const waiting = screen.getByText("w.example:443").closest("tr")!;
    expect(waiting).toHaveTextContent(en.resultWaiting);
    expect(waiting).toHaveTextContent("loom");
    const builtin = screen.getByText("github.com:443").closest("tr")!;
    expect(within(builtin).queryByRole("button")).toBeNull();
    // An address: no rule can name it, no buttons.
    const addr = screen.getByText("93.184.216.34:443").closest("tr")!;
    expect(within(addr).queryByRole("button")).toBeNull();
    fireEvent.click(within(waiting).getByRole("button", { name: en.allow }));
    await waitFor(() =>
      expect(calls.filter((c) => c.method === "POST")).toHaveLength(1),
    );
    expect(calls.find((c) => c.method === "POST")?.body).toEqual({
      pattern: "w.example",
      port: 443,
      verdict: "allow",
      projectId: "p1",
    });
    fireEvent.click(screen.getByRole("tab", { name: /Built-in 1/ }));
    expect(screen.getByText("git, gh")).toBeInTheDocument();
    expect(screen.getByText(en.builtinNote)).toBeInTheDocument();
  });

  it("offers a retry when the lists fail", async () => {
    routeFetch({
      "GET /api/egress": [
        json(500, { code: "internal" }),
        json(200, overview()),
      ],
      "GET /api/egress/rules": json(200, []),
      "GET /api/egress/log": json(200, []),
    });
    render(<NetworkPage projects={[]} onSettings={() => {}} />);
    fireEvent.click(await screen.findByRole("button", { name: en.retry }));
    expect(await screen.findByText(en.emptyAllowed)).toBeInTheDocument();
  });
});

describe("DeleteRulesNote", () => {
  it("names the rules the project asked for first", async () => {
    routeFetch({ "GET /api/egress/rules": json(200, rules) });
    render(<DeleteRulesNote projectId="p1" name="loom" />);
    expect(
      await screen.findByText(
        /2 network rules loom asked for first go with it: api.stripe.com \(allowed\), paste.rs \(blocked\)/,
      ),
    ).toBeInTheDocument();
  });

  it("says nothing without rules", async () => {
    const calls = routeFetch({ "GET /api/egress/rules": json(200, rules) });
    const { container } = render(
      <DeleteRulesNote projectId="other" name="x" />,
    );
    await waitFor(() => expect(calls).toHaveLength(1));
    expect(container).toBeEmptyDOMElement();
  });
});
