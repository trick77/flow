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
  Project,
} from "../api/types.gen";
import { resources } from "../i18n/resources";
import { json, routeFetch } from "../test/routeFetch";
import { AskBanner } from "./AskBanner";
import { NetworkPage } from "./NetworkPage";
import { NetworkSection } from "./NetworkSection";
import { useEgressAsks } from "./useEgressAsks";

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
    lastSeen: "2026-12-11T10:00:00Z",
    ruleable: true,
  },
];

const projects = [{ id: "p1", name: "loom" }] as Project[];

afterEach(() => {
  vi.unstubAllGlobals();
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

  it("removes behind a confirm and adds by hand", async () => {
    const calls = routes();
    render(<NetworkPage projects={projects} onSettings={() => {}} />);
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
    expect(calls.filter((c) => c.method === "POST").map((c) => c.body)).toEqual(
      [
        { pattern: "bad.example", verdict: "allow" },
        { pattern: "ok.example", verdict: "allow", port: 8443 },
      ],
    );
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
      "POST /api/egress/rules": json(201, rules[0]),
    });
    render(<NetworkPage projects={projects} onSettings={() => {}} />);
    await screen.findByText("api.stripe.com");
    const line = screen.getByText("sa*.blob.example.net").closest("div")!;
    expect(line).toHaveTextContent("6 rules fit");
    fireEvent.click(within(line).getByRole("button", { name: en.merge }));
    await waitFor(() =>
      expect(
        calls.filter((c) => c.method === "POST").map((c) => c.body),
      ).toEqual([{ pattern: "sa*.blob.example.net", verdict: "allow" }]),
    );
    fireEvent.click(screen.getByRole("tab", { name: /Blocked 2/ }));
    expect(screen.queryByText("sa*.blob.example.net")).toBeNull();
  });

  it("refuses an IPv6 net and a bad port before sending a block", async () => {
    const calls = routes();
    render(<NetworkPage projects={projects} onSettings={() => {}} />);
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
    expect(calls.some((c) => c.method === "POST")).toBe(false);
  });

  it("allows from Recent for the project that asked", async () => {
    const calls = routes();
    render(<NetworkPage projects={projects} onSettings={() => {}} />);
    await screen.findByText("api.stripe.com");
    fireEvent.click(screen.getByRole("tab", { name: /Recent 1/ }));
    const waiting = screen.getByText("w.example").closest("tr")!;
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
    });
    const { rerender } = render(
      <NetworkPage projects={projects} rev="0:0" onSettings={() => {}} />,
    );
    const what = (text: string) =>
      screen.getByText(text).closest("tr, li")!.querySelector(".eg-what");

    const before = (a: Element, b: Element) =>
      expect(
        a.compareDocumentPosition(b) & Node.DOCUMENT_POSITION_FOLLOWING,
      ).toBeTruthy();

    const stripe = (await screen.findByText("api.stripe.com")).closest("tr")!;
    const stripeWhat = stripe.querySelector(".eg-what")!;
    expect(stripeWhat).toHaveTextContent("Payments API");
    // Host, then what the host is, then the port line.
    const port = [...stripe.cells[0].querySelectorAll(".eg-sub")].find(
      (el) => !el.classList.contains("eg-what"),
    )!;
    expect(port).toHaveTextContent(en.anyPort);
    before(stripe.querySelector("code.eg-host")!, stripeWhat);
    before(stripeWhat, port);
    expect(what("plain.example")).toBeNull();

    fireEvent.click(screen.getByRole("tab", { name: /Recent 2/ }));
    expect(what("w.example")).toHaveTextContent("Waiting host");
    expect(what("quiet.example")).toBeNull();

    fireEvent.click(screen.getByRole("tab", { name: /Built-in 2/ }));
    const github = what("github.com")!;
    expect(github).toHaveTextContent("Code hosting");
    // What the host is sits in the host column, ahead of why it is built in.
    expect(github.closest(".eg-row-host")).not.toBeNull();
    const why = screen.getByText("git, gh");
    expect(why).toHaveClass("eg-why");
    expect(github.closest("li")).toContainElement(why);
    before(github, why);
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
    await screen.findByText("second.example");
    expect(screen.queryByText("first.example")).toBeNull();
  });
});
