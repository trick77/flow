import {
  act,
  fireEvent,
  render,
  renderHook,
  screen,
} from "@testing-library/react";

import type { Course, CourseStep } from "../api/types.gen";
import { CourseNow } from "./CourseNow";
import { now, type Now } from "./model";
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
  it("waits for the owner on a request of the session or of one it started", () => {
    expect(now(session("approval", building), [])).toMatchObject({
      mode: "you",
      why: "approval",
    });
    expect(
      now(session("working", building), [{ status: "question" }]),
    ).toMatchObject({ mode: "you", why: "child" });
  });

  it("waits for the owner's look at a built mock, though sessions work", () => {
    const looking = course(
      step("mock", "done"),
      step("mock_review", "running"),
      step("plan", "pending"),
    );
    expect(
      now(session("idle", looking), [{ status: "working" }]),
    ).toMatchObject({
      mode: "you",
      why: "stopped",
      step: { id: "mock_review" },
      since: IDLE,
    });
  });

  it("works while the turn runs", () => {
    expect(now(session("working", building), [])).toMatchObject({
      mode: "work",
      why: "working",
      step: { id: "units" },
      since: TURN,
    });
  });

  it("waits for the owner at a refused merge, unless the agent is at it again", () => {
    const refused = course(
      step("code_review", "missing"),
      step("merge", "refused"),
    );
    expect(now(session("idle", refused), [])).toMatchObject({
      mode: "you",
      why: "refused",
    });
    expect(now(session("working", refused), [])).toMatchObject({
      mode: "work",
    });
  });
});

describe("CourseNow", () => {
  it("names on whom the course waits and folds it", () => {
    const waits: Now = {
      mode: "you",
      why: "refused",
      step: step("merge", "refused"),
    };
    const onToggle = vi.fn();
    render(<CourseNow now={waits} folded={false} onToggle={onToggle} />);
    const button = screen.getByRole("button", { name: /Waits for you/ });
    expect(button).toHaveTextContent("Merge");
    fireEvent.click(button);
    expect(onToggle).toHaveBeenCalledTimes(1);
  });
});

describe("useCourseFold", () => {
  beforeEach(() => window.localStorage.clear());

  it("keeps the owner's choice per session over the default, across mounts", () => {
    const first = renderHook(() => useCourseFold("s1", false));
    act(() => first.result.current[1]());
    expect(first.result.current[0]).toBe(true);
    expect(renderHook(() => useCourseFold("s2", true)).result.current[0]).toBe(
      true,
    );
    expect(renderHook(() => useCourseFold("s1", false)).result.current[0]).toBe(
      true,
    );
  });
});
