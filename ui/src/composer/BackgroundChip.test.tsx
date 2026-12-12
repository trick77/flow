import { act, fireEvent, render, screen, within } from "@testing-library/react";

import type { AgentCatalog } from "../api/types.gen";
import { resources } from "../i18n/resources";
import { json, routeFetch } from "../test/routeFetch";
import type { BackgroundTask } from "../timeline/fold";
import { BackgroundChip, type RunningChild } from "./BackgroundChip";

const en = resources.en.composer;
const SEP = `${String.fromCharCode(0x2002)}·${String.fromCharCode(0x2002)}`;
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

  it("interrupts a running child session itself", async () => {
    const kid: RunningChild = {
      id: "c1",
      title: "Update loom",
      startedAt: "2026-12-07T10:10:00Z",
    };
    const kid2: RunningChild = { id: "c2", title: "Update ship" };
    const calls = routeFetch({ "POST /api/sessions/c1/interrupt": json(204) });
    render(
      <BackgroundChip
        sessionId="s1"
        tasks={[]}
        runningChildren={[kid, kid2]}
        turnOpen
        catalog={catalog}
        provider="opencode"
      />,
    );
    expect(chip()).toHaveAccessibleName("Running tasks: 2 agents");
    open();
    const stop = screen.getByRole("button", { name: "Stop Update loom" });
    await act(async () => fireEvent.click(stop));
    expect(calls.map((c) => [c.url, c.body])).toEqual([
      ["/api/sessions/c1/interrupt", undefined],
    ]);
    expect(stop).toBeDisabled();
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

    fireEvent.click(back);
    expect(within(pop).getAllByRole("listitem")).toHaveLength(2);
  });
});
