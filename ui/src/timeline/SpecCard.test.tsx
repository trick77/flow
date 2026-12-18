import { fireEvent, render, screen } from "@testing-library/react";

import { SpecCard } from "./SpecCard";

describe("SpecCard", () => {
  it("shows the unfolded plan's acceptance criteria as rows", () => {
    render(
      <SpecCard
        spec={{
          sessionId: "s2",
          title: "Gate",
          plan: "## Acceptance criteria\n\n- AC-1: Merge is refused (check: Go-Test gateStep).\n\n## Risks\n\n- AC-2 depends on the sidecar",
        }}
      />,
    );
    fireEvent.click(screen.getByRole("button", { expanded: false }));
    const row = screen.getByText("AC-1").closest("li");
    expect(row).toHaveClass("ac-item");
    expect(row?.querySelector(".ac-check-t")).toHaveTextContent(
      "Go-Test gateStep",
    );
    expect(screen.getByText("AC-2 depends on the sidecar")).not.toHaveClass(
      "ac-item",
    );
  });
});
