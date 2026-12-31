import { fireEvent, render, screen } from "@testing-library/react";

import type { CoursePass } from "../../api/types.gen";
import { ReviewResult } from "./ReviewResult";

// The en spaces around a middot; toHaveTextContent reads them as plain ones.
const EN = String.fromCharCode(0x2002);
const DOT = `${EN}·${EN}`;

const first: CoursePass = {
  level: "high",
  count: 2,
  at: "2026-12-12T20:09:40Z",
  end: "2026-12-12T20:18:42Z",
  findings: [
    { file: "cantons/be.go", line: 112, summary: "rounds with floor" },
    { summary: "goldens cover single filers only" },
  ],
};
const clean: CoursePass = {
  level: "high",
  at: "2026-12-12T20:41:30Z",
  end: "2026-12-12T20:44:42Z",
};
const running: CoursePass = { level: "high", at: "2026-12-12T20:41:30Z" };

describe("ReviewResult", () => {
  // The fixtures are stamped 2026-12-12: a stamp of today reads as its time
  // of day only.
  beforeEach(() => {
    vi.useFakeTimers({ toFake: ["Date"] });
    vi.setSystemTime(new Date("2026-12-12T12:00:00Z"));
  });
  afterEach(() => vi.useRealTimers());

  it("lists one pass's findings without tabs and without a fixed mark", () => {
    render(<ReviewResult passes={[first]} />);
    expect(screen.queryByRole("tablist")).not.toBeInTheDocument();
    const items = screen.getAllByRole("listitem");
    expect(items[0]).toHaveTextContent("cantons/be.go:112rounds with floor");
    expect(items[1]).toHaveTextContent(/^goldens cover single filers only$/);
  });

  it("shows a tab per pass, the newest chosen, and switches", () => {
    render(<ReviewResult passes={[first, clean]} />);
    const tabs = screen.getAllByRole("tab");
    expect(tabs.map((t) => t.textContent)).toEqual([
      `Pass 1${DOT}2`,
      `Pass 2${DOT}clean`,
    ]);
    expect(tabs[1]).toHaveAttribute("aria-selected", "true");
    expect(screen.getByRole("tabpanel")).toHaveTextContent(
      "No findings. The pass at level high reported none.",
    );
    expect(screen.getByRole("tabpanel")).toHaveTextContent("3m 12s");
    fireEvent.click(tabs[0]);
    expect(tabs[0]).toHaveAttribute("aria-selected", "true");
    expect(screen.getByRole("tabpanel")).toHaveTextContent("rounds with floor");
  });

  it("shows the running pass's line, its level and since when", () => {
    render(<ReviewResult passes={[first, running]} />);
    expect(screen.getAllByRole("tab")[1].textContent).toBe(
      `Pass 2${DOT}running`,
    );
    expect(screen.getByRole("tabpanel")).toHaveTextContent(
      /Reading the diff at level highsince \d\d:\d\d/,
    );
  });

  it("scrolls to a pass that begins while the result is open", () => {
    // jsdom lays nothing out: the switch is as wide as its tabs are many.
    const width = vi
      .spyOn(Element.prototype, "scrollWidth", "get")
      .mockImplementation(function (this: Element) {
        return this.childElementCount * 100;
      });
    const { rerender } = render(<ReviewResult passes={[first, clean]} />);
    expect(screen.getByRole("tablist").scrollLeft).toBe(200);
    rerender(<ReviewResult passes={[first, clean, running]} />);
    expect(screen.getByRole("tablist").scrollLeft).toBe(300);
    width.mockRestore();
  });

  it("takes the step's level for a pass without one", () => {
    render(
      <ReviewResult passes={[{ ...clean, level: undefined }]} level="medium" />,
    );
    expect(screen.getByText(/at level medium/)).toBeInTheDocument();
  });

  it("notes a cut output and the findings not listed", () => {
    render(
      <ReviewResult
        passes={[
          { ...first, cut: true, count: undefined },
          { ...first, count: 40 },
        ]}
      />,
    );
    expect(screen.getAllByRole("tab")[0].textContent).toBe(`Pass 1${DOT}cut`);
    expect(screen.getByText("38 more not listed")).toBeInTheDocument();
    fireEvent.click(screen.getAllByRole("tab")[0]);
    expect(
      screen.getByText("The output was cut: this list may be incomplete."),
    ).toBeInTheDocument();
  });
});
