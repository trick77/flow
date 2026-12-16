import { render, screen } from "@testing-library/react";

import type { Course, CourseStep } from "../api/types.gen";
import type { MarkerItem, ResultItem } from "../timeline/fold";
import { markState, ResultRow, StepMarker } from "./Marks";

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

describe("StepMarker", () => {
  const looking: MarkerItem = {
    type: "marker",
    key: "m1",
    seq: 1,
    span: { step: "mock_review", seq: 1, at: "2026-12-16T10:00:00Z" },
    course: { steps: [{ id: "mock_review", state: "running", round: 1 }] },
  };
  const marker = (o: { wait?: boolean; rest?: boolean }) => {
    const { unmount } = render(
      <StepMarker
        item={looking}
        open
        wait={o.wait ?? false}
        rest={o.rest}
        onToggle={() => {}}
      />,
    );
    const el = screen.getByRole("button", { name: /Mock review/ });
    const out = {
      cls: el.className,
      fact: el.querySelector(".mk-f")?.textContent,
    };
    unmount();
    return out;
  };

  it("rests a pass that never ended in a frozen spec: no pulse, no running fact", () => {
    expect(marker({})).toEqual({ cls: "mk run", fact: "awaiting your look" });
    expect(marker({ wait: true }).cls).toBe("mk wait");
    expect(marker({ rest: true })).toEqual({ cls: "mk rest", fact: "" });
  });

  it("keeps an ended pass done at rest", () => {
    const ended = {
      ...looking,
      span: { ...looking.span, end: "2026-12-16T10:05:00Z" },
    };
    expect(markState(ended, false, true)).toBe("done");
  });
});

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
