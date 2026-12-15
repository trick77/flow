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

  it("lists each step once in the course's order, its passes counted, then what is to come", () => {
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
      ["Plan×2v2waiting on you", "stn wait"],
      ["Plan check", "stn done"],
      ["Units", "stn pending"],
      ["Build", "stn trail pending"],
    ]);
  });

  it("opens the newest pass's folded marker on a click", () => {
    const onToggle = vi.fn();
    render(
      <>
        <CourseStrip items={items} course={c} />
        <StationMarker
          item={items[2]}
          open={false}
          wait={false}
          onToggle={onToggle}
        />
      </>,
    );
    fireEvent.click(screen.getByRole("button", { name: /^Plan×2/ }));
    expect(onToggle).toHaveBeenCalledTimes(1);
  });
});
