import {
  act,
  fireEvent,
  render,
  renderHook,
  screen,
  waitFor,
  within,
} from "@testing-library/react";
import { createElement } from "react";

import { App } from "./App";
import type {
  ArchiveCheck,
  Project,
  Sandbox,
  SessionSummary,
} from "./api/types.gen";
import { resources } from "./i18n/resources";
import { FakeWebSocket } from "./terminal/fakeSocket";
import { FakeEventSource } from "./test/fakeEventSource";
import { resetNotices } from "./notify";
import { AccountContext } from "./shell/AuthGate";
import { installPush, workerMessage } from "./test/fakePush";
import { fixtureLines, mk } from "./test/flowEvents";
import { keepFailed, useSends } from "./shell/SessionView";
import { foldEvents } from "./timeline/fold";
import { emptyStream } from "./timeline/state";
import { viewSession } from "./timeline/sessionStreams";
import { clearSessionStreamCache } from "./timeline/useSessionStream";

// The start question splits around the project name's span; match the whole line.
const startQuestion = (project: string) => (_: string, el: Element | null) =>
  el?.tagName === "P" &&
  el.textContent === `What should we work on in ${project}?`;

const en = resources.en;

// newSession.props: the props New session was rendered with last, for a
// test to call onCreated as a start would.
const newSession = vi.hoisted(() => ({
  props: undefined as
    Parameters<typeof import("./composer").NewSession>[0] | undefined,
}));
vi.mock("./composer", async (importOriginal) => {
  const orig = await importOriginal<typeof import("./composer")>();
  return {
    ...orig,
    NewSession: (props: Parameters<typeof orig.NewSession>[0]) => {
      newSession.props = props;
      return createElement(orig.NewSession, props);
    },
  };
});

function summary(over: Partial<SessionSummary>): SessionSummary {
  return {
    id: "s-done",
    projectId: "p1",
    title: "Persist the sidebar width",
    titlePending: false,
    provider: "claude",
    model: "claude-opus-5-5",
    mode: "auto",
    status: "done",
    unseen: false,
    repos: ["scener"],
    branch: "feat/sidebar-width-pref",
    backgroundTasks: 0,
    lastActivityAt: "2026-11-26T12:52:31Z",
    createdAt: "2026-11-26T12:49:00Z",
    ...over,
  };
}

// newSessionIn clicks the sidebar's New session and picks the project in
// its launcher; it returns the button.
function newSessionIn(name: string): HTMLElement {
  const button = screen.getByRole("button", { name: en.sidebar.newSession });
  fireEvent.click(button);
  const launcher = screen.getByRole("dialog", {
    name: en.sidebar.launcherLabel,
  });
  // An option's title is its project's name (its text adds the open
  // sessions).
  fireEvent.click(within(launcher).getAllByTitle(name)[0]);
  return button;
}

// renderSignedIn renders the app signed in: the account menu (Projects,
// Settings, Log) is there.
function renderSignedIn() {
  return render(
    <AccountContext.Provider value={{ name: "owner", signOut: vi.fn() }}>
      <App EventSource={FakeEventSource} />
    </AccountContext.Provider>,
  );
}

// openPage picks a page from the account menu.
function openPage(name: string) {
  fireEvent.click(screen.getByRole("button", { name: "Account: owner" }));
  fireEvent.click(screen.getByRole("menuitem", { name }));
}

const project: Project = {
  id: "p1",
  name: "scener",
  repos: [],
  setup: { state: "done", repos: [] },
  createdAt: "2026-11-26T10:00:00Z",
  defaultModel: "",
  mcpServerIds: [],
};

interface Server {
  sessions: SessionSummary[];
  projects: Project[];
  // sandbox answers GET /api/sandbox; warm by default.
  sandbox?: Sandbox;
  sessionsStatus?: number;
  projectsStatus?: number;
  // archive answers DELETE /api/sessions/{id}: 204 or an error code.
  archive?: string[];
  // checks answers GET /api/sessions/{id}/archive-check by session id;
  // nothing to lose by default.
  checks?: Record<string, ArchiveCheck>;
  // created answers POST /api/sessions, once createGate (if any) settles.
  created?: SessionSummary;
  createGate?: Promise<void>;
  // patchCode refuses PATCH /api/sessions/{id}; else it answers the change.
  patchCode?: string;
  // extra answers a call before the rest (a test's own routes); a promise
  // holds the answer back until it settles.
  extra?: (
    url: string,
    init?: RequestInit,
  ) => Response | Promise<Response> | undefined;
  calls: string[];
}

function serve(server: Server) {
  const fetchMock = vi.fn(
    async (input: RequestInfo | URL, init?: RequestInit) => {
      const url = String(input);
      server.calls.push(init?.method === "DELETE" ? "DELETE " + url : url);
      const own = server.extra?.(url, init);
      if (own) return own;
      const checked = /^\/api\/sessions\/([^/?]+)\/archive-check$/.exec(url);
      if (checked) {
        const id = decodeURIComponent(checked[1]);
        return new Response(
          JSON.stringify(
            server.checks?.[id] ?? {
              reachable: true,
              repos: [],
              strayFiles: 0,
            },
          ),
        );
      }
      if (init?.method === "DELETE" && url.startsWith("/api/sessions/")) {
        const code = server.archive?.shift();
        return code
          ? new Response(JSON.stringify({ code }), { status: 409 })
          : new Response(null, { status: 204 });
      }
      if (init?.method === "PATCH" && url.startsWith("/api/sessions/")) {
        const body = String(init.body);
        server.calls.push(`PATCH ${url} ${body}`);
        if (server.patchCode) {
          return new Response(JSON.stringify({ code: server.patchCode }), {
            status: 501,
          });
        }
        const id = decodeURIComponent(url.slice("/api/sessions/".length));
        const s = server.sessions.find((x) => x.id === id);
        return new Response(
          JSON.stringify({
            summary: { ...s, ...JSON.parse(body) },
            dir: "/w",
            worktrees: [],
            lastSeq: 0,
          }),
        );
      }
      if (init?.method === "POST" && url.endsWith("/seen")) {
        server.calls.push(`SEEN ${url} ${String(init.body)}`);
        return new Response(null, { status: 204 });
      }
      if (url === "/api/agents") {
        return new Response(
          JSON.stringify({
            providers: [
              {
                provider: "claude",
                available: true,
                claudeAuths: ["subscription_token"],
                models: [{ id: "claude-opus-5-5", label: "Opus 5.5" }],
                defaultModel: "claude-opus-5-5",
              },
            ],
            modes: ["plan", "auto"],
          }),
        );
      }
      if (
        url === "/api/sessions" &&
        init?.method === "POST" &&
        server.created
      ) {
        server.calls.push("POST /api/sessions");
        await server.createGate;
        return new Response(
          JSON.stringify({
            summary: server.created,
            dir: "/w",
            worktrees: [],
            lastSeq: 0,
          }),
          { status: 201 },
        );
      }
      if (url === "/api/terminals") {
        return new Response(
          JSON.stringify({ id: "t1", projectId: "p1", cwd: "/w" }),
          { status: 201 },
        );
      }
      if (url === "/api/projects" && server.projectsStatus) {
        return new Response(JSON.stringify({ code: "internal" }), {
          status: server.projectsStatus,
        });
      }
      if (url === "/api/sessions") {
        if (server.sessionsStatus) {
          return new Response(JSON.stringify({ code: "sandbox_unavailable" }), {
            status: server.sessionsStatus,
          });
        }
        return new Response(JSON.stringify({ items: server.sessions }));
      }
      if (url === "/api/projects") {
        return new Response(JSON.stringify({ items: server.projects }));
      }
      if (url === "/api/chats" && init?.method === "GET") {
        return new Response(JSON.stringify([]));
      }
      if (url === "/api/sandbox") {
        return new Response(
          JSON.stringify(server.sandbox ?? { state: "warm" }),
        );
      }
      if (init?.method === "POST" && url.endsWith("/sandbox/start")) {
        return new Response(JSON.stringify({ state: "setup" }), {
          status: 202,
        });
      }
      return new Response(JSON.stringify({ code: "not_found" }), {
        status: 404,
      });
    },
  );
  vi.stubGlobal("fetch", fetchMock);
  return fetchMock;
}

// batchWindow waits out the session stream's batch window: frames emitted
// before it are in the rendered state after.
async function batchWindow() {
  await act(() => new Promise<void>((done) => setTimeout(done, 16)));
}

async function emitDemo(es: FakeEventSource, upTo = Infinity) {
  act(() => {
    es.open();
    fixtureLines("demo.jsonl")
      .slice(0, upTo)
      .forEach((line) => es.emit("flow", line));
    es.caughtUp();
  });
  await batchWindow();
}

// The heading comes from the session list; the stream opens in a later
// effect, so a lookup right after the heading can find nothing under load.
async function doneStream(): Promise<FakeEventSource> {
  const url = "/api/sessions/s-done/events";
  await waitFor(() => expect(FakeEventSource.forUrl(url)).not.toHaveLength(0));
  return FakeEventSource.forUrl(url)[0];
}

// The app starts where the address points. A load answering after a test's
// own reset of the address, before its unmount, writes the view there
// again: each test starts on "/" once the one before is gone.
beforeEach(() => window.history.replaceState(null, "", "/"));

// The notice stack outlives a test's render: each test starts with none.
afterEach(() => act(() => resetNotices()));

describe("App", () => {
  beforeEach(() => {
    FakeEventSource.reset();
    clearSessionStreamCache();
  });

  afterEach(() => {
    vi.unstubAllGlobals();
    vi.restoreAllMocks();
  });

  it("shows the wordmark and the empty state from the resources", async () => {
    serve({ sessions: [], projects: [], calls: [] });
    render(<App EventSource={FakeEventSource} />);
    expect(
      screen.getByRole("heading", { level: 1, name: en.common.appName }),
    ).toBeInTheDocument();
    expect(await screen.findByText(en.shell.empty)).toBeInTheDocument();
    expect(screen.getByText(en.shell.emptyHint)).toBeInTheDocument();
    // By status without sessions: no section, no word about it.
    expect(screen.queryByText(en.sidebar.empty)).not.toBeInTheDocument();
    expect(
      within(
        screen.getByRole("navigation", { name: en.sidebar.listLabel }),
      ).queryAllByRole("region"),
    ).toHaveLength(0);
  });

  it("starts a session from the sidebar and opens it at once", async () => {
    window.localStorage.clear();
    const created = summary({
      id: "s-new",
      title: "Clamp the width",
      status: "working",
      branch: "flow/clamp-the-width",
      lastActivityAt: "2026-11-26T09:00:00Z",
    });
    const server: Server = {
      sessions: [summary({})],
      projects: [
        {
          ...project,
          repos: [
            { id: "r1", fullName: "dev/scener", defaultBranch: "master" },
          ],
        },
      ],
      created,
      calls: [],
    };
    serve(server);
    render(<App EventSource={FakeEventSource} />);
    await screen.findByRole("heading", { level: 2, name: summary({}).title });
    // The composer names the model from the catalog, as a picker.
    expect(
      await screen.findByRole("button", {
        name: "Model: Opus 5.5, Claude Code",
      }),
    ).toBeInTheDocument();

    const newButton = newSessionIn("scener");
    expect(newButton).toHaveAttribute("aria-current", "page");
    const box = await screen.findByLabelText(en.composer.startPlaceholder);
    expect(screen.getByText(startQuestion("scener"))).toBeInTheDocument();
    fireEvent.change(box, { target: { value: "Clamp the width" } });
    // A start waits for the profile read of this showing.
    await waitFor(() =>
      expect(
        screen.getByRole("button", {
          name: en.composer.startIn.replace("{{project}}", "scener"),
        }),
      ).toBeEnabled(),
    );
    fireEvent.keyDown(box, { key: "Enter" });

    expect(
      await screen.findByRole("heading", { level: 2, name: "Clamp the width" }),
    ).toBeInTheDocument();
    expect(server.calls).toContain("POST /api/sessions");
    expect(newButton).not.toHaveAttribute("aria-current");
    // It works: Working is folded, and shows the session being read.
    const list = within(
      screen.getByRole("navigation", { name: en.sidebar.listLabel }),
    );
    expect(list.getByRole("button", { name: /^Working/ })).toHaveAttribute(
      "aria-expanded",
      "false",
    );
    expect(
      list.getByRole("button", { name: /Clamp the width/ }),
    ).toHaveAttribute("aria-current", "true");
    // The stream opens in a passive effect, which may run after the commit
    // that shows the heading.
    await waitFor(() =>
      expect(FakeEventSource.forUrl("/api/sessions/s-new/events")).toHaveLength(
        1,
      ),
    );
  });

  it("selects the most urgent session and renders its stream", async () => {
    const server: Server = {
      sessions: [
        // A done session sits in Unseen while unseen, in Seen once seen.
        summary({ unseen: true }),
        summary({
          id: "s-ask",
          title: "Fix the flaky migration test",
          status: "approval",
          branch: "fix/flaky",
          lastActivityAt: "2026-11-26T11:00:00Z",
        }),
      ],
      projects: [project],
      calls: [],
    };
    serve(server);
    render(<App EventSource={FakeEventSource} />);

    // Needs you comes first: the approval session is selected.
    const title = await screen.findByRole("heading", {
      level: 2,
      name: "Fix the flaky migration test",
    });
    const header = title.closest("header") as HTMLElement;
    expect(header).toHaveTextContent("scener");
    expect(header).toHaveTextContent("fix/flaky");
    const needs = screen.getByRole("region", { name: en.sidebar.sectionNeeds });
    expect(
      within(needs).getByRole("button", { name: /Fix the flaky/ }),
    ).toHaveAttribute("aria-current", "true");
    expect(within(needs).getByText(en.sidebar.statusApproval)).toBeVisible();
    // The stream opens in a passive effect, which may run after the commit
    // that shows the heading.
    const askUrl = "/api/sessions/s-ask/events";
    await waitFor(() => expect(FakeEventSource.forUrl(askUrl)).toHaveLength(1));
    const ask = FakeEventSource.forUrl(askUrl);

    // Switch to the done session: the old stream closes, a new one opens.
    const done = screen.getByRole("region", { name: en.sidebar.sectionDone });
    fireEvent.click(
      within(done).getByRole("button", { name: /Persist the sidebar width/ }),
    );
    const es = await doneStream();
    await emitDemo(es);
    await waitFor(() => expect(ask[0].closed).toBe(true));

    expect(
      screen.getByText(/The sidebar width resets on every reload/),
    ).toBeInTheDocument();
    expect(screen.getByText(/^Worked for 3m 41s/)).toBeInTheDocument();
    expect(screen.getByText("Nothing is pushed yet.")).toBeInTheDocument();
    expect(screen.getByText("3 files changed")).toBeInTheDocument();
    expect(screen.getByText("Allowed once")).toBeInTheDocument();
  });

  it("keeps the session's draft, terminal and stream across a page", async () => {
    vi.stubGlobal("WebSocket", FakeWebSocket);
    // xterm asks for the device pixel ratio's media query; jsdom has none.
    vi.stubGlobal(
      "matchMedia",
      () =>
        ({
          matches: false,
          addListener() {},
          removeListener() {},
          addEventListener() {},
          removeEventListener() {},
        }) as unknown,
    );
    FakeWebSocket.reset();
    serve({ sessions: [summary({})], projects: [project], calls: [] });
    renderSignedIn();
    await screen.findByRole("heading", { level: 2, name: summary({}).title });
    fireEvent.change(screen.getByLabelText(en.composer.placeholder), {
      target: { value: "half a message" },
    });
    fireEvent.click(screen.getByRole("button", { name: en.terminal.toggle }));
    await waitFor(() => expect(FakeWebSocket.instances).toHaveLength(1));
    openPage(en.shell.settings);
    expect(
      await screen.findByRole("heading", { level: 1, name: en.settings.title }),
    ).toBeInTheDocument();
    // The session is out of view (hidden), not gone.
    expect(screen.queryByRole("region", { name: en.shell.session })).toBeNull();
    fireEvent.click(
      screen.getByRole("button", { name: en.shell.backToSession }),
    );
    expect(screen.getByLabelText(en.composer.placeholder)).toHaveValue(
      "half a message",
    );
    expect(
      screen.getByRole("button", { name: en.terminal.toggle }),
    ).toHaveAttribute("aria-pressed", "true");
    expect(FakeEventSource.forUrl("/api/sessions/s-done/events")).toHaveLength(
      1,
    );
    expect(
      FakeEventSource.forUrl("/api/sessions/s-done/events")[0].closed,
    ).toBe(false);
    // The terminal's one socket, still open.
    expect(FakeWebSocket.instances).toHaveLength(1);
    expect(FakeWebSocket.instances[0].closedWith).toBeUndefined();
  });

  it("sends the text typed in the composer as the question's answer", async () => {
    const replies: unknown[] = [];
    const server: Server = {
      sessions: [summary({})],
      projects: [project],
      calls: [],
      extra: (url, init) => {
        if (!url.endsWith("/questions/q")) return undefined;
        replies.push(JSON.parse(String(init?.body)));
        return new Response(null, { status: 204 });
      },
    };
    serve(server);
    render(<App EventSource={FakeEventSource} />);
    await screen.findByRole("heading", { level: 2, name: summary({}).title });
    const es = await doneStream();
    act(() => {
      es.open();
      es.emit(
        "flow",
        mk("turn.started", { messageId: "m" }, { seq: 1, turn: "t" }),
      );
      es.emit(
        "flow",
        mk(
          "question.asked",
          {
            requestId: "q",
            questions: [
              {
                id: "a",
                text: "Which key?",
                multiSelect: false,
                options: [{ id: "o", label: "SHA" }],
              },
            ],
          },
          { seq: 2, turn: "t" },
        ),
      );
      es.caughtUp();
    });
    await batchWindow();
    const box = screen.getByLabelText(en.composer.answerPlaceholder);
    fireEvent.change(box, { target: { value: "MD5" } });
    fireEvent.click(
      await screen.findByRole("button", { name: en.timeline.answerInComposer }),
    );
    await waitFor(() => expect(box).toHaveValue(""));
    expect(replies).toEqual([{ text: "MD5" }]);
    expect(server.calls.join()).not.toContain("/messages");
  });
});

describe("App notifications", () => {
  beforeEach(() => {
    FakeEventSource.reset();
    clearSessionStreamCache();
    // The full sidebar, not the rail an earlier test may have left stored.
    window.localStorage.clear();
  });

  afterEach(() => {
    delete (navigator as { serviceWorker?: unknown }).serviceWorker;
    window.history.replaceState(null, "", "/");
    vi.unstubAllGlobals();
    vi.restoreAllMocks();
  });

  const two = () => [
    summary({ status: "approval", lastActivityAt: "2026-11-26T13:00:00Z" }),
    summary({
      id: "s2",
      title: "Second one",
      status: "failed",
      unseen: true,
      lastActivityAt: "2026-11-26T12:00:00Z",
    }),
    summary({ id: "s3", title: "Third one", status: "done" }),
  ];

  it("follows a notification click the service worker passes on", async () => {
    installPush();
    const server: Server = { sessions: two(), projects: [project], calls: [] };
    serve(server);
    render(<App EventSource={FakeEventSource} />);
    await screen.findByRole("heading", { level: 2, name: summary({}).title });
    act(() => workerMessage({ type: "flow:navigate", url: "/?session=s3" }));
    expect(
      await screen.findByRole("heading", { level: 2, name: "Third one" }),
    ).toBeInTheDocument();
    // A session this tab does not know yet: the lists are read again.
    server.sessions = [...two(), summary({ id: "s5", title: "Fifth one" })];
    act(() => workerMessage({ type: "flow:navigate", url: "/?session=s5" }));
    expect(
      await screen.findByRole("heading", { level: 2, name: "Fifth one" }),
    ).toBeInTheDocument();
    act(() => workerMessage({ type: "flow:navigate", url: "/?view=projects" }));
    expect(
      await screen.findByRole("heading", { level: 1, name: en.projects.title }),
    ).toBeInTheDocument();
  });
});

describe("App address", () => {
  beforeEach(() => {
    FakeEventSource.reset();
    clearSessionStreamCache();
    window.localStorage.clear();
    // A fresh last entry: an earlier test's Back left entries ahead, and a
    // push would cut them, history.length with them.
    window.history.pushState(null, "", "/");
  });

  afterEach(() => {
    vi.unstubAllGlobals();
    vi.restoreAllMocks();
  });

  const three = () => [
    summary({ status: "approval", lastActivityAt: "2026-11-26T13:00:00Z" }),
    summary({
      id: "s2",
      title: "Second one",
      status: "failed",
      lastActivityAt: "2026-11-26T12:00:00Z",
    }),
    summary({ id: "s3", title: "Third one", status: "done" }),
  ];
  const row = (name: RegExp) =>
    within(
      screen.getByRole("navigation", { name: en.sidebar.listLabel }),
    ).getByRole("button", { name });
  const path = () => window.location.pathname + window.location.search;
  const at = (want: string) => waitFor(() => expect(path()).toBe(want));
  // travel goes Back (-1) or Forward (1) and settles once the browser moved
  // (jsdom moves later, not in the call): a move must not land in the next
  // test. Answers the address it landed on, before the app wrote any.
  const travel = (delta: number) =>
    act(
      () =>
        new Promise<string>((done) => {
          window.addEventListener("popstate", () => done(path()), {
            once: true,
          });
          window.history.go(delta);
        }),
    );
  // open sets the address a reload would find and renders the app on it.
  const open = (address: string, sessions = three()) => {
    window.history.replaceState(null, "", address);
    const server: Server = { sessions, projects: [project], calls: [] };
    serve(server);
    const before = window.history.length;
    const view = render(<App EventSource={FakeEventSource} />);
    return { server, before, view };
  };

  it("opens the session a deep link names and keeps the address", async () => {
    const { before } = open("/session/s2");
    await screen.findByRole("heading", { level: 2, name: "Second one" });
    await act(async () => {});
    expect(path()).toBe("/session/s2");
    expect(window.history.length).toBe(before);
    // Opened in place: the first session never showed on the way.
    expect(FakeEventSource.forUrl("/api/sessions/s-done/events")).toHaveLength(
      0,
    );
  });

  it("leaves the focus in the composer a drawer's row led to", async () => {
    // Narrow, with a mouse: the sidebar is a drawer.
    vi.stubGlobal("matchMedia", (q: string) => ({
      matches: q === "(max-width: 900px)",
      addEventListener() {},
      removeEventListener() {},
    }));
    open("/session/s2");
    await screen.findByRole("heading", { level: 2, name: "Second one" });
    fireEvent.click(
      screen.getAllByRole("button", { name: en.shell.openSidebar })[0],
    );
    fireEvent.click(row(/Third one/));
    // The drawer's close hands the focus back a frame later: past it.
    await act(() => new Promise<void>((r) => requestAnimationFrame(() => r())));
    const url = "/api/sessions/s3/events";
    await waitFor(() =>
      expect(FakeEventSource.forUrl(url)).not.toHaveLength(0),
    );
    act(() => {
      const [es] = FakeEventSource.forUrl(url);
      es.open();
      es.caughtUp();
    });
    // The view left goes with the swap.
    await waitFor(() =>
      expect(screen.getByLabelText(en.composer.placeholder)).toHaveFocus(),
    );
    expect(
      screen.getByRole("heading", { level: 2, name: "Third one" }),
    ).toBeInTheDocument();
  });

  it("pushes a sidebar click, and Back shows the session before", async () => {
    const { before } = open("/session/s2");
    await screen.findByRole("heading", { level: 2, name: "Second one" });
    fireEvent.click(row(/Third one/));
    await screen.findByRole("heading", { level: 2, name: "Third one" });
    await at("/session/s3");
    expect(window.history.length).toBe(before + 1);
    await travel(-1);
    await screen.findByRole("heading", { level: 2, name: "Second one" });
    expect(path()).toBe("/session/s2");
    await travel(1);
    await screen.findByRole("heading", { level: 2, name: "Third one" });
    expect(path()).toBe("/session/s3");
  });

  it("names each page in the address", async () => {
    window.history.replaceState(null, "", "/session/s2");
    serve({ sessions: three(), projects: [project], calls: [] });
    renderSignedIn();
    await screen.findByRole("heading", { level: 2, name: "Second one" });
    openPage(en.shell.settings);
    await at("/settings");
    openPage(en.shell.projects);
    await at("/projects");
    fireEvent.click(screen.getByRole("button", { name: en.sidebar.archived }));
    await at("/archived");
    openPage(en.shell.log);
    await at("/logs");
    newSessionIn("scener");
    await at("/new");
    await travel(-1);
    await screen.findByRole("heading", { level: 1, name: en.logs.title });
    expect(path()).toBe("/logs");
  });

  it.each([
    ["/projects", en.projects.title],
    ["/settings", en.settings.title],
    ["/settings/network", en.egress.title],
    ["/archived", en.projects.archivedTitle],
    ["/schedules", en.schedules.title],
    ["/schedules/x1", en.schedules.title],
    ["/signals", en.signals.title],
    ["/signals/x1", en.signals.title],
    ["/logs", en.logs.title],
    ["/usage", en.usage.title],
    ["/system", en.system.title],
  ])("shows the page %s names", async (address, title) => {
    open(address);
    expect(
      await screen.findByRole("heading", { level: 1, name: title }),
    ).toBeInTheDocument();
    expect(screen.queryByText(en.shell.viewBroken)).toBeNull();
  });

  it("loads the pages in the background once the lists are there", async () => {
    const idle = vi.fn<typeof window.requestIdleCallback>(() => 7);
    const cancelIdle = vi.fn();
    vi.stubGlobal("requestIdleCallback", idle);
    vi.stubGlobal("cancelIdleCallback", cancelIdle);
    const { view } = open("/session/s2");
    expect(idle).not.toHaveBeenCalled();
    await screen.findByRole("heading", { level: 2, name: "Second one" });
    await waitFor(() => expect(idle).toHaveBeenCalled());
    expect(idle).toHaveBeenCalledTimes(1);
    expect(idle).toHaveBeenCalledWith(expect.any(Function), {
      timeout: 10_000,
    });
    expect(cancelIdle).not.toHaveBeenCalled();
    view.unmount();
    expect(cancelIdle).toHaveBeenCalledWith(7);
  });

  describe("with a child", () => {
    const LEAD = "0193a8f2-0000-7000-8000-00000000aaaa";
    const KID = "0193a8f2-0000-7000-8000-00000000bbbb";
    const lead = () => summary({ id: LEAD, title: "Lead" });
    const kid = (over: Partial<SessionSummary> = {}) =>
      summary({
        id: KID,
        title: "Kid",
        parentId: LEAD,
        status: "working",
        ...over,
      });
    const other = () => summary({ id: "s2", title: "Second one" });
    const family = () => [lead(), kid(), other()];
    const main = `/session/${LEAD}`;
    const shows = (title: string) =>
      screen.findByRole("heading", { level: 2, name: title });
    const openKid = async () => {
      fireEvent.click(
        await screen.findByRole("button", { name: /^Running tasks:/ }),
      );
      fireEvent.click(screen.getByTitle("Open Kid"));
      await shows("Kid");
    };

    it("goes main, child, main under one address, without a history entry", async () => {
      open(main, family());
      await shows("Lead");
      const before = window.history.length;
      await openKid();
      expect(path()).toBe(main);
      // The main session's view stands until the child's takes over.
      await waitFor(() => expect(screen.queryByRole("textbox")).toBeNull());
      fireEvent.click(screen.getByTitle("Open Lead"));
      await shows("Lead");
      expect(path()).toBe(main);
      expect(window.history.length).toBe(before);
    });

    it("answers its own question in the composer while a child's shows", async () => {
      const { server } = open(main, [lead(), kid({ status: "question" })]);
      server.extra = (url) =>
        url.includes("/questions/")
          ? new Response(null, { status: 204 })
          : undefined;
      await shows("Lead");
      const asked = (requestId: string, text: string) => [
        mk("turn.started", { messageId: "m" }, { seq: 1, turn: "t" }),
        mk(
          "question.asked",
          {
            requestId,
            questions: [{ id: "a", text, multiSelect: false, options: [] }],
          },
          { seq: 2, turn: "t" },
        ),
      ];
      for (const [id, events] of [
        [LEAD, asked("own", "Own question?")],
        [KID, asked("kids", "Kid's question?")],
      ] as const) {
        const url = `/api/sessions/${id}/events`;
        await waitFor(() =>
          expect(FakeEventSource.forUrl(url)).not.toHaveLength(0),
        );
        const es = FakeEventSource.forUrl(url)[0];
        act(() => {
          es.open();
          for (const e of events) es.emit("flow", e);
          es.caughtUp();
        });
      }
      await screen.findByText("Own question?");
      const group = await screen.findByRole("group", {
        name: "Kid waits for you",
      });
      await within(group).findByText("Kid's question?");
      // Only the main session's own question goes to the composer.
      expect(
        screen.getAllByRole("button", { name: en.timeline.answerInComposer }),
      ).toHaveLength(1);
      const box = screen.getByLabelText(en.composer.answerPlaceholder);
      fireEvent.change(box, { target: { value: "Yes" } });
      fireEvent.keyDown(box, { key: "Enter" });
      await waitFor(() =>
        expect(server.calls).toContain(`/api/sessions/${LEAD}/questions/own`),
      );
      expect(server.calls.join()).not.toContain(`${KID}/questions`);
    });
  });
});

describe("App: the tab title", () => {
  beforeEach(() => {
    FakeEventSource.reset();
    clearSessionStreamCache();
    window.localStorage.clear();
    document.title = "";
  });

  afterEach(() => {
    vi.unstubAllGlobals();
    vi.restoreAllMocks();
  });

  const EN = String.fromCharCode(0x2002);
  const titled = (label: string) => `${label}${EN}·${EN}Flow`;
  const tab = (want: string) =>
    waitFor(() => expect(document.title).toBe(want));
  const first = () => summary({ title: "First one" });
  // open renders the app signed in on the first session's address.
  const open = (sessions: SessionSummary[]) => {
    window.history.replaceState(null, "", "/session/s-done");
    serve({ sessions, projects: [project], calls: [] });
    renderSignedIn();
  };

  it("names the open session and follows its new title", async () => {
    open([first()]);
    await tab(titled("First one"));
    const [es] = FakeEventSource.forUrl("/api/events");
    act(() => {
      es.open();
      es.emit("app", {
        kind: "session.updated",
        session: { ...first(), title: "Renamed & <done>" },
      });
    });
    await tab(titled("Renamed & <done>"));
  });

  it("follows a click in the sidebar, the count before it", async () => {
    open([
      first(),
      summary({ id: "s2", title: "Second one" }),
      summary({ id: "s3", title: "Third one", status: "approval" }),
    ]);
    await tab(`(1) ${titled("First one")}`);
    fireEvent.click(
      within(
        screen.getByRole("navigation", { name: en.sidebar.listLabel }),
      ).getByRole("button", { name: /Second one/ }),
    );
    await tab(`(1) ${titled("Second one")}`);
  });

  it("leaves the entry gone from its own title", async () => {
    open([first(), summary({ id: "s2", title: "Second one" })]);
    await tab(titled("First one"));
    const push = window.history.pushState.bind(window.history);
    const pushes: { url: unknown; title: string }[] = [];
    const spy = vi
      .spyOn(window.history, "pushState")
      .mockImplementation((state, unused, url) => {
        pushes.push({ url, title: document.title });
        push(state, unused, url);
      });
    fireEvent.click(
      within(
        screen.getByRole("navigation", { name: en.sidebar.listLabel }),
      ).getByRole("button", { name: /Second one/ }),
    );
    await waitFor(() =>
      expect(pushes.map((p) => p.url)).toContain("/session/s2"),
    );
    expect(pushes).toEqual([
      { url: "/session/s2", title: titled("First one") },
    ]);
    await tab(titled("Second one"));
    spy.mockRestore();
  });

  it("names a page", async () => {
    open([first()]);
    await tab(titled("First one"));
    openPage(en.shell.settings);
    await tab(titled("Settings"));
  });

  it("shows the placeholder while a session is being named", async () => {
    open([summary({ title: "fix the thing", titlePending: true })]);
    await tab(titled("New session"));
  });

  it("is the app alone without a session", async () => {
    window.history.replaceState(null, "", "/");
    serve({ sessions: [], projects: [], calls: [] });
    render(<App EventSource={FakeEventSource} />);
    await screen.findByText(en.shell.empty);
    expect(document.title).toBe("Flow");
  });
});

describe("App: a session on the stage", () => {
  const A = summary({ id: "a", title: "Alpha", status: "approval" });
  const B = summary({ id: "b", title: "Beta", unseen: true, lastSeq: 1 });
  const C = summary({ id: "c", title: "Gamma", unseen: true, lastSeq: 1 });

  beforeEach(() => {
    FakeEventSource.reset();
    clearSessionStreamCache();
    window.localStorage.clear();
    vi.spyOn(document, "hasFocus").mockReturnValue(true);
  });
  afterEach(() => {
    vi.useRealTimers();
    vi.unstubAllGlobals();
    vi.restoreAllMocks();
  });

  const views = () =>
    [...document.querySelectorAll<HTMLElement>(".session-view")].map((v) => ({
      title: v.querySelector(".hdr h2")?.textContent,
      staged: v.classList.contains("staged"),
      inert: v.closest("[inert]") !== null,
    }));
  const shown = (title: string) => ({ title, staged: false, inert: false });
  const left = (title: string) => ({ title, staged: false, inert: true });
  const staged = (title: string) => ({ title, staged: true, inert: false });
  const row = (name: RegExp) =>
    within(
      screen.getByRole("navigation", { name: en.sidebar.listLabel }),
    ).getByRole("button", { name });
  const streams = (id: string) =>
    FakeEventSource.forUrl(`/api/sessions/${id}/events`);
  const wait = (ms: number) =>
    act(async () => {
      await vi.advanceTimersByTimeAsync(ms);
    });
  // The answers of the stubbed server, no timer among them.
  const until = async (done: () => boolean) => {
    while (!done())
      await act(() => new Promise<void>((r) => setImmediate(() => r())));
  };
  // finish reads the session's log back; its other reads fail at once.
  const finish = (id: string) =>
    act(() => {
      const es = streams(id)[0];
      es.open();
      es.emit(
        "flow",
        mk(
          "message.user",
          { messageId: "m", text: "Hi", origin: "user" },
          {
            seq: 1,
          },
        ),
      );
      es.caughtUp(1);
    });

  // open shows Alpha, its log read back; from then on time stands still.
  const open = async () => {
    window.history.replaceState(null, "", "/session/a");
    const server: Server = {
      sessions: [A, B, C],
      projects: [project],
      calls: [],
    };
    serve(server);
    renderSignedIn();
    await screen.findByRole("heading", { level: 2, name: "Alpha" });
    await waitFor(() => expect(streams("a")).toHaveLength(1));
    finish("a");
    await waitFor(() =>
      expect(document.querySelector(".session-view.filling")).toBeNull(),
    );
    vi.useFakeTimers({
      toFake: ["setTimeout", "clearTimeout", "performance", "Date"],
    });
    return server;
  };

  it("keeps the view left, without input, until the one picked is complete", async () => {
    await open();
    screen.getByLabelText(en.composer.placeholder).focus();
    fireEvent.click(row(/Beta/));
    expect(row(/Beta/)).toHaveAttribute("aria-current", "true");
    expect(views()).toEqual([left("Alpha"), staged("Beta")]);
    expect(document.activeElement).toBe(document.body);
    const beta = document.querySelector(".session-view.staged");
    finish("b");
    await until(() => views().length === 1);
    // In one step, and the same view.
    expect(views()).toEqual([shown("Beta")]);
    expect(document.querySelector(".session-view")).toBe(beta);
    expect(beta).not.toHaveClass("filling");
    expect(streams("b")).toHaveLength(1);
    expect(streams("a")[0].closed).toBe(true);
  });

  it("shows the one picked after 300 ms, complete or not", async () => {
    await open();
    fireEvent.click(row(/Beta/));
    await wait(299);
    expect(views()).toEqual([left("Alpha"), staged("Beta")]);
    await wait(1);
    expect(views()).toEqual([shown("Beta")]);
    expect(document.querySelector(".session-view")).toHaveClass("filling");
    finish("b");
    await until(() => document.querySelector(".filling") === null);
    expect(views()).toEqual([shown("Beta")]);
  });

  it("stages only the last of several picked, its time from its own click", async () => {
    const server = await open();
    fireEvent.click(row(/Beta/));
    act(() => {
      const es = streams("b")[0];
      es.open();
      es.emit("flow", mk("session.status", { status: "working" }, { seq: 2 }));
    });
    await wait(200);
    fireEvent.click(row(/Gamma/));
    expect(views()).toEqual([left("Alpha"), staged("Gamma")]);
    expect(streams("b")[0].closed).toBe(true);
    // Its status reached no row.
    expect(row(/Beta/)).not.toHaveTextContent(en.sidebar.statusWorking);
    await wait(299);
    expect(views()).toEqual([left("Alpha"), staged("Gamma")]);
    await wait(1);
    expect(views()).toEqual([shown("Gamma")]);
    finish("c");
    // Shown, Gamma is marked seen in time; Beta never was.
    await wait(2000);
    const seen = server.calls.filter((c) => c.startsWith("SEEN"));
    expect(seen.join()).toContain("/sessions/c/seen");
    expect(seen.join()).not.toContain("/sessions/b/seen");
  });

  it("mounts nothing anew for the session shown already", async () => {
    await open();
    const alpha = document.querySelector(".session-view");
    fireEvent.click(row(/Alpha/));
    expect(document.querySelector(".session-view")).toBe(alpha);
    expect(views()).toEqual([shown("Alpha")]);
    // Back to it from a stage: that one goes.
    fireEvent.click(row(/Beta/));
    expect(views()).toHaveLength(2);
    fireEvent.click(row(/Alpha/));
    expect(views()).toEqual([shown("Alpha")]);
    expect(document.querySelector(".session-view")).toBe(alpha);
    await wait(1000);
    expect(views()).toEqual([shown("Alpha")]);
    expect(streams("a")).toHaveLength(1);
  });

  it("shows the session under a page at once, another one from the stage", async () => {
    await open();
    openPage(en.shell.settings);
    const page = () =>
      screen.queryByRole("heading", { level: 1, name: en.settings.title });
    await until(() => page() !== null);
    const alpha = document.querySelector(".session-view");
    fireEvent.click(row(/Alpha/));
    expect(page()).toBeNull();
    expect(document.querySelector(".session-view")).toBe(alpha);
    expect(alpha).toBeVisible();

    openPage(en.shell.settings);
    await until(() => page() !== null);
    fireEvent.click(row(/Beta/));
    expect(page()?.closest("[inert]")).not.toBeNull();
    expect(views()).toContainEqual(staged("Beta"));
    await wait(300);
    expect(page()).toBeNull();
    expect(views()).toEqual([shown("Beta")]);
  });

  it("ends the stage when a page opens", async () => {
    await open();
    fireEvent.click(row(/Beta/));
    openPage(en.shell.settings);
    expect(document.querySelector(".staged")).toBeNull();
    const beta = document.querySelector(".session-view");
    expect(beta).not.toBeVisible();
    // No timer of the stage takes the page away.
    await wait(1000);
    await until(
      () =>
        screen.queryByRole("heading", { level: 1, name: en.settings.title }) !==
        null,
    );
    expect(beta).not.toBeVisible();
    expect(views()).toHaveLength(1);
  });

  it("reads a session ahead that is rested on, and forgets a removed one", async () => {
    await open();
    fireEvent.mouseEnter(row(/Beta/));
    await wait(59);
    expect(streams("b")).toHaveLength(0);
    await wait(1);
    expect(streams("b")).toHaveLength(1);
    fireEvent.mouseLeave(row(/Beta/));
    expect(streams("b")[0].closed).toBe(true);
    fireEvent.mouseEnter(row(/Beta/));
    await wait(60);
    act(() => {
      const es = streams("b")[1];
      es.open();
      es.emit("flow", mk("session.status", { status: "done" }, { seq: 1 }));
      es.caughtUp(1);
    });
    expect(streams("b")[1].closed).toBe(true);
    const removed = (sessionId: string) =>
      act(() =>
        FakeEventSource.forUrl("/api/events")[0].emit("app", {
          kind: "session.removed",
          sessionId,
        }),
      );
    expect(viewSession("b").snapshot().lastSeq).toBe(1);
    removed("b");
    expect(viewSession("b").snapshot().lastSeq).toBe(0);
  });

  it("reads nothing ahead while the sandbox is stopped", async () => {
    window.history.replaceState(null, "", "/session/a");
    const server: Server = {
      sessions: [A, B],
      projects: [project],
      sandbox: { state: "stopped" } as Sandbox,
      calls: [],
    };
    serve(server);
    renderSignedIn();
    await screen.findByRole("heading", { level: 2, name: "Alpha" });
    await waitFor(() => expect(server.calls).toContain("/api/sandbox"));
    await act(async () => {});
    vi.useFakeTimers({ toFake: ["setTimeout", "clearTimeout"] });
    fireEvent.mouseEnter(row(/Beta/));
    fireEvent.pointerDown(row(/Beta/));
    await wait(1000);
    expect(streams("b")).toHaveLength(0);
  });
});

describe("App: a first message with images", () => {
  const PNG_SIG = new Uint8Array([
    0x89, 0x50, 0x4e, 0x47, 0x0d, 0x0a, 0x1a, 0x0a,
  ]);
  const png = (name: string) =>
    new File([PNG_SIG], name, { type: "image/png" });
  const clientId = "0193a8f2-0000-7000-8000-000000000003";
  const [ia, ib] = [
    "0193a8f2-0000-7000-8000-000000000001",
    "0193a8f2-0000-7000-8000-000000000002",
  ];

  beforeEach(() => {
    FakeEventSource.reset();
    clearSessionStreamCache();
    window.localStorage.clear();
    vi.stubGlobal(
      "createImageBitmap",
      vi.fn(async () => ({ width: 100, height: 80, close: () => {} })),
    );
    let n = 0;
    URL.createObjectURL = vi.fn(
      () => `blob:${++n}`,
    ) as unknown as typeof URL.createObjectURL;
    URL.revokeObjectURL = vi.fn() as unknown as typeof URL.revokeObjectURL;
    let id = 0;
    vi.spyOn(crypto, "randomUUID").mockImplementation(
      () =>
        `0193a8f2-0000-7000-8000-${String(++id).padStart(12, "0")}` as `${string}-${string}-${string}-${string}-${string}`,
    );
  });

  afterEach(() => {
    vi.unstubAllGlobals();
    vi.restoreAllMocks();
  });

  // net: the uploads and sends, in order. upload answers each PUT (by
  // default the attachment as stored).
  function images(opts: {
    createGate?: Promise<void>;
    upload?: (id: string) => Response | Promise<Response>;
  }) {
    const net: string[] = [];
    const sent: unknown[] = [];
    const server: Server = {
      sessions: [summary({})],
      projects: [
        {
          ...project,
          repos: [
            { id: "r1", fullName: "dev/scener", defaultBranch: "master" },
          ],
        },
      ],
      created: summary({
        id: "s-new",
        title: "Image probe",
        status: "idle",
        lastSeq: 0,
      }),
      createGate: opts.createGate,
      calls: [],
      extra: (url, init) => {
        const put =
          /^\/api\/sessions\/s-new\/attachments\/([^?]+)\?name=(.*)$/.exec(url);
        if (put && init?.method === "PUT") {
          net.push(`PUT ${put[1]}`);
          const id = decodeURIComponent(put[1]);
          return (
            opts.upload?.(id) ??
            new Response(
              JSON.stringify({
                id,
                name: decodeURIComponent(put[2]),
                mediaType: "image/png",
                size: 8,
              }),
            )
          );
        }
        if (url === "/api/sessions/s-new/messages") {
          net.push("POST messages");
          sent.push(JSON.parse(String(init?.body)));
          return new Response(
            JSON.stringify({ messageId: clientId, queued: false }),
            { status: 202 },
          );
        }
        if (url === "/api/sessions" && init?.method === "POST") {
          net.push("POST /api/sessions");
        }
        return undefined;
      },
    };
    serve(server);
    return { server, net, sent };
  }

  async function start(strict = false) {
    render(<App EventSource={FakeEventSource} />, { reactStrictMode: strict });
    await screen.findByRole("heading", { level: 2, name: summary({}).title });
    newSessionIn("scener");
    const box = await screen.findByLabelText(en.composer.startPlaceholder);
    const input = document.querySelector<HTMLInputElement>(
      '.view:not([hidden]) form input[type="file"]',
    )!;
    fireEvent.change(input, {
      target: { files: [png("a.png"), png("b.png")] },
    });
    await waitFor(() =>
      expect(document.querySelectorAll(".att-strip img")).toHaveLength(2),
    );
    fireEvent.change(box, { target: { value: "What is this?" } });
    await waitFor(() =>
      expect(
        screen.getByRole("button", {
          name: en.composer.startIn.replace("{{project}}", "scener"),
        }),
      ).toBeEnabled(),
    );
    fireEvent.keyDown(box, { key: "Enter" });
  }

  const composerBox = () =>
    document.querySelector<HTMLTextAreaElement>(
      ".view:not([hidden]) .dock form textarea",
    );
  const stripNames = () =>
    Array.from(
      document.querySelectorAll(".view:not([hidden]) .att-strip img"),
    ).map((i) => i.getAttribute("alt"));
  const bubbles = () =>
    screen.queryAllByText("What is this?", { selector: ".bubble" });
  // unloadAsked: whether leaving the page now would ask first.
  const unloadAsked = () => {
    const e = new Event("beforeunload", { cancelable: true });
    window.dispatchEvent(e);
    return e.defaultPrevented;
  };

  const dropOnWindow = (name: string) =>
    fireEvent.drop(document.body, {
      dataTransfer: {
        types: ["Files"],
        files: [png(name)],
        dropEffect: "none",
      },
    });
  // Every view's, the hidden ones' too.
  const allNames = () =>
    Array.from(document.querySelectorAll(".att-strip img")).map((i) =>
      i.getAttribute("alt"),
    );

  it("attaches dropped files to the view on screen only", async () => {
    images({});
    render(<App EventSource={FakeEventSource} />);
    await screen.findByRole("heading", { level: 2, name: summary({}).title });
    newSessionIn("scener");
    await screen.findByLabelText(en.composer.startPlaceholder);
    dropOnWindow("new.png");
    await waitFor(() => expect(stripNames()).toEqual(["new.png"]));
    expect(allNames()).toEqual(["new.png"]);

    fireEvent.click(
      within(
        screen.getByRole("navigation", { name: en.sidebar.listLabel }),
      ).getByRole("button", { name: /Persist the sidebar width/ }),
    );
    expect(stripNames()).toEqual([]);
    dropOnWindow("session.png");
    await waitFor(() => expect(stripNames()).toEqual(["session.png"]));
    expect(allNames().sort()).toEqual(["new.png", "session.png"]);
  });

  it("refuses dropped files on a page without a composer", async () => {
    images({});
    renderSignedIn();
    await screen.findByRole("heading", { level: 2, name: summary({}).title });
    openPage(en.shell.settings);
    // Prevented: the browser does not open the file.
    expect(dropOnWindow("a.png")).toBe(false);
    // An attached file is decoded at once.
    expect(createImageBitmap).not.toHaveBeenCalled();
    expect(allNames()).toEqual([]);
  });

  it("uploads and sends after the create even when another view shows", async () => {
    let open!: () => void;
    const { server, net, sent } = images({
      createGate: new Promise<void>((r) => (open = r)),
    });
    await start();
    await waitFor(() => expect(server.calls).toContain("POST /api/sessions"));
    // Away to another session before the server answers.
    fireEvent.click(
      within(
        screen.getByRole("navigation", { name: en.sidebar.listLabel }),
      ).getByRole("button", { name: /Persist the sidebar width/ }),
    );
    expect(unloadAsked()).toBe(false);
    await act(async () => open());
    await waitFor(() => expect(net).toContain("POST messages"));
    await waitFor(() => expect(unloadAsked()).toBe(false));
    expect(net).toEqual([
      "POST /api/sessions",
      `PUT ${ia}`,
      `PUT ${ib}`,
      "POST messages",
    ]);
    expect(sent).toEqual([
      {
        clientId,
        text: "What is this?",
        attachments: [
          { id: ia, name: "a.png", mediaType: "image/png", size: 8 },
          { id: ib, name: "b.png", mediaType: "image/png", size: 8 },
        ],
      },
    ]);
    expect(
      screen.getByRole("heading", {
        level: 2,
        name: "Persist the sidebar width",
      }),
    ).toBeInTheDocument();
  });

  it("forgets a session's kept sends when another tab archives it", async () => {
    const { server } = images({});
    render(<App EventSource={FakeEventSource} />);
    await screen.findByRole("heading", { level: 2, name: summary({}).title });
    keepFailed("s-gone", {
      messageId: "m1",
      text: "ls",
      error: "sandbox_unavailable",
      shell: true,
    });
    const nothing = foldEvents(emptyStream);
    const kept = renderHook(() => useSends("s-gone", nothing));
    expect(kept.result.current.list).toHaveLength(1);
    const es = FakeEventSource.forUrl("/api/events")[0];
    act(() => {
      es.emit("app", { kind: "session.removed", sessionId: "s-gone" });
    });
    expect(kept.result.current.list).toHaveLength(0);
    expect(server.calls.some((c) => c.startsWith("DELETE"))).toBe(false);
  });

  it("hands a failed upload to the open session's composer, sent by hand once", async () => {
    let fail!: () => void;
    let failing = true;
    const held = new Promise<void>((r) => (fail = r));
    const { net, sent } = images({
      upload: (id) =>
        failing
          ? held.then(
              () =>
                new Response(JSON.stringify({ code: "sandbox_unavailable" }), {
                  status: 503,
                }),
            )
          : new Response(
              JSON.stringify({
                id,
                name: "a.png",
                mediaType: "image/png",
                size: 8,
              }),
            ),
    });
    await start();
    expect(
      await screen.findByRole("heading", { level: 2, name: "Image probe" }),
    ).toBeInTheDocument();
    // The session shows the echo while the upload runs; its composer is
    // mounted when the failure arrives.
    expect(bubbles()).toHaveLength(1);
    await waitFor(() => expect(net).toContain(`PUT ${ia}`));
    expect(composerBox()).toHaveValue("");
    // Busy meanwhile: nothing typed overtakes or is overwritten, and
    // leaving the page asks first.
    expect(composerBox()).toHaveAttribute("readonly");
    expect(screen.getByText(en.composer.firstSending)).toBeInTheDocument();
    expect(unloadAsked()).toBe(true);
    failing = false;
    await act(async () => fail());

    await waitFor(() => expect(composerBox()).toHaveValue("What is this?"));
    expect(composerBox()).not.toHaveAttribute("readonly");
    expect(screen.queryByText(en.composer.firstSending)).toBeNull();
    expect(unloadAsked()).toBe(false);
    expect(stripNames()).toEqual(["a.png", "b.png"]);
    const failure = () =>
      screen.queryByText(en.errors.sandbox_unavailable, {
        selector: ".sb-toast .tx",
      });
    expect(failure()).toBeInTheDocument();
    // Nothing was sent: no echo.
    expect(bubbles()).toHaveLength(0);
    expect(net).not.toContain("POST messages");

    fireEvent.keyDown(composerBox()!, { key: "Enter" });
    await waitFor(() => expect(composerBox()).toHaveValue(""));
    // The send took the failure's notice down.
    expect(failure()).toBeNull();
    expect(sent).toHaveLength(1);
    expect((sent[0] as { clientId: string }).clientId).toBe(clientId);
    const es = FakeEventSource.forUrl("/api/sessions/s-new/events")[0];
    act(() => {
      es.open();
      es.emit(
        "flow",
        mk(
          "message.user",
          {
            messageId: clientId,
            text: "What is this?",
            origin: "user",
          },
          { seq: 1 },
        ),
      );
      es.caughtUp();
    });
    await batchWindow();
    expect(bubbles()).toHaveLength(1);
  });

  it("sends once under StrictMode and for a repeated create of the same client id", async () => {
    const { net } = images({});
    await start(true);
    await waitFor(() => expect(net).toContain("POST messages"));
    const created = newSession.props;
    // The same start answered again (a retry after a lost answer).
    const draft = {
      clientId,
      text: "What is this?",
      items: [
        { id: ia, name: "a.png", mediaType: "image/png", blob: png("a.png") },
        { id: ib, name: "b.png", mediaType: "image/png", blob: png("b.png") },
      ],
    };
    const session = {
      summary: summary({ id: "s-new", title: "Image probe" }),
      worktrees: [],
      dir: "/w",
      lastSeq: 0,
    };
    const echo = { messageId: clientId, text: "What is this?", ts: "" };
    act(() => {
      created!.onCreated(session, echo, draft);
      created!.onCreated(session, echo, draft);
    });
    await batchWindow();
    expect(net).toEqual([
      "POST /api/sessions",
      `PUT ${ia}`,
      `PUT ${ib}`,
      "POST messages",
    ]);
  });
});
