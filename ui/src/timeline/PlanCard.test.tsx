import { fireEvent, render, screen, waitFor } from "@testing-library/react";

import type { PermissionMode } from "../api/types.gen";
import { resources } from "../i18n/resources";
import type { PlanItem } from "./fold";
import { continueModes, defaultContinueMode, PlanCard } from "./PlanCard";

const en = resources.en;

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
    render(<PlanCard item={item()} sessionId="s1" mode="plan" modes={ALL} />);
    expect(screen.getByText(en.timeline.awaitingApproval)).toHaveClass(
      "pill-sun",
    );
    expect(
      screen.getByRole("heading", { name: "Move the job queue" }),
    ).toBeInTheDocument();
    expect(screen.getAllByRole("listitem")).toHaveLength(2);
    expect(screen.getByText("0044_pg_jobs.sql").tagName).toBe("CODE");
    // One mode to continue in: nothing to pick.
    expect(screen.queryByRole("button", { name: /^Continue in/ })).toBeNull();
    const approve = screen.getByRole("button", {
      name: en.timeline.approvePlan,
    });
    fireEvent.click(approve);
    expect(fetchMock.mock.calls[0][0]).toBe("/api/sessions/s1/plans/p-1");
    expect(posted(fetchMock)).toEqual({ decision: "approved", mode: "auto" });
    await waitFor(() => expect(approve).toBeDisabled());
  });

  it("offers no picker with the default modes and approves in auto", () => {
    fetchMock.mockResolvedValueOnce(new Response(null, { status: 204 }));
    render(<PlanCard item={item()} sessionId="s1" mode="plan" />);
    expect(screen.queryByRole("button", { name: /^Continue in/ })).toBeNull();
    fireEvent.click(
      screen.getByRole("button", { name: en.timeline.approvePlan }),
    );
    expect(posted(fetchMock)).toEqual({ decision: "approved", mode: "auto" });
  });

  it("approves without a mode under a cap of plan", () => {
    fetchMock.mockResolvedValueOnce(new Response(null, { status: 204 }));
    render(
      <PlanCard
        item={item()}
        sessionId="s1"
        mode="plan"
        modes={ALL}
        modeCap="plan"
      />,
    );
    fireEvent.click(
      screen.getByRole("button", { name: en.timeline.approvePlan }),
    );
    expect(posted(fetchMock)).toEqual({ decision: "approved" });
  });

  it("approves an orchestrator session in auto by default", () => {
    fetchMock.mockResolvedValueOnce(new Response(null, { status: 204 }));
    render(
      <PlanCard
        item={item()}
        sessionId="s1"
        mode="plan"
        modes={ALL}
        role="orchestrator"
      />,
    );
    fireEvent.click(
      screen.getByRole("button", { name: en.timeline.approvePlan }),
    );
    expect(posted(fetchMock)).toEqual({ decision: "approved", mode: "auto" });
  });

  it("holds an orchestrator session's default to the cap", () => {
    fetchMock.mockResolvedValueOnce(new Response(null, { status: 204 }));
    render(
      <PlanCard
        item={item()}
        sessionId="s1"
        mode="plan"
        modes={ALL}
        modeCap="plan"
        role="orchestrator"
      />,
    );
    fireEvent.click(
      screen.getByRole("button", { name: en.timeline.approvePlan }),
    );
    expect(posted(fetchMock)).toEqual({ decision: "approved" });
  });

  it("approves in auto under a cap of a removed mode", () => {
    fetchMock.mockResolvedValueOnce(new Response(null, { status: 204 }));
    render(
      <PlanCard
        item={item()}
        sessionId="s1"
        mode={"accept_edits" as PermissionMode}
        modes={ALL}
        modeCap={"full_access" as PermissionMode}
      />,
    );
    fireEvent.click(
      screen.getByRole("button", { name: en.timeline.approvePlan }),
    );
    expect(posted(fetchMock)).toEqual({ decision: "approved", mode: "auto" });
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

  it("rejects without feedback too", () => {
    fetchMock.mockResolvedValueOnce(new Response(null, { status: 204 }));
    render(<PlanCard item={item()} sessionId="s1" />);
    fireEvent.click(
      screen.getByRole("button", { name: en.timeline.keepPlanning }),
    );
    fireEvent.click(
      screen.getByRole("button", { name: en.timeline.sendFeedback }),
    );
    expect(posted(fetchMock)).toEqual({ decision: "rejected" });
  });

  const openFeedback = () => {
    fireEvent.click(
      screen.getByRole("button", { name: en.timeline.keepPlanning }),
    );
    return screen.getByRole("textbox", { name: en.timeline.planFeedback });
  };

  it("sends the feedback on Enter", () => {
    fetchMock.mockResolvedValueOnce(new Response(null, { status: 204 }));
    render(<PlanCard item={item()} sessionId="s1" />);
    const box = openFeedback();
    fireEvent.change(box, { target: { value: " Smaller steps " } });
    fireEvent.keyDown(box, { key: "Enter" });
    expect(fetchMock).toHaveBeenCalledTimes(1);
    expect(posted(fetchMock)).toEqual({
      decision: "rejected",
      feedback: "Smaller steps",
    });
    fireEvent.keyDown(box, { key: "Enter" });
    expect(fetchMock).toHaveBeenCalledTimes(1);
  });

  it("sends no feedback on Shift+Enter or while composing", () => {
    render(<PlanCard item={item()} sessionId="s1" />);
    const box = openFeedback();
    fireEvent.change(box, { target: { value: "Smaller steps" } });
    fireEvent.keyDown(box, { key: "Enter", shiftKey: true });
    expect(fetchMock).not.toHaveBeenCalled();
    fireEvent.keyDown(box, { key: "Enter", isComposing: true });
    expect(fetchMock).not.toHaveBeenCalled();
    // Safari's IME confirm: after compositionend, keyCode 229.
    fireEvent.keyDown(box, { key: "Enter", keyCode: 229 });
    expect(fetchMock).not.toHaveBeenCalled();
  });

  it("sends nothing on a held Enter", () => {
    // Enter on Keep planning mounts the autofocused box; the key's
    // auto-repeat lands in it and must not reject the plan.
    render(<PlanCard item={item()} sessionId="s1" />);
    const box = openFeedback();
    fireEvent.keyDown(box, { key: "Enter", repeat: true });
    expect(fetchMock).not.toHaveBeenCalled();
  });

  it("sends nothing on Enter in an empty box", () => {
    render(<PlanCard item={item()} sessionId="s1" />);
    const box = openFeedback();
    fireEvent.keyDown(box, { key: "Enter" });
    expect(fetchMock).not.toHaveBeenCalled();
    expect(box).toHaveValue("");
    fireEvent.change(box, { target: { value: "  " } });
    fireEvent.keyDown(box, { key: "Enter" });
    expect(fetchMock).not.toHaveBeenCalled();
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

  it("approves without a mode when none can be offered", () => {
    fetchMock.mockResolvedValueOnce(new Response(null, { status: 204 }));
    render(<PlanCard item={item()} sessionId="s1" modes={["plan"]} />);
    expect(screen.queryByRole("button", { name: /^Continue in/ })).toBeNull();
    fireEvent.click(
      screen.getByRole("button", { name: en.timeline.approvePlan }),
    );
    expect(posted(fetchMock)).toEqual({ decision: "approved" });
  });

  it("shrinks to its outcome", () => {
    const { rerender } = render(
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
    rerender(
      <PlanCard
        item={item({
          open: false,
          resolved: { requestId: "p-1", decision: "approved" },
        })}
        sessionId="s1"
      />,
    );
    expect(document.querySelector(".resolved")?.textContent).toBe(
      en.timeline.planApproved,
    );
    rerender(
      <PlanCard
        item={item({
          open: false,
          resolved: {
            requestId: "p-1",
            decision: "rejected",
            feedback: "Smaller steps",
          },
        })}
        sessionId="s1"
      />,
    );
    expect(document.querySelector(".resolved")?.textContent).toBe(
      `${en.timeline.planRejected}${en.timeline.separator}Smaller steps`,
    );
    rerender(
      <PlanCard
        item={item({
          open: false,
          resolved: { requestId: "p-1", decision: "expired" },
        })}
        sessionId="s1"
      />,
    );
    expect(document.querySelector(".resolved.denied")).toHaveTextContent(
      en.timeline.planExpired,
    );
  });

  // Logs keep the modes of their day: an approval into a removed mode shows
  // as approved, without a mode, and nothing throws.
  it.each(["accept_edits", "full_access", "ask"])(
    "shows a plan approved into the removed mode %s without the mode",
    (mode) => {
      render(
        <PlanCard
          item={item({
            open: false,
            resolved: {
              requestId: "p-1",
              decision: "approved",
              mode: mode as PermissionMode,
            },
          })}
          sessionId="s1"
        />,
      );
      expect(document.querySelector(".resolved")?.textContent).toBe(
        en.timeline.planApproved,
      );
    },
  );

  it("offers the modes after plan, within the cap", () => {
    expect(continueModes(ALL)).toEqual(["auto"]);
    expect(continueModes(ALL, "auto")).toEqual(["auto"]);
    expect(continueModes(ALL, "plan")).toEqual([]);
    // A cap of a removed mode, as an old log holds it, holds nothing back.
    expect(continueModes(ALL, "accept_edits" as PermissionMode)).toEqual([
      "auto",
    ]);
    // A removed mode a catalog would still list is not offered.
    expect(
      continueModes(["plan", "accept_edits" as PermissionMode, "auto"]),
    ).toEqual(["auto"]);
    expect(defaultContinueMode(["auto"], "auto")).toBe("auto");
    expect(defaultContinueMode(["auto"], "plan")).toBe("auto");
    expect(defaultContinueMode([])).toBeUndefined();
    expect(defaultContinueMode(["auto"], "plan", "standard")).toBe("auto");
    expect(defaultContinueMode(["auto"], "plan", "orchestrator")).toBe("auto");
    expect(
      defaultContinueMode(["auto"], "accept_edits" as PermissionMode),
    ).toBe("auto");
  });
});
