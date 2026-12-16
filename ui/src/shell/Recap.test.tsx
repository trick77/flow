import { fireEvent, render, screen } from "@testing-library/react";

import { RecapLine, RecapNote } from "./Recap";

describe("the recap", () => {
  it("renders nothing without a recap", () => {
    const { container } = render(
      <>
        <RecapLine recap={{}} />
        <RecapNote recap={{}} />
      </>,
    );
    expect(container).toBeEmptyDOMElement();
  });

  it("opens its panel when the sandbox goes down and keeps it open when it comes back", () => {
    const { rerender } = render(<RecapLine recap={{ text: "Gate green." }} />);
    expect(screen.queryByRole("region")).toBeNull();
    rerender(<RecapLine recap={{ text: "Gate green.", pinned: true }} />);
    expect(screen.getByRole("region", { name: "Recap" })).toHaveClass("inline");
    rerender(<RecapLine recap={{ text: "Gate green.", pinned: false }} />);
    const panel = screen.getByRole("region", { name: "Recap" });
    expect(panel).not.toHaveClass("inline");
    // Floating again: a click outside closes it.
    fireEvent.mouseDown(document.body);
    expect(screen.queryByRole("region")).toBeNull();
  });
});
