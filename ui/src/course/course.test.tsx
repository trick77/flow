import { fireEvent, render, screen, waitFor } from "@testing-library/react";

import type { Course, CourseStep } from "../api/types.gen";
import { json, routeFetch } from "../test/routeFetch";
import { CourseLine } from "./CourseLine";
import { CourseLoops } from "./CourseLoops";
import { place } from "./layout";
import { current, reach, wayKind, ways } from "./model";
import { RefusalCard } from "./RefusalCard";

const HEAD = "4f2a9c1d0e";

const step = (
  id: CourseStep["id"],
  state: CourseStep["state"],
  more: Partial<CourseStep> = {},
): CourseStep => ({ id, state, round: 1, ...more });

const refusedCourse: Course = {
  guard: true,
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
  guard: true,
  steps: [
    step("plan", "done", { round: 2 }),
    step("plan_check", "done", { round: 2 }),
    step("units", "done"),
    step("code_review", "done", { round: 2 }),
    step("fixes", "done", { round: 3 }),
    step("gate", "running"),
    step("merge", "pending"),
    step("release", "pending"),
  ],
  ...more,
});

describe("ways", () => {
  it("draws the known ways between the steps shown, with the server's counts", () => {
    const all = ways(
      fullCourse({
        backs: [
          { from: "plan_check", to: "plan", count: 1 },
          { from: "gate", to: "fixes", count: 2 },
          // One the list does not know: it shows once taken.
          { from: "code_review", to: "plan", count: 1 },
          // Not a way back, and a step that is not shown: neither is drawn.
          { from: "plan", to: "units", count: 1 },
          { from: "mock", to: "plan", count: 1 },
        ],
      }),
    );
    const by = (key: string) => all.find((w) => `${w.from}>${w.to}` === key);
    expect(by("plan_check>plan")).toMatchObject({ state: "taken", count: 1 });
    expect(by("gate>fixes")).toMatchObject({ state: "taken", count: 2 });
    expect(by("code_review>plan")).toMatchObject({ state: "taken" });
    expect(by("merge>gate")).toMatchObject({ state: "possible", count: 0 });
    expect(by("plan>units")).toBeUndefined();
    expect(by("mock>plan")).toBeUndefined();
  });

  it("has none through a gate that does not apply", () => {
    const all = ways({
      guard: true,
      steps: [
        step("fixes", "done"),
        step("gate", "off"),
        step("merge", "pending"),
      ],
    });
    expect(all).toEqual([]);
  });

  it("names why a way is taken by its ends", () => {
    expect(wayKind({ from: "plan_check", to: "plan" })).toBe("objections");
    expect(wayKind({ from: "release", to: "plan" })).toBe("newPlan");
    expect(wayKind({ from: "gate", to: "units" })).toBe("pushFailed");
    expect(wayKind({ from: "merge", to: "gate" })).toBe("noGate");
    expect(wayKind({ from: "fixes", to: "code_review" })).toBe("rereview");
  });
});

describe("place", () => {
  it("makes an eye of two neighbours and lines of the rest, apart", () => {
    const course = fullCourse();
    const ids = course.steps.map((s) => s.id);
    const { eyes, lines, lanes } = place(ids, ways(course));
    // plan–check, review–fixes, fixes–gate, gate–merge.
    expect(eyes.map((w) => (w ? w.from : ""))).toEqual([
      "plan_check",
      "",
      "",
      "fixes",
      "gate",
      "merge",
      "",
      "",
    ]);
    const lane = (key: string) =>
      lines.find((l) => `${l.way.from}>${l.way.to}` === key);
    // units→plan and merge→review do not run under each other: one lane.
    expect(lane("units>plan")).toMatchObject({ lane: 0, dx: 6 });
    expect(lane("merge>code_review")).toMatchObject({ lane: 0, dx: 6 });
    // release→plan runs under both, and lands beside the first on the plan.
    expect(lane("release>plan")).toMatchObject({ lane: 1, dx: -6 });
    expect(lanes).toBe(2);
  });

  it("puts a way over a step that came between on a line", () => {
    const ids: CourseStep["id"][] = ["plan", "mock", "plan_check"];
    const { eyes, lines } = place(ids, [
      { from: "mock", to: "plan", count: 0, state: "possible" },
      { from: "plan_check", to: "plan", count: 1, state: "taken" },
    ]);
    expect(eyes[0]?.from).toBe("mock");
    expect(lines.map((l) => l.way.from)).toEqual(["plan_check"]);
  });
});

describe("current", () => {
  it("is the furthest step running, else the refused merge, else the next to come", () => {
    expect(current(fullCourse())?.id).toBe("gate");
    expect(current(refusedCourse)?.id).toBe("merge");
    expect(
      current({
        guard: true,
        steps: [step("plan", "done"), step("units", "pending")],
      })?.id,
    ).toBe("units");
    expect(
      current({ guard: true, steps: [step("merge", "done")] }),
    ).toBeUndefined();
  });

  it("does not take an earlier push for how far the course got", () => {
    // Pushed for the pull request, not reviewed yet: the review is next.
    const pushed: Course = {
      guard: true,
      steps: [
        step("plan", "done"),
        step("units", "done"),
        step("code_review", "pending"),
        step("gate", "done"),
        step("merge", "pending"),
      ],
    };
    expect(reach(pushed)).toBe(1);
    expect(current(pushed)?.id).toBe("code_review");
    // A commit since that push: still the review, not the stale gate.
    pushed.steps[3] = step("gate", "stale");
    expect(current(pushed)?.id).toBe("code_review");
    pushed.steps[3] = step("gate", "done");
    // Reviewed: the gate counts, the merge is next.
    pushed.steps[2] = step("code_review", "done");
    expect(reach(pushed)).toBe(3);
    expect(current(pushed)?.id).toBe("merge");
  });

  it("names the release, not a stamp gone stale behind the merge", () => {
    expect(
      current({
        guard: true,
        steps: [
          step("code_review", "done"),
          step("gate", "stale"),
          step("merge", "done"),
          step("release", "pending"),
        ],
      })?.id,
    ).toBe("release");
  });
});

describe("CourseLoops", () => {
  it("shows a mark per step and opens what Flow saw", () => {
    render(<CourseLoops course={refusedCourse} />);
    expect(screen.getAllByRole("listitem")).toHaveLength(5);
    // No commit ids in the course: the gate says when it passed.
    expect(screen.queryByText("4f2a9c1")).toBeNull();
    expect(screen.getByText("passed on HEAD")).toBeInTheDocument();
    expect(screen.getByText("no review after the last unit")).toBeVisible();

    fireEvent.click(screen.getByRole("button", { name: /Gate/ }));
    const pop = screen.getByRole("region", { name: "Gate" });
    expect(pop).toHaveTextContent("passed on HEAD");
    expect(pop).toHaveTextContent("Commit4f2a9c1");
    expect(pop).toHaveTextContent("pre-push hook installed");

    fireEvent.keyDown(document, { key: "Escape" });
    expect(screen.queryByRole("region", { name: "Gate" })).toBeNull();
  });

  it("marks a project whose guard is off", () => {
    render(<CourseLoops course={{ ...refusedCourse, guard: false }} />);
    expect(screen.getByText("Merge guard off")).toBeInTheDocument();
  });

  it("names the pass a part of the course is in, and the step's round", () => {
    render(
      <CourseLoops
        course={{
          guard: true,
          steps: [
            step("plan", "running", { round: 2 }),
            step("merge", "pending"),
          ],
        }}
      />,
    );
    expect(screen.getByText(/Plan · pass 2/)).toBeInTheDocument();
    fireEvent.click(screen.getByRole("button", { name: /Plan/ }));
    expect(screen.getByRole("region", { name: "Plan" })).toHaveTextContent(
      "Round2",
    );
  });

  it("draws a way taken, one open and one only possible, each with its reason", () => {
    const { container } = render(
      <CourseLoops
        course={{
          ...refusedCourse,
          backs: [{ from: "merge", to: "code_review", count: 1, open: true }],
        }}
      />,
    );
    const way = (key: string) => container.querySelector(`[data-way="${key}"]`);
    // The gate and the merge are neighbours: an eye, nothing took it.
    expect(way("merge>gate")).toHaveClass("possible");
    expect(way("merge>gate")).toHaveTextContent("gate not on HEAD");
    // The refusal's way skips the gate: a line, open.
    expect(way("merge>code_review")).toHaveClass("open");
    expect(way("merge>code_review")).toHaveTextContent("no review · open now");
    expect(way("merge>code_review")?.querySelector("title")).toHaveTextContent(
      "Merge → Code review: when the merge guard finds no review after the last unit",
    );

    // The step's own ways are in what it opens.
    fireEvent.click(screen.getByRole("button", { name: /Merge/ }));
    const list = screen.getByRole("list", { name: "Ways back" });
    expect(list).toHaveTextContent(
      "Back to Code review when the merge guard finds no review after the last unitopen now",
    );
    expect(list).toHaveTextContent("Back to Gate when");

    // Hovering a step leaves its ways and dims the others.
    fireEvent.mouseEnter(screen.getByRole("button", { name: /Units/ }));
    expect(way("merge>gate")).toHaveClass("dim");
    fireEvent.mouseEnter(screen.getByRole("button", { name: /Gate/ }));
    expect(way("merge>gate")).not.toHaveClass("dim");
  });

  it("counts a taken eye in its middle", () => {
    const { container } = render(
      <CourseLoops
        course={fullCourse({
          backs: [{ from: "fixes", to: "code_review", count: 2 }],
        })}
      />,
    );
    const eye = container.querySelector('[data-way="fixes>code_review"]');
    expect(eye).toHaveClass("taken");
    expect(eye).toHaveTextContent("×2");
    expect(eye).toHaveTextContent("re-review");
  });
});

describe("CourseLine", () => {
  it("names the first step that wants a look before the merge", () => {
    render(<CourseLine course={refusedCourse} />);
    expect(screen.getByText("Code review: missing")).toBeInTheDocument();
  });

  it("counts the stamps when nothing wants a look", () => {
    render(
      <CourseLine
        course={{
          guard: true,
          steps: [step("plan", "done"), step("units", "running")],
        }}
      />,
    );
    expect(screen.getByText("1 of 2 stamped")).toBeInTheDocument();
  });
});

describe("RefusalCard", () => {
  it("is not there while the merge is not refused", () => {
    const { container } = render(
      <RefusalCard
        sessionId="s1"
        course={{ ...refusedCourse, steps: refusedCourse.steps.slice(0, 4) }}
      />,
    );
    expect(container).toBeEmptyDOMElement();
  });

  it("lists only what the refusal missed", () => {
    render(
      <RefusalCard
        sessionId="s1"
        course={{
          ...refusedCourse,
          steps: [
            step("code_review", "missing"),
            step("gate", "pending"),
            step("merge", "refused"),
          ],
        }}
      />,
    );
    expect(
      screen.getByText("Merge refused: 1 stamp missing for 4f2a9c1"),
    ).toBeInTheDocument();
    expect(screen.queryByText(/Gate: not passed/)).toBeNull();
  });

  it("is not there once nothing is missing", () => {
    const { container } = render(
      <RefusalCard
        sessionId="s1"
        course={{
          ...refusedCourse,
          steps: [
            step("code_review", "done", { commit: HEAD }),
            step("gate", "done", { commit: HEAD }),
            step("merge", "refused"),
          ],
        }}
      />,
    );
    expect(container).toBeEmptyDOMElement();
  });

  it("lists what is missing and asks the orchestrator for it", async () => {
    const calls = routeFetch({
      "POST /api/sessions/s1/messages": json(202, { id: "m1" }),
    });
    render(<RefusalCard sessionId="s1" course={refusedCourse} />);
    expect(
      screen.getByText("Merge refused: 1 stamp missing for 4f2a9c1"),
    ).toBeInTheDocument();
    expect(
      screen.getByText("Code review: none ran after the last unit"),
    ).toBeInTheDocument();
    expect(screen.getByText("Gate passed on 4f2a9c1")).toBeInTheDocument();

    fireEvent.click(
      screen.getByRole("button", { name: "Ask for the code review" }),
    );
    await waitFor(() => expect(calls).toHaveLength(1));
    expect(calls[0].body).toMatchObject({
      text: expect.stringContaining("Run the code review"),
    });
  });

  it("lets the head through once and tells the orchestrator", async () => {
    const calls = routeFetch({
      "POST /api/sessions/s1/course/override": new Response(null, {
        status: 204,
      }),
      "POST /api/sessions/s1/messages": json(202, { id: "m1" }),
    });
    render(<RefusalCard sessionId="s1" course={refusedCourse} />);
    fireEvent.click(
      screen.getByRole("button", { name: "Merge anyway, once for 4f2a9c1" }),
    );
    await waitFor(() => expect(calls).toHaveLength(2));
    expect(calls[0].body).toEqual({ head: HEAD });
    expect(calls[1].body).toMatchObject({
      text: "I let 4f2a9c1 through Flow's merge guard. Run the merge again.",
    });
  });

  it("says so when the pass does not reach the session", async () => {
    routeFetch({
      "POST /api/sessions/s1/course/override": json(409, {
        code: "conflict",
        message: "not running",
      }),
    });
    render(<RefusalCard sessionId="s1" course={refusedCourse} />);
    fireEvent.click(
      screen.getByRole("button", { name: "Merge anyway, once for 4f2a9c1" }),
    );
    expect(await screen.findByRole("alert")).toHaveTextContent(
      "The pass did not reach the session.",
    );
  });

  it("does not call a pass failed when only the message failed", async () => {
    routeFetch({
      "POST /api/sessions/s1/course/override": new Response(null, {
        status: 204,
      }),
      "POST /api/sessions/s1/messages": json(503, {
        code: "sandbox_unavailable",
      }),
    });
    render(<RefusalCard sessionId="s1" course={refusedCourse} />);
    fireEvent.click(
      screen.getByRole("button", { name: "Merge anyway, once for 4f2a9c1" }),
    );
    expect(await screen.findByRole("alert")).toHaveTextContent(
      "The message to the orchestrator did not go out.",
    );
  });
});

describe("summary", () => {
  it("tells a clean review from a cut one", () => {
    const strip = (more: Partial<CourseStep>) => (
      <CourseLoops
        course={{
          guard: true,
          steps: [
            step("code_review", "done", {
              commit: HEAD,
              at: new Date().toISOString(),
              ...more,
            }),
          ],
        }}
      />
    );
    const { rerender } = render(strip({}));
    expect(screen.getByText(/^0 findings · \d\d:\d\d$/)).toBeInTheDocument();
    rerender(strip({ cut: true }));
    expect(screen.getByText(/^ran \d\d:\d\d$/)).toBeInTheDocument();
  });

  it("shows the release after the merge", () => {
    render(
      <CourseLoops
        course={{
          guard: true,
          steps: [
            step("merge", "done", { pr: 12 }),
            step("release", "done", { at: new Date().toISOString() }),
          ],
        }}
      />,
    );
    expect(screen.getByText("Release")).toBeInTheDocument();
    expect(screen.getByText(/^started \d\d:\d\d$/)).toBeInTheDocument();
  });

  it("says when the gate passed, or that it runs", () => {
    const strip = (more: Partial<CourseStep>) => (
      <CourseLoops
        course={{
          guard: true,
          steps: [step("gate", "done", { commit: HEAD, ...more })],
        }}
      />
    );
    const now = new Date().toISOString();
    const { rerender } = render(strip({ at: now }));
    expect(screen.getByText(/^passed \d\d:\d\d$/)).toBeInTheDocument();
    rerender(strip({ state: "running", at: now }));
    expect(screen.getByText(/^running since \d\d:\d\d$/)).toBeInTheDocument();
    // Not today: with the date.
    rerender(strip({ at: "2026-01-05T14:05:28Z" }));
    expect(
      screen.getByText(/^passed 05\.01\.2026, \d\d:\d\d$/),
    ).toBeInTheDocument();
  });
});
