import type { Course, CourseStep } from "../api/types.gen";
import { now, stationed } from "./model";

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

describe("stationed", () => {
  const fresh = (gate: CourseStep["state"]) =>
    course(
      step("plan", "pending"),
      step("units", "pending"),
      step("gate", gate),
      step("merge", "pending"),
    );

  it("keeps a fresh course stationed whatever git says of the gate", () => {
    expect(stationed(fresh("pending"))).toBe(true);
    expect(stationed(fresh("done"))).toBe(true);
    expect(stationed(fresh("stale"))).toBe(true);
  });

  it("lets a begun course without spans go flat, one with spans not", () => {
    const begun = course(step("plan", "running"), step("units", "pending"));
    expect(stationed(begun)).toBe(false);
    expect(
      stationed({
        ...begun,
        spans: [{ step: "plan", seq: 3, at: "2026-12-11T19:00:00Z" }],
      }),
    ).toBe(true);
  });

  it("does not station a course without steps or no course", () => {
    expect(stationed(course())).toBe(false);
    expect(stationed(undefined)).toBe(false);
  });
});
