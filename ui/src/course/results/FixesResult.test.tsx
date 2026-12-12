import { render, screen } from "@testing-library/react";

import type { CourseUnit } from "../../api/types.gen";
import { FixesResult } from "./FixesResult";

const run = (id: string, more: Partial<CourseUnit> = {}): CourseUnit => ({
  id,
  step: "fixes",
  state: "done",
  at: "2026-12-12T20:18:46Z",
  ms: 1_334_000,
  ...more,
});

describe("FixesResult", () => {
  // The fixtures are stamped 2026-12-12: a stamp of today reads as its time
  // of day only.
  beforeEach(() => {
    vi.useFakeTimers({ toFake: ["Date"] });
    vi.setSystemTime(new Date("2026-12-12T12:00:00Z"));
  });
  afterEach(() => vi.useRealTimers());

  it("lists each run with the findings before it, its time and end", () => {
    render(
      <FixesResult
        runs={[
          run("a", { after: 8 }),
          run("b", { state: "running", ms: undefined }),
        ]}
      />,
    );
    const items = screen.getAllByRole("listitem");
    expect(items[0]).toHaveTextContent(
      /^Run 1 · after 8 findings22m 14s · \d\d:\d\d$/,
    );
    expect(items[1]).toHaveTextContent(/^Run 2since \d\d:\d\d$/);
    expect(screen.queryByText(/fixed/)).not.toBeInTheDocument();
  });

  it("names a run without a counted finding only by its number", () => {
    render(<FixesResult runs={[run("a")]} />);
    expect(screen.getByRole("listitem")).toHaveTextContent(/^Run 122m 14s/);
  });

  it("renders nothing without runs", () => {
    const { container } = render(<FixesResult runs={[]} />);
    expect(container).toBeEmptyDOMElement();
  });
});
