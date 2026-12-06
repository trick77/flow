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
    const { rerender } = render(
      <PlanPanel
        plan={item({
          resolved: { requestId: "p-1", decision: "approved", mode: "auto" },
        })}
        onClose={() => {}}
      />,
    );
    expect(
      screen.getByRole("heading", { name: "Move the job queue" }),
    ).toBeInTheDocument();
    const panel = screen.getByRole("complementary", {
      name: en.panel.planLabel,
    });
    expect(panel).toHaveTextContent("Plan approved · continues in Auto");

    rerender(
      <PlanPanel
        plan={item({
          resolved: {
            requestId: "p-1",
            decision: "rejected",
            feedback: "Smaller steps",
          },
        })}
        onClose={() => {}}
      />,
    );
    expect(panel).toHaveTextContent("Kept planning · Smaller steps");

    rerender(
      <PlanPanel
        plan={item({ resolved: { requestId: "p-1", decision: "expired" } })}
        onClose={() => {}}
      />,
    );
    expect(panel).toHaveTextContent(en.timeline.planExpired);

    // Open: decided in its card, here only shown.
    rerender(<PlanPanel plan={item({ open: true })} onClose={() => {}} />);
    expect(panel).toHaveTextContent(en.timeline.awaitingApproval);
    expect(
      screen.queryByRole("button", { name: en.timeline.approvePlan }),
    ).toBeNull();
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
    expect(
      screen.getByRole("button", { name: en.panel.planCopied }),
    ).toBeInTheDocument();
  });

  it("says when the copy failed, then offers it again", async () => {
    vi.useFakeTimers();
    vi.stubGlobal("navigator", {
      ...navigator,
      clipboard: { writeText: () => Promise.reject(new Error("no")) },
    });
    try {
      render(<PlanPanel plan={item()} onClose={() => {}} />);
      await act(async () => {
        fireEvent.click(
          screen.getByRole("button", { name: en.panel.copyPlan }),
        );
      });
      expect(
        screen.getByRole("button", { name: en.panel.planCopyFailed }),
      ).toBeInTheDocument();
      act(() => vi.advanceTimersByTime(1500));
      expect(
        screen.getByRole("button", { name: en.panel.copyPlan }),
      ).toBeInTheDocument();
    } finally {
      vi.useRealTimers();
    }
  });

  it("closes from its button", () => {
    const onClose = vi.fn();
    render(<PlanPanel plan={item()} onClose={onClose} />);
    fireEvent.click(screen.getByRole("button", { name: en.panel.close }));
    expect(onClose).toHaveBeenCalled();
  });
});
