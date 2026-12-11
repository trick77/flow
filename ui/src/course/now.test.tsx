import {
  act,
  fireEvent,
  render,
  renderHook,
  screen,
} from "@testing-library/react";

import type { Course, CourseStep } from "../api/types.gen";
import { STORAGE_KEYS } from "../shell/storage";
import type { BackgroundTask } from "../timeline/fold";
import { CourseLoops } from "./CourseLoops";
import { CourseNow } from "./CourseNow";
import { now, type Now } from "./model";
import { NowCard } from "./NowCard";
import { useCourseFold } from "./useCourseFold";

const step = (
  id: CourseStep["id"],
  state: CourseStep["state"],
  more: Partial<CourseStep> = {},
): CourseStep => ({ id, state, round: 1, ...more });

const course = (...steps: CourseStep[]): Course => ({ guard: true, steps });

const IDLE = "2026-12-11T19:00:00Z";
const TURN = "2026-12-11T19:05:00Z";
const session = (
  status: Parameters<typeof now>[0]["status"],
  c: Course,
): Parameters<typeof now>[0] => ({
  status,
  course: c,
  lastActivityAt: IDLE,
  turnStartedAt: TURN,
});

const building = course(
  step("plan", "done"),
  step("units", "running"),
  step("gate", "pending"),
  step("merge", "pending"),
);

describe("now", () => {
  it("is nothing without a course", () => {
    expect(
      now({ status: "working", lastActivityAt: IDLE }, []),
    ).toBeUndefined();
  });

  it("waits for the owner on a request of the session or of one it started", () => {
    for (const status of ["approval", "plan", "question"] as const)
      expect(now(session(status, building), [])).toMatchObject({
        mode: "you",
        why: status,
        since: IDLE,
      });
    expect(
      now(session("working", building), [{ status: "question" }]),
    ).toMatchObject({ mode: "you", why: "child" });
  });

  it("works while the turn runs, and waits for the gate while a push does", () => {
    expect(now(session("working", building), [])).toMatchObject({
      mode: "work",
      why: "working",
      step: { id: "units" },
      since: TURN,
    });
    const pushing = course(
      step("units", "done"),
      step("gate", "running", { at: "2026-12-11T19:09:00Z" }),
      step("merge", "pending"),
    );
    expect(now(session("working", pushing), [])).toMatchObject({
      mode: "machine",
      why: "gate",
      step: { id: "gate" },
      since: "2026-12-11T19:09:00Z",
    });
  });

  it("works on while the sessions it started do, its own turn over", () => {
    expect(
      now(session("idle", building), [
        { status: "working", turnStartedAt: "2026-12-11T19:08:00Z" },
        { status: "working", turnStartedAt: "2026-12-11T19:06:00Z" },
        { status: "done" },
      ]),
    ).toMatchObject({
      mode: "work",
      why: "children",
      since: "2026-12-11T19:06:00Z",
    });
  });

  it("waits for the owner at a refused merge, unless the agent is at it again", () => {
    const refused = course(
      step("units", "done"),
      step("code_review", "missing"),
      step("merge", "refused", { at: "2026-12-11T19:10:00Z" }),
    );
    expect(now(session("idle", refused), [])).toMatchObject({
      mode: "you",
      why: "refused",
      step: { id: "merge" },
      since: "2026-12-11T19:10:00Z",
    });
    expect(now(session("working", refused), [])).toMatchObject({
      mode: "work",
    });
  });

  it("waits for the owner where the orchestrator stopped, and for nothing once through", () => {
    const merged = course(step("merge", "done"), step("release", "pending"));
    expect(now(session("done", merged), [])).toMatchObject({
      mode: "you",
      why: "stopped",
      step: { id: "release" },
    });
    const released = course(step("merge", "done"), step("release", "done"));
    expect(now(session("done", released), [])).toBeUndefined();
  });
});

describe("CourseNow", () => {
  const waits: Now = {
    mode: "you",
    why: "refused",
    step: step("merge", "refused"),
  };

  it("still folds a course that waits on nobody", () => {
    const onToggle = vi.fn();
    render(<CourseNow now={undefined} folded onToggle={onToggle} />);
    const button = screen.getByRole("button", { name: "Course" });
    expect(button).toHaveAttribute("aria-expanded", "false");
    fireEvent.click(button);
    expect(onToggle).toHaveBeenCalledTimes(1);
  });

  it("names on whom the course waits and where, and folds it", () => {
    const onToggle = vi.fn();
    const { rerender } = render(
      <CourseNow now={waits} folded={false} onToggle={onToggle} />,
    );
    const button = screen.getByRole("button", { name: /Waits for you/ });
    expect(button).toHaveTextContent("Merge");
    expect(button).toHaveAttribute("aria-expanded", "true");
    fireEvent.click(button);
    expect(onToggle).toHaveBeenCalledTimes(1);

    rerender(<CourseNow now={waits} folded onToggle={onToggle} short />);
    expect(button).toHaveAttribute("aria-expanded", "false");
    expect(button).not.toHaveTextContent("Merge");
    // Short: one word on screen, the whole sentence as the name.
    expect(button).toHaveTextContent("You");
    expect(button).toHaveAccessibleName("Waits for you");
  });

  it("gives the step the course stands at the colour of what it waits on", () => {
    const c = course(step("plan", "running"), step("units", "pending"));
    const { container } = render(
      <CourseLoops
        course={c}
        now={{ mode: "you", why: "question", step: c.steps[0] }}
      />,
    );
    expect(container.querySelector(".cl-nd.here")).toHaveClass("m-you");
    expect(container.querySelectorAll(".cl-nd.here")).toHaveLength(1);
  });
});

describe("NowCard", () => {
  const task = (more: Partial<BackgroundTask>): BackgroundTask => ({
    taskId: "t1",
    rowKey: "r1",
    kind: "agent",
    label: "unit 1: sort key",
    hasOutput: false,
    ...more,
  });

  it("lists who works, and marks an agent's task as the orchestrator's wording", () => {
    const { container: card } = render(
      <NowCard
        now={{ mode: "work", why: "working", step: step("units", "running") }}
        tasks={[
          task({ agentType: "implementer" }),
          // A shell in the background is no actor of the course.
          task({ taskId: "t2", kind: "shell", label: "npm test" }),
        ]}
        running={[{ id: "s2", title: "Unit 2: sidebar" }]}
      />,
    );
    expect(screen.getByRole("status")).toHaveTextContent("Working · Units");
    expect(card).toHaveTextContent("The orchestrator works.");
    const rows = screen.getAllByRole("listitem");
    expect(rows).toHaveLength(2);
    expect(rows[0]).toHaveTextContent("implementerunit 1: sort keyper brief");
    expect(rows[1]).toHaveTextContent("sessionUnit 2: sidebar");
    expect(rows[1]).not.toHaveTextContent("per brief");
    expect(card).toHaveTextContent("not something Flow saw");
  });

  it("names the push the gate runs in, and no brief where none is", () => {
    const { container } = render(
      <NowCard
        now={{
          mode: "machine",
          why: "gate",
          step: step("gate", "running"),
          since: "2026-12-11T19:00:00Z",
        }}
        tasks={[]}
        running={[]}
      />,
    );
    expect(screen.getByRole("listitem")).toHaveTextContent(
      "git pushpre-push gate",
    );
    expect(container).not.toHaveTextContent("per brief");
    // The clocks tick outside the live region: it is read once per change.
    expect(container.querySelector(".cn-head")).toHaveTextContent(/for \d/);
    expect(screen.getByRole("status").textContent).toBe(
      "Waits for the gate · Gate",
    );
  });
});

describe("useCourseFold", () => {
  beforeEach(() => window.localStorage.clear());

  it("keeps the owner's choice per session over the default, across mounts", () => {
    const first = renderHook(() => useCourseFold("s1", false));
    expect(first.result.current[0]).toBe(false);
    act(() => first.result.current[1]());
    expect(first.result.current[0]).toBe(true);

    // Another session keeps its default, here folded.
    expect(renderHook(() => useCourseFold("s2", true)).result.current[0]).toBe(
      true,
    );
    // A new mount reads the choice back, whatever the default.
    expect(renderHook(() => useCourseFold("s1", false)).result.current[0]).toBe(
      true,
    );
  });

  it("keeps what another view wrote meanwhile, and drops the oldest past its bound", () => {
    const a = renderHook(() => useCourseFold("a", false));
    const b = renderHook(() => useCourseFold("b", false));
    act(() => b.result.current[1]());
    // a's own state is from before b wrote: its write must not undo b's.
    act(() => a.result.current[1]());
    expect(renderHook(() => useCourseFold("b", false)).result.current[0]).toBe(
      true,
    );

    for (let i = 0; i < 50; i++) {
      const h = renderHook(() => useCourseFold(`n${i}`, false));
      act(() => h.result.current[1]());
    }
    const kept = JSON.parse(
      window.localStorage.getItem(STORAGE_KEYS.courseFolds) ?? "[]",
    ) as [string, boolean][];
    expect(kept).toHaveLength(50);
    expect(kept.some(([id]) => id === "a")).toBe(false);
  });
});
