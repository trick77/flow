import { render, screen } from "@testing-library/react";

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
      <PlanResult item={plan()} at="2026-12-12T17:07:00Z" />,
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
      <PlanResult item={plan({ request: { requestId: "r1", plan: "- a" } })} />,
    );
    expect(screen.getByRole("heading", { name: "Plan" })).toBeInTheDocument();
  });

  it("says while it waits for the owner, and when the owner asked for changes", () => {
    const { rerender, container } = render(
      <PlanResult item={plan({ open: true, resolved: undefined })} />,
    );
    expect(container.querySelector(".rs-st")).toHaveTextContent(
      "Awaiting your approval",
    );
    expect(container.querySelector(".rs-st")).toHaveClass("sun");
    rerender(
      <PlanResult
        item={plan({ resolved: { requestId: "r1", decision: "rejected" } })}
      />,
    );
    expect(container.querySelector(".rs-st")).toHaveTextContent(
      "Changes asked",
    );
  });
});
