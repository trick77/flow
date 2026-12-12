import {
  act,
  fireEvent,
  render,
  screen,
  waitFor,
  within,
} from "@testing-library/react";

import type { AppEvent, Schedule } from "../api/types.gen";
import { resetCatalog } from "../composer/catalog";
import { resources } from "../i18n/resources";
import { Notifications, resetNotices } from "../notify";
import { json, routeFetch } from "../test/routeFetch";
import { catalog, project, run, schedule, target } from "../test/schedules";
import { SchedulesPage } from "./SchedulesPage";

const en = resources.en.schedules;

const projects = [project("pa", "alpha"), project("pb", "beta")];

function renderPage(schedules: Schedule[]) {
  const onApply = vi.fn<(e: AppEvent) => void>();
  const onOpen = vi.fn();
  render(
    <>
      <SchedulesPage
        schedules={schedules}
        loaded
        error={null}
        onRetry={vi.fn()}
        projects={projects}
        sessions={[]}
        catalog={catalog}
        onApply={onApply}
        onOpen={onOpen}
      />
      <Notifications />
    </>,
  );
  return { onApply, onOpen };
}

const row = (name: string) =>
  screen.getByText(name, { selector: ".sch-name" }).closest("li")!;

const choose = (name: string, itemName: string) => {
  fireEvent.click(
    within(row(name)).getByRole("button", { name: `Actions for ${name}` }),
  );
  fireEvent.click(screen.getByRole("menuitem", { name: itemName }));
};

describe("SchedulesPage", () => {
  afterEach(() => {
    vi.unstubAllGlobals();
    act(() => resetNotices());
    act(() => resetCatalog());
  });

  it("shows a row per schedule with its last run and opens the one clicked", () => {
    const { onOpen } = renderPage([
      schedule(),
      schedule({
        id: "sc2",
        name: "Round-up",
        lastRun: run("r", [target({ status: "failed" })]),
      }),
    ]);
    expect(
      within(screen.getByRole("list", { name: en.title })).getAllByRole(
        "listitem",
      ),
    ).toHaveLength(2);
    expect(row("Round-up").querySelector(".sch-last")).toHaveTextContent(
      en.statusFailed,
    );
    fireEvent.click(row("Round-up").querySelector(".sch-main")!);
    expect(onOpen).toHaveBeenCalledWith("sc2");
  });

  it("pauses with a PATCH of enabled; a refusal puts the switch back", async () => {
    const paused = schedule({ enabled: false, nextRunAt: undefined });
    const calls = routeFetch({
      "PATCH /api/schedules/sc1": [
        json(200, paused),
        json(409, { code: "conflict" }),
      ],
    });
    const { onApply } = renderPage([schedule()]);
    const toggle = screen.getByRole("switch");
    fireEvent.click(toggle);
    await waitFor(() => expect(onApply).toHaveBeenCalledTimes(1));
    expect(calls[0].body).toEqual({ enabled: false });

    await waitFor(() => expect(toggle).toBeEnabled());
    fireEvent.click(toggle);
    expect(await screen.findByRole("alert")).toHaveTextContent(
      resources.en.errors.conflict,
    );
    await waitFor(() => expect(toggle).toBeChecked());
    expect(onApply).toHaveBeenCalledTimes(1);
  });

  it("runs now from the menu and says so", async () => {
    const calls = routeFetch({
      "POST /api/schedules/sc1/run": json(
        200,
        run("r9", [target({ status: "pending" })]),
      ),
    });
    renderPage([schedule()]);
    choose("Check versions", en.runNow);
    expect(await screen.findByText(en.runStarted)).toBeInTheDocument();
    expect(calls).toHaveLength(1);
  });

  it("deletes only after the owner confirms", async () => {
    const calls = routeFetch({ "DELETE /api/schedules/sc1": json(204) });
    const { onApply } = renderPage([schedule()]);
    choose("Check versions", en.delete);
    fireEvent.click(
      within(screen.getByRole("alertdialog")).getByRole("button", {
        name: en.cancel,
      }),
    );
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
    expect(calls.map((c) => c.url)).toEqual(["/api/schedules/sc1"]);
  });

  it("opens the dialog on the schedule to edit", async () => {
    routeFetch({ "GET /api/agents": json(200, catalog) });
    renderPage([schedule(), schedule({ id: "sc2", name: "Round-up" })]);
    choose("Round-up", en.edit);
    const dialog = await screen.findByRole("dialog", { name: en.editTitle });
    expect(within(dialog).getByLabelText(en.name)).toHaveValue("Round-up");
  });
});
