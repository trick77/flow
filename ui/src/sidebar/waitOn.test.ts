import type {
  Course,
  CourseState,
  CourseStepId,
  SessionStatus,
  SessionSummary,
} from "../api/types.gen";
import { now, stationOf } from "../course/model";
import { rowSection, rowStatus, waitOn, type Row } from "./group";

const AT = "2026-12-23T10:00:00Z";

const session = (extra: Partial<SessionSummary>): SessionSummary =>
  ({
    id: "s",
    projectId: "p",
    title: "S",
    status: "done",
    unseen: false,
    repos: ["a"],
    branch: "b",
    backgroundTasks: 0,
    createdAt: AT,
    lastActivityAt: AT,
    ...extra,
  }) as SessionSummary;

const row = (extra: Partial<SessionSummary>): Row => ({
  session: session(extra),
  children: [],
});

// Records, not lists: a step, state or status added to the contract fails the
// type check here until it is in.
const STEPS: Record<CourseStepId, true> = {
  spec: true,
  mock: true,
  mock_review: true,
  plan: true,
  plan_check: true,
  units: true,
  code_review: true,
  fixes: true,
  acceptance: true,
  gate: true,
  merge: true,
  release: true,
  deploy: true,
};
const STATES: Record<CourseState, true> = {
  pending: true,
  running: true,
  done: true,
  failed: true,
  missing: true,
  stale: true,
  refused: true,
  overridden: true,
  none: true,
  off: true,
  ci: true,
};
const STATUSES: Record<SessionStatus, true> = {
  idle: true,
  working: true,
  queued: true,
  approval: true,
  plan: true,
  question: true,
  done: true,
  failed: true,
};
const keys = <K extends string>(r: Record<K, true>) => Object.keys(r) as K[];

describe("waitOn", () => {
  it("waits on evidence only, at every step in every state, whatever the status", () => {
    let seen = 0;
    for (const status of keys(STATUSES))
      for (const id of keys(STEPS))
        for (const state of keys(STATES))
          for (const ship of [false, true])
            for (const evidence of ["none", "reply", "pull"] as const) {
              const course: Course = {
                steps: [{ id, state, round: 1 }],
                ...(ship && { ship: true }),
              };
              const r = row({
                status,
                course,
                asksOwner: evidence === "reply",
                openPulls:
                  evidence === "pull" ? [{ repo: "o/a", number: 1 }] : [],
              });
              const card = ["approval", "plan", "question"].includes(status);
              const rests = status === "done" || status === "idle";
              const refused = id === "merge" && state === "refused";
              const failed = id === "release" && state === "failed";
              // The server sends both with the status done only.
              if (evidence !== "none" && status !== "done") continue;
              // A release in CI still runs.
              const ci = id === "release" && state === "ci" && !ship;
              const want =
                card ||
                (rests &&
                  (refused ||
                    failed ||
                    evidence === "pull" ||
                    (evidence === "reply" && !ci)));
              const what = `${status} ${id} ${state} ${ship} ${evidence}`;
              expect([what, waitOn(r) !== undefined]).toEqual([what, want]);
              expect([what, rowSection(r) === "needs"]).toEqual([what, want]);
              expect(stationOf(id)).toBeDefined();
              seen++;
            }
    expect(seen).toBeGreaterThan(2000);
  });

  it("names the evidence", () => {
    const merge = (state: CourseState): Course => ({
      steps: [{ id: "merge", state, round: 1 }],
    });
    const openPulls = [{ repo: "o/a", number: 1 }];
    expect(waitOn(row({ status: "question" }))).toBe("card");
    expect(waitOn(row({ asksOwner: true }))).toBe("reply");
    expect(waitOn(row({ course: merge("refused") }))).toBe("refused");
    expect(waitOn(row({ course: merge("pending"), openPulls }))).toBe("pull");
    expect(waitOn(row({ openPulls }))).toBe("pull");
    expect(waitOn(row({ openPulls, backgroundTasks: 1 }))).toBeUndefined();
    const release: Course = {
      steps: [{ id: "release", state: "failed", round: 1 }],
    };
    expect(waitOn(row({ course: release }))).toBe("release");
  });

  // Done on GitHub by hand or by another session: the course cannot see it.
  it("does not wait on a refused merge or failed release GitHub went past", () => {
    const at = (
      id: "merge" | "release",
      state: CourseState,
      ship: boolean,
    ) => ({
      steps: [{ id, state, round: 1 }],
      ...(ship && { ship: true }),
    });
    for (const ship of [false, true]) {
      const merge = at("merge", "refused", ship);
      const release = at("release", "failed", ship);
      expect(
        waitOn(row({ course: merge, overtaken: { merge: true } })),
      ).toBeUndefined();
      expect(
        waitOn(row({ course: release, overtaken: { release: true } })),
      ).toBeUndefined();
      expect(waitOn(row({ course: merge, overtaken: { release: true } }))).toBe(
        "refused",
      );
      expect(waitOn(row({ course: release, overtaken: { merge: true } }))).toBe(
        "release",
      );
    }
  });

  // What finished sessions left behind that Needs you showed for good: a step
  // no agent closed. Each is through by its own report.
  it("leaves finished sessions with a step still open alone", () => {
    const steps = (...s: [CourseStepId, CourseState][]): Course => ({
      steps: s.map(([id, state]) => ({ id, state, round: 1 })),
    });
    for (const course of [
      // Released and deployed, the deploy done elsewhere.
      steps(["merge", "done"], ["release", "done"], ["deploy", "pending"]),
      // Merged, a release nobody wants.
      steps(["merge", "done"], ["release", "pending"]),
      // Answered without building anything.
      steps(["plan", "pending"], ["units", "pending"], ["merge", "pending"]),
      // Pushed again after the review, merged on GitHub.
      steps(["code_review", "stale"], ["gate", "stale"], ["merge", "pending"]),
      steps(["mock", "done"], ["mock_review", "running"], ["plan", "pending"]),
    ]) {
      const r = row({ course });
      expect(now(r.session, [])?.mode).toBe("rest");
      expect(waitOn(r)).toBeUndefined();
      expect(rowStatus(r)).toBe("done");
      expect(rowSection(r)).toBe("idle");
    }
  });
});
