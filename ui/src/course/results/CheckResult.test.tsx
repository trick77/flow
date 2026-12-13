import { fireEvent, render, screen } from "@testing-library/react";

import { CheckResult } from "./CheckResult";

describe("CheckResult", () => {
  it("numbers the objections: claim, why, change", () => {
    render(
      <CheckResult
        objections={[
          {
            claim: "Uri publishes its table in January.",
            why: "the 2026 table is not out",
            change: "a draft table",
          },
          { claim: "Rounding moves C1." },
        ]}
      />,
    );
    const items = screen.getAllByRole("listitem");
    expect(items).toHaveLength(2);
    expect(items[0]).toHaveTextContent(
      "1Uri publishes its table in January.why: the 2026 table is not outchange: a draft table",
    );
    expect(items[1]).toHaveTextContent(/^2Rounding moves C1\.$/);
    // No mark that it was worked in: Flow does not see that.
    expect(screen.queryByText(/worked in/)).not.toBeInTheDocument();
  });

  it("renders nothing without objections", () => {
    const { container } = render(<CheckResult objections={[]} />);
    expect(container).toBeEmptyDOMElement();
  });

  it("tabs each pass, the newest chosen, with that pass's objections", () => {
    render(
      <CheckResult
        passes={2}
        objections={[
          { claim: "The day boundary is unclear.", pass: 1 },
          { claim: "A race at the cap.", pass: 1 },
          { claim: "Two caps can disagree.", pass: 2 },
        ]}
      />,
    );
    const tabs = screen.getAllByRole("tab");
    expect(tabs.map((t) => t.textContent)).toEqual(["Pass 1", "Pass 2"]);
    expect(tabs[1]).toHaveAttribute("aria-selected", "true");
    expect(screen.getAllByRole("listitem")).toHaveLength(1);
    expect(screen.getByText("Two caps can disagree.")).toBeInTheDocument();
    fireEvent.click(tabs[0]);
    expect(screen.getAllByRole("listitem")).toHaveLength(2);
    expect(
      screen.getByText("The day boundary is unclear."),
    ).toBeInTheDocument();
  });

  it("keeps one list with a single pass", () => {
    render(
      <CheckResult
        passes={1}
        objections={[{ claim: "A race at the cap.", pass: 1 }]}
      />,
    );
    expect(screen.queryByRole("tablist")).not.toBeInTheDocument();
    expect(screen.getAllByRole("listitem")).toHaveLength(1);
  });
});
