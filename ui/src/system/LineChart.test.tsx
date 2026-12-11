import { fireEvent, render, screen, within } from "@testing-library/react";

import { resources } from "../i18n/resources";
import { LineChart, type LineSeries } from "./LineChart";

const en = resources.en.system;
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
    const runs = container.querySelectorAll('[data-series="cpu"] [data-run]');
    expect(runs).toHaveLength(2);
    expect(runs[0].getAttribute("d")?.match(/[ML]/g)).toEqual([
      "M",
      "L",
      "L",
      "L",
    ]);
    expect(runs[1].getAttribute("d")?.match(/[ML]/g)).toEqual(["M", "L"]);
    // A single series gets its area, one per run.
    expect(container.querySelectorAll(".sys-area")).toHaveLength(2);
  });

  it("repeats the points in a hidden table", () => {
    chart([{ key: "cpu", label: "CPU", points }]);
    const table = screen.getByRole("table", { name: "CPU pressure" });
    const rows = within(table).getAllByRole("row");
    expect(rows[0]).toHaveTextContent(en.chartTime + "CPU");
    expect(rows.slice(1).map((r) => r.textContent)).toEqual([
      "m00%",
      "m110%",
      "m220%",
      "m330%",
      "m660%",
      "m770%",
    ]);
  });

  it("shows the latest point on focus and steps with the arrow keys", () => {
    chart([{ key: "cpu", label: "CPU", points }]);
    const plot = screen.getByRole("group", { name: "CPU pressure" });
    fireEvent.focus(plot);
    expect(screen.getByRole("status")).toHaveTextContent("70%m7");
    fireEvent.keyDown(plot, { key: "ArrowLeft" });
    expect(screen.getByRole("status")).toHaveTextContent("60%m6");
    fireEvent.blur(plot);
    expect(screen.getByRole("status")).toBeEmptyDOMElement();
  });

  it("names each series in the tip when there are several", () => {
    chart([
      { key: "a", label: "Mean", points },
      { key: "b", label: "Peak", points: points.slice(0, 2), dashed: true },
    ]);
    fireEvent.focus(screen.getByRole("group", { name: "CPU pressure" }));
    const status = screen.getByRole("status");
    expect(status).toHaveTextContent("Mean70%");
    expect(status).toHaveTextContent("Peak" + en.none);
  });

  it("holds each value until the next point and the last up to the end", () => {
    const { container } = render(
      <LineChart
        series={[
          {
            key: "w",
            label: "Weekly",
            points: [
              { t: 1 * MIN, v: 0.2 },
              { t: 3 * MIN, v: 0.5 },
            ],
          },
          { key: "o", label: "Opus", points: [{ t: 2 * MIN, v: 0.4 }] },
        ]}
        from={0}
        to={8 * MIN}
        step={MIN}
        yMax={1}
        hold
        formatValue={(v) => `${v * 100}%`}
        formatTime={(t) => `m${t / MIN}`}
        title="Utilisation"
      />,
    );
    const run = (key: string) =>
      container
        .querySelector(`[data-series="${key}"] [data-run]`)
        ?.getAttribute("d") ?? "";
    const weekly = run("w");
    expect(weekly.match(/[MLHV]/g)).toEqual(["M", "H", "V", "H"]);
    // The last segment reaches the window's end: the plot's right edge.
    const ends = (d: string) => Number(d.slice(d.lastIndexOf("H") + 1));
    expect(ends(weekly)).toBe(600);
    // One point still draws a line, from it to the end.
    expect(run("o").match(/[MLHV]/g)).toEqual(["M", "H"]);
    expect(ends(run("o"))).toBe(600);
    expect(container.querySelector(".sys-gapmark")).toBeNull();
    // The table holds each series' value at every report time.
    const rows = within(screen.getByRole("table", { name: "Utilisation" }))
      .getAllByRole("row")
      .slice(1)
      .map((r) => r.textContent);
    expect(rows).toEqual(["m120%" + en.none, "m220%40%", "m350%40%"]);
  });

  it("draws the newest bucket, one step before the end, inside the plot", () => {
    // The server's window ends with the bucket holding now: its start is to - step.
    const { container } = chart([
      {
        key: "cpu",
        label: "CPU",
        points: [
          { t: 6 * MIN, v: 10 },
          { t: 7 * MIN, v: 20 },
        ],
      },
    ]);
    const d =
      container
        .querySelector('[data-series="cpu"] [data-run]')
        ?.getAttribute("d") ?? "";
    const xs = [...d.matchAll(/[ML]([\d.-]+) /g)].map((m) => Number(m[1]));
    expect(xs).toHaveLength(2);
    // The plot is 600 wide without an axis; the newest point sits at its right edge.
    expect(xs[1]).toBe(600);
    for (const x of xs) {
      expect(x).toBeGreaterThanOrEqual(0);
      expect(x).toBeLessThanOrEqual(600);
    }
  });

  it("says so without samples", () => {
    chart([{ key: "cpu", label: "CPU", points: [] }]);
    expect(screen.getByText(en.noSamples)).toBeInTheDocument();
  });
});
