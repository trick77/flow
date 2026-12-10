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
import { SchedulesPage } from "./SchedulesPage";

const en = resources.en.schedules;
const ENSP = String.fromCharCode(0x2002);
const SEP = `${ENSP}${en.separator}${ENSP}`;

const projects = [
  project("pa", "alpha"),
  project("pb", "beta"),
  project("pc", "gamma"),
  project("pd", "delta"),
  project("pe", "epsilon"),
];

function renderPage(
  schedules: Schedule[],
  over: {
    sessions?: SessionSummary[];
    loaded?: boolean;
    error?: ErrorCode;
  } = {},
) {
  const onApply = vi.fn<(e: AppEvent) => void>();
  const onOpen = vi.fn();
  const onRetry = vi.fn();
  render(
    <>
      <SchedulesPage
        schedules={schedules}
        loaded={over.loaded ?? true}
        error={over.error ?? null}
        onRetry={onRetry}
        projects={projects}
        sessions={over.sessions ?? []}
        catalog={catalog}
        onApply={onApply}
        onOpen={onOpen}
      />
      <Notifications />
    </>,
  );
  return { onApply, onOpen, onRetry };
}

const row = (name: string) =>
  screen.getByText(name, { selector: ".sch-name" }).closest("li")!;
const pill = (name: string) => row(name).querySelector(".sch-last")!;

describe("SchedulesPage", () => {
  afterEach(() => {
    vi.unstubAllGlobals();
    act(() => resetNotices());
    act(() => resetCatalog());
  });

  it("offers to load a list again that could not be loaded", () => {
    const { onRetry } = renderPage([], { error: "sandbox_unavailable" });
    const alert = screen.getByRole("alert");
    expect(alert).toHaveTextContent(en.loadFailed);
    expect(alert).toHaveTextContent(resources.en.errors.sandbox_unavailable);
    fireEvent.click(within(alert).getByRole("button", { name: en.retry }));
    expect(onRetry).toHaveBeenCalledTimes(1);
  });

  it("shows a row per schedule: projects, name, slot, next run, model and mode", () => {
    const { onOpen } = renderPage([
      schedule(),
      schedule({
        id: "sc2",
        name: "Round-up",
        projectIds: ["pa", "pb", "pc", "pd", "pe"],
      }),
      schedule({
        id: "sc3",
        name: "Drift check",
        enabled: false,
        disabledReason: "failures",
        nextRunAt: undefined,
      }),
    ]);
    const list = screen.getByRole("list", { name: en.title });
    expect(within(list).getAllByRole("listitem")).toHaveLength(3);

    const one = row("Check versions");
    const next = formatDateTime(new Date("2030-01-15T05:12:00Z"));
    expect(one.querySelector(".sch-when")).toHaveTextContent(
      `Daily at 06:12${SEP}next ${next}${SEP}Opus 5.5, auto`,
      { normalizeWhitespace: false },
    );
    expect(one.querySelector(".sch-proj")).toHaveTextContent("alpha");
    expect(
      within(one).getByRole("switch", {
        name: "Run Check versions on schedule",
      }),
    ).toBeChecked();

    // The first three projects by name, the others counted.
    const many = row("Round-up").querySelector(".sch-proj")!;
    expect(many.querySelectorAll(".sch-p")).toHaveLength(3);
    expect(many).toHaveTextContent("ALalphaBEbetaGAgamma+2and 2 more projects");
    expect(many).not.toHaveTextContent("delta");

    // Switched off by Flow: paused, no model, and why in words.
    const off = row("Drift check");
    expect(off).toHaveClass("off");
    expect(off.querySelector(".sch-when")).toHaveTextContent(
      `Daily at 06:12${SEP}${en.paused}`,
      { normalizeWhitespace: false },
    );
    expect(off.querySelector(".sch-when")).not.toHaveTextContent("Opus");
    expect(off.querySelector(".sch-note")).toHaveTextContent(
      en.disabledFailures,
    );
    expect(within(off).getByRole("switch")).not.toBeChecked();

    fireEvent.click(one.querySelector(".sch-main")!);
    expect(onOpen).toHaveBeenCalledWith("sc1");
  });

  it("puts the last run in a pill", () => {
    const sc = (id: string, name: string, lastRun?: Schedule["lastRun"]) =>
      schedule({ id, name, lastRun });
    renderPage(
      [
        sc("a", "Never ran"),
        sc("b", "One changed", run("r", [target()])),
        sc("c", "One nothing", run("r", [target({ status: "nothing" })])),
        sc("d", "One failed", run("r", [target({ status: "failed" })])),
        sc("e", "One silent", run("r", [target({ status: "unreported" })])),
        sc(
          "f",
          "Working",
          run("r", [
            target({ status: "running", sessionId: "busy" }),
            target({ id: "t2", status: "changed" }),
          ]),
        ),
        sc(
          "g",
          "Waits by the list",
          run("r", [target({ status: "running", sessionId: "asks" })]),
        ),
        sc(
          "h",
          "Waits by its flag",
          run("r", [target({ status: "running", waiting: true })]),
        ),
        sc(
          "i",
          "Mixed",
          run("r", [
            target(),
            target({ id: "t2" }),
            target({ id: "t3", status: "failed" }),
            target({ id: "t4", status: "nothing" }),
          ]),
        ),
        sc(
          "j",
          "All quiet",
          run("r", [
            target({ status: "nothing" }),
            target({ id: "t2", status: "nothing" }),
          ]),
        ),
        sc(
          "k",
          "Only failures",
          run("r", [
            target({ status: "failed" }),
            target({ id: "t2", status: "nothing" }),
          ]),
        ),
      ],
      {
        sessions: [
          session({ id: "busy", status: "working" }),
          session({ id: "asks", status: "question" }),
        ],
      },
    );
    expect(pill("Never ran")).toBeEmptyDOMElement();
    const shows = (name: string, text: string, tone: string) => {
      const p = pill(name).querySelector(".label-pill")!;
      expect(p).toHaveTextContent(text, { normalizeWhitespace: false });
      expect(p).toHaveClass(tone);
    };
    shows("One changed", en.statusChanged, "pill-sun");
    shows("One nothing", en.statusNothing, "pill-mute");
    shows("One failed", en.statusFailed, "pill-err");
    shows("One silent", en.statusUnreported, "pill-sun");
    shows("Working", en.statusRunning, "pill-cold");
    shows("Waits by the list", en.statusNeeds, "sch-pill-needs");
    shows("Waits by its flag", en.statusNeeds, "sch-pill-needs");
    shows("Mixed", `2 changed${SEP}1 failed`, "pill-sun");
    shows("All quiet", en.statusNothing, "pill-mute");
    shows("Only failures", "1 failed", "pill-err");
  });

  it("pauses and resumes with a PATCH of enabled", async () => {
    const paused = schedule({
      enabled: false,
      nextRunAt: undefined,
      updatedAt: "2026-11-26T10:00:00Z",
    });
    const calls = routeFetch({
      "PATCH /api/schedules/sc1": [
        json(200, paused),
        json(409, { code: "conflict" }),
      ],
    });
    const { onApply } = renderPage([schedule()]);
    const toggle = screen.getByRole("switch");
    fireEvent.click(toggle);
    // Shown at once, before the answer.
    expect(toggle).not.toBeChecked();
    await waitFor(() => expect(onApply).toHaveBeenCalledTimes(1));
    expect(calls).toEqual([
      { method: "PATCH", url: "/api/schedules/sc1", body: { enabled: false } },
    ]);
    expect(onApply).toHaveBeenCalledWith({
      kind: "schedule.updated",
      schedule: paused,
      scheduleId: "sc1",
    });

    // A refusal: said in a notice, the switch back where the schedule is.
    await waitFor(() => expect(toggle).toBeEnabled());
    fireEvent.click(toggle);
    const notice = await screen.findByRole("alert");
    expect(notice).toHaveTextContent(resources.en.notify.actionFailed);
    expect(notice).toHaveTextContent(resources.en.errors.conflict);
    await waitFor(() => expect(toggle).toBeChecked());
    expect(onApply).toHaveBeenCalledTimes(1);
  });

  const choose = (name: string, itemName: string) => {
    fireEvent.click(
      within(row(name)).getByRole("button", { name: `Actions for ${name}` }),
    );
    fireEvent.click(screen.getByRole("menuitem", { name: itemName }));
  };

  it("runs now from the menu and says so; a refusal is a notice", async () => {
    const calls = routeFetch({
      "POST /api/schedules/sc1/run": [
        json(200, run("r9", [target({ status: "pending" })])),
        json(409, { code: "conflict" }),
      ],
    });
    renderPage([schedule()]);
    choose("Check versions", en.runNow);
    expect(screen.queryByRole("menu")).not.toBeInTheDocument();
    const started = await screen.findByText(en.runStarted);
    expect(started.closest(".sb-toast")).toHaveTextContent("Check versions");
    expect(calls).toHaveLength(1);
    expect(calls[0].body).toBeUndefined();

    // Its last run is still open: the server refuses.
    await waitFor(() =>
      expect(
        screen.getByRole("button", { name: "Actions for Check versions" }),
      ).toBeEnabled(),
    );
    choose("Check versions", en.runNow);
    const notice = await screen.findByRole("alert");
    expect(notice).toHaveTextContent(resources.en.errors.conflict);
    expect(screen.queryByText(en.runStarted)).not.toBeInTheDocument();
    expect(calls).toHaveLength(2);
  });

  it("deletes only after the owner confirms", async () => {
    const calls = routeFetch({
      "DELETE /api/schedules/sc1": json(204),
    });
    const { onApply } = renderPage([schedule()]);
    choose("Check versions", en.delete);
    const ask = screen.getByRole("alertdialog", { name: "Check versions" });
    expect(ask).toHaveTextContent(
      "Delete Check versions? Its run history goes. The sessions it started stay.",
    );
    fireEvent.click(within(ask).getByRole("button", { name: en.cancel }));
    expect(screen.queryByRole("alertdialog")).not.toBeInTheDocument();
    expect(calls).toHaveLength(0);

    choose("Check versions", en.delete);
    fireEvent.click(
      within(screen.getByRole("alertdialog")).getByRole("button", {
        name: en.confirmDeleteAction,
      }),
    );
    await waitFor(() =>
      expect(onApply).toHaveBeenCalledWith({
        kind: "schedule.removed",
        scheduleId: "sc1",
      }),
    );
    expect(calls).toEqual([
      { method: "DELETE", url: "/api/schedules/sc1", body: undefined },
    ]);
  });

  it("says when there is none, with a way to make one", async () => {
    routeFetch({ "GET /api/agents": json(200, catalog) });
    renderPage([]);
    expect(screen.getByText(en.empty)).toBeInTheDocument();
    expect(screen.getByText(en.emptyHint)).toBeInTheDocument();
    expect(screen.queryByRole("list", { name: en.title })).toBeNull();
    fireEvent.click(screen.getByRole("button", { name: en.add }));
    expect(
      await screen.findByRole("dialog", { name: en.newTitle }),
    ).toBeInTheDocument();
  });

  it("opens the dialog on the schedule to edit", async () => {
    routeFetch({ "GET /api/agents": json(200, catalog) });
    renderPage([schedule(), schedule({ id: "sc2", name: "Round-up" })]);
    choose("Round-up", en.edit);
    const dialog = await screen.findByRole("dialog", { name: en.editTitle });
    expect(within(dialog).getByLabelText(en.name)).toHaveValue("Round-up");
  });

  it("waits for the first load", () => {
    renderPage([], { loaded: false });
    expect(screen.getByText(en.loading)).toBeInTheDocument();
    expect(screen.queryByText(en.empty)).toBeNull();
  });
});
