import {
  act,
  fireEvent,
  render,
  screen,
  waitFor,
  within,
} from "@testing-library/react";

import type {
  AgentCatalog,
  DeployTargets,
  EgressRule,
  FlakyTest,
  McpServer,
  Project,
  ProjectSetup,
  Sandbox,
} from "../api/types.gen";
import { resetCatalog } from "../composer/catalog";
import { POLL_MS, REREAD_MS } from "../deploy/useDeploys";
import { resources } from "../i18n/resources";
import { Notifications, resetNotices } from "../notify";
import { deployTarget } from "../test/deploys";
import type { Answer } from "../sidebar/useSessions";
import { ProjectsPage } from "./ProjectsPage";

const en = resources.en.projects;

function project(over: Partial<Project> = {}, setup?: ProjectSetup): Project {
  return {
    id: "p1",
    name: "apps",
    repos: [
      { id: "r1", fullName: "trick77/toolkit", defaultBranch: "master" },
      { id: "r2", fullName: "trick77/ship", defaultBranch: "master" },
    ],
    setup: setup ?? {
      state: "done",
      repos: [
        { repo: "trick77/toolkit", state: "done" },
        { repo: "trick77/ship", state: "none" },
      ],
    },
    createdAt: "2026-11-26T10:00:00Z",
    defaultModel: "",
    mcpServerIds: [],
    ...over,
  };
}

interface Call {
  method: string;
  url: string;
  body?: unknown;
}

// The agent catalog the default model is picked from.
const catalog: AgentCatalog = {
  modes: ["plan", "auto"],
  providers: [
    {
      provider: "claude",
      available: true,
      capabilities: {
        taskStop: true,
        taskStopInTurn: true,
        autoAsks: true,
        planApproval: true,
        steer: true,
      },
      models: [
        { id: "opus", label: "Opus" },
        { id: "sonnet", label: "Sonnet" },
      ],
    },
  ],
};

const json = (status: number, body?: unknown) =>
  new Response(body === undefined ? null : JSON.stringify(body), { status });

// flakyTests is every row's flaky-test answer; afterEach empties it.
let flakyTests: FlakyTest[] = [];

// mcpServers is the page's central MCP server list; afterEach empties it.
let mcpServers: McpServer[] = [];

// deploys is what runs on the deploy servers; afterEach empties it.
let deploys: DeployTargets = { targets: [], failed: [] };

// serve answers the agent catalog, the network rules (the delete dialog's
// line), the flaky tests and the MCP servers, then each other call with the next queued
// response, or holds it open until the test answers it when hold is given.
// None of these loads is counted among the calls.
function serve(
  answers: Response[],
  egressRules: EgressRule[] = [],
  hold?: ((r: Response) => void)[],
) {
  const calls: Call[] = [];
  const fetchMock = vi.fn(
    async (input: RequestInfo | URL, init?: RequestInit) => {
      const method = init?.method ?? "GET";
      if (method === "GET" && String(input) === "/api/agents") {
        return json(200, catalog);
      }
      if (method === "GET" && String(input) === "/api/egress/rules") {
        return json(200, egressRules);
      }
      if (method === "GET" && String(input).endsWith("/flaky-tests")) {
        return json(200, flakyTests);
      }
      if (method === "GET" && String(input) === "/api/deploy/targets") {
        return json(200, deploys);
      }
      if (method === "GET" && String(input) === "/api/mcp/servers") {
        return json(200, { servers: mcpServers });
      }
      calls.push({
        method,
        url: String(input),
        body: init?.body ? JSON.parse(String(init.body)) : undefined,
      });
      if (hold) return new Promise<Response>((resolve) => hold.push(resolve));
      const next = answers.shift();
      if (!next) throw new Error("no answer queued for " + String(input));
      return next;
    },
  );
  vi.stubGlobal("fetch", fetchMock);
  return calls;
}

// GitHub cannot be connected: the editors add by name only.
const noGitHub = () =>
  json(200, {
    github: { state: "disconnected", available: false },
    apiKeys: [],
  });

// A failed setup in the toolkit repository.
const failedSetup: ProjectSetup = {
  state: "failed",
  repos: [
    { repo: "trick77/toolkit", state: "failed" },
    { repo: "trick77/ship", state: "done" },
  ],
};

// edit opens a row's settings.
const edit = (name = "apps") =>
  fireEvent.click(screen.getByRole("button", { name: `Edit ${name}` }));

function renderPage(projects: Project[], sandbox?: Sandbox) {
  const events: Answer[] = [];
  const onBack = vi.fn();
  const view = render(
    <ProjectsPage
      projects={projects}
      loaded
      error={null}
      onEvent={(e) => events.push(e)}
      sandbox={sandbox}
      onBack={onBack}
    />,
  );
  return { events, onBack, view };
}

beforeEach(() => {
  resetCatalog();
  serve([]);
  // An action's failure is told in the notices.
  render(<Notifications />);
});

afterEach(() => {
  vi.unstubAllGlobals();
  flakyTests = [];
  mcpServers = [];
  deploys = { targets: [], failed: [] };
  act(() => resetNotices());
});

describe("ProjectsPage", () => {
  it("counts a project's flaky tests and lists them on demand", async () => {
    flakyTests = [
      {
        repo: "trick77/toolkit",
        step: "go test",
        scope: "github.com/trick77/toolkit/mcpserver",
        name: "TestServe/slow_client",
        red: 3,
        runs: 41,
        lastRedAt: "2026-12-11T14:05:00Z",
        greenSinceLastRed: 0,
      },
      {
        repo: "trick77/ship",
        step: "ui test",
        scope: "src/a.test.ts",
        red: 2,
        runs: 9,
        lastRedAt: "2026-12-10T09:00:00Z",
        greenSinceLastRed: 7,
      },
    ];
    renderPage([project()]);
    const apps = screen.getByRole("article", { name: "apps" });
    const toggle = await within(apps).findByRole("button", {
      name: "Flaky tests of apps",
    });
    expect(toggle).toHaveTextContent("2 tests");
    expect(toggle).toHaveAttribute("aria-expanded", "false");
    fireEvent.click(toggle);
    const list = within(apps).getByRole("list", {
      name: "Flaky tests of apps",
    });
    const items = within(list).getAllByRole("listitem");
    expect(items).toHaveLength(2);
    expect(items[0]).toHaveTextContent("TestServe/slow_client");
    expect(items[0]).toHaveTextContent("Red in 3 of 41 runs");
    expect(items[0]).toHaveTextContent("Last red 11.12.2026");
    // Two repositories: each test says which.
    expect(items[0]).toHaveTextContent("trick77/toolkit · mcpserver · go test");
    expect(items[1]).toHaveTextContent(en.flakyWhole);
    fireEvent.click(toggle);
    expect(
      within(apps).queryByRole("list", { name: "Flaky tests of apps" }),
    ).toBeNull();
  });

  describe("deploy targets", () => {
    beforeEach(() => {
      vi.useFakeTimers();
    });
    afterEach(() => {
      vi.useRealTimers();
    });
    const pass = (ms: number) =>
      act(async () => {
        await vi.advanceTimersByTimeAsync(ms);
      });
    const behind = (projectId: string, service = "app") =>
      deployTarget({ projectId }, { service });
    const calm = (
      projectId: string,
      service = "app",
      runs: Partial<DeployTargets["targets"][number]["target"]> = {},
    ) =>
      deployTarget(
        { projectId, behind: false },
        { service, version: "0.3.92", ...runs },
      );
    const row = (name: string) => within(screen.getByRole("article", { name }));
    const chevron = (name: string) =>
      row(name).getByRole("button", { name: `Deploy targets of ${name}` });
    const isOpen = (name: string) => {
      const shown = row(name).queryByRole("table") !== null;
      expect(chevron(name)).toHaveAttribute("aria-expanded", String(shown));
      return shown;
    };
    const services = (name: string) =>
      row(name)
        .getAllByRole("row")
        .slice(1)
        .map((r) => within(r).getAllByRole("cell")[1].textContent);

    it("says in a closed row's head what is to deploy, a failed deploy first", async () => {
      deploys = {
        targets: [calm("p1", "db"), behind("p1", "api"), behind("p1")],
        failed: [],
      };
      serve([json(409, { code: "conflict" })]);
      renderPage([project(), project({ id: "p3", name: "quiet" })]);
      await pass(0);
      expect(row("apps").getByText("2 to deploy")).toHaveClass("dep-ink-sun");
      expect(row("quiet").getByText("–")).toBeInTheDocument();
      expect(
        row("quiet").queryByRole("button", { name: /targets/ }),
      ).toBeNull();
      fireEvent.click(
        row("apps").getByRole("button", { name: /noergler\/app on ark/ }),
      );
      await pass(0);
      fireEvent.click(chevron("apps"));
      expect(isOpen("apps")).toBe(false);
      expect(row("apps").getByText("1 deploy failed, 1 to deploy")).toHaveClass(
        "dep-ink-err",
      );
      const dots = row("apps").getAllByRole("img");
      expect(
        dots.map((d) => [d.className, d.getAttribute("aria-label")]),
      ).toEqual([
        ["dep-dot dep-err", "noergler/app on ark: Deploy 0.3.92 failed"],
        [
          "dep-dot dep-sun",
          "noergler/api on ark: Released 0.3.92, not deployed",
        ],
        ["dep-dot dep-ok", "noergler/db on ark: Healthy"],
      ]);
    });

    it("opens the rows that need the owner, and closes none after the deploy", async () => {
      deploys = {
        targets: [
          behind("p1"),
          calm("p2", "app", { lastDeploy: { id: "r9", state: "pulling" } }),
          calm("p3"),
          calm("p4", "app", { state: "exited" }),
        ],
        failed: [],
      };
      const calls = serve([
        json(202, { id: "r1", state: "queued", ended: false }),
      ]);
      renderPage([
        project(),
        project({ id: "p2", name: "going" }),
        project({ id: "p3", name: "calm" }),
        project({ id: "p4", name: "down" }),
      ]);
      await pass(0);
      expect(["apps", "going", "calm", "down"].map(isOpen)).toEqual([
        true,
        true,
        false,
        false,
      ]);
      expect(row("down").getByText("1 not running")).toBeInTheDocument();
      fireEvent.click(
        row("apps").getByRole("button", { name: /^Deploy 0\.3\.92/ }),
      );
      await pass(0);
      expect(calls).toMatchObject([
        { method: "POST", url: "/api/projects/p1/deploy" },
      ]);
      expect(row("apps").getByText("1 deploying")).toBeInTheDocument();
      // Through elsewhere: the next read brings what runs now.
      deploys = { targets: [calm("p1")], failed: [] };
      serve([]);
      const over = json(200, { id: "r1", state: "done", ended: true });
      const routed = fetch;
      vi.stubGlobal("fetch", (url: string, init?: RequestInit) =>
        url.includes("/runs/")
          ? Promise.resolve(over.clone())
          : routed(url, init),
      );
      await pass(POLL_MS);
      expect(row("apps").getByText("1 on ark, 0.3.92")).toBeInTheDocument();
      expect(isOpen("apps")).toBe(true);
    });

    it("opens a calm row once a deploy comes up, not one the owner closed", async () => {
      deploys = { targets: [calm("p1"), behind("p2")], failed: [] };
      renderPage([project(), project({ id: "p2", name: "tools" })]);
      await pass(0);
      expect(isOpen("apps")).toBe(false);
      fireEvent.click(chevron("tools"));
      expect(isOpen("tools")).toBe(false);
      deploys = { targets: [behind("p1"), behind("p2")], failed: [] };
      await pass(REREAD_MS);
      expect(isOpen("apps")).toBe(true);
      expect(isOpen("tools")).toBe(false);
    });

    it("opens no row for a deploy only an earlier visit had read", async () => {
      deploys = { targets: [behind("p1")], failed: [] };
      const { view } = renderPage([project()]);
      await pass(0);
      expect(isOpen("apps")).toBe(true);
      view.unmount();
      // Deployed elsewhere since.
      deploys = { targets: [calm("p1")], failed: [] };
      renderPage([project()]);
      expect(row("apps").getByText("1 to deploy")).toBeInTheDocument();
      await pass(0);
      expect(row("apps").getByText("1 on ark, 0.3.92")).toBeInTheDocument();
      expect(isOpen("apps")).toBe(false);
    });

    it("keeps a row closed whose release the agent would not deploy", async () => {
      const no = { deployable: false, reason: "outside_stacks" };
      deploys = { targets: [deployTarget({}, no)], failed: [] };
      renderPage([project()]);
      await pass(0);
      expect(row("apps").getByText("1 cannot be deployed")).toHaveClass(
        "dep-ink-sun",
      );
      expect(isOpen("apps")).toBe(false);
    });

    it("keeps the open settings on a click on the head, the chevron off over a form or a question", async () => {
      deploys = { targets: [calm("p1")], failed: [] };
      serve([noGitHub()]);
      renderPage([project()]);
      await pass(0);
      const click = (name: string) =>
        fireEvent.click(row("apps").getByRole("button", { name }));
      const head = () =>
        fireEvent.click(row("apps").getByRole("heading", { name: "apps" }));
      click("Edit apps");
      click("Edit the repositories of apps");
      await pass(0);
      fireEvent.change(row("apps").getByLabelText(en.byName), {
        target: { value: "cli/cli" },
      });
      head();
      expect(row("apps").getByLabelText(en.byName)).toHaveValue("cli/cli");
      expect(chevron("apps")).toBeDisabled();
      click(en.reposDone);
      expect(chevron("apps")).toBeEnabled();
      click(en.delete);
      expect(chevron("apps")).toBeDisabled();
      click(en.cancel);
      fireEvent.click(chevron("apps"));
      expect(isOpen("apps")).toBe(true);
    });

    it("opens and closes the targets by the chevron or the head, not by its other buttons", async () => {
      flakyTests = [
        {
          repo: "trick77/ship",
          step: "ui test",
          scope: "src/a.test.ts",
          red: 2,
          runs: 9,
          lastRedAt: "2026-12-10T09:00:00Z",
          greenSinceLastRed: 7,
        },
      ];
      deploys = { targets: [calm("p1")], failed: [] };
      renderPage([project()]);
      await pass(0);
      const others = () => {
        for (const name of [
          "Edit apps",
          "Done editing apps",
          "Flaky tests of apps",
        ])
          fireEvent.click(row("apps").getByRole("button", { name }));
      };
      others();
      expect(isOpen("apps")).toBe(false);
      fireEvent.click(chevron("apps"));
      expect(isOpen("apps")).toBe(true);
      others();
      expect(isOpen("apps")).toBe(true);
      fireEvent.click(chevron("apps"));
      expect(isOpen("apps")).toBe(false);
      fireEvent.click(row("apps").getByRole("heading"));
      expect(isOpen("apps")).toBe(true);
    });

    it("keeps the targets' order while one is deployed", async () => {
      deploys = {
        targets: [calm("p1", "db"), behind("p1", "api"), behind("p1", "app")],
        failed: [],
      };
      serve([json(202, { id: "r1", state: "queued", ended: false })]);
      renderPage([project()]);
      await pass(0);
      const order = ["noergler/db", "noergler/api", "noergler/app"];
      expect(services("apps")).toEqual(order);
      fireEvent.click(
        row("apps").getByRole("button", { name: /noergler\/api on ark/ }),
      );
      await pass(0);
      expect(row("apps").getByText("Deploying 0.3.92")).toBeInTheDocument();
      expect(services("apps")).toEqual(order);
    });
  });

  it("says when a project has no flaky tests", async () => {
    renderPage([project()]);
    const apps = screen.getByRole("article", { name: "apps" });
    expect(await within(apps).findByText(en.flakyNone)).toBeInTheDocument();
    expect(
      within(apps).queryByRole("button", { name: "Flaky tests of apps" }),
    ).toBeNull();
  });

  it("says how a project stands", () => {
    render(
      <ProjectsPage
        projects={[project({ repos: project().repos.slice(0, 1) })]}
        openSessions={{ p1: 3 }}
        lastActivity={{ p1: "2026-12-20T10:00:00Z" }}
        loaded
        error={null}
        onEvent={() => {}}
      />,
    );
    const apps = within(screen.getByRole("article", { name: "apps" }));
    expect(apps.getByText("trick77/toolkit")).toBeInTheDocument();
    expect(apps.getByText(en.openCount).nextSibling).toHaveTextContent("3");
    expect(
      apps.getByText(en.lastActivity).nextSibling?.firstChild,
    ).toHaveAttribute("datetime", "2026-12-20T10:00:00Z");
  });

  it("lists projects with their repositories", () => {
    const { onBack } = renderPage([project()]);
    expect(screen.getByRole("heading", { name: en.title })).toBeInTheDocument();
    const apps = screen.getByRole("article", { name: "apps" });
    expect(within(apps).getByText("2 repositories")).toBeInTheDocument();
    // The settings are behind Edit.
    expect(within(apps).queryByText("trick77/toolkit")).toBeNull();
    expect(within(apps).queryByRole("button", { name: en.delete })).toBeNull();
    edit();
    expect(within(apps).getByText("trick77/toolkit")).toBeInTheDocument();
    // A done setup says nothing.
    expect(within(apps).queryByRole("status")).toBeNull();
    fireEvent.click(
      screen.getByRole("button", { name: resources.en.shell.backToSession }),
    );
    expect(onBack).toHaveBeenCalled();
  });

  describe("order", () => {
    const named = (
      id: string,
      name: string,
      createdAt: string,
      scratch = false,
    ) =>
      project({
        id,
        name,
        createdAt,
        ...(scratch ? { kind: "scratch" as const, repos: [] } : {}),
      });
    const cards = () =>
      screen.getAllByRole("article").map((a) => a.getAttribute("aria-label"));

    it("orders the projects by name, case and creation aside, numbers by value", () => {
      renderPage([
        named("p1", "zeta", "2026-01-01T00:00:00Z"),
        named("p2", "Beta", "2026-01-02T00:00:00Z"),
        named("p3", "alpha", "2026-01-03T00:00:00Z"),
        named("p4", "app 10", "2026-01-04T00:00:00Z"),
        named("p5", "app 2", "2026-01-05T00:00:00Z"),
      ]);
      expect(cards()).toEqual(["alpha", "app 2", "app 10", "Beta", "zeta"]);
      expect(screen.queryByRole("separator")).toBeNull();
    });

    it("puts the scratch projects below a divider, newest first", () => {
      renderPage([
        named("s1", "a-scratch", "2026-01-01T00:00:00Z", true),
        named("p1", "zeta", "2026-01-02T00:00:00Z"),
        named("s2", "z-scratch", "2026-01-03T00:00:00Z", true),
        named("p2", "beta", "2026-01-04T00:00:00Z"),
      ]);
      expect(cards()).toEqual(["beta", "zeta", "z-scratch", "a-scratch"]);
      expect(screen.getAllByRole("separator")).toHaveLength(1);
    });

    it("draws no divider with scratch projects alone", () => {
      renderPage([named("s1", "scratch", "2026-01-01T00:00:00Z", true)]);
      expect(screen.queryByRole("separator")).toBeNull();
    });

    it("moves a scratch project given a repository among the projects by name, its editor kept open", async () => {
      serve([noGitHub()]);
      const scratch = named("s1", "beta", "2026-01-03T00:00:00Z", true);
      const { view } = renderPage([
        named("p1", "alpha", "2026-01-01T00:00:00Z"),
        named("p2", "gamma", "2026-01-02T00:00:00Z"),
        scratch,
      ]);
      expect(cards()).toEqual(["alpha", "gamma", "beta"]);
      edit("beta");
      await act(async () => {
        fireEvent.click(
          screen.getByRole("button", { name: "Edit the repositories of beta" }),
        );
      });
      const editor = () =>
        screen.queryByRole("group", { name: "Repositories in beta" });
      expect(editor()).not.toBeNull();
      view.rerender(
        <ProjectsPage
          projects={[
            named("p1", "alpha", "2026-01-01T00:00:00Z"),
            named("p2", "gamma", "2026-01-02T00:00:00Z"),
            { ...scratch, kind: "standard" },
          ]}
          loaded
          error={null}
          onEvent={() => {}}
        />,
      );
      expect(cards()).toEqual(["alpha", "beta", "gamma"]);
      expect(screen.queryByRole("separator")).toBeNull();
      expect(editor()).not.toBeNull();
    });
  });

  it("shows a failed setup and retries it, the state left to the stream", async () => {
    const calls = serve([json(202, project({}, failedSetup))]);
    const { events } = renderPage([project({}, failedSetup)]);
    const card = screen.getByRole("article", { name: "apps" });
    expect(within(card).getByRole("status")).toHaveTextContent(
      en.setupFailedLabel,
    );
    expect(
      within(card).getByText(/^Setup failed in trick77\/toolkit\./),
    ).toBeInTheDocument();
    expect(
      within(card).getByRole("button", { name: en.setupLog }),
    ).toHaveAttribute("aria-expanded", "false");
    const retry = within(card).getByRole("button", { name: en.retrySetup });
    await act(async () => {
      fireEvent.click(retry);
    });
    expect(calls.map((c) => [c.method, c.url])).toEqual([
      ["POST", "/api/projects/p1/setup/retry"],
    ]);
    // Accepted: no second retry until the stream shows the new state; the
    // answer itself is not applied.
    expect(retry).toBeDisabled();
    expect(events).toEqual([]);
  });

  it("deletes a project after confirmation", async () => {
    const calls = serve(
      [json(204)],
      [
        {
          id: "r1",
          kind: "host",
          pattern: "api.stripe.com",
          verdict: "allow",
          projectId: "p1",
          createdAt: "2026-12-10T10:00:00Z",
        },
      ],
    );
    const { events } = renderPage([project()]);
    edit();
    fireEvent.click(screen.getByRole("button", { name: en.delete }));
    expect(screen.getByRole("alertdialog")).toHaveTextContent("Delete apps?");
    // The network rule the project asked for first goes with it.
    expect(await screen.findByText(/api.stripe.com/)).toBeInTheDocument();
    await act(async () => {
      fireEvent.click(
        screen.getByRole("button", { name: en.confirmDeleteAction }),
      );
    });
    expect(calls[0]).toMatchObject({
      method: "DELETE",
      url: "/api/projects/p1",
    });
    expect(events).toEqual([{ kind: "project.removed", projectId: "p1" }]);
  });

  describe("repositories", () => {
    const editor = () =>
      screen.getByRole("group", { name: "Repositories in apps" });
    const openEditor = async () => {
      edit();
      await act(async () => {
        fireEvent.click(
          screen.getByRole("button", { name: "Edit the repositories of apps" }),
        );
      });
      return editor();
    };

    it("adds one by name and takes the answer's repositories", async () => {
      const added = project({
        repos: [
          ...project().repos,
          { id: "r3", fullName: "cli/cli", defaultBranch: "trunk" },
        ],
      });
      const calls = serve([noGitHub(), json(200, added)]);
      const { events } = renderPage([project()]);
      const ed = await openEditor();
      fireEvent.change(within(ed).getByLabelText(en.byName), {
        target: { value: "cli/cli" },
      });
      await act(async () => {
        fireEvent.click(within(ed).getByRole("button", { name: en.byNameAdd }));
      });
      expect(calls[1]).toEqual({
        method: "POST",
        url: "/api/projects/p1/repos",
        body: { fullName: "cli/cli" },
      });
      expect(events).toMatchObject([
        { kind: "project.updated", project: added, projectId: "p1" },
      ]);
    });

    it("keeps the search usable while a pick by keyboard is sent, and takes no second", async () => {
      const held: ((r: Response) => void)[] = [];
      const calls = serve([], [], held);
      renderPage([project()]);
      const ed = await openEditor();
      await act(async () =>
        held[0](
          json(200, {
            github: { state: "connected", available: true, login: "octo" },
            apiKeys: [],
          }),
        ),
      );
      await act(async () => {
        fireEvent.click(within(ed).getByText(en.pickMore));
      });
      await act(async () =>
        held[1](
          json(200, {
            items: ["octo/app", "octo/docs"].map((fullName) => ({
              fullName,
              private: false,
              defaultBranch: "main",
            })),
          }),
        ),
      );
      const search = screen.getByRole("combobox", { name: en.repoSearch });
      expect(search).toHaveFocus();
      fireEvent.keyDown(search, { key: "Enter" });
      await waitFor(() => expect(calls).toHaveLength(3));
      // A browser takes the focus from a field that gets disabled.
      expect(search).toBeEnabled();
      expect(search).toHaveFocus();
      fireEvent.keyDown(search, { key: "ArrowDown" });
      fireEvent.keyDown(search, { key: "Enter" });
      expect(calls.filter((c) => c.method === "POST")).toHaveLength(1);
    });

    it("removes one after confirmation, naming the archived sessions", async () => {
      const listed = project().repos;
      const read = project({
        repos: [{ ...listed[0], archivedSessions: 3 }, listed[1]],
      });
      const calls = serve([noGitHub(), json(200, read), json(204)]);
      const { events } = renderPage([project()]);
      const ed = await openEditor();
      await act(async () => {
        fireEvent.click(
          within(ed).getByRole("button", { name: "Remove trick77/toolkit" }),
        );
      });
      const ask = screen.getByRole("alertdialog", { name: "trick77/toolkit" });
      expect(ask).toHaveTextContent(
        "3 archived sessions that used it are deleted.",
      );
      await act(async () => {
        fireEvent.click(
          within(ask).getByRole("button", { name: en.repoRemoveAction }),
        );
      });
      expect(calls[calls.length - 1]).toMatchObject({
        method: "DELETE",
        url: "/api/projects/p1/repos/r1",
      });
      expect(events[events.length - 1].project?.repos).toEqual([listed[1]]);
    });
  });

  it("names the step only in the row of the step's project, not on another holding the same repository", () => {
    renderPage([project(), project({ id: "p2", name: "tools" })], {
      state: "warm",
      busy: true,
      step: "checkout",
      stepRepo: "trick77/ship",
      stepProject: "p2",
    });
    const apps = screen.getByRole("article", { name: "apps" });
    const tools = screen.getByRole("article", { name: "tools" });
    expect(within(apps).queryByText("Fetching trick77/ship…")).toBeNull();
    expect(
      within(tools).getByText("Fetching trick77/ship…"),
    ).toBeInTheDocument();
  });

  it("creates a project and hands it on, the form closed", async () => {
    const created = project(
      { id: "p9", name: "cli" },
      { state: "running", repos: [] },
    );
    serve([noGitHub(), json(201, created)]);
    const { events } = renderPage([]);
    await act(async () => {
      fireEvent.click(screen.getByRole("button", { name: en.add }));
    });
    const form = screen.getByRole("form", { name: en.createTitle });
    fireEvent.change(within(form).getByLabelText(en.byName), {
      target: { value: "cli/cli" },
    });
    fireEvent.click(within(form).getByRole("button", { name: en.byNameAdd }));
    await act(async () => {
      fireEvent.click(within(form).getByRole("button", { name: en.create }));
    });
    expect(events).toEqual([
      { kind: "project.updated", project: created, projectId: "p9" },
    ]);
    expect(screen.queryByRole("form")).toBeNull();
  });

  it("renames a project and hands the answer on", async () => {
    const renamed = project({ name: "tools", kind: "standard" });
    const calls = serve([json(200, renamed)]);
    const { events } = renderPage([project({ kind: "standard" })]);
    edit();
    fireEvent.click(screen.getByRole("button", { name: "Rename apps" }));
    const input = screen.getByRole("textbox", { name: "New name of apps" });
    // Done would drop what is typed.
    expect(
      screen.getByRole("button", { name: "Done editing apps" }),
    ).toBeDisabled();
    fireEvent.change(input, { target: { value: "  tools " } });
    await act(async () => {
      fireEvent.click(screen.getByRole("button", { name: en.save }));
    });
    expect(calls).toEqual([
      { method: "PATCH", url: "/api/projects/p1", body: { name: "tools" } },
    ]);
    expect(events).toEqual([
      {
        kind: "project.updated",
        project: renamed,
        projectId: "p1",
        set: ["name", "kind"],
        was: { name: "apps", kind: "standard" },
      },
    ]);
    expect(screen.queryByRole("textbox")).toBeNull();
  });

  it("saves the default model one request at a time, the last choice winning", async () => {
    const pending: ((r: Response) => void)[] = [];
    const calls = serve([], [], pending);
    const select = () =>
      screen.getByRole("combobox", { name: "Default model of apps" });
    let events: Answer[] = [];
    await act(async () => {
      events = renderPage([project()]).events;
    });
    await act(async () => edit());
    await act(async () => {
      fireEvent.change(select(), { target: { value: "opus" } });
    });
    await act(async () => {
      fireEvent.change(select(), { target: { value: "sonnet" } });
    });
    expect(select()).toBeEnabled();
    expect(calls.map((c) => c.body)).toEqual([{ defaultModel: "opus" }]);
    await act(async () => {
      pending[0](json(200, project({ defaultModel: "opus" })));
    });
    expect(calls.map((c) => c.body)).toEqual([
      { defaultModel: "opus" },
      { defaultModel: "sonnet" },
    ]);
    expect(events).toEqual([]);
    const saved = project({ defaultModel: "sonnet" });
    await act(async () => {
      pending[1](json(200, saved));
    });
    expect(events).toEqual([
      {
        kind: "project.updated",
        project: saved,
        projectId: "p1",
        set: ["defaultModel"],
        was: { defaultModel: "" },
      },
    ]);
  });

  describe("MCP servers", () => {
    const server = (id: string, name: string): McpServer => ({
      id,
      name,
      url: `https://${name}.example.org/mcp`,
      headers: [],
      projectIds: [],
      createdAt: "2026-12-01T09:00:00Z",
      updatedAt: "2026-12-01T09:00:00Z",
    });
    const box = (name: string) =>
      within(
        screen.getByRole("group", { name: "MCP servers in apps" }),
      ).getByRole("checkbox", { name });

    it("says there is none to switch on when only the signal server is defined", async () => {
      mcpServers = [{ ...server("m2", "radar"), signalServer: true }];
      renderPage([project()]);
      edit();
      expect(
        await screen.findByText(resources.en.mcp.projectEmpty),
      ).toBeInTheDocument();
      expect(screen.queryByRole("checkbox", { name: "radar" })).toBeNull();
    });

    it("keeps an active signal server until the project's ids drop it", async () => {
      mcpServers = [
        server("m1", "github"),
        { ...server("m2", "radar"), signalServer: true },
      ];
      const calls = serve([json(204)]);
      const { view } = renderPage([project({ mcpServerIds: ["m2"] })]);
      edit();
      await screen.findByRole("group", { name: "MCP servers in apps" });
      expect(box("radar")).toBeChecked();
      expect(box("radar")).toHaveAccessibleDescription(
        `https://radar.example.org/mcp ${resources.en.mcp.projectSignal}`,
      );
      expect(box("github")).toHaveAccessibleDescription(
        "https://github.example.org/mcp",
      );
      await act(async () => {
        fireEvent.click(box("radar"));
      });
      expect(calls).toEqual([
        { method: "DELETE", url: "/api/projects/p1/mcp-servers/m2" },
      ]);
      // Still listed: the stream has not brought the new ids yet.
      expect(box("radar")).not.toBeChecked();
      view.rerender(
        <ProjectsPage
          projects={[project({ mcpServerIds: [] })]}
          loaded
          error={null}
          onEvent={() => undefined}
          onBack={() => undefined}
        />,
      );
      expect(screen.queryByRole("checkbox", { name: "radar" })).toBeNull();
      expect(box("github")).toBeInTheDocument();
    });

    it("switches a server on with PUT and off with DELETE", async () => {
      mcpServers = [server("m1", "github"), server("m2", "docs")];
      const calls = serve([json(204), json(204)]);
      renderPage([project({ mcpServerIds: ["m2"] })]);
      edit();
      await screen.findByRole("group", { name: "MCP servers in apps" });
      await act(async () => {
        fireEvent.click(box("github"));
      });
      await act(async () => {
        fireEvent.click(box("docs"));
      });
      expect(calls).toEqual([
        { method: "PUT", url: "/api/projects/p1/mcp-servers/m1" },
        { method: "DELETE", url: "/api/projects/p1/mcp-servers/m2" },
      ]);
      // The answers carry no project: the choices stay shown until the
      // stream brings the ids.
      expect(box("github")).toBeChecked();
      expect(box("docs")).not.toBeChecked();
    });

    it("sends the latest choice after the one in flight", async () => {
      mcpServers = [server("m1", "github")];
      const pending: ((r: Response) => void)[] = [];
      const calls = serve([], [], pending);
      renderPage([project()]);
      edit();
      await screen.findByRole("group", { name: "MCP servers in apps" });
      await act(async () => {
        fireEvent.click(box("github"));
      });
      await act(async () => {
        fireEvent.click(box("github"));
      });
      expect(box("github")).not.toBeChecked();
      expect(calls.map((c) => c.method)).toEqual(["PUT"]);
      await act(async () => {
        pending[0](json(204));
      });
      expect(calls.map((c) => c.method)).toEqual(["PUT", "DELETE"]);
      await act(async () => {
        pending[1](json(204));
      });
      expect(box("github")).not.toBeChecked();
    });

    it("says why a switch failed and shows the stored state again", async () => {
      mcpServers = [server("m1", "github")];
      serve([json(503, { code: "sandbox_unavailable" })]);
      renderPage([project()]);
      edit();
      await screen.findByRole("group", { name: "MCP servers in apps" });
      await act(async () => {
        fireEvent.click(box("github"));
      });
      expect(
        await screen.findByText(resources.en.errors.sandbox_unavailable),
      ).toBeInTheDocument();
      expect(box("github")).not.toBeChecked();
    });
  });
});
