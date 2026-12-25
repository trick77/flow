import {
  act,
  fireEvent,
  render,
  screen,
  waitFor,
} from "@testing-library/react";

import type { Course, CourseStep } from "../api/types.gen";
import { json, routeFetch } from "../test/routeFetch";
import i18n from "../i18n";
import { current, shownSteps, summary } from "./model";
import { RefusalCard } from "./RefusalCard";
import { useSay } from "./WaitLine";

const HEAD = "4f2a9c1d0e";

// Card shows the refusal as the session view does, its sends through useSay.
function Card({
  course,
  idle = true,
  onSend,
}: {
  course: Course;
  idle?: boolean;
  onSend?: Parameters<typeof useSay>[3];
}) {
  const say = useSay("s1", course, idle, onSend);
  return <RefusalCard sessionId="s1" course={course} say={say} />;
}

const step = (
  id: CourseStep["id"],
  state: CourseStep["state"],
  more: Partial<CourseStep> = {},
): CourseStep => ({ id, state, round: 1, ...more });

const refusedCourse: Course = {
  head: HEAD,
  steps: [
    step("plan", "done", { at: "2026-12-11T09:00:00Z" }),
    step("units", "done", { count: 3 }),
    step("code_review", "missing"),
    step("gate", "done", { commit: HEAD }),
    step("merge", "refused"),
  ],
};

const fullCourse = (more: Partial<Course> = {}): Course => ({
  steps: [
    step("plan", "done", { round: 2 }),
    step("plan_check", "done", { round: 2 }),
    step("units", "done"),
    step("code_review", "done", { round: 2 }),
    step("fixes", "done", { round: 3 }),
    step("gate", "running"),
    step("merge", "pending"),
    step("release", "pending"),
    step("deploy", "pending"),
  ],
  ...more,
});

const shipped = (deploy: CourseStep["state"]): Course => ({
  steps: [
    step("plan", "done"),
    step("units", "done"),
    step("code_review", "done"),
    step("gate", "pending"),
    step("merge", "done", { pr: 12 }),
    step("release", "done", { at: "2026-12-11T09:00:00Z" }),
    step("deploy", deploy, { at: "2026-12-11T09:05:00Z" }),
  ],
});

describe("current", () => {
  it("is the furthest step running, else the refused merge, else the next to come", () => {
    expect(current(fullCourse())?.id).toBe("gate");
    expect(current(refusedCourse)?.id).toBe("merge");
    expect(
      current({
        steps: [step("plan", "done"), step("units", "pending")],
      })?.id,
    ).toBe("units");
  });

  it("is a code review whose fixes were not reviewed yet", () => {
    const steps = [
      step("units", "done"),
      step("code_review", "stale", { count: 12 }),
      step("fixes", "done"),
      step("gate", "done", { commit: HEAD }),
      step("merge", "pending"),
    ];
    expect(current({ steps })?.id).toBe("code_review");
  });

  it("is the deploy once released, none once deployed", () => {
    expect(current(shipped("pending"))?.id).toBe("deploy");
    expect(current(shipped("done"))).toBeUndefined();
  });
});

describe("summary", () => {
  it("says when the deploy ended done", () => {
    const s = shipped("done").steps.slice(-1)[0]!;
    const t = i18n.getFixedT(null, "course");
    expect(summary(t, s)).toMatch(/^deployed \S/);
    expect(summary(t, { ...s, state: "pending" })).toBe("not yet");
  });

  const t = i18n.getFixedT(null, "course");
  const at = "2026-12-12T17:09:00Z";
  // The en spaces around a middot.
  const dot = (...parts: string[]) =>
    parts.join(`${String.fromCharCode(0x2002)}·${String.fromCharCode(0x2002)}`);
  const unit = (
    id: string,
    more: Partial<NonNullable<Course["units"]>[number]> = {},
  ) => ({ id, step: "units" as const, state: "done" as const, at, ...more });

  it("reads the step's own fact without the course's results", () => {
    expect(summary(t, step("units", "done", { count: 3 }))).toBe(
      "3 units done",
    );
    expect(summary(t, step("units", "running", { count: 5 }))).toBe(
      "5 units started",
    );
    expect(summary(t, step("gate", "pending"))).toBe("not yet");
  });

  it("counts the units done, running and failed, files and lines", () => {
    const course: Course = {
      steps: [],
      units: [
        unit("a", { files: 6, added: 1412, removed: 4 }),
        unit("b", { files: 3, added: 283, removed: 8 }),
        unit("c", { state: "running" }),
        unit("d", { state: "failed" }),
        unit("f", { step: "fixes", files: 9, added: 9 }),
      ],
    };
    expect(summary(t, step("units", "running"), { course })).toBe(
      dot("2 of 4 done", "1 running", "1 failed"),
    );
    const done: Course = { ...course, units: course.units!.slice(0, 2) };
    expect(summary(t, step("units", "done"), { course: done })).toBe(
      dot("2 done", "9 files", "+1'695 −12"),
    );
    const one: Course = { ...course, units: [unit("c", { state: "running" })] };
    expect(summary(t, step("units", "running"), { course: one })).toBe(
      "1 running",
    );
  });

  it("says what the review found, over all its passes, at its level", () => {
    const passes = [
      { level: "high", count: 8, at, end: at },
      { level: "high", at, end: at },
    ];
    const course: Course = { steps: [], passes };
    expect(
      summary(t, step("code_review", "done", { level: "high" }), { course }),
    ).toBe(dot("high", "8 findings"));
    expect(
      summary(t, step("code_review", "done"), {
        course: { ...course, passes: [passes[1]] },
      }),
    ).toBe(dot("high", "no findings"));
    expect(
      summary(t, step("code_review", "running", { level: "high" }), {
        course: { ...course, passes: [passes[0], { level: "high", at }] },
      }),
    ).toBe(dot("high", "pass 2 running"));
  });

  it("says a review's findings and that the fixes after it were not reviewed", () => {
    // A further pass that ended without an answer does not count.
    const course: Course = {
      steps: [],
      passes: [
        { level: "high", count: 12, at, end: at },
        { level: "medium", count: 3, at, end: at },
      ],
    };
    const counted = step("code_review", "stale", { count: 12, level: "high" });
    const cut = step("code_review", "stale", { cut: true });
    expect(summary(t, counted, { course })).toBe(
      dot("high", "12 findings", "fixes not reviewed yet"),
    );
    expect(summary(t, cut, { course: { steps: [] } })).toBe(
      dot("findings not counted", "fixes not reviewed yet"),
    );
    // Without the course's results.
    expect(summary(t, counted)).toBe(
      dot("12 findings", "fixes not reviewed yet"),
    );
    expect(summary(t, cut)).toBe(dot("output cut", "fixes not reviewed yet"));
  });

  it("reads the mock's page, the objections, the fixes, the gate, the merge and the release", () => {
    const course: Course = {
      steps: [step("merge", "pending")],
      mocks: [
        { round: 1, file: "web/mock/old.html" },
        { round: 2, file: "web/mock/withholding.html" },
      ],
      objections: [{ claim: "a" }, { claim: "b" }],
      units: [unit("f", { step: "fixes", after: 8 })],
      pull: {
        number: 20,
        commits: 14,
        method: "rebase",
        mergedAt: at,
      },
      release: { at, version: "0.0.9" },
    };
    const o = { course };
    expect(summary(t, step("mock", "done"), o)).toBe(
      "web/mock/withholding.html",
    );
    expect(summary(t, step("plan_check", "done"), o)).toBe("2 objections");
    // No objections: the stamp's own fact, when the check ran.
    expect(
      summary(t, step("plan_check", "done", { at }), {
        course: { ...course, objections: undefined },
      }),
    ).toMatch(/^reviewed .*\d\d:\d\d$/);
    expect(summary(t, step("fixes", "done"), o)).toBe(
      dot("1 run", "after 8 findings"),
    );
    expect(summary(t, step("gate", "done", { commit: HEAD }), o)).toBe(
      "passed on HEAD 4f2a9c1",
    );
    expect(summary(t, step("merge", "done", { pr: 20 }), o)).toBe(
      dot("#20 merged by rebase", "14 commits"),
    );
    expect(summary(t, step("release", "done"), o)).toBe(
      dot("0.0.9", "release command ok"),
    );
    expect(
      summary(t, step("release", "done"), {
        course: { ...course, release: { at } },
      }),
    ).toBe("release command ok");
    // A tag on origin closed it: no command of the session is called ok.
    expect(
      summary(t, step("release", "done"), {
        course: {
          ...course,
          release: { at, version: "0.1.237", tagged: true },
        },
      }),
    ).toBe(dot("0.1.237", "tag on origin"));
    // A host that sends no release: the step's own fact, with its time.
    expect(
      summary(t, step("release", "done", { at }), {
        course: { ...course, release: undefined },
      }),
    ).toMatch(/^started .*\d\d:\d\d$/);
    // The merge is where the course stands: the release follows it.
    expect(summary(t, step("release", "pending"), o)).toBe("after the merge");
    // A fixes step hidden in this cycle (its round count kept from an
    // earlier one) is not where the course stands: the merge is.
    const kept: Course = {
      ...course,
      units: [],
      steps: [
        step("code_review", "done"),
        step("fixes", "pending", { round: 1 }),
        step("gate", "done"),
        step("merge", "pending"),
        step("release", "pending"),
      ],
    };
    expect(summary(t, step("release", "pending"), { course: kept })).toBe(
      "after the merge",
    );
  });

  it("says what the owner is waited on for", () => {
    const course: Course = { steps: [], pull: { number: 20 } };
    expect(summary(t, step("mock_review", "running"), { wait: true })).toBe(
      dot("waiting on you", "look at the mock"),
    );
    expect(summary(t, step("plan", "running"), { wait: true })).toBe(
      dot("waiting on you", "approve the plan"),
    );
    // None proposed yet: nothing to approve.
    for (const wait of [true, "bare"] as const)
      expect(summary(t, step("plan", "pending"), { wait })).toBe("not yet");
    expect(summary(t, step("merge", "pending"), { course, wait: true })).toBe(
      dot("waiting on you", "#20 ready"),
    );
    expect(summary(t, step("merge", "pending"), { wait: true })).toBe(
      dot("waiting on you", "merge next"),
    );
  });
});

describe("shownSteps", () => {
  const ids = (c: Parameters<typeof shownSteps>[0]) =>
    shownSteps(c).map((s) => `${s.id}:${s.state}`);

  it("shows the mock and its review only when a mock ran in this cycle", () => {
    const steps = [
      step("mock", "pending", { round: 2 }),
      step("mock_review", "pending", { round: 2 }),
      step("plan", "done"),
    ];
    expect(ids({ steps })).toEqual(["plan:done"]);
    expect(ids({ steps, spans: [{ step: "mock", seq: 1, at: "x" }] })).toEqual([
      "mock:pending",
      "mock_review:pending",
      "plan:done",
    ]);
    expect(ids({ steps, mocks: [{ round: 1, file: "m.html" }] })).toHaveLength(
      3,
    );
  });

  it("shows the fixes only once a fix run began", () => {
    const steps = [step("code_review", "done"), step("fixes", "pending")];
    expect(ids({ steps })).toEqual(["code_review:done"]);
    expect(
      ids({
        steps,
        units: [{ id: "f", step: "fixes", state: "running", at: "x" }],
      }),
    ).toEqual(["code_review:done", "fixes:pending"]);
    expect(ids({ steps: [steps[0], step("fixes", "done")] })).toHaveLength(2);
  });

  it("shows a gate passed by an earlier push as still to come", () => {
    expect(
      ids({
        steps: [
          step("units", "running"),
          step("code_review", "pending"),
          step("gate", "done", { commit: HEAD }),
        ],
      }),
    ).toEqual(["units:running", "code_review:pending", "gate:pending"]);
    expect(
      ids({ steps: [step("code_review", "done"), step("gate", "done")] }),
    ).toEqual(["code_review:done", "gate:done"]);
  });
});

describe("RefusalCard", () => {
  it("is not there while the merge is not refused", () => {
    const { container } = render(
      <Card
        course={{ ...refusedCourse, steps: refusedCourse.steps.slice(0, 4) }}
      />,
    );
    expect(container).toBeEmptyDOMElement();
  });

  it("counts a gate that failed on HEAD as the stamp the refusal missed", () => {
    render(
      <Card
        course={{
          ...refusedCourse,
          steps: refusedCourse.steps.map((s) =>
            s.id === "code_review"
              ? { ...s, state: "done" }
              : s.id === "gate"
                ? { ...s, state: "failed" }
                : s,
          ),
        }}
      />,
    );
    expect(
      screen.getByText("Merge refused: 1 check missing for 4f2a9c1"),
    ).toBeInTheDocument();
  });

  it("lists what is missing and asks the orchestrator for it", async () => {
    const calls = routeFetch({
      "POST /api/sessions/s1/messages": json(202, { id: "m1" }),
    });
    render(<Card course={refusedCourse} />);
    expect(
      screen.getByText("Merge refused: 1 check missing for 4f2a9c1"),
    ).toBeInTheDocument();
    fireEvent.click(
      screen.getByRole("button", { name: "Ask for the code review" }),
    );
    await waitFor(() => expect(calls).toHaveLength(1));
    expect(calls[0].body).toMatchObject({
      text: expect.stringContaining("Run the code review"),
    });
  });

  it("asks for one more review when the fixes after a large one were not reviewed", async () => {
    const calls = routeFetch({
      "POST /api/sessions/s1/messages": json(202, { id: "m1" }),
    });
    const stale = (more: Partial<CourseStep>): Course => ({
      ...refusedCourse,
      steps: refusedCourse.steps.map((s) =>
        s.id === "code_review" ? step("code_review", "stale", more) : s,
      ),
    });
    const { rerender } = render(<Card course={stale({ cut: true })} />);
    expect(
      screen.getByText(
        "Code review: its output was cut, the fixes after it were not reviewed",
      ),
    ).toBeInTheDocument();
    rerender(<Card course={stale({ count: 12 })} />);
    expect(
      screen.getByText("Merge refused: 1 check missing for 4f2a9c1"),
    ).toBeInTheDocument();
    expect(
      screen.getByText(
        "Code review: 12 findings, the fixes after it were not reviewed",
      ),
    ).toBeInTheDocument();
    fireEvent.click(
      screen.getByRole("button", { name: "Ask for one more code review" }),
    );
    await waitFor(() => expect(calls).toHaveLength(1));
    expect(calls[0].body).toMatchObject({
      text: expect.stringContaining(
        "one more code review of the whole diff at level medium",
      ),
    });
  });

  it("lets the head through once and tells the orchestrator", async () => {
    const calls = routeFetch({
      "POST /api/sessions/s1/course/override": new Response(null, {
        status: 204,
      }),
      "POST /api/sessions/s1/messages": json(202, { id: "m1" }),
    });
    render(<Card course={refusedCourse} />);
    fireEvent.click(
      screen.getByRole("button", { name: "Merge anyway, once for 4f2a9c1" }),
    );
    await waitFor(() => expect(calls).toHaveLength(2));
    expect(calls[0].body).toEqual({ head: HEAD });
    expect(calls[1].body).toMatchObject({
      text: "I let 4f2a9c1 through Flow's merge guard. Run the merge again.",
    });
  });

  it("holds its buttons after the message went out, until its turn shows", async () => {
    routeFetch({
      "POST /api/sessions/s1/messages": json(202, { id: "m1" }),
    });
    const onSend = vi.fn<NonNullable<Parameters<typeof useSay>[3]>>();
    const { rerender } = render(
      <Card course={refusedCourse} onSend={onSend} />,
    );
    const ask = screen.getByRole("button", { name: "Ask for the code review" });
    fireEvent.click(ask);
    // The message is out, its turn not shown yet.
    await act(async () => {
      expect(await onSend.mock.calls[0][1]).toEqual({ ok: true });
    });
    expect(ask).toBeDisabled();
    rerender(<Card course={refusedCourse} idle={false} />);
    expect(ask).toBeEnabled();
  });

  it("says so when the message does not reach the session", async () => {
    routeFetch({
      "POST /api/sessions/s1/messages": json(500, { code: "internal" }),
    });
    render(<Card course={refusedCourse} />);
    const ask = screen.getByRole("button", { name: "Ask for the code review" });
    fireEvent.click(ask);
    expect(await screen.findByRole("alert")).toHaveTextContent(
      i18n.t("messageFailed", { ns: "course" }),
    );
    expect(ask).toBeEnabled();
  });

  it("says so when the pass does not reach the session", async () => {
    routeFetch({
      "POST /api/sessions/s1/course/override": json(409, {
        code: "conflict",
        message: "not running",
      }),
    });
    render(<Card course={refusedCourse} />);
    fireEvent.click(
      screen.getByRole("button", { name: "Merge anyway, once for 4f2a9c1" }),
    );
    expect(await screen.findByRole("alert")).toHaveTextContent(
      "The pass did not reach the session.",
    );
  });
});
