import { render, screen } from "@testing-library/react";

import type { CourseStep } from "../../api/types.gen";
import { MockReviewResult } from "./MockReviewResult";

const step = (state: CourseStep["state"]): CourseStep => ({
  id: "mock_review",
  state,
  round: 2,
  at: "2026-12-12T16:44:00Z",
});

describe("MockReviewResult", () => {
  it("says the mock was accepted with the plan, after how many rounds", () => {
    const { container } = render(
      <MockReviewResult step={step("done")} rounds={2} />,
    );
    expect(screen.getByText("Accepted with the plan")).toBeInTheDocument();
    // toHaveTextContent reads the en spaces around the middot as plain ones.
    expect(container.querySelector(".rs-txt")).toHaveTextContent(
      "Accepted with the plan · 2 rounds",
    );
    expect(container.querySelector(".rs-tail")).toHaveTextContent(/\d\d:\d\d/);
  });

  it("names one round as one", () => {
    const { container } = render(
      <MockReviewResult step={step("done")} rounds={1} />,
    );
    expect(container).toHaveTextContent("1 round");
  });

  it("shows nothing while the mock waits for the owner's look", () => {
    const { container } = render(
      <MockReviewResult step={step("running")} rounds={2} />,
    );
    expect(container).toBeEmptyDOMElement();
  });
});
