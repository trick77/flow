import { act, fireEvent, render, screen, within } from "@testing-library/react";

import type { AgentCatalog, Project, Sandbox } from "../api/types.gen";
import { resetCatalog } from "../composer/catalog";
import { resources } from "../i18n/resources";
import type { Answer } from "../sidebar/useSessions";
import { ProjectsPage } from "./ProjectsPage";

const en = resources.en.projects;
const errors = resources.en.errors;

function project(over: Partial<Project> = {}, sandbox?: Sandbox): Project {
  return {
    id: "p1",
    name: "apps",
    repos: [
      { id: "r1", fullName: "trick77/toolkit", defaultBranch: "master" },
      { id: "r2", fullName: "trick77/ship", defaultBranch: "master" },
    ],
    sandbox: sandbox ?? {
      state: "warm",
      lastUsedAt: "2026-11-26T13:05:00Z",
      flowdVersion: "0.1.0-abc",
    },
    createdAt: "2026-11-26T10:00:00Z",
    defaultModel: "",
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
  modes: ["plan", "ask"],
  providers: [
    {
      provider: "claude",
      available: true,
      models: [
        { id: "opus", label: "Opus" },
        { id: "sonnet", label: "Sonnet" },
      ],
    },
  ],
};

// serve answers the agent catalog, then each other call with the next
// queued response. The catalog's load is not counted among the calls.
function serve(answers: Response[]) {
  const calls: Call[] = [];
  const fetchMock = vi.fn(
    async (input: RequestInfo | URL, init?: RequestInit) => {
      const method = init?.method ?? "GET";
      if (method === "GET" && String(input) === "/api/agents") {
        return json(200, catalog);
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

function renderPage(projects: Project[], over: { error?: "internal" } = {}) {
  const events: Answer[] = [];
  const onBack = vi.fn();
  const view = render(
    <ProjectsPage
      projects={projects}
      loaded
      error={over.error ?? null}
      onEvent={(e) => events.push(e)}
      nav={<span>nav</span>}
      onBack={onBack}
    />,
  );
  return { events, onBack, view };
}

beforeEach(() => {
  resetCatalog();
  serve([]);
});

afterEach(() => {
  vi.unstubAllGlobals();
});

describe("ProjectsPage", () => {
  it("lists projects with their repositories and sandbox", () => {
    const { onBack } = renderPage([
      project(),
      project(
        { id: "p2", name: "lab" },
        { state: "failed", errorCode: "sandbox_network_missing" },
      ),
    ]);
    expect(screen.getByRole("heading", { name: en.title })).toBeInTheDocument();
    const apps = screen.getByRole("article", { name: "apps" });
    expect(within(apps).getByText("AP")).toHaveClass("pbadge");
    expect(within(apps).getByText(en.sandboxWarm)).toBeInTheDocument();
    expect(within(apps).getByText("2 repositories")).toBeInTheDocument();
    expect(within(apps).getByText("trick77/toolkit")).toBeInTheDocument();
    expect(within(apps).getByText("26.11.2026")).toBeInTheDocument();
    expect(within(apps).getByText("0.1.0-abc")).toBeInTheDocument();
    expect(
      within(apps).getByRole("button", { name: en.stop }),
    ).toBeInTheDocument();
    expect(within(apps).queryByRole("button", { name: en.start })).toBeNull();
    const lab = screen.getByRole("article", { name: "lab" });
    expect(within(lab).getByText(en.sandboxFailed)).toBeInTheDocument();
    expect(
      within(lab).getByText(errors.sandbox_network_missing),
    ).toBeInTheDocument();
    expect(within(lab).getByText(en.never)).toBeInTheDocument();
    expect(
      within(lab).getByRole("button", { name: en.start }),
    ).toBeInTheDocument();
    fireEvent.click(
      screen.getByRole("button", { name: resources.en.shell.backToSession }),
    );
    expect(onBack).toHaveBeenCalled();
  });

  it("says a setup or stop left behind and offers start, rebuild and delete", () => {
    // Nothing runs (not busy): the operation did not finish.
    for (const [state, text] of [
      ["setup", en.staleSetup],
      ["stopping", en.staleStop],
    ] as const) {
      const { view } = renderPage([project({}, { state })]);
      const card = screen.getByRole("article", { name: "apps" });
      expect(within(card).getByRole("status")).toHaveTextContent(text);
      expect(within(card).getByRole("status")).toHaveClass("failed");
      expect(
        within(card)
          .getAllByRole("button")
          .map((b) => b.textContent || b.getAttribute("aria-label")),
      ).toEqual(["Rename apps", en.start, en.rebuild, en.delete]);
      view.unmount();
    }
  });

  it("shows what runs while busy and offers nothing that would wait", () => {
    for (const [state, text] of [
      ["setup", en.busySetup],
      ["none", en.busySetup],
      ["stopping", en.busyStopping],
      ["deleting", en.busyDeleting],
      ["warm", en.busyWorking],
    ] as const) {
      const { view } = renderPage([project({}, { state, busy: true })]);
      const card = screen.getByRole("article", { name: "apps" });
      expect(within(card).getByRole("status")).toHaveTextContent(text);
      expect(within(card).getByRole("status")).toHaveClass("busy");
      // A rename does not touch the sandbox: offered unless the project goes.
      expect(
        within(card)
          .queryAllByRole("button")
          .map((b) => b.getAttribute("aria-label")),
      ).toEqual(state === "deleting" ? [] : ["Rename apps"]);
      expect(within(card).getByText(en.busyNote)).toBeInTheDocument();
      view.unmount();
    }
  });

  it("drops an open confirmation once the sandbox turns busy", () => {
    const { view, events } = renderPage([project()]);
    fireEvent.click(screen.getByRole("button", { name: en.delete }));
    expect(screen.getByRole("alertdialog")).toBeInTheDocument();
    view.rerender(
      <ProjectsPage
        projects={[project({}, { state: "warm", busy: true })]}
        loaded
        error={null}
        onEvent={(e) => events.push(e)}
        nav={null}
      />,
    );
    expect(screen.queryByRole("alertdialog")).toBeNull();
    // Busy over: the confirmation does not come back on its own.
    view.rerender(
      <ProjectsPage
        projects={[project()]}
        loaded
        error={null}
        onEvent={(e) => events.push(e)}
        nav={null}
      />,
    );
    expect(screen.queryByRole("alertdialog")).toBeNull();
    expect(screen.getByRole("button", { name: en.delete })).toBeVisible();
  });

  it("says sandbox_busy when an operation began meanwhile", async () => {
    serve([json(409, { code: "sandbox_busy" })]);
    renderPage([project({}, { state: "setup" })]);
    fireEvent.click(screen.getByRole("button", { name: en.delete }));
    await act(async () => {
      fireEvent.click(
        screen.getByRole("button", { name: en.confirmDeleteAction }),
      );
    });
    expect(screen.getByRole("alert")).toHaveTextContent(errors.sandbox_busy);
  });

  it("offers the delete again for a project left deleting", () => {
    renderPage([project({}, { state: "deleting" })]);
    const card = screen.getByRole("article", { name: "apps" });
    expect(
      within(card)
        .getAllByRole("button")
        .map((b) => b.textContent),
    ).toEqual([en.delete]);
  });

  it("shows an empty list and a failed load", () => {
    const { view } = renderPage([]);
    expect(screen.getByText(en.empty)).toBeInTheDocument();
    view.unmount();
    renderPage([], { error: "internal" });
    expect(screen.getByRole("alert")).toHaveTextContent(errors.internal);
  });

  it("starts and stops a sandbox and leaves its state to the stream", async () => {
    const calls = serve([
      json(202, { state: "setup" }),
      json(202, { state: "stopped" }),
    ]);
    const { events, view } = renderPage([project({}, { state: "stopped" })]);
    await act(async () => {
      fireEvent.click(screen.getByRole("button", { name: en.start }));
    });
    view.rerender(
      <ProjectsPage
        projects={[project()]}
        loaded
        error={null}
        onEvent={(e) => events.push(e)}
        nav={null}
      />,
    );
    await act(async () => {
      fireEvent.click(screen.getByRole("button", { name: en.stop }));
    });
    expect(calls.map((c) => c.url)).toEqual([
      "/api/projects/p1/sandbox/start",
      "/api/projects/p1/sandbox/stop",
    ]);
    // The answers' sandboxes may be older than what the stream has shown:
    // they are not applied.
    expect(events).toEqual([]);
    expect(
      screen.queryByRole("button", { name: resources.en.shell.backToSession }),
    ).toBeNull();
  });

  it("asks before a rebuild and says why one is refused", async () => {
    const calls = serve([json(409, { code: "project_has_sessions" })]);
    renderPage([project()]);
    fireEvent.click(screen.getByRole("button", { name: en.rebuild }));
    const ask = screen.getByRole("alertdialog");
    expect(ask).toHaveTextContent("Rebuild the sandbox of apps");
    fireEvent.click(within(ask).getByRole("button", { name: en.cancel }));
    expect(screen.queryByRole("alertdialog")).toBeNull();
    expect(calls).toHaveLength(0);
    fireEvent.click(screen.getByRole("button", { name: en.rebuild }));
    await act(async () => {
      fireEvent.click(
        screen.getByRole("button", { name: en.confirmRebuildAction }),
      );
    });
    expect(calls[0]).toMatchObject({
      method: "POST",
      url: "/api/projects/p1/sandbox/rebuild",
    });
    expect(screen.getByRole("alert")).toHaveTextContent(
      errors.project_has_sessions,
    );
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
        nav={null}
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
    const calls = serve([json(204)]);
    const { events } = renderPage([project()]);
    fireEvent.click(screen.getByRole("button", { name: en.delete }));
    expect(screen.getByRole("alertdialog")).toHaveTextContent("Delete apps?");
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

  it("creates a project and hands it on, the form closed", async () => {
    const created = project({ id: "p9", name: "cli" }, { state: "setup" });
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
    const renamed = project({ name: "tools" });
    const calls = serve([json(200, renamed)]);
    const { events } = renderPage([project()]);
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
        set: ["name"],
        was: { name: "apps" },
      },
    ]);
    expect(screen.queryByRole("textbox")).toBeNull();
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
    expect(screen.getByRole("alert").textContent).toBe(errors.internal);
    fireEvent.change(input, { target: { value: "   " } });
    fireEvent.submit(input);
    expect(screen.getByRole("alert").textContent).toBe(en.invalidName);
  });

  it("offers no rename while the project is being deleted", () => {
    const { view } = renderPage([project()]);
    fireEvent.click(screen.getByRole("button", { name: "Rename apps" }));
    expect(screen.getByRole("textbox")).toBeInTheDocument();
    view.rerender(
      <ProjectsPage
        projects={[project({}, { state: "deleting", busy: true })]}
        loaded
        error={null}
        onEvent={() => {}}
        nav={<span>nav</span>}
      />,
    );
    expect(screen.queryByRole("textbox")).toBeNull();
    expect(screen.queryByRole("button", { name: "Rename apps" })).toBeNull();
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
      serve([json(500, { code: "internal" }), json(200, project())]);
      await act(async () => {
        renderPage([project({ defaultModel: "sonnet" })]);
      });
      await act(async () => {
        fireEvent.change(select(), { target: { value: "opus" } });
      });
      expect(select()).toHaveValue("sonnet");
      const alert = screen.getByRole("alert");
      expect(alert.textContent).toBe(errors.internal);
      // Its own line, right below the facts.
      expect(alert.previousElementSibling?.tagName).toBe("DL");
      // The next change clears it.
      await act(async () => {
        fireEvent.change(select(), { target: { value: "" } });
      });
      expect(screen.queryByRole("alert")).toBeNull();
    });

    it("keeps its error apart from the card's other one", async () => {
      serve([
        json(500, { code: "internal" }),
        json(409, { code: "sandbox_busy" }),
        json(200, project({ defaultModel: "opus" })),
      ]);
      await act(async () => {
        renderPage([project({}, { state: "stopped" })]);
      });
      await act(async () => {
        fireEvent.change(select(), { target: { value: "opus" } });
      });
      // A sandbox action does not clear the model's error.
      await act(async () => {
        fireEvent.click(screen.getByRole("button", { name: en.start }));
      });
      expect(screen.getAllByRole("alert").map((a) => a.textContent)).toEqual([
        errors.internal,
        errors.sandbox_busy,
      ]);
      // A model change clears its own error only.
      await act(async () => {
        fireEvent.change(select(), { target: { value: "opus" } });
      });
      expect(screen.getAllByRole("alert").map((a) => a.textContent)).toEqual([
        errors.sandbox_busy,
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
          nav={null}
        />,
      );
      expect(select()).toHaveValue("sonnet");
    });

    it("is absent while the project is being deleted", async () => {
      await act(async () => {
        renderPage([project({}, { state: "deleting", busy: true })]);
      });
      expect(screen.queryByRole("combobox")).toBeNull();
      expect(screen.queryByText(en.defaultModel)).toBeNull();
    });
  });
});
