import { render, screen } from "@testing-library/react";

import type { Course } from "../api/types.gen";
import { CourseStrip } from "./CourseStrip";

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
});
