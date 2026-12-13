import type { Project, SessionStatus, SessionSummary } from "../api/types.gen";
import { SESSION_STATUS_VALUES } from "../api/types.gen";
import {
  buildRow,
  busyChild,
  byLastUse,
  cutRows,
  family,
  layoutByProject,
  layoutByStatus,
  nest,
  orderSessions,
  rowSection,
  rowStatus,
  sectionOf,
  shelved,
  type Row,
} from "./group";
import { applyAnswer, applyAppEvent } from "./useSessions";

function s(
  id: string,
  status: SessionStatus,
  at: string,
  extra: Partial<
    Pick<
      SessionSummary,
      "parentId" | "pinned" | "settled" | "projectId" | "unseen"
    >
  > = {},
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
    expect(orderSessions(list).map((x) => x.id)).toEqual([
      "pin",
      "ask",
      "run",
      "done-new",
      "done-old",
      "idle",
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
  it("nests children under their main session, newest first; orphans nowhere", () => {
    const got = nest([
      s("c1", "idle", "2026-11-26T09:00:00Z", { parentId: "p" }),
      s("p", "idle", "2026-11-26T08:00:00Z"),
      s("c2", "idle", "2026-11-26T10:00:00Z", { parentId: "p" }),
      s("o", "question", "2026-11-26T09:00:00Z", { parentId: "elsewhere" }),
    ]);
    expect(ids(got)).toEqual([["p", ["c2", "c1"]]]);
  });

  describe("builds from a spec", () => {
    const at = "2026-11-26T08:00:00Z";
    const spec = (extra: Partial<SessionSummary> = {}) => ({
      ...s("sp", "idle", at),
      kind: "spec" as const,
      specApprovedAt: at,
      ...extra,
    });
    const build = (extra: Partial<SessionSummary> = {}) => ({
      ...s("b", "idle", "2026-11-26T09:00:00Z"),
      specId: "sp",
      ...extra,
    });

    it("nests a build under its listed spec", () => {
      expect(ids(nest([build(), spec()]))).toEqual([["sp", ["b"]]]);
    });

    it.each([
      ["its spec is not listed", [build()]],
      ["its spec is archived", [build(), spec({ archivedAt: at })]],
      ["it is pinned alone", [build({ pinned: true }), spec()]],
      ["it is set aside alone", [build({ settled: true }), spec()]],
      ["its spec is set aside alone", [build(), spec({ settled: true })]],
    ])("keeps a build a row of its own when %s", (_, list) => {
      expect(ids(nest(list)).find(([id]) => id === "b")).toEqual(["b", []]);
    });

    it("goes with a pinned spec", () => {
      expect(ids(nest([build(), spec({ pinned: true })]))).toEqual([
        ["sp", ["b"]],
      ]);
    });

    it("raises its spec's section, by how it ended too", () => {
      const rowOf = (b: SessionSummary) => nest([spec(), b])[0];
      expect(rowSection(rowOf(build({ status: "approval" })))).toBe("needs");
      expect(rowSection(rowOf(build({ status: "done", unseen: true })))).toBe(
        "done",
      );
      expect(rowSection(rowOf(build({ status: "done" })))).toBe("idle");
    });

    it("shelves a nested build with its spec", () => {
      const list = [spec({ settled: true }), build({ settled: true })];
      const onShelf = shelved(list);
      expect(onShelf(list[1])).toBe(true);
    });

    // A session the build started (an implementer, a reviewer).
    const started = (status: SessionStatus, id = "c") =>
      s(id, status, "2026-11-26T10:00:00Z", { parentId: "b" });

    it("keeps the sessions a nested build started under it", () => {
      const [row] = nest([started("idle"), build(), spec()]);
      expect(ids([row])).toEqual([["sp", ["b"]]]);
      const b = buildRow(row, row.children[0]);
      expect(ids([b])).toEqual([["b", ["c"]]]);
      expect(family(row).map((x) => x.id)).toEqual(["b", "c"]);
    });

    it("keeps a top-level build's started sessions as its children", () => {
      expect(ids(nest([started("idle"), build()]))).toEqual([["b", ["c"]]]);
    });

    it("raises its spec's row by what a nested build started", () => {
      const rowOf = (c: SessionSummary) => nest([spec(), build(), c])[0];
      expect(rowSection(rowOf(started("approval")))).toBe("needs");
      expect(rowSection(rowOf(started("working")))).toBe("working");
      expect(rowSection(rowOf(started("done")))).toBe("idle");
      // Folded, the spec's row shows the one that waits for the owner.
      const row = rowOf(started("question"));
      expect(rowStatus(row)).toBe("question");
      expect(busyChild(row)?.child.id).toBe("c");
    });

    it("keeps a spec off the shelf while a nested build's session runs", () => {
      const list = [
        spec({ settled: true }),
        build({ settled: true }),
        started("working"),
      ];
      expect(shelved(list)(list[0])).toBe(false);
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

  it("lays out by status: pinned only in pinned", () => {
    const got = layoutByStatus(list);
    expect(ids(got.pinned)).toEqual([["pin", []]]);
    expect(ids(got.sections.working)).toEqual([["op", ["op-child"]]]);
    expect(ids(got.sections.idle)).toEqual([
      ["lost", []],
      ["quiet", []],
    ]);
  });

  it("lays out by project: empty project kept, unknown project last", () => {
    const got = layoutByProject(list, [proj("pb"), proj("p"), proj("pc")]);
    expect(
      got.projects.map((g) => [g.projectId, ids(g.sessions), g.open]),
    ).toEqual([
      ["pb", [["quiet", []]], 1],
      ["p", [["op", ["op-child"]]], 2],
      ["pc", [], 0],
      [null, [["lost", []]], 1],
    ]);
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
