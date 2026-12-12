import { render, screen } from "@testing-library/react";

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
});
