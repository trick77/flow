import { act, fireEvent, render, screen } from "@testing-library/react";

import { resources } from "../i18n/resources";
import type { PlanItem } from "../timeline/fold";
import { PlanPanel } from "./PlanPanel";

const en = resources.en;

function item(over: Partial<PlanItem> = {}): PlanItem {
  return {
    type: "plan",
    key: "plan:p-1",
    request: { requestId: "p-1", plan: "# Move the job queue\n\n1. Migrate." },
    open: false,
    ...over,
  };
}

describe("PlanPanel", () => {
  afterEach(() => vi.unstubAllGlobals());

  it("shows the plan as Markdown with how it was decided", () => {
    const onClose = vi.fn();
    render(
      <PlanPanel
        plan={item({
          resolved: { requestId: "p-1", decision: "approved", mode: "auto" },
        })}
        onClose={onClose}
      />,
    );
    expect(
      screen.getByRole("heading", { name: "Move the job queue" }),
    ).toBeInTheDocument();
    expect(
      screen.getByRole("complementary", { name: en.panel.planLabel }),
    ).toHaveTextContent("Plan approved · continues in Auto");
    fireEvent.click(screen.getByRole("button", { name: en.panel.close }));
    expect(onClose).toHaveBeenCalled();
  });

  it("says a plan still waits after its turn ended, and one not answered", () => {
    const { rerender } = render(
      <PlanPanel plan={item({ open: true })} onClose={() => {}} />,
    );
    expect(screen.getByText(en.timeline.awaitingApproval)).toHaveClass(
      "pill-sun",
    );
    rerender(
      <PlanPanel
        plan={item({ resolved: { requestId: "p-1", decision: "expired" } })}
        onClose={() => {}}
      />,
    );
    const line = screen.getByText("Plan not answered").closest(".resolved");
    expect(line).toHaveClass("note");
    expect(line).not.toHaveClass("denied");
  });

  it("copies the plan's Markdown", async () => {
    const writeText = vi.fn(() => Promise.resolve());
    vi.stubGlobal("navigator", { ...navigator, clipboard: { writeText } });
    render(<PlanPanel plan={item()} onClose={() => {}} />);
    await act(async () => {
      fireEvent.click(screen.getByRole("button", { name: en.panel.copyPlan }));
    });
    expect(writeText).toHaveBeenCalledWith(
      "# Move the job queue\n\n1. Migrate.",
    );
  });
});
