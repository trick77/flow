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
  ErrorCode,
  Schedule,
  ScheduleRun,
  SessionSummary,
} from "../api/types.gen";
import { resetCatalog } from "../composer/catalog";
import { formatDateTime } from "../i18n/format";
import { resources } from "../i18n/resources";
import { Notifications, resetNotices } from "../notify";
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
  project("pd", "delta"),
];

const RUNS = "GET /api/schedules/sc1/runs";

function page(
  schedules: Schedule[],
  sessions: SessionSummary[],
  handlers: {
    onApply: (e: AppEvent) => void;
    onList: () => void;
    onOpenSession: (id: string) => void;
    onRetry: () => void;
  },
  loaded = true,
  error: ErrorCode | null = null,
) {
  return (
    <>
      <ScheduleDetailPage
        scheduleId="sc1"
        schedules={schedules}
        loaded={loaded}
        error={error}
        projects={projects}
        sessions={sessions}
        catalog={catalog}
        {...handlers}
      />
      <Notifications />
    </>
  );
}

function renderPage(
  schedules: Schedule[],
  sessions: SessionSummary[] = [],
  loaded = true,
  error: ErrorCode | null = null,
) {
  const handlers = {
    onApply: vi.fn<(e: AppEvent) => void>(),
    onList: vi.fn(),
    onOpenSession: vi.fn(),
    onRetry: vi.fn(),
  };
  const view = render(page(schedules, sessions, handlers, loaded, error));
  return {
    ...handlers,
    rerender: (next: Schedule[], nextSessions = sessions) =>
      view.rerender(page(next, nextSessions, handlers)),
  };
}

const runsOf = (items: ScheduleRun[]) => json(200, { items });
const group = (slotAt: string) =>
  screen.findByRole("group", { name: formatDateTime(new Date(slotAt)) });

describe("ScheduleDetailPage", () => {
  afterEach(() => {
    vi.unstubAllGlobals();
    act(() => resetNotices());
    act(() => resetCatalog());
  });

  it("shows what the schedule is and goes back to the list", async () => {
    const calls = routeFetch({ [RUNS]: runsOf([]) });
    const { onList } = renderPage([schedule({ projectIds: ["pa", "pb"] })]);
    expect(
      screen.getByRole("heading", { name: "Check versions" }),
    ).toBeInTheDocument();
    expect(document.querySelector(".sch-proj")).toHaveTextContent(
      "ALalphaBEbeta",
    );
    expect(screen.getByText("Daily at 06:12")).toBeInTheDocument();
    expect(screen.getByRole("switch")).toBeChecked();
    expect(await screen.findByText(en.runsEmpty)).toBeInTheDocument();
    expect(calls.map((c) => c.url)).toEqual(["/api/schedules/sc1/runs"]);
    // Several projects: the heading says how a run is split.
    expect(document.querySelector(".sch-runs-h")).toHaveTextContent(
      en.runsPerProject,
    );
    fireEvent.click(screen.getByRole("button", { name: en.back }));
    expect(onList).toHaveBeenCalledTimes(1);
  });

  it("shows a run of one project as one line", async () => {
    routeFetch({
      [RUNS]: runsOf([
        run("r2", [
          target({
            sessionId: "live",
            summary: "Bumped Claude Code to 2.4.3.",
            durationMs: 422_000,
            costUsd: 1.84,
          }),
        ]),
        run(
          "r1",
          [
            target({
              status: "nothing",
              sessionId: "old",
              sessionArchived: true,
              summary: "Both are current.",
              durationMs: 48_000,
              costUsd: 0.11,
            }),
          ],
          { slotAt: "2026-11-24T05:12:00Z", manual: true },
        ),
        run(
          "r0",
          [
            target({
              status: "failed",
              error: "sandbox_unavailable",
              startedAt: undefined,
            }),
          ],
          {
            slotAt: "2026-11-23T05:12:00Z",
          },
        ),
      ]),
    });
    const { onOpenSession } = renderPage(
      [schedule()],
      [session({ id: "live" })],
    );
    const newest = await group("2026-11-25T05:12:00Z");
    expect(newest.querySelectorAll(".sch-run")).toHaveLength(1);
    expect(newest).toHaveTextContent(en.statusChanged);
    expect(newest).toHaveTextContent("Bumped Claude Code to 2.4.3.");
    expect(newest).toHaveTextContent("7m 02s");
    expect(newest).toHaveTextContent("$1.84");
    fireEvent.click(
      within(newest).getByRole("button", {
        name: "Open the session in alpha",
      }),
    );
    expect(onOpenSession).toHaveBeenCalledWith("live");

    // Its session is no longer in the list: nothing to open.
    const quiet = await group("2026-11-24T05:12:00Z");
    expect(quiet).toHaveTextContent(en.statusNothing);
    expect(quiet).toHaveTextContent(en.manual);
    expect(quiet.querySelector(".lnk")).toHaveTextContent(en.sessionArchived);
    expect(within(quiet).queryByRole("button")).toBeNull();

    // Failed before a session existed: why, and nothing to open.
    const failed = await group("2026-11-23T05:12:00Z");
    expect(failed).toHaveTextContent(en.statusFailed);
    expect(failed).toHaveTextContent(resources.en.errors.sandbox_unavailable);
    expect(failed.querySelector(".lnk")).toHaveTextContent(en.noSession);
    expect(failed.querySelectorAll(".num")[0]).toHaveTextContent(en.noValue);
    expect(failed.querySelectorAll(".num")[1]).toHaveTextContent(en.noValue);

    // One project: no word on how a run is split.
    expect(document.querySelector(".sch-runs-h")).toHaveTextContent(/^Runs$/);
  });

  it("groups a run of several projects and folds those with nothing to do", async () => {
    routeFetch({
      [RUNS]: runsOf([
        run("r2", [
          target({
            id: "ta",
            sessionId: "sa",
            summary: "Merged 3 PRs.",
            durationMs: 251_000,
            costUsd: 0.74,
          }),
          target({
            id: "tb",
            projectId: "pb",
            projectName: "beta",
            status: "nothing",
            sessionId: "sb",
            sessionArchived: true,
            costUsd: 0.2,
          }),
          target({
            id: "tc",
            projectId: "pc",
            projectName: "gamma",
            status: "failed",
            error: "timeout",
            sessionId: "sc",
            durationMs: 22_000,
          }),
          target({
            id: "td",
            projectId: "pd",
            projectName: "delta",
            status: "nothing",
            sessionId: "sd",
            sessionArchived: true,
            costUsd: 0.3,
          }),
        ]),
        run(
          "r1",
          [
            target({ id: "ta", status: "nothing", costUsd: 1 }),
            target({
              id: "tb",
              projectId: "pb",
              projectName: "beta",
              status: "nothing",
              costUsd: 2,
            }),
          ],
          {
            slotAt: "2026-11-18T05:12:00Z",
            startedAt: "2026-11-18T05:12:00Z",
            finishedAt: "2026-11-18T05:13:10Z",
          },
        ),
      ]),
    });
    const { onOpenSession } = renderPage(
      [schedule({ projectIds: ["pa", "pb", "pc", "pd"] })],
      [session({ id: "sa" }), session({ id: "sc", status: "failed" })],
    );
    const g = await group("2026-11-25T05:12:00Z");
    const rows = [...g.querySelectorAll<HTMLElement>(".sch-run")];
    // The run, the two that did something, the fold.
    expect(rows).toHaveLength(4);
    const [slot, alpha, gamma, fold] = rows;
    expect(slot).toHaveClass("slot");
    expect(slot).toHaveTextContent(
      "4 projects: 1 changed, 1 failed, 2 nothing to do",
    );
    expect(slot).toHaveTextContent("7m 00s");
    expect(slot).toHaveTextContent("$1.24");

    expect(alpha).toHaveTextContent("alpha");
    expect(alpha).toHaveTextContent(en.statusChanged);
    expect(alpha).toHaveTextContent("Merged 3 PRs.");
    expect(alpha).toHaveTextContent("4m 11s");
    expect(alpha).toHaveTextContent("$0.74");

    expect(gamma).toHaveTextContent("gamma");
    expect(gamma).toHaveTextContent(en.statusFailed);
    expect(gamma).toHaveTextContent(en.errorTimeout);
    fireEvent.click(
      within(gamma).getByRole("button", { name: "Open the session in gamma" }),
    );
    expect(onOpenSession).toHaveBeenCalledWith("sc");

    expect(fold).toHaveClass("quietrow");
    expect(fold).toHaveTextContent("2 projects");
    expect(fold).toHaveTextContent(en.statusNothing);
    expect(fold).toHaveTextContent("beta, delta");
    expect(fold).toHaveTextContent("$0.50");
    expect(within(fold).queryByRole("button")).toBeNull();

    // Nothing to do anywhere: the run's own line is all there is.
    const all = await group("2026-11-18T05:12:00Z");
    expect(all.querySelectorAll(".sch-run")).toHaveLength(1);
    expect(all).toHaveTextContent("2 projects: nothing to do");
    expect(all).toHaveTextContent(en.statusNothing);
    expect(all).toHaveTextContent("1m 10s");
    expect(all).toHaveTextContent("$3.00");
  });

  it("says of a run's project that it was deleted since", async () => {
    routeFetch({
      [RUNS]: runsOf([
        run("r1", [
          target({ id: "ta", status: "nothing" }),
          target({
            id: "tb",
            projectId: undefined,
            projectName: "omega",
            status: "failed",
            error: "timeout",
          }),
          target({
            id: "tc",
            projectId: undefined,
            projectName: "zeta",
            status: "nothing",
          }),
        ]),
      ]),
    });
    renderPage([schedule()]);
    const g = await group("2026-11-25T05:12:00Z");
    const [, omega, fold] = [...g.querySelectorAll<HTMLElement>(".sch-run")];
    expect(omega.querySelector(".nm")).toHaveTextContent(/^omega \(deleted\)$/);
    // A project that is still there keeps its plain name.
    expect(fold).toHaveTextContent("alpha, zeta (deleted)");
  });

  it("tells an ended target from a running one by its end, not its duration", async () => {
    routeFetch({
      [RUNS]: runsOf([
        run(
          "r1",
          [
            // Ended before its target was started: the API leaves a
            // duration of 0 out.
            target({ id: "ta", summary: "Opened a PR.", sessionId: "sa" }),
            target({
              id: "tb",
              projectId: "pb",
              projectName: "beta",
              status: "running",
              sessionId: "sb",
            }),
            target({
              id: "tc",
              projectId: "pc",
              projectName: "gamma",
              status: "pending",
            }),
          ],
          { finishedAt: undefined },
        ),
      ]),
    });
    renderPage([schedule()]);
    const g = await group("2026-11-25T05:12:00Z");
    const [, ended, running, pending] = [
      ...g.querySelectorAll<HTMLElement>(".sch-run"),
    ];
    expect(ended.querySelector(".num")).toHaveTextContent(/^0s$/);
    expect(running.querySelector(".num")).toHaveTextContent(en.stillRunning);
    expect(pending.querySelector(".num")).toHaveTextContent(en.stillRunning);
  });

  it("says of a session the owner removed that it was removed", async () => {
    routeFetch({
      [RUNS]: runsOf([
        run("r1", [
          target({
            status: "unreported",
            error: "session_removed",
            sessionArchived: true,
            sessionId: "sa",
          }),
        ]),
        run("r0", [target({ status: "unreported", sessionId: "sb" })], {
          slotAt: "2026-11-24T05:12:00Z",
        }),
      ]),
    });
    renderPage([schedule()]);
    const removed = await group("2026-11-25T05:12:00Z");
    expect(removed).toHaveTextContent(en.statusUnreported);
    expect(removed).toHaveTextContent(en.sessionRemoved);
    expect(removed).not.toHaveTextContent(en.unreported);
    const silent = await group("2026-11-24T05:12:00Z");
    expect(silent).toHaveTextContent(en.unreported);
  });

  it("follows the live session of a running target", async () => {
    routeFetch({
      [RUNS]: runsOf([
        run("r2", [target({ status: "running", sessionId: "sa" })], {
          finishedAt: undefined,
        }),
      ]),
    });
    const sc = [schedule()];
    const { rerender } = renderPage(sc, [
      session({ id: "sa", status: "working" }),
    ]);
    const g = await group("2026-11-25T05:12:00Z");
    expect(g).toHaveTextContent(en.statusRunning);
    expect(g).toHaveTextContent(en.working);
    rerender(sc, [session({ id: "sa", status: "approval" })]);
    expect(g).toHaveTextContent(en.statusNeeds);
    expect(g).toHaveTextContent(en.waitingForYou);
  });

  it("reads the runs again when the schedule changes", async () => {
    const calls = routeFetch({
      [RUNS]: [
        runsOf([run("r1", [target({ summary: "First." })])]),
        runsOf([
          run("r2", [target({ summary: "Second." })], {
            slotAt: "2026-11-26T05:12:00Z",
          }),
          run("r1", [target({ summary: "First." })]),
        ]),
      ],
    });
    const first = schedule();
    const { rerender } = renderPage([first]);
    expect(await screen.findByText("First.")).toBeInTheDocument();
    expect(calls).toHaveLength(1);
    // Another schedule's change is none of this page's.
    rerender([first, schedule({ id: "other" })]);
    expect(calls).toHaveLength(1);
    // A schedule.updated of this one puts a new object in the list.
    rerender([{ ...first, running: true }]);
    expect(await screen.findByText("Second.")).toBeInTheDocument();
    expect(screen.getByText("First.")).toBeInTheDocument();
    expect(calls).toHaveLength(2);
  });

  it("marks failed runs without a session as seen by being opened", async () => {
    const calls = routeFetch({
      [RUNS]: runsOf([]),
      "POST /api/schedules/sc1/acknowledge": json(204),
    });
    const { rerender } = renderPage([schedule({ unacknowledged: 2 })]);
    await waitFor(() =>
      expect(calls.filter((c) => c.method === "POST")).toHaveLength(1),
    );
    expect(calls.find((c) => c.method === "POST")?.url).toBe(
      "/api/schedules/sc1/acknowledge",
    );
    // The stream then says none are left; nothing more to mark.
    rerender([schedule({ unacknowledged: 0 })]);
    await waitFor(() =>
      expect(calls.filter((c) => c.method === "GET")).toHaveLength(2),
    );
    expect(calls.filter((c) => c.method === "POST")).toHaveLength(1);
  });

  it("marks nothing when there is nothing to mark", async () => {
    const calls = routeFetch({ [RUNS]: runsOf([]) });
    renderPage([schedule()]);
    expect(await screen.findByText(en.runsEmpty)).toBeInTheDocument();
    expect(calls.every((c) => c.method === "GET")).toBe(true);
  });

  it("runs now, pauses and edits from the page", async () => {
    const paused = schedule({ enabled: false, nextRunAt: undefined });
    const calls = routeFetch({
      [RUNS]: runsOf([]),
      "GET /api/agents": json(200, catalog),
      "POST /api/schedules/sc1/run": json(409, { code: "conflict" }),
      "PATCH /api/schedules/sc1": json(200, paused),
    });
    const { onApply } = renderPage([schedule()]);
    fireEvent.click(screen.getByRole("button", { name: en.runNow }));
    const notice = await screen.findByRole("alert");
    expect(notice).toHaveTextContent(resources.en.errors.conflict);

    await waitFor(() => expect(screen.getByRole("switch")).toBeEnabled());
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
    const dialog = await screen.findByRole("dialog", { name: en.editTitle });
    expect(within(dialog).getByLabelText(en.name)).toHaveValue(
      "Check versions",
    );
  });

  it("says when the schedule is not there", () => {
    routeFetch({});
    const { onList } = renderPage([schedule({ id: "other" })]);
    expect(screen.getByText(en.notFound)).toBeInTheDocument();
    fireEvent.click(screen.getByRole("button", { name: en.back }));
    expect(onList).toHaveBeenCalledTimes(1);
  });

  it("offers to load a list again that could not be loaded", () => {
    routeFetch({});
    const { onRetry } = renderPage([], [], true, "sandbox_unavailable");
    const alert = screen.getByRole("alert");
    expect(alert).toHaveTextContent(en.loadFailed);
    expect(screen.queryByText(en.notFound)).toBeNull();
    fireEvent.click(within(alert).getByRole("button", { name: en.retry }));
    expect(onRetry).toHaveBeenCalledTimes(1);
  });

  it("waits for the list before saying so", () => {
    routeFetch({});
    renderPage([], [], false);
    expect(screen.getByText(en.loading)).toBeInTheDocument();
    expect(screen.queryByText(en.notFound)).toBeNull();
  });
});
