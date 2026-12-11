import { render, screen } from "@testing-library/react";

import { Meter } from "./Meter";

describe("Meter", () => {
  it.each([
    [0.74, "ok"],
    [0.75, "warn"],
    [0.89, "warn"],
    [0.9, "full"],
    [1, "full"],
  ])("tones a share of %d as %s", (ratio, tone) => {
    render(<Meter value={ratio * 200} max={200} label="Disk" />);
    expect(screen.getByRole("meter", { name: "Disk" })).toHaveAttribute(
      "data-tone",
      tone,
    );
  });

  it("names its values", () => {
    render(<Meter value={9.4} max={16} label="Memory" />);
    const meter = screen.getByRole("meter", { name: "Memory" });
    expect(meter).toHaveAttribute("aria-valuemin", "0");
    expect(meter).toHaveAttribute("aria-valuemax", "16");
    expect(meter).toHaveAttribute("aria-valuenow", "9.4");
    expect(meter.querySelector("span")).toHaveStyle({ width: "58.75%" });
  });

  it.each([
    [150, 100, "100", "100%", "full"],
    [-5, 100, "0", "0%", "ok"],
  ])("clamps %d of %d", (value, max, now, width, tone) => {
    render(<Meter value={value} max={max} label="CPU" />);
    const meter = screen.getByRole("meter");
    expect(meter).toHaveAttribute("aria-valuenow", now);
    expect(meter).toHaveAttribute("data-tone", tone);
    expect(meter.querySelector("span")).toHaveStyle({ width });
  });

  it.each([0, -1])("draws nothing without a whole (max %d)", (max) => {
    const { container } = render(<Meter value={5} max={max} label="CPU" />);
    expect(container).toBeEmptyDOMElement();
  });
});
