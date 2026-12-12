import { render, screen } from "@testing-library/react";

import { Meter } from "./Meter";

describe("Meter", () => {
  it.each([
    [0.74, "ok"],
    [0.75, "warn"],
    [0.9, "full"],
  ])("tones a share of %d as %s", (ratio, tone) => {
    render(<Meter value={ratio * 200} max={200} label="Disk" />);
    expect(screen.getByRole("meter", { name: "Disk" })).toHaveAttribute(
      "data-tone",
      tone,
    );
  });

  it("draws nothing without a whole", () => {
    const { container } = render(<Meter value={5} max={0} label="CPU" />);
    expect(container).toBeEmptyDOMElement();
  });
});
