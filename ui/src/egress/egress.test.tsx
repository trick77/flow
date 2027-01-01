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
  EgressAllowance,
  EgressAsk,
  EgressLogEntry,
  EgressOverview,
  EgressRule,
  EgressUnapproved,
  Project,
} from "../api/types.gen";
import { resources } from "../i18n/resources";
import { RETRY_BASE_MS } from "../sidebar/useSessions";
import {
  json,
  routeFetch,
  type Answer,
  type FetchCall,
} from "../test/routeFetch";
import { AskBanner } from "./AskBanner";
import { NetworkPage } from "./NetworkPage";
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

describe("a failed read on reopen", () => {
  beforeEach(() => vi.useFakeTimers());
  afterEach(() => vi.useRealTimers());

  const failed = json(503, { code: "internal" });

  it("of the open questions is tried again, waiting longer, until unmounted", async () => {
    const calls = routeFetch({
      "GET /api/egress/asks": [
        json(200, []),
        failed,
        failed,
        json(200, [ask("a")]),
        failed,
      ],
    });
    const { result, unmount } = renderHook(() => useEgressAsks());
    await act(() => vi.advanceTimersByTimeAsync(0));
    act(() => result.current.follower.onOpen());
    await act(() => vi.advanceTimersByTimeAsync(0));
    expect(calls).toHaveLength(2);
    await act(() => vi.advanceTimersByTimeAsync(RETRY_BASE_MS));
    expect(calls).toHaveLength(3);
    // The wait doubles.
    await act(() => vi.advanceTimersByTimeAsync(RETRY_BASE_MS));
    expect(calls).toHaveLength(3);
    await act(() => vi.advanceTimersByTimeAsync(RETRY_BASE_MS));
    expect(result.current.asks.map((a) => a.id)).toEqual(["a"]);
    await act(() => vi.advanceTimersByTimeAsync(60_000));
    expect(calls).toHaveLength(4);

    act(() => result.current.follower.onOpen());
    await act(() => vi.advanceTimersByTimeAsync(0));
    expect(vi.getTimerCount()).toBe(1);
    unmount();
    expect(vi.getTimerCount()).toBe(0);
  });

  it("of the unseen count is tried again", async () => {
    routeFetch({
      "GET /api/egress/unseen": [
        json(200, { count: 0 }),
        failed,
        json(200, { count: 1 }),
      ],
    });
    const { result } = renderHook(() => useEgressUnseen());
    await act(() => vi.advanceTimersByTimeAsync(0));
    act(() => result.current.follower.onOpen());
    await act(() => vi.advanceTimersByTimeAsync(0));
    expect(result.current.count).toBe(0);
    await act(() => vi.advanceTimersByTimeAsync(RETRY_BASE_MS));
    expect(result.current.count).toBe(1);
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

describe("NetworkPage", () => {
  beforeEach(() => window.localStorage.clear());

  const routes = (more: Record<string, Answer | Answer[]> = {}) =>
    routeFetch({
      "GET /api/egress": json(200, overview()),
      "GET /api/egress/rules": json(200, rules),
      "GET /api/egress/allowances": json(200, []),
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

  // The page opens on To decide; the rule tests start on Allowed. Shown,
  // To decide posts its seen mark: the tests count only rule posts.
  const openAllowed = async () =>
    fireEvent.click(await screen.findByRole("tab", { name: /Allowed/ }));
  const isRulePost = (c: FetchCall) =>
    c.method === "POST" && c.url === "/api/egress/rules";
  const tab = (name: RegExp) => screen.getByRole("tab", { name });
  const hostsShown = () =>
    [...document.querySelectorAll("tbody .eg-host")].map(
      (h) => h.textContent ?? "",
    );
  const rowOf = (host: string) => screen.getByText(host).closest("tr")!;
  const buttonsOf = (host: string) =>
    within(rowOf(host))
      .queryAllByRole("button")
      .map((b) => b.textContent);

  it("sets the mode and says when that fails", async () => {
    const calls = routes({
      "GET /api/egress": [
        json(200, overview()),
        json(200, overview({ mode: "strict" })),
      ],
      "PUT /api/egress/mode": [
        json(200, overview({ mode: "strict" })),
        json(500, { code: "internal" }),
      ],
    });
    render(<NetworkPage projects={projects} />);
    await screen.findByText(/Today: 1'284 connections/);
    const mode = (name: string) => screen.getByRole("radio", { name });
    expect(mode(en.modeAsk)).toBeChecked();
    expect(screen.getByText(en.modeAskHint)).toBeInTheDocument();
    fireEvent.click(mode(en.modeStrict));
    await screen.findByText(en.modeStrictHint);
    fireEvent.click(mode(en.modeOff));
    await screen.findByText(en.modeFailed);
    expect(mode(en.modeStrict)).toBeChecked();
    expect(calls.filter((c) => c.method === "PUT").map((c) => c.body)).toEqual([
      { mode: "strict" },
      { mode: "off" },
    ]);
  });

  it("never lets a read under way undo the mode just set", async () => {
    const held: ((r: Response) => void)[] = [];
    const hold = () =>
      new Promise<Response>((r) => {
        held.push(r);
      }) as unknown as Response;
    routes({
      "GET /api/egress": [
        json(200, overview()),
        hold,
        json(200, overview({ mode: "strict" })),
      ],
      "PUT /api/egress/mode": json(200, overview({ mode: "strict" })),
      "GET /api/egress/rules": [json(200, []), json(200, []), json(200, rules)],
    });
    const { rerender } = render(<NetworkPage projects={projects} rev="0" />);
    await screen.findByRole("tab", { name: /Blocked 0/ });
    rerender(<NetworkPage projects={projects} rev="1" />);
    await waitFor(() => expect(held).toHaveLength(1));
    fireEvent.click(screen.getByRole("radio", { name: en.modeStrict }));
    await screen.findByRole("tab", { name: /Blocked 2/ });
    await act(async () => {
      held[0](json(200, overview()));
      for (let n = 0; n < 20; n++) await Promise.resolve();
    });
    expect(screen.getByRole("radio", { name: en.modeStrict })).toBeChecked();
  });

  it("dots a tab for a newer rule until it is opened, none on the first visit", async () => {
    const at = (createdAt: string, o: Partial<EgressRule>) => ({
      ...rules[0],
      createdAt,
      ...o,
    });
    const later = at("2026-12-11T10:00:00Z", { id: "9", pattern: "n.example" });
    const deny = at("2026-12-11T11:00:00Z", {
      id: "10",
      pattern: "d.example",
      verdict: "deny",
    });
    routes({
      "GET /api/egress/rules": [
        json(200, rules),
        json(200, [...rules, later]),
        json(200, [...rules, later, deny]),
      ],
    });
    const dotted = (name: RegExp) =>
      within(screen.getByRole("tab", { name })).queryByText(en.tabChanged) !==
      null;
    const first = render(<NetworkPage projects={projects} />);
    await screen.findByRole("tab", { name: /Allowed 1/ });
    expect(dotted(/^Allowed/)).toBe(false);
    expect(dotted(/^Blocked/)).toBe(false);
    first.unmount();

    // The next visit: a rule came since, on Allowed only.
    const { rerender } = render(<NetworkPage projects={projects} rev="0" />);
    await screen.findByRole("tab", { name: /Allowed 2/ });
    expect(dotted(/^Allowed/)).toBe(true);
    expect(dotted(/^Blocked/)).toBe(false);
    await openAllowed();
    expect(dotted(/^Allowed/)).toBe(false);
    expect(within(rowOf("n.example")).getByText(en.new)).toBeInTheDocument();
    expect(within(rowOf("api.stripe.com")).queryByText(en.new)).toBeNull();

    // While Allowed is open, one comes on Blocked; what was shown stays shown.
    rerender(<NetworkPage projects={projects} rev="1" />);
    await screen.findByRole("tab", { name: /Blocked 3/ });
    expect(dotted(/^Blocked/)).toBe(true);
    fireEvent.click(screen.getByRole("tab", { name: /To decide/ }));
    expect(dotted(/^Allowed/)).toBe(false);
  });

  it("works without a localStorage", async () => {
    vi.spyOn(window, "localStorage", "get").mockImplementation(() => {
      throw new Error("blocked");
    });
    routes();
    render(<NetworkPage projects={projects} />);
    await openAllowed();
    expect(screen.getByText("api.stripe.com")).toBeInTheDocument();
  });

  const headings = () =>
    screen
      .queryAllByRole("columnheader")
      .concat(screen.queryAllByRole("rowheader"))
      .map((h) => h.textContent);
  const groups = () =>
    [...document.querySelectorAll(".eg-group")].map((g) => g.textContent);
  const SEP = `${String.fromCharCode(0x2002)}·${String.fromCharCode(0x2002)}`;
  const NEW = (n: number) => `${en.groupNew}${SEP}${n}`;
  const EARLIER = (n: number) => `${en.groupEarlier}${SEP}${n}`;

  it("groups To decide, and keeps what came as new for the visit", async () => {
    const e = (host: string, min: number, isNew = false) =>
      entry(host, {
        result: "unlisted",
        lastSeen: `2026-12-11T10:${String(min).padStart(2, "0")}:00Z`,
        new: isNew,
      });
    routes({
      "GET /api/egress/unapproved": [
        json(
          200,
          unapproved({
            entries: [
              entry("w.example"),
              e("old.example", 10),
              e("n1.example", 11, true),
              e("older.example", 9),
            ],
            total: 4,
          }),
        ),
        // The mark is past the first ones; another came.
        json(
          200,
          unapproved({
            entries: [
              e("n2.example", 30, true),
              e("n1.example", 11),
              e("old.example", 10),
              e("older.example", 9),
            ],
            total: 4,
            through: "2026-12-11T10:31:00Z",
          }),
        ),
      ],
    });
    const { rerender } = render(
      <NetworkPage
        projects={projects}
        rev="0"
        asks={[
          ask("v", { askedAt: "2026-12-11T09:59:00Z" }),
          ask("w", { askedAt: "2026-12-11T10:00:00Z", projectName: "loom" }),
        ]}
      />,
    );
    await screen.findByText("n1.example");
    expect(headings()).toContain(en.decideResult);
    expect(groups()).toEqual([en.groupWaiting, NEW(1), EARLIER(2)]);
    expect(hostsShown()).toEqual([
      "w.example",
      "v.example",
      "n1.example",
      "old.example",
      "older.example",
    ]);
    expect(within(tab(/To decide/)).getByText("1 new")).toBeInTheDocument();

    rerender(<NetworkPage projects={projects} rev="1" />);
    await screen.findByText("n2.example");
    expect(groups()).toEqual([NEW(2), EARLIER(2)]);
    expect(hostsShown().slice(0, 2)).toEqual(["n2.example", "n1.example"]);
    expect(within(tab(/To decide/)).getByText("2 new")).toBeInTheDocument();
  });

  it("answers an open question from its row", async () => {
    const calls = routes({ "POST /api/egress/asks/w": json(204) });
    const answered = vi.fn();
    render(
      <NetworkPage
        projects={projects}
        asks={[ask("w", { pattern: "*.example" })]}
        onAnswered={answered}
      />,
    );
    await screen.findByText("w.example");
    expect(buttonsOf("w.example")).toEqual([
      "Always allow *.example",
      en.onlyHost,
      en.hour,
      en.answerBlock,
    ]);
    fireEvent.click(
      within(rowOf("w.example")).getByRole("button", { name: en.hour }),
    );
    await waitFor(() => expect(answered).toHaveBeenCalledWith("w"));
    expect(calls.find((c) => c.url === "/api/egress/asks/w")?.body).toEqual({
      answer: "hour",
    });
  });

  const hour = (host: string, o: Partial<EgressAllowance> = {}) => ({
    id: `${host}:0`,
    host,
    since: "2026-12-11T10:00:00Z",
    until: "2026-12-11T11:00:00Z",
    ...o,
  });

  it.each([
    ["right", 0],
    ["10 min ahead", 10 * 60_000],
    ["10 min behind", -10 * 60_000],
  ])("allows for an hour, the browser's clock %s", async (_, ahead) => {
    vi.useFakeTimers();
    try {
      vi.setSystemTime(Date.parse("2026-12-11T10:00:00Z") + ahead);
      const through = () => new Date(Date.now() - ahead).toISOString();
      const calls = routes({
        "GET /api/egress/unapproved": [
          () => json(200, unapproved({ through: through() })),
          () =>
            json(
              200,
              unapproved({ entries: [], total: 0, through: through() }),
            ),
        ],
        "POST /api/egress/allowances": json(201, hour("w.example")),
        // Still listed by the read at its end, the next one fails.
        "GET /api/egress/allowances": [
          json(200, []),
          json(200, [hour("w.example")]),
          json(200, [hour("w.example")]),
          json(500, { code: "internal" }),
          json(200, []),
        ],
      });
      const pass = (ms: number) =>
        act(async () => void (await vi.advanceTimersByTimeAsync(ms)));
      const view = render(<NetworkPage projects={projects} />);
      await pass(0);
      fireEvent.click(
        within(rowOf("w.example")).getByRole("button", { name: en.allowHour }),
      );
      await pass(0);
      expect(
        calls.find(
          (c) => c.method === "POST" && c.url === "/api/egress/allowances",
        )?.body,
      ).toEqual({ host: "w.example", port: 443 });
      expect(screen.getByText(en.emptyUnapproved)).toBeInTheDocument();
      fireEvent.click(tab(/Allowed 2/));
      expect(rowOf("w.example")).toHaveTextContent("Until 12:00 · 60 min left");
      await pass(17 * 60_000);
      expect(rowOf("w.example")).toHaveTextContent("43 min left");

      const reads = () =>
        calls.filter((c) => c.url === "/api/egress/unapproved").length;
      const before = reads();
      await pass(43 * 60_000 - 1);
      expect(screen.getByText("w.example")).toBeInTheDocument();
      expect(reads()).toBe(before);
      await pass(1);
      expect(reads()).toBe(before + 1);
      // Listed is shown, and read again a minute later, also after a failure.
      for (const n of [1, 2]) {
        await pass(60_000 - 1);
        expect(rowOf("w.example")).toHaveTextContent("· 0 min left");
        expect(buttonsOf("w.example")).toContain(en.endNow);
        expect(reads()).toBe(before + n);
        await pass(1);
      }
      expect(reads()).toBe(before + 3);
      expect(screen.queryByText("w.example")).toBeNull();
      expect(tab(/Allowed 1/)).toBeInTheDocument();
      view.unmount();
      expect(vi.getTimerCount()).toBe(0);
    } finally {
      vi.useRealTimers();
    }
  });

  const running = hour("h.example");

  it("makes a rule of an hour's allowance, then ends it, also one just over", async () => {
    const calls = routes({
      "GET /api/egress/allowances": [json(200, [running]), json(200, [])],
      "GET /api/egress/log": json(200, [entry("h.example")]),
      "DELETE /api/egress/allowances/h.example%3A0": json(404, {
        code: "not_found",
      }),
    });
    render(<NetworkPage projects={projects} />);
    await openAllowed();
    fireEvent.click(screen.getByRole("button", { name: en.allowAlways }));
    await waitFor(() => expect(screen.queryByText("h.example")).toBeNull());
    expect(
      calls
        .filter((c) => c.method !== "GET" && !c.url.endsWith("/seen"))
        .map((c) => [c.method, c.body]),
    ).toEqual([
      ["POST", { pattern: "h.example", verdict: "allow", projectId: "p1" }],
      ["DELETE", undefined],
    ]);
    expect(document.querySelector(".page-error")).toBeNull();
  });

  it("finds a host in every list, once, where it stands strongest", async () => {
    const rule = (
      id: string,
      pattern: string,
      o: Partial<EgressRule> = {},
    ) => ({
      ...rules[0],
      id,
      pattern,
      ...o,
    });
    const logged = (host: string, result: EgressLogEntry["result"]) =>
      entry(host, { result });
    const calls = routes({
      "GET /api/egress": json(
        200,
        overview({ builtin: [{ pattern: "b.find.example", why: "npm" }] }),
      ),
      "GET /api/egress/rules": json(200, [
        rule("1", "allow.find.example"),
        rule("2", "deny.find.example", { verdict: "deny" }),
        // Beaten: a block and an allowance hold the same host.
        rule("3", "deny.find.example"),
        rule("4", "h.example", { port: 443 }),
      ]),
      "GET /api/egress/allowances": json(200, [
        { ...running, description: "find me" },
      ]),
      "GET /api/egress/log": json(200, [
        logged("allow.find.example", "allowed"),
        logged("deny.find.example", "blocked"),
        logged("h.example", "allowed"),
        logged("wide.find.example", "allowed"),
        logged("open.find.example", "unlisted"),
        logged("seen.find.example", "unlisted"),
        logged("other.example", "unlisted"),
      ]),
      "GET /api/egress/unapproved": json(
        200,
        unapproved({ entries: [logged("open.find.example", "unlisted")] }),
      ),
    });
    render(<NetworkPage projects={projects} />);
    await screen.findByText("open.find.example");
    const search = screen.getByRole("searchbox", { name: en.find });
    fireEvent.change(search, { target: { value: "FIND" } });
    expect(screen.queryByRole("tab")).toBeNull();
    const shown = () =>
      hostsShown().map((h) => [
        h,
        rowOf(h).querySelector("td:nth-child(2) .pill")?.textContent,
        buttonsOf(h),
      ]);
    expect(shown()).toEqual([
      [
        "open.find.example",
        en.standsDecide,
        [en.allow, en.allowHour, en.block],
      ],
      ["h.example", "Allowed until 12:00", [en.allowAlways, en.endNow]],
      ["allow.find.example", en.standsAllowed, [en.remove]],
      ["wide.find.example", en.standsAllowed, [en.block]],
      ["deny.find.example", en.standsBlocked, [en.unblock]],
      ["b.find.example", en.standsBuiltin, []],
      ["seen.find.example", en.standsSeen, [en.allow, en.block]],
    ]);

    // Remove asks first here too.
    fireEvent.click(
      screen.getByRole("button", { name: "Remove allow.find.example" }),
    );
    fireEvent.click(
      within(screen.getByRole("alertdialog")).getByRole("button", {
        name: en.remove,
      }),
    );
    await waitFor(() =>
      expect(calls.some((c) => c.method === "DELETE")).toBe(true),
    );

    // The project's name finds its hosts, too; an emptied field the tabs.
    fireEvent.change(search, { target: { value: "loom" } });
    expect(hostsShown()).toContain("other.example");
    fireEvent.change(search, { target: { value: "nowhere" } });
    expect(screen.getByText(en.nothing)).toBeInTheDocument();
    fireEvent.click(screen.getByRole("button", { name: en.clearFind }));
    expect(tab(/To decide/)).toHaveAttribute("aria-selected", "true");
  });

  it("removes behind a confirm and adds by hand", async () => {
    const calls = routes();
    render(<NetworkPage projects={projects} />);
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
    const calls = routes({
      "GET /api/egress": json(
        200,
        overview({
          merge: [
            { pattern: "sa*.blob.example.net", verdict: "allow", count: 6 },
          ],
        }),
      ),
    });
    render(<NetworkPage projects={projects} />);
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
    render(<NetworkPage projects={projects} />);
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

  it("shows the descriptions there are", async () => {
    const said = (s: string) => ({ description: s });
    routes({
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
    });
    render(<NetworkPage projects={projects} />);
    const what = (text: string) =>
      screen.getByText(text).closest("tr, li")!.querySelector(".eg-what");

    await openAllowed();
    const stripe = (await screen.findByText("api.stripe.com")).closest("tr")!;
    expect(stripe.querySelector(".eg-what")).toHaveTextContent("Payments API");
    expect(what("plain.example")).toBeNull();

    fireEvent.click(tab(/Activity/));
    expect(what("w.example")).toHaveTextContent("Waiting host");
    expect(what("quiet.example")).toBeNull();

    fireEvent.click(screen.getByRole("tab", { name: /Built-in 2/ }));
    expect(what("github.com")).toHaveTextContent("Code hosting");
    expect(screen.getByText("git, gh")).toBeInTheDocument();
    expect(what("pypi.org")).toBeNull();
  });

  it("never lets an older read overwrite a newer one", async () => {
    const held: ((r: Response) => void)[] = [];
    const hold = () =>
      new Promise<Response>((r) => {
        held.push(r);
      }) as unknown as Response;
    routes({ "GET /api/egress/rules": [hold, hold] });
    const { rerender } = render(<NetworkPage projects={projects} rev="0" />);
    await waitFor(() => expect(held).toHaveLength(1));
    rerender(<NetworkPage projects={projects} rev="1" />);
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
  it("lists the undecided hosts, the cut named, rules only for nameable ones", async () => {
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
    render(<NetworkPage projects={projects} />);
    await screen.findByText("w.example");
    expect(tab(/To decide 600/)).toHaveAttribute("aria-selected", "true");
    expect(hostsShown()).toEqual([
      "w.example",
      "203.0.113.7",
      "buildhost",
      "a.example",
    ]);
    expect(buttonsOf("203.0.113.7")).toEqual([]);
    expect(buttonsOf("buildhost")).toEqual([]);
    expect(buttonsOf("a.example")).toEqual([en.allow, en.allowHour, en.block]);
    expect(screen.getByText(/Showing 4 of 600\./)).toBeInTheDocument();
    await waitFor(() =>
      expect(seen(calls)).toEqual([{ through: "2026-12-11T09:00:00Z" }]),
    );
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
    const { rerender } = render(<NetworkPage projects={projects} rev="0" />);
    // Opened on To decide in a hidden window: nothing is marked.
    await screen.findByText("w.example");
    expect(seen(calls)).toEqual([]);
    show();
    await waitFor(() =>
      expect(seen(calls)).toEqual([{ through: "2026-12-11T09:00:00Z" }]),
    );

    // The same mark again: not posted twice.
    rerender(<NetworkPage projects={projects} rev="1" />);
    await waitFor(() =>
      expect(screen.getByText("w.example").closest("tr")).toHaveTextContent(
        "5",
      ),
    );
    expect(seen(calls)).toHaveLength(1);

    // A new host while hidden: shown, not marked until the window shows.
    visibility = "hidden";
    rerender(<NetworkPage projects={projects} rev="2" />);
    await screen.findByText("n.example");
    expect(seen(calls)).toHaveLength(1);
    show();
    await waitFor(() => expect(seen(calls)).toHaveLength(2));
    expect(seen(calls)[1]).toEqual({ through: later });

    rerender(<NetworkPage projects={projects} rev="3" />);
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
    render(<NetworkPage projects={projects} />);
    const row = (await screen.findByText("w.example")).closest("tr")!;
    fireEvent.click(within(row).getByRole("button", { name: en.allow }));
    await screen.findByText(en.emptyUnapproved);
    expect(screen.queryByText("w.example")).toBeNull();
    expect(tab(/To decide 0/)).toHaveAttribute("aria-selected", "true");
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
    render(<NetworkPage projects={projects} />);
    await screen.findByText("plain.example");
    // One group row where its newest entry stands: the count, the union of the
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
      genHost(3),
      genHost(1),
      genHost(2),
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

  it("keeps a lone patterned entry a host row; Activity does not group", async () => {
    routes({
      "GET /api/egress/log": json(200, [gen(1), gen(2)]),
      "GET /api/egress/unapproved": json(
        200,
        unapproved({ entries: [gen(1), entry("plain.example")], total: 2 }),
      ),
    });
    render(<NetworkPage projects={projects} />);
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
    // Activity shows the same names as hosts, one row each.
    fireEvent.click(tab(/Activity/));
    expect(hostsShown()).toEqual([genHost(1), genHost(2)]);
  });
});
