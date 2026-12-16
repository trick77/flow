import type { Course, CourseStep } from "../api/types.gen";
import i18n from "../i18n";
import { shownCurrent, summary } from "./model";

const T = "2026-12-12T14:00:00Z";

const step = (
  id: CourseStep["id"],
  state: CourseStep["state"],
  more: Partial<CourseStep> = {},
): CourseStep => ({ id, state, round: 1, ...more });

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

  it("reads title, version and approved; the course stands past it", () => {
    const t = i18n.getFixedT(null, "course");
    expect(summary(t, course.steps[0])).toMatch(/^Limits\s·\sv3\s·\sapproved$/);
    expect(shownCurrent(course)?.id).toBe("units");
  });
});
