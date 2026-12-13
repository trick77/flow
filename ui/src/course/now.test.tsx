import type { Course, CourseStep } from "../api/types.gen";
import { now, problem, shownSteps, stationed } from "./model";
import { waitOf } from "./WaitLine";

const step = (
  id: CourseStep["id"],
  state: CourseStep["state"],
  more: Partial<CourseStep> = {},
): CourseStep => ({ id, state, round: 1, ...more });

const course = (...steps: CourseStep[]): Course => ({ steps });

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

  it("stands where the station list does when a fixes round count stays from an earlier cycle", () => {
    // Cycle 1 ran fixes and merged; cycle 2's units, review (no findings)
    // and gate are done, the session idle. Fixes is pending but not shown.
    const c: Course = {
      steps: [
        step("plan", "none"),
        step("units", "done"),
        step("code_review", "done"),
        step("fixes", "pending", { round: 1 }),
        step("gate", "done"),
        step("merge", "pending"),
        step("release", "pending"),
      ],
      spans: [{ step: "units", seq: 200, at: TURN }],
      pull: { number: 21 },
    };
    const n = now(session("idle", c), []);
    expect(n).toMatchObject({ mode: "you", step: { id: "merge" } });
    const merge = shownSteps(c).find((s) => s.id === "merge")!;
    const st = {
      step: merge,
      spans: [],
      items: [],
      talk: [],
      work: [],
      passes: [],
    };
    expect(waitOf(st, c, n, { idle: true, sending: false })).toBe("merge");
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

  it("stations a spec session's course of plan and plan check", () => {
    const spec = course(step("plan", "pending"), step("plan_check", "pending"));
    expect(stationed(spec)).toBe(true);
    expect(shownSteps(spec).map((s) => s.id)).toEqual(["plan", "plan_check"]);
    expect(
      stationed({
        ...course(step("plan", "running"), step("plan_check", "pending")),
        spans: [{ step: "plan", seq: 3, at: "2026-12-11T19:00:00Z" }],
      }),
    ).toBe(true);
  });
});

describe("a spec session's stale plan check", () => {
  const stale = (plan: CourseStep["state"]) =>
    course(
      step("plan", plan, { version: 3 }),
      step("plan_check", "stale", { read: 2 }),
    );

  it("is named while the plan waits, and waits for nobody once approved", () => {
    expect(problem(stale("running"))?.id).toBe("plan_check");
    expect(now(session("plan", stale("running")), [])).toMatchObject({
      mode: "you",
      why: "plan",
      step: { id: "plan" },
    });
    expect(problem(stale("done"))).toBeUndefined();
    expect(now(session("idle", stale("done")), [])).toBeUndefined();
  });

  it("names a check nobody read while the plan waits, not once approved", () => {
    const unread = (plan: CourseStep["state"]) =>
      course(step("plan", plan, { version: 1 }), step("plan_check", "missing"));
    expect(problem(unread("running"))?.id).toBe("plan_check");
    expect(problem(unread("done"))).toBeUndefined();
  });
});
