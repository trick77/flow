import { render, screen } from "@testing-library/react";

import type { Course, CourseSpan, CourseStep } from "../api/types.gen";
import type { StationItem } from "../timeline/fold";
import { CourseStrip } from "./CourseStrip";

const T = "2026-12-12T14:00:00Z";

const step = (
  id: CourseStep["id"],
  state: CourseStep["state"],
): CourseStep => ({
  id,
  state,
  round: 1,
});

const pass = (span: CourseSpan, course: Course): StationItem => ({
  type: "station",
  key: `station:${span.step}:${span.seq}`,
  seq: span.seq,
  span,
  course,
});

const shown = (strip: HTMLElement) =>
  [...strip.querySelectorAll(".stn")].map(
    (e) => `${e.textContent}:${e.classList[1]}`,
  );

describe("CourseStrip", () => {
  it("shows a course without passes by its steps' own states", () => {
    const course: Course = {
      steps: [
        { id: "plan", state: "done", round: 1 },
        { id: "units", state: "running", round: 1 },
        { id: "merge", state: "pending", round: 1 },
      ],
    };
    render(<CourseStrip items={[]} course={course} />);
    const strip = screen.getByRole("navigation", { name: "Course" });
    expect(
      [...strip.querySelectorAll(".stn")].map(
        (e) => `${e.textContent}:${e.classList[1]}`,
      ),
    ).toEqual(["Plan:done", "Units:run", "Merge:pending"]);
  });

  it("folds a phase done, counts a step's passes, marks the step waiting on the owner", () => {
    const course: Course = {
      steps: [
        step("plan", "done"),
        step("plan_check", "done"),
        step("units", "done"),
        step("code_review", "done"),
        step("gate", "done"),
        step("merge", "pending"),
        step("release", "pending"),
      ],
    };
    const items = [
      pass({ step: "plan", seq: 1, at: T, end: T }, course),
      pass({ step: "plan_check", seq: 2, at: T, end: T }, course),
      pass({ step: "units", seq: 3, at: T, end: T }, course),
      pass({ step: "code_review", seq: 4, at: T, end: T }, course),
      pass({ step: "gate", seq: 5, at: T, end: T }, course),
      pass({ step: "gate", seq: 6, at: T, end: T }, course),
      pass({ step: "gate", seq: 7, at: T, end: T }, course),
    ];
    render(<CourseStrip items={items} course={course} waitsAt="merge" />);
    const strip = screen.getByRole("navigation", { name: "Course" });
    expect(shown(strip)).toEqual([
      "Plan:done",
      "Code:done",
      "Gate×3:done",
      "Mergewaiting on you:wait",
      "Release:pending",
    ]);
    expect(screen.getByRole("button", { name: "Plan" })).toHaveAttribute(
      "title",
      "Plan → Plan check",
    );
    expect(strip.querySelectorAll(".stn-arw")).toHaveLength(4);
  });

  it("folds a phase still to come", () => {
    const course: Course = {
      steps: [
        step("plan", "running"),
        step("units", "pending"),
        step("code_review", "pending"),
        step("gate", "pending"),
        step("merge", "pending"),
      ],
    };
    render(<CourseStrip items={[]} course={course} />);
    const strip = screen.getByRole("navigation", { name: "Course" });
    expect(shown(strip)).toEqual(["Plan:run", "Code:pending", "Ship:pending"]);
  });

  it("keeps a step that wants a look out of a fold, and leaves out a step that does not apply", () => {
    const course: Course = {
      steps: [
        step("plan", "none"),
        step("plan_check", "none"),
        step("units", "done"),
        step("code_review", "missing"),
        step("gate", "stale"),
        step("merge", "pending"),
      ],
    };
    render(<CourseStrip items={[]} course={course} />);
    const strip = screen.getByRole("navigation", { name: "Course" });
    expect(shown(strip)).toEqual([
      "Units:done",
      "Code review:bad",
      "Gate:warn",
      "Merge:pending",
    ]);
  });

  it("shows a step running again as running, its earlier pass ended", () => {
    const course: Course = {
      steps: [step("plan", "done"), step("plan_check", "running")],
    };
    const items = [
      pass({ step: "plan", seq: 1, at: T, end: T }, course),
      pass({ step: "plan_check", seq: 2, at: T, end: T }, course),
    ];
    render(<CourseStrip items={items} course={course} />);
    const strip = screen.getByRole("navigation", { name: "Course" });
    expect(shown(strip)).toEqual(["Plan:done", "Plan check:run"]);
  });
});
