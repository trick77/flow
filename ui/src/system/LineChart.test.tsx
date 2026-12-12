import { fireEvent, render, screen } from "@testing-library/react";

import { LineChart, type LineSeries } from "./LineChart";

const MIN = 60_000;

// Buckets at 0..3 and 6..7 minutes: 4 and 5 are missing.
const points = [0, 1, 2, 3, 6, 7].map((m) => ({ t: m * MIN, v: m * 10 }));

function chart(series: LineSeries[]) {
  return render(
    <LineChart
      series={series}
      from={0}
      to={8 * MIN}
      step={MIN}
      formatValue={(v) => `${v}%`}
      formatTime={(t) => `m${t / MIN}`}
      title="CPU pressure"
    />,
  );
}

describe("LineChart", () => {
  it("breaks the line at a gap", () => {
    const { container } = chart([{ key: "cpu", label: "CPU", points }]);
    expect(
      container.querySelectorAll('[data-series="cpu"] [data-run]'),
    ).toHaveLength(2);
  });

  it("shows the latest point on focus and steps with the arrow keys", () => {
    chart([{ key: "cpu", label: "CPU", points }]);
    const plot = screen.getByRole("group", { name: "CPU pressure" });
    fireEvent.focus(plot);
    expect(screen.getByRole("status")).toHaveTextContent("70%m7");
    fireEvent.keyDown(plot, { key: "ArrowLeft" });
    expect(screen.getByRole("status")).toHaveTextContent("60%m6");
  });
});
