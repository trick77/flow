import { fireEvent, render, screen } from "@testing-library/react";

import type { Course, CourseSpan, CourseStep } from "../api/types.gen";
import i18n from "../i18n";
import type { StationItem } from "../timeline/fold";
import { CourseLine } from "./CourseLine";
import { CourseStrip } from "./CourseStrip";
import { StationMarker } from "./Marks";
import { doneCount, problem, shownCurrent, summary } from "./model";

const T = "2026-12-12T14:00:00Z";

const step = (
  id: CourseStep["id"],
  state: CourseStep["state"],
  more: Partial<CourseStep> = {},
): CourseStep => ({ id, state, round: 1, ...more });

const pass = (span: CourseSpan, course: Course): StationItem => ({
  type: "station",
  key: `station:${span.step}${span.repo ? `@${span.repo}` : ""}:${span.seq}`,
  seq: span.seq,
  span,
  course,
});

describe("the spec step", () => {
  // A build started from a spec: the spec step done from the start.
  const course: Course = {
    steps: [
      step("spec", "done", {
        at: T,
        spec: { sessionId: "spec1", title: "Limits", version: 3 },
      }),
      step("units", "pending"),
      step("code_review", "pending"),
      step("merge", "pending"),
    ],
  };

  it("reads title, version and approved, counts as done, never as a problem", () => {
    const t = i18n.getFixedT(null, "course");
    expect(summary(t, course.steps[0])).toMatch(/^Limits\s·\sv3\s·\sapproved$/);
    expect(shownCurrent(course)?.id).toBe("units");
    expect(problem(course)).toBeUndefined();
    expect(doneCount(course)).toBe(1);
    render(<CourseLine course={course} />);
    expect(screen.getByText("1 of 4")).toBeInTheDocument();
  });
});

describe("CourseStrip", () => {
  const c: Course = {
    steps: [
      step("plan", "running", { version: 2 }),
      step("plan_check", "done"),
      step("units", "pending"),
    ],
  };
  const items = [
    pass({ step: "plan", seq: 1, at: T, end: T }, c),
    pass({ step: "plan_check", seq: 5, at: T, end: T }, c),
    pass({ step: "plan", seq: 9, at: T }, c),
  ];

  it("lists the passes in time, the step again for each, then what is to come", () => {
    const { container } = render(
      <CourseStrip
        items={items}
        course={c}
        waitsAt="plan"
        tail={{ key: "build", name: "Build", fact: "", state: "pending" }}
      />,
    );
    expect(
      [...container.querySelectorAll(".stn")].map((e) => [
        e.textContent,
        e.className,
      ]),
    ).toEqual([
      ["Planv2", "stn done"],
      ["Plan check", "stn done"],
      ["Planv2", "stn wait"],
      ["Units", "stn pending"],
      ["Build", "stn pending"],
    ]);
  });

  it("opens a pass's folded marker on a click", () => {
    const onToggle = vi.fn();
    render(
      <>
        <CourseStrip items={items} course={c} />
        <StationMarker
          item={items[0]}
          open={false}
          wait={false}
          onToggle={onToggle}
        />
      </>,
    );
    fireEvent.click(screen.getAllByRole("button", { name: /^Plan/ })[0]);
    expect(onToggle).toHaveBeenCalledTimes(1);
  });
});
