import { render } from "@testing-library/react";

import type { CourseStep } from "../../api/types.gen";
import { GateResult } from "./GateResult";

const gate = (more: Partial<CourseStep> = {}): CourseStep => ({
  id: "gate",
  state: "done",
  round: 1,
  at: "2026-12-12T20:52:00Z",
  commit: "9c41e7a5b2d8f3e60a1b4c7d9e2f5a8b1c3d6e9f",
  ...more,
});

describe("GateResult", () => {
  // The fixtures are stamped 2026-12-12: a stamp of today reads as its time
  // of day only.
  beforeEach(() => {
    vi.useFakeTimers({ toFake: ["Date"] });
    vi.setSystemTime(new Date("2026-12-12T12:00:00Z"));
  });
  afterEach(() => vi.useRealTimers());

  it("says the gate passed on HEAD, its own line, time and when", () => {
    const { container } = render(
      <GateResult step={gate()} line="lint, tests, 45 goldens" ms={400_000} />,
    );
    expect(container.querySelector(".rs-txt")).toHaveTextContent(
      "Gate passed on HEAD 9c41e7a · lint, tests, 45 goldens",
    );
    expect(container.querySelector(".rs-tail")).toHaveTextContent(
      /^6m 40s · \d\d:\d\d$/,
    );
  });

  it("stops after the commit without the gate's line", () => {
    const { container } = render(<GateResult step={gate({ at: undefined })} />);
    expect(container.querySelector(".rs-txt")).toHaveTextContent(
      /^Gate passed on HEAD 9c41e7a$/,
    );
    expect(container.querySelector(".rs-tail")).toBeEmptyDOMElement();
  });

  it("renders nothing before it passed or without a commit", () => {
    const { container, rerender } = render(
      <GateResult step={gate({ state: "pending" })} />,
    );
    expect(container).toBeEmptyDOMElement();
    rerender(<GateResult step={gate({ commit: undefined })} />);
    expect(container).toBeEmptyDOMElement();
  });
});
