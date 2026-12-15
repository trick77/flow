import { describe, expect, it } from "vitest";

import type { Course, CourseWork, SessionSummary } from "../api/types.gen";
import type { Row } from "./group";
import { lineTwo, workOf } from "./lineTwo";

const at = "2026-12-13T10:00:00Z";

const s = (over: Partial<SessionSummary> = {}): SessionSummary => ({
  id: "s",
  projectId: "p",
  title: "t",
  titlePending: false,
  provider: "claude",
  model: "m",
  mode: "auto",
  status: "idle",
  unseen: false,
  repos: ["a"],
  branch: "flow/b",
  backgroundTasks: 0,
  lastActivityAt: at,
  createdAt: at,
  ...over,
});

const row = (
  over: Partial<SessionSummary> = {},
  children: SessionSummary[] = [],
): Row => ({ session: s(over), children });

const course: Course = {
  steps: [{ id: "units", state: "running", round: 1 }],
};
const kid = s({ id: "k", parentId: "s", status: "working" });

describe("lineTwo", () => {
  it("names what a waiting session waits for", () => {
    expect(
      lineTwo(row({ status: "question", waitingFor: "go on?" }), false),
    ).toEqual({ kind: "waiting", status: "question", text: "go on?" });
    expect(
      lineTwo(row({ status: "approval", waitingFor: "Bash: ls" }), false),
    ).toEqual({ kind: "waiting", status: "approval", text: "Bash: ls" });
  });

  it("still leads with the wait when its text is not known", () => {
    expect(lineTwo(row({ status: "plan" }), false)).toEqual({
      kind: "waiting",
      status: "plan",
      text: undefined,
    });
  });

  it("leads a build like any session: its turn, a busy child, its work", () => {
    const build: Course = {
      ...course,
      work: [{ repo: "o/a", ahead: 1, pushed: true }],
      pull: { number: 9 },
    };
    expect(lineTwo(row({ course: build }), false)).toEqual({
      kind: "work",
      work: { state: "pullOpen", pull: 9 },
      where: "o/a",
      more: 0,
    });
    expect(
      lineTwo(
        row({
          course: build,
          status: "working",
          turnStartedAt: at,
          doing: "Writing tests",
        }),
        false,
      ),
    ).toEqual({
      kind: "live",
      turnStartedAt: at,
      doing: "Writing tests",
      queued: 0,
      bg: 0,
    });
    expect(lineTwo(row({ course: build }, [kid]), false)).toEqual({
      kind: "busy",
      child: kid,
      more: 0,
    });
  });

  it("shows a spec's plan facts once approved, never its course", () => {
    expect(lineTwo(row({ course, kind: "spec" }), false).kind).toBe("none");
    const r = row({ course, kind: "spec", specApprovedAt: at, builtBy: "b" });
    expect(lineTwo(r, false)).toEqual({
      kind: "spec",
      spec: r.session,
      superseded: false,
    });
    expect(lineTwo({ ...r, superseded: true }, false)).toEqual({
      kind: "spec",
      spec: r.session,
      superseded: true,
    });
  });

  it("names the running child only while folded", () => {
    expect(lineTwo(row({}, [kid]), false)).toEqual({
      kind: "busy",
      child: kid,
      more: 0,
    });
    expect(lineTwo(row({}, [kid]), true).kind).toBe("none");
  });

  it("names an open revision that ended unseen only while folded", () => {
    const rev = s({
      id: "v",
      kind: "spec",
      revisionOf: "s",
      status: "failed",
      unseen: true,
    });
    expect(lineTwo(row({}, [rev]), false)).toEqual({
      kind: "busy",
      child: rev,
      more: 0,
    });
    expect(lineTwo(row({}, [rev]), true).kind).toBe("none");
    expect(lineTwo(row({}, [{ ...rev, unseen: false }]), false).kind).toBe(
      "none",
    );
  });

  it("shows a working turn, what is queued and background tasks", () => {
    expect(
      lineTwo(
        row({
          status: "working",
          turnStartedAt: at,
          queued: 2,
          backgroundTasks: 1,
        }),
        false,
      ),
    ).toEqual({ kind: "live", turnStartedAt: at, queued: 2, bg: 1 });
  });

  it("carries what the running turn does, only while one runs", () => {
    expect(
      lineTwo(
        row({ status: "working", turnStartedAt: at, doing: "Fixing it" }),
        false,
      ),
    ).toEqual({
      kind: "live",
      turnStartedAt: at,
      doing: "Fixing it",
      queued: 0,
      bg: 0,
    });
    const r = lineTwo(
      row({ status: "idle", backgroundTasks: 1, doing: "Fixing it" }),
      false,
    );
    expect(r).toEqual({ kind: "live", queued: 0, bg: 1 });
  });

  it("keeps the turn time of a queued call: its turn runs on", () => {
    expect(
      lineTwo(row({ status: "queued", turnStartedAt: at }), false),
    ).toEqual({ kind: "live", turnStartedAt: at, queued: 0, bg: 0 });
  });

  it("counts background tasks of an idle session as live, with no turn time", () => {
    expect(
      lineTwo(
        row({ status: "done", backgroundTasks: 2, turnStartedAt: at }),
        false,
      ),
    ).toEqual({ kind: "live", turnStartedAt: undefined, queued: 0, bg: 2 });
  });

  it("never shows the recap or the branch", () => {
    const r = lineTwo(
      row({ recap: "Raised the timeout. PR #241 open." }),
      false,
    );
    expect(r).toEqual({ kind: "none" });
  });

  it("shows where the work stands, the repository that tells most", () => {
    const course: Course = {
      steps: [
        { id: "merge", state: "pending", round: 1, repo: "o/a" },
        { id: "merge", state: "pending", round: 1, repo: "o/b" },
      ],
      pulls: [{ number: 7, repo: "o/a" }],
      ship: true,
      work: [
        { repo: "o/a", ahead: 2, pushed: true },
        {
          repo: "o/b",
          ahead: 1,
          pushed: false,
          gateFailed: true,
          gateStep: "go test",
        },
        { repo: "o/c", ahead: 0, pushed: false },
      ],
    };
    expect(lineTwo(row({ repos: ["a", "b", "c"], course }), false)).toEqual({
      kind: "work",
      work: { state: "gateFailed", step: "go test" },
      where: "o/b",
      more: 1,
    });
  });

  it("leads with the deploy, a failed one above a red gate", () => {
    const work = [{ repo: "o/a", ahead: 1, pushed: true, gateFailed: true }];
    const deploy = { state: "done" as const, version: "0.1.2", at };
    const ship = (d: Course["deploy"]): Course => ({
      steps: [],
      ship: true,
      work,
      deploy: d,
    });
    expect(lineTwo(row({ course: ship(deploy) }), false)).toMatchObject({
      work: { state: "gateFailed" },
    });
    expect(
      lineTwo(
        row({ course: ship({ ...deploy, state: "failed", target: "p/s" }) }),
        false,
      ),
    ).toEqual({
      kind: "work",
      work: { state: "deployFailed", version: "0.1.2" },
      where: "p/s",
      more: 0,
    });
    const green = {
      ...ship(deploy),
      work: [{ ...work[0], gateFailed: false }],
    };
    expect(lineTwo(row({ course: green }), false)).toMatchObject({
      work: { state: "deployed", version: "0.1.2" },
    });
  });

  it("shows nothing of a course before git is read", () => {
    expect(
      lineTwo(row({ course: { steps: [], ship: true } }), false).kind,
    ).toBe("none");
  });

  it("says no repository when nothing else is there", () => {
    expect(lineTwo(row({ repos: [], branch: "" }), false)).toEqual({
      kind: "noRepo",
    });
  });

  it("takes the first source in order when several apply", () => {
    const all = {
      course,
      specId: "sp",
      turnStartedAt: at,
      recap: "Did it.",
    };
    expect(
      lineTwo(
        row({ ...all, status: "question", waitingFor: "x?" }, [kid]),
        false,
      ).kind,
    ).toBe("waiting");
    expect(lineTwo(row({ ...all, status: "working" }, [kid]), false).kind).toBe(
      "busy",
    );
    const noCourse = { ...all, course: undefined, status: "working" as const };
    expect(lineTwo(row(noCourse, [kid]), false).kind).toBe("busy");
    expect(lineTwo(row(noCourse), false).kind).toBe("live");
    const ship: Course = {
      steps: [],
      ship: true,
      work: [{ repo: "o/a", ahead: 1, pushed: false }],
    };
    expect(lineTwo(row({ recap: "Did it.", course: ship }), false).kind).toBe(
      "work",
    );
  });
});

describe("workOf", () => {
  const w = (over: Partial<CourseWork> = {}): CourseWork => ({
    repo: "o/a",
    ahead: 0,
    pushed: false,
    ...over,
  });
  const c = (
    merge: "pending" | "done",
    release: "pending" | "done" = "pending",
    over: Partial<Course> = {},
  ): Course => ({
    steps: [
      { id: "merge", state: merge, round: 1 },
      { id: "release", state: release, round: 1 },
    ],
    ship: true,
    ...over,
  });
  it("ranks a red gate, the release, the merge, the pull request, then commits", () => {
    const pull = { number: 3 };
    expect(
      workOf(c("done", "done", { pull }), w({ gateFailed: true })),
    ).toEqual({ state: "gateFailed", step: undefined });
    expect(
      workOf(
        c("done", "done", { release: { at, version: "1.2.0" } }),
        w({ ahead: 2 }),
      ),
    ).toEqual({ state: "released", version: "1.2.0" });
    expect(workOf(c("done", "done"), w())).toEqual({
      state: "released",
      version: undefined,
    });
    expect(workOf(c("done", "pending", { pull }), w({ ahead: 2 }))).toEqual({
      state: "merged",
      pull: 3,
    });
    expect(workOf(c("done"), w())).toEqual({
      state: "merged",
      pull: undefined,
    });
    expect(workOf(c("pending", "pending", { pull }), w({ ahead: 2 }))).toEqual({
      state: "pullUnpushed",
      pull: 3,
    });
    expect(
      workOf(c("pending", "pending", { pull }), w({ ahead: 2, pushed: true })),
    ).toEqual({ state: "pullOpen", pull: 3 });
    expect(workOf(c("pending"), w({ ahead: 2 }))).toEqual({
      state: "unpushed",
      ahead: 2,
    });
    expect(workOf(c("pending"), w({ ahead: 2, pushed: true }))).toEqual({
      state: "pushed",
      ahead: 2,
    });
    expect(workOf(c("pending"), w())).toEqual({ state: "clean" });
  });

  it("gives a single-repository cycle's steps to its repository only", () => {
    const course: Course = {
      ...c("done", "pending", { pull: { number: 7 } }),
      work: [w({ repo: "o/a" }), w({ repo: "o/b", ahead: 3 })],
    };
    expect(workOf(course, course.work![0])).toEqual({
      state: "merged",
      pull: 7,
    });
    expect(workOf(course, course.work![1])).toEqual({
      state: "unpushed",
      ahead: 3,
    });
  });

  it("reads each repository's own steps and pull request", () => {
    const course: Course = {
      steps: [
        { id: "merge", state: "done", round: 1, repo: "o/a", pr: 4 },
        { id: "merge", state: "pending", round: 1, repo: "o/b" },
      ],
      pulls: [
        { number: 4, repo: "o/a" },
        { number: 5, repo: "o/b" },
      ],
      ship: true,
    };
    expect(workOf(course, w())).toEqual({ state: "merged", pull: 4 });
    expect(workOf(course, w({ repo: "o/b", ahead: 1, pushed: true }))).toEqual({
      state: "pullOpen",
      pull: 5,
    });
  });
});
