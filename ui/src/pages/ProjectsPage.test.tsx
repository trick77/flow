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
  EgressRule,
  Project,
  ProjectSetup,
  Sandbox,
} from "../api/types.gen";
import { resetCatalog } from "../composer/catalog";
import { resources } from "../i18n/resources";
import { Notifications, resetNotices } from "../notify";
import type { Answer } from "../sidebar/useSessions";
import { ProjectsPage } from "./ProjectsPage";

const en = resources.en.projects;
const errors = resources.en.errors;
// A failure notice's title, ahead of its why.
const failedTitle = resources.en.notify.actionFailed;

// newestAlert is the failure told last.
const newestAlert = () => {
  const all = screen.getAllByRole("alert");
  return all[all.length - 1];
};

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
    mergeGuard: true,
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

// serve answers the agent catalog and the network rules (the delete
// dialog's line), then each other call with the next queued response.
// Neither load is counted among the calls.
function serve(answers: Response[], egressRules: EgressRule[] = []) {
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
      calls.push({
        method,
        url: String(input),
        body: init?.body ? JSON.parse(String(init.body)) : undefined,
      });
      const next = answers.shift();
      if (!next) throw new Error("no answer queued for " + String(input));
      return next;
    },
  );
  vi.stubGlobal("fetch", fetchMock);
  return calls;
}

const json = (status: number, body?: unknown) =>
  new Response(body === undefined ? null : JSON.stringify(body), { status });

// A failed setup in the toolkit repository.
const failedSetup: ProjectSetup = {
  state: "failed",
  repos: [
    { repo: "trick77/toolkit", state: "failed" },
    { repo: "trick77/ship", state: "done" },
  ],
};

function renderPage(
  projects: Project[],
  over: { error?: "internal"; sandbox?: Sandbox } = {},
) {
  const events: Answer[] = [];
  const onBack = vi.fn();
  const view = render(
    <ProjectsPage
      projects={projects}
      loaded
      error={over.error ?? null}
      onEvent={(e) => events.push(e)}
      sandbox={over.sandbox}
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
  act(() => resetNotices());
});

describe("ProjectsPage", () => {
  it("lists projects with their repositories, no sandbox of their own", () => {
    const { onBack } = renderPage([project()], {
      sandbox: { state: "warm" },
    });
    expect(screen.getByRole("heading", { name: en.title })).toBeInTheDocument();
    expect(screen.getByText(en.lead)).toBeInTheDocument();
    const apps = screen.getByRole("article", { name: "apps" });
    expect(within(apps).getByText("AP")).toHaveClass("pbadge");
    expect(within(apps).getByText("2 repositories")).toBeInTheDocument();
    expect(within(apps).getByText("trick77/toolkit")).toBeInTheDocument();
    expect(within(apps).getByText("26.11.2026")).toBeInTheDocument();
    // A done setup says nothing; the sandbox is not the card's.
    expect(within(apps).queryByRole("status")).toBeNull();
    expect(
      within(apps)
        .getAllByRole("button")
        .map((b) => b.textContent || b.getAttribute("aria-label")),
    ).toEqual(["Rename apps", "Edit the repositories of apps", en.delete]);
    // The one sandbox's state is the page header's chip.
    expect(screen.getByTitle(resources.en.shell.sandboxChipWarm)).toHaveClass(
      "sbx-chip",
      "tone-warm",
    );
    fireEvent.click(
      screen.getByRole("button", { name: resources.en.shell.backToSession }),
    );
    expect(onBack).toHaveBeenCalled();
  });

  it("shows a running setup", () => {
    renderPage([
      project(
        {},
        {
          state: "running",
          repos: [{ repo: "trick77/toolkit", state: "running" }],
        },
      ),
    ]);
    const card = screen.getByRole("article", { name: "apps" });
    expect(within(card).getByRole("status")).toHaveTextContent(
      en.setupRunningLabel,
    );
    expect(within(card).getByRole("status")).toHaveClass("busy");
    expect(within(card).getByText(en.setupRunningNote)).toBeInTheDocument();
    expect(
      within(card).queryByRole("button", { name: en.retrySetup }),
    ).toBeNull();
  });

  it("shows a failed setup and retries it, the state left to the stream", async () => {
    const calls = serve([
      json(409, { code: "conflict" }),
      json(202, project({}, failedSetup)),
    ]);
    const { events, view } = renderPage([project({}, failedSetup)]);
    const card = screen.getByRole("article", { name: "apps" });
    expect(within(card).getByRole("status")).toHaveTextContent(
      en.setupFailedLabel,
    );
    expect(
      within(card).getByText(
        en.setupFailed.replace("{{repos}}", "trick77/toolkit"),
      ),
    ).toBeInTheDocument();
    expect(
      within(card)
        .getAllByRole("button")
        .map((b) => b.textContent || b.getAttribute("aria-label")),
    ).toEqual([
      "Rename apps",
      "Edit the repositories of apps",
      en.retrySetup,
      en.setupLog,
      en.delete,
    ]);
    const retry = within(card).getByRole("button", { name: en.retrySetup });
    await act(async () => {
      fireEvent.click(retry);
    });
    expect(screen.getByRole("alert")).toHaveTextContent(errors.conflict);
    expect(retry).toBeEnabled();
    await act(async () => {
      fireEvent.click(retry);
    });
    expect(calls.map((c) => [c.method, c.url])).toEqual([
      ["POST", "/api/projects/p1/setup/retry"],
      ["POST", "/api/projects/p1/setup/retry"],
    ]);
    // Accepted: no second retry until the stream shows the new state; the
    // answer itself is not applied.
    expect(retry).toBeDisabled();
    expect(events).toEqual([]);
    const rerender = (setup: ProjectSetup) =>
      view.rerender(
        <ProjectsPage
          projects={[project({}, setup)]}
          loaded
          error={null}
          onEvent={(e) => events.push(e)}
        />,
      );
    rerender({ state: "running", repos: [] });
    expect(screen.queryByRole("button", { name: en.retrySetup })).toBeNull();
    rerender(failedSetup);
    expect(screen.getByRole("button", { name: en.retrySetup })).toBeEnabled();
  });

  it("says sandbox_busy when an operation began meanwhile", async () => {
    serve([json(409, { code: "sandbox_busy" })]);
    renderPage([project()]);
    fireEvent.click(screen.getByRole("button", { name: en.delete }));
    await act(async () => {
      fireEvent.click(
        screen.getByRole("button", { name: en.confirmDeleteAction }),
      );
    });
    expect(screen.getByRole("alert")).toHaveTextContent(errors.sandbox_busy);
  });

  it("shows an empty list and a failed load", () => {
    const { view } = renderPage([]);
    expect(screen.getByText(en.empty)).toBeInTheDocument();
    view.unmount();
    renderPage([], { error: "internal" });
    expect(screen.getByRole("alert")).toHaveTextContent(errors.internal);
  });

  it("formats the repository count", () => {
    const repos = Array.from({ length: 1000 }, (_, i) => ({
      id: `r${i}`,
      fullName: `o/r${i}`,
      defaultBranch: "main",
    }));
    renderPage([project({ repos })]);
    expect(screen.getByText("1'000 repositories")).toBeInTheDocument();
  });

  it("names how many sessions are still open when a delete is refused", async () => {
    serve([json(409, { code: "project_has_sessions" })]);
    render(
      <ProjectsPage
        projects={[project()]}
        openSessions={{ p1: 1234, p2: 1 }}
        loaded
        error={null}
        onEvent={() => {}}
      />,
    );
    fireEvent.click(screen.getByRole("button", { name: en.delete }));
    await act(async () => {
      fireEvent.click(
        screen.getByRole("button", { name: en.confirmDeleteAction }),
      );
    });
    expect(screen.getByRole("alert")).toHaveTextContent(
      "1'234 sessions of this project are still open. Archive them first",
    );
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
    fireEvent.click(screen.getByRole("button", { name: en.delete }));
    expect(screen.getByRole("alertdialog")).toHaveTextContent("Delete apps?");
    // The network rule the project asked for first goes with it.
    expect(
      await screen.findByText(
        /1 network rule apps asked for first goes with it: api.stripe.com \(allowed\)/,
      ),
    ).toBeInTheDocument();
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
    // GitHub cannot be connected: the editor adds by name only.
    const noGitHub = () =>
      json(200, {
        github: { state: "disconnected", available: false },
        claude: { signedIn: false },
        apiKeys: [],
      });
    const editor = () =>
      screen.getByRole("group", { name: "Repositories in apps" });
    const openEditor = async () => {
      await act(async () => {
        fireEvent.click(
          screen.getByRole("button", { name: "Edit the repositories of apps" }),
        );
      });
      return editor();
    };
    const addByName = async (name: string) => {
      fireEvent.change(within(editor()).getByLabelText(en.byName), {
        target: { value: name },
      });
      await act(async () => {
        fireEvent.click(
          within(editor()).getByRole("button", { name: en.byNameAdd }),
        );
      });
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
      // Both can go; no picker without GitHub.
      expect(
        within(ed).getAllByRole("button", { name: /^Remove / }),
      ).toHaveLength(2);
      await addByName("cli/cli");
      expect(calls.map((c) => [c.method, c.url])).toEqual([
        ["GET", "/api/connections"],
        ["POST", "/api/projects/p1/repos"],
      ]);
      expect(calls[1].body).toEqual({ fullName: "cli/cli" });
      expect(events).toEqual([
        {
          kind: "project.updated",
          project: added,
          projectId: "p1",
          set: ["repos", "kind"],
          was: { repos: project().repos, kind: project().kind },
        },
      ]);
      fireEvent.click(within(ed).getByRole("button", { name: en.reposDone }));
      expect(
        screen.getByRole("list", { name: "Repositories in apps" }),
      ).toBeInTheDocument();
    });

    it("says why an add was refused", async () => {
      serve([
        noGitHub(),
        json(409, { code: "conflict", field: "fullName" }),
        json(400, { code: "invalid_request", field: "fullName" }),
        json(409, { code: "sandbox_busy" }),
      ]);
      const { events } = renderPage([project()]);
      await openEditor();
      await addByName("cli/cli");
      expect(newestAlert()).toHaveTextContent(errors.conflict);
      await addByName("cli/cli");
      expect(newestAlert()).toHaveTextContent(en.invalidRepos);
      await addByName("cli/cli");
      expect(newestAlert()).toHaveTextContent(errors.sandbox_busy);
      expect(events).toEqual([]);
    });

    // askRemove opens the removal question; it reads the project again.
    const askRemove = async (name: string) => {
      await act(async () => {
        fireEvent.click(
          within(editor()).getByRole("button", { name: `Remove ${name}` }),
        );
      });
      return screen.getByRole("alertdialog", { name });
    };

    it("removes one after confirmation, naming the archived sessions the read counts", async () => {
      // The list counts none; the project read when asking counts 3.
      const listed = project().repos;
      const read = project({
        repos: [{ ...listed[0], archivedSessions: 3 }, listed[1]],
      });
      const calls = serve([
        noGitHub(),
        json(200, read),
        json(200, project()),
        json(200, read),
        json(204),
      ]);
      const { events } = renderPage([project()]);
      await openEditor();
      let ask = await askRemove("trick77/toolkit");
      expect(ask).toHaveTextContent("Remove trick77/toolkit from apps?");
      expect(ask).toHaveTextContent(
        "3 archived sessions that used it are deleted.",
      );
      expect(
        within(ask).getByRole("button", { name: en.repoRemoveAction }),
      ).toBeEnabled();
      // Cancel leaves it; a repository without archived sessions names none.
      fireEvent.click(within(ask).getByRole("button", { name: en.cancel }));
      expect(screen.queryByRole("alertdialog")).toBeNull();
      ask = await askRemove("trick77/ship");
      expect(ask).not.toHaveTextContent("archived");
      fireEvent.click(within(ask).getByRole("button", { name: en.cancel }));
      ask = await askRemove("trick77/toolkit");
      await act(async () => {
        fireEvent.click(
          within(ask).getByRole("button", { name: en.repoRemoveAction }),
        );
      });
      expect(calls.map((c) => [c.method, c.url])).toEqual([
        ["GET", "/api/connections"],
        ["GET", "/api/projects/p1"],
        ["GET", "/api/projects/p1"],
        ["GET", "/api/projects/p1"],
        ["DELETE", "/api/projects/p1/repos/r1"],
      ]);
      // Each read goes on as an answer setting the repositories; then the
      // removal (the list is the test's, unchanged).
      const readAnswer = (p: Project) => ({
        kind: "project.updated",
        project: p,
        projectId: "p1",
        set: ["repos"],
        was: { repos: listed },
      });
      expect(events).toEqual([
        readAnswer(read),
        readAnswer(project()),
        readAnswer(read),
        {
          kind: "project.updated",
          project: project({ repos: [listed[1]] }),
          projectId: "p1",
          set: ["repos"],
          was: { repos: listed },
        },
      ]);
      expect(screen.queryByRole("alertdialog")).toBeNull();
    });

    it("offers no removal until the count is read, and none when the read fails", async () => {
      let answer: (r: Response) => void = () => {};
      const pending = new Promise<Response>((r) => (answer = r));
      const calls: string[] = [];
      vi.stubGlobal(
        "fetch",
        vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
          const url = String(input);
          if (url === "/api/agents") return json(200, catalog);
          calls.push(`${init?.method ?? "GET"} ${url}`);
          if (url === "/api/connections") return noGitHub();
          return pending;
        }),
      );
      const { events } = renderPage([project()]);
      await openEditor();
      const ask = await askRemove("trick77/toolkit");
      const action = within(ask).getByRole("button", {
        name: en.repoRemoveAction,
      });
      expect(action).toBeDisabled();
      await act(async () => answer(json(503, { code: "sandbox_unavailable" })));
      expect(screen.getByRole("alert")).toHaveTextContent(
        errors.sandbox_unavailable,
      );
      expect(screen.getByRole("alert")).toHaveClass("sb-toast");
      expect(action).toBeDisabled();
      expect(events).toEqual([]);
      expect(calls).toEqual(["GET /api/connections", "GET /api/projects/p1"]);
    });

    it("says why a removal was refused", async () => {
      serve([
        noGitHub(),
        json(200, project()),
        json(409, { code: "repo_in_use" }),
      ]);
      const { events } = renderPage([project()]);
      await openEditor();
      await askRemove("trick77/ship");
      await act(async () => {
        fireEvent.click(
          screen.getByRole("button", { name: en.repoRemoveAction }),
        );
      });
      expect(newestAlert()).toHaveTextContent(errors.repo_in_use);
      // Only the read went on; no removal.
      expect(events.map((e) => e.project)).toEqual([project()]);
    });

    it("removes the last repository", async () => {
      const last = project({ repos: [project().repos[0]] });
      const calls = serve([noGitHub(), json(200, last), json(204)]);
      const { events } = renderPage([last]);
      await openEditor();
      const ask = await askRemove("trick77/toolkit");
      await act(async () => {
        fireEvent.click(
          within(ask).getByRole("button", { name: en.repoRemoveAction }),
        );
      });
      expect(calls[calls.length - 1]).toMatchObject({
        method: "DELETE",
        url: "/api/projects/p1/repos/r1",
      });
      expect(events[events.length - 1].project?.repos).toEqual([]);
    });

    it("says a project has no repository and still offers the editor", async () => {
      serve([noGitHub()]);
      renderPage([project({ repos: [] }, { state: "none", repos: [] })]);
      const card = screen.getByRole("article", { name: "apps" });
      expect(within(card).getByText(en.reposEmpty)).toBeInTheDocument();
      expect(
        within(card).queryByText(en.repoCount_other.replace("{{n}}", "0")),
      ).toBeNull();
      expect(within(card).queryByRole("list")).toBeNull();
      const ed = await openEditor();
      expect(within(ed).getByLabelText(en.byName)).toBeInTheDocument();
    });
  });

  it("names the step the sandbox runs for the project", () => {
    const running = project(
      {},
      { state: "running", repos: [{ repo: "trick77/ship", state: "running" }] },
    );
    const { view } = renderPage([running], {
      sandbox: {
        state: "setup",
        busy: true,
        step: "setup_script",
        stepRepo: "trick77/ship",
        stepProject: "p1",
      },
    });
    const card = () => screen.getByRole("article", { name: "apps" });
    expect(
      within(card()).getByText("Running the setup script of trick77/ship…"),
    ).toHaveClass("pcard-busy");
    expect(within(card()).queryByText(en.setupRunningNote)).toBeNull();
    // Another project's step: the card says its own setup runs.
    view.rerender(
      <ProjectsPage
        projects={[running]}
        loaded
        error={null}
        onEvent={() => {}}
        sandbox={{
          state: "setup",
          busy: true,
          step: "checkout",
          stepRepo: "other/repo",
          stepProject: "p2",
        }}
      />,
    );
    expect(within(card()).getByText(en.setupRunningNote)).toHaveClass(
      "pcard-busy",
    );
  });

  it("names a checkout of the project whatever its setup state", () => {
    renderPage([project()], {
      sandbox: {
        state: "warm",
        busy: true,
        step: "checkout",
        stepRepo: "trick77/ship",
        stepProject: "p1",
      },
    });
    const card = screen.getByRole("article", { name: "apps" });
    expect(within(card).getByText("Fetching trick77/ship…")).toHaveClass(
      "pcard-busy",
    );
    expect(within(card).queryByText(en.setupRunningNote)).toBeNull();
  });

  it("names the step only on the card of the step's project, not on another holding the same repository", () => {
    renderPage([project(), project({ id: "p2", name: "tools" })], {
      sandbox: {
        state: "warm",
        busy: true,
        step: "checkout",
        stepRepo: "trick77/ship",
        stepProject: "p2",
      },
    });
    const apps = screen.getByRole("article", { name: "apps" });
    const tools = screen.getByRole("article", { name: "tools" });
    expect(within(apps).queryByText("Fetching trick77/ship…")).toBeNull();
    expect(apps.querySelector(".pcard-busy")).toBeNull();
    expect(within(tools).getByText("Fetching trick77/ship…")).toHaveClass(
      "pcard-busy",
    );
  });

  it("creates a project and hands it on, the form closed", async () => {
    const created = project(
      { id: "p9", name: "cli" },
      { state: "running", repos: [] },
    );
    const calls = serve([
      json(200, {
        github: { state: "disconnected", available: false },
        claude: { signedIn: false },
        apiKeys: [],
      }),
      json(201, created),
    ]);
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
    expect(calls[1]).toEqual({
      method: "POST",
      url: "/api/projects",
      body: { name: "cli", repos: ["cli/cli"] },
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
    fireEvent.click(screen.getByRole("button", { name: "Rename apps" }));
    const input = screen.getByRole("textbox", { name: "New name of apps" });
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

  it("hands on the kind a renamed scratch project answers with", async () => {
    const renamed = project({ name: "tools", kind: "standard", repos: [] });
    serve([json(200, renamed)]);
    const { events } = renderPage([project({ kind: "scratch", repos: [] })]);
    fireEvent.click(screen.getByRole("button", { name: "Rename apps" }));
    fireEvent.change(
      screen.getByRole("textbox", { name: "New name of apps" }),
      { target: { value: "tools" } },
    );
    fireEvent.click(screen.getByRole("button", { name: en.save }));
    await waitFor(() => {
      expect(events).toEqual([
        {
          kind: "project.updated",
          project: renamed,
          projectId: "p1",
          set: ["name", "kind"],
          was: { name: "apps", kind: "scratch" },
        },
      ]);
    });
  });

  it("picks a badge colour and hands the answer on, or says why not", async () => {
    const blue = project({ color: "blue" });
    const calls = serve([
      json(200, blue),
      json(503, { code: "sandbox_unavailable" }),
    ]);
    const { events } = renderPage([project()]);
    const group = screen.getByRole("radiogroup", { name: en.colorLabel });
    const swatches = within(group).getAllByRole("radio");
    expect(swatches.map((b) => b.getAttribute("aria-label"))).toEqual([
      en.colorAuto,
      en.colorClay,
      en.colorAmber,
      en.colorOlive,
      en.colorGreen,
      en.colorTeal,
      en.colorBlue,
      en.colorPurple,
      en.colorRose,
    ]);
    // Absent reads as auto; auto shows the colour the badge has.
    const auto = swatches[0];
    expect(auto).toHaveAttribute("aria-checked", "true");
    const badge = document.querySelector(".pbadge") as HTMLElement;
    const derived = [...badge.classList].find((c) => c.startsWith("bc-"));
    expect(derived).toBeDefined();
    expect(auto).toHaveClass("swatch-auto", derived as string);

    await act(async () => {
      fireEvent.click(within(group).getByRole("radio", { name: en.colorBlue }));
    });
    expect(calls).toEqual([
      { method: "PATCH", url: "/api/projects/p1", body: { color: "blue" } },
    ]);
    expect(events).toEqual([
      {
        kind: "project.updated",
        project: blue,
        projectId: "p1",
        set: ["color"],
        was: { color: "auto" },
      },
    ]);
    // Arrow keys move the choice; a refusal says why.
    await act(async () => {
      fireEvent.keyDown(auto, { key: "ArrowRight" });
    });
    expect(calls[1]).toEqual({
      method: "PATCH",
      url: "/api/projects/p1",
      body: { color: "clay" },
    });
    expect(screen.getByRole("alert")).toHaveTextContent(
      errors.sandbox_unavailable,
    );
    // The stored colour shows again.
    expect(auto).toHaveAttribute("aria-checked", "true");
  });

  it("steps through colours at once and sends one at a time, the last one last", async () => {
    const calls: Call[] = [];
    const pending: ((r: Response) => void)[] = [];
    vi.stubGlobal(
      "fetch",
      vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
        const method = init?.method ?? "GET";
        if (method === "GET" && String(input) === "/api/agents") {
          return json(200, catalog);
        }
        calls.push({
          method,
          url: String(input),
          body: init?.body ? JSON.parse(String(init.body)) : undefined,
        });
        return new Promise<Response>((resolve) => pending.push(resolve));
      }),
    );
    let events: Answer[] = [];
    await act(async () => {
      events = renderPage([project()]).events;
    });
    const group = screen.getByRole("radiogroup", { name: en.colorLabel });
    const radio = (name: string) => within(group).getByRole("radio", { name });
    const badge = () => document.querySelector(".pbadge") as HTMLElement;
    // Three quick steps from auto, each from the one before.
    await act(async () => {
      fireEvent.keyDown(radio(en.colorAuto), { key: "ArrowRight" });
    });
    await act(async () => {
      fireEvent.keyDown(radio(en.colorClay), { key: "ArrowRight" });
    });
    await act(async () => {
      fireEvent.keyDown(radio(en.colorAmber), { key: "ArrowRight" });
    });
    expect(radio(en.colorOlive)).toHaveAttribute("aria-checked", "true");
    expect(radio(en.colorOlive)).toHaveFocus();
    expect(badge()).toHaveClass("bc-olive");
    // One request at a time.
    expect(calls.map((c) => c.body)).toEqual([{ color: "clay" }]);
    await act(async () => {
      pending[0](json(200, project({ color: "clay" })));
    });
    // The latest choice next, the ones between never.
    expect(calls.map((c) => c.body)).toEqual([
      { color: "clay" },
      { color: "olive" },
    ]);
    expect(events).toEqual([]);
    const saved = project({ color: "olive" });
    await act(async () => {
      pending[1](json(200, saved));
    });
    expect(events).toEqual([
      {
        kind: "project.updated",
        project: saved,
        projectId: "p1",
        set: ["color"],
        was: { color: "auto" },
      },
    ]);
    expect(calls).toHaveLength(2);
    expect(radio(en.colorOlive)).toHaveFocus();
  });

  it("sends a waiting colour when the one before is refused", async () => {
    const calls: Call[] = [];
    const pending: ((r: Response) => void)[] = [];
    vi.stubGlobal(
      "fetch",
      vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
        const method = init?.method ?? "GET";
        if (method === "GET" && String(input) === "/api/agents") {
          return json(200, catalog);
        }
        calls.push({
          method,
          url: String(input),
          body: init?.body ? JSON.parse(String(init.body)) : undefined,
        });
        return new Promise<Response>((resolve) => pending.push(resolve));
      }),
    );
    let events: Answer[] = [];
    await act(async () => {
      events = renderPage([project()]).events;
    });
    const group = screen.getByRole("radiogroup", { name: en.colorLabel });
    const radio = (name: string) => within(group).getByRole("radio", { name });
    await act(async () => {
      fireEvent.click(radio(en.colorClay));
    });
    await act(async () => {
      fireEvent.click(radio(en.colorTeal));
    });
    await act(async () => {
      pending[0](json(503, { code: "sandbox_unavailable" }));
    });
    // Not dropped: teal goes next, still shown, no error yet.
    expect(calls.map((c) => c.body)).toEqual([
      { color: "clay" },
      { color: "teal" },
    ]);
    expect(radio(en.colorTeal)).toHaveAttribute("aria-checked", "true");
    expect(screen.queryByRole("alert")).toBeNull();
    const saved = project({ color: "teal" });
    await act(async () => {
      pending[1](json(200, saved));
    });
    expect(events).toEqual([
      {
        kind: "project.updated",
        project: saved,
        projectId: "p1",
        set: ["color"],
        was: { color: "auto" },
      },
    ]);
    expect(screen.queryByRole("alert")).toBeNull();
  });

  it("shows a picked badge colour on the card", () => {
    renderPage([project({ color: "rose" })]);
    expect(document.querySelector(".pbadge")).toHaveClass("bc-rose");
    expect(screen.getByRole("radio", { name: en.colorRose })).toHaveAttribute(
      "aria-checked",
      "true",
    );
  });

  it("leaves the name on Escape, Cancel or no change", () => {
    const calls = serve([]);
    renderPage([project()]);
    const rename = () =>
      fireEvent.click(screen.getByRole("button", { name: "Rename apps" }));
    rename();
    const input = screen.getByRole("textbox", { name: "New name of apps" });
    fireEvent.change(input, { target: { value: "other" } });
    fireEvent.keyDown(input, { key: "Escape" });
    expect(screen.queryByRole("textbox")).toBeNull();
    rename();
    fireEvent.click(screen.getByRole("button", { name: en.cancel }));
    expect(screen.queryByRole("textbox")).toBeNull();
    rename();
    fireEvent.submit(screen.getByRole("textbox"));
    expect(screen.queryByRole("textbox")).toBeNull();
    expect(calls).toEqual([]);
  });

  it("says why a rename is refused", async () => {
    serve([
      json(409, { code: "conflict", field: "name" }),
      json(500, { code: "internal" }),
    ]);
    renderPage([project()]);
    fireEvent.click(screen.getByRole("button", { name: "Rename apps" }));
    const input = screen.getByRole("textbox", { name: "New name of apps" });
    fireEvent.change(input, { target: { value: "taken" } });
    await act(async () => {
      fireEvent.submit(input);
    });
    expect(screen.getByRole("alert").textContent).toBe(en.nameTaken);
    expect(input.getAttribute("aria-invalid")).toBe("true");
    await act(async () => {
      fireEvent.submit(input);
    });
    // Not the name's fault: a notice, the field left alone.
    expect(screen.getByRole("alert").textContent).toBe(
      failedTitle + errors.internal,
    );
    expect(input).not.toHaveAttribute("aria-invalid");
    fireEvent.change(input, { target: { value: "   " } });
    fireEvent.submit(input);
    expect(
      within(screen.getByRole("form", { name: "New name of apps" })).getByRole(
        "alert",
      ).textContent,
    ).toBe(en.invalidName);
  });

  describe("merge guard", () => {
    const box = () =>
      screen.getByRole("checkbox", { name: "Merge guard of apps" });

    it("turns the guard off at once and names the field set", async () => {
      const saved = project({ mergeGuard: false });
      const calls = serve([json(200, saved)]);
      let events: Answer[] = [];
      await act(async () => {
        events = renderPage([project()]).events;
      });
      expect(box()).toBeChecked();
      await act(async () => {
        fireEvent.click(box());
      });
      expect(calls).toEqual([
        {
          method: "PATCH",
          url: "/api/projects/p1",
          body: { mergeGuard: false },
        },
      ]);
      expect(events).toEqual([
        {
          kind: "project.updated",
          project: saved,
          projectId: "p1",
          set: ["mergeGuard"],
          was: { mergeGuard: true },
        },
      ]);
      expect(box()).toBeEnabled();
    });
  });

  describe("default model", () => {
    const select = () =>
      screen.getByRole("combobox", { name: "Default model of apps" });

    it("is a row of the card's facts, no Save of its own", async () => {
      await act(async () => {
        renderPage([project({ defaultModel: "sonnet" })]);
      });
      expect(select()).toHaveValue("sonnet");
      expect(select().closest("dd")).toHaveClass("pcard-model");
      expect(select().closest("dd")?.previousElementSibling).toHaveTextContent(
        en.defaultModel,
      );
      expect(screen.queryByRole("button", { name: en.save })).toBeNull();
    });

    it("saves a chosen model at once and names the field set", async () => {
      const saved = project({ defaultModel: "opus" });
      const calls = serve([json(200, saved)]);
      let events: Answer[] = [];
      await act(async () => {
        events = renderPage([project()]).events;
      });
      await act(async () => {
        fireEvent.change(select(), { target: { value: "opus" } });
      });
      expect(calls).toEqual([
        {
          method: "PATCH",
          url: "/api/projects/p1",
          body: { defaultModel: "opus" },
        },
      ]);
      expect(events).toEqual([
        {
          kind: "project.updated",
          project: saved,
          projectId: "p1",
          set: ["defaultModel"],
          was: { defaultModel: "" },
        },
      ]);
      expect(select()).toBeEnabled();
    });

    // hold answers the catalog and keeps every other call open until the
    // test answers it.
    function hold() {
      const calls: Call[] = [];
      const pending: ((r: Response) => void)[] = [];
      vi.stubGlobal(
        "fetch",
        vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
          const method = init?.method ?? "GET";
          if (method === "GET" && String(input) === "/api/agents") {
            return json(200, catalog);
          }
          calls.push({
            method,
            url: String(input),
            body: init?.body ? JSON.parse(String(init.body)) : undefined,
          });
          return new Promise<Response>((resolve) => pending.push(resolve));
        }),
      );
      return { calls, pending };
    }

    it("stays enabled while saving and lets the last choice win", async () => {
      const { calls, pending } = hold();
      let events: Answer[] = [];
      await act(async () => {
        events = renderPage([project()]).events;
      });
      // Arrow keys on a closed select: each step is a change.
      await act(async () => {
        fireEvent.change(select(), { target: { value: "opus" } });
      });
      expect(select()).toBeEnabled();
      await act(async () => {
        fireEvent.change(select(), { target: { value: "sonnet" } });
      });
      expect(select()).toBeEnabled();
      expect(select()).toHaveValue("sonnet");
      // One request at a time.
      expect(calls.map((c) => c.body)).toEqual([{ defaultModel: "opus" }]);
      await act(async () => {
        pending[0](json(200, project({ defaultModel: "opus" })));
      });
      expect(calls.map((c) => c.body)).toEqual([
        { defaultModel: "opus" },
        { defaultModel: "sonnet" },
      ]);
      expect(events).toEqual([]);
      expect(select()).toHaveValue("sonnet");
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
      expect(calls).toHaveLength(2);
    });

    it("shows the stored model again and says why a save is refused", async () => {
      serve([json(500, { code: "internal" })]);
      await act(async () => {
        renderPage([project({ defaultModel: "sonnet" })]);
      });
      await act(async () => {
        fireEvent.change(select(), { target: { value: "opus" } });
      });
      expect(select()).toHaveValue("sonnet");
      const alert = screen.getByRole("alert");
      expect(alert).toHaveTextContent(errors.internal);
      // A notice, not a line in the card.
      expect(alert).toHaveClass("sb-toast");
      expect(
        within(screen.getByRole("article", { name: "apps" })).queryByRole(
          "alert",
        ),
      ).toBeNull();
    });

    it("tells its failure and the card's other one apart", async () => {
      serve([
        json(500, { code: "internal" }),
        json(409, { code: "sandbox_busy" }),
        json(200, project({ defaultModel: "opus" })),
      ]);
      await act(async () => {
        renderPage([project({}, failedSetup)]);
      });
      await act(async () => {
        fireEvent.change(select(), { target: { value: "opus" } });
      });
      // A retry of the setup does not take the model's notice down.
      await act(async () => {
        fireEvent.click(screen.getByRole("button", { name: en.retrySetup }));
      });
      expect(screen.getAllByRole("alert").map((a) => a.textContent)).toEqual([
        failedTitle + errors.internal,
        failedTitle + errors.sandbox_busy,
      ]);
    });

    it("follows the stored default while nothing is sent", async () => {
      let view!: ReturnType<typeof render>;
      await act(async () => {
        view = renderPage([project()]).view;
      });
      view.rerender(
        <ProjectsPage
          projects={[project({ defaultModel: "sonnet" })]}
          loaded
          error={null}
          onEvent={() => {}}
        />,
      );
      expect(select()).toHaveValue("sonnet");
    });
  });
});
