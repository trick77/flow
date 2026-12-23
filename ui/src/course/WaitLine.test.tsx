import { fireEvent, render, screen, waitFor } from "@testing-library/react";

import type { Course, CourseStep } from "../api/types.gen";
import { SEP } from "../i18n/middot";
import { json, routeFetch } from "../test/routeFetch";
import type { PlanItem } from "../timeline/fold";
import { now, type Now } from "./model";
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

// Line shows the course's wait line as the session view does: what it asks
// from waitOf, the sends through useSay.
function Line({
  c,
  p,
  now,
  idle = true,
  sending = false,
  spec = false,
  busy = false,
  reviewer,
}: {
  c: Course;
  // The session's newest plan.
  p?: PlanItem;
  now?: Now;
  idle?: boolean;
  sending?: boolean;
  spec?: boolean;
  busy?: boolean;
  reviewer?: string;
}) {
  const say = useSay("s1", c, idle);
  const wait = waitOf(c, now, p, { idle, sending });
  return wait ? (
    <WaitLine
      kind={wait.kind}
      repo={wait.repo}
      offer={wait.offer}
      sessionId="s1"
      course={c}
      plan={p?.open ? p : undefined}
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
  return render(<Line c={c} now={you(s)} {...more} />);
};

const buttons = () =>
  screen.queryAllByRole("button").map((b) => [b.textContent, b.className]);

// The chain's steps: each one's name and whether it is the pick.
const chain = () =>
  screen
    .queryAllByRole("radio")
    .map((r) => [r.getAttribute("aria-label"), r.getAttribute("aria-checked")]);

describe("WaitLine", () => {
  it("asks for a look at the mock", () => {
    show(looking, "mock_review");
    expect(screen.getByText(/^Waiting on you\s·\slook at the mock$/));
    expect(buttons()).toEqual([["Looks good, write the plan", "btn primary"]]);
  });

  it("offers the merge and the release as a chain, the release alone after it", () => {
    const { unmount } = show(gated, "merge");
    expect(screen.getByText(/^Waiting on you\s·\smerge next$/));
    expect(chain()).toEqual([
      ["through Merge", "false"],
      ["through Release", "true"],
    ]);
    expect(screen.getByRole("button", { name: "Go" })).toHaveClass("primary");
    unmount();
    show(merged, "release");
    expect(buttons()).toEqual([["Release", "btn primary"]]);
    expect(screen.queryByRole("radiogroup")).toBeNull();
  });

  it("offers the release again once its run failed, never while it runs in CI", () => {
    const of = (state: CourseStep["state"]): Course => ({
      ...merged,
      steps: merged.steps.map((s) =>
        s.id === "release" ? { ...s, state } : s,
      ),
    });
    const { unmount } = show(of("failed"), "release");
    expect(buttons()).toEqual([["Release", "btn primary"]]);
    unmount();
    show(of("ci"), "release");
    expect(buttons()).toEqual([]);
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
      <Line c={gated} now={{ mode: "work", why: "working", step: s }} />,
    );
    expect(w.container).toBeEmptyDOMElement();
  });

  it("sends Go at one click and holds it until the step moves on", async () => {
    const calls = routeFetch({
      "POST /api/sessions/s1/messages": json(202, { id: "m1" }),
    });
    const s = gated.steps[2];
    const { rerender } = render(<Line c={gated} now={you(s)} />);
    fireEvent.click(screen.getByRole("button", { name: "Go" }));
    await waitFor(() =>
      expect(screen.getByRole("button", { name: "Go" })).toBeDisabled(),
    );
    expect(calls).toHaveLength(1);
    expect(calls[0]).toMatchObject({
      method: "POST",
      url: "/api/sessions/s1/messages",
      body: { text: "Merge and release", go: { through: "release" } },
    });
    expect(calls[0].body).toHaveProperty("clientId");
    // A second click sends nothing.
    fireEvent.click(screen.getByRole("button", { name: "Go" }));
    expect(calls).toHaveLength(1);
    // The course moved on: the release is offered, free to click.
    const on = course([
      step("gate", "done"),
      step("merge", "done", { pr: 20 }),
      step("release", "pending"),
    ]);
    rerender(<Line c={on} now={you(on.steps[2])} />);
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

  describe("how far the word goes", () => {
    const HEAD = "4be1c07".padEnd(40, "a");
    const deployable = { ...gated, deployable: true, head: HEAD };
    const sub = (c: HTMLElement) =>
      c.querySelector(".wl-sub")?.textContent ?? null;
    const sent = async (calls: { body?: unknown }[]) => {
      await waitFor(() => expect(calls).toHaveLength(1));
      return calls[0].body as { text: string; go?: unknown };
    };

    it("opens through Deploy on a deployable course, and says what Go does", () => {
      const { container } = show(deployable, "merge");
      expect(chain()).toEqual([
        ["through Merge", "false"],
        ["through Release", "false"],
        ["through Deploy", "true"],
      ]);
      expect(
        screen.getAllByRole("radio").map((r) => [r.textContent, r.className]),
      ).toEqual([
        ["Merge", "go-seg in"],
        ["Release", "go-seg in"],
        ["Deploy", "go-seg end"],
      ]);
      expect(sub(container)).toBe("merges #20, releases, deploys");
    });

    it("names the deploy target in the sub-line when the course knows it", () => {
      const c: Course = {
        ...deployable,
        deploy: {
          state: "done",
          target: "flow-dev",
          at: "2026-12-12T08:00:00Z",
        },
      };
      const { container } = show(c, "merge");
      expect(sub(container)).toBe("merges #20, releases, deploys to flow-dev");
    });

    it("offers no Deploy for a listed deploy step unless the session is deployable", () => {
      // The server refuses a word through deploy then: the whole message.
      const c = course([...gated.steps, step("deploy", "pending")], {
        pull: { number: 20 },
      });
      const { unmount } = show(c, "merge");
      expect(chain().map(([n]) => n)).toEqual([
        "through Merge",
        "through Release",
      ]);
      unmount();
      show({ ...c, deployable: true }, "merge");
      expect(chain().map(([n]) => n)).toEqual([
        "through Merge",
        "through Release",
        "through Deploy",
      ]);
    });

    it("ends at Release on a course not deployable, and leaves out a release its CI cuts", () => {
      const { unmount } = show(gated, "merge");
      expect(chain().map(([n]) => n)).toEqual([
        "through Merge",
        "through Release",
      ]);
      unmount();
      const ci = course(
        [
          step("gate", "done"),
          step("merge", "pending"),
          step("release", "pending", { selfRelease: true }),
        ],
        { pull: { number: 20 }, deployable: true },
      );
      const { container, unmount: gone } = show(ci, "merge");
      expect(chain().map(([n]) => n)).toEqual([
        "through Merge",
        "through Deploy",
      ]);
      expect(sub(container)).toBe("merges #20, CI releases, deploys");
      gone();
      // Nothing past the merge: one button, named for it, no chain.
      const alone = course([step("gate", "done"), step("merge", "pending")], {
        pull: { number: 20 },
      });
      const r = show(alone, "merge");
      expect(buttons()).toEqual([["Merge #20", "btn primary"]]);
      expect(r.container.querySelector(".wl-sub")).toBeNull();
    });

    describe("a repository whose CI cuts the release", () => {
      const selfReleasing = (more: Partial<Course> = {}) =>
        course(
          [
            step("gate", "done"),
            step("merge", "pending"),
            step("release", "pending", { selfRelease: true }),
          ],
          { pull: { number: 20 }, head: HEAD, ...more },
        );

      it.each([
        [
          "through Deploy",
          "merges #20, CI releases, deploys",
          {
            text: "Merge #20 and deploy. Stay in this turn until the deploy is done: wait for the release in CI to finish, then deploy.",
            go: { through: "deploy", head: HEAD },
          },
        ],
        [
          "through Merge",
          `merges #20, CI releases${SEP}deploy is offered after`,
          { text: "Merge #20", go: { through: "merge", head: HEAD } },
        ],
      ])("never asks the agent to release, %s", async (pick, line, body) => {
        const calls = routeFetch({
          "POST /api/sessions/s1/messages": json(202, { id: "m1" }),
        });
        const { container } = show(
          selfReleasing({ deployable: true }),
          "merge",
        );
        fireEvent.click(screen.getByRole("radio", { name: pick }));
        expect(sub(container)).toBe(line);
        fireEvent.click(screen.getByRole("button", { name: "Go" }));
        const b = await sent(calls);
        expect({ text: b.text, go: b.go }).toEqual(body);
      });

      it("offers the merge alone on a course not deployable", async () => {
        const calls = routeFetch({
          "POST /api/sessions/s1/messages": json(202, { id: "m1" }),
        });
        show(selfReleasing(), "merge");
        expect(buttons()).toEqual([["Merge #20", "btn primary"]]);
        fireEvent.click(screen.getByRole("button", { name: "Merge #20" }));
        expect(await sent(calls)).toMatchObject({
          text: "Merge #20",
          go: { through: "merge", head: HEAD },
        });
      });

      it("never asks for its release, merged or not", () => {
        const merged = course(
          [
            step("gate", "done"),
            step("merge", "done", { pr: 20 }),
            step("release", "pending", { selfRelease: true }),
          ],
          { deployable: true },
        );
        const r = show(merged, "release");
        expect(r.container).toBeEmptyDOMElement();
      });
    });

    it("picks less with a click: filled up to it, the sub-line says what is offered after", () => {
      const { container } = show(deployable, "merge");
      fireEvent.click(screen.getByRole("radio", { name: "through Release" }));
      expect(chain()).toEqual([
        ["through Merge", "false"],
        ["through Release", "true"],
        ["through Deploy", "false"],
      ]);
      expect(screen.getAllByRole("radio").map((r) => r.className)).toEqual([
        "go-seg in",
        "go-seg end",
        "go-seg",
      ]);
      expect(sub(container)).toBe(
        `merges #20, releases${SEP}deploy is offered after`,
      );
      fireEvent.click(screen.getByRole("radio", { name: "through Merge" }));
      expect(sub(container)).toBe(`merges #20${SEP}release is offered after`);
    });

    it("says what a step would do while the mouse is on it, picking nothing", () => {
      const { container } = show(deployable, "merge");
      const merge = screen.getByRole("radio", { name: "through Merge" });
      fireEvent.pointerEnter(merge, { pointerType: "touch" });
      expect(sub(container)).toBe("merges #20, releases, deploys");
      fireEvent.pointerEnter(merge, { pointerType: "mouse" });
      expect(sub(container)).toBe(`merges #20${SEP}release is offered after`);
      expect(merge).not.toBeChecked();
      fireEvent.pointerLeave(screen.getByRole("radiogroup"));
      expect(sub(container)).toBe("merges #20, releases, deploys");
    });

    it("says what Go will send once a key picks past a resting mouse", () => {
      const { container } = show(deployable, "merge");
      const group = screen.getByRole("radiogroup", { name: "How far" });
      const merge = screen.getByRole("radio", { name: "through Merge" });
      fireEvent.pointerEnter(merge, { pointerType: "mouse" });
      fireEvent.click(merge);
      expect(group).toHaveClass("pointed");
      fireEvent.keyDown(group, { key: "End" });
      expect(sub(container)).toBe("merges #20, releases, deploys");
      expect(group).not.toHaveClass("pointed");
    });

    it("moves the pick with the arrow keys, as a radio group", () => {
      show(deployable, "merge");
      const group = screen.getByRole("radiogroup", { name: "How far" });
      const deploy = screen.getByRole("radio", { name: "through Deploy" });
      expect(deploy).toHaveAttribute("tabindex", "0");
      fireEvent.keyDown(group, { key: "ArrowLeft" });
      const release = screen.getByRole("radio", { name: "through Release" });
      expect(release).toHaveAttribute("aria-checked", "true");
      expect(release).toHaveFocus();
      expect(deploy).toHaveAttribute("tabindex", "-1");
      fireEvent.keyDown(group, { key: "Home" });
      expect(
        screen.getByRole("radio", { name: "through Merge" }),
      ).toHaveAttribute("aria-checked", "true");
      // Past the first: round to the last.
      fireEvent.keyDown(group, { key: "ArrowUp" });
      expect(deploy).toHaveAttribute("aria-checked", "true");
      fireEvent.keyDown(group, { key: "ArrowRight" });
      expect(
        screen.getByRole("radio", { name: "through Merge" }),
      ).toHaveAttribute("aria-checked", "true");
    });

    it.each([
      [
        "through Deploy",
        {
          text: "Merge #20, release and deploy. Stay in this turn until the deploy is done: wait for the release to finish, then deploy.",
          go: { through: "deploy", head: HEAD },
        },
      ],
      [
        "through Release",
        { text: "Merge and release", go: { through: "release", head: HEAD } },
      ],
      [
        "through Merge",
        { text: "Merge #20", go: { through: "merge", head: HEAD } },
      ],
    ])("sends the text and the word picked %s", async (pick, body) => {
      const calls = routeFetch({
        "POST /api/sessions/s1/messages": json(202, { id: "m1" }),
      });
      show(deployable, "merge");
      fireEvent.click(screen.getByRole("radio", { name: pick }));
      fireEvent.click(screen.getByRole("button", { name: "Go" }));
      const b = await sent(calls);
      expect({ text: b.text, go: b.go }).toEqual(body);
    });

    it("leaves out a head that is no whole commit id", async () => {
      const calls = routeFetch({
        "POST /api/sessions/s1/messages": json(202, { id: "m1" }),
      });
      show({ ...deployable, head: "4be1c07" }, "merge");
      fireEvent.click(screen.getByRole("button", { name: "Go" }));
      expect((await sent(calls)).go).toEqual({ through: "deploy" });
    });

    it("goes from a release: Release and Deploy, or Release alone", async () => {
      const calls = routeFetch({
        "POST /api/sessions/s1/messages": json(202, { id: "m1" }),
      });
      const c = { ...merged, deployable: true, head: HEAD };
      const { container } = show(c, "release");
      expect(screen.getByText(/^Waiting on you\s·\srelease next$/));
      expect(chain()).toEqual([
        ["through Release", "false"],
        ["through Deploy", "true"],
      ]);
      expect(sub(container)).toBe("releases, deploys");
      fireEvent.click(screen.getByRole("button", { name: "Go" }));
      const b = await sent(calls);
      expect(b).toMatchObject({
        text: "Release and deploy. Stay in this turn until the deploy is done: wait for the release to finish, then deploy.",
        go: { through: "deploy", head: HEAD },
      });
    });

    it("sends a one-step chain's own text with its word", async () => {
      const calls = routeFetch({
        "POST /api/sessions/s1/messages": json(202, { id: "m1" }),
      });
      show(merged, "release");
      fireEvent.click(screen.getByRole("button", { name: "Release" }));
      expect(await sent(calls)).toMatchObject({
        text: "Release",
        go: { through: "release" },
      });
    });

    it("asks for the deploy once the release is out, sending its word alone", async () => {
      const calls = routeFetch({
        "POST /api/sessions/s1/messages": json(202, { id: "m1" }),
      });
      const c = course(
        [
          step("merge", "done", { pr: 20 }),
          step("release", "done"),
          step("deploy", "pending"),
        ],
        { deployable: true, head: HEAD },
      );
      show(c, "deploy");
      expect(screen.getByText(/^Waiting on you\s·\sdeploy next$/));
      expect(buttons()).toEqual([["Deploy", "btn primary"]]);
      fireEvent.click(screen.getByRole("button", { name: "Deploy" }));
      const b = await sent(calls);
      expect(b.text).toBe(
        "Deploy. Stay in this turn until the deploy is done.",
      );
      expect(b.go).toEqual({ through: "deploy" });
    });

    it("asks no deploy while one runs, a release is still to come or the session is not deployable", () => {
      const running = course(
        [step("release", "done"), step("deploy", "pending")],
        {
          deployable: true,
          deploy: { state: "running", at: "2026-12-12T08:00:00Z" },
        },
      );
      const r = show(running, "deploy");
      expect(r.container).toBeEmptyDOMElement();
      r.unmount();
      const early = course(
        [step("release", "pending"), step("deploy", "pending")],
        { deployable: true },
      );
      const e = show(early, "deploy");
      expect(e.container).toBeEmptyDOMElement();
      e.unmount();
      // The release out, the deploy step listed, but no deploy tool: the
      // server would refuse the word.
      const unoffered = course([
        step("merge", "done", { pr: 20 }),
        step("release", "done"),
        step("deploy", "pending"),
      ]);
      const u = show(unoffered, "deploy");
      expect(u.container).toBeEmptyDOMElement();
    });

    describe("offered to a session that never deployed", () => {
      // No deploy step listed: the server lists it only once the session
      // first called the tool.
      const released = (
        more: Partial<Course> = {},
        rel: CourseStep["state"] = "done",
        mergeState: CourseStep["state"] = "done",
      ) =>
        course(
          [
            step("units", "done"),
            step("gate", "done"),
            step("merge", mergeState, { pr: 20 }),
            step("release", rel),
          ],
          { deployable: true, head: HEAD, ...more },
        );
      // The wait line from the course's real now(), the session idle.
      const real = (c: Course) => {
        const n = now(
          { status: "idle", course: c, lastActivityAt: "2026-12-16T08:00:00Z" },
          [],
        );
        return { n, r: render(<Line c={c} now={n} />) };
      };

      it("offers Deploy once released though nothing waits, and sends its word", async () => {
        const calls = routeFetch({
          "POST /api/sessions/s1/messages": json(202, { id: "m1" }),
        });
        const c = released();
        const { n } = real(c);
        // Nothing waits: the sidebar and the composer's bar stay quiet.
        expect(n).toBeUndefined();
        expect(
          screen.getByText(/^Released\s·\sdeploy when you want$/),
        ).toBeInTheDocument();
        expect(screen.queryByText(/Waiting on you/)).toBeNull();
        expect(buttons()).toEqual([["Deploy", "btn primary"]]);
        fireEvent.click(screen.getByRole("button", { name: "Deploy" }));
        const b = await sent(calls);
        expect(b).toMatchObject({
          text: "Deploy. Stay in this turn until the deploy is done.",
          go: { through: "deploy" },
        });
      });

      it("says merged in a cycle without a release", () => {
        const c = course(
          [step("gate", "done"), step("merge", "done", { pr: 20 })],
          { deployable: true },
        );
        real(c);
        expect(
          screen.getByText(/^Merged\s·\sdeploy when you want$/),
        ).toBeInTheDocument();
      });

      it("offers nothing while a release is in CI, a deploy runs, not deployable, or before a merge", () => {
        const cases: Course[] = [
          released({}, "ci"),
          released({
            deploy: { state: "running", at: "2026-12-16T08:00:00Z" },
          }),
          released({ deployable: false }),
        ];
        for (const c of cases) {
          const { r } = real(c);
          expect(r.container).toBeEmptyDOMElement();
          r.unmount();
        }
        // No merge of the cycle in, though nothing else waits.
        const r = render(<Line c={released({}, "done", "off")} />);
        expect(r.container).toBeEmptyDOMElement();
      });

      it("offers nothing while the session works or a message goes out", () => {
        const c = released();
        for (const more of [{ idle: false }, { sending: true }]) {
          const r = render(<Line c={c} {...more} />);
          expect(r.container).toBeEmptyDOMElement();
          r.unmount();
        }
      });
    });
  });

  describe("the plan", () => {
    const at = you(planning.steps[0], "plan");

    it("asks for the decision while the plan is open, inside its turn", () => {
      const { unmount } = render(
        <Line c={planning} p={plan()} now={at} idle={false} />,
      );
      expect(screen.getByText(/^Waiting on you\s·\sapprove the plan$/));
      expect(buttons()).toEqual([
        ["Ask for changes", "btn"],
        ["Approve", "btn primary"],
      ]);
      unmount();
      // Decided: nothing.
      const r = render(<Line c={planning} p={plan(false)} now={at} />);
      expect(r.container).toBeEmptyDOMElement();
    });

    it("approves in the mode the session continues in, at one click", async () => {
      const calls = routeFetch({
        "POST /api/sessions/s1/plans/p-1": new Response(null, { status: 204 }),
      });
      render(<Line c={planning} p={plan()} now={at} idle={false} />);
      fireEvent.click(screen.getByRole("button", { name: "Approve" }));
      await waitFor(() => expect(calls).toHaveLength(1));
      expect(calls[0].body).toEqual({ decision: "approved", mode: "auto" });
      expect(screen.getByRole("button", { name: "Approve" })).toBeDisabled();
    });

    it("asks for changes with a note", async () => {
      const calls = routeFetch({
        "POST /api/sessions/s1/plans/p-1": new Response(null, { status: 204 }),
      });
      render(<Line c={planning} p={plan()} now={at} idle={false} />);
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

    it("starts the next plan without the note of the one before", async () => {
      const calls = routeFetch({
        "POST /api/sessions/s1/plans/p-1": new Response(null, { status: 204 }),
      });
      const { rerender } = render(
        <Line c={planning} p={plan()} now={at} idle={false} />,
      );
      const note = () =>
        screen.queryByRole("textbox", {
          name: "What should the agent change?",
        });
      fireEvent.click(screen.getByRole("button", { name: "Ask for changes" }));
      fireEvent.change(note()!, { target: { value: "Split Uri out." } });
      fireEvent.click(screen.getByRole("button", { name: "Send feedback" }));
      await waitFor(() => expect(calls).toHaveLength(1));
      const next: PlanItem = {
        ...plan(),
        key: "plan:p-2",
        request: { requestId: "p-2", plan: "# v2" },
      };
      rerender(<Line c={planning} p={next} now={at} idle={false} />);
      expect(note()).toBeNull();
      fireEvent.click(screen.getByRole("button", { name: "Ask for changes" }));
      expect(note()).toHaveValue("");
    });

    it("leaves an Enter that confirms an input method's candidate alone", () => {
      const calls = routeFetch({});
      render(<Line c={planning} p={plan()} now={at} idle={false} />);
      fireEvent.click(screen.getByRole("button", { name: "Ask for changes" }));
      const note = screen.getByRole("textbox", {
        name: "What should the agent change?",
      });
      fireEvent.change(note, { target: { value: "東京" } });
      fireEvent.keyDown(note, { key: "Enter", keyCode: 229 });
      expect(calls).toHaveLength(0);
    });

    it("approves a spec session's plan without a mode: it stays in plan", async () => {
      const calls = routeFetch({
        "POST /api/sessions/s1/plans/p-1": new Response(null, { status: 204 }),
      });
      render(<Line c={planning} p={plan()} now={at} idle={false} spec />);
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
    const waiting = you(stale.steps[0], "plan");

    it("offers the further pass beside Approve while the plan waits, naming the reviewer and the versions", () => {
      render(
        <Line
          c={stale}
          p={plan()}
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

    it("says the check without a reviewer's name, and stays off while the session works", () => {
      render(<Line c={stale} now={waiting} busy />);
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
      render(<Line c={stale} p={plan()} now={waiting} idle={false} />);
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
        <Line c={stale} p={plan()} now={waiting} idle={false} />,
      );
      fireEvent.click(screen.getByRole("button", { name: "Check again" }));
      await waitFor(() => expect(calls).toHaveLength(1));
      const next: PlanItem = {
        ...plan(),
        key: "plan:p-2",
        request: { requestId: "p-2", plan: "# v4" },
      };
      rerender(<Line c={stale} p={next} now={waiting} idle={false} />);
      expect(screen.getByRole("button", { name: "Check again" })).toBeEnabled();
    });

    it("holds Check again once answered, after the plan resolved, until its turn shows", async () => {
      const calls = routeFetch({
        "POST /api/sessions/s1/plans/p-1": new Response(null, { status: 204 }),
      });
      const { rerender } = render(
        <Line c={stale} p={plan()} now={waiting} idle={false} />,
      );
      fireEvent.click(screen.getByRole("button", { name: "Check again" }));
      await waitFor(() => expect(calls).toHaveLength(1));
      // The plan resolved, the turn it starts not shown yet: no second ask.
      rerender(<Line c={stale} now={waiting} idle />);
      expect(
        screen.getByRole("button", { name: "Check again" }),
      ).toBeDisabled();
      // The turn ran and ended without a plan: free again.
      rerender(<Line c={stale} now={waiting} idle={false} busy />);
      rerender(<Line c={stale} now={waiting} idle />);
      expect(screen.getByRole("button", { name: "Check again" })).toBeEnabled();
      expect(calls).toHaveLength(1);
    });

    it("sends Check again as the owner's message when no plan waits", async () => {
      const calls = routeFetch({
        "POST /api/sessions/s1/messages": json(202, { id: "m1" }),
      });
      render(<Line c={stale} now={waiting} idle={false} />);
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
      const { container } = render(<Line c={approved} />);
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

  it("says how far the owner's word goes while the session works", () => {
    const { rerender } = render(
      <WaitingOn
        now={{ mode: "work", why: "working" }}
        go={{ through: "deploy" }}
      />,
    );
    expect(screen.getByText("working, through Deploy")).toHaveClass("who-long");
    // A phone's bar shows the short one.
    expect(screen.getByText("through Deploy")).toHaveClass("who-short");
    // Waiting on the owner says so, whatever word stood.
    rerender(
      <WaitingOn now={you(gated.steps[2])} go={{ through: "deploy" }} />,
    );
    expect(screen.getByRole("status")).toHaveTextContent("waiting on: you");
  });
});
