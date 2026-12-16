import { render, screen } from "@testing-library/react";

import type { Course, CourseStep } from "../api/types.gen";
import type { ResultItem } from "../timeline/fold";
import { ResultRow } from "./Marks";

const item = (check: Partial<CourseStep>): ResultItem => {
  const course: Course = {
    steps: [{ id: "plan_check", state: "done", round: 1, ...check }],
    objections: [{ claim: "a", pass: 1 }],
  };
  return {
    type: "result",
    key: "r1",
    seq: 1,
    step: "plan_check",
    at: "2026-12-16T10:00:00Z",
    course,
  };
};

describe("ResultRow", () => {
  it("names the plan check's model after its title", () => {
    render(
      <ResultRow
        item={item({ provider: "opencode", model: "deepseek/deepseek-v4" })}
        full
        sessionId="s1"
      />,
    );
    const head = screen.getByRole("region", { name: "Plan check" });
    expect(head.querySelector(".res-m")?.textContent).toBe(
      " · deepseek/deepseek-v4",
    );
  });

  it("names none for a check its host told no model of", () => {
    render(<ResultRow item={item({})} full sessionId="s1" />);
    expect(
      screen
        .getByRole("region", { name: "Plan check" })
        .querySelector(".res-m"),
    ).toBeNull();
  });
});
