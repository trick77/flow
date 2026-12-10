import { act, fireEvent, render, screen, within } from "@testing-library/react";

import type { AgentCatalog } from "../api/types.gen";
import { resources } from "../i18n/resources";
import { json, routeFetch } from "../test/routeFetch";
import type { BackgroundTask } from "../timeline/fold";
import { OpenSession } from "../timeline/SessionLink";
import { BackgroundChip, type RunningChild } from "./BackgroundChip";
import { STOP_PENDING_MS } from "./catalog";

const en = resources.en.composer;
const SEP = " · ";
const INTERRUPT = "POST /api/sessions/s1/interrupt";
const OUTPUT = "GET /api/sessions/s1/tasks/sh1/output";

const shell: BackgroundTask = {
  taskId: "sh1",
  rowKey: "r1",
  kind: "shell",
  label: "Dev server for the preview",
  command: "npm --prefix ui run dev",
  startedAt: "2026-12-07T10:00:00Z",
  hasOutput: true,
  provider: "claude",
};
const review: BackgroundTask = {
  taskId: "wf1",
  rowKey: "r2",
  kind: "workflow",
  label: "review-changes",
  startedAt: "2026-12-07T10:10:00Z",
  activity: { tool: "Read", text: "backend/internal/eventlog/reader.go" },
  toolUses: 14,
  hasOutput: false,
  provider: "claude",
};
const second: BackgroundTask = {
  ...review,
  taskId: "wf2",
  rowKey: "r3",
  label: "lint",
  activity: undefined,
  toolUses: undefined,
};
const job: BackgroundTask = {
  taskId: "oc1",
  rowKey: "r4",
  kind: "job",
  label: "opencode job",
  hasOutput: false,
  provider: "opencode",
};
const implementer: BackgroundTask = {
  taskId: "ag1",
  rowKey: "r5",
  kind: "agent",
  label: "Write the fix",
  agentType: "implementer",
  startedAt: "2026-12-07T10:09:00Z",
  activity: { tool: "Edit" },
  toolUses: 7,
  hasOutput: false,
  provider: "claude",
  foreground: true,
};

const catalog: AgentCatalog = {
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
      models: [{ id: "claude-opus-5-5", label: "Opus 5.5" }],
    },
    {
      provider: "opencode",
      available: true,
      capabilities: {
        taskStop: true,
        taskStopInTurn: false,
        autoAsks: false,
        planApproval: false,
        steer: false,
      },
      models: [{ id: "deepseek/deepseek-flash", label: "DeepSeek Flash" }],
    },
  ],
  modes: ["plan", "auto"],
};

const chip = () => screen.getByRole("button", { name: /^Running tasks:/ });

function open() {
  fireEvent.click(chip());
  return screen.getByRole("dialog");
}

describe("BackgroundChip", () => {
  beforeEach(() => {
    vi.useFakeTimers({ toFake: ["Date"] });
    vi.setSystemTime(new Date("2026-12-07T10:12:05Z"));
  });
  afterEach(() => {
    vi.useRealTimers();
    vi.unstubAllGlobals();
  });

  it("caps its popover to the room above the composer", () => {
    // jsdom has no layout: the composer's top at 300, the popover 8px above
    // it, its CSS height 400px.
    const rect = (top: number, bottom: number) =>
      ({ top, bottom, left: 0, right: 0, width: 0, height: 0 }) as DOMRect;
    vi.spyOn(HTMLElement.prototype, "offsetParent", "get").mockImplementation(
      function (this: HTMLElement) {
        return this.parentElement?.closest(".composer") ?? null;
      },
    );
    vi.spyOn(HTMLElement.prototype, "getBoundingClientRect").mockImplementation(
      function (this: HTMLElement) {
        if (this.classList.contains("composer")) return rect(300, 600);
        if (this.classList.contains("bg-pop")) return rect(0, 292);
        return rect(0, 0);
      },
    );
    const real = window.getComputedStyle;
    vi.spyOn(window, "getComputedStyle").mockImplementation((el, pseudo) =>
      el instanceof HTMLElement && el.classList.contains("bg-pop")
        ? ({ maxHeight: el.style.maxHeight || "400px" } as CSSStyleDeclaration)
        : real(el, pseudo),
    );
    try {
      render(
        <div className="composer">
          <BackgroundChip sessionId="s1" tasks={[shell]} turnOpen={false} />
        </div>,
      );
      // 300 - 14 (the room's gap) - 8 (the popover's gap).
      expect(open().style.maxHeight).toBe("278px");
    } finally {
      vi.restoreAllMocks();
    }
  });

  it("shows nothing while no task runs", () => {
    const { container } = render(
      <BackgroundChip sessionId="s1" tasks={[]} turnOpen={false} />,
    );
    expect(container).toBeEmptyDOMElement();
  });

  it("names the tasks by kind and opens their list", () => {
    render(
      <BackgroundChip
        sessionId="s1"
        tasks={[shell, review, second]}
        turnOpen={false}
      />,
    );
    const summary = `1 shell${SEP}2 workflows`;
    expect(chip()).toHaveAccessibleName(`Running tasks: ${summary}`);
    // The number alone is for phones (CSS shows one or the other).
    expect(chip().textContent).toBe(`${summary}3`);
    expect(chip()).toHaveAttribute("aria-expanded", "false");
    expect(chip()).toHaveAttribute("aria-haspopup", "dialog");

    const pop = open();
    expect(chip()).toHaveAttribute("aria-expanded", "true");
    expect(pop).toHaveAccessibleName("3 running");
    expect(within(pop).getByText("3 running")).toBeInTheDocument();
    const rows = within(pop).getAllByRole("listitem");
    expect(rows).toHaveLength(3);
    expect(rows[0]).toHaveTextContent("ShellDev server for the preview");
    expect(rows[0]).toHaveTextContent("npm --prefix ui run dev");
    expect(rows[0]).toHaveTextContent("12m 05s");
    expect(rows[1]).toHaveTextContent("Workflowreview-changes");
    expect(rows[1]).toHaveTextContent("Read");
    expect(rows[1]).toHaveTextContent("backend/internal/eventlog/reader.go");
    expect(rows[1]).toHaveTextContent("· 14 tool uses");
    expect(rows[1]).toHaveTextContent("2m 05s");
  });

  it("stops one task, and all of them one by one", async () => {
    const calls = routeFetch({ [INTERRUPT]: json(204) });
    render(
      <BackgroundChip
        sessionId="s1"
        tasks={[shell, review]}
        turnOpen={false}
      />,
    );
    const pop = open();
    const stop = within(pop).getByRole("button", {
      name: "Stop review-changes",
    });
    await act(async () => fireEvent.click(stop));
    expect(calls.map((c) => c.body)).toEqual([{ taskId: "wf1" }]);
    expect(stop).toBeDisabled();

    const stopAll = within(pop).getByRole("button", { name: en.bgStopAllAria });
    expect(stopAll).toHaveTextContent(/^Stop all$/);
    await act(async () => fireEvent.click(stopAll));
    // The one already stopping is not asked again.
    expect(calls.map((c) => c.body)).toEqual([
      { taskId: "wf1" },
      { taskId: "sh1" },
    ]);
    expect(stopAll).toBeInTheDocument();
    expect(stopAll).toBeDisabled();
  });

  it("offers no stop for a task the agent cannot stop, nor a stop all beside it", async () => {
    const calls = routeFetch({ [INTERRUPT]: json(204) });
    render(
      <BackgroundChip
        sessionId="s1"
        tasks={[shell, { ...review, noStop: true }]}
        turnOpen={false}
      />,
    );
    const pop = open();
    const [shellRow, noStopRow] = within(pop).getAllByRole("listitem");
    expect(within(noStopRow).queryByRole("button")).toBeNull();
    expect(
      within(pop).queryByRole("button", { name: en.bgStopAllAria }),
    ).toBeNull();
    await act(async () =>
      fireEvent.click(
        within(shellRow).getByRole("button", {
          name: "Stop Dev server for the preview",
        }),
      ),
    );
    expect(calls.map((c) => c.body)).toEqual([{ taskId: "sh1" }]);
  });

  it("offers no stop at all when no task can be stopped", () => {
    render(
      <BackgroundChip
        sessionId="s1"
        tasks={[{ ...review, noStop: true }]}
        turnOpen={false}
      />,
    );
    const pop = open();
    expect(within(pop).queryByRole("button", { name: /^Stop/ })).toBeNull();
    expect(
      within(pop).queryByRole("button", { name: en.bgStopAllAria }),
    ).toBeNull();
  });

  it("lists a foreground agent beside a shell, without a stop", async () => {
    const calls = routeFetch({ [INTERRUPT]: json(204) });
    render(
      <BackgroundChip
        sessionId="s1"
        tasks={[shell, implementer]}
        turnOpen
        catalog={catalog}
      />,
    );
    expect(chip()).toHaveAccessibleName(`Running tasks: 1 shell${SEP}1 agent`);
    const pop = open();
    const [shellRow, row] = within(pop).getAllByRole("listitem");
    expect(row).toHaveTextContent("implementerWrite the fix");
    expect(row).toHaveTextContent("Edit");
    expect(row).toHaveTextContent("· 7 tool uses");
    expect(row).toHaveTextContent("3m 05s");
    expect(within(row).queryByRole("button")).toBeNull();
    expect(
      within(pop).queryByRole("button", { name: en.bgStopAllAria }),
    ).toBeNull();
    await act(async () =>
      fireEvent.click(
        within(shellRow).getByRole("button", {
          name: "Stop Dev server for the preview",
        }),
      ),
    );
    expect(calls.map((c) => c.body)).toEqual([{ taskId: "sh1" }]);
  });

  it("names a long agent type in full in its title, beside the label", () => {
    const agentType = "pr-review-toolkit:silent-failure-hunter";
    render(
      <BackgroundChip
        sessionId="s1"
        tasks={[shell, { ...implementer, agentType }]}
        turnOpen
        catalog={catalog}
      />,
    );
    const rows = within(open()).getAllByRole("listitem");
    expect(within(rows[0]).getByText("Shell")).not.toHaveAttribute("title");
    expect(within(rows[1]).getByTitle(agentType)).toHaveTextContent(agentType);
    expect(within(rows[1]).getByText("Write the fix")).toBeInTheDocument();
  });

  it("offers no stop all for foreground agents alone", () => {
    render(
      <BackgroundChip
        sessionId="s1"
        tasks={[implementer]}
        turnOpen
        catalog={catalog}
      />,
    );
    expect(within(open()).queryByRole("button")).toBeNull();
  });

  it("keeps the row and offers a stop once the agent runs in the background", () => {
    const { rerender } = render(
      <BackgroundChip
        sessionId="s1"
        tasks={[implementer]}
        turnOpen
        catalog={catalog}
      />,
    );
    const pop = open();
    const row = within(pop).getByRole("listitem");
    // No button on the row, no stop in the header.
    expect(within(row).queryByRole("button")).toBeNull();
    expect(within(pop).queryByRole("button", { name: /^Stop/ })).toBeNull();
    rerender(
      <BackgroundChip
        sessionId="s1"
        tasks={[{ ...implementer, foreground: undefined }]}
        turnOpen
        catalog={catalog}
      />,
    );
    expect(screen.getByRole("listitem")).toBe(row);
    expect(
      within(row).getByRole("button", { name: "Stop Write the fix" }),
    ).toBeInTheDocument();
    expect(
      within(pop).getByRole("button", { name: en.bgStopAllAria }),
    ).toHaveTextContent(/^Stop all$/);
  });

  it("shows a failed stop and lets it be tried again", async () => {
    routeFetch({ [INTERRUPT]: json(503, { code: "sandbox_unavailable" }) });
    render(<BackgroundChip sessionId="s1" tasks={[shell]} turnOpen={false} />);
    const pop = open();
    const stop = within(pop).getByRole("button", {
      name: "Stop Dev server for the preview",
    });
    await act(async () => fireEvent.click(stop));
    expect(within(pop).getByRole("alert")).toHaveTextContent(
      resources.en.errors.sandbox_unavailable,
    );
    expect(stop).toBeEnabled();
  });

  it("offers no stop during the owner's turn for an agent without taskStopInTurn", async () => {
    const calls = routeFetch({ [INTERRUPT]: json(204) });
    const { rerender } = render(
      <BackgroundChip
        sessionId="s1"
        tasks={[job]}
        turnOpen
        catalog={catalog}
      />,
    );
    let pop = open();
    expect(within(pop).queryByRole("button", { name: /^Stop/ })).toBeNull();
    expect(
      within(pop).queryByRole("button", { name: en.bgStopAllAria }),
    ).toBeNull();

    rerender(
      <BackgroundChip
        sessionId="s1"
        tasks={[job, shell]}
        turnOpen
        catalog={catalog}
      />,
    );
    pop = screen.getByRole("dialog");
    expect(
      within(pop).queryByRole("button", { name: en.bgStopAllAria }),
    ).toBeNull();
    expect(
      within(pop).queryByRole("button", { name: "Stop opencode job" }),
    ).toBeNull();
    await act(async () =>
      fireEvent.click(
        within(pop).getByRole("button", {
          name: "Stop Dev server for the preview",
        }),
      ),
    );
    expect(calls.map((c) => c.body)).toEqual([{ taskId: "sh1" }]);

    rerender(
      <BackgroundChip
        sessionId="s1"
        tasks={[job]}
        turnOpen={false}
        catalog={catalog}
      />,
    );
    expect(
      within(screen.getByRole("dialog")).getByRole("button", {
        name: "Stop opencode job",
      }),
    ).toBeInTheDocument();
  });

  it("offers no stop during the owner's turn while the catalog is unknown", () => {
    const { rerender } = render(
      <BackgroundChip sessionId="s1" tasks={[shell]} turnOpen />,
    );
    expect(within(open()).queryByRole("button", { name: /^Stop/ })).toBeNull();
    // No turn open: every agent acts on it.
    rerender(
      <BackgroundChip sessionId="s1" tasks={[shell]} turnOpen={false} />,
    );
    expect(
      within(screen.getByRole("dialog")).getByRole("button", {
        name: "Stop Dev server for the preview",
      }),
    ).toBeInTheDocument();
  });

  it("takes the session's agent for a task that names none", () => {
    const anon: BackgroundTask = { ...job, provider: undefined };
    const { rerender } = render(
      <BackgroundChip
        sessionId="s1"
        tasks={[anon]}
        turnOpen
        catalog={catalog}
        provider="opencode"
      />,
    );
    expect(within(open()).queryByRole("button", { name: /^Stop/ })).toBeNull();
    rerender(
      <BackgroundChip
        sessionId="s1"
        tasks={[anon]}
        turnOpen
        catalog={catalog}
        provider="claude"
      />,
    );
    expect(
      within(screen.getByRole("dialog")).getByRole("button", {
        name: "Stop opencode job",
      }),
    ).toBeInTheDocument();
  });

  it("offers no stop where the agent declares no taskStop", () => {
    const none: AgentCatalog = {
      ...catalog,
      providers: catalog.providers.map((p) => ({
        ...p,
        capabilities: { ...p.capabilities, taskStop: false },
      })),
    };
    render(
      <BackgroundChip
        sessionId="s1"
        tasks={[job]}
        turnOpen={false}
        catalog={none}
      />,
    );
    const pop = open();
    expect(within(pop).queryByRole("button", { name: /^Stop/ })).toBeNull();
  });

  it("stops an OpenCode task while only a turn the agent began is open", async () => {
    const calls = routeFetch({ [INTERRUPT]: json(204) });
    render(
      <BackgroundChip
        sessionId="s1"
        tasks={[job, shell]}
        turnOpen
        turnOrigin="provider"
        catalog={catalog}
      />,
    );
    const pop = open();
    expect(
      within(pop).getByRole("button", { name: "Stop opencode job" }),
    ).toBeInTheDocument();
    await act(async () =>
      fireEvent.click(
        within(pop).getByRole("button", { name: en.bgStopAllAria }),
      ),
    );
    expect(calls.map((c) => c.body)).toEqual([
      { taskId: "oc1" },
      { taskId: "sh1" },
    ]);
  });

  it("forgets a stop once its task left the list", async () => {
    routeFetch({ [INTERRUPT]: json(204) });
    const { rerender } = render(
      <BackgroundChip
        sessionId="s1"
        tasks={[shell, review]}
        turnOpen={false}
      />,
    );
    const pop = open();
    const stop = () =>
      within(screen.getByRole("dialog")).getByRole("button", {
        name: "Stop review-changes",
      });
    await act(async () => fireEvent.click(stop()));
    expect(stop()).toBeDisabled();
    rerender(
      <BackgroundChip sessionId="s1" tasks={[shell]} turnOpen={false} />,
    );
    expect(within(pop).getAllByRole("listitem")).toHaveLength(1);
    // The same id listed again (a new run) has a live stop.
    rerender(
      <BackgroundChip
        sessionId="s1"
        tasks={[shell, review]}
        turnOpen={false}
      />,
    );
    expect(stop()).toBeEnabled();
  });

  it("lets a stop the provider did not carry out be tried again after a while", async () => {
    vi.useFakeTimers();
    vi.setSystemTime(new Date("2026-12-07T10:12:05Z"));
    const calls = routeFetch({ [INTERRUPT]: json(204) });
    render(<BackgroundChip sessionId="s1" tasks={[review]} turnOpen={false} />);
    open();
    const stop = () =>
      within(screen.getByRole("dialog")).getByRole("button", {
        name: "Stop review-changes",
      });
    await act(async () => {
      fireEvent.click(stop());
      await vi.advanceTimersByTimeAsync(0);
    });
    expect(stop()).toBeDisabled();
    await act(async () => {
      await vi.advanceTimersByTimeAsync(STOP_PENDING_MS - 1);
    });
    expect(stop()).toBeDisabled();
    await act(async () => {
      await vi.advanceTimersByTimeAsync(1);
    });
    expect(stop()).toBeEnabled();
    await act(async () => fireEvent.click(stop()));
    expect(calls).toHaveLength(2);
  });

  it("closes on Escape, back to the chip, and on a click outside", () => {
    render(
      <div>
        <button type="button">outside</button>
        <BackgroundChip sessionId="s1" tasks={[shell]} turnOpen={false} />
      </div>,
    );
    const pop = open();
    fireEvent.keyDown(within(pop).getAllByRole("button")[0], {
      key: "Escape",
    });
    expect(screen.queryByRole("dialog")).toBeNull();
    expect(chip()).toHaveFocus();

    open();
    fireEvent.mouseDown(screen.getByRole("button", { name: "outside" }));
    expect(screen.queryByRole("dialog")).toBeNull();
  });

  const stopAllFocus = () => {
    const shells = [
      shell,
      { ...shell, taskId: "sh2", rowKey: "r6", label: "Watch the tests" },
    ];
    const { rerender } = render(
      <BackgroundChip
        sessionId="s1"
        tasks={shells}
        turnOpen
        catalog={catalog}
      />,
    );
    const pop = open();
    const addAgent = () => {
      rerender(
        <BackgroundChip
          sessionId="s1"
          tasks={[...shells, implementer]}
          turnOpen
          catalog={catalog}
        />,
      );
      expect(
        within(pop).queryByRole("button", { name: en.bgStopAllAria }),
      ).toBeNull();
    };
    return { pop, addAgent };
  };

  it("gives the chip the focus of a stop all that goes away", () => {
    const { pop, addAgent } = stopAllFocus();
    const stopAll = within(pop).getByRole("button", { name: en.bgStopAllAria });
    act(() => stopAll.focus());
    expect(stopAll).toHaveFocus();
    addAgent();
    expect(chip()).toHaveFocus();
    fireEvent.keyDown(chip(), { key: "Escape" });
    expect(screen.queryByRole("dialog")).toBeNull();
  });

  it("leaves the focus elsewhere when the stop all goes away", () => {
    const { pop, addAgent } = stopAllFocus();
    const stop = within(pop).getByRole("button", {
      name: "Stop Watch the tests",
    });
    act(() =>
      within(pop).getByRole("button", { name: en.bgStopAllAria }).focus(),
    );
    act(() => stop.focus());
    addAgent();
    expect(stop).toHaveFocus();
  });

  describe("with running children", () => {
    const kid: RunningChild = {
      id: "c1",
      title: "Update loom",
      startedAt: "2026-12-07T10:10:00Z",
    };
    const kid2: RunningChild = { id: "c2", title: "Update ship" };
    const KID = "POST /api/sessions/c1/interrupt";
    const KID2 = "POST /api/sessions/c2/interrupt";

    it("shows with children alone and counts them as agents", () => {
      const { container, rerender } = render(
        <BackgroundChip
          sessionId="s1"
          tasks={[]}
          runningChildren={[kid, kid2]}
          turnOpen={false}
        />,
      );
      expect(chip()).toHaveAccessibleName("Running tasks: 2 agents");
      const pop = open();
      expect(pop).toHaveAccessibleName("2 running");
      const rows = within(pop).getAllByRole("listitem");
      expect(rows[0]).toHaveTextContent("AgentUpdate loom");
      expect(rows[0]).toHaveTextContent("2m 05s");
      rerender(
        <BackgroundChip
          sessionId="s1"
          tasks={[implementer]}
          runningChildren={[kid]}
          turnOpen
        />,
      );
      expect(chip()).toHaveAccessibleName("Running tasks: 2 agents");
      rerender(<BackgroundChip sessionId="s1" tasks={[]} turnOpen={false} />);
      expect(container).toBeEmptyDOMElement();
    });

    it("opens a child from its row and closes", () => {
      const openSession = vi.fn();
      render(
        <OpenSession.Provider value={openSession}>
          <BackgroundChip
            sessionId="s1"
            tasks={[]}
            runningChildren={[kid]}
            turnOpen={false}
          />
        </OpenSession.Provider>,
      );
      fireEvent.click(within(open()).getByTitle("Open Update loom"));
      expect(openSession).toHaveBeenCalledWith("c1");
      expect(screen.queryByRole("dialog")).toBeNull();
    });

    it("interrupts the child itself, whatever the agent can stop", async () => {
      const calls = routeFetch({ [KID]: json(204) });
      const view = (children: RunningChild[]) => (
        <BackgroundChip
          sessionId="s1"
          tasks={[]}
          runningChildren={children}
          turnOpen
          catalog={catalog}
          provider="opencode"
        />
      );
      const { rerender } = render(view([kid, kid2]));
      open();
      const stop = () =>
        screen.getByRole("button", { name: "Stop Update loom" });
      await act(async () => fireEvent.click(stop()));
      expect(calls.map((c) => [c.url, c.body])).toEqual([
        ["/api/sessions/c1/interrupt", undefined],
      ]);
      expect(stop()).toBeDisabled();
      // Gone from the list and back: it runs again.
      rerender(view([kid2]));
      rerender(view([kid, kid2]));
      expect(stop()).toBeEnabled();
    });

    it("stops them with Stop all", async () => {
      const calls = routeFetch({
        [INTERRUPT]: json(204),
        [KID]: json(204),
        [KID2]: json(204),
      });
      render(
        <BackgroundChip
          sessionId="s1"
          tasks={[review]}
          runningChildren={[kid, kid2]}
          turnOpen={false}
        />,
      );
      const all = within(open()).getByRole("button", {
        name: en.bgStopAllAria,
      });
      await act(async () => fireEvent.click(all));
      expect(calls.map((c) => [c.url, c.body])).toEqual([
        ["/api/sessions/s1/interrupt", { taskId: "wf1" }],
        ["/api/sessions/c1/interrupt", undefined],
        ["/api/sessions/c2/interrupt", undefined],
      ]);
      expect(all).toBeDisabled();
    });
  });

  it("goes away with the last task", () => {
    const { rerender, container } = render(
      <BackgroundChip sessionId="s1" tasks={[review]} turnOpen={false} />,
    );
    open();
    rerender(<BackgroundChip sessionId="s1" tasks={[]} turnOpen={false} />);
    expect(container).toBeEmptyDOMElement();
    rerender(
      <BackgroundChip sessionId="s1" tasks={[review]} turnOpen={false} />,
    );
    expect(screen.queryByRole("dialog")).toBeNull();
  });

  it("opens a shell's output and goes back to the list", async () => {
    routeFetch({
      [OUTPUT]: json(200, {
        data: btoa("ready on :5173\n"),
        offset: 0,
        size: 15,
        truncated: false,
      }),
    });
    render(
      <BackgroundChip
        sessionId="s1"
        tasks={[shell, review]}
        turnOpen={false}
      />,
    );
    const pop = open();
    // A workflow has no output to open: its stop is its one button.
    const workflowRow = within(pop).getAllByRole("listitem")[1];
    expect(
      within(workflowRow)
        .getAllByRole("button")
        .map((b) => b.getAttribute("aria-label")),
    ).toEqual(["Stop review-changes"]);
    await act(async () =>
      fireEvent.click(
        within(pop).getByRole("button", {
          name: /Dev server for the preview.*npm/,
        }),
      ),
    );
    const back = within(pop).getByRole("button", { name: en.bgBack });
    expect(back).toHaveFocus();
    expect(
      within(pop).getByLabelText("Output of Dev server for the preview"),
    ).toHaveTextContent("ready on :5173");
    expect(
      within(pop).getByRole("button", {
        name: "Stop Dev server for the preview",
      }),
    ).toBeInTheDocument();

    fireEvent.click(back);
    expect(within(pop).getAllByRole("listitem")).toHaveLength(2);
    expect(
      within(pop).getByRole("button", {
        name: /Dev server for the preview.*npm/,
      }),
    ).toHaveFocus();
  });

  it("keeps an open output when its task ends last, saying it ended", async () => {
    routeFetch({
      [OUTPUT]: json(200, {
        data: btoa("bye\n"),
        offset: 0,
        size: 4,
        truncated: false,
      }),
    });
    const { rerender } = render(
      <BackgroundChip sessionId="s1" tasks={[shell]} turnOpen={false} />,
    );
    const pop = open();
    await act(async () =>
      fireEvent.click(
        within(pop).getByRole("button", {
          name: /Dev server for the preview.*npm/,
        }),
      ),
    );
    rerender(<BackgroundChip sessionId="s1" tasks={[]} turnOpen={false} />);
    expect(screen.getByRole("dialog")).toBeInTheDocument();
    expect(
      screen.queryByRole("button", { name: /^Running tasks:/ }),
    ).toBeNull();
  });
});
