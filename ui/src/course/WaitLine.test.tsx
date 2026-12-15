import { fireEvent, render, screen, waitFor } from "@testing-library/react";

import type { Course, CourseStep } from "../api/types.gen";
import { json, routeFetch } from "../test/routeFetch";
import type { PlanItem, TimelineItem } from "../timeline/fold";
import type { Station } from "./assign";
import type { Now } from "./model";
import { useSay, WaitingOn, WaitLine, waitOf } from "./WaitLine";

const step = (
  id: CourseStep["id"],
  state: CourseStep["state"],
  more: Partial<CourseStep> = {},
): CourseStep => ({ id, state, round: 1, ...more });

const course = (steps: CourseStep[], more: Partial<Course> = {}): Course => ({
  steps,
  ...more,
});

const station = (s: CourseStep, items: TimelineItem[] = []): Station => ({
  step: s,
  spans: [],
  items,
  talk: items,
  work: [],
  passes: [],
});

const looking = course([
  step("mock", "done"),
  step("mock_review", "running"),
  step("plan", "pending"),
]);
const planning = course([step("plan", "running"), step("units", "pending")]);
const gated = course(
  [
    step("units", "done"),
    step("gate", "done"),
    step("merge", "pending"),
    step("release", "pending"),
  ],
  { pull: { number: 20 } },
);
const merged = course([
  step("gate", "done"),
  step("merge", "done", { pr: 20 }),
  step("release", "pending"),
]);

const plan = (open = true): PlanItem => ({
  type: "plan",
  key: "plan:p-1",
  request: { requestId: "p-1", plan: "# Stage C3\n\n- a" },
  open,
});

const you = (s: CourseStep, why: Now["why"] = "stopped"): Now => ({
  mode: "you",
  why,
  step: s,
});

// Line shows the station's wait line as the session view does: what it
// asks from waitOf, the sends through useSay.
function Line({
  c,
  st,
  now,
  idle = true,
  sending = false,
  spec = false,
  busy = false,
  reviewer,
  open,
}: {
  // The plan waiting elsewhere in the course (a recheck's station has none).
  open?: PlanItem;
  c: Course;
  st: Station;
  now?: Now;
  idle?: boolean;
  sending?: boolean;
  spec?: boolean;
  busy?: boolean;
  reviewer?: string;
}) {
  const say = useSay("s1", c, idle);
  const kind = waitOf(st, c, now, { idle, sending });
  return kind ? (
    <WaitLine
      kind={kind}
      sessionId="s1"
      course={c}
      plan={open ?? st.items.find((i): i is PlanItem => i.type === "plan")}
      modes={["plan", "auto"]}
      say={say}
      spec={spec}
      busy={busy}
      reviewer={reviewer}
    />
  ) : null;
}

const show = (c: Course, id: CourseStep["id"], more = {}) => {
  const s = c.steps.find((x) => x.id === id) as CourseStep;
  return render(<Line c={c} st={station(s)} now={you(s)} {...more} />);
};

const buttons = () =>
  screen.queryAllByRole("button").map((b) => [b.textContent, b.className]);

describe("WaitLine", () => {
  it("asks for a look at the mock", () => {
    show(looking, "mock_review");
    expect(screen.getByText(/^Waiting on you\s·\slook at the mock$/));
    expect(buttons()).toEqual([["Looks good, write the plan", "btn primary"]]);
  });

  it("offers the merge, alone or with the release, and the release after it", () => {
    const { unmount } = show(gated, "merge");
    expect(screen.getByText(/^Waiting on you\s·\smerge next$/));
    expect(buttons()).toEqual([
      ["Merge and release", "btn"],
      ["Merge #20", "btn primary"],
    ]);
    unmount();
    // No number known: plain.
    const { unmount: gone } = show({ ...gated, pull: undefined }, "merge");
    expect(buttons()[1]).toEqual(["Merge", "btn primary"]);
    gone();
    show(merged, "release");
    expect(buttons()).toEqual([["Release", "btn primary"]]);
  });

  it("offers nothing before the gate passed, while busy, sending or refused", () => {
    const early = course([step("gate", "pending"), step("merge", "pending")]);
    const { container, unmount } = show(early, "merge");
    expect(container).toBeEmptyDOMElement();
    unmount();
    for (const more of [{ idle: false }, { sending: true }]) {
      const r = show(gated, "merge", more);
      expect(r.container).toBeEmptyDOMElement();
      r.unmount();
    }
    const refused = course([step("units", "done"), step("merge", "refused")]);
    const r = show(refused, "merge");
    expect(r.container).toBeEmptyDOMElement();
    r.unmount();
    // The course does not wait on the owner: nothing.
    const s = gated.steps[2];
    const w = render(
      <Line
        c={gated}
        st={station(s)}
        now={{ mode: "work", why: "working", step: s }}
      />,
    );
    expect(w.container).toBeEmptyDOMElement();
  });

  it("sends the button's label at one click and holds the buttons until the step moves on", async () => {
    const calls = routeFetch({
      "POST /api/sessions/s1/messages": json(202, { id: "m1" }),
    });
    const s = gated.steps[2];
    const { rerender } = render(
      <Line c={gated} st={station(s)} now={you(s)} />,
    );
    fireEvent.click(screen.getByRole("button", { name: "Merge #20" }));
    await waitFor(() =>
      expect(screen.getByRole("button", { name: "Merge #20" })).toBeDisabled(),
    );
    expect(calls).toHaveLength(1);
    expect(calls[0]).toMatchObject({
      method: "POST",
      url: "/api/sessions/s1/messages",
      body: { text: "Merge #20" },
    });
    expect(calls[0].body).toHaveProperty("clientId");
    // A second click sends nothing.
    fireEvent.click(screen.getByRole("button", { name: "Merge and release" }));
    expect(calls).toHaveLength(1);
    // The course moved on: the release is offered, free to click.
    const on = course([
      step("gate", "done"),
      step("merge", "done", { pr: 20 }),
      step("release", "pending"),
    ]);
    rerender(<Line c={on} st={station(on.steps[2])} now={you(on.steps[2])} />);
    expect(screen.getByRole("button", { name: "Release" })).toBeEnabled();
  });

  it("says so when the message does not go out", async () => {
    routeFetch({
      "POST /api/sessions/s1/messages": json(503, {
        code: "sandbox_unavailable",
      }),
    });
    show(looking, "mock_review");
    fireEvent.click(
      screen.getByRole("button", { name: "Looks good, write the plan" }),
    );
    expect(await screen.findByRole("alert")).toHaveTextContent(
      "The message did not go out.",
    );
    expect(
      screen.getByRole("button", { name: "Looks good, write the plan" }),
    ).toBeEnabled();
  });

  describe("the plan", () => {
    const st = station(planning.steps[0], [plan()]);
    const at = you(planning.steps[0], "plan");

    it("asks for the decision while the plan is open, inside its turn", () => {
      const { unmount } = render(
        <Line c={planning} st={st} now={at} idle={false} />,
      );
      expect(screen.getByText(/^Waiting on you\s·\sapprove the plan$/));
      expect(buttons()).toEqual([
        ["Ask for changes", "btn"],
        ["Approve", "btn primary"],
      ]);
      unmount();
      // Decided: nothing.
      const done = station(planning.steps[0], [plan(false)]);
      const r = render(<Line c={planning} st={done} now={at} />);
      expect(r.container).toBeEmptyDOMElement();
    });

    it("approves in the mode the session continues in, at one click", async () => {
      const calls = routeFetch({
        "POST /api/sessions/s1/plans/p-1": new Response(null, { status: 204 }),
      });
      render(<Line c={planning} st={st} now={at} idle={false} />);
      fireEvent.click(screen.getByRole("button", { name: "Approve" }));
      await waitFor(() => expect(calls).toHaveLength(1));
      expect(calls[0].body).toEqual({ decision: "approved", mode: "auto" });
      expect(screen.getByRole("button", { name: "Approve" })).toBeDisabled();
    });

    it("asks for changes with a note", async () => {
      const calls = routeFetch({
        "POST /api/sessions/s1/plans/p-1": new Response(null, { status: 204 }),
      });
      render(<Line c={planning} st={st} now={at} idle={false} />);
      fireEvent.click(screen.getByRole("button", { name: "Ask for changes" }));
      fireEvent.change(
        screen.getByRole("textbox", { name: "What should the agent change?" }),
        { target: { value: " Split Uri out. " } },
      );
      fireEvent.click(screen.getByRole("button", { name: "Send feedback" }));
      await waitFor(() => expect(calls).toHaveLength(1));
      expect(calls[0].body).toEqual({
        decision: "rejected",
        feedback: "Split Uri out.",
      });
    });

    it("approves a spec session's plan without a mode: it stays in plan", async () => {
      const calls = routeFetch({
        "POST /api/sessions/s1/plans/p-1": new Response(null, { status: 204 }),
      });
      render(<Line c={planning} st={st} now={at} idle={false} spec />);
      fireEvent.click(screen.getByRole("button", { name: "Approve" }));
      await waitFor(() => expect(calls).toHaveLength(1));
      expect(calls[0].body).toEqual({ decision: "approved" });
    });
  });

  describe("a stale plan check", () => {
    const stale = course([
      step("plan", "running", { version: 3 }),
      step("plan_check", "stale", { read: 2 }),
    ]);
    // The plan station: the ask is the plan's, not the check's.
    const at = station(stale.steps[0]);
    const holding = (p: PlanItem) => station(stale.steps[0], [p]);
    const waiting = you(stale.steps[0], "plan");

    it("offers the further pass beside Approve while the plan waits, naming the reviewer and the versions", () => {
      render(
        <Line
          c={stale}
          st={holding(plan())}
          now={waiting}
          idle={false}
          reviewer="DeepSeek Flash"
        />,
      );
      expect(
        screen.getByText(/^Waiting on you\s·\sapprove the plan$/),
      ).toBeInTheDocument();
      expect(
        screen.getByText(/^DeepSeek Flash read v2\s·\sv3 is not checked$/),
      ).toBeInTheDocument();
      expect(
        screen.getByText(/^The same reviewer goes on: it still has v2/),
      ).toBeInTheDocument();
      expect(buttons()).toEqual([
        ["Ask for changes", "btn"],
        ["Check again", "btn"],
        ["Approve", "btn primary"],
      ]);
    });

    it("asks nothing at the plan check's own station", () => {
      const { container } = render(
        <Line c={stale} st={station(stale.steps[1])} now={waiting} />,
      );
      expect(container).toBeEmptyDOMElement();
    });

    it("says the check without a reviewer's name, and stays off while the session works", () => {
      render(<Line c={stale} st={at} now={waiting} busy />);
      expect(
        screen.getByText(/^The check read v2\s·\sv3 is not checked$/),
      ).toBeInTheDocument();
      expect(
        screen.getByRole("button", { name: "Check again" }),
      ).toBeDisabled();
    });

    it("asks for it in the waiting plan's answer: a message would wait behind that turn", async () => {
      const calls = routeFetch({
        "POST /api/sessions/s1/plans/p-1": new Response(null, { status: 204 }),
      });
      render(
        <Line c={stale} st={holding(plan())} now={waiting} idle={false} />,
      );
      fireEvent.click(screen.getByRole("button", { name: "Check again" }));
      await waitFor(() => expect(calls).toHaveLength(1));
      expect(calls[0].body).toEqual({
        decision: "rejected",
        feedback:
          "Check again: send what changed to the same review session, then propose the plan again.",
      });
      expect(
        screen.getByRole("button", { name: "Check again" }),
      ).toBeDisabled();
      expect(screen.getByRole("button", { name: "Approve" })).toBeDisabled();
    });

    it("offers it again for the next plan the check is stale against", async () => {
      const calls = routeFetch({
        "POST /api/sessions/s1/plans/p-1": new Response(null, { status: 204 }),
      });
      const { rerender } = render(
        <Line c={stale} st={holding(plan())} now={waiting} idle={false} />,
      );
      fireEvent.click(screen.getByRole("button", { name: "Check again" }));
      await waitFor(() => expect(calls).toHaveLength(1));
      const next: PlanItem = {
        ...plan(),
        key: "plan:p-2",
        request: { requestId: "p-2", plan: "# v4" },
      };
      rerender(
        <Line c={stale} st={holding(next)} now={waiting} idle={false} />,
      );
      expect(screen.getByRole("button", { name: "Check again" })).toBeEnabled();
    });

    it("holds Check again once answered, after the plan resolved, until its turn shows", async () => {
      const calls = routeFetch({
        "POST /api/sessions/s1/plans/p-1": new Response(null, { status: 204 }),
      });
      const { rerender } = render(
        <Line c={stale} st={holding(plan())} now={waiting} idle={false} />,
      );
      fireEvent.click(screen.getByRole("button", { name: "Check again" }));
      await waitFor(() => expect(calls).toHaveLength(1));
      // The plan resolved, the turn it starts not shown yet: no second ask.
      rerender(<Line c={stale} st={at} now={waiting} idle />);
      expect(
        screen.getByRole("button", { name: "Check again" }),
      ).toBeDisabled();
      // The turn ran and ended without a plan: free again.
      rerender(<Line c={stale} st={at} now={waiting} idle={false} busy />);
      rerender(<Line c={stale} st={at} now={waiting} idle />);
      expect(screen.getByRole("button", { name: "Check again" })).toBeEnabled();
      expect(calls).toHaveLength(1);
    });

    it("sends Check again as the owner's message when no plan waits", async () => {
      const calls = routeFetch({
        "POST /api/sessions/s1/messages": json(202, { id: "m1" }),
      });
      render(<Line c={stale} st={at} now={waiting} idle={false} />);
      expect(buttons()).toEqual([["Check again", "btn"]]);
      fireEvent.click(screen.getByRole("button", { name: "Check again" }));
      await waitFor(() => expect(calls).toHaveLength(1));
      expect(calls[0].body).toMatchObject({ text: "Check again" });
    });

    it("asks nothing once the plan is approved", () => {
      const approved = course([
        step("plan", "done", { version: 3 }),
        step("plan_check", "stale", { read: 2 }),
      ]);
      const { container } = render(
        <Line c={approved} st={station(approved.steps[0])} />,
      );
      expect(container).toBeEmptyDOMElement();
    });
  });
});

describe("WaitingOn", () => {
  it("says on whom the course waits", () => {
    const { rerender } = render(<WaitingOn now={you(gated.steps[2])} />);
    expect(screen.getByRole("status")).toHaveTextContent("waiting on: you");
    expect(screen.getByRole("status")).toHaveClass("who", "who-you");
    rerender(<WaitingOn now={{ mode: "work", why: "working" }} />);
    expect(screen.getByRole("status")).toHaveTextContent("working");
    expect(screen.getByRole("status")).toHaveClass("who-work");
    rerender(<WaitingOn now={undefined} />);
    expect(screen.getByRole("status")).toHaveTextContent("waiting on: nobody");
  });
});
