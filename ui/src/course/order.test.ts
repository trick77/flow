import type {
  Course,
  CourseSpan,
  CourseStep,
  SessionSummary,
} from "../api/types.gen";
import { STATIONS, stationOf } from "./model";
import { orderOf, slipOf, type Order, type Slip, type SlipRow } from "./order";

const step = (
  id: CourseStep["id"],
  state: CourseStep["state"],
  more: Partial<CourseStep> = {},
): CourseStep => ({ id, state, round: 1, ...more });

const span = (s: CourseStep["id"], seq: number, repo?: string): CourseSpan => ({
  step: s,
  seq,
  at: "2026-12-15T07:00:00Z",
  end: "2026-12-15T07:01:00Z",
  ...(repo && { repo }),
});

const ses = (
  over: Partial<SessionSummary> & { id: string },
): SessionSummary => ({
  projectId: "p",
  title: over.id,
  titlePending: false,
  provider: "claude",
  model: "m",
  mode: "auto",
  status: "idle",
  unseen: false,
  repos: ["flow"],
  branch: "b",
  backgroundTasks: 0,
  lastActivityAt: "2026-12-15T08:00:00Z",
  createdAt: "2026-12-15T06:00:00Z",
  ...over,
});

const IDLE = { started: [] };

// The spec's planning: two mock rounds, the plan v3 approved, checked.
const specCourse = (plan: CourseStep["state"] = "done"): Course => ({
  steps: [
    step("mock", "done", { at: "2026-12-15T07:02:00Z" }),
    step("mock_review", "done", { at: "2026-12-15T07:10:00Z" }),
    step("plan", plan, {
      version: 3,
      ...(plan === "done" && { at: "2026-12-15T07:31:00Z" }),
    }),
    step("plan_check", "done", { at: "2026-12-15T07:26:00Z", read: 3 }),
  ],
  spans: [
    span("mock", 1),
    span("mock", 5),
    span("mock_review", 8),
    span("plan", 10),
    span("plan_check", 12),
  ],
  mocks: [
    { round: 1, file: "a.html" },
    { round: 2, file: "a.html" },
  ],
});

// The build: from spec v3, one unit session done, one running, a subagent
// unit beside them.
const buildCourse = (): Course => ({
  steps: [
    step("spec", "done", {
      at: "2026-12-15T07:31:00Z",
      spec: { sessionId: "spec", title: "Target", version: 3 },
    }),
    step("plan", "none"),
    step("units", "running", { at: "2026-12-15T07:44:00Z" }),
    step("code_review", "pending"),
    step("fixes", "pending"),
    step("gate", "pending"),
    step("merge", "pending"),
    step("release", "pending"),
    step("deploy", "pending"),
  ],
  spans: [span("units", 20)],
  units: [
    { id: "u1", step: "units", state: "done", session: true, at: "x" },
    {
      id: "u2",
      step: "units",
      state: "running",
      session: true,
      title: "U2: Deploy step reads the target",
      at: "x",
    },
    { id: "toolu_3", step: "units", state: "running", at: "x" },
  ],
});

const spec = ses({
  id: "spec",
  kind: "spec",
  builtBy: "build",
  course: specCourse(),
});
const build = ses({
  id: "build",
  role: "orchestrator",
  specId: "spec",
  status: "working",
  course: buildCourse(),
});
const u1 = ses({ id: "u1", parentId: "build" });
const u2 = ses({ id: "u2", parentId: "build" });
const check = ses({
  id: "check",
  parentId: "spec",
  reviewRole: "plan-reviewer",
});
const review = ses({ id: "review", parentId: "build", reviewRole: "reviewer" });
const stray = ses({ id: "stray", parentId: "build" });
const all = [spec, build, u1, u2, check, review, stray];

const rowsOf = (s: Slip) => s.stations.flatMap((st) => st.rows);
const ids = (s: Slip) => rowsOf(s).map((r) => r.id);
const rowOf = (s: Slip, id: CourseStep["id"], repo?: string) =>
  rowsOf(s).find((r) => r.id === id && r.repo === repo);
const stationsOf = (s: Slip) => s.stations.map((st) => st.station);

// A lone orchestrated session with this course.
const alone = (c: Course, over: Partial<SessionSummary> = {}): Order =>
  orderOf(ses({ id: "lone", course: c, ...over }), [])!;

describe("stationOf", () => {
  it("puts every step on one of the four stations, fixes in the workshop, the gate at inspection", () => {
    expect(STATIONS).toEqual([
      "planning",
      "workshop",
      "inspection",
      "shipping",
    ]);
    expect(stationOf("plan_check")).toBe("planning");
    expect(stationOf("fixes")).toBe("workshop");
    expect(stationOf("code_review")).toBe("inspection");
    expect(stationOf("gate")).toBe("inspection");
    // Shipping holds what the owner's go carries, and only that.
    expect(stationOf("merge")).toBe("shipping");
    expect(stationOf("release")).toBe("shipping");
    expect(stationOf("deploy")).toBe("shipping");
  });
});

describe("orderOf", () => {
  it("has no order without a course", () => {
    const plain = ses({ id: "plain" });
    expect(orderOf(plain, [plain])).toBeUndefined();
    const kid = ses({ id: "kid", parentId: "plain" });
    expect(orderOf(kid, [plain, kid])).toBeUndefined();
    // The parent not listed.
    expect(orderOf(kid, [kid])).toBeUndefined();
  });

  it("leads a build with the planning of the spec its spec step names", () => {
    const o = orderOf(build, all)!;
    expect(o).toMatchObject({ lead: { id: "build" }, member: "lead" });
    expect(o.here).toBeUndefined();
    expect(o.planning?.session.id).toBe("spec");
    expect(o.planning?.steps.map((s) => s.id)).toEqual([
      "mock",
      "mock_review",
      "plan",
      "plan_check",
    ]);
  });

  it("reads the spec from the spec step, not specId: an approved revision replaces it", () => {
    const rev = ses({
      id: "rev",
      kind: "spec",
      revisionOf: "build",
      revisionSentAt: "2026-12-15T09:00:00Z",
      course: specCourse(),
    });
    const c = buildCourse();
    c.steps[0] = step("spec", "done", {
      spec: { sessionId: "rev", title: "Target", version: 4 },
    });
    const b = { ...build, course: c };
    expect(orderOf(b, [spec, b, rev])?.planning?.session.id).toBe("rev");
    // The sent revision is frozen like a built spec: its order is the build's.
    expect(orderOf(rev, [spec, b, rev])).toMatchObject({
      lead: { id: "build" },
      member: "spec",
      here: { station: "planning" },
    });
  });

  it("places a unit session at its unit, by the id the course gives it", () => {
    expect(orderOf(u2, all)).toMatchObject({
      lead: { id: "build" },
      member: "child",
      here: {
        station: "workshop",
        step: "units",
        unit: {
          id: "u2",
          code: "U2",
          n: 2,
          title: "Deploy step reads the target",
        },
      },
    });
    // A title without a code: the table's number.
    expect(orderOf(u1, all)?.here?.unit).toEqual({ id: "u1", n: 1 });
  });

  it("places a fix unit session at fixes", () => {
    const c = buildCourse();
    c.units = [
      ...c.units!,
      { id: "f1", step: "fixes", state: "running", session: true, at: "x" },
    ];
    const b = { ...build, course: c };
    const f1 = ses({ id: "f1", parentId: "build" });
    expect(orderOf(f1, [spec, b, f1])?.here).toEqual({
      station: "workshop",
      step: "fixes",
      unit: { id: "f1", n: 1 },
    });
  });

  it("leads a plan check the spec started with the spec's build", () => {
    expect(orderOf(check, all)).toMatchObject({
      lead: { id: "build" },
      member: "child",
      here: { station: "planning", step: "plan_check" },
    });
  });

  it("places a reviewer at the inspection", () => {
    expect(orderOf(review, all)).toMatchObject({
      lead: { id: "build" },
      here: { station: "inspection", step: "code_review" },
    });
  });

  it("keeps a child the course does not place read-only, unmarked", () => {
    const o = orderOf(stray, all)!;
    expect(o.member).toBe("child");
    expect(o.here).toBeUndefined();
  });

  it("shows a built spec the build's order, marked at Planning", () => {
    const o = orderOf(spec, all)!;
    expect(o).toMatchObject({
      lead: { id: "build" },
      member: "spec",
      here: { station: "planning" },
    });
    expect(o.course).toBe(build.course);
  });

  it("leads an unbuilt spec with itself", () => {
    const s = ses({ id: "s", kind: "spec", course: specCourse("running") });
    expect(orderOf(s, [s])).toMatchObject({
      lead: { id: "s" },
      member: "lead",
    });
    // Built by a session not listed: its own course still.
    const b = { ...s, builtBy: "gone" };
    expect(orderOf(b, [b])?.lead.id).toBe("s");
  });

  it("keeps a spec built simply on its own course: the build only ships", () => {
    const simple = ses({
      id: "build",
      specId: "spec",
      course: {
        ship: true,
        steps: [
          step("gate", "done"),
          step("merge", "pending"),
          step("release", "pending"),
        ],
      },
    });
    const list = [spec, simple, check];
    const o = orderOf(spec, list)!;
    expect(o).toMatchObject({ lead: { id: "spec" }, member: "lead" });
    expect(o.course).toBe(spec.course);
    expect(o.here).toBeUndefined();
    // Its plan rows on its own slip, no empty stations to come.
    expect(stationsOf(slipOf(o, IDLE))).toEqual(["planning"]);
    expect(ids(slipOf(o, IDLE))).toEqual([
      "mock",
      "mock_review",
      "plan",
      "plan_check",
    ]);
    // Its plan check stays on it.
    expect(orderOf(check, list)).toMatchObject({
      lead: { id: "spec" },
      member: "child",
      here: { station: "planning", step: "plan_check" },
    });
  });

  it("marks a subagent unit revealed in the lead's page", () => {
    expect(orderOf(build, all, "toolu_3")?.here).toEqual({
      station: "workshop",
      step: "units",
      unit: { id: "toolu_3", n: 3 },
      shown: true,
    });
    expect(orderOf(build, all, "nope")?.here).toBeUndefined();
  });
});

describe("slipOf", () => {
  it("fills a build's Planning with the spec's steps, from the spec session", () => {
    const s = slipOf(orderOf(build, all)!, { status: "working", started: [] });
    expect(stationsOf(s)).toEqual(STATIONS);
    expect(s.stations[0].rows).toEqual([
      {
        id: "mock",
        stamp: "done",
        at: "2026-12-15T07:02:00Z",
        passes: 2,
        from: "spec",
      },
      {
        id: "mock_review",
        stamp: "done",
        at: "2026-12-15T07:10:00Z",
        passes: 1,
        from: "spec",
      },
      {
        id: "plan",
        stamp: "done",
        at: "2026-12-15T07:31:00Z",
        passes: 1,
        version: 3,
        from: "spec",
      },
      {
        id: "plan_check",
        stamp: "done",
        at: "2026-12-15T07:26:00Z",
        passes: 1,
        from: "spec",
      },
    ]);
    expect(s.stations[0].stamp).toBe("done");
    // No fixes before a fix run began; the plan of no round drops out.
    expect(ids(s)).toEqual([
      "mock",
      "mock_review",
      "plan",
      "plan_check",
      "units",
      "code_review",
      "gate",
      "merge",
      "release",
      "deploy",
    ]);
    // The gate is inspected after the review, as the course orders them;
    // Shipping holds what the owner's go carries.
    expect(s.stations.map((st) => st.rows.map((r) => r.id)).slice(2)).toEqual([
      ["code_review", "gate"],
      ["merge", "release", "deploy"],
    ]);
    expect(s.at).toEqual({ station: "workshop", row: rowOf(s, "units") });
    expect(s.stations[1]).toMatchObject({ stamp: "running", current: true });
  });

  it("counts a units or fixes row's runs done of all, as the sidebar does", () => {
    const s = slipOf(orderOf(build, all)!, IDLE);
    expect(rowOf(s, "units")?.units).toEqual({ done: 1, total: 3 });
    const c = buildCourse();
    c.steps = c.steps.map((x) =>
      x.id === "fixes" ? { ...x, state: "running" } : x,
    );
    c.units = [
      ...c.units!,
      { id: "f1", step: "fixes", state: "running", at: "x" },
    ];
    const f = slipOf(alone(c), IDLE);
    expect(rowOf(f, "fixes")?.units).toEqual({ done: 0, total: 1 });
    // No runs, no count: a step not begun, or one that runs none.
    expect(rowOf(f, "code_review")?.units).toBeUndefined();
    const none = slipOf(alone({ steps: [step("units", "running")] }), IDLE);
    expect(rowOf(none, "units")?.units).toBeUndefined();
  });

  it("draws the spec's planning the same in the spec and in the build", () => {
    const own = slipOf(
      orderOf(ses({ id: "spec", kind: "spec", course: specCourse() }), [])!,
      IDLE,
    );
    const strip = (rows: SlipRow[]) => rows.map(({ from: _from, ...r }) => r);
    expect(strip(slipOf(orderOf(build, all)!, IDLE).stations[0].rows)).toEqual(
      own.stations[0].rows,
    );
  });

  it("shows the build's own spec step when the spec is not listed", () => {
    const o = orderOf(build, [build])!;
    expect(o.planning).toBeUndefined();
    expect(slipOf(o, IDLE).stations[0].rows).toEqual([
      {
        id: "spec",
        stamp: "done",
        at: "2026-12-15T07:31:00Z",
        passes: 1,
        version: 3,
        from: "spec",
      },
    ]);
  });

  it("marks the row a child works at, and a built spec's station", () => {
    const unit = slipOf(orderOf(u2, all)!, IDLE);
    expect(rowOf(unit, "units")?.here).toBe(true);
    expect(unit.stations.find((st) => st.here)?.station).toBe("workshop");
    expect(rowOf(slipOf(orderOf(check, all)!, IDLE), "plan_check")?.here).toBe(
      true,
    );
    expect(
      rowOf(slipOf(orderOf(review, all)!, IDLE), "code_review")?.here,
    ).toBe(true);
    const built = slipOf(orderOf(spec, all)!, IDLE);
    expect(built.stations[0].here).toBe(true);
    expect(rowsOf(built).some((r) => r.here)).toBe(false);
    expect(rowsOf(slipOf(orderOf(stray, all)!, IDLE)).some((r) => r.here)).toBe(
      false,
    );
    const shown = slipOf(orderOf(build, all, "toolu_3")!, IDLE);
    expect(rowOf(shown, "units")?.here).toBe(true);
  });

  it("shows an unbuilt spec the stations to come empty, waiting on you at the plan", () => {
    const s = ses({
      id: "s",
      kind: "spec",
      status: "plan",
      course: specCourse("running"),
    });
    const slip = slipOf(orderOf(s, [s])!, IDLE);
    expect(stationsOf(slip)).toEqual(STATIONS);
    expect(slip.stations.slice(1).map((st) => [st.rows, st.stamp])).toEqual([
      [[], "pending"],
      [[], "pending"],
      [[], "pending"],
    ]);
    expect(rowOf(slip, "plan")).toMatchObject({ stamp: "you", version: 3 });
    expect(rowOf(slip, "plan")?.at).toBeUndefined();
    expect(slip.stations[0].stamp).toBe("you");
  });

  it("drops empty stations on a build", () => {
    const o = alone({
      steps: [step("units", "running"), step("merge", "pending")],
    });
    expect(stationsOf(slipOf(o, IDLE))).toEqual(["workshop", "shipping"]);
  });

  it("shows an owner's own session that ships only at Inspection and Shipping", () => {
    const o = alone({
      ship: true,
      steps: [
        step("gate", "done", { at: "2026-12-15T09:12:00Z" }),
        step("merge", "done", { at: "2026-12-15T09:14:00Z", pr: 371 }),
        step("release", "ci"),
      ],
    });
    const s = slipOf(o, IDLE);
    expect(o.planning).toBeUndefined();
    expect(stationsOf(s)).toEqual(["inspection", "shipping"]);
    expect(rowsOf(s).map((r) => r.stamp)).toEqual(["done", "done", "ci"]);
    expect(s.stations.map((st) => st.stamp)).toEqual(["done", "ci"]);
    // No gate (no pre-push hook): its station drops out, as an empty one does.
    const off = slipOf(
      alone({
        ship: true,
        steps: [step("gate", "off"), step("merge", "pending")],
      }),
      IDLE,
    );
    expect(stationsOf(off)).toEqual(["shipping"]);
  });

  it("stamps a failed gate and a release whose run failed as failed, the station's most urgent", () => {
    const o = alone({
      ship: true,
      steps: [
        step("gate", "failed", { commit: "7b8941c" }),
        step("merge", "done", { at: "2026-12-16T20:16:19Z", pr: 394 }),
        step("release", "failed", { at: "2026-12-16T20:26:10Z" }),
      ],
      spans: [span("release", 854)],
    });
    const s = slipOf(o, IDLE);
    expect(rowsOf(s).map((r) => r.stamp)).toEqual(["failed", "done", "failed"]);
    expect(s.stations.map((st) => st.stamp)).toEqual(["failed", "failed"]);
    // The failed release is where the course stands, behind its merge too.
    expect(s.at?.row.id).toBe("release");
  });

  it("lists gate, merge and release once per repository, in course order", () => {
    const F = "trick77/flow";
    const S = "trick77/ship";
    const o = alone({
      steps: [
        step("units", "done"),
        step("gate", "done", { repo: F }),
        step("merge", "done", { repo: F }),
        step("release", "pending", { repo: F }),
        step("gate", "done", { repo: S }),
        step("merge", "done", { repo: S }),
        step("release", "ci", { repo: S }),
      ],
      spans: [span("merge", 1, F), span("merge", 2, S), span("merge", 3, S)],
    });
    const s = slipOf(o, IDLE);
    expect(stationsOf(s)).toEqual(["workshop", "inspection", "shipping"]);
    // Each repository's gate at Inspection, its merge and release at
    // Shipping, each station in course order.
    const rows = (i: number) =>
      s.stations[i].rows.map((r) => [r.id, r.repo, r.passes]);
    expect(rows(1)).toEqual([
      ["gate", F, 1],
      ["gate", S, 1],
    ]);
    expect(rows(2)).toEqual([
      ["merge", F, 1],
      ["release", F, 0],
      ["merge", S, 2],
      ["release", S, 1],
    ]);
  });

  it("lists the session's review and each repository's gate at Inspection, reopened by one repository's stale gate", () => {
    const F = "trick77/flow";
    const S = "trick77/ship";
    const o = alone({
      steps: [
        step("units", "done"),
        step("code_review", "done"),
        step("fixes", "done"),
        step("gate", "done", { repo: F }),
        step("merge", "pending", { repo: F }),
        step("release", "pending", { repo: F }),
        step("gate", "stale", { repo: S }),
        step("merge", "pending", { repo: S }),
        step("release", "pending", { repo: S }),
      ],
      units: [{ id: "f1", step: "fixes", state: "done", at: "x" }],
    });
    const s = slipOf(o, IDLE);
    const insp = s.stations.find((st) => st.station === "inspection")!;
    expect(insp.rows.map((r) => [r.id, r.repo, r.stamp])).toEqual([
      ["code_review", undefined, "done"],
      ["gate", F, "done"],
      ["gate", S, "stale"],
    ]);
    // The first look in course order: ship's stale gate, at Inspection,
    // not a merge waiting at Shipping.
    expect(insp).toMatchObject({ stamp: "stale", current: true });
    expect(s.at).toEqual({ station: "inspection", row: rowOf(s, "gate", S) });
    expect(
      s.stations.find((st) => st.station === "shipping")?.current,
    ).toBeUndefined();
  });

  it("folds earlier cycles into a count and the last version released", () => {
    const c: Course = {
      steps: [step("units", "running")],
      earlier: [
        { seq: 1, version: "0.1.231" },
        { seq: 2, version: "0.1.232" },
        { seq: 3 },
      ],
    };
    expect(slipOf(alone(c), IDLE).earlier).toEqual({
      cycles: 3,
      version: "0.1.232",
    });
    expect(slipOf(alone({ steps: c.steps }), IDLE).earlier).toBeUndefined();
  });

  it("counts passes from spans, at least one once a step ran", () => {
    const o = alone({
      steps: [
        step("code_review", "done"),
        step("gate", "done"),
        step("merge", "pending"),
      ],
      spans: [span("code_review", 1), span("code_review", 9)],
    });
    const s = slipOf(o, IDLE);
    expect(rowOf(s, "code_review")?.passes).toBe(2);
    expect(rowOf(s, "gate")?.passes).toBe(1);
    expect(rowOf(s, "merge")?.passes).toBe(0);
  });

  describe("stamps", () => {
    it("waits on you at the merge once the gate passed", () => {
      const s = slipOf(
        alone({
          steps: [
            step("units", "done", { at: "2026-12-15T07:58:00Z" }),
            step("code_review", "done"),
            step("gate", "done"),
            step("merge", "pending"),
            step("release", "pending"),
          ],
        }),
        IDLE,
      );
      expect(rowOf(s, "merge")?.stamp).toBe("you");
      expect(rowOf(s, "release")?.stamp).toBe("pending");
      // Done without a time.
      expect(rowOf(s, "code_review")).toEqual({
        id: "code_review",
        stamp: "done",
        passes: 1,
      });
      expect(s.at?.row.id).toBe("merge");
      expect(s.stations.find((st) => st.station === "shipping")).toMatchObject({
        stamp: "you",
        current: true,
      });
    });

    it("waits on you because a session the lead started asks", () => {
      const o = alone({
        steps: [step("units", "running"), step("merge", "pending")],
      });
      expect(
        rowOf(slipOf(o, { status: "working", started: [] }), "units")?.stamp,
      ).toBe("running");
      expect(
        rowOf(
          slipOf(o, { status: "working", started: [{ status: "question" }] }),
          "units",
        )?.stamp,
      ).toBe("you");
    });

    it("rests a frozen spec's steps: no you, none running, none current", () => {
      const looking: Course = {
        steps: [
          step("mock", "done", { at: "2026-12-15T07:02:00Z" }),
          step("mock_review", "running", { at: "2026-12-15T07:10:00Z" }),
          step("plan", "done", { version: 1, at: "2026-12-15T07:31:00Z" }),
          step("plan_check", "pending"),
        ],
      };
      const stamps = (s: Slip) => rowsOf(s).map((r) => r.stamp);
      // Open, it waits on the owner's look.
      const open = slipOf(alone(looking, { kind: "spec" }), IDLE);
      expect(stamps(open)).toEqual(["done", "you", "done", "pending"]);
      expect(open.at?.row.id).toBe("mock_review");
      // Built simply (its build not listed) or sent as a revision: at rest,
      // working or not.
      for (const frozen of [
        { builtBy: "gone" },
        { revisionOf: "gone", revisionSentAt: "2026-12-15T07:40:00Z" },
      ]) {
        for (const status of ["idle", "working"] as const) {
          const s = slipOf(alone(looking, { kind: "spec", ...frozen }), {
            status,
            started: [],
          });
          expect(stamps(s)).toEqual(["done", "pending", "done", "pending"]);
          expect(s.at).toBeUndefined();
          expect(s.stations).toEqual([
            expect.objectContaining({ station: "planning", stamp: "pending" }),
          ]);
          expect(s.stations[0].current).toBeUndefined();
        }
      }
    });

    it("rests the planning of a built spec on its build's slip", () => {
      const looking = {
        ...specCourse(),
        steps: specCourse().steps.map((st) =>
          st.id === "mock_review" ? { ...st, state: "running" as const } : st,
        ),
      };
      const built = { ...spec, course: looking };
      const s = slipOf(orderOf(build, [built, build])!, IDLE);
      expect(rowOf(s, "mock_review")?.stamp).toBe("pending");
      // The build's own steps still run.
      expect(rowOf(s, "units")?.stamp).toBe("running");
      expect(s.at?.row.id).toBe("units");
    });

    it("never waits on you on a session that ships", () => {
      const o = alone({
        ship: true,
        steps: [step("gate", "done"), step("merge", "pending")],
      });
      expect(rowOf(slipOf(o, IDLE), "merge")?.stamp).toBe("pending");
    });

    it("says refused and missing where a step was passed over, not you", () => {
      const s = slipOf(
        alone({
          steps: [
            step("units", "done"),
            step("code_review", "missing"),
            step("gate", "stale"),
            step("merge", "refused"),
            step("release", "pending"),
          ],
        }),
        IDLE,
      );
      expect(rowsOf(s).map((r) => r.stamp)).toEqual([
        "done",
        "missing",
        "stale",
        "refused",
        "pending",
      ]);
      expect(s.stations.map((st) => st.stamp)).toEqual([
        "done",
        "missing",
        "refused",
      ]);
    });

    it("reopens Inspection when the gate goes stale after a done review, as the Workshop does for fixes", () => {
      const steps = (fixes: CourseStep["state"], gate: CourseStep["state"]) => [
        step("units", "done"),
        step("code_review", "done"),
        step("fixes", fixes),
        step("gate", gate),
        step("merge", "pending"),
        step("release", "pending"),
      ];
      const units: Course["units"] = [
        { id: "f1", step: "fixes", state: "done", at: "x" },
      ];
      const of = (s: Slip, station: string) =>
        s.stations.find((st) => st.station === station)!;
      // Merge waiting on you: Inspection is through.
      const ready = slipOf(
        alone({ steps: steps("done", "done"), units }),
        IDLE,
      );
      expect(of(ready, "inspection")).toMatchObject({ stamp: "done" });
      expect(of(ready, "inspection").current).toBeUndefined();
      expect(ready.at?.station).toBe("shipping");
      // A fix runs: the Workshop holds the course, the gate's earlier pass
      // counts for nothing, Inspection is to come again.
      const fixing = slipOf(
        alone({ steps: steps("running", "done"), units }),
        IDLE,
      );
      expect(fixing.at?.station).toBe("workshop");
      expect(of(fixing, "inspection").stamp).toBe("pending");
      expect(rowOf(fixing, "gate")?.stamp).toBe("pending");
      // The fix pushed past the gate's commit: Inspection again, by the
      // gate's stamp, not Shipping's wait on the merge.
      const stale = slipOf(
        alone({ steps: steps("done", "stale"), units }),
        IDLE,
      );
      expect(of(stale, "inspection")).toMatchObject({
        stamp: "stale",
        current: true,
      });
      expect(stale.at).toEqual({
        station: "inspection",
        row: rowOf(stale, "gate"),
      });
      expect(rowOf(stale, "merge")?.stamp).toBe("pending");
      expect(of(stale, "shipping").current).toBeUndefined();
    });

    it("stamps overridden, and keeps missing apart from pending", () => {
      const s = slipOf(
        alone({
          steps: [
            step("code_review", "overridden"),
            step("plan_check", "missing"),
          ],
        }),
        IDLE,
      );
      expect(rowOf(s, "code_review")?.stamp).toBe("overridden");
      expect(rowOf(s, "plan_check")?.stamp).toBe("missing");
      // While the lead works, a step to come is not yet the owner's.
      expect(
        slipOf(alone({ steps: [step("plan_check", "pending")] }), {
          status: "working",
          started: [],
        }).stations[0].stamp,
      ).toBe("pending");
    });

    it("drops steps that do not apply or not in this cycle", () => {
      const s = slipOf(
        alone({
          steps: [
            step("plan", "none"),
            step("units", "done"),
            step("gate", "off"),
            step("merge", "pending"),
          ],
        }),
        { status: "working", started: [] },
      );
      expect(ids(s)).toEqual(["units", "merge"]);
    });
  });

  describe("the owner's word (go)", () => {
    const WORKING = { status: "working" as const, started: [] };
    const shipping = (over: Partial<Course> = {}): Course => ({
      steps: [
        step("gate", "done"),
        step("merge", "pending"),
        step("release", "pending"),
        step("deploy", "pending"),
      ],
      ...over,
    });
    const stamps = (c: Course) =>
      rowsOf(slipOf(alone(c), WORKING)).map((r) => [r.id, r.stamp]);

    it("stamps the steps still to come next, up to through", () => {
      expect(stamps(shipping({ go: { through: "deploy" } }))).toEqual([
        ["gate", "done"],
        ["merge", "next"],
        ["release", "next"],
        ["deploy", "next"],
      ]);
      expect(stamps(shipping({ go: { through: "release" } }))).toEqual([
        ["gate", "done"],
        ["merge", "next"],
        ["release", "next"],
        ["deploy", "pending"],
      ]);
      expect(stamps(shipping({ go: { through: "merge" } }))).toEqual([
        ["gate", "done"],
        ["merge", "next"],
        ["release", "pending"],
        ["deploy", "pending"],
      ]);
    });

    it("keeps a running step's stamp, and nothing changes without a word", () => {
      const c = shipping({
        go: { through: "deploy" },
        steps: [
          step("gate", "done"),
          step("merge", "done"),
          step("release", "running"),
          step("deploy", "pending"),
        ],
      });
      expect(stamps(c).map(([, s]) => s)).toEqual([
        "done",
        "done",
        "running",
        "next",
      ]);
      expect(stamps(shipping()).map(([, s]) => s)).toEqual([
        "done",
        "pending",
        "pending",
        "pending",
      ]);
    });

    it("covers only the word's repository, the first without one; the deploy is the session's", () => {
      const F = "trick77/flow";
      const S = "trick77/ship";
      const steps = [
        step("gate", "done", { repo: F }),
        step("merge", "pending", { repo: F }),
        step("release", "pending", { repo: F }),
        step("gate", "done", { repo: S }),
        step("merge", "pending", { repo: S }),
        step("release", "pending", { repo: S }),
        step("deploy", "pending"),
      ];
      const named = (c: Course) =>
        rowsOf(slipOf(alone(c), WORKING))
          .filter((r) => r.stamp === "next")
          .map((r) => [r.id, r.repo]);
      expect(named({ steps, go: { through: "deploy", repo: S } })).toEqual([
        ["merge", S],
        ["release", S],
        ["deploy", undefined],
      ]);
      expect(named({ steps, go: { through: "release" } })).toEqual([
        ["merge", F],
        ["release", F],
      ]);
    });

    it("lists a Deploy not listed yet on a deployable course, next where the word reaches it", () => {
      const steps = [
        step("gate", "done"),
        step("merge", "pending"),
        step("release", "pending"),
      ];
      const last = (c: Course) => {
        const rows = slipOf(alone(c), WORKING).stations.find(
          (st) => st.station === "shipping",
        )!.rows;
        return rows[rows.length - 1];
      };
      expect(
        last({ steps, deployable: true, go: { through: "deploy" } }),
      ).toEqual({ id: "deploy", stamp: "next", passes: 0 });
      // No word, or one short of the deploy: the row is still to come.
      for (const go of [undefined, { through: "release" as const }])
        expect(last({ steps, deployable: true, ...(go && { go }) })).toEqual({
          id: "deploy",
          stamp: "pending",
          passes: 0,
        });
      // Not deployable: no Deploy row, whatever the word.
      expect(
        ids(slipOf(alone({ steps, go: { through: "deploy" } }), WORKING)),
      ).toEqual(["gate", "merge", "release"]);
      // A listed deploy step stands for itself: no second row.
      expect(
        ids(
          slipOf(
            alone({
              steps: [...steps, step("deploy", "pending")],
              deployable: true,
            }),
            WORKING,
          ),
        ),
      ).toEqual(["gate", "merge", "release", "deploy"]);
    });

    it("leaves the lamp, the current row and now() to the listed steps", () => {
      const steps = [
        step("gate", "done"),
        step("merge", "done"),
        step("release", "done"),
      ];
      const off = slipOf(alone({ steps }), IDLE);
      const on = slipOf(alone({ steps, deployable: true }), IDLE);
      expect(ids(on)).toEqual(["gate", "merge", "release", "deploy"]);
      const ship = (s: Slip) =>
        s.stations.find((st) => st.station === "shipping")!;
      // All listed steps through: the station is done, not pending.
      expect(ship(on).stamp).toBe("done");
      expect(ship(on).stamp).toBe(ship(off).stamp);
      expect(ship(on).current).toBe(ship(off).current);
      expect(on.at).toEqual(off.at);
      // Waiting at the merge: the merge stays the current row and the
      // owner's; the Deploy row is no current one.
      const waiting = [
        step("gate", "done"),
        step("merge", "pending"),
        step("release", "pending"),
      ];
      const w0 = slipOf(alone({ steps: waiting }), IDLE);
      const w1 = slipOf(alone({ steps: waiting, deployable: true }), IDLE);
      expect(w1.at?.row.id).toBe("merge");
      expect(w1.at?.row.stamp).toBe("you");
      expect(w1.at).toEqual(w0.at);
      expect(ship(w1).stamp).toBe(ship(w0).stamp);
      expect(rowOf(w1, "deploy")?.stamp).toBe("pending");
    });

    it("lists no Deploy on a course without shipping steps (a spec's)", () => {
      const s = slipOf(
        orderOf(
          ses({
            id: "s",
            kind: "spec",
            course: { ...specCourse("running"), deployable: true },
          }),
          [],
        )!,
        IDLE,
      );
      expect(ids(s)).not.toContain("deploy");
      expect(stationsOf(s)).toEqual(STATIONS);
      expect(s.stations[3].rows).toEqual([]);
    });

    it("ranks next just above pending", () => {
      const top = (a: CourseStep["state"], b: CourseStep["state"]) =>
        slipOf(
          alone({
            steps: [step("merge", a), step("release", b)],
            go: { through: "merge" },
          }),
          WORKING,
        ).stations[0].stamp;
      expect(top("pending", "pending")).toBe("next");
      expect(top("pending", "overridden")).toBe("overridden");
    });
  });

  it("ranks a station's stamp by urgency, done only when all rows are", () => {
    const top = (...states: CourseStep["state"][]) =>
      slipOf(
        alone({
          steps: states.map((st, i) =>
            step(["merge", "release", "deploy"][i] as CourseStep["id"], st),
          ),
        }),
        { status: "working", started: [] },
      ).stations[0].stamp;
    expect(top("missing", "refused")).toBe("refused");
    expect(top("running", "missing")).toBe("missing");
    expect(top("ci", "running")).toBe("running");
    expect(top("stale", "ci")).toBe("ci");
    expect(top("overridden", "stale")).toBe("stale");
    expect(top("pending", "overridden")).toBe("overridden");
    expect(top("done", "pending")).toBe("pending");
    expect(top("done", "done")).toBe("done");
    // The plan waits on you (status plan) beside a running mock, then
    // beside a check nobody read.
    const planning = (check: CourseStep["state"]) =>
      slipOf(
        alone(
          {
            steps: [
              step("mock", "running"),
              step("plan", "running", { version: 0 }),
              step("plan_check", check),
            ],
          },
          { status: "plan" },
        ),
        IDLE,
      ).stations[0];
    expect(planning("pending").rows.map((r) => r.stamp)).toEqual([
      "running",
      "you",
      "pending",
    ]);
    expect(planning("pending").stamp).toBe("you");
    expect(planning("missing").stamp).toBe("missing");
    // A version of 0 is none counted.
    expect(planning("pending").rows[1].version).toBeUndefined();
  });
});
