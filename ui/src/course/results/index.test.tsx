import { render } from "@testing-library/react";

import type { Course, CourseStep } from "../../api/types.gen";
import { resultData, resultOf } from "./index";

const step = (
  id: CourseStep["id"],
  state: CourseStep["state"],
  more: Partial<CourseStep> = {},
): CourseStep => ({ id, state, round: 1, ...more });

// An older host: steps and spans, none of the results.
const older: Course = {
  steps: [
    step("mock", "done"),
    step("mock_review", "running"),
    step("plan", "done"),
    step("plan_check", "done"),
    step("units", "done"),
    step("code_review", "done"),
    step("fixes", "done"),
    step("gate", "done"),
    step("merge", "done", { pr: 20 }),
    step("release", "done"),
  ],
};

describe("resultData", () => {
  it("gives no result for a step the course carries none for, nor for the plan", () => {
    for (const s of older.steps) expect(resultData(older, s)).toBeUndefined();
    const planned = { ...older, objections: [{ claim: "c" }] };
    expect(resultData(planned, step("plan", "done"))).toBeUndefined();
  });

  it("gives each step its block from the course's results", () => {
    const course: Course = {
      ...older,
      mocks: [{ round: 1, file: "m.html", added: 1 }],
      objections: [{ claim: "c" }],
      units: [
        { id: "u", step: "units", state: "done", at: "2026-12-12T08:00:00Z" },
        { id: "f", step: "fixes", state: "done", at: "2026-12-12T09:00:00Z" },
      ],
      passes: [{ at: "2026-12-12T08:00:00Z", end: "2026-12-12T08:01:00Z" }],
      pull: { number: 20 },
      release: { at: "2026-12-12T10:00:00Z" },
    };
    const of = (id: CourseStep["id"], more: Partial<CourseStep> = {}) => {
      const d = resultData(course, {
        ...course.steps.find((s) => s.id === id)!,
        ...more,
      });
      return render(<>{d && resultOf(d, "s1")}</>).container;
    };
    expect(of("mock").querySelector(".rs-mockl")).not.toBeNull();
    expect(of("mock_review", { state: "done" })).toHaveTextContent(
      "Accepted with the plan",
    );
    expect(of("plan_check").querySelector(".rs-objections")).not.toBeNull();
    expect(of("units").querySelector(".rs-units")).not.toBeNull();
    expect(of("code_review")).toHaveTextContent("No findings.");
    expect(of("fixes")).toHaveTextContent("Run 1");
    expect(of("gate", { commit: "9c41e7a5b2d8" })).toHaveTextContent(
      "Gate passed on HEAD 9c41e7a",
    );
    expect(of("merge")).toHaveTextContent("#20");
    expect(of("release")).toHaveTextContent("release command ok");
  });
});
