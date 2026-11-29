import { render } from "@testing-library/react";

import { WorkingDots } from "./WorkingDots";

describe("WorkingDots", () => {
  it("is three empty dots hidden from screen readers", () => {
    const { container } = render(<WorkingDots />);
    const dots = container.firstElementChild as HTMLElement;
    expect(dots).toHaveClass("dots");
    expect(dots).toHaveAttribute("aria-hidden", "true");
    expect(dots.children).toHaveLength(3);
    expect(dots).toHaveTextContent(/^$/);
    expect(dots.querySelector("[role]")).toBeNull();
  });
});
