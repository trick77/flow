import { fireEvent, render, screen, waitFor } from "@testing-library/react";

import type { PermissionMode } from "../api/types.gen";
import { resources } from "../i18n/resources";
import type { PlanItem } from "./fold";
import { PlanCard } from "./PlanCard";

const en = resources.en;

const CRIT =
  "## Acceptance criteria\n\n- AC-1: Merge is refused (check: Go-Test gateStep).\n\n## Risks\n\n- AC-2 depends on the sidecar";

function item(over: Partial<PlanItem> = {}): PlanItem {
  return {
    type: "plan",
    key: "plan:p-1",
    request: {
      requestId: "p-1",
      plan: "# Move the job queue\n\n1. Add migration `0044_pg_jobs.sql`.\n2. Switch with **BACKEND_QUEUE**.",
    },
    open: true,
    ...over,
  };
}

// The card's buttons by accessible name: the copy icon has no text.
const buttons = () =>
  screen
    .getAllByRole("button")
    .map((b) => b.getAttribute("aria-label") ?? b.textContent);

const posted = (fetchMock: ReturnType<typeof vi.fn>) =>
  JSON.parse(String(fetchMock.mock.calls[0][1]?.body));

// Every mode the contract knows, as the catalog lists them.
const ALL = ["plan", "auto"] as const;

describe("PlanCard", () => {
  const fetchMock = vi.fn<typeof fetch>();
  beforeEach(() => {
    fetchMock.mockReset();
    vi.stubGlobal("fetch", fetchMock);
  });
  afterEach(() => vi.unstubAllGlobals());

  it("renders the plan as Markdown and approves in the catalog's mode", async () => {
    fetchMock.mockResolvedValueOnce(new Response(null, { status: 204 }));
    render(<PlanCard item={item()} sessionId="s1" modes={ALL} />);
    expect(screen.getByText(en.timeline.awaitingApproval)).toHaveClass(
      "pill-sun",
    );
    expect(
      screen.getByRole("heading", { name: "Move the job queue" }),
    ).toBeInTheDocument();
    expect(screen.getAllByRole("listitem")).toHaveLength(2);
    expect(screen.getByText("0044_pg_jobs.sql").tagName).toBe("CODE");
    // Approve and keep planning: no mode to pick.
    expect(buttons()).toEqual([
      en.timeline.copyPlan,
      en.timeline.approvePlan,
      en.timeline.keepPlanning,
    ]);
    const approve = screen.getByRole("button", {
      name: en.timeline.approvePlan,
    });
    fireEvent.click(approve);
    expect(fetchMock.mock.calls[0][0]).toBe("/api/sessions/s1/plans/p-1");
    expect(posted(fetchMock)).toEqual({ decision: "approved", mode: "auto" });
    await waitFor(() => expect(approve).toBeDisabled());
  });

  // auto within the cap, else no mode: a cap of plan keeps the session
  // planning, and a cap of a removed mode holds nothing back.
  it.each([
    ["no cap", undefined, { decision: "approved", mode: "auto" }],
    ["a cap of auto", "auto", { decision: "approved", mode: "auto" }],
    ["a cap of plan", "plan", { decision: "approved" }],
    ["a removed cap", "full_access", { decision: "approved", mode: "auto" }],
  ])("approves under %s", (_, cap, body) => {
    fetchMock.mockResolvedValueOnce(new Response(null, { status: 204 }));
    render(
      <PlanCard
        item={item()}
        sessionId="s1"
        modeCap={cap as PermissionMode | undefined}
      />,
    );
    expect(screen.getAllByRole("button")).toHaveLength(3);
    fireEvent.click(
      screen.getByRole("button", { name: en.timeline.approvePlan }),
    );
    expect(posted(fetchMock)).toEqual(body);
  });

  it("keeps planning with feedback", () => {
    fetchMock.mockResolvedValueOnce(new Response(null, { status: 204 }));
    render(<PlanCard item={item()} sessionId="s1" />);
    fireEvent.click(
      screen.getByRole("button", { name: en.timeline.keepPlanning }),
    );
    const box = screen.getByRole("textbox", { name: en.timeline.planFeedback });
    expect(box).toHaveFocus();
    fireEvent.click(screen.getByRole("button", { name: en.timeline.cancel }));
    expect(screen.queryByRole("textbox")).toBeNull();
    fireEvent.click(
      screen.getByRole("button", { name: en.timeline.keepPlanning }),
    );
    fireEvent.change(
      screen.getByRole("textbox", { name: en.timeline.planFeedback }),
      { target: { value: " Smaller steps " } },
    );
    fireEvent.click(
      screen.getByRole("button", { name: en.timeline.sendFeedback }),
    );
    expect(posted(fetchMock)).toEqual({
      decision: "rejected",
      feedback: "Smaller steps",
    });
  });

  it("says why a reply failed and lets it be sent again", async () => {
    fetchMock.mockResolvedValueOnce(
      new Response(JSON.stringify({ code: "not_implemented" }), {
        status: 501,
      }),
    );
    render(<PlanCard item={item()} sessionId="s1" />);
    fireEvent.click(
      screen.getByRole("button", { name: en.timeline.approvePlan }),
    );
    expect(await screen.findByRole("alert")).toHaveTextContent(
      en.errors.not_implemented,
    );
    expect(
      screen.getByRole("button", { name: en.timeline.approvePlan }),
    ).toBeEnabled();
  });

  it("shrinks to its outcome", () => {
    render(
      <PlanCard
        item={item({
          open: false,
          resolved: { requestId: "p-1", decision: "approved", mode: "auto" },
        })}
        sessionId="s1"
      />,
    );
    expect(document.querySelector(".resolved")?.textContent).toBe(
      `${en.timeline.planApproved}${en.timeline.separator}continues in Auto`,
    );
  });

  // The fold keeps a plan open after its turn ended (a stopped host): the
  // card is the same, and the reply goes out.
  it("keeps its buttons when its turn has ended", () => {
    fetchMock.mockResolvedValueOnce(new Response(null, { status: 204 }));
    render(<PlanCard item={item({ turn: "t1", open: true })} sessionId="s1" />);
    expect(screen.getByText(en.timeline.awaitingApproval)).toHaveClass(
      "pill-sun",
    );
    expect(buttons()).toEqual([
      en.timeline.copyPlan,
      en.timeline.approvePlan,
      en.timeline.keepPlanning,
    ]);
    fireEvent.click(
      screen.getByRole("button", { name: en.timeline.approvePlan }),
    );
    expect(posted(fetchMock)).toEqual({ decision: "approved", mode: "auto" });
  });

  it.each([
    ["expired", { requestId: "p-1", decision: "expired" } as const],
    ["closed by a later turn, with no resolution", undefined],
  ])("says a plan %s was not answered, in no error look", (_, resolved) => {
    render(<PlanCard item={item({ open: false, resolved })} sessionId="s1" />);
    const line = document.querySelector(".resolved");
    expect(line?.textContent).toBe("Plan not answered");
    expect(line).toHaveClass("note");
    expect(line).not.toHaveClass("denied");
    expect(screen.queryByRole("button")).toBeNull();
  });

  it("copies the plan's Markdown as written", async () => {
    const writeText = vi.fn(() => Promise.resolve());
    vi.stubGlobal("navigator", { ...navigator, clipboard: { writeText } });
    render(
      <PlanCard
        item={item({ request: { requestId: "p-1", plan: CRIT } })}
        sessionId="s1"
      />,
    );
    fireEvent.click(screen.getByRole("button", { name: en.timeline.copyPlan }));
    expect(writeText).toHaveBeenCalledWith(CRIT);
    expect(
      await screen.findByRole("button", { name: en.timeline.codeCopied }),
    ).toBeInTheDocument();
    expect(fetchMock).not.toHaveBeenCalled();
  });

  it("shows the plan's acceptance criteria as rows", () => {
    render(
      <PlanCard
        item={item({ request: { requestId: "p-1", plan: CRIT } })}
        sessionId="s1"
        modes={ALL}
      />,
    );
    const row = screen.getByText("AC-1").closest("li");
    expect(row).toHaveClass("ac-item");
    expect(screen.getByText("AC-1")).toHaveClass("ac-id");
    expect(row?.querySelector(".ac-check-k")).toHaveTextContent(
      en.timeline.acCheck,
    );
    expect(row?.querySelector(".ac-check-t")).toHaveTextContent(
      "Go-Test gateStep",
    );
    expect(row).toHaveTextContent(/Merge is refused\.Check/);
    expect(screen.getByText("AC-2 depends on the sidecar")).not.toHaveClass(
      "ac-item",
    );
  });
});
