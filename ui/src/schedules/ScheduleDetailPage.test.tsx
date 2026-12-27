import {
  act,
  fireEvent,
  render,
  screen,
  waitFor,
  within,
} from "@testing-library/react";

import type {
  AppEvent,
  Schedule,
  ScheduleRun,
  SessionSummary,
} from "../api/types.gen";
import { resetCatalog } from "../composer/catalog";
import { formatDateTime } from "../i18n/format";
import { resources } from "../i18n/resources";
import { deployTarget } from "../test/deploys";
import { json, routeFetch } from "../test/routeFetch";
import {
  catalog,
  project,
  run,
  schedule,
  session,
  target,
} from "../test/schedules";
import { ScheduleDetailPage } from "./ScheduleDetailPage";

const en = resources.en.schedules;

const projects = [
  project("pa", "alpha"),
  project("pb", "beta"),
  project("pc", "gamma"),
];

const RUNS = "GET /api/schedules/sc1/runs";

function renderPage(schedules: Schedule[], sessions: SessionSummary[] = []) {
  const handlers = {
    onApply: vi.fn<(e: AppEvent) => void>(),
    onList: vi.fn(),
    onOpenSession: vi.fn(),
    onOpenArchived: vi.fn(),
    onRetry: vi.fn(),
  };
  const page = (list: Schedule[]) => (
    <ScheduleDetailPage
      scheduleId="sc1"
      schedules={list}
      loaded
      error={null}
      projects={projects}
      sessions={sessions}
      catalog={catalog}
      {...handlers}
    />
  );
  const view = render(page(schedules));
  return {
    ...handlers,
    unmount: view.unmount,
    rerender: (next: Schedule[]) => view.rerender(page(next)),
  };
}

const runsOf = (items: ScheduleRun[]) => json(200, { items });
const group = (slotAt: string) =>
  screen.findByRole("group", { name: formatDateTime(new Date(slotAt)) });

describe("ScheduleDetailPage", () => {
  afterEach(() => {
    vi.unstubAllGlobals();
    act(() => resetCatalog());
  });

  it("shows what the schedule is and goes back to the list", async () => {
    routeFetch({ [RUNS]: runsOf([]) });
    const { onList } = renderPage([schedule()]);
    expect(
      screen.getByRole("heading", { name: "Check versions" }),
    ).toBeInTheDocument();
    expect(await screen.findByText(en.runsEmpty)).toBeInTheDocument();
    fireEvent.click(screen.getByRole("button", { name: en.back }));
    expect(onList).toHaveBeenCalledTimes(1);
  });

  it("groups a run of several projects and opens the right session", async () => {
    routeFetch({
      [RUNS]: runsOf([
        run("r2", [
          target({ id: "ta", sessionId: "sa", summary: "Merged 3 PRs." }),
          target({
            id: "tb",
            projectId: "pb",
            projectName: "beta",
            status: "nothing",
            sessionId: "sb",
            sessionArchived: true,
          }),
          target({
            id: "tc",
            projectId: "pc",
            projectName: "gamma",
            status: "failed",
            error: "timeout",
            sessionId: "sc",
          }),
        ]),
      ]),
    });
    const { onOpenSession } = renderPage(
      [schedule({ projectIds: ["pa", "pb", "pc"] })],
      [session({ id: "sa" }), session({ id: "sc", status: "failed" })],
    );
    const g = await group("2026-11-25T05:12:00Z");
    expect(g).toHaveTextContent(
      "3 projects: 1 changed, 1 failed, 1 nothing to do",
    );
    expect(g).toHaveTextContent("Merged 3 PRs.");
    fireEvent.click(
      within(g).getByRole("button", { name: "Open the session in gamma" }),
    );
    expect(onOpenSession).toHaveBeenCalledWith("sc");
  });

  it("shows a project that changed nothing but left something open", async () => {
    const blocked = target({
      id: "ta",
      status: "nothing",
      leftOpen: true,
      summary: "The bump was blocked.",
      sessionId: "sa",
      sessionArchived: true,
    });
    const idle = { status: "nothing", projectId: "pb" } as const;
    routeFetch({
      [RUNS]: runsOf([
        run("r2", [
          blocked,
          target({ ...idle, id: "tb", projectName: "beta" }),
        ]),
        run("r1", [blocked], { slotAt: "2026-11-24T05:12:00Z" }),
      ]),
    });
    renderPage([schedule({ projectIds: ["pa", "pb"] })]);
    const several = await group("2026-11-25T05:12:00Z");
    expect(several).toHaveTextContent(
      "2 projects: 1 left open, 1 nothing to do",
    );
    expect(within(several).getByText(en.statusLeftOpen)).toBeInTheDocument();
    expect(several).toHaveTextContent("The bump was blocked.");
    const one = await group("2026-11-24T05:12:00Z");
    expect(within(one).getByText(en.statusLeftOpen)).toBeInTheDocument();
    expect(within(one).queryByText(en.statusNothing)).toBeNull();
  });

  it("links the spec a run started, also of a project with nothing to do", async () => {
    const quiet = { status: "nothing", sessionArchived: true } as const;
    routeFetch({
      [RUNS]: runsOf([
        run("r1", [
          target({ id: "ta", sessionId: "sa", specSessionId: "spec-a" }),
          target({
            ...quiet,
            id: "tb",
            projectId: "pb",
            sessionId: "sb",
            specSessionId: "spec-b",
          }),
          target({ ...quiet, id: "tc", projectId: "pc", sessionId: "sc" }),
        ]),
      ]),
    });
    const { onOpenSession, onOpenArchived } = renderPage(
      [schedule({ projectIds: ["pa", "pb", "pc"] })],
      [session({ id: "spec-a" })],
    );
    fireEvent.click(
      await screen.findByRole("button", {
        name: "Open the spec started in alpha",
      }),
    );
    expect(onOpenSession).toHaveBeenCalledWith("spec-a");
    fireEvent.click(
      screen.getByRole("button", { name: "Open the spec started in beta" }),
    );
    expect(onOpenArchived).toHaveBeenCalledWith("spec-b");
  });

  it("offers the deploy a run's open session left, and asks no server without one", async () => {
    const calls = routeFetch({
      [RUNS]: runsOf([
        run("r1", [target({ sessionId: "sa", summary: "Released 0.3.92." })]),
      ]),
      "GET /api/deploy/targets": json(200, {
        targets: [
          deployTarget({ projectId: "pa", releasedAt: "2026-11-25T05:20:00Z" }),
        ],
        failed: [],
      }),
    });
    const at = "2026-11-25T05:13:00Z";
    const { unmount } = renderPage(
      [schedule()],
      [session({ id: "sa", course: { steps: [], release: { at } } })],
    );
    expect(await screen.findByText(en.statusReleased)).toBeInTheDocument();
    expect(
      screen.getByRole("button", { name: "Deploy 0.3.92" }),
    ).toBeInTheDocument();
    unmount();
    const before = calls.length;
    renderPage([schedule()], [session({ id: "sa" })]);
    expect(await screen.findByText(en.statusChanged)).toBeInTheDocument();
    expect(screen.queryByText(en.statusReleased)).toBeNull();
    expect(calls.slice(before).map((c) => c.url)).toEqual([
      "/api/schedules/sc1/runs",
    ]);
  });

  it("opens a run's whole sentence and its archived session", async () => {
    routeFetch({
      [RUNS]: runsOf([
        run("r1", [
          target({
            sessionId: "sa",
            sessionArchived: true,
            summary: "Merged and released; the deploy was blocked.",
          }),
        ]),
      ]),
    });
    const { onOpenArchived } = renderPage([schedule()]);
    const sum = await screen.findByRole("button", { name: /^Merged and/ });
    expect(sum).toHaveAttribute("aria-expanded", "false");
    fireEvent.click(sum);
    expect(sum).toHaveAttribute("aria-expanded", "true");
    fireEvent.click(
      screen.getByRole("button", {
        name: "Show the archived session in alpha",
      }),
    );
    expect(onOpenArchived).toHaveBeenCalledWith("sa");
  });

  it("reads the runs again when this schedule changes", async () => {
    const calls = routeFetch({
      [RUNS]: [
        runsOf([run("r1", [target({ summary: "First." })])]),
        runsOf([
          run("r2", [target({ summary: "Second." })], {
            slotAt: "2026-11-26T05:12:00Z",
          }),
        ]),
      ],
    });
    const first = schedule();
    const { rerender } = renderPage([first]);
    expect(await screen.findByText("First.")).toBeInTheDocument();
    // Another schedule's change is none of this page's.
    rerender([first, schedule({ id: "other" })]);
    expect(calls).toHaveLength(1);
    rerender([{ ...first, running: true }]);
    expect(await screen.findByText("Second.")).toBeInTheDocument();
    expect(calls).toHaveLength(2);
  });

  it("pauses and edits from the page", async () => {
    const paused = schedule({ enabled: false, nextRunAt: undefined });
    const calls = routeFetch({
      [RUNS]: runsOf([]),
      "GET /api/agents": json(200, catalog),
      "PATCH /api/schedules/sc1": json(200, paused),
    });
    const { onApply } = renderPage([schedule()]);
    fireEvent.click(screen.getByRole("switch"));
    await waitFor(() =>
      expect(onApply).toHaveBeenCalledWith({
        kind: "schedule.updated",
        schedule: paused,
        scheduleId: "sc1",
      }),
    );
    expect(calls.find((c) => c.method === "PATCH")?.body).toEqual({
      enabled: false,
    });

    fireEvent.click(screen.getByRole("button", { name: en.edit }));
    expect(
      await screen.findByRole("dialog", { name: en.editTitle }),
    ).toBeInTheDocument();
  });

  it("says when the schedule is not there", () => {
    routeFetch({});
    renderPage([schedule({ id: "other" })]);
    expect(screen.getByText(en.notFound)).toBeInTheDocument();
  });
});
