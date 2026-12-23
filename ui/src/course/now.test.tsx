import type { Course, CourseStep } from "../api/types.gen";
import { current, now, shownCurrent, staleCheck } from "./model";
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

  it("waits on nobody for a built spec or a sent revision, whatever its course says", () => {
    const looking = course(
      step("mock", "done"),
      step("mock_review", "running"),
      step("plan", "done"),
      step("plan_check", "pending"),
    );
    const spec = { ...session("idle", looking), kind: "spec" as const };
    expect(now(spec, [])).toMatchObject({ mode: "you" });
    expect(now({ ...spec, builtBy: "bld" }, [])).toBeUndefined();
    expect(now({ ...spec, revisionSentAt: IDLE }, [])).toBeUndefined();
    expect(
      now({ ...spec, status: "question", builtBy: "bld" }, [
        { status: "working" },
      ]),
    ).toBeUndefined();
    // builtBy alone marks nothing on a session that is no spec.
    expect(
      now({ ...session("idle", looking), builtBy: "bld" }, []),
    ).toMatchObject({ mode: "you" });
  });

  it("waits on nobody in a spec session that proposed no plan yet", () => {
    const talked = course(
      step("plan", "pending"),
      step("plan_check", "pending"),
    );
    const spec = (...a: Parameters<typeof session>) => ({
      ...session(...a),
      kind: "spec" as const,
    });
    expect(now(spec("done", talked), [])).toBeUndefined();
    expect(now(spec("idle", talked), [])).toBeUndefined();
    // Unless what it said last asks the owner.
    expect(now({ ...spec("done", talked), asksOwner: true }, [])).toEqual({
      mode: "you",
      why: "asked",
      since: IDLE,
    });
    expect(now(spec("question", talked), [])).toMatchObject({ mode: "you" });
    // A failed turn goes on with the owner's reply only.
    expect(now(spec("failed", talked), [])).toMatchObject({
      mode: "you",
      why: "stopped",
    });
    expect(now(spec("working", talked), [])).toMatchObject({ mode: "work" });
    const proposed = course(
      step("plan", "running"),
      step("plan_check", "pending"),
    );
    expect(now(spec("plan", proposed), [])).toMatchObject({
      mode: "you",
      why: "plan",
      step: { id: "plan" },
    });
    // Stopped after its mock, or an order to build: the owner's reply is due.
    const mocked = course(
      step("mock", "done"),
      step("mock_review", "done"),
      step("plan", "pending"),
    );
    for (const s of [spec("idle", mocked), session("idle", talked)])
      expect(now(s, [])).toMatchObject({
        mode: "you",
        why: "stopped",
        step: { id: "plan" },
      });
  });

  it("works while a background task outlives the turn, not on the owner", () => {
    const pushing = course(
      step("units", "done"),
      step("code_review", "pending"),
      step("gate", "stale"),
      step("merge", "pending"),
    );
    const bg = (s: Parameters<typeof session>[0], c: Course) => ({
      ...session(s, c),
      backgroundTasks: 1,
    });
    for (const status of ["done", "idle"] as const)
      expect(now(bg(status, pushing), [])).toMatchObject({
        mode: "work",
        why: "background",
        step: { id: "code_review" },
      });
    expect(now(session("done", pushing), [])).toMatchObject({
      mode: "you",
      why: "stopped",
    });
    expect(now(bg("failed", pushing), [])).toMatchObject({ mode: "you" });
    // The gate inside the push, once the course says it runs.
    const gating = course(step("units", "done"), step("gate", "running"));
    expect(now(bg("done", gating), [])).toMatchObject({
      mode: "machine",
      why: "gate",
      step: { id: "gate" },
    });
    // What only the owner can settle still waits on them.
    const looking = course(
      step("mock", "done"),
      step("mock_review", "running"),
    );
    expect(now(bg("done", looking), [])).toMatchObject({ mode: "you" });
    const refused = course(step("gate", "missing"), step("merge", "refused"));
    expect(now(bg("done", refused), [])).toMatchObject({
      mode: "you",
      why: "refused",
    });
    // A merge, release or deploy keeps its buttons beside a dev server,
    // until the owner's go stands.
    const o = { idle: true, sending: false };
    const passed = step("gate", "done");
    const asks = {
      merge: course(passed, step("merge", "pending")),
      release: course(
        passed,
        step("merge", "done"),
        step("release", "pending"),
      ),
      deploy: {
        ...course(step("release", "done"), step("deploy", "pending")),
        deployable: true,
      },
    };
    for (const [kind, c] of Object.entries(asks)) {
      const at = now(bg("done", c), []);
      expect(waitOf(c, at, undefined, o)).toMatchObject({ kind });
      const told: Course = { ...c, go: { through: "deploy" } };
      expect(now(bg("done", told), [])).toMatchObject({ mode: "work" });
    }
  });

  it("stands at the plan while plan and plan check are both to come", () => {
    const c = course(
      step("plan", "pending"),
      step("plan_check", "pending"),
      step("units", "pending"),
    );
    expect(shownCurrent(c)).toMatchObject({ id: "plan" });
    expect(now(session("working", c), [])).toMatchObject({
      mode: "work",
      step: { id: "plan" },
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

  it("stands where the step list does when a fixes round count stays from an earlier cycle", () => {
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
    expect(waitOf(c, n, undefined, { idle: true, sending: false })).toEqual({
      kind: "merge",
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

  it("waits for the owner once all is through and the last reply asks", () => {
    const through = course(step("merge", "done"), step("release", "done"));
    const asks = { ...session("done", through), asksOwner: true };
    expect(now(session("done", through), [])).toBeUndefined();
    expect(now(asks, [])).toEqual({ mode: "you", why: "asked", since: IDLE });
    expect(now(asks, [{ status: "working" }])).toMatchObject({ mode: "work" });
    expect(now({ ...asks, kind: "spec" }, [])).toBeUndefined();
    const inCI = course(step("merge", "done"), step("release", "ci"));
    expect(now({ ...asks, course: inCI }, [])).toBeUndefined();
    // A step still to come keeps its own word.
    expect(now({ ...asks, course: building }, [])).toMatchObject({
      why: "stopped",
    });
    // The deploy is offered all the same.
    const offered: Course = { ...through, deployable: true };
    const o = { idle: true, sending: false };
    const quiet = now(session("done", offered), []);
    expect(
      waitOf(offered, now({ ...asks, course: offered }, []), undefined, o),
    ).toEqual(waitOf(offered, quiet, undefined, o));
  });
});

// While the plan waits it runs, and the running step leads: the check's state
// shows in what the plan waits on (staleCheck), not in where the course
// stands. Once approved the check holds up no step to come.
describe("a spec session's stale plan check", () => {
  const stale = (plan: CourseStep["state"], ...more: CourseStep[]) =>
    course(
      step("plan", plan, { version: 3 }),
      step("plan_check", "stale", { read: 2 }),
      ...more,
    );

  it("stays beside the waiting plan, and waits for nobody once approved", () => {
    expect(now(session("plan", stale("running")), [])).toMatchObject({
      mode: "you",
      why: "plan",
      step: { id: "plan" },
    });
    expect(staleCheck(stale("running"))?.id).toBe("plan_check");
    expect(staleCheck(stale("done"))).toBeUndefined();
    expect(now(session("idle", stale("done")), [])).toBeUndefined();
    expect(current(stale("done", step("units", "pending")))?.id).toBe("units");
  });

  it("leaves a check nobody read behind once the plan is approved", () => {
    const unread = (plan: CourseStep["state"], ...more: CourseStep[]) =>
      course(
        step("plan", plan, { version: 1 }),
        step("plan_check", "missing"),
        ...more,
      );
    expect(now(session("plan", unread("running")), [])).toMatchObject({
      mode: "you",
      why: "plan",
      step: { id: "plan" },
    });
    expect(now(session("idle", unread("done")), [])).toBeUndefined();
    expect(current(unread("done", step("units", "pending")))?.id).toBe("units");
  });
});
