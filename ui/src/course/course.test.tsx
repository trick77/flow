import { fireEvent, render, screen, waitFor } from "@testing-library/react";

import type { Course, CourseStep } from "../api/types.gen";
import { json, routeFetch } from "../test/routeFetch";
import { CourseLoops } from "./CourseLoops";
import { place } from "./layout";
import { current, ways } from "./model";
import { RefusalCard } from "./RefusalCard";

const HEAD = "4f2a9c1d0e";

const step = (
  id: CourseStep["id"],
  state: CourseStep["state"],
  more: Partial<CourseStep> = {},
): CourseStep => ({ id, state, round: 1, ...more });

const refusedCourse: Course = {
  guard: true,
  head: HEAD,
  steps: [
    step("plan", "done", { at: "2026-12-11T09:00:00Z" }),
    step("units", "done", { count: 3 }),
    step("code_review", "missing"),
    step("gate", "done", { commit: HEAD }),
    step("merge", "refused"),
  ],
};

const fullCourse = (more: Partial<Course> = {}): Course => ({
  guard: true,
  steps: [
    step("plan", "done", { round: 2 }),
    step("plan_check", "done", { round: 2 }),
    step("units", "done"),
    step("code_review", "done", { round: 2 }),
    step("fixes", "done", { round: 3 }),
    step("gate", "running"),
    step("merge", "pending"),
    step("release", "pending"),
  ],
  ...more,
});

describe("ways", () => {
  it("draws the known ways between the steps shown, with the server's counts", () => {
    const all = ways(
      fullCourse({
        backs: [
          { from: "gate", to: "fixes", count: 2 },
          // Not a way back: not drawn.
          { from: "plan", to: "units", count: 1 },
        ],
      }),
    );
    const by = (key: string) => all.find((w) => `${w.from}>${w.to}` === key);
    expect(by("gate>fixes")).toMatchObject({ state: "taken", count: 2 });
    expect(by("merge>gate")).toMatchObject({ state: "possible", count: 0 });
    expect(by("plan>units")).toBeUndefined();
  });
});

describe("place", () => {
  it("makes eyes of neighbours and lanes of the rest", () => {
    const course = fullCourse();
    const { eyes, lanes } = place(
      course.steps.map((s) => s.id),
      ways(course),
    );
    expect(eyes[0]?.from).toBe("plan_check");
    expect(lanes).toBe(2);
  });
});

describe("current", () => {
  it("is the furthest step running, else the refused merge, else the next to come", () => {
    expect(current(fullCourse())?.id).toBe("gate");
    expect(current(refusedCourse)?.id).toBe("merge");
    expect(
      current({
        guard: true,
        steps: [step("plan", "done"), step("units", "pending")],
      })?.id,
    ).toBe("units");
  });
});

describe("CourseLoops", () => {
  it("shows a mark per step and opens what Flow saw", () => {
    render(<CourseLoops course={refusedCourse} />);
    expect(screen.getAllByRole("listitem")).toHaveLength(5);
    fireEvent.click(screen.getByRole("button", { name: /Gate/ }));
    expect(screen.getByRole("region", { name: "Gate" })).toHaveTextContent(
      "Commit4f2a9c1",
    );
    fireEvent.keyDown(document, { key: "Escape" });
    expect(screen.queryByRole("region", { name: "Gate" })).toBeNull();
  });
});

describe("RefusalCard", () => {
  it("is not there while the merge is not refused", () => {
    const { container } = render(
      <RefusalCard
        sessionId="s1"
        course={{ ...refusedCourse, steps: refusedCourse.steps.slice(0, 4) }}
      />,
    );
    expect(container).toBeEmptyDOMElement();
  });

  it("lists what is missing and asks the orchestrator for it", async () => {
    const calls = routeFetch({
      "POST /api/sessions/s1/messages": json(202, { id: "m1" }),
    });
    render(<RefusalCard sessionId="s1" course={refusedCourse} />);
    expect(
      screen.getByText("Merge refused: 1 stamp missing for 4f2a9c1"),
    ).toBeInTheDocument();
    fireEvent.click(
      screen.getByRole("button", { name: "Ask for the code review" }),
    );
    await waitFor(() => expect(calls).toHaveLength(1));
    expect(calls[0].body).toMatchObject({
      text: expect.stringContaining("Run the code review"),
    });
  });

  it("lets the head through once and tells the orchestrator", async () => {
    const calls = routeFetch({
      "POST /api/sessions/s1/course/override": new Response(null, {
        status: 204,
      }),
      "POST /api/sessions/s1/messages": json(202, { id: "m1" }),
    });
    render(<RefusalCard sessionId="s1" course={refusedCourse} />);
    fireEvent.click(
      screen.getByRole("button", { name: "Merge anyway, once for 4f2a9c1" }),
    );
    await waitFor(() => expect(calls).toHaveLength(2));
    expect(calls[0].body).toEqual({ head: HEAD });
    expect(calls[1].body).toMatchObject({
      text: "I let 4f2a9c1 through Flow's merge guard. Run the merge again.",
    });
  });

  it("says so when the pass does not reach the session", async () => {
    routeFetch({
      "POST /api/sessions/s1/course/override": json(409, {
        code: "conflict",
        message: "not running",
      }),
    });
    render(<RefusalCard sessionId="s1" course={refusedCourse} />);
    fireEvent.click(
      screen.getByRole("button", { name: "Merge anyway, once for 4f2a9c1" }),
    );
    expect(await screen.findByRole("alert")).toHaveTextContent(
      "The pass did not reach the session.",
    );
  });
});
