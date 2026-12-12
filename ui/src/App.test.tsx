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
import { trackSend, useSends } from "./shell/SessionView";
import { foldEvents } from "./timeline/fold";
import { emptyStream } from "./timeline/state";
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
import { shortId } from "./preview";
import { AccountContext } from "./shell/AuthGate";
import { installPush, workerMessage } from "./test/fakePush";
import { fixtureLines, mk } from "./test/flowEvents";
import { schedule } from "./test/schedules";
import { clearSessionStreamCache } from "./timeline/useSessionStream";

// The start question splits around the project name's span; match the whole line.
const startQuestion = (project: string) => (_: string, el: Element | null) =>
  el?.tagName === "P" &&
  el.textContent === `What should we work on in ${project}?`;

const en = resources.en;

// boom.title makes the session view of the session with that title throw
// in render (the view boundary's tests); empty: every view renders.
const boom = vi.hoisted(() => ({ title: "" }));
vi.mock("./shell/SessionView", async (importOriginal) => {
  const orig = await importOriginal<typeof import("./shell/SessionView")>();
  return {
    ...orig,
    SessionView: (props: Parameters<typeof orig.SessionView>[0]) => {
      if (props.session.title === boom.title) throw new Error("boom");
      return createElement(orig.SessionView, props);
    },
  };
});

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
  mergeGuard: true,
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

// notice is the stack's one notice that says text.
function notice(text: string): HTMLElement {
  const hits = [...document.querySelectorAll<HTMLElement>(".sb-toast")].filter(
    (el) => el.textContent?.includes(text),
  );
  if (hits.length !== 1) {
    throw new Error(`${hits.length} notices say ${text}`);
  }
  return hits[0];
}

describe("App", () => {
  beforeEach(() => {
    FakeEventSource.reset();
    clearSessionStreamCache();
  });

  afterEach(() => {
    vi.unstubAllGlobals();
    vi.restoreAllMocks();
    boom.title = "";
  });

  it("shows the wordmark and the empty state from the resources", async () => {
    serve({ sessions: [], projects: [], calls: [] });
    render(<App EventSource={FakeEventSource} />);
    expect(
      screen.getByRole("heading", { level: 1, name: en.common.appName }),
    ).toBeInTheDocument();
    expect(await screen.findByText(en.shell.empty)).toBeInTheDocument();
    expect(screen.getByText(en.shell.emptyHint)).toBeInTheDocument();
    // By status without sessions: four headings that fold nothing.
    expect(screen.queryByText(en.sidebar.empty)).not.toBeInTheDocument();
    expect(
      screen
        .getAllByRole("button", { expanded: false })
        .filter((b) => b.getAttribute("aria-disabled") === "true"),
    ).toHaveLength(4);
  });

  it("opens New session on a project's + and on Add a project the projects page", async () => {
    window.localStorage.clear();
    const created = summary({ id: "s-new", projectId: "p2", title: "Go" });
    const server: Server = {
      sessions: [],
      projects: [
        project,
        {
          ...project,
          id: "p2",
          name: "ovh-restock",
          repos: [
            { id: "r9", fullName: "dev/ovh-restock", defaultBranch: "main" },
          ],
        },
      ],
      created,
      calls: [],
    };
    serve(server);
    render(<App EventSource={FakeEventSource} />);
    await screen.findByText(en.shell.empty);
    fireEvent.click(
      screen.getByRole("radio", { name: en.sidebar.groupByProject }),
    );
    // A project without sessions is listed, its + starts one in it.
    fireEvent.click(
      screen.getByRole("button", { name: "New session in ovh-restock" }),
    );
    const box = await screen.findByLabelText(en.composer.startPlaceholder);
    expect(screen.getByText(startQuestion("ovh-restock"))).toBeInTheDocument();
    expect(screen.getByText("Working in dev/ovh-restock")).toBeInTheDocument();
    // Another +, with a draft typed: the draft moves along.
    fireEvent.change(box, { target: { value: "Go" } });
    fireEvent.click(
      screen.getByRole("button", { name: "New session in scener" }),
    );
    expect(screen.getByText(startQuestion("scener"))).toBeInTheDocument();
    expect(box).toHaveValue("Go");
    fireEvent.click(
      screen.getByRole("button", { name: "New session in ovh-restock" }),
    );
    fireEvent.keyDown(box, { key: "Enter" });
    expect(
      await screen.findByRole("heading", { level: 2, name: "Go" }),
    ).toBeInTheDocument();
    expect(server.calls).toContain("POST /api/sessions");
  });

  it("makes one scratch project and opens New session on it", async () => {
    window.localStorage.clear();
    const posts: string[] = [];
    let answer = () => {};
    const gate = new Promise<void>((resolve) => (answer = resolve));
    serve({
      // The scratch project there has an open session: a new one is made.
      sessions: [
        summary({}),
        summary({
          id: "s2",
          projectId: "p2",
          title: "In scratch",
          settled: false,
        }),
      ],
      projects: [
        project,
        { ...project, id: "p2", name: "scratch", kind: "scratch" },
      ],
      calls: [],
      extra: (url, init) => {
        if (url !== "/api/projects" || init?.method !== "POST") return;
        const { name, kind } = JSON.parse(String(init.body)) as {
          name: string;
          kind?: string;
        };
        expect(kind).toBe("scratch");
        posts.push(name);
        return gate.then(
          () =>
            new Response(JSON.stringify({ ...project, id: "p3", name, kind }), {
              status: 201,
            }),
        );
      },
    });
    render(<App EventSource={FakeEventSource} />);
    await doneStream();
    newSessionIn("scener");
    expect(await screen.findByText(startQuestion("scener"))).toBeVisible();
    const scratch = () => {
      fireEvent.click(
        screen.getByRole("button", { name: en.sidebar.newSession }),
      );
      fireEvent.click(screen.getByText(en.sidebar.launcherScratch));
    };
    scratch();
    // Again while the first is under way: nothing.
    scratch();
    await act(async () => answer());
    expect(await screen.findByText(startQuestion("scratch 2"))).toBeVisible();
    expect(screen.queryByText(startQuestion("scener"))).toBeNull();
    expect(posts).toEqual(["scratch 2"]);
  });

  it("opens New session on an unused scratch project instead of making one", async () => {
    window.localStorage.clear();
    let posts = 0;
    serve({
      sessions: [summary({})],
      projects: [
        project,
        { ...project, id: "p2", name: "scratch", kind: "scratch" },
      ],
      calls: [],
      extra: (url, init) => {
        if (url !== "/api/projects" || init?.method !== "POST") return;
        posts++;
        return new Response(
          JSON.stringify({
            ...project,
            id: "p3",
            name: "scratch 2",
            kind: "scratch",
          }),
          { status: 201 },
        );
      },
    });
    render(<App EventSource={FakeEventSource} />);
    await doneStream();
    fireEvent.click(
      screen.getByRole("button", { name: en.sidebar.newSession }),
    );
    fireEvent.click(screen.getByText(en.sidebar.launcherScratch));
    expect(await screen.findByText(startQuestion("scratch"))).toBeVisible();
    expect(posts).toBe(0);
  });

  it("reuses a scratch project whose sessions are all on the shelf", async () => {
    window.localStorage.clear();
    let posts = 0;
    serve({
      sessions: [
        summary({}),
        summary({
          id: "s2",
          projectId: "p2",
          title: "Set aside",
          settled: true,
        }),
        // On the shelf with its main session.
        summary({ id: "s3", projectId: "p2", title: "Kid", parentId: "s2" }),
      ],
      projects: [
        project,
        { ...project, id: "p2", name: "scratch", kind: "scratch" },
      ],
      calls: [],
      extra: (url, init) => {
        if (url !== "/api/projects" || init?.method !== "POST") return;
        posts++;
        return new Response(
          JSON.stringify({
            ...project,
            id: "p3",
            name: "scratch 2",
            kind: "scratch",
          }),
          { status: 201 },
        );
      },
    });
    render(<App EventSource={FakeEventSource} />);
    await doneStream();
    fireEvent.click(
      screen.getByRole("button", { name: en.sidebar.newSession }),
    );
    fireEvent.click(screen.getByText(en.sidebar.launcherScratch));
    expect(await screen.findByText(startQuestion("scratch"))).toBeVisible();
    expect(posts).toBe(0);
    expect(screen.queryByText(startQuestion("scratch 2"))).toBeNull();
  });

  it("lists a scratch project without switching once the owner went elsewhere", async () => {
    window.localStorage.clear();
    let answer = () => {};
    const gate = new Promise<void>((resolve) => (answer = resolve));
    serve({
      sessions: [summary({}), summary({ id: "s2", title: "Second one" })],
      projects: [project],
      calls: [],
      extra: (url, init) =>
        url === "/api/projects" && init?.method === "POST"
          ? gate.then(
              () =>
                new Response(
                  JSON.stringify({
                    ...project,
                    id: "p3",
                    name: "scratch",
                    kind: "scratch",
                  }),
                  { status: 201 },
                ),
            )
          : undefined,
    });
    render(<App EventSource={FakeEventSource} />);
    await doneStream();
    const open = screen.getByRole("button", { name: en.sidebar.newSession });
    fireEvent.click(open);
    fireEvent.click(screen.getByText(en.sidebar.launcherScratch));
    const list = screen.getByRole("navigation", { name: en.sidebar.listLabel });
    fireEvent.click(within(list).getByText("Second one"));
    await act(async () => answer());
    // Listed: the launcher offers it.
    fireEvent.click(open);
    expect(
      await within(
        screen.getByRole("dialog", { name: en.sidebar.launcherLabel }),
      ).findByTitle("scratch"),
    ).toBeInTheDocument();
    expect(
      screen.getByRole("heading", { level: 2, name: "Second one" }),
    ).toBeVisible();
    expect(screen.queryByText(startQuestion("scratch"))).toBeNull();
  });

  it("keeps a project picked while a scratch project is made", async () => {
    window.localStorage.clear();
    let answer = () => {};
    const gate = new Promise<void>((resolve) => (answer = resolve));
    serve({
      sessions: [summary({})],
      projects: [project, { ...project, id: "p2", name: "ovh-restock" }],
      calls: [],
      extra: (url, init) =>
        url === "/api/projects" && init?.method === "POST"
          ? gate.then(
              () =>
                new Response(
                  JSON.stringify({
                    ...project,
                    id: "p3",
                    name: "scratch",
                    kind: "scratch",
                  }),
                  { status: 201 },
                ),
            )
          : undefined,
    });
    render(<App EventSource={FakeEventSource} />);
    await doneStream();
    // New session shows already: the pick below changes the project alone.
    const open = newSessionIn("scener");
    expect(await screen.findByText(startQuestion("scener"))).toBeVisible();
    fireEvent.click(open);
    fireEvent.click(screen.getByText(en.sidebar.launcherScratch));
    newSessionIn("ovh-restock");
    await act(async () => answer());
    // Listed: the launcher offers it.
    fireEvent.click(open);
    expect(
      await within(
        screen.getByRole("dialog", { name: en.sidebar.launcherLabel }),
      ).findByTitle("scratch"),
    ).toBeInTheDocument();
    expect(screen.getByText(startQuestion("ovh-restock"))).toBeVisible();
    expect(screen.queryByText(startQuestion("scratch"))).toBeNull();
  });

  it("says a start runs instead of making a scratch project", async () => {
    window.localStorage.clear();
    let open!: () => void;
    const server: Server = {
      sessions: [summary({})],
      projects: [project],
      created: summary({ id: "s-new", title: "Go", status: "working" }),
      createGate: new Promise((r) => (open = r)),
      calls: [],
      extra: (url, init) => {
        if (url !== "/api/projects" || init?.method !== "POST") return;
        made++;
        return new Response(
          JSON.stringify({
            ...project,
            id: "p3",
            name: "scratch",
            kind: "scratch",
          }),
          { status: 201 },
        );
      },
    };
    let made = 0;
    serve(server);
    render(<App EventSource={FakeEventSource} />);
    await doneStream();
    newSessionIn("scener");
    const box = await screen.findByLabelText(en.composer.startPlaceholder);
    fireEvent.change(box, { target: { value: "Go" } });
    fireEvent.keyDown(box, { key: "Enter" });
    await waitFor(() => expect(server.calls).toContain("POST /api/sessions"));
    const scratch = () => {
      fireEvent.click(
        screen.getByRole("button", { name: en.sidebar.newSession }),
      );
      fireEvent.click(screen.getByText(en.sidebar.launcherScratch));
    };
    scratch();
    await act(async () => {});
    expect(made).toBe(0);
    expect(notice(en.sidebar.scratchWhileStarting)).not.toHaveClass("is-error");
    // The start over, it makes one again.
    await act(async () => open());
    await screen.findByRole("heading", { level: 2, name: "Go" });
    scratch();
    expect(await screen.findByText(startQuestion("scratch"))).toBeVisible();
    expect(made).toBe(1);
  });

  it("says when a scratch project cannot be made and opens nothing", async () => {
    window.localStorage.clear();
    serve({
      sessions: [summary({})],
      projects: [project],
      calls: [],
      extra: (url, init) =>
        url === "/api/projects" && init?.method === "POST"
          ? new Response(JSON.stringify({ code: "internal" }), { status: 500 })
          : undefined,
    });
    render(<App EventSource={FakeEventSource} />);
    await doneStream();
    fireEvent.click(
      screen.getByRole("button", { name: en.sidebar.newSession }),
    );
    fireEvent.click(screen.getByText(en.sidebar.launcherScratch));
    await waitFor(() => notice(en.errors.internal));
    expect(
      screen.getByRole("heading", {
        level: 2,
        name: "Persist the sidebar width",
      }),
    ).toBeVisible();
  });

  it("points to the projects page from the sidebar without any project", async () => {
    window.localStorage.clear();
    serve({ sessions: [], projects: [], calls: [] });
    render(<App EventSource={FakeEventSource} />);
    await screen.findByText(en.shell.empty);
    fireEvent.click(
      screen.getByRole("radio", { name: en.sidebar.groupByProject }),
    );
    fireEvent.click(
      screen.getByRole("button", { name: en.sidebar.addProject }),
    );
    expect(
      screen.getByRole("heading", { level: 1, name: en.projects.title }),
    ).toBeInTheDocument();
  });

  it("does not say there is no project when the session list fails", async () => {
    window.localStorage.clear();
    serve({ sessions: [], projects: [], sessionsStatus: 500, calls: [] });
    render(<App EventSource={FakeEventSource} />);
    fireEvent.click(
      screen.getByRole("radio", { name: en.sidebar.groupByProject }),
    );
    expect(
      await within(
        screen.getByRole("navigation", { name: en.sidebar.listLabel }),
      ).findByRole("alert"),
    ).toBeInTheDocument();
    expect(screen.queryByText(en.sidebar.noProjects)).not.toBeInTheDocument();
    expect(
      screen.queryByRole("button", { name: en.sidebar.addProject }),
    ).not.toBeInTheDocument();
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
        name: "Model: Claude Code, Opus 5.5",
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
    const row = within(
      screen.getByRole("navigation", { name: en.sidebar.listLabel }),
    ).getByRole("button", { name: /Clamp the width/ });
    expect(row).toHaveAttribute("aria-current", "true");
    // The stream opens in a passive effect, which may run after the commit
    // that shows the heading.
    await waitFor(() =>
      expect(FakeEventSource.forUrl("/api/sessions/s-new/events")).toHaveLength(
        1,
      ),
    );
  });

  it("shows the first message from Enter on, one bubble once the stream brings it", async () => {
    window.localStorage.clear();
    vi.spyOn(crypto, "randomUUID").mockReturnValue(
      "0193a8f2-0000-7000-8000-0000000000e1",
    );
    let open!: () => void;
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
        title: "Echo probe",
        status: "working",
        lastSeq: 0,
      }),
      createGate: new Promise<void>((resolve) => (open = resolve)),
      calls: [],
    };
    serve(server);
    render(<App EventSource={FakeEventSource} />);
    await screen.findByRole("heading", { level: 2, name: summary({}).title });
    newSessionIn("scener");
    const box = await screen.findByLabelText(en.composer.startPlaceholder);
    fireEvent.change(box, { target: { value: "Reply with ok" } });
    await waitFor(() =>
      expect(
        screen.getByRole("button", {
          name: en.composer.startIn.replace("{{project}}", "scener"),
        }),
      ).toBeEnabled(),
    );
    fireEvent.keyDown(box, { key: "Enter" });
    // Before the server answers: the bubble and the starting status.
    const bubbles = () =>
      screen.queryAllByText("Reply with ok", { selector: ".bubble" });
    expect(bubbles()).toHaveLength(1);
    expect(screen.getByText(en.composer.startingSession)).toBeInTheDocument();
    await waitFor(() => expect(server.calls).toContain("POST /api/sessions"));

    await act(async () => open());
    expect(
      await screen.findByRole("heading", { level: 2, name: "Echo probe" }),
    ).toBeInTheDocument();
    // The session shows the bubble at once: no event yet, no timer waited.
    expect(bubbles()).toHaveLength(1);
    const log = screen.getByRole("log", { name: en.timeline.label });
    expect(log).not.toHaveAttribute("aria-busy");
    expect(within(log).getByText("Reply with ok")).toBeVisible();

    await waitFor(() =>
      expect(FakeEventSource.forUrl("/api/sessions/s-new/events")).toHaveLength(
        1,
      ),
    );
    const es = FakeEventSource.forUrl("/api/sessions/s-new/events")[0];
    act(() => {
      es.open();
      es.emit(
        "flow",
        mk(
          "message.user",
          {
            messageId: "0193a8f2-0000-7000-8000-0000000000e1",
            text: "Reply with ok",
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

  it("drops the first message's echo once another session is picked", async () => {
    window.localStorage.clear();
    vi.spyOn(crypto, "randomUUID").mockReturnValue(
      "0193a8f2-0000-7000-8000-0000000000e1",
    );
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
        title: "Echo probe",
        status: "working",
        lastSeq: 0,
      }),
      calls: [],
    };
    serve(server);
    render(<App EventSource={FakeEventSource} />);
    await screen.findByRole("heading", { level: 2, name: summary({}).title });
    newSessionIn("scener");
    const box = await screen.findByLabelText(en.composer.startPlaceholder);
    fireEvent.change(box, { target: { value: "Reply with ok" } });
    await waitFor(() =>
      expect(
        screen.getByRole("button", {
          name: en.composer.startIn.replace("{{project}}", "scener"),
        }),
      ).toBeEnabled(),
    );
    fireEvent.keyDown(box, { key: "Enter" });
    expect(
      await screen.findByRole("heading", { level: 2, name: "Echo probe" }),
    ).toBeInTheDocument();
    const bubbles = () =>
      screen.queryAllByText("Reply with ok", { selector: ".bubble" });
    expect(bubbles()).toHaveLength(1);

    // Away to the other session and back, the stream still silent: the
    // session mounts from its stream alone, the echo no longer forces it
    // shown.
    const list = screen.getByRole("navigation", { name: en.sidebar.listLabel });
    const inSidebar = (title: string) => within(list).getByText(title);
    fireEvent.click(inSidebar(summary({}).title));
    await screen.findByRole("heading", {
      level: 2,
      name: summary({}).title,
    });
    fireEvent.click(inSidebar("Echo probe"));
    expect(
      await screen.findByRole("heading", { level: 2, name: "Echo probe" }),
    ).toBeInTheDocument();
    expect(bubbles()).toHaveLength(0);
  });

  it("offers New session on the empty start", async () => {
    serve({ sessions: [], projects: [], calls: [] });
    render(<App EventSource={FakeEventSource} />);
    fireEvent.click(
      await screen.findByRole("button", { name: en.shell.newSession }),
    );
    expect(screen.getByRole("status")).toHaveTextContent(en.composer.noProject);
    fireEvent.click(
      screen.getByRole("button", { name: en.composer.openProjects }),
    );
    expect(
      screen.getByRole("heading", { level: 1, name: en.projects.title }),
    ).toBeInTheDocument();
  });

  it("shows a list error from the errors namespace", async () => {
    serve({ sessions: [], projects: [], sessionsStatus: 503, calls: [] });
    render(<App EventSource={FakeEventSource} />);
    expect(await screen.findByRole("alert")).toHaveTextContent(
      en.errors.sandbox_unavailable,
    );
    expect(screen.queryByText(en.shell.empty)).toBeNull();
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
    expect(ask[0].closed).toBe(true);
    const es = await doneStream();
    await emitDemo(es);

    expect(
      screen.getByText(/The sidebar width resets on every reload/),
    ).toBeInTheDocument();
    expect(screen.getByText(/^Worked for 3m 41s/)).toBeInTheDocument();
    expect(screen.getByText("Nothing is pushed yet.")).toBeInTheDocument();
    expect(screen.getByText("3 files changed")).toBeInTheDocument();
    expect(screen.getByText("Allowed once")).toBeInTheDocument();
  });

  it("shows no state of the past while the log is read back", async () => {
    serve({
      sessions: [summary({ status: "idle", lastSeq: 16 })],
      projects: [project],
      calls: [],
    });
    render(<App EventSource={FakeEventSource} />);
    await screen.findByRole("heading", { level: 2, name: summary({}).title });
    const es = await doneStream();
    const stop = () => screen.queryByRole("button", { name: en.composer.stop });
    // The log up to a running turn, its end not said yet: the composer
    // stands as the row has it, the timeline waits.
    act(() => {
      es.open();
      fixtureLines("demo.jsonl")
        .slice(0, 16)
        .forEach((line) => es.emit("flow", line));
    });
    // No wait between here and the end: no timer of the hold can fire.
    expect(stop()).toBeNull();
    expect(screen.getByRole("log")).toHaveAttribute("aria-busy", "true");
    expect(screen.getByRole("log")).toBeEmptyDOMElement();
    // With the end, all of it at once.
    act(() => es.caughtUp(16));
    expect(stop()).toBeInTheDocument();
    expect(screen.getByRole("log")).not.toHaveAttribute("aria-busy");
    expect(screen.getByRole("log")).not.toBeEmptyDOMElement();
  });

  it("follows the selected session's status and the app stream", async () => {
    const server: Server = {
      sessions: [summary({ status: "idle" })],
      projects: [project],
      calls: [],
    };
    serve(server);
    render(<App EventSource={FakeEventSource} />);
    await screen.findByRole("heading", { level: 2, name: summary({}).title });
    const es = await doneStream();

    // Part way in, the turn runs: status working, stop button, indicator.
    // Live, past the read-back: a state read back is not said.
    await emitDemo(es, 1);
    act(() => {
      fixtureLines("demo.jsonl")
        .slice(1, 16)
        .forEach((line) => es.emit("flow", line));
    });
    await batchWindow();
    const working = screen.getByRole("region", {
      name: en.sidebar.sectionWorking,
    });
    expect(
      within(working).getByRole("button", {
        name: /Persist the sidebar width/,
      }),
    ).toHaveTextContent(en.sidebar.statusWorking);
    expect(
      screen.getByRole("button", { name: en.composer.stop }),
    ).toBeInTheDocument();
    expect(screen.getByRole("status")).toHaveTextContent(
      en.timeline.workState.working,
    );

    // The app stream adds and removes sessions; a reopen reloads the lists.
    const app = FakeEventSource.forUrl("/api/events")[0];
    act(() => {
      app.open();
      app.emit("app", {
        kind: "session.updated",
        session: summary({ id: "s-new", title: "Brand new", status: "idle" }),
      });
    });
    expect(await screen.findByText("Brand new")).toBeInTheDocument();
    act(() => {
      app.emit("app", { kind: "session.removed", sessionId: "s-new" });
      app.emit("app", {
        kind: "project.updated",
        project: { ...project, name: "scener-renamed" },
      });
    });
    expect(screen.queryByText("Brand new")).toBeNull();
    expect(screen.getAllByText("scener-renamed").length).toBeGreaterThan(0);
    act(() => {
      app.emit("app", { kind: "project.removed", projectId: "p1" });
      app.emit("app", { kind: "sandbox.updated" });
    });
    expect(screen.queryByText("scener-renamed")).toBeNull();

    const before = server.calls.filter((c) => c === "/api/sessions").length;
    server.sessions = [summary({ title: "Reloaded title", status: "done" })];
    act(() => app.open());
    expect(await screen.findAllByText("Reloaded title")).not.toHaveLength(0);
    expect(server.calls.filter((c) => c === "/api/sessions").length).toBe(
      before + 1,
    );
  });

  it("leaves the sidebar status to the row for statuses it mirrored already", async () => {
    // A turn cut off by a sandbox stop: the row says failed up to seq 16, the
    // log still says working there.
    serve({
      sessions: [summary({ status: "failed", lastSeq: 16, unseen: true })],
      projects: [project],
      calls: [],
    });
    render(<App EventSource={FakeEventSource} />);
    await screen.findByRole("heading", { level: 2, name: summary({}).title });
    const es = await doneStream();
    await emitDemo(es, 16);
    const row = () =>
      within(
        screen.getByRole("navigation", { name: en.sidebar.listLabel }),
      ).getByRole("button", { name: /Persist the sidebar width/ });
    expect(row()).toHaveTextContent(en.sidebar.statusFailed);
    // A status past the row's last seq is news.
    act(() => es.emit("flow", fixtureLines("demo.jsonl")[17]));
    await batchWindow();
    expect(row()).toHaveTextContent(en.sidebar.statusApproval);
  });

  it("says the session's sandbox is stopped and starts it from there", async () => {
    const server: Server = {
      sessions: [summary({ status: "failed" })],
      projects: [project],
      sandbox: { state: "stopped" },
      calls: [],
    };
    serve(server);
    render(<App EventSource={FakeEventSource} />);
    expect(await screen.findByText(en.shell.sandboxStopped)).toBeVisible();
    // A log that ends mid-turn (the stop wrote no turn.ended) shows no running
    // turn: the row, where Flow ended it, wins while the sandbox is down.
    await emitDemo(await doneStream(), 16);
    expect(screen.queryByRole("button", { name: en.composer.stop })).toBeNull();
    expect(screen.queryByText(en.timeline.workingNow)).toBeNull();

    fireEvent.click(
      screen.getByRole("button", { name: en.shell.startSandbox }),
    );
    expect(server.calls).toContain("/api/sandbox/start");
    // One start for every Start button: the sidebar's line starts too.
    expect(screen.getAllByText(en.shell.sandboxStarting)).toHaveLength(2);
    expect(
      screen.queryByRole("button", { name: en.shell.startSandbox }),
    ).toBeNull();
    expect(
      screen.queryByRole("button", { name: en.sidebar.sandboxStart }),
    ).toBeNull();

    const app = FakeEventSource.forUrl("/api/events")[0];
    act(() => {
      app.emit("app", {
        kind: "sandbox.updated",
        sandbox: { state: "warm" },
      });
    });
    expect(screen.queryByText(en.shell.sandboxStarting)).toBeNull();
    expect(screen.queryByText(en.shell.sandboxStopped)).toBeNull();
  });

  it("shows background work of a stopped sandbox as stopped, not running", async () => {
    serve({
      sessions: [summary({ status: "done" })],
      projects: [project],
      calls: [],
    });
    render(<App EventSource={FakeEventSource} />);
    const es = await doneStream();
    act(() => {
      es.open();
      [
        mk("turn.started", { messageId: "m" }, { seq: 1, turn: "t1" }),
        mk(
          "provider.passthrough",
          {
            provider: "claude",
            name: "system/task_started",
            raw: {
              type: "system",
              task_id: "w",
              description: "watch the logs",
              is_backgrounded: true,
            },
          },
          { seq: 2, turn: "t1" },
        ),
        mk(
          "turn.ended",
          { outcome: "completed", durationMs: 5 },
          { seq: 3, turn: "t1" },
        ),
      ].forEach((e) => es.emit("flow", e));
      es.caughtUp();
    });
    await batchWindow();
    const late = "1 task runs in the background";
    expect(screen.getByText(late)).toBeVisible();
    expect(
      screen.getByRole("button", { name: /^Running tasks:/ }),
    ).toBeInTheDocument();
    // The agent process went with the sandbox; no event says so.
    act(() => {
      FakeEventSource.forUrl("/api/events")[0].emit("app", {
        kind: "sandbox.updated",
        sandbox: { state: "stopped" },
      });
    });
    expect(screen.queryByText(late)).toBeNull();
    expect(
      screen.queryByRole("button", { name: /^Running tasks:/ }),
    ).toBeNull();
    fireEvent.click(
      within(screen.getByTestId("turn:t1")).getByRole("button", {
        expanded: false,
      }),
    );
    expect(screen.getByTestId("task:w:2")).toHaveTextContent(
      en.timeline.taskStatus.stopped,
    );
  });

  it.each([
    [
      "its turn ends",
      (es: FakeEventSource) =>
        es.emit(
          "flow",
          mk(
            "turn.ended",
            { outcome: "completed", durationMs: 5 },
            { seq: 4, turn: "t1" },
          ),
        ),
    ],
    [
      "the sandbox goes down",
      () =>
        FakeEventSource.forUrl("/api/events")[0].emit("app", {
          kind: "sandbox.updated",
          sandbox: { state: "stopped" },
        }),
    ],
  ])("lists a foreground subagent in the chip until %s", async (_, end) => {
    serve({
      sessions: [summary({ status: "working" })],
      projects: [project],
      calls: [],
    });
    render(<App EventSource={FakeEventSource} />);
    const es = await doneStream();
    act(() => {
      es.open();
      [
        mk("turn.started", { messageId: "m" }, { seq: 1, turn: "t1" }),
        mk(
          "tool.started",
          {
            toolId: "ag",
            name: "Agent",
            kind: "subagent",
            agentType: "implementer",
            description: "write the fix",
          },
          { seq: 2, turn: "t1" },
        ),
        mk(
          "task.started",
          {
            taskId: "k",
            kind: "agent",
            title: "write the fix",
            background: false,
            output: false,
          },
          { seq: 3, turn: "t1", parentTool: "ag" },
        ),
      ].forEach((e) => es.emit("flow", e));
      es.caughtUp();
    });
    const name = /^Running tasks: 1 agent/;
    await screen.findByRole("button", { name });
    act(() => end(es));
    await waitFor(() =>
      expect(screen.queryByRole("button", { name })).toBeNull(),
    );
  });

  it("offers no start while the sandbox is busy, one for a setup left behind", async () => {
    serve({
      sessions: [summary({ status: "failed" })],
      projects: [project],
      sandbox: { state: "setup", busy: true },
      calls: [],
    });
    render(<App EventSource={FakeEventSource} />);
    expect(await screen.findByText(en.shell.sandboxStarting)).toBeVisible();
    expect(
      screen.queryByRole("button", { name: en.shell.startSandbox }),
    ).toBeNull();
    // The sandbox notice in the stack says the same, as a status. Its effect
    // may run a tick after the header's text (findByText leaves act).
    await waitFor(() =>
      expect(notice(en.shell.sandboxChipSetup)).toHaveAttribute(
        "role",
        "status",
      ),
    );
    const app = FakeEventSource.forUrl("/api/events")[0];
    act(() => {
      app.emit("app", {
        kind: "sandbox.updated",
        sandbox: { state: "setup" },
      });
    });
    expect(screen.getByText(en.shell.sandboxSetupStale)).toBeVisible();
    expect(
      screen.getByRole("button", { name: en.shell.startSandbox }),
    ).toBeVisible();
    // Left behind, the notice offers a start of its own.
    expect(
      within(notice(en.shell.sandboxChipSetupStale)).getByRole("button", {
        name: en.sidebar.sandboxStart,
      }),
    ).toBeVisible();
    act(() => {
      app.emit("app", {
        kind: "sandbox.updated",
        sandbox: { state: "stopping", busy: true },
      });
    });
    expect(screen.getByText(en.shell.sandboxStopping)).toBeVisible();
    expect(
      screen.queryByRole("button", { name: en.shell.startSandbox }),
    ).toBeNull();
    act(() => {
      app.emit("app", {
        kind: "sandbox.updated",
        sandbox: { state: "stopping" },
      });
    });
    expect(screen.getByText(en.shell.sandboxStopStale)).toBeVisible();
  });

  it("opens Projects and Settings from the account menu, also without sessions", async () => {
    serve({ sessions: [], projects: [project], calls: [] });
    renderSignedIn();
    await screen.findByText(en.shell.empty);
    // The header holds no page buttons.
    expect(
      screen.queryByRole("button", { name: en.shell.projects }),
    ).toBeNull();
    openPage(en.shell.projects);
    expect(
      screen.getByRole("heading", { level: 1, name: en.projects.title }),
    ).toBeInTheDocument();
    expect(screen.getByRole("article", { name: "scener" })).toBeInTheDocument();
    // No session to go back to.
    expect(
      screen.queryByRole("button", { name: en.shell.backToSession }),
    ).toBeNull();
    fireEvent.click(screen.getByRole("button", { name: "Account: owner" }));
    expect(
      screen.getByRole("menuitem", { name: en.shell.projects }),
    ).toHaveAttribute("aria-current", "page");
    fireEvent.click(screen.getByRole("menuitem", { name: en.shell.settings }));
    expect(
      screen.getByRole("heading", { level: 1, name: en.settings.title }),
    ).toBeInTheDocument();
    fireEvent.click(screen.getByRole("button", { name: "Account: owner" }));
    expect(
      screen.getByRole("menuitem", { name: en.shell.settings }),
    ).toHaveAttribute("aria-current", "page");
    expect(
      screen.getByRole("menuitem", { name: en.shell.projects }),
    ).not.toHaveAttribute("aria-current");
  });

  it("says the projects failed to load instead of showing none", async () => {
    serve({
      sessions: [],
      projects: [project],
      projectsStatus: 500,
      calls: [],
    });
    renderSignedIn();
    await screen.findByText(en.shell.empty);
    openPage(en.shell.projects);
    expect(screen.getByRole("alert")).toHaveTextContent(en.projects.loadFailed);
    expect(screen.queryByText(en.projects.empty)).toBeNull();
  });

  it("keeps the session's draft, terminal and stream across a page", async () => {
    vi.stubGlobal("WebSocket", FakeWebSocket);
    // xterm asks for the device pixel ratio's media query; jsdom has none.
    vi.stubGlobal(
      "matchMedia",
      () =>
        ({ matches: false, addListener() {}, removeListener() {} }) as unknown,
    );
    FakeWebSocket.reset();
    serve({ sessions: [summary({})], projects: [project], calls: [] });
    renderSignedIn();
    await screen.findByRole("heading", { level: 2, name: summary({}).title });
    fireEvent.change(screen.getByLabelText(en.composer.placeholder), {
      target: { value: "half a message" },
    });
    await act(async () => {
      fireEvent.click(screen.getByRole("button", { name: en.terminal.toggle }));
    });
    openPage(en.shell.settings);
    expect(
      screen.getByRole("heading", { level: 1, name: en.settings.title }),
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

  // header clicks the open session's Archive and lets its check answer.
  it("says a stopped sandbox cannot be checked before a row's archive", async () => {
    const server: Server = {
      sessions: [summary({})],
      projects: [project],
      checks: { "s-done": { reachable: false, repos: [], strayFiles: 0 } },
      calls: [],
    };
    serve(server);
    render(<App EventSource={FakeEventSource} />);
    await screen.findByRole("heading", {
      level: 2,
      name: "Persist the sidebar width",
    });
    await rowAction("Persist the sidebar width", en.sidebar.archiveRow);
    expect(
      screen.getByRole("alertdialog", { name: en.shell.archive }),
    ).toHaveTextContent(en.shell.archiveUnchecked);
    // Ignored files are named in every confirm.
    expect(screen.getByRole("alertdialog")).toHaveTextContent(
      en.shell.archiveIgnored,
    );
    expect(server.calls.filter((c) => c.startsWith("DELETE"))).toHaveLength(0);
  });

  it("keeps the diff panel in a menu on phones, without Archive", async () => {
    vi.stubGlobal("matchMedia", (q: string) => ({
      matches: [
        "(max-width: 420px)",
        "(max-width: 900px)",
        "(max-width: 1180px)",
      ].includes(q),
      addEventListener() {},
      removeEventListener() {},
    }));
    const server: Server = {
      sessions: [summary({})],
      projects: [project],
      calls: [],
      // Previews off: the menu holds just the panel and the plan.
      extra: (url) =>
        url.endsWith("/previews")
          ? new Response(JSON.stringify({ code: "not_implemented" }), {
              status: 501,
            })
          : undefined,
    };
    serve(server);
    render(<App EventSource={FakeEventSource} />);
    await screen.findByRole("heading", {
      level: 2,
      name: "Persist the sidebar width",
    });
    expect(screen.queryByRole("button", { name: en.shell.archive })).toBeNull();
    expect(
      screen.queryByRole("button", { name: en.shell.togglePanel }),
    ).toBeNull();
    const more = screen.getByRole("button", { name: en.shell.more });
    expect(more).toHaveAttribute("aria-haspopup", "menu");

    // Keyboard: the first item takes the focus, Down moves, Escape closes.
    fireEvent.click(more);
    const menu = screen.getByRole("menu", { name: en.shell.moreMenu });
    const panelItem = within(menu).getByRole("menuitemcheckbox", {
      name: en.shell.panelItem,
    });
    expect(panelItem).toHaveFocus();
    expect(panelItem).toHaveAttribute("aria-checked", "false");
    expect(
      within(menu).queryByRole("menuitem", { name: en.shell.archive }),
    ).toBeNull();
    fireEvent.keyDown(panelItem, { key: "Escape" });
    expect(screen.queryByRole("menu")).toBeNull();
    expect(more).toHaveFocus();
  });

  it("opens the diff panel from the phone menu", async () => {
    vi.stubGlobal("matchMedia", (q: string) => ({
      matches: [
        "(max-width: 420px)",
        "(max-width: 900px)",
        "(max-width: 1180px)",
      ].includes(q),
      addEventListener() {},
      removeEventListener() {},
    }));
    serve({ sessions: [summary({})], projects: [project], calls: [] });
    render(<App EventSource={FakeEventSource} />);
    await screen.findByRole("heading", {
      level: 2,
      name: "Persist the sidebar width",
    });
    const more = screen.getByRole("button", { name: en.shell.more });
    fireEvent.click(more);
    await act(async () => {
      fireEvent.click(
        screen.getByRole("menuitemcheckbox", { name: en.shell.panelItem }),
      );
    });
    expect(document.getElementById("review-panel")).not.toBeNull();
    fireEvent.click(more);
    expect(
      screen.getByRole("menuitemcheckbox", { name: en.shell.panelItem }),
    ).toHaveAttribute("aria-checked", "true");
  });

  it("orders Preview, Plan, Terminal, Diff; on phones Preview is in the More menu", async () => {
    const previews = (url: string) =>
      url === "/api/sessions/s-done/previews"
        ? new Response(
            JSON.stringify({
              items: [
                {
                  port: 5173,
                  url: "https://p.example/",
                  listening: true,
                  process: "node",
                },
              ],
            }),
          )
        : undefined;
    serve({
      sessions: [summary({})],
      projects: [project],
      calls: [],
      extra: previews,
    });
    const wide = render(<App EventSource={FakeEventSource} />);
    const button = await screen.findByRole("button", {
      name: `${en.preview.button}:5173`,
    });
    expect(button).toHaveAttribute("aria-haspopup", "menu");
    const order = [
      button,
      screen.getByRole("button", { name: en.shell.togglePlan }),
      screen.getByRole("button", { name: en.terminal.toggle }),
      screen.getByRole("button", { name: en.shell.togglePanel }),
    ];
    for (let i = 1; i < order.length; i++) {
      expect(
        order[i - 1].compareDocumentPosition(order[i]) &
          Node.DOCUMENT_POSITION_FOLLOWING,
      ).toBeTruthy();
    }
    fireEvent.click(button);
    expect(
      screen.getByRole("menu", { name: en.preview.listLabel }),
    ).toBeInTheDocument();
    wide.unmount();

    vi.stubGlobal("matchMedia", (q: string) => ({
      matches: [
        "(max-width: 420px)",
        "(max-width: 900px)",
        "(max-width: 1180px)",
      ].includes(q),
      addEventListener() {},
      removeEventListener() {},
    }));
    render(<App EventSource={FakeEventSource} />);
    const more = await screen.findByRole("button", { name: en.shell.more });
    expect(screen.queryByRole("button", { name: /^Preview/ })).toBeNull();
    fireEvent.click(more);
    const item = await screen.findByRole("menuitem", {
      name: en.preview.menuItem,
    });
    fireEvent.click(item);
    expect(screen.queryByRole("menu", { name: en.shell.moreMenu })).toBeNull();
    const list = screen.getByRole("menu", { name: en.preview.listLabel });
    expect(within(list).getByRole("menuitem")).toHaveTextContent(":5173");
    fireEvent.keyDown(within(list).getByRole("menuitem"), { key: "Escape" });
    expect(screen.queryByRole("menu")).toBeNull();
    expect(more).toHaveFocus();
  });

  it("opens the session a signed-out preview page asked for, with its target, once", async () => {
    const id = "0190a1b2-c3d4-7e5f-8a9b-0123456789ab";
    serve({
      sessions: [
        summary({ id: "s2", title: "Second one" }),
        summary({ id, title: "Preview one" }),
      ],
      projects: [project],
      calls: [],
      extra: (url) =>
        url.endsWith("/previews")
          ? new Response(JSON.stringify({ items: [] }))
          : undefined,
    });
    window.history.replaceState(
      null,
      "",
      "/?x=1&preview=preview-0123456789ab-0&to=%2Fweb%2Fa.html",
    );
    try {
      render(<App EventSource={FakeEventSource} />);
      expect(
        await screen.findByRole("heading", { level: 2, name: "Preview one" }),
      ).toBeInTheDocument();
      // The address names the session now; a foreign parameter goes with
      // the preview's.
      await waitFor(() =>
        expect(window.location.pathname).toBe(`/session/${id}`),
      );
      expect(window.location.search).toBe("");
      const list = await screen.findByRole("menu", {
        name: en.preview.listLabel,
      });
      expect(screen.getByText(en.preview.fromPreview)).toBeInTheDocument();
      const rows = within(list).getAllByRole("menuitem");
      expect(rows[0]).toHaveTextContent(
        en.preview.asked.replace("{{target}}", "/web/a.html"),
      );

      // Away and back: the ask was shown once.
      const sidebar = screen.getByRole("region", {
        name: en.sidebar.sectionIdle,
      });
      fireEvent.click(within(sidebar).getByText("Second one"));
      await screen.findByRole("heading", { level: 2, name: "Second one" });
      fireEvent.click(within(sidebar).getByText("Preview one"));
      await screen.findByRole("heading", { level: 2, name: "Preview one" });
      await act(async () => {});
      expect(
        screen.queryByRole("menu", { name: en.preview.listLabel }),
      ).toBeNull();
    } finally {
      window.history.replaceState(null, "", "/");
    }
  });

  it("ignores a preview parameter naming no session", async () => {
    serve({ sessions: [summary({})], projects: [project], calls: [] });
    window.history.replaceState(
      null,
      "",
      "/?preview=preview-ffffffffffff-5173",
    );
    try {
      render(<App EventSource={FakeEventSource} />);
      await screen.findByRole("heading", {
        level: 2,
        name: "Persist the sidebar width",
      });
      expect(window.location.search).toBe("");
      expect(screen.queryByRole("menu")).toBeNull();
    } finally {
      window.history.replaceState(null, "", "/");
    }
  });

  it("goes back to the session from a page, and to a session picked in the sidebar", async () => {
    serve({
      sessions: [summary({}), summary({ id: "s2", title: "Second one" })],
      projects: [project],
      calls: [],
    });
    renderSignedIn();
    await screen.findByRole("heading", {
      level: 2,
      name: "Persist the sidebar width",
    });
    openPage(en.shell.projects);
    fireEvent.click(
      screen.getByRole("button", { name: en.shell.backToSession }),
    );
    expect(
      screen.queryByRole("heading", { level: 1, name: en.projects.title }),
    ).toBeNull();
    openPage(en.shell.settings);
    // Seen done sessions sit in the Seen section.
    const sidebar = screen.getByRole("region", {
      name: en.sidebar.sectionIdle,
    });
    fireEvent.click(within(sidebar).getByText("Second one"));
    expect(
      await screen.findByRole("heading", { level: 2, name: "Second one" }),
    ).toBeInTheDocument();
  });

  it("opens the archived sessions from the sidebar, and goes back", async () => {
    const server: Server = {
      sessions: [summary({})],
      projects: [project],
      calls: [],
      extra: (url) =>
        url === "/api/sessions?archived=true"
          ? new Response(
              JSON.stringify({
                items: [
                  summary({
                    id: "s-old",
                    title: "Archived one",
                    archivedAt: "2026-11-25T10:00:00Z",
                  }),
                ],
              }),
            )
          : undefined,
    };
    serve(server);
    render(<App EventSource={FakeEventSource} />);
    await screen.findByRole("heading", {
      level: 2,
      name: "Persist the sidebar width",
    });
    fireEvent.click(screen.getByRole("button", { name: en.sidebar.archived }));
    expect(
      screen.getByRole("heading", {
        level: 1,
        name: en.projects.archivedTitle,
      }),
    ).toBeInTheDocument();
    const list = await screen.findByRole("list", {
      name: en.projects.archivedTitle,
    });
    expect(list).toHaveTextContent("Archived one");
    expect(server.calls).toContain("/api/sessions?archived=true");
    fireEvent.click(
      screen.getByRole("button", { name: en.shell.backToSession }),
    );
    expect(
      screen.queryByRole("heading", {
        level: 1,
        name: en.projects.archivedTitle,
      }),
    ).toBeNull();
    expect(
      screen.getByRole("heading", {
        level: 2,
        name: "Persist the sidebar width",
      }),
    ).toBeVisible();
  });

  it("opens the archived page from the search, filtered, at the chosen session", async () => {
    const server: Server = {
      sessions: [summary({})],
      projects: [project],
      calls: [],
      extra: (url) =>
        url === "/api/sessions?archived=true"
          ? new Response(
              JSON.stringify({
                items: [
                  summary({
                    id: "s-old",
                    title: "Archived ledger",
                    archivedAt: "2026-11-25T10:00:00Z",
                  }),
                  summary({
                    id: "s-other",
                    title: "Archived other",
                    archivedAt: "2026-11-26T10:00:00Z",
                  }),
                ],
              }),
            )
          : undefined,
    };
    serve(server);
    render(<App EventSource={FakeEventSource} />);
    await screen.findByRole("heading", {
      level: 2,
      name: "Persist the sidebar width",
    });
    fireEvent.keyDown(window, { key: "k", ctrlKey: true });
    const box = screen.getByRole("combobox", { name: en.sidebar.search });
    fireEvent.change(box, { target: { value: "ledger" } });
    const [hit] = await screen.findAllByRole("option");
    expect(hit).toHaveTextContent("Archived ledger");
    fireEvent.click(hit);
    const list = await screen.findByRole("list", {
      name: en.projects.archivedTitle,
    });
    expect(
      screen.getByRole("textbox", { name: en.projects.archivedFilterLabel }),
    ).toHaveValue("ledger");
    const rows = within(list).getAllByRole("listitem");
    expect(rows).toHaveLength(1);
    expect(rows[0]).toHaveTextContent("Archived ledger");
    expect(rows[0]).toHaveClass("hit");
    // The sidebar's own entry keeps the page as it is.
    fireEvent.click(screen.getByRole("button", { name: en.sidebar.archived }));
    expect(
      screen.getByRole("textbox", { name: en.projects.archivedFilterLabel }),
    ).toHaveValue("ledger");
  });

  const sessionList = () =>
    screen.getByRole("navigation", { name: en.sidebar.listLabel });
  // rowAction clicks a sidebar row's action (the row named by its title).
  const rowAction = async (title: string, action: string) => {
    const wrap = within(sessionList()).getByRole("button", {
      name: new RegExp(title),
    }).parentElement as HTMLElement;
    fireEvent.click(
      within(wrap).getByRole("button", { name: en.sidebar.rowActions }),
    );
    await act(async () => {
      fireEvent.click(screen.getByRole("menuitem", { name: action }));
    });
  };

  it("opens the archived page at once, lists a row's pending archive once it is sent, and again on a removal", async () => {
    let archivedGets = 0;
    let deleted = false;
    let answerDelete: () => void = () => undefined;
    const second = summary({
      id: "s2",
      title: "Second one",
      lastActivityAt: "2026-11-26T10:00:00Z",
    });
    const server: Server = {
      sessions: [summary({}), second],
      projects: [project],
      calls: [],
      extra: (url, init) => {
        if (init?.method === "DELETE" && url === "/api/sessions/s2") {
          return new Promise<Response>((ok) => {
            answerDelete = () => {
              deleted = true;
              ok(new Response(null, { status: 204 }));
            };
          });
        }
        if (url !== "/api/sessions?archived=true") return undefined;
        archivedGets++;
        const items = deleted
          ? [{ ...second, archivedAt: "2026-11-26T13:00:00Z" }]
          : [];
        return new Response(JSON.stringify({ items }));
      },
    };
    serve(server);
    render(<App EventSource={FakeEventSource} />);
    await screen.findByRole("heading", {
      level: 2,
      name: "Persist the sidebar width",
    });
    await rowAction("Second one", en.sidebar.archiveRow);
    expect(server.calls).not.toContain("DELETE /api/sessions/s2");
    fireEvent.click(screen.getByRole("button", { name: en.sidebar.archived }));
    // The page shows while the archive is still on its way.
    expect(
      screen.getByRole("heading", {
        level: 1,
        name: en.projects.archivedTitle,
      }),
    ).toBeInTheDocument();
    expect(server.calls).toContain("DELETE /api/sessions/s2");
    expect(screen.queryByRole("button", { name: en.notify.undo })).toBeNull();
    await screen.findByText(en.projects.archivedEmpty);
    expect(archivedGets).toBe(1);
    // Sent: the page reads its list again and shows it.
    await act(async () => answerDelete());
    const list = await screen.findByRole("list", {
      name: en.projects.archivedTitle,
    });
    expect(list).toHaveTextContent("Second one");
    expect(archivedGets).toBe(2);
    // An archive elsewhere: the page reads the list again.
    act(() => {
      FakeEventSource.forUrl("/api/events")[0].emit("app", {
        kind: "session.removed",
        sessionId: "s-other",
      });
    });
    await waitFor(() => expect(archivedGets).toBe(3));
  });

  it("frees a session's sends when its row archives it", async () => {
    const server: Server = {
      sessions: [
        summary({}),
        summary({
          id: "s2",
          title: "Second one",
          lastActivityAt: "2026-11-26T10:00:00Z",
        }),
      ],
      projects: [project],
      calls: [],
    };
    serve(server);
    // A send of s2 whose POST never answers: only the archive ends it.
    trackSend(
      "s2",
      { messageId: "m9", text: "hello", ts: "2026-11-26T12:00:00Z" },
      new Promise(() => undefined),
      false,
    );
    const sends = () =>
      renderHook(() => useSends("s2", foldEvents(emptyStream))).result.current;
    expect(sends().list).toHaveLength(1);
    render(<App EventSource={FakeEventSource} />);
    await screen.findByRole("heading", {
      level: 2,
      name: "Persist the sidebar width",
    });
    await rowAction("Second one", en.sidebar.archiveRow);
    // Sent now, not after the undo window.
    fireEvent.click(screen.getByRole("button", { name: en.sidebar.archived }));
    await waitFor(() =>
      expect(server.calls).toContain("DELETE /api/sessions/s2"),
    );
    await waitFor(() => expect(sends()).toEqual({ list: [] }));
  });

  it("opens the most recent set-aside session when no other is left", async () => {
    serve({
      sessions: [
        summary({
          id: "old",
          title: "Older aside",
          settled: true,
          lastActivityAt: "2026-11-25T10:00:00Z",
        }),
        summary({
          id: "new",
          title: "Newer aside",
          settled: true,
          lastActivityAt: "2026-11-26T10:00:00Z",
        }),
      ],
      projects: [project],
      calls: [],
    });
    render(<App EventSource={FakeEventSource} />);
    expect(
      await screen.findByRole("heading", { level: 2, name: "Newer aside" }),
    ).toBeInTheDocument();
    expect(screen.queryByText(en.shell.empty)).toBeNull();
  });

  it("opens a settled main session, never its more recent settled child, when no other is left", async () => {
    serve({
      sessions: [
        summary({
          id: "lead",
          title: "Lead aside",
          settled: true,
          lastActivityAt: "2026-11-25T10:00:00Z",
        }),
        summary({
          id: "kid",
          title: "Quiet kid",
          parentId: "lead",
          settled: true,
          lastActivityAt: "2026-11-26T10:00:00Z",
        }),
      ],
      projects: [project],
      calls: [],
    });
    render(<App EventSource={FakeEventSource} />);
    expect(
      await screen.findByRole("heading", { level: 2, name: "Lead aside" }),
    ).toBeInTheDocument();
  });

  it("keeps the open session's view while its row's archive can be undone", async () => {
    const server: Server = {
      sessions: [
        summary({}),
        summary({
          id: "s2",
          title: "Second one",
          lastActivityAt: "2026-11-26T10:00:00Z",
        }),
      ],
      projects: [project],
      calls: [],
    };
    serve(server);
    render(<App EventSource={FakeEventSource} />);
    await screen.findByRole("heading", {
      level: 2,
      name: "Persist the sidebar width",
    });
    fireEvent.change(screen.getByLabelText(en.composer.placeholder), {
      target: { value: "half a message" },
    });
    await rowAction("Persist the sidebar width", en.sidebar.archiveRow);
    // Out of the sidebar, still on screen.
    const nav = sessionList();
    expect(
      within(nav).queryByRole("button", { name: /Persist the sidebar width/ }),
    ).toBeNull();
    expect(
      screen.getByRole("heading", {
        level: 2,
        name: "Persist the sidebar width",
      }),
    ).toBeInTheDocument();
    expect(screen.getByLabelText(en.composer.placeholder)).toHaveValue(
      "half a message",
    );
    fireEvent.click(screen.getByRole("button", { name: en.notify.undo }));
    // The same view: a remount would have lost the draft and the stream.
    expect(
      within(nav).getByRole("button", { name: /Persist the sidebar width/ }),
    ).toBeInTheDocument();
    expect(screen.getByLabelText(en.composer.placeholder)).toHaveValue(
      "half a message",
    );
    expect(FakeEventSource.forUrl("/api/sessions/s-done/events")).toHaveLength(
      1,
    );
    expect(server.calls).not.toContain("DELETE /api/sessions/s-done");
  });

  it("opens New session on the project once the open session's row archive is sent", async () => {
    const server: Server = {
      sessions: [
        summary({}),
        summary({
          id: "s2",
          title: "Second one",
          lastActivityAt: "2026-11-26T10:00:00Z",
        }),
      ],
      projects: [project],
      calls: [],
    };
    serve(server);
    render(<App EventSource={FakeEventSource} />);
    await screen.findByRole("heading", {
      level: 2,
      name: "Persist the sidebar width",
    });
    await rowAction("Persist the sidebar width", en.sidebar.archiveRow);
    // Dismissing the notice sends the archive.
    await act(async () => {
      fireEvent.click(
        within(notice(en.sidebar.noticeArchived)).getByRole("button", {
          name: en.notify.dismiss,
        }),
      );
    });
    expect(server.calls).toContain("DELETE /api/sessions/s-done");
    expect(
      await screen.findByLabelText(en.composer.startPlaceholder),
    ).toBeVisible();
    expect(screen.getByText(startQuestion("scener"))).toBeInTheDocument();
    expect(
      screen.queryByRole("heading", { level: 2, name: "Second one" }),
    ).toBeNull();
  });

  it("opens a row's session to ask before an archive that would lose work", async () => {
    const server: Server = {
      sessions: [
        summary({}),
        summary({
          id: "s2",
          title: "Second one",
          lastActivityAt: "2026-11-26T10:00:00Z",
        }),
      ],
      projects: [project],
      checks: {
        s2: {
          reachable: true,
          repos: [{ repo: "dev/flow", changedFiles: 1, unpushedCommits: 0 }],
          strayFiles: 0,
        },
      },
      calls: [],
    };
    serve(server);
    render(<App EventSource={FakeEventSource} />);
    await screen.findByRole("heading", {
      level: 2,
      name: "Persist the sidebar width",
    });
    await rowAction("Second one", en.sidebar.archiveRow);
    // The row stays until confirmed; its session opens with the question.
    expect(
      within(sessionList()).getByRole("button", { name: /Second one/ }),
    ).toBeInTheDocument();
    expect(
      screen.getByRole("heading", { level: 2, name: "Second one" }),
    ).toBeInTheDocument();
    const ask = screen.getByRole("alertdialog", { name: en.shell.archive });
    expect(ask).toHaveTextContent("flow: 1 changed file");
    fireEvent.click(
      within(ask).getByRole("button", { name: en.shell.confirmArchiveAction }),
    );
    expect(screen.queryByRole("alertdialog")).toBeNull();
    expect(
      within(sessionList()).queryByRole("button", { name: /Second one/ }),
    ).toBeNull();
    expect(screen.getByRole("button", { name: en.notify.undo })).toBeVisible();
    // Sent with drop once it is flushed (the archived page sends it at once).
    await act(async () => {
      fireEvent.click(
        screen.getByRole("button", { name: en.sidebar.archived }),
      );
    });
    expect(server.calls).toContain("DELETE /api/sessions/s2?drop=true");
  });

  it("keeps the menu button when the session view cannot render", async () => {
    vi.stubGlobal("matchMedia", (q: string) => ({
      matches: ["(max-width: 900px)", "(max-width: 1180px)"].includes(q),
      addEventListener() {},
      removeEventListener() {},
    }));
    vi.spyOn(console, "error").mockImplementation(() => {});
    boom.title = "Persist the sidebar width";
    serve({ sessions: [summary({})], projects: [project], calls: [] });
    render(<App EventSource={FakeEventSource} />);
    const alert = await screen.findByRole("alert");
    expect(alert).toHaveTextContent(en.shell.viewBroken);
    const view = screen.getByRole("region", { name: en.shell.session });
    expect(
      within(view).getByRole("button", { name: en.shell.openSidebar }),
    ).toBeInTheDocument();
    expect(
      screen.getByRole("navigation", { name: en.sidebar.listLabel }),
    ).toBeInTheDocument();
  });

  it("asks before an archive in a session view that cannot render", async () => {
    vi.spyOn(console, "error").mockImplementation(() => {});
    boom.title = "Second one";
    const server: Server = {
      sessions: [
        summary({}),
        summary({
          id: "s2",
          title: "Second one",
          lastActivityAt: "2026-11-26T10:00:00Z",
        }),
      ],
      projects: [project],
      checks: {
        s2: {
          reachable: true,
          repos: [{ repo: "dev/flow", changedFiles: 1, unpushedCommits: 0 }],
          strayFiles: 0,
        },
      },
      calls: [],
    };
    serve(server);
    render(<App EventSource={FakeEventSource} />);
    await screen.findByRole("heading", {
      level: 2,
      name: "Persist the sidebar width",
    });
    await rowAction("Second one", en.sidebar.archiveRow);
    expect(screen.getByRole("alert")).toHaveTextContent(en.shell.viewBroken);
    const ask = screen.getByRole("alertdialog", { name: en.shell.archive });
    expect(ask).toHaveTextContent("flow: 1 changed file");
    fireEvent.click(
      within(ask).getByRole("button", { name: en.shell.confirmArchiveAction }),
    );
    expect(screen.queryByRole("alertdialog")).toBeNull();
    expect(
      within(sessionList()).queryByRole("button", { name: /Second one/ }),
    ).toBeNull();
    await act(async () => {
      fireEvent.click(
        screen.getByRole("button", { name: en.sidebar.archived }),
      );
    });
    expect(server.calls).toContain("DELETE /api/sessions/s2?drop=true");
  });

  const withRepo: Project = {
    ...project,
    repos: [{ id: "r1", fullName: "dev/scener", defaultBranch: "master" }],
  };

  it("keeps the New session draft while another view shows", async () => {
    window.localStorage.clear();
    serve({ sessions: [summary({})], projects: [withRepo], calls: [] });
    renderSignedIn();
    await screen.findByRole("heading", { level: 2, name: summary({}).title });
    newSessionIn("scener");
    fireEvent.change(
      await screen.findByLabelText(en.composer.startPlaceholder),
      { target: { value: "half a task" } },
    );
    openPage(en.shell.settings);
    expect(
      screen.getByRole("heading", { level: 1, name: en.settings.title }),
    ).toBeInTheDocument();
    newSessionIn("scener");
    expect(screen.getByLabelText(en.composer.startPlaceholder)).toHaveValue(
      "half a task",
    );
  });

  it("lists a session started from a hidden New session without switching to it", async () => {
    window.localStorage.clear();
    let open!: () => void;
    const server: Server = {
      sessions: [summary({}), summary({ id: "s2", title: "Second one" })],
      projects: [withRepo],
      created: summary({
        id: "s-new",
        title: "Clamp the width",
        status: "working",
      }),
      createGate: new Promise((r) => (open = r)),
      calls: [],
    };
    serve(server);
    render(<App EventSource={FakeEventSource} />);
    await screen.findByRole("heading", { level: 2, name: summary({}).title });
    newSessionIn("scener");
    const box = await screen.findByLabelText(en.composer.startPlaceholder);
    fireEvent.change(box, { target: { value: "Clamp the width" } });
    fireEvent.keyDown(box, { key: "Enter" });
    await waitFor(() => expect(server.calls).toContain("POST /api/sessions"));
    // Another session is opened while the start runs.
    const list = screen.getByRole("navigation", { name: en.sidebar.listLabel });
    fireEvent.click(within(list).getByText("Second one"));
    await act(async () => open());
    expect(
      await within(list).findByRole("button", { name: /Clamp the width/ }),
    ).toBeInTheDocument();
    expect(
      screen.getByRole("heading", { level: 2, name: "Second one" }),
    ).toBeInTheDocument();
    // The next New session starts empty.
    newSessionIn("scener");
    expect(
      await screen.findByLabelText(en.composer.startPlaceholder),
    ).toHaveValue("");
  });

  it("renames the open session from its header", async () => {
    const server: Server = {
      sessions: [summary({})],
      projects: [project],
      calls: [],
    };
    serve(server);
    render(<App EventSource={FakeEventSource} />);
    const title = await screen.findByRole("button", {
      name: "Persist the sidebar width",
      description: en.shell.rename,
    });
    fireEvent.click(title);
    const field = screen.getByRole("textbox", { name: en.shell.renameLabel });
    fireEvent.change(field, { target: { value: "  Clamp the width  " } });
    fireEvent.keyDown(field, { key: "Enter" });
    // Shown at once, kept from the answer.
    expect(
      screen.getByRole("heading", { level: 2, name: "Clamp the width" }),
    ).toBeInTheDocument();
    await waitFor(() =>
      expect(server.calls).toContain(
        'PATCH /api/sessions/s-done {"title":"Clamp the width"}',
      ),
    );
    const list = screen.getByRole("navigation", { name: en.sidebar.listLabel });
    expect(
      await within(list).findByText("Clamp the width"),
    ).toBeInTheDocument();
  });

  it("shows a title the server changed (the helper model's) in the header and the sidebar", async () => {
    const server: Server = {
      sessions: [summary({})],
      projects: [project],
      calls: [],
    };
    serve(server);
    render(<App EventSource={FakeEventSource} />);
    await screen.findByRole("heading", { level: 2, name: summary({}).title });
    const app = FakeEventSource.forUrl("/api/events")[0];
    act(() => {
      app.open();
      app.emit("app", {
        kind: "session.updated",
        sessionId: "s-done",
        session: summary({ title: "Seitenleiste merken" }),
      });
    });
    expect(
      await screen.findByRole("heading", {
        level: 2,
        name: "Seitenleiste merken",
      }),
    ).toBeInTheDocument();
    const list = screen.getByRole("navigation", { name: en.sidebar.listLabel });
    expect(within(list).getByText("Seitenleiste merken")).toBeInTheDocument();
    expect(screen.queryByText(summary({}).title)).toBeNull();
    // The open's reload answered with the older title: the event stays on top.
    await waitFor(() =>
      expect(server.calls.filter((c) => c === "/api/sessions")).toHaveLength(2),
    );
    await act(async () => {});
    expect(
      screen.getByRole("heading", { level: 2, name: "Seitenleiste merken" }),
    ).toBeInTheDocument();
    expect(screen.queryByText(summary({}).title)).toBeNull();
  });

  it("puts the old title back when a rename is refused", async () => {
    serve({
      sessions: [summary({})],
      projects: [project],
      patchCode: "not_implemented",
      calls: [],
    });
    render(<App EventSource={FakeEventSource} />);
    fireEvent.click(
      await screen.findByRole("button", { name: "Persist the sidebar width" }),
    );
    const field = screen.getByRole("textbox", { name: en.shell.renameLabel });
    fireEvent.change(field, { target: { value: "Other" } });
    fireEvent.blur(field);
    await waitFor(() => notice(en.shell.renameFailed));
    const alert = notice(en.shell.renameFailed);
    expect(alert).toHaveAttribute("role", "alert");
    expect(alert).toHaveTextContent(en.errors.not_implemented);
    expect(
      screen.getByRole("heading", {
        level: 2,
        name: "Persist the sidebar width",
      }),
    ).toBeInTheDocument();
    fireEvent.click(
      within(alert).getByRole("button", { name: en.notify.dismiss }),
    );
    expect(document.querySelector(".sb-toast")).toBeNull();
  });

  it("hands a waiting question to the composer", async () => {
    serve({ sessions: [summary({})], projects: [project], calls: [] });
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
    fireEvent.click(
      await screen.findByRole("button", { name: en.timeline.answerInComposer }),
    );
    expect(screen.getByLabelText(en.composer.answerPlaceholder)).toHaveFocus();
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

  it("only focuses the composer from a question it does not answer", async () => {
    const replies: unknown[] = [];
    const server: Server = {
      sessions: [summary({})],
      projects: [project],
      calls: [],
      extra: (url, init) => {
        const q = /\/questions\/([^/]+)$/.exec(url);
        if (!q) return undefined;
        const body = JSON.parse(String(init?.body)) as { text: string };
        replies.push({ url: q[1], text: body.text });
        return new Response(null, { status: 204 });
      },
    };
    serve(server);
    render(<App EventSource={FakeEventSource} />);
    await screen.findByRole("heading", { level: 2, name: summary({}).title });
    const es = await doneStream();
    const asked = (requestId: string, text: string, seq: number) =>
      mk(
        "question.asked",
        {
          requestId,
          questions: [
            {
              id: "a",
              text,
              multiSelect: false,
              options: [{ id: "o", label: "SHA" }],
            },
          ],
        },
        { seq, turn: "t" },
      );
    act(() => {
      es.open();
      es.emit(
        "flow",
        mk("turn.started", { messageId: "m" }, { seq: 1, turn: "t" }),
      );
      es.emit("flow", asked("q1", "Older?", 2));
      es.emit("flow", asked("q2", "Newer?", 3));
      es.caughtUp();
    });
    await batchWindow();
    const box = screen.getByLabelText(en.composer.answerPlaceholder);
    fireEvent.change(box, { target: { value: "MD5" } });
    const older = screen.getByTestId("question:q1");
    fireEvent.click(
      within(older).getByRole("button", {
        name: en.timeline.answerInComposer,
      }),
    );
    expect(box).toHaveFocus();
    // The newer card's click sends the text typed since: had the older
    // card's click sent, "MD5" would have gone first.
    fireEvent.change(box, { target: { value: "SHA256" } });
    fireEvent.click(
      within(screen.getByTestId("question:q2")).getByRole("button", {
        name: en.timeline.answerInComposer,
      }),
    );
    await waitFor(() => expect(replies.length).toBeGreaterThanOrEqual(1));
    expect(replies).toEqual([{ url: "q2", text: "SHA256" }]);
  });

  it("marks the open session seen and clears its bold title", async () => {
    vi.spyOn(document, "hasFocus").mockReturnValue(true);
    const server: Server = {
      sessions: [summary({ unseen: true })],
      projects: [project],
      calls: [],
    };
    serve(server);
    render(<App EventSource={FakeEventSource} />);
    const list = await screen.findByRole("navigation", {
      name: en.sidebar.listLabel,
    });
    const row = await within(list).findByRole("button", {
      name: /Persist the sidebar width/,
    });
    expect(row).toHaveClass("unseen");
    await emitDemo(await doneStream(), 3);
    await waitFor(() =>
      expect(server.calls).toContain(
        'SEEN /api/sessions/s-done/seen {"seq":3}',
      ),
    );
    // Seen, the done row moves from Unseen to Seen: a new element there.
    await waitFor(() =>
      expect(
        within(
          screen.getByRole("region", { name: en.sidebar.sectionIdle }),
        ).getByRole("button", { name: /Persist the sidebar width/ }),
      ).not.toHaveClass("unseen"),
    );
    vi.restoreAllMocks();
  });

  it("marks a session cut off by a sandbox stop seen with the row's last seq", async () => {
    vi.spyOn(document, "hasFocus").mockReturnValue(true);
    const server: Server = {
      sessions: [summary({ unseen: true, status: "failed", lastSeq: 42 })],
      projects: [project],
      sandbox: { state: "stopped" },
      calls: [],
    };
    serve(server);
    render(<App EventSource={FakeEventSource} />);
    const list = await screen.findByRole("navigation", {
      name: en.sidebar.listLabel,
    });
    const row = await within(list).findByRole("button", {
      name: /Persist the sidebar width/,
    });
    expect(row).toHaveClass("unseen");
    // The stream of a stopped sandbox delivers nothing.
    await waitFor(() =>
      expect(server.calls).toContain(
        'SEEN /api/sessions/s-done/seen {"seq":42}',
      ),
    );
    // Seen, the done row moves from Unseen to Seen: a new element there.
    await waitFor(() =>
      expect(
        within(
          screen.getByRole("region", { name: en.sidebar.sectionIdle }),
        ).getByRole("button", { name: /Persist the sidebar width/ }),
      ).not.toHaveClass("unseen"),
    );
    vi.restoreAllMocks();
  });

  it("opens the review panel from the header and the repos menu, again after a turn", async () => {
    const worktrees = [
      {
        repoId: "r1",
        repo: "dev/scener",
        branch: "b",
        path: "/w/scener",
        baseRef: "origin/master",
      },
      {
        repoId: "r2",
        repo: "dev/helpers",
        branch: "b",
        path: "/w/helpers",
        baseRef: "origin/master",
      },
    ];
    const diffBody = (repo: string) =>
      JSON.stringify({
        repo,
        baseRef: "origin/master",
        baseSha: "a",
        files: [],
      });
    const server: Server = {
      sessions: [summary({ status: "idle", repos: ["scener", "helpers"] })],
      projects: [project],
      calls: [],
      extra: (url) => {
        if (url === "/api/sessions/s-done") {
          return new Response(
            JSON.stringify({
              summary: summary({}),
              dir: "/w",
              worktrees,
              lastSeq: 0,
            }),
          );
        }
        const m = url.match(/^\/api\/sessions\/s-done\/repos\/(r\d)\/diff$/);
        if (m)
          return new Response(
            diffBody(m[1] === "r1" ? "dev/scener" : "dev/helpers"),
          );
        return undefined;
      },
    };
    serve(server);
    render(<App EventSource={FakeEventSource} />);
    await screen.findByRole("heading", { level: 2, name: summary({}).title });
    // A running sandbox is the normal case: no chip, no sidebar line.
    expect(screen.queryByTitle(en.shell.sandboxChipWarm)).toBeNull();
    const toggle = screen.getByRole("button", { name: en.shell.togglePanel });
    expect(toggle).toHaveAttribute("aria-pressed", "false");
    // Closed, the panel reads no diff.
    expect(server.calls.some((c) => c.endsWith("/diff"))).toBe(false);

    // The repos menu opens the panel on the chosen repository.
    fireEvent.click(
      await screen.findByRole("button", {
        name: "2 repositories in this session",
      }),
    );
    fireEvent.click(
      await screen.findByRole("menuitem", { name: /dev\/helpers/ }),
    );
    expect(
      await screen.findByText("No changes against origin/master yet."),
    ).toBeInTheDocument();
    expect(toggle).toHaveAttribute("aria-pressed", "true");
    expect(
      within(
        screen.getByRole("radiogroup", { name: en.panel.repository }),
      ).getByRole("radio", { name: "helpers" }),
    ).toHaveAttribute("aria-checked", "true");
    const diffs = () =>
      server.calls.filter((c) => c === "/api/sessions/s-done/repos/r2/diff")
        .length;
    const before = diffs();

    // A turn that ends reads the diff again.
    const es = await doneStream();
    await emitDemo(es, 16);
    act(() => {
      fixtureLines("demo.jsonl")
        .slice(16)
        .forEach((line) => es.emit("flow", line));
    });
    await batchWindow();
    await waitFor(() => expect(diffs()).toBeGreaterThan(before));

    fireEvent.click(screen.getByRole("button", { name: en.panel.close }));
    expect(
      screen.queryByRole("complementary", { name: en.panel.label }),
    ).toBeNull();
    expect(toggle).toHaveFocus();
    fireEvent.click(toggle);
    expect(
      screen.getByRole("complementary", { name: en.panel.label }),
    ).toBeInTheDocument();
    fireEvent.click(toggle);
    expect(toggle).toHaveAttribute("aria-pressed", "false");
  });

  it("opens the review panel on a files card's repository", async () => {
    // dev/helpers first: the panel's own pick would be it.
    const worktrees = [
      {
        repoId: "r2",
        repo: "dev/helpers",
        branch: "b",
        path: "/w/helpers",
        baseRef: "origin/master",
      },
      {
        repoId: "r1",
        repo: "dev/scener",
        branch: "b",
        path: "/w/scener",
        baseRef: "origin/master",
      },
    ];
    const server: Server = {
      sessions: [summary({ status: "idle", repos: ["helpers", "scener"] })],
      projects: [project],
      calls: [],
      extra: (url) => {
        if (url === "/api/sessions/s-done") {
          return new Response(
            JSON.stringify({
              summary: summary({}),
              dir: "/w",
              worktrees,
              lastSeq: 0,
            }),
          );
        }
        const m = url.match(/^\/api\/sessions\/s-done\/repos\/(r\d)\/diff$/);
        if (m)
          return new Response(
            JSON.stringify({
              repo: m[1] === "r1" ? "dev/scener" : "dev/helpers",
              baseRef: "origin/master",
              baseSha: "a",
              files: [],
            }),
          );
        return undefined;
      },
    };
    serve(server);
    render(<App EventSource={FakeEventSource} />);
    await screen.findByRole("heading", { level: 2, name: summary({}).title });
    await emitDemo(await doneStream());
    // The worktrees are read (the repos menu's entries turn active): the
    // card's repository maps to one.
    const repos = screen.getByRole("button", {
      name: "2 repositories in this session",
    });
    fireEvent.click(repos);
    await waitFor(() =>
      expect(
        screen.getByRole("menuitem", { name: /dev\/scener/ }),
      ).not.toHaveAttribute("aria-disabled"),
    );
    fireEvent.click(repos);
    const card = await screen.findByRole("button", {
      name: /3 files changed/,
    });
    const toggle = screen.getByRole("button", { name: en.shell.togglePanel });
    expect(toggle).toHaveAttribute("aria-pressed", "false");
    fireEvent.click(card);
    expect(toggle).toHaveAttribute("aria-pressed", "true");
    expect(
      await screen.findByText("No changes against origin/master yet."),
    ).toBeInTheDocument();
    expect(
      within(
        screen.getByRole("radiogroup", { name: en.panel.repository }),
      ).getByRole("radio", { name: "scener" }),
    ).toHaveAttribute("aria-checked", "true");
    expect(server.calls).toContain("/api/sessions/s-done/repos/r1/diff");
    // Open, a click keeps the panel open.
    fireEvent.click(card);
    expect(toggle).toHaveAttribute("aria-pressed", "true");
    // Closed, the focus goes back to the card that opened it.
    card.focus();
    fireEvent.click(card);
    fireEvent.click(screen.getByRole("button", { name: en.panel.close }));
    expect(toggle).toHaveAttribute("aria-pressed", "false");
    expect(card).toHaveFocus();
  });

  it("waits for a files card's repository the worktrees do not list yet", async () => {
    const helpers = {
      repoId: "r2",
      repo: "dev/helpers",
      branch: "b",
      path: "/w/helpers",
      baseRef: "origin/master",
    };
    const scener = { ...helpers, repoId: "r1", repo: "dev/scener" };
    const docs = { ...helpers, repoId: "r3", repo: "dev/docs" };
    // The first read predates dev/scener's worktree.
    let worktrees = [helpers, docs];
    const server: Server = {
      sessions: [summary({ status: "idle", repos: ["helpers", "scener"] })],
      projects: [project],
      calls: [],
      extra: (url) => {
        if (url === "/api/sessions/s-done") {
          return new Response(
            JSON.stringify({
              summary: summary({}),
              dir: "/w",
              worktrees,
              lastSeq: 0,
            }),
          );
        }
        const m = url.match(/^\/api\/sessions\/s-done\/repos\/(r\d)\/diff$/);
        if (m)
          return new Response(
            JSON.stringify({
              repo: m[1] === "r1" ? "dev/scener" : "dev/helpers",
              baseRef: "origin/master",
              baseSha: "a",
              files: [],
            }),
          );
        return undefined;
      },
    };
    serve(server);
    render(<App EventSource={FakeEventSource} />);
    await screen.findByRole("heading", { level: 2, name: summary({}).title });
    await emitDemo(await doneStream());
    const repos = screen.getByRole("button", {
      name: "2 repositories in this session",
    });
    fireEvent.click(repos);
    await waitFor(() =>
      expect(
        screen.getByRole("menuitem", { name: /dev\/helpers/ }),
      ).not.toHaveAttribute("aria-disabled"),
    );
    expect(screen.queryByRole("menuitem", { name: /dev\/scener/ })).toBeNull();
    fireEvent.click(repos);
    worktrees = [helpers, docs, scener];
    fireEvent.click(
      await screen.findByRole("button", { name: /3 files changed/ }),
    );
    await waitFor(() =>
      expect(
        within(
          screen.getByRole("radiogroup", { name: en.panel.repository }),
        ).getByRole("radio", { name: "scener" }),
      ).toHaveAttribute("aria-checked", "true"),
    );
    // dev/helpers' diff, the panel's own pick, is never read for it.
    expect(server.calls).toContain("/api/sessions/s-done/repos/r1/diff");
    expect(server.calls).not.toContain("/api/sessions/s-done/repos/r2/diff");

    // Closed and opened again, the panel stays on the card's repository.
    const toggle = screen.getByRole("button", { name: en.shell.togglePanel });
    fireEvent.click(toggle);
    fireEvent.click(toggle);
    const scenerRadio = () =>
      within(
        screen.getByRole("radiogroup", { name: en.panel.repository }),
      ).getByRole("radio", { name: "scener" });
    expect(
      await screen.findByRole("radiogroup", { name: en.panel.repository }),
    ).toBeInTheDocument();
    expect(scenerRadio()).toHaveAttribute("aria-checked", "true");

    // A repository the next read still lacks ends the wait: the panel
    // shows its own pick, never "loading" for good.
    fireEvent.click(toggle);
    worktrees = [helpers, docs];
    const reads = server.calls.filter(
      (c) => c === "/api/sessions/s-done",
    ).length;
    fireEvent.click(screen.getByRole("button", { name: /3 files changed/ }));
    await waitFor(() =>
      expect(
        server.calls.filter((c) => c === "/api/sessions/s-done").length,
      ).toBeGreaterThan(reads),
    );
    await waitFor(() =>
      expect(
        within(
          screen.getByRole("radiogroup", { name: en.panel.repository }),
        ).getByRole("radio", { name: "helpers" }),
      ).toHaveAttribute("aria-checked", "true"),
    );
  });

  it("shows the session's latest plan from the header, enabled once there is one", async () => {
    const server: Server = {
      sessions: [summary({ status: "idle" })],
      projects: [project],
      calls: [],
    };
    serve(server);
    render(<App EventSource={FakeEventSource} />);
    await screen.findByRole("heading", { level: 2, name: summary({}).title });
    const planBtn = screen.getByRole("button", { name: en.shell.togglePlan });
    expect(planBtn).toBeDisabled();
    expect(planBtn).toHaveAttribute("title", en.shell.noPlan);

    const es = await doneStream();
    act(() => {
      es.open();
      [
        mk("turn.started", { messageId: "m" }, { seq: 1, turn: "t1" }),
        mk(
          "plan.proposed",
          { requestId: "p1", plan: "## First plan\n\nRead the code." },
          { seq: 2, turn: "t1" },
        ),
        mk(
          "plan.resolved",
          { requestId: "p1", decision: "approved", mode: "auto" },
          { seq: 3, turn: "t1" },
        ),
        mk(
          "turn.ended",
          { outcome: "completed", durationMs: 5 },
          { seq: 4, turn: "t1" },
        ),
      ].forEach((e) => es.emit("flow", e));
      es.caughtUp();
    });
    await batchWindow();
    expect(planBtn).toBeEnabled();
    expect(planBtn).toHaveAttribute("aria-pressed", "false");

    // The plan, decided, beside the timeline: no diff is read for it.
    fireEvent.click(planBtn);
    const panel = screen.getByRole("complementary", {
      name: en.panel.planLabel,
    });
    expect(planBtn).toHaveAttribute("aria-pressed", "true");
    expect(
      within(panel).getByRole("heading", { name: "First plan" }),
    ).toBeInTheDocument();
    expect(panel).toHaveTextContent(en.timeline.planApproved);
    expect(panel).toHaveTextContent("continues in Auto");
    expect(server.calls.some((c) => c.endsWith("/diff"))).toBe(false);

    // The diff toggle switches the panel's view, the plan's back.
    const diffBtn = screen.getByRole("button", { name: en.shell.togglePanel });
    fireEvent.click(diffBtn);
    expect(
      screen.queryByRole("complementary", { name: en.panel.planLabel }),
    ).toBeNull();
    expect(
      screen.getByRole("complementary", { name: en.panel.label }),
    ).toBeInTheDocument();
    expect(planBtn).toHaveAttribute("aria-pressed", "false");
    fireEvent.click(planBtn);
    expect(diffBtn).toHaveAttribute("aria-pressed", "false");

    // A new plan replaces the one shown, waiting.
    act(() => {
      [
        mk("turn.started", { messageId: "m2" }, { seq: 5, turn: "t2" }),
        mk(
          "plan.proposed",
          { requestId: "p2", plan: "## Second plan" },
          { seq: 6, turn: "t2" },
        ),
      ].forEach((e) => es.emit("flow", e));
    });
    await batchWindow();
    const next = screen.getByRole("complementary", {
      name: en.panel.planLabel,
    });
    expect(
      within(next).getByRole("heading", { name: "Second plan" }),
    ).toBeInTheDocument();
    expect(within(next).queryByText("First plan")).toBeNull();
    expect(next).toHaveTextContent(en.timeline.awaitingApproval);

    fireEvent.click(within(next).getByRole("button", { name: en.panel.close }));
    expect(
      screen.queryByRole("complementary", { name: en.panel.planLabel }),
    ).toBeNull();
    expect(planBtn).toHaveFocus();
  });

  it("offers the plan in the phone menu once the session has one", async () => {
    vi.stubGlobal("matchMedia", (q: string) => ({
      matches: [
        "(max-width: 420px)",
        "(max-width: 900px)",
        "(max-width: 1180px)",
      ].includes(q),
      addEventListener() {},
      removeEventListener() {},
    }));
    serve({ sessions: [summary({})], projects: [project], calls: [] });
    render(<App EventSource={FakeEventSource} />);
    await screen.findByRole("heading", {
      level: 2,
      name: "Persist the sidebar width",
    });
    const more = screen.getByRole("button", { name: en.shell.more });
    fireEvent.click(more);
    expect(
      screen.getByRole("menuitemcheckbox", { name: en.shell.planItem }),
    ).toBeDisabled();
    fireEvent.click(more);

    const es = await doneStream();
    act(() => {
      es.open();
      es.emit(
        "flow",
        mk(
          "plan.proposed",
          { requestId: "p1", plan: "## The plan" },
          { seq: 1, turn: "t1" },
        ),
      );
      es.caughtUp();
    });
    await batchWindow();
    fireEvent.click(more);
    const item = screen.getByRole("menuitemcheckbox", {
      name: en.shell.planItem,
    });
    expect(item).toBeEnabled();
    fireEvent.click(item);
    expect(
      screen.getByRole("complementary", { name: en.panel.planLabel }),
    ).toHaveTextContent("The plan");
    // Closed, the focus goes back to the menu's button.
    fireEvent.click(screen.getByRole("button", { name: en.panel.close }));
    expect(more).toHaveFocus();
  });

  it("groups as the profile says and reads it again on profile.updated", async () => {
    window.localStorage.clear();
    let grouping = "status";
    const server: Server = {
      sessions: [summary({})],
      projects: [project],
      calls: [],
      extra: (url, init) =>
        url === "/api/profile" && (init?.method ?? "GET") === "GET"
          ? new Response(
              JSON.stringify({
                gitName: "",
                gitEmail: "",
                language: "en",
                formatLocale: "en-CH",
                timeZone: "Europe/Zurich",
                sidebarGrouping: grouping,
                configSync: { state: "never" },
              }),
            )
          : undefined,
    };
    serve(server);
    render(<App EventSource={FakeEventSource} />);
    await screen.findByRole("heading", { level: 2, name: summary({}).title });
    const byProject = screen.getByRole("radio", {
      name: en.sidebar.groupByProject,
    });
    expect(byProject).toHaveAttribute("aria-checked", "false");
    // Another tab changed it: the frame carries no profile, so it is read.
    grouping = "project";
    act(() => {
      const app = FakeEventSource.forUrl("/api/events")[0];
      app.open();
      app.emit("app", { kind: "profile.updated" });
    });
    await waitFor(() =>
      expect(byProject).toHaveAttribute("aria-checked", "true"),
    );
    expect(
      screen.getByRole("region", { name: project.name }),
    ).toBeInTheDocument();
    expect(
      server.calls.filter((c) => c === "/api/profile").length,
    ).toBeGreaterThanOrEqual(2);
  });

  it("reads the connections again on connections.updated", async () => {
    let github: Record<string, string> = { state: "disconnected" };
    const server: Server = {
      sessions: [summary({})],
      projects: [project],
      calls: [],
      extra: (url) => {
        if (url === "/api/profile") {
          return new Response(
            JSON.stringify({
              gitName: "",
              gitEmail: "",
              language: "en",
              formatLocale: "en-CH",
              timeZone: "Europe/Zurich",
              sidebarGrouping: "status",
              configSync: { state: "never" },
            }),
          );
        }
        if (url === "/api/connections") {
          return new Response(
            JSON.stringify({
              github,
              claude: { signedIn: false },
              apiKeys: [],
            }),
          );
        }
        return undefined;
      },
    };
    serve(server);
    renderSignedIn();
    await screen.findByRole("heading", { level: 2, name: summary({}).title });
    fireEvent.click(screen.getByRole("button", { name: "Account: owner" }));
    await act(async () => {
      fireEvent.click(
        screen.getByRole("menuitem", { name: en.shell.settings }),
      );
    });
    const row = await screen.findByRole("group", { name: en.settings.github });
    expect(row).toHaveTextContent(en.settings.pillNotConnected);
    // Connected in another tab: the frame carries nothing, so it is read.
    github = { state: "connected", login: "octo-user" };
    act(() => {
      const app = FakeEventSource.forUrl("/api/events")[0];
      app.open();
      app.emit("app", { kind: "connections.updated" });
    });
    await waitFor(() => expect(row).toHaveTextContent("octo-user"));
  });

  it("remembers the rail and makes the sidebar a drawer on narrow screens", async () => {
    window.localStorage.clear();
    serve({
      sessions: [summary({}), summary({ id: "s2", title: "Second one" })],
      projects: [project],
      calls: [],
    });
    const { unmount } = render(<App EventSource={FakeEventSource} />);
    await screen.findByRole("heading", { level: 2, name: summary({}).title });
    fireEvent.click(screen.getByRole("button", { name: en.sidebar.collapse }));
    expect(
      screen.getByRole("navigation", { name: en.sidebar.railLabel }),
    ).toBeInTheDocument();
    expect(window.localStorage.getItem("flow.sidebar.rail")).toBe("1");
    unmount();

    // Narrow: the rail does not apply, the menu button opens the drawer.
    vi.stubGlobal("matchMedia", (q: string) => ({
      matches: q === "(max-width: 900px)" || q === "(max-width: 1180px)",
      addEventListener() {},
      removeEventListener() {},
    }));
    const raf = vi
      .spyOn(window, "requestAnimationFrame")
      .mockImplementation((fn) => {
        fn(0);
        return 0;
      });
    render(<App EventSource={FakeEventSource} />);
    await screen.findByRole("heading", { level: 2, name: summary({}).title });
    expect(
      screen.queryByRole("navigation", { name: en.sidebar.railLabel }),
    ).toBeNull();
    const menu = screen.getByRole("button", { name: en.shell.openSidebar });
    fireEvent.click(menu);
    const dialog = screen.getByRole("dialog", { name: en.sidebar.label });
    expect(menu).toHaveAttribute("aria-expanded", "true");
    fireEvent.keyDown(
      within(dialog).getByRole("button", { name: en.sidebar.closeSidebar }),
      { key: "Escape" },
    );
    expect(screen.queryByRole("dialog")).toBeNull();
    // The scrim closes it too; choosing a session closes it and shows it.
    fireEvent.click(menu);
    fireEvent.click(document.querySelector(".scrim") as Element);
    expect(screen.queryByRole("dialog")).toBeNull();
    fireEvent.click(menu);
    fireEvent.click(within(screen.getByRole("dialog")).getByText("Second one"));
    expect(screen.queryByRole("dialog")).toBeNull();
    expect(
      await screen.findByRole("heading", { level: 2, name: "Second one" }),
    ).toBeInTheDocument();
    raf.mockRestore();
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

  it("counts the sessions wanting attention in the title", async () => {
    serve({ sessions: two(), projects: [project], calls: [] });
    const { unmount } = render(<App EventSource={FakeEventSource} />);
    await screen.findByRole("heading", { level: 2, name: summary({}).title });
    await waitFor(() => expect(document.title).toBe("(2) Flow"));
    unmount();
    expect(document.title).toBe("Flow");
  });

  it("counts open network questions in the title and Needs you, the line focuses their banner", async () => {
    const asks = ["a", "b"].map((id) => ({
      id,
      host: `${id}.example`,
      port: 443,
      askedAt: "2026-11-26T13:00:00Z",
      expiresAt: "2099-01-01T00:00:00Z",
    }));
    serve({
      sessions: two(),
      projects: [project],
      calls: [],
      extra: (url) =>
        url === "/api/egress/asks"
          ? new Response(JSON.stringify(asks))
          : undefined,
    });
    render(<App EventSource={FakeEventSource} />);
    await waitFor(() => expect(document.title).toBe("(4) Flow"));
    const needs = screen.getByRole("region", { name: "Needs you" });
    expect(
      within(needs).getByRole("button", { name: /^Needs you/ }),
    ).toHaveTextContent("3");
    fireEvent.click(
      within(needs).getByRole("button", { name: "Network: 2 hosts waiting" }),
    );
    const banner = screen.getByRole("alert", { name: "Network questions" });
    await waitFor(() => expect(banner).toHaveFocus());
  });

  it("says the tab is in front", async () => {
    vi.spyOn(document, "hasFocus").mockReturnValue(true);
    const server: Server = { sessions: [], projects: [], calls: [] };
    serve(server);
    render(<App EventSource={FakeEventSource} />);
    await screen.findByText(en.shell.empty);
    expect(server.calls).toContain("/api/presence");
  });

  it("opens the session the address names, once, and drops it from the address", async () => {
    window.history.replaceState(null, "", "/?session=s2");
    serve({ sessions: two(), projects: [project], calls: [] });
    render(<App EventSource={FakeEventSource} />);
    expect(
      await screen.findByRole("heading", { level: 2, name: "Second one" }),
    ).toBeInTheDocument();
    await waitFor(() => expect(window.location.pathname).toBe("/session/s2"));
    expect(window.location.search).toBe("");
  });

  it("opens the page the address names", async () => {
    window.history.replaceState(null, "", "/?view=settings");
    serve({ sessions: two(), projects: [project], calls: [] });
    render(<App EventSource={FakeEventSource} />);
    expect(
      await screen.findByRole("heading", { level: 1, name: en.settings.title }),
    ).toBeInTheDocument();
  });

  it("opens a session archived from its row while its undo still runs", async () => {
    installPush();
    serve({ sessions: two(), projects: [project], calls: [] });
    render(<App EventSource={FakeEventSource} />);
    await screen.findByRole("heading", { level: 2, name: summary({}).title });
    const list = screen.getByRole("navigation", {
      name: en.sidebar.listLabel,
    });
    const wrap = within(list).getByRole("button", { name: /Third one/ })
      .parentElement as HTMLElement;
    fireEvent.click(
      within(wrap).getByRole("button", { name: en.sidebar.rowActions }),
    );
    await act(async () => {
      fireEvent.click(
        screen.getByRole("menuitem", { name: en.sidebar.archiveRow }),
      );
    });
    expect(
      within(list).queryByRole("button", { name: /Third one/ }),
    ).toBeNull();
    expect(screen.getByRole("button", { name: en.notify.undo })).toBeVisible();
    act(() => workerMessage({ type: "flow:navigate", url: "/?session=s3" }));
    expect(
      await screen.findByRole("heading", { level: 2, name: "Third one" }),
    ).toBeInTheDocument();
  });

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
  const first = summary({}).title;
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

  it("opens the page a reload names without the first session's view", async () => {
    open("/settings");
    await screen.findByRole("heading", { level: 1, name: en.settings.title });
    await act(async () => {});
    // The session under the page is mounted hidden, as under any page; it
    // never showed.
    expect(screen.queryByRole("heading", { level: 2, name: first })).toBeNull();
    expect(path()).toBe("/settings");
  });

  it("keeps a deep link through a failed first read and opens it later", async () => {
    window.history.replaceState(null, "", "/session/s2");
    const server: Server = {
      sessions: three(),
      projects: [project],
      calls: [],
      sessionsStatus: 503,
    };
    serve(server);
    render(<App EventSource={FakeEventSource} />);
    await waitFor(() => expect(server.calls).toContain("/api/sessions"));
    await act(async () => {});
    expect(path()).toBe("/session/s2");
    server.sessionsStatus = undefined;
    act(() => FakeEventSource.forUrl("/api/events")[0].open());
    await screen.findByRole("heading", { level: 2, name: "Second one" });
    expect(path()).toBe("/session/s2");
  });

  it("keeps / of the empty view as an entry Back can reach", async () => {
    const { server } = open("/", []);
    await screen.findByText(en.shell.empty);
    fireEvent.click(
      document.querySelector<HTMLElement>(".empty-start .empty-new")!,
    );
    await at("/new");
    const s = summary({ id: "s-new", title: "Brand new" });
    server.sessions = [s];
    act(() =>
      newSession.props!.onCreated(
        { summary: s, worktrees: [], dir: "/w", lastSeq: 0 },
        { messageId: "m1", text: "Hi", ts: "2026-11-26T12:50:00Z" },
      ),
    );
    await screen.findByRole("heading", { level: 2, name: "Brand new" });
    await at("/session/s-new");
    expect(await travel(-1)).toBe("/new");
    await screen.findByLabelText(en.composer.startPlaceholder);
    // Back onto "/": the session view, as a reload of "/" shows it, and the
    // address names its session.
    expect(await travel(-1)).toBe("/");
    await screen.findByRole("heading", { level: 2, name: "Brand new" });
    await at("/session/s-new");
  });

  it("replaces another spelling of the route", async () => {
    const { before } = open("/settings/");
    await screen.findByRole("heading", { level: 1, name: en.settings.title });
    await at("/settings");
    expect(window.history.length).toBe(before);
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

  describe("schedules", () => {
    const nightly = schedule({
      id: "sc1",
      name: "Nightly check",
      projectIds: [project.id],
    });
    // serveSchedules answers the list, and every schedule's runs with none.
    const serveSchedules = (sessions: SessionSummary[], list = [nightly]) =>
      serve({
        sessions,
        projects: [project],
        calls: [],
        extra: (url) =>
          url === "/api/schedules"
            ? new Response(JSON.stringify({ items: list }))
            : /^\/api\/schedules\/[^/]+\/runs/.test(url)
              ? new Response(JSON.stringify({ items: [] }))
              : undefined,
      });
    const entry = () =>
      within(
        screen.getByRole("navigation", { name: en.sidebar.listLabel }),
      ).getByRole("button", { name: new RegExp(`^${en.sidebar.schedules}`) });
    const listed = () =>
      screen.findByRole("list", { name: en.schedules.title });
    const own = () =>
      screen.findByRole("region", { name: "Runs of Nightly check" });

    it("names the list and a schedule's own page; Back and Forward follow", async () => {
      window.history.replaceState(null, "", "/session/s2");
      serveSchedules(three());
      render(<App EventSource={FakeEventSource} />);
      await screen.findByRole("heading", { level: 2, name: "Second one" });
      expect(entry()).not.toHaveAttribute("aria-current");
      fireEvent.click(entry());
      await at("/schedules");
      expect(entry()).toHaveAttribute("aria-current", "page");
      fireEvent.click(
        within(await listed()).getByRole("button", { name: /Daily at 06:12/ }),
      );
      await own();
      await at("/schedules/sc1");
      expect(entry()).toHaveAttribute("aria-current", "page");

      await travel(-1);
      await listed();
      expect(path()).toBe("/schedules");
      await travel(1);
      await own();
      expect(path()).toBe("/schedules/sc1");
      // The page's own way back to the list is a step forward.
      fireEvent.click(
        within(screen.getByRole("main")).getByRole("button", {
          name: en.schedules.back,
        }),
      );
      await listed();
      await at("/schedules");
      await travel(-1);
      await own();
      await travel(-1);
      await listed();
      await travel(-1);
      await screen.findByRole("heading", { level: 2, name: "Second one" });
      expect(path()).toBe("/session/s2");
      expect(entry()).not.toHaveAttribute("aria-current");
    });

    it.each([
      ["/schedules", listed],
      ["/schedules/sc1", own],
    ])("opens %s on a reload", async (address, find) => {
      window.history.replaceState(null, "", address);
      serveSchedules(three());
      const before = window.history.length;
      render(<App EventSource={FakeEventSource} />);
      await find();
      await act(async () => {});
      expect(path()).toBe(address);
      expect(window.history.length).toBe(before);
    });

    it("counts on the sidebar entry what the schedules left to look at", async () => {
      const mine = (id: string, title: string, unseen: boolean) =>
        summary({ id, title, status: "done", unseen, scheduleId: "sc1" });
      serveSchedules([
        summary({}),
        mine("r1", "Run one", true),
        mine("r2", "Run two", false),
        // Its schedule is deleted: not counted, not marked.
        summary({
          id: "r3",
          title: "Orphan run",
          status: "done",
          unseen: true,
          scheduleId: "gone",
        }),
      ]);
      render(<App EventSource={FakeEventSource} />);
      await waitFor(() => expect(entry()).toHaveTextContent("1"));
      expect(entry()).toHaveAccessibleName(
        `${en.sidebar.schedules} 1 schedule run to look at`,
      );
      const mark = (name: RegExp) =>
        within(row(name)).queryByRole("img", {
          name: en.sidebar.fromSchedule,
        });
      expect(mark(/Run one/)).toBeInTheDocument();
      expect(mark(/Run two/)).toBeInTheDocument();
      expect(mark(/Orphan run/)).toBeNull();
      expect(mark(new RegExp(summary({}).title))).toBeNull();

      // A run failed before it had a session: the schedule says so.
      const app = FakeEventSource.forUrl("/api/events")[0];
      act(() =>
        app.emit("app", {
          kind: "schedule.updated",
          scheduleId: "sc1",
          schedule: { ...nightly, unacknowledged: 2 },
        }),
      );
      expect(entry()).toHaveTextContent("3");
      expect(entry()).toHaveAccessibleName(
        `${en.sidebar.schedules} 3 schedule runs to look at`,
      );
      // Another unseen session of it.
      act(() =>
        app.emit("app", {
          kind: "session.updated",
          sessionId: "r2",
          session: mine("r2", "Run two", true),
        }),
      );
      expect(entry()).toHaveTextContent("4");
      // The schedule goes: its sessions stay, unmarked and uncounted.
      act(() =>
        app.emit("app", { kind: "schedule.removed", scheduleId: "sc1" }),
      );
      expect(entry()).toHaveAccessibleName(en.sidebar.schedules);
      expect(entry().querySelector(".nav-count")).toBeNull();
      expect(mark(/Run one/)).toBeNull();
    });
  });

  it.each([
    [
      "/settings",
      () => screen.findByRole("heading", { level: 1, name: en.settings.title }),
    ],
    [
      "/projects",
      () => screen.findByRole("heading", { level: 1, name: en.projects.title }),
    ],
    [
      "/archived",
      () =>
        screen.findByRole("heading", {
          level: 1,
          name: en.projects.archivedTitle,
        }),
    ],
    [
      "/logs",
      () => screen.findByRole("heading", { level: 1, name: en.logs.title }),
    ],
    ["/new", () => screen.findByLabelText(en.composer.startPlaceholder)],
  ])("opens %s on a reload", async (address, find) => {
    const { before } = open(address);
    await find();
    await act(async () => {});
    expect(path()).toBe(address);
    expect(window.history.length).toBe(before);
  });

  it("names the first session for /, without a new entry", async () => {
    const { before } = open("/");
    await screen.findByRole("heading", { level: 2, name: first });
    await at("/session/s-done");
    expect(window.history.length).toBe(before);
  });

  it("replaces an unknown session with the first one", async () => {
    const { before, server } = open("/session/gone");
    await screen.findByRole("heading", { level: 2, name: first });
    await at("/session/s-done");
    expect(window.history.length).toBe(before);
    // The lists just read are the answer: no second read for it.
    expect(server.calls.filter((c) => c === "/api/sessions")).toHaveLength(1);
  });

  it("leaves / alone without sessions", async () => {
    const { before } = open("/", []);
    await screen.findByText(en.shell.empty);
    await act(async () => {});
    expect(path()).toBe("/");
    expect(window.history.length).toBe(before);
  });

  it("adds no entry for a preview's ask", async () => {
    const { before } = open("/?preview=preview-ffffffffffff-5173");
    await screen.findByRole("heading", { level: 2, name: first });
    await at("/session/s-done");
    expect(window.history.length).toBe(before);
  });

  it("stays on the view when Back leads to a session archived meanwhile", async () => {
    const { server } = open("/session/s2");
    await screen.findByRole("heading", { level: 2, name: "Second one" });
    fireEvent.click(row(/Third one/));
    await at("/session/s3");
    server.sessions = server.sessions.filter((s) => s.id !== "s2");
    const app = FakeEventSource.forUrl("/api/events")[0];
    act(() => app.emit("app", { kind: "session.removed", sessionId: "s2" }));
    const reads = () => server.calls.filter((c) => c === "/api/sessions");
    const before = reads().length;
    await travel(-1);
    // Back lands on s2's address; the lists are read again, without it.
    await waitFor(() => expect(reads()).toHaveLength(before + 1));
    await at("/session/s3");
    expect(
      screen.getByRole("heading", { level: 2, name: "Third one" }),
    ).toBeVisible();
  });

  it("lets a click win over a Back target still waiting for its session", async () => {
    let answer: (r: Response) => void = () => undefined;
    let loads = 0;
    window.history.replaceState(null, "", "/session/s2");
    serve({
      sessions: three(),
      projects: [project],
      calls: [],
      // The second read of the lists (for s9) answers when the test says.
      extra: (url) =>
        url === "/api/sessions" && ++loads === 2
          ? new Promise<Response>((resolve) => (answer = resolve))
          : undefined,
    });
    render(<App EventSource={FakeEventSource} />);
    await screen.findByRole("heading", { level: 2, name: "Second one" });
    act(() => {
      window.history.pushState(null, "", "/session/s9");
      window.dispatchEvent(new PopStateEvent("popstate"));
    });
    await waitFor(() => expect(loads).toBe(2));
    expect(path()).toBe("/session/s9");
    fireEvent.click(row(/Third one/));
    await screen.findByRole("heading", { level: 2, name: "Third one" });
    await at("/session/s3");
    const s9 = summary({ id: "s9", title: "Ninth one" });
    await act(async () =>
      answer(new Response(JSON.stringify({ items: [...three(), s9] }))),
    );
    await screen.findByText("Ninth one");
    expect(
      screen.getByRole("heading", { level: 2, name: "Third one" }),
    ).toBeVisible();
    expect(path()).toBe("/session/s3");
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
    const app = () => FakeEventSource.forUrl("/api/events")[0];
    const gone = (server: Server, id: string) => {
      server.sessions = server.sessions.filter((s) => s.id !== id);
      act(() => app().emit("app", { kind: "session.removed", sessionId: id }));
    };

    it("opens the preview address in a child's report through the child", async () => {
      const { server } = open(main, family());
      const tab = { opener: {}, location: { href: "" }, close: vi.fn() };
      vi.stubGlobal(
        "open",
        vi.fn(() => tab),
      );
      await shows("Lead");
      const url = `/api/sessions/${LEAD}/events`;
      await waitFor(() =>
        expect(FakeEventSource.forUrl(url)).not.toHaveLength(0),
      );
      const es = FakeEventSource.forUrl(url)[0];
      const address = `https://preview-${shortId(KID)}-5173.example.com/app`;
      act(() => {
        es.open();
        es.emit(
          "flow",
          mk(
            "message.user",
            {
              messageId: "m1",
              text: `Runs at ${address}`,
              origin: "child_report",
            },
            { seq: 1 },
          ),
        );
        es.caughtUp();
      });
      fireEvent.click(await screen.findByRole("link", { name: address }));
      await waitFor(() =>
        expect(server.calls).toContain(
          `/api/sessions/${KID}/previews/5173/ticket?to=%2Fapp`,
        ),
      );
    });

    it("goes main, child, main under one address, without a history entry", async () => {
      open(main, family());
      await shows("Lead");
      const before = window.history.length;
      await openKid();
      expect(path()).toBe(main);
      expect(screen.queryByRole("textbox")).toBeNull();
      fireEvent.click(screen.getByTitle("Open Lead"));
      await shows("Lead");
      expect(path()).toBe(main);
      expect(window.history.length).toBe(before);
    });

    it.each([
      ["a path", `/session/${KID}`],
      ["an older link", `/?session=${KID}`],
      ["a preview's ask", "/?preview=preview-KID-5173"],
    ])("opens the main session for %s naming the child", async (_, address) => {
      const { before } = open(
        address.replace("-KID-", `-${shortId(KID)}-`),
        family(),
      );
      await shows("Lead");
      await at(main);
      expect(window.history.length).toBe(before);
      // The child never showed on the way.
      expect(
        FakeEventSource.forUrl(`/api/sessions/${KID}/events`),
      ).toHaveLength(0);
    });

    it("opens the main session for a notification naming the child", async () => {
      installPush();
      open("/session/s2", family());
      await shows("Second one");
      act(() =>
        workerMessage({ type: "flow:navigate", url: `/session/${KID}` }),
      );
      await shows("Lead");
      await at(main);
      delete (navigator as { serviceWorker?: unknown }).serviceWorker;
    });

    it("goes Back from another session to the main session", async () => {
      open(main, family());
      await shows("Lead");
      await openKid();
      fireEvent.click(row(/Second one/));
      await shows("Second one");
      await at("/session/s2");
      await travel(-1);
      await shows("Lead");
      expect(path()).toBe(main);
    });

    it("corrects the child's address when its main session shows already", async () => {
      open(main, family());
      await shows("Lead");
      act(() => {
        window.history.pushState(null, "", `/session/${KID}`);
        window.dispatchEvent(new PopStateEvent("popstate"));
      });
      await at(main);
      await shows("Lead");
    });

    it("shows the main session once the child is gone", async () => {
      const { server } = open(main, family());
      await shows("Lead");
      await openKid();
      gone(server, KID);
      await shows("Lead");
      expect(path()).toBe(main);
    });

    it("opens New session once the main session of the child shown is gone", async () => {
      const { server } = open(main, family());
      await shows("Lead");
      await openKid();
      gone(server, LEAD);
      expect(
        await screen.findByLabelText(en.composer.startPlaceholder),
      ).toBeVisible();
    });

    it("shows the main session first when it is archived while its child shows", async () => {
      open(main, [lead(), kid({ status: "done" }), other()]);
      await shows("Lead");
      fireEvent.click(
        screen.getByRole("button", { name: en.sidebar.showChildren }),
      );
      fireEvent.click(row(/^Kid/));
      await shows("Kid");
      const wrap = row(/Lead/).parentElement as HTMLElement;
      fireEvent.click(
        within(wrap).getByRole("button", { name: en.sidebar.rowActions }),
      );
      await act(async () => {
        fireEvent.click(
          screen.getByRole("menuitem", { name: en.sidebar.archiveRow }),
        );
      });
      await shows("Lead");
      expect(
        screen.getByRole("button", { name: en.notify.undo }),
      ).toBeVisible();
    });

    it("keeps a group open over an archive undone", async () => {
      open(main, family());
      await shows("Lead");
      fireEvent.click(
        screen.getByRole("button", { name: en.sidebar.showChildren }),
      );
      const wrap = row(/Lead/).parentElement as HTMLElement;
      fireEvent.click(
        within(wrap).getByRole("button", { name: en.sidebar.rowActions }),
      );
      await act(async () => {
        fireEvent.click(
          screen.getByRole("menuitem", { name: en.sidebar.archiveRow }),
        );
      });
      const list = screen.getByRole("navigation", {
        name: en.sidebar.listLabel,
      });
      expect(within(list).queryByRole("button", { name: /^Kid/ })).toBeNull();
      fireEvent.click(screen.getByRole("button", { name: en.notify.undo }));
      expect(row(/^Kid/)).toBeInTheDocument();
    });

    it("counts no child among a project's open sessions", async () => {
      serve({
        sessions: [lead(), kid()],
        projects: [project],
        calls: [],
        extra: (url, init) =>
          init?.method === "DELETE" && url === "/api/projects/p1"
            ? new Response(JSON.stringify({ code: "project_has_sessions" }), {
                status: 409,
              })
            : undefined,
      });
      renderSignedIn();
      await shows("Lead");
      openPage(en.shell.projects);
      const card = screen.getByRole("article", { name: "scener" });
      fireEvent.click(
        within(card).getByRole("button", { name: en.projects.delete }),
      );
      fireEvent.click(
        within(card).getByRole("button", {
          name: en.projects.confirmDeleteAction,
        }),
      );
      await waitFor(() =>
        expect(notice(en.projects.openSessions_one)).toBeInTheDocument(),
      );
    });

    it("never shows a child whose main session is not listed", async () => {
      open(`/session/${KID}`, [kid(), other()]);
      await shows("Second one");
      await at("/session/s2");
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

  it("loads a failure that came while elsewhere once the session opens", async () => {
    let open!: () => void;
    const { server } = images({
      createGate: new Promise<void>((r) => (open = r)),
      upload: () =>
        new Response(JSON.stringify({ code: "sandbox_unavailable" }), {
          status: 503,
        }),
    });
    await start();
    await waitFor(() => expect(server.calls).toContain("POST /api/sessions"));
    const list = () =>
      within(screen.getByRole("navigation", { name: en.sidebar.listLabel }));
    fireEvent.click(
      list().getByRole("button", { name: /Persist the sidebar width/ }),
    );
    await act(async () => open());
    await waitFor(() =>
      expect(
        server.calls.filter((c) => c.includes("/attachments/")),
      ).toHaveLength(1),
    );
    fireEvent.click(await list().findByRole("button", { name: /Image probe/ }));
    await waitFor(() => expect(composerBox()).toHaveValue("What is this?"));
    expect(stripNames()).toEqual(["a.png", "b.png"]);
    expect(bubbles()).toHaveLength(0);

    // Loaded once: back and forth shows an empty box.
    fireEvent.click(
      list().getByRole("button", { name: /Persist the sidebar width/ }),
    );
    fireEvent.click(list().getByRole("button", { name: /Image probe/ }));
    await waitFor(() =>
      expect(
        screen.getByRole("heading", { level: 2, name: "Image probe" }),
      ).toBeInTheDocument(),
    );
    expect(composerBox()).toHaveValue("");
    expect(stripNames()).toEqual([]);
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
        { id: ia, name: "a.png", blob: png("a.png") },
        { id: ib, name: "b.png", blob: png("b.png") },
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
