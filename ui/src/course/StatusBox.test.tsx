import {
  act,
  fireEvent,
  render,
  screen,
  waitFor,
} from "@testing-library/react";

import * as api from "../api";
import type {
  Course,
  CourseStep,
  MessageAccepted,
  SessionSummary,
} from "../api/types.gen";
import { json, routeFetch } from "../test/routeFetch";
import type { BackgroundTask } from "../timeline/fold";
import { now, type Now } from "./model";
import { StatusBox } from "./StatusBox";

vi.mock("../api", { spy: true });

const step = (
  id: CourseStep["id"],
  state: CourseStep["state"],
  more: Partial<CourseStep> = {},
): CourseStep => ({ id, state, round: 1, ...more });

const course = (steps: CourseStep[], more: Partial<Course> = {}): Course => ({
  guard: true,
  head: "f19e5d2d4e",
  steps,
  ...more,
});

const IDLE = "2026-12-11T19:00:00Z";

const looking = course([
  step("mock", "done"),
  step("mock_review", "running"),
  step("plan", "pending"),
  step("units", "pending"),
  step("gate", "pending"),
  step("merge", "pending"),
]);
const gated = course([
  step("plan", "done"),
  step("units", "done", { count: 3 }),
  step("code_review", "done", { count: 2, at: IDLE }),
  step("gate", "done", { commit: "f19e5d2d4e" }),
  step("merge", "pending"),
  step("release", "pending"),
]);
const merged = course([
  step("plan", "done"),
  step("gate", "done"),
  step("merge", "done", { pr: 20 }),
  step("release", "pending"),
]);
const released = course([
  step("plan", "done"),
  step("gate", "done"),
  step("merge", "done", { pr: 20 }),
  step("release", "done", { at: IDLE }),
]);
const refusedCourse = course([
  step("units", "done"),
  step("code_review", "missing"),
  step("gate", "done", { commit: "f19e5d2d4e" }),
  step("merge", "refused"),
]);

// box renders the box as the session view does: where the course stands,
// read from the session's status.
function box(
  c: Course,
  {
    status = "idle",
    idle = status === "idle",
    at,
    tasks = [],
    running = [],
  }: {
    status?: SessionSummary["status"];
    idle?: boolean;
    at?: Now;
    tasks?: BackgroundTask[];
    running?: { id: string; title: string; startedAt?: string }[];
  } = {},
) {
  return render(
    <StatusBox
      sessionId="s1"
      course={c}
      now={at ?? now({ status, course: c, lastActivityAt: IDLE }, [])}
      tasks={tasks}
      running={running}
      idle={idle}
    />,
  );
}

const region = () => screen.getByRole("region", { name: "Course status" });

describe("StatusBox", () => {
  it("says on whom the course waits, why, and since when", () => {
    box(gated);
    expect(region()).toHaveClass("m-you");
    expect(screen.getByRole("status")).toHaveTextContent(
      "Waits for you · Merge",
    );
    expect(region()).toHaveTextContent("The orchestrator stopped here.");
    // The clock ticks outside the live region: it is read once per change.
    expect(region()).toHaveTextContent(/for \d/);
    expect(screen.getByRole("status")).not.toHaveTextContent(/for \d/);
  });

  it("names the push the gate runs in, and no brief where none is", () => {
    const pushing = course([
      step("units", "done"),
      step("gate", "running", { at: IDLE }),
      step("merge", "pending"),
    ]);
    box(pushing, { status: "working" });
    expect(region()).toHaveClass("m-machine");
    expect(screen.getByRole("status")).toHaveTextContent(
      "Waits for the gate · Gate",
    );
    expect(region()).toHaveTextContent("A git push runs");
    const actors = region().querySelector(".sb-actors");
    expect(actors).toHaveTextContent("git pushpre-push gate");
    expect(region()).not.toHaveTextContent("per brief");
  });

  it("lists who works, and marks an agent's task as the orchestrator's wording", () => {
    const task = (more: Partial<BackgroundTask>): BackgroundTask => ({
      taskId: "t1",
      rowKey: "r1",
      kind: "agent",
      label: "unit 1: sort key",
      hasOutput: false,
      ...more,
    });
    const building = course([
      step("plan", "done"),
      step("units", "running"),
      step("merge", "pending"),
    ]);
    box(building, {
      status: "working",
      tasks: [
        task({ agentType: "implementer" }),
        // A shell in the background is no actor of the course.
        task({ taskId: "t2", kind: "shell", label: "npm test" }),
      ],
      running: [{ id: "s2", title: "Unit 2: sidebar" }],
    });
    expect(region()).toHaveClass("m-work");
    expect(screen.getByRole("status")).toHaveTextContent("Working · Units");
    expect(region()).toHaveTextContent("The orchestrator works.");
    const rows = region().querySelectorAll(".sb-actors li");
    expect(rows).toHaveLength(2);
    expect(rows[0]).toHaveTextContent("implementerunit 1: sort keyper brief");
    expect(rows[1]).toHaveTextContent("sessionUnit 2: sidebar");
    expect(rows[1]).not.toHaveTextContent("per brief");
    expect(region()).toHaveTextContent("not something Flow saw");
    // No button while the turn runs.
    expect(
      screen.queryByRole("button", { name: /merge|release|plan/i }),
    ).not.toBeInTheDocument();
  });

  it("lists every station in course order with its fact", () => {
    box(gated);
    const list = region().querySelector(".sb-checks")!;
    const cells = [...list.querySelectorAll("li")];
    expect(cells.map((c) => c.querySelector(".sb-nm")?.textContent)).toEqual([
      "Plan",
      "Units",
      "Code review",
      "Gate",
      "Merge",
      "Release",
    ]);
    const units = cells[1].querySelector(".sb-fact")!;
    expect(units).toHaveTextContent("3 units done");
    expect(units).toHaveAttribute("title", "3 units done");
    // The station it waits at stands out.
    expect(cells[4]).toHaveClass("pending", "sb-wait");
    expect(cells[0]).toHaveClass("done");
    expect(
      screen.getByRole("button", { name: "Stations · 4 of 6" }),
    ).toHaveAttribute("aria-expanded", "false");
  });

  it("folds a complete course to one line that opens to the checklist", () => {
    box(released);
    const line = screen.getByRole("button", { name: /Course complete/ });
    expect(line).toHaveTextContent("Course complete · #20");
    expect(line).toHaveAttribute("aria-expanded", "false");
    expect(region().querySelector(".sb-checks")).toBeNull();
    expect(screen.queryByRole("status")).not.toBeInTheDocument();
    fireEvent.click(line);
    expect(line).toHaveAttribute("aria-expanded", "true");
    expect(region().querySelectorAll(".sb-checks li")).toHaveLength(4);
  });

  it("notes a guard that is off", () => {
    box(gated, { idle: true });
    expect(region()).not.toHaveTextContent("Merge guard off");
    box({ ...released, guard: false });
    const note = screen.getByText("Merge guard off");
    expect(note).toHaveAttribute(
      "title",
      "The merge guard is off for this project: merges run without the stamps.",
    );
  });

  it("accepts the mock and asks for the plan", async () => {
    const calls = routeFetch({
      "POST /api/sessions/s1/messages": json(202, { id: "m1" }),
    });
    box(looking);
    expect(
      screen.getAllByRole("button", { name: /plan|merge|release/i }),
    ).toHaveLength(1);
    fireEvent.click(
      screen.getByRole("button", { name: "Looks good, write the plan" }),
    );
    await waitFor(() => expect(calls).toHaveLength(1));
    expect(calls[0].body).toMatchObject({
      text: "The mock looks good. Write the plan.",
    });
  });

  it("merges on one click", async () => {
    const calls = routeFetch({
      "POST /api/sessions/s1/messages": json(202, { id: "m1" }),
    });
    box(gated);
    expect(
      screen.getByRole("button", { name: "Merge and release" }),
    ).toBeInTheDocument();
    fireEvent.click(screen.getByRole("button", { name: "Merge" }));
    await waitFor(() => expect(calls).toHaveLength(1));
    expect(calls[0].body).toMatchObject({ text: "Merge the PR." });
  });

  it("offers the merge in a repo without a pre-push hook (gate off)", () => {
    box(
      course([
        step("plan", "done"),
        step("units", "done", { count: 1 }),
        step("code_review", "done", { count: 0, at: IDLE }),
        step("gate", "off"),
        step("merge", "pending"),
        step("release", "pending"),
      ]),
    );
    expect(screen.getByRole("status")).toHaveTextContent(
      "Waits for you · Merge",
    );
    expect(screen.getByRole("button", { name: "Merge" })).toBeInTheDocument();
  });

  it("sends once for two quick clicks, the buttons off until the turn shows", async () => {
    const accepted = Promise.resolve<MessageAccepted>({
      messageId: "m1",
      queued: false,
    });
    const send = vi
      .mocked(api.sendMessage)
      .mockReturnValueOnce(accepted)
      .mockReturnValueOnce(accepted);
    const view = (c: Course, idle: boolean) => (
      <StatusBox
        sessionId="s1"
        course={c}
        now={now({ status: "idle", course: c, lastActivityAt: IDLE }, [])}
        tasks={[]}
        running={[]}
        idle={idle}
      />
    );
    const through = () =>
      act(async () => {
        for (let i = 0; i < 10; i++) await accepted;
      });
    const { rerender } = render(view(gated, true));
    const merge = () => screen.getByRole("button", { name: "Merge" });
    fireEvent.click(merge());
    // The send is through (its promise and what hangs on it ran), the
    // stream has not shown its turn yet.
    await through();
    expect(merge()).toBeDisabled();
    fireEvent.click(merge());
    expect(
      screen.getByRole("button", { name: "Merge and release" }),
    ).toBeDisabled();
    expect(send).toHaveBeenCalledTimes(1);
    // The turn it started runs, then ends where it was: offered again.
    rerender(view(gated, false));
    rerender(view(gated, true));
    expect(merge()).toBeEnabled();
    // The course moving on frees them too.
    fireEvent.click(merge());
    await through();
    expect(merge()).toBeDisabled();
    rerender(view(merged, true));
    expect(screen.getByRole("button", { name: "Release" })).toBeEnabled();
    expect(send).toHaveBeenCalledTimes(2);
  });

  it("merges and releases only on a second click", async () => {
    const calls = routeFetch({
      "POST /api/sessions/s1/messages": json(202, { id: "m1" }),
    });
    box(gated);
    fireEvent.click(screen.getByRole("button", { name: "Merge and release" }));
    const armed = screen.getByRole("button", {
      name: "Merge and release? Click again",
    });
    expect(calls).toHaveLength(0);
    fireEvent.click(armed);
    await waitFor(() => expect(calls).toHaveLength(1));
    expect(calls[0].body).toMatchObject({
      text: "Merge the PR, then release.",
    });
    expect(
      screen.getByRole("button", { name: "Merge and release" }),
    ).toBeInTheDocument();
  });

  it("releases only on a second click, and disarms on Escape, blur or a press elsewhere", async () => {
    const calls = routeFetch({
      "POST /api/sessions/s1/messages": json(202, { id: "m1" }),
    });
    box(merged);
    const release = () => screen.getByRole("button", { name: "Release" });
    const again = () =>
      screen.getByRole("button", { name: "Release? Click again" });

    fireEvent.click(release());
    fireEvent.keyDown(document.body, { key: "Escape" });
    fireEvent.click(release());
    fireEvent.blur(again());
    fireEvent.click(release());
    fireEvent.pointerDown(document.body);
    expect(release()).toBeInTheDocument();
    expect(calls).toHaveLength(0);

    fireEvent.click(release());
    fireEvent.click(again());
    await waitFor(() => expect(calls).toHaveLength(1));
    expect(calls[0].body).toMatchObject({ text: "Release." });
  });

  it("offers nothing while a turn is open", () => {
    box(gated, { idle: false });
    expect(
      screen.queryByRole("button", { name: /merge|release/i }),
    ).not.toBeInTheDocument();
  });

  it("offers nothing at a refused merge: the refusal card does", () => {
    box(refusedCourse);
    expect(screen.getByRole("status")).toHaveTextContent("Waits for you");
    expect(
      screen.queryByRole("button", { name: /merge|release/i }),
    ).not.toBeInTheDocument();
  });

  it("says so when the message does not go out", async () => {
    routeFetch({
      "POST /api/sessions/s1/messages": json(503, {
        code: "sandbox_unavailable",
      }),
    });
    box(gated);
    fireEvent.click(screen.getByRole("button", { name: "Merge" }));
    expect(await screen.findByRole("alert")).toHaveTextContent(
      "The message to the orchestrator did not go out.",
    );
  });
});
