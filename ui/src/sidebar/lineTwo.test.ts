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

  describe("a steered course", () => {
    const unit = (id: string, state: "running" | "done") => ({
      id,
      step: "units" as const,
      state,
      at,
    });
    const build: Course = {
      steps: [
        { id: "units", state: "running", round: 1 },
        { id: "code_review", state: "pending", round: 1 },
        { id: "gate", state: "pending", round: 1 },
        { id: "merge", state: "pending", round: 1 },
      ],
      units: [unit("u1", "done"), unit("u2", "running")],
      work: [{ repo: "o/a", ahead: 1, pushed: true }],
      pull: { number: 9 },
    };
    const working = {
      course: build,
      status: "working" as const,
      turnStartedAt: at,
      doing: "Writing tests",
    };

    it("names station and step with its units, above its turn, a busy child and its work", () => {
      const line = {
        kind: "station",
        line: {
          station: "workshop",
          step: "units",
          say: "step",
          units: { done: 1, total: 2 },
        },
      };
      expect(lineTwo(row(working), false)).toEqual(line);
      expect(lineTwo(row(working, [kid]), false)).toEqual(line);
      expect(lineTwo(row({ ...working, backgroundTasks: 1 }), false)).toEqual(
        line,
      );
    });

    it("names a step without units by its name alone", () => {
      const review: Course = {
        ...build,
        steps: [
          { id: "units", state: "done", round: 1 },
          { id: "code_review", state: "running", round: 1 },
        ],
      };
      expect(lineTwo(row({ ...working, course: review }), false)).toEqual({
        kind: "station",
        line: { station: "inspection", step: "code_review", say: "step" },
      });
    });

    it("says how far the owner's word goes while the session works", () => {
      const shipping: Course = {
        ...build,
        steps: [
          { id: "units", state: "done", round: 1 },
          { id: "gate", state: "done", round: 1 },
          { id: "merge", state: "pending", round: 1 },
          { id: "release", state: "pending", round: 1 },
        ],
        go: { through: "deploy" },
      };
      expect(lineTwo(row({ ...working, course: shipping }), false)).toEqual({
        kind: "station",
        line: {
          station: "shipping",
          step: "merge",
          say: "step",
          through: "deploy",
        },
      });
      // At rest nothing carries the word on: the step alone.
      expect(lineTwo(row({ course: shipping }), false)).toEqual({
        kind: "station",
        line: { station: "shipping", step: "merge", say: "step" },
      });
    });

    it("names the step at rest, says a merge with its pull request open as a wait", () => {
      expect(lineTwo(row({ course: build }), false)).toEqual({
        kind: "station",
        line: {
          station: "workshop",
          step: "units",
          say: "step",
          units: { done: 1, total: 2 },
        },
      });
      const merge: Course = {
        ...build,
        steps: [
          { id: "units", state: "done", round: 1 },
          { id: "code_review", state: "done", round: 1 },
          { id: "gate", state: "done", round: 1 },
          { id: "merge", state: "pending", round: 1 },
        ],
        pull: { number: 372 },
      };
      expect(lineTwo(row({ course: merge }), false)).toEqual({
        kind: "station",
        line: { station: "shipping", step: "merge", say: "step" },
      });
      const openPulls = [{ repo: "o/a", number: 372 }];
      const pulled = row({ course: merge, status: "done", openPulls });
      expect(lineTwo(pulled, false)).toEqual({
        kind: "waiting",
        status: "pull",
        pull: 372,
        then: [],
      });
      // One word can take on the release and the deploy too.
      const far: Course = {
        ...merge,
        steps: [...merge.steps, { id: "release", state: "pending", round: 1 }],
        deployable: true,
      };
      expect(
        lineTwo(row({ course: far, status: "done", openPulls }), false),
      ).toMatchObject({ pull: 372, then: ["release", "deploy"] });
      // Not for the pull request of an earlier cycle.
      expect(
        lineTwo(
          row({
            course: far,
            status: "done",
            openPulls: [{ repo: "o/a", number: 9 }],
          }),
          false,
        ),
      ).toMatchObject({ pull: 9, then: [] });
      // A reply that asks may ask about anything: not its step.
      const asking = row({ course: merge, status: "done", asksOwner: true });
      expect(lineTwo(asking, false)).toEqual({
        kind: "waiting",
        status: "reply",
      });
      // A unit that asks: the course waits on the owner at its step.
      const asks = s({ id: "k", parentId: "s", status: "question" });
      expect(lineTwo(row(working, [asks]), false)).toMatchObject({
        kind: "waiting",
        status: "course",
      });
    });

    it("says a refused, missing or stale step by its stamp", () => {
      const refused: Course = {
        ...build,
        steps: [
          { id: "units", state: "done", round: 1 },
          { id: "code_review", state: "missing", round: 1 },
          { id: "gate", state: "stale", round: 1 },
          { id: "merge", state: "refused", round: 1 },
        ],
      };
      expect(lineTwo(row({ course: refused }), false)).toEqual({
        kind: "waiting",
        status: "course",
        line: { station: "shipping", step: "merge", say: "refused" },
      });
      const missing: Course = {
        ...refused,
        steps: refused.steps.slice(0, 3),
      };
      expect(lineTwo(row({ course: missing }), false)).toEqual({
        kind: "station",
        line: { station: "inspection", step: "code_review", say: "missing" },
      });
      const stale: Course = {
        ...refused,
        steps: [
          { id: "units", state: "done", round: 1 },
          { id: "code_review", state: "done", round: 1 },
          { id: "gate", state: "stale", round: 1 },
          { id: "merge", state: "pending", round: 1 },
        ],
      };
      // The gate is inspected: its stale stamp holds the course at
      // Inspection, not at the merge waiting behind it.
      expect(lineTwo(row({ course: stale }), false)).toEqual({
        kind: "station",
        line: { station: "inspection", step: "gate", say: "stale" },
      });
    });

    it("says Inspection again where a fix after the review left the gate to pass", () => {
      const steps = (gate: "pending" | "running" | "done") => [
        { id: "units" as const, state: "done" as const, round: 1 },
        { id: "code_review" as const, state: "done" as const, round: 1 },
        { id: "fixes" as const, state: "done" as const, round: 1 },
        { id: "gate" as const, state: gate, round: 1 },
        { id: "merge" as const, state: "pending" as const, round: 1 },
      ];
      const fixes = [
        { id: "f1", step: "fixes" as const, state: "done" as const, at },
      ];
      // Nothing pushed yet.
      expect(
        lineTwo(
          row({ course: { steps: steps("pending"), units: fixes } }),
          false,
        ),
      ).toEqual({
        kind: "station",
        line: { station: "inspection", step: "gate", say: "step" },
      });
      // The push runs the gate.
      expect(
        lineTwo(
          row({
            status: "working",
            turnStartedAt: at,
            course: { steps: steps("running"), units: fixes },
          }),
          false,
        ),
      ).toEqual({
        kind: "station",
        line: { station: "inspection", step: "gate", say: "step" },
      });
      // Passed: Shipping, the merge comes next.
      expect(
        lineTwo(row({ course: { steps: steps("done"), units: fixes } }), false),
      ).toEqual({
        kind: "station",
        line: { station: "shipping", step: "merge", say: "step" },
      });
    });

    it("says Inspection at one repository's stale gate beside another's merge", () => {
      const F = "o/flow";
      const S = "o/ship";
      const course: Course = {
        steps: [
          { id: "units", state: "done", round: 1 },
          { id: "code_review", state: "done", round: 1 },
          { id: "gate", state: "done", round: 1, repo: F },
          { id: "merge", state: "pending", round: 1, repo: F },
          { id: "gate", state: "stale", round: 1, repo: S },
          { id: "merge", state: "pending", round: 1, repo: S },
        ],
      };
      expect(lineTwo(row({ repos: ["flow", "ship"], course }), false)).toEqual({
        kind: "station",
        line: { station: "inspection", step: "gate", say: "stale" },
      });
    });

    it("keeps the words of a question, an approval and a plan", () => {
      const plan: Course = {
        steps: [
          { id: "plan", state: "running", round: 1 },
          { id: "units", state: "pending", round: 1 },
        ],
      };
      expect(
        lineTwo(
          row({ course: plan, status: "question", waitingFor: "x?" }),
          false,
        ),
      ).toEqual({ kind: "waiting", status: "question", text: "x?" });
      expect(
        lineTwo(row({ course: plan, status: "plan", waitingFor: "p" }), false),
      ).toEqual({ kind: "waiting", status: "plan", text: "p" });
      expect(
        lineTwo(row({ course: build, status: "plan", waitingFor: "p" }), false),
      ).toEqual({ kind: "waiting", status: "plan", text: "p" });
    });

    it("says no plan waits before one is proposed", () => {
      const talked: Course = {
        steps: [
          { id: "plan", state: "pending", round: 1 },
          { id: "plan_check", state: "pending", round: 1 },
        ],
      };
      expect(
        lineTwo(row({ course: talked, kind: "spec", status: "done" }), false),
      ).toEqual({ kind: "none" });
      expect(lineTwo(row({ course: talked }), false)).toEqual({
        kind: "station",
        line: { station: "planning", step: "plan", say: "step" },
      });
    });

    it("names a mock to look at and a release next, says a failed release as a wait", () => {
      const mock: Course = {
        steps: [
          { id: "mock", state: "done", round: 1 },
          { id: "mock_review", state: "running", round: 1 },
          { id: "plan", state: "pending", round: 1 },
        ],
      };
      expect(lineTwo(row({ course: mock }, [kid]), false)).toEqual({
        kind: "station",
        line: { station: "planning", step: "mock_review", say: "step" },
      });
      const release: Course = {
        steps: [
          { id: "merge", state: "done", round: 1 },
          { id: "release", state: "pending", round: 1 },
        ],
      };
      expect(lineTwo(row({ course: release }), false)).toEqual({
        kind: "station",
        line: { station: "shipping", step: "release", say: "step" },
      });
      release.steps[1].state = "failed";
      expect(lineTwo(row({ course: release }), false)).toEqual({
        kind: "waiting",
        status: "course",
        line: { station: "shipping", step: "release", say: "failed" },
      });
    });

    it("says no wait nor station for a frozen spec's mock look", () => {
      const mock: Course = {
        steps: [
          { id: "mock", state: "done", round: 1 },
          { id: "mock_review", state: "running", round: 1 },
          { id: "plan", state: "done", round: 1 },
        ],
      };
      const spec = { course: mock, kind: "spec" as const };
      expect(lineTwo(row(spec), false)).toMatchObject({ kind: "station" });
      for (const frozen of [{ builtBy: "b" }, { revisionSentAt: at }])
        expect(lineTwo(row({ ...spec, ...frozen }), false)).toEqual({
          kind: "none",
        });
    });

    it("leaves the line to its work once all is through", () => {
      const through: Course = {
        steps: [
          { id: "units", state: "done", round: 1 },
          { id: "merge", state: "done", round: 1, pr: 9 },
        ],
        work: [{ repo: "o/a", ahead: 0, pushed: true }],
      };
      expect(lineTwo(row({ course: through }), false)).toEqual({
        kind: "work",
        work: { state: "merged", pull: 9 },
        where: "o/a",
        more: 0,
      });
    });
  });

  it("names an open spec's station, shows its plan facts once approved", () => {
    expect(lineTwo(row({ course, kind: "spec" }), false)).toMatchObject({
      kind: "station",
    });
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

  it("names an open pull request nothing steers as the merge that waits, a red gate first", () => {
    const open = {
      status: "done" as const,
      openPulls: [{ repo: "o/a", number: 5 }],
    };
    const waits = { kind: "waiting", status: "pull", pull: 5, then: [] };
    expect(lineTwo(row(open), false)).toEqual(waits);
    const ship = (work: Partial<CourseWork>): Course => ({
      steps: [{ id: "merge", state: "pending", round: 1 }],
      pull: { number: 5 },
      ship: true,
      work: [{ repo: "o/a", ahead: 1, pushed: true, ...work }],
    });
    expect(lineTwo(row({ ...open, course: ship({}) }), false)).toEqual(waits);
    expect(
      lineTwo(row({ ...open, course: ship({ gateFailed: true }) }), false),
    ).toMatchObject({ kind: "work", work: { state: "gateFailed" } });
    expect(
      lineTwo(row({ ...open, course: ship({ pushed: false }) }), false),
    ).toMatchObject({ kind: "work", work: { state: "pullUnpushed" } });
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
      kind: "ended",
      child: rev,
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
      "station",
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
