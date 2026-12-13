import { fireEvent, render, screen } from "@testing-library/react";

import type { PlanItem } from "../../timeline/fold";
import { planDoc, PlanResult } from "./PlanResult";

const MD =
  "# Stage C3: five cantons\n\n- One file per canton\n- A shared helper";

const plan = (more: Partial<PlanItem> = {}): PlanItem => ({
  type: "plan",
  key: "plan:r1",
  request: { requestId: "r1", plan: MD },
  open: false,
  resolved: { requestId: "r1", decision: "approved" },
  ...more,
});

describe("planDoc", () => {
  it("takes the first heading as the title and the rest as the body", () => {
    expect(planDoc(MD)).toEqual({
      title: "Stage C3: five cantons",
      body: "- One file per canton\n- A shared helper",
    });
    expect(planDoc("Intro\n\n## Steps ##\n\n1. a")).toEqual({
      title: "Steps",
      body: "Intro\n\n\n\n1. a",
    });
    expect(planDoc("- only points")).toEqual({
      title: "",
      body: "- only points",
    });
  });
});

describe("PlanResult", () => {
  it("shows an approved plan as a document with its approval time", () => {
    const { container } = render(
      <PlanResult plans={[plan()]} at="2026-12-12T17:07:00Z" />,
    );
    expect(
      screen.getByRole("heading", { name: "Stage C3: five cantons" }),
    ).toBeInTheDocument();
    expect(screen.getByText("One file per canton")).toBeInTheDocument();
    expect(container.querySelector(".rs-st")).toHaveTextContent(
      /^Approved \S+/,
    );
    // The heading is the title, not repeated in the body.
    expect(
      screen.getAllByText("Stage C3: five cantons", { exact: false }),
    ).toHaveLength(1);
  });

  it("is titled Plan when the plan has no heading", () => {
    render(
      <PlanResult
        plans={[plan({ request: { requestId: "r1", plan: "- a" } })]}
      />,
    );
    expect(screen.getByRole("heading", { name: "Plan" })).toBeInTheDocument();
  });

  it("says while it waits for the owner, and when the owner asked for changes", () => {
    const { rerender, container } = render(
      <PlanResult plans={[plan({ open: true, resolved: undefined })]} />,
    );
    expect(container.querySelector(".rs-st")).toHaveTextContent(
      "Awaiting your approval",
    );
    expect(container.querySelector(".rs-st")).toHaveClass("sun");
    rerender(
      <PlanResult
        plans={[plan({ resolved: { requestId: "r1", decision: "rejected" } })]}
      />,
    );
    expect(container.querySelector(".rs-st")).toHaveTextContent(
      "Changes asked",
    );
    // One plan: no tabs.
    expect(screen.queryByRole("tablist")).not.toBeInTheDocument();
  });

  describe("versions", () => {
    const v1 = plan({
      key: "plan:r1",
      request: { requestId: "r1", plan: "# First draft\n\n- old point" },
      resolved: { requestId: "r1", decision: "rejected" },
    });
    const v2 = plan({
      key: "plan:r2",
      request: { requestId: "r2", plan: "# Second draft\n\n- new point" },
      open: true,
      resolved: undefined,
    });

    it("tabs each version, the newest chosen, an older one replaced by it", () => {
      const { container } = render(<PlanResult plans={[v1, v2]} />);
      const tabs = screen.getAllByRole("tab");
      expect(tabs.map((t) => t.textContent)).toEqual(["v1", "v2"]);
      expect(tabs[1]).toHaveAttribute("aria-selected", "true");
      expect(
        screen.getByRole("heading", { name: "Second draft" }),
      ).toBeInTheDocument();
      expect(container.querySelector(".rs-st")).toHaveTextContent(
        "Awaiting your approval",
      );
      fireEvent.click(tabs[0]);
      expect(tabs[0]).toHaveAttribute("aria-selected", "true");
      expect(
        screen.getByRole("heading", { name: "First draft" }),
      ).toBeInTheDocument();
      expect(screen.getByText("old point")).toBeInTheDocument();
      expect(container.querySelector(".rs-st")).toHaveTextContent(
        "Replaced by v2",
      );
      expect(container.querySelector(".rs-st")).not.toHaveClass("sun");
    });

    it("numbers the newest as the course's version", () => {
      render(<PlanResult plans={[v1, v2]} version={3} />);
      expect(screen.getAllByRole("tab").map((t) => t.textContent)).toEqual([
        "v2",
        "v3",
      ]);
    });
  });
});
