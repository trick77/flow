import type {
  Course,
  Project,
  SessionStatus,
  SessionSummary,
} from "../api/types.gen";
import { SESSION_STATUS_VALUES } from "../api/types.gen";
import {
  busyChild,
  byLastUse,
  cutRows,
  endedSpec,
  heldSection,
  holdInProject,
  holdInStatus,
  layoutByProject,
  layoutByStatus,
  nest,
  orderRows,
  orderSessions,
  placeInProject,
  placeInStatus,
  rowSection,
  rowStatus,
  sectionOf,
  shelved,
  shipped,
  shownEnded,
  waitsSince,
  type Row,
  type SectionId,
  type StatusLayout,
} from "./group";
import { applyAnswer, applyAppEvent } from "./useSessions";

function s(
  id: string,
  status: SessionStatus,
  at: string,
  extra: Partial<SessionSummary> = {},
): SessionSummary {
  return {
    id,
    projectId: "p",
    title: id,
    titlePending: false,
    provider: "claude",
    model: "m",
    mode: "auto",
    status,
    unseen: false,
    repos: [],
    branch: "b",
    backgroundTasks: 0,
    lastActivityAt: at,
    createdAt: at,
    ...extra,
  };
}

const proj = (id: string, createdAt = "2026-11-26T10:00:00Z"): Project => ({
  id,
  name: id,
  repos: [],
  setup: { state: "none", repos: [] },
  createdAt,
  defaultModel: "",
  mcpServerIds: [],
});

const ids = (rows: readonly Row[]) =>
  rows.map((r) => [r.session.id, r.children.map((c) => c.id)]);

describe("sidebar grouping", () => {
  it("puts every status into its section, done and failed only while unseen", () => {
    const of = (unseen: boolean) =>
      Object.fromEntries(
        SESSION_STATUS_VALUES.map((st) => [
          st,
          sectionOf({ status: st, unseen }),
        ]),
      );
    expect(of(true)).toEqual({
      idle: "idle",
      working: "working",
      queued: "working",
      approval: "needs",
      plan: "needs",
      question: "needs",
      done: "done",
      failed: "done",
    });
    expect(of(false)).toEqual({ ...of(true), done: "idle", failed: "idle" });
  });

  it("orders pinned first, then sections by latest activity, settled left out", () => {
    const unseen = (x: SessionSummary) => ({ ...x, unseen: true });
    const list = [
      unseen(s("done-old", "done", "2026-11-26T10:00:00Z")),
      s("idle", "idle", "2026-11-26T13:00:00Z"),
      s("ask", "approval", "2026-11-26T09:00:00Z"),
      unseen(s("done-new", "failed", "2026-11-26T12:00:00Z")),
      s("run", "queued", "2026-11-26T08:00:00Z"),
      s("pin", "idle", "2026-11-26T08:00:00Z", { pinned: true }),
      s("gone", "question", "2026-11-26T15:00:00Z", { settled: true }),
    ];
    // Working comes last: folded until the owner opens it.
    expect(orderSessions(list).map((x) => x.id)).toEqual([
      "pin",
      "ask",
      "done-new",
      "done-old",
      "idle",
      "run",
    ]);
  });

  it("orders projects by last use, else by creation", () => {
    const used = new Map([
      ["old", Date.parse("2026-11-20T10:00:00Z")],
      ["recent", Date.parse("2026-11-26T10:00:00Z")],
    ]);
    const got = byLastUse(
      [
        proj("old", "2026-11-01T00:00:00Z"),
        proj("fresh", "2026-11-25T00:00:00Z"),
        proj("recent", "2026-11-01T00:00:00Z"),
      ],
      used,
    );
    expect(got.map((x) => x.id)).toEqual(["recent", "fresh", "old"]);
  });
});

describe("nest", () => {
  it("nests children under their main session, oldest first; orphans nowhere", () => {
    const got = nest([
      s("c1", "idle", "2026-11-26T09:00:00Z", { parentId: "p" }),
      s("p", "idle", "2026-11-26T08:00:00Z"),
      s("c2", "idle", "2026-11-26T10:00:00Z", { parentId: "p" }),
      s("o", "question", "2026-11-26T09:00:00Z", { parentId: "elsewhere" }),
    ]);
    expect(ids(got)).toEqual([["p", ["c1", "c2"]]]);
  });

  describe("a build and its specs", () => {
    const at = "2026-11-26T08:00:00Z";
    const spec = (id: string, extra: Partial<SessionSummary> = {}) => ({
      ...s(id, "idle", at),
      kind: "spec" as const,
      specApprovedAt: at,
      ...extra,
    });
    const build = (extra: Partial<SessionSummary> = {}) => ({
      ...s("b", "working", "2026-11-26T09:00:00Z"),
      specId: "v3",
      ...extra,
    });
    const orchestrated = (extra: Partial<SessionSummary> = {}) =>
      build({ role: "orchestrator", ...extra });
    const started = (status: SessionStatus, id = "c") =>
      s(id, status, "2026-11-26T10:00:00Z", { parentId: "b" });
    // The original, built, and a revision being written.
    const v3 = spec("v3", { builtBy: "b" });
    const v4 = spec("v4", {
      revisionOf: "b",
      specApprovedAt: undefined,
      createdAt: "2026-11-26T11:00:00Z",
    });

    it("puts an orchestrated build's specs first, then what it started", () => {
      const list = [started("working"), v3, orchestrated(), v4];
      expect(ids(nest(list))).toEqual([["b", ["v3", "v4", "c"]]]);
    });

    it("nests a simple build's specs under it like an orchestrated one's", () => {
      const sent = { ...v4, specApprovedAt: at, revisionSentAt: at };
      expect(ids(nest([build(), v3]))).toEqual([["b", ["v3"]]]);
      expect(ids(nest([v3, build(), v4]))).toEqual([["b", ["v3", "v4"]]]);
      expect(ids(nest([build(), v3, sent]))).toEqual([["b", ["v3", "v4"]]]);
      expect(ids(nest([started("idle"), v3, build()]))).toEqual([
        ["b", ["v3", "c"]],
      ]);
    });

    it("marks an own-row spec superseded while its build is not listed", () => {
      const sent = { ...v4, specApprovedAt: at, revisionSentAt: at };
      const rows = nest([v3, sent]);
      expect(rows.map((r) => [r.session.id, r.superseded])).toEqual([
        ["v3", true],
        ["v4", false],
      ]);
      expect(nest([v3, v4]).map((r) => r.superseded)).toEqual([false, false]);
    });

    it("rests a built spec in Seen, whatever it shows", () => {
      const shows = { ...v3, status: "done" as const, unseen: true };
      const [own] = nest([shows]);
      expect(own.session.id).toBe("v3");
      expect(rowSection(own)).toBe("idle");
      const [row] = nest([build({ status: "idle" }), shows]);
      expect(ids([row])).toEqual([["b", ["v3"]]]);
      expect(rowSection(row)).toBe("idle");
    });

    it("raises the build by a revision that waits for the owner", () => {
      const [row] = nest([orchestrated(), v3, { ...v4, status: "plan" }]);
      expect(rowSection(row)).toBe("needs");
      expect(rowStatus(row)).toBe("plan");
    });

    it("does not wait while a revision works, but for a refused merge", () => {
      const at = (state: "done" | "refused") => ({
        steps: [{ id: "merge" as const, state, round: 1 }],
      });
      const rest = { status: "done" as const, asksOwner: true };
      const pull = { openPulls: [{ repo: "o/a", number: 1 }] };
      const working = { ...v4, status: "working" as const };
      const section = (extra: Partial<SessionSummary>) =>
        rowSection(nest([orchestrated({ ...rest, ...extra }), working])[0]);
      expect(section({ course: at("done") })).toBe("working");
      expect(section({ course: at("done"), ...pull })).toBe("working");
      expect(section({ course: at("refused") })).toBe("needs");
    });

    it("raises a simple build by a revision that waits for the owner", () => {
      const [row] = nest([build(), v3, { ...v4, status: "plan" }]);
      expect(rowSection(row)).toBe("needs");
      expect(rowStatus(row)).toBe("plan");
    });

    it("shelves a build's specs with it", () => {
      const list = [orchestrated({ status: "idle", settled: true }), v3];
      expect(shelved(list)(v3)).toBe(true);
    });

    it("rests a built spec or sent revision under its build, whatever its status", () => {
      const sent = { ...v4, specApprovedAt: at, revisionSentAt: at };
      for (const status of ["working", "question"] as const) {
        const kids = [
          { ...v3, status },
          { ...sent, status },
        ];
        const [row] = nest([build({ status: "idle" }), ...kids]);
        expect(ids([row])).toEqual([["b", ["v3", "v4"]]]);
        expect(rowSection(row)).toBe("idle");
        expect(busyChild(row)).toBeUndefined();
        expect(rowStatus(row)).toBe("idle");
        const list = [build({ status: "idle", settled: true }), ...kids];
        expect(list.every(shelved(list))).toBe(true);
      }
    });

    it("keeps a settled build off the shelf while a revision is open", () => {
      const open = { ...v4, status: "working" as const };
      const list = [build({ status: "idle", settled: true }), v3, open];
      expect(shelved(list)(open)).toBe(false);
      expect(rowSection(nest(list)[0])).toBe("working");
    });

    it("raises an idle build to Unseen by an open revision that ended unseen", () => {
      for (const status of ["done", "failed"] as const) {
        const ended = { ...v4, status, unseen: true };
        const [row] = nest([build({ status: "idle" }), v3, ended]);
        expect(rowSection(row)).toBe("done");
        expect(rowStatus(row)).toBe(status);
        const seen = { ...ended, unseen: false };
        const [quiet] = nest([build({ status: "idle" }), v3, seen]);
        expect(rowSection(quiet)).toBe("idle");
        expect(rowStatus(quiet)).toBe("idle");
        const [busy] = nest([
          build({ status: "idle" }),
          v3,
          ended,
          started("working"),
        ]);
        expect(rowSection(busy)).toBe("working");
        expect(rowStatus(busy)).toBe("working");
      }
    });

    it("keeps a settled build off the shelf while a revision's end is unseen", () => {
      const ended = { ...v4, status: "done" as const, unseen: true };
      const list = [build({ status: "idle", settled: true }), v3, ended];
      expect(shelved(list)(ended)).toBe(false);
      const seen = [list[0], v3, { ...ended, unseen: false }];
      expect(seen.every(shelved(seen))).toBe(true);
    });

    it("is not raised by a frozen spec's or a started session's end", () => {
      const frozen = { ...v3, status: "done" as const, unseen: true };
      for (const status of ["done", "failed"] as const) {
        const kid = { ...started(status), unseen: true };
        const [row] = nest([build({ status: "idle" }), frozen, kid]);
        expect(rowSection(row)).toBe("idle");
        expect(rowStatus(row)).toBe("idle");
      }
    });

    it("is not raised by an approved revision's done end, being delivered", () => {
      const ended = { ...v4, status: "done" as const, unseen: true };
      const sending = { ...ended, specApprovedAt: at };
      const [row] = nest([build({ status: "idle" }), v3, sending]);
      expect(endedSpec(row)).toBeUndefined();
      expect(rowSection(row)).toBe("idle");
      const failed = { ...sending, status: "failed" as const };
      const [raised] = nest([build({ status: "idle" }), v3, failed]);
      expect(endedSpec(raised)?.id).toBe("v4");
      expect(rowSection(raised)).toBe("done");
    });

    it("keeps a seen failed build's own status over a revision's done end", () => {
      const ended = { ...v4, status: "done" as const, unseen: true };
      const [row] = nest([build({ status: "failed" }), v3, ended]);
      expect(rowStatus(row)).toBe("failed");
      expect(rowSection(row)).toBe("done");
      expect(shownEnded(row)).toBeUndefined();
    });

    it("tells whether the row shows the revision's status", () => {
      const ended = { ...v4, status: "failed" as const, unseen: true };
      const list = [build({ status: "done" }), v3, ended, started("working")];
      const [row] = nest(list);
      expect(rowStatus(row, true)).toBe("done");
      expect(shownEnded(row)).toBeUndefined();
      const [quiet] = nest([build({ status: "done" }), v3, ended]);
      expect(rowStatus(quiet)).toBe("failed");
      expect(shownEnded(quiet)?.id).toBe("v4");
    });

    it("shows the revision's status only folded", () => {
      const ended = { ...v4, status: "failed" as const, unseen: true };
      const [row] = nest([build({ status: "idle" }), v3, ended]);
      expect(rowStatus(row)).toBe("failed");
      expect(shownEnded(row)?.id).toBe("v4");
      expect(rowStatus(row, true)).toBe("idle");
      expect(shownEnded(row, true)).toBeUndefined();
    });

    it("lets a failed revision outrank the build's own unseen done", () => {
      const failed = { ...v4, status: "failed" as const, unseen: true };
      const done = { ...failed, status: "done" as const };
      const own = build({ status: "done", unseen: true });
      expect(rowStatus(nest([own, v3, failed])[0])).toBe("failed");
      expect(rowStatus(nest([own, v3, done])[0])).toBe("done");
      expect(shownEnded(nest([own, v3, done])[0])).toBeUndefined();
      const broke = build({ status: "failed", unseen: true });
      for (const ended of [failed, done]) {
        const [row] = nest([broke, v3, ended]);
        expect(rowStatus(row)).toBe("failed");
        expect(shownEnded(row)).toBeUndefined();
      }
    });
  });
});

describe("a row and its children", () => {
  // row: a main session of that status with children of those, oldest first.
  const row = (own: SessionStatus, ...kids: SessionStatus[]): Row => ({
    session: s("p", own, "2026-11-26T08:00:00Z"),
    children: kids
      .map((st, i) =>
        s(`c${i}`, st, `2026-11-26T1${i}:00:00Z`, {
          parentId: "p",
          unseen: true,
        }),
      )
      .reverse(),
  });

  it("is raised by a child that waits or works, not by how one ended", () => {
    expect(rowSection(row("idle", "working", "question"))).toBe("needs");
    expect(rowSection(row("idle", "queued"))).toBe("working");
    expect(rowSection(row("idle", "done", "failed"))).toBe("idle");
    expect([
      rowStatus(row("done", "working")),
      rowStatus(row("done", "working"), true),
    ]).toEqual(["working", "done"]);
    const b = busyChild(row("idle", "working", "approval", "working"));
    expect(b && [b.child.id, b.more]).toEqual(["c1", 2]);
  });

  it("is not raised by an ended child, whatever its status says", () => {
    const r = row("idle", "question", "working");
    for (const c of r.children) c.endedAt = "2026-11-26T12:00:00Z";
    expect(rowSection(r)).toBe("idle");
    expect(busyChild(r)).toBeUndefined();
  });
});

describe("a steered course's wait", () => {
  const merge = (state: "pending" | "refused" | "done"): Course => ({
    steps: [
      { id: "units", state: "done", round: 1 },
      { id: "merge", state, round: 1 },
    ],
  });
  const row = (
    status: SessionStatus,
    course: Course,
    kids: SessionStatus[] = [],
  ): Row => ({
    session: { ...s("p", status, "2026-11-26T08:00:00Z"), course },
    children: kids.map((st, i) =>
      s(`c${i}`, st, "2026-11-26T09:00:00Z", { parentId: "p" }),
    ),
  });

  // open: the row's pull request is open on GitHub.
  const open = (r: Row): Row => ({
    ...r,
    session: { ...r.session, openPulls: [{ repo: "o/a", number: 7 }] },
  });

  it("shows on a row that runs no turn: a refused merge, an open pull request, a failed release", () => {
    expect(rowStatus(open(row("done", merge("pending"))))).toBe("waits");
    expect(rowStatus(row("done", merge("refused")))).toBe("waits");
    const failed = merge("done");
    failed.steps.push({ id: "release", state: "failed", round: 1 });
    expect(rowStatus(row("done", failed))).toBe("waits");
    expect(rowStatus(row("done", { ...failed, ship: true }))).toBe("waits");
    // A refused merge waits on the owner while a unit still works.
    expect(rowStatus(row("idle", merge("refused"), ["working"]))).toBe("waits");
    // An open pull request does not: the unit may still push to it.
    expect(rowStatus(open(row("done", merge("pending"), ["working"])))).toBe(
      "working",
    );
  });

  it("leaves a running turn, a status's own wait, a failed turn and a course that is through", () => {
    expect(rowStatus(row("working", merge("pending")))).toBe("working");
    expect(rowStatus(row("question", merge("pending")))).toBe("question");
    expect(rowStatus(row("idle", merge("pending"), ["approval"]))).toBe(
      "approval",
    );
    expect(rowStatus(row("failed", merge("pending")))).toBe("failed");
    expect(rowStatus(row("idle", merge("done")))).toBe("idle");
    expect(rowStatus(row("idle", { ...merge("pending"), ship: true }))).toBe(
      "idle",
    );
  });

  it("shows a mock to look at while a child works once the reply asks", () => {
    const mock: Course = {
      steps: [
        { id: "mock", state: "done", round: 1 },
        { id: "mock_review", state: "running", round: 1 },
        { id: "plan", state: "pending", round: 1 },
      ],
    };
    const r = row("done", mock, ["working"]);
    expect(rowStatus(r)).toBe("working");
    r.session.asksOwner = true;
    expect(rowStatus(r)).toBe("waits");
  });

  it("leaves an approved spec to its own word, a check still to come aside", () => {
    const spec: Course = {
      steps: [
        { id: "plan", state: "done", round: 1 },
        { id: "plan_check", state: "pending", round: 1 },
      ],
    };
    const r = row("done", spec);
    r.session.asksOwner = true;
    expect(rowStatus(r)).toBe("waits");
    const approved = {
      ...r,
      session: { ...r.session, kind: "spec" as const, specApprovedAt: "x" },
    };
    expect(rowStatus(approved)).toBe("done");
  });

  it("leaves a spec that proposed no plan to its own word", () => {
    const r = row("done", {
      steps: [
        { id: "plan", state: "pending", round: 1 },
        { id: "plan_check", state: "pending", round: 1 },
      ],
    });
    const spec = { ...r, session: { ...r.session, kind: "spec" as const } };
    expect(rowStatus(spec)).toBe("done");
    expect(rowSection(spec)).not.toBe("needs");
    expect(rowSection(r)).not.toBe("needs");
  });

  it("puts a row that waits under Needs you, never behind the quiet limit", () => {
    const waits = row("idle", merge("refused"));
    expect(rowSection(waits)).toBe("needs");
    expect(rowSection(open(row("done", merge("pending"))))).toBe("needs");
    // A step still open, a running turn or a course that is through asks nothing.
    expect(rowSection(row("idle", merge("pending")))).toBe("idle");
    expect(rowSection(row("working", merge("pending")))).toBe("working");
    expect(rowSection(row("idle", merge("done")))).toBe("idle");
    const quiet = (id: string): Row => ({
      session: s(id, "idle", "2026-11-26T08:00:00Z"),
      children: [],
    });
    const got = cutRows([quiet("q1"), quiet("q2"), waits], undefined, 2);
    expect(got.shown.map((r) => r.session.id)).toEqual(["q1", "p"]);
    expect(got.hidden).toBe(1);
    const sessions = [
      { ...s("w", "idle", "2026-11-26T08:00:00Z"), course: merge("refused") },
    ];
    expect(ids(layoutByStatus(sessions).sections.needs)).toEqual([["w", []]]);
  });
});

describe("a reply that asks the owner", () => {
  const at = "2026-11-26T08:00:00Z";
  const row = (
    extra: Partial<SessionSummary> = {},
    status: SessionStatus = "done",
    kids: SessionStatus[] = [],
  ): Row => ({
    session: s("p", status, at, { asksOwner: true, ...extra }),
    children: kids.map((st, i) => s(`c${i}`, st, at, { parentId: "p" })),
  });
  const course = (release: "done" | "ci", ship = false): Course => ({
    steps: [
      { id: "merge", state: "done", round: 1 },
      { id: "release", state: release, round: 1 },
    ],
    ...(ship && { ship: true }),
  });

  it("waits under Needs you, seen or not, with a course that is through too", () => {
    for (const r of [
      row(),
      row({ unseen: true }),
      row({ course: course("done") }),
      row({ course: course("done", true) }),
      row({}, "done", ["done"]),
    ]) {
      expect(rowStatus(r)).toBe("waits");
      expect(rowSection(r)).toBe("needs");
    }
  });

  it("leaves work that still runs, a failed turn and a spec past its approval", () => {
    expect(rowStatus(row({ backgroundTasks: 1 }))).toBe("working");
    expect(rowSection(row({}, "done", ["working"]))).toBe("working");
    expect(rowStatus(row({}, "done", ["question"]))).toBe("question");
    expect(rowStatus(row({ course: course("ci") }))).toBe("done");
    expect(rowStatus(row({}, "failed"))).toBe("failed");
    expect(rowStatus(row({}, "working"))).toBe("working");
    expect(rowStatus(row({ kind: "spec", specApprovedAt: at }))).toBe("done");
    expect(rowSection(row({ kind: "spec", builtBy: "b" }))).toBe("idle");
  });

  it("raises a build by its open revision's reply, off the shelf too", () => {
    const rev = (extra: Partial<SessionSummary> = {}) =>
      s("v", "done", at, {
        kind: "spec",
        revisionOf: "b",
        asksOwner: true,
        ...extra,
      });
    const under = (build: SessionStatus, r = rev()): Row => ({
      session: s("b", build, at),
      children: [r],
    });
    expect(rowStatus(under("done"))).toBe("waits");
    expect(rowSection(under("done"))).toBe("needs");
    expect(rowSection(under("working"))).toBe("needs");
    expect(rowStatus(under("approval"))).toBe("approval");
    const sent = rev({ specApprovedAt: at, revisionSentAt: at });
    expect(rowStatus(under("done", sent))).toBe("done");
    const settled = s("b", "done", at, { settled: true });
    expect(shelved([settled, rev()])(settled)).toBe(false);
    expect(shelved([settled, sent])(settled)).toBe(true);
  });

  it("stays on the shelf once the owner set it aside", () => {
    const p = s("p", "done", at, { asksOwner: true, settled: true });
    expect(shelved([p])(p)).toBe(true);
  });
});

describe("shelved", () => {
  it("holds settled main sessions without a running child, and their children", () => {
    const at = "2026-11-26T09:00:00Z";
    const list = [
      s("lead", "done", at, { settled: true }),
      s("kid", "done", at, { parentId: "lead", unseen: true }),
      // A running child keeps its settled main session off the shelf.
      s("busy", "idle", at, { settled: true }),
      s("works", "working", at, { parentId: "busy" }),
    ];
    expect(list.filter(shelved(list)).map((x) => x.id)).toEqual([
      "lead",
      "kid",
    ]);
  });
});

describe("layouts", () => {
  const list = [
    s("pin", "approval", "2026-11-26T08:00:00Z", { pinned: true }),
    s("op", "working", "2026-11-26T10:00:00Z"),
    s("op-child", "idle", "2026-11-26T10:30:00Z", { parentId: "op" }),
    s("quiet", "idle", "2026-11-26T11:00:00Z", { projectId: "pb" }),
    s("lost", "idle", "2026-11-26T12:00:00Z", { projectId: "gone" }),
  ];

  it("lays out by status: a pinned row that waits in Needs you", () => {
    const got = layoutByStatus(list);
    expect(ids(got.pinned)).toEqual([]);
    expect(ids(got.sections.needs)).toEqual([["pin", []]]);
    expect(ids(got.sections.working)).toEqual([["op", ["op-child"]]]);
    expect(ids(got.sections.idle)).toEqual([
      ["lost", []],
      ["quiet", []],
    ]);
  });

  it("lays out by project: empty project kept, unknown project last", () => {
    const got = layoutByProject(list, [proj("p"), proj("pc"), proj("pb")]);
    expect(
      got.projects.map((g) => [g.projectId, ids(g.sessions), g.open]),
    ).toEqual([
      ["pb", [["quiet", []]], 1],
      ["p", [["op", ["op-child"]]], 2],
      ["pc", [], 0],
      [null, [["lost", []]], 1],
    ]);
  });

  it("orders projects by their last started session, not by activity", () => {
    const at = (
      id: string,
      created: string,
      active: string,
      projectId: string,
    ) => ({
      ...s(id, "working", active, { projectId }),
      createdAt: created,
    });
    const got = layoutByProject(
      [
        // Started long ago, still busy: activity must not lift it.
        at("old", "2026-11-20T09:00:00Z", "2026-11-26T12:00:00Z", "pa"),
        at("new", "2026-11-26T08:00:00Z", "2026-11-26T08:05:00Z", "pb"),
        // A child started later does not count: the owner started the main.
        {
          ...s("kid", "idle", "2026-11-26T11:00:00Z", {
            parentId: "old",
            projectId: "pa",
          }),
          createdAt: "2026-11-26T11:00:00Z",
        },
        // A schedule's run is not the owner's start either.
        {
          ...at("cron", "2026-11-26T10:00:00Z", "2026-11-26T10:00:00Z", "pa"),
          scheduleId: "sch",
        },
        // The shelf does not move a project: a shelved start still counts.
        {
          ...at("shelf", "2026-11-26T09:00:00Z", "2026-11-26T09:00:00Z", "pc"),
          status: "idle" as const,
          settled: true,
        },
      ],
      [proj("pa"), proj("pb"), proj("pc")],
    );
    expect(got.projects.map((g) => g.projectId)).toEqual(["pc", "pb", "pa"]);
  });
});

describe("cutRows", () => {
  const row = (id: string, status: SessionStatus, children: string[] = []) => ({
    session: s(id, status, "2026-11-26T10:00:00Z"),
    children: children.map((c) => s(c, "idle", "2026-11-26T10:00:00Z")),
  });
  const shownIds = (r: { shown: Row[] }) => r.shown.map((x) => x.session.id);

  it("shows every loud row and the selected one, quiet ones up to the limit", () => {
    const rows = [
      row("q1", "idle"),
      row("w1", "working"),
      row("q2", "idle"),
      row("q3", "idle", ["q3-child"]),
    ];
    const got = cutRows(rows, "q3-child", 3);
    expect(shownIds(got)).toEqual(["q1", "w1", "q3"]);
    expect(got.hidden).toBe(1);
  });
});

describe("applyAppEvent", () => {
  it("replaces a known session in place", () => {
    const base = {
      sessions: [s("a", "idle", "2026-11-26T10:00:00Z")],
      projects: [],
    };
    expect(applyAppEvent(base, { kind: "session.updated" })).toBe(base);
    const next = applyAppEvent(base, {
      kind: "session.updated",
      session: { ...base.sessions[0], title: "renamed" },
    });
    expect(next.sessions.map((x) => x.title)).toEqual(["renamed"]);
  });
});

describe("applyAnswer", () => {
  // "setup" is an answer's older setup state, "failed" the stream's newer.
  const p = (state: "setup" | "failed") => ({
    ...proj("p1"),
    name: "apps",
    setup: {
      state: state === "setup" ? ("running" as const) : ("failed" as const),
      repos: [],
    },
  });

  it("never sets a project back to an answer's older state", () => {
    const lists = { sessions: [], projects: [p("failed")] };
    expect(
      applyAnswer(lists, {
        kind: "project.updated",
        projectId: "p1",
        project: p("setup"),
      }),
    ).toBe(lists);
  });

  it("takes only the fields the answer's request set", () => {
    // The stream showed another tab's default (sonnet) and name (lab).
    const lists = {
      sessions: [],
      projects: [{ ...p("failed"), name: "lab", defaultModel: "sonnet" }],
    };
    const renamed = applyAnswer(lists, {
      kind: "project.updated",
      projectId: "p1",
      project: { ...p("setup"), name: "tools" },
      set: ["name"],
    });
    expect(renamed.projects).toEqual([
      { ...p("failed"), name: "tools", defaultModel: "sonnet" },
    ]);
  });

  it("adds a started session but never sets a known one back", () => {
    const lists = {
      sessions: [s("a", "working", "2026-11-26T10:00:00Z")],
      projects: [],
    };
    expect(
      applyAnswer(lists, {
        kind: "session.updated",
        sessionId: "a",
        session: s("a", "idle", "2026-11-26T09:00:00Z"),
      }),
    ).toBe(lists);
    const b = s("b", "idle", "2026-11-26T11:00:00Z");
    expect(
      applyAnswer(lists, {
        kind: "session.updated",
        sessionId: "b",
        session: b,
      }).sessions,
    ).toEqual([lists.sessions[0], b]);
  });
});

describe("the selected row's hold", () => {
  const at = (m: number) => `2026-11-26T10:${String(m).padStart(2, "0")}:00Z`;
  const list = [
    s("a", "idle", at(5)),
    s("b", "idle", at(4)),
    s("c", "idle", at(3)),
    s("w", "working", at(2)),
  ];
  const section = (l: StatusLayout, id: SectionId) =>
    l.sections[id].map((r) => r.session.id);

  it("keeps section and index while status and activity change", () => {
    const hold = placeInStatus(layoutByStatus(list), "b");
    expect(hold).toEqual({
      rowId: "b",
      section: "idle",
      index: 1,
      above: ["a"],
    });
    const sent = list.map((x) =>
      x.id === "b"
        ? { ...x, status: "working" as const, lastActivityAt: at(9) }
        : x,
    );
    expect(section(layoutByStatus(sent), "working")).toEqual(["b", "w"]);
    const held = holdInStatus(layoutByStatus(sent), hold);
    expect(section(held, "idle")).toEqual(["a", "b", "c"]);
    expect(section(held, "working")).toEqual(["w"]);
    expect(orderRows(sent, hold).map((r) => r.session.id)).toEqual([
      "a",
      "b",
      "c",
      "w",
    ]);
  });

  it("moves up with the rows above that leave, not past the one below", () => {
    const hold = placeInStatus(layoutByStatus(list), "b");
    const gone = list.filter((x) => x.id !== "a");
    expect(section(holdInStatus(layoutByStatus(gone), hold), "idle")).toEqual([
      "b",
      "c",
    ]);
    const projects = [proj("p")];
    const inProject = placeInProject(layoutByProject(list, projects), "b");
    expect(
      holdInProject(
        layoutByProject(gone, projects),
        inProject,
      ).projects[0].sessions.map((r) => r.session.id),
    ).toEqual(["b", "c", "w"]);
  });

  it("clamps the index and leaves a pinned, shelved or gone row alone", () => {
    const hold = {
      rowId: "w",
      section: "idle" as const,
      index: 9,
      above: [],
    };
    expect(section(holdInStatus(layoutByStatus(list), hold), "idle")).toEqual([
      "a",
      "b",
      "c",
      "w",
    ]);
    for (const extra of [{ pinned: true }, { settled: true }]) {
      const moved = list.map((x) => (x.id === "w" ? { ...x, ...extra } : x));
      const l = layoutByStatus(moved);
      expect(holdInStatus(l, hold)).toBe(l);
      expect(placeInStatus(l, "w")).toBeUndefined();
    }
    const l = layoutByStatus(list.filter((x) => x.id !== "w"));
    expect(holdInStatus(l, hold)).toBe(l);
  });

  it("lets a row that needs the owner into Needs you", () => {
    const hold = {
      rowId: "w",
      section: "idle" as const,
      index: 0,
      above: [],
    };
    const asks = list.map((x) =>
      x.id === "w" ? { ...x, status: "approval" as const } : x,
    );
    const l = layoutByStatus(asks);
    expect(holdInStatus(l, hold)).toBe(l);
    expect(
      heldSection(
        nest(asks).find((r) => r.session.id === "w")!,
        hold,
      ),
    ).toBe("needs");
  });

  it("keeps the index by project and the section behind the working line", () => {
    const projects = [proj("p")];
    const hold = placeInProject(layoutByProject(list, projects), "c");
    expect(hold).toEqual({
      rowId: "c",
      section: "idle",
      index: 2,
      above: ["a", "b"],
    });
    const sent = list.map((x) =>
      x.id === "c"
        ? { ...x, status: "working" as const, lastActivityAt: at(9) }
        : x,
    );
    const held = holdInProject(layoutByProject(sent, projects), hold);
    const rows = held.projects[0].sessions;
    expect(rows.map((r) => r.session.id)).toEqual(["a", "b", "c", "w"]);
    expect(rows.map((r) => heldSection(r, hold))).toEqual([
      "idle",
      "idle",
      "idle",
      "working",
    ]);
  });
});

describe("a row whose work is out", () => {
  const at = "2026-12-23T10:00:00Z";
  const out: Course = {
    steps: [
      { id: "merge", state: "done", round: 1 },
      { id: "release", state: "done", round: 1 },
      { id: "deploy", state: "done", round: 1 },
    ],
    deploy: { state: "done", at },
    // A rebase merge leaves its commits ahead of the base.
    work: [{ repo: "o/a", ahead: 3, pushed: true }],
  };
  const steps = (
    merge: Course["steps"][number]["state"],
    release: Course["steps"][number]["state"],
  ): Course => ({
    steps: [
      { id: "merge", state: merge, round: 1 },
      { id: "release", state: release, round: 1 },
    ],
  });
  const row = (
    extra: Partial<SessionSummary> = {},
    kids: SessionSummary[] = [],
  ): Row => ({
    session: s("p", "done", at, { course: out, ...extra }),
    children: kids,
  });

  it("is shipped once merged, released and deployed as far as its course goes", () => {
    expect(shipped(row())).toBe(true);
    expect(shipped(row({ course: steps("done", "done") }))).toBe(true);
    expect(shipped(row({ course: steps("done", "off") }))).toBe(true);
    expect(shipped(row({ course: undefined }))).toBe(false);
    expect(shipped(row({ course: { steps: [] } }))).toBe(false);
    for (const [m, r] of [
      ["pending", "pending"],
      ["refused", "pending"],
      ["done", "pending"],
      ["done", "ci"],
      ["done", "failed"],
    ] as const) {
      expect(shipped(row({ course: steps(m, r) })), `${m} ${r}`).toBe(false);
    }
    // The deploy is still on offer, runs, or failed.
    expect(
      shipped(row({ course: { ...steps("done", "done"), deployable: true } })),
    ).toBe(false);
    for (const state of ["running", "failed"] as const) {
      expect(shipped(row({ course: { ...out, deploy: { state, at } } }))).toBe(
        false,
      );
    }
  });

  it("is not while anything of it is left for the owner or runs", () => {
    const left: Partial<SessionSummary>[] = [
      { unseen: true },
      { pinned: true },
      { settled: true },
      { scheduled: true },
      { queued: 1 },
      { backgroundTasks: 1 },
      { asksOwner: true },
      { openPulls: [{ repo: "o/a", number: 1 }] },
      { status: "working" },
      { status: "question" },
      { status: "failed" },
      { kind: "spec" },
      // The owner took it back, and it has not worked since.
      { reopenedAt: "2026-12-23T10:00:01Z" },
      // A fix after the merge.
      {
        course: { ...out, work: [{ repo: "o/a", ahead: 1, pushed: false }] },
      },
      {
        course: {
          ...out,
          work: [{ repo: "o/a", ahead: 0, pushed: true, gateFailed: true }],
        },
      },
    ];
    expect(shipped(row({ reopenedAt: "2026-12-23T09:00:00Z" }))).toBe(true);
    for (const extra of left)
      expect(shipped(row(extra)), JSON.stringify(extra)).toBe(false);
    const kid = (status: SessionStatus) =>
      s("k", status, at, { parentId: "p" });
    expect(shipped(row({}, [kid("working")]))).toBe(false);
    expect(shipped(row({}, [kid("done")]))).toBe(true);
    // A revision of its spec not sent yet.
    const rev = s("r", "idle", at, { kind: "spec", revisionOf: "p" });
    expect(shipped(row({}, [rev]))).toBe(false);
  });

  it("tells since when a row waits: the one that asks, a refused merge's own time", () => {
    const later = "2026-12-23T11:00:00Z";
    expect(waitsSince(row({ status: "question" }))).toBe(at);
    const kid = s("k", "question", later, { parentId: "p" });
    expect(waitsSince(row({ status: "working" }, [kid]))).toBe(later);
    const refused: Course = {
      steps: [{ id: "merge", state: "refused", round: 1, at: later }],
    };
    expect(waitsSince(row({ course: refused }))).toBe(later);
    const rev = s("r", "done", later, {
      kind: "spec",
      revisionOf: "p",
      asksOwner: true,
    });
    expect(waitsSince(row({}, [rev]))).toBe(later);
  });
});
