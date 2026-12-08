import type { Project, SessionStatus, SessionSummary } from "../api/types.gen";
import { SESSION_STATUS_VALUES } from "../api/types.gen";
import {
  byLastUse,
  countSessions,
  cutRows,
  groupSessions,
  isGrouping,
  isPinned,
  isSettled,
  lastUse,
  layoutByProject,
  layoutByStatus,
  nest,
  orderSessions,
  rowSection,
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
    mode: "ask",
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
    expect(sectionOf({ status: "future" as SessionStatus, unseen: true })).toBe(
      "idle",
    );
  });

  it("sorts each section by latest activity and orders the sections", () => {
    const unseen = (x: SessionSummary) => ({ ...x, unseen: true });
    const list = [
      unseen(s("done-old", "done", "2026-11-26T10:00:00Z")),
      s("idle", "idle", "2026-11-26T13:00:00Z"),
      s("ask", "approval", "2026-11-26T09:00:00Z"),
      unseen(s("done-new", "failed", "2026-11-26T12:00:00Z")),
      s("run", "queued", "2026-11-26T08:00:00Z"),
      s("b-tie", "question", "2026-11-26T09:00:00Z"),
      s("seen", "done", "2026-11-26T14:00:00Z"),
    ];
    const g = groupSessions(list);
    expect(g.needs.map((x) => x.id)).toEqual(["ask", "b-tie"]);
    expect(g.done.map((x) => x.id)).toEqual(["done-new", "done-old"]);
    expect(orderSessions(list).map((x) => x.id)).toEqual([
      "ask",
      "b-tie",
      "run",
      "done-new",
      "done-old",
      "seen",
      "idle",
    ]);
  });

  it("groups by project in the list's order, unknown projects last", () => {
    const proj = (id: string, name: string): Project => ({
      id,
      name,
      repos: [],
      setup: { state: "done", repos: [] },
      createdAt: "2026-11-26T10:00:00Z",
      defaultModel: "",
    });
    const at = (id: string, projectId: string, t: string) => ({
      ...s(id, "idle", t),
      projectId,
    });
    const got = layoutByProject(
      [
        at("a1", "pa", "2026-11-26T10:00:00Z"),
        at("x", "gone", "2026-11-26T10:00:00Z"),
        at("b1", "pb", "2026-11-26T10:00:00Z"),
        at("a2", "pa", "2026-11-26T12:00:00Z"),
      ],
      [proj("pb", "beta"), proj("pa", "alpha"), proj("pc", "empty")],
    ).projects;
    expect(
      got.map((g) => [
        g.projectId,
        g.project?.name,
        g.sessions.map((r) => r.session.id),
      ]),
    ).toEqual([
      ["pb", "beta", ["b1"]],
      ["pa", "alpha", ["a2", "a1"]],
      ["pc", "empty", []],
      [null, undefined, ["x"]],
    ]);
    expect(got[2].project?.setup.state).toBe("done");
  });

  it("knows when each project was last worked in", () => {
    const at = (id: string, projectId: string, t: string) => ({
      ...s(id, "idle", t),
      projectId,
    });
    const got = lastUse([
      at("a1", "pa", "2026-11-26T10:00:00Z"),
      at("a2", "pa", "2026-11-26T12:00:00Z"),
      at("b1", "pb", "2026-11-20T10:00:00Z"),
      at("bad", "pd", "not a time"),
    ]);
    expect(got.get("pa")).toBe(Date.parse("2026-11-26T12:00:00Z"));
    expect(got.get("pb")).toBe(Date.parse("2026-11-20T10:00:00Z"));
    expect(got.has("pc")).toBe(false);
    expect(got.has("pd")).toBe(false);
  });

  it("orders projects by last use, else by creation", () => {
    const p = (id: string, createdAt: string): Project => ({
      id,
      name: id,
      repos: [],
      setup: { state: "none", repos: [] },
      createdAt,
      defaultModel: "",
    });
    const used = new Map([
      ["old", Date.parse("2026-11-20T10:00:00Z")],
      ["recent", Date.parse("2026-11-26T10:00:00Z")],
    ]);
    const got = byLastUse(
      [
        p("tie-a", "bad"),
        p("old", "2026-11-01T00:00:00Z"),
        p("fresh", "2026-11-25T00:00:00Z"),
        p("tie-b", "bad"),
        p("recent", "2026-11-01T00:00:00Z"),
      ],
      used,
    );
    expect(got.map((x) => x.id)).toEqual([
      "recent",
      "fresh",
      "old",
      "tie-a",
      "tie-b",
    ]);
  });

  it("accepts only the two groupings", () => {
    expect(isGrouping("status")).toBe(true);
    expect(isGrouping("project")).toBe(true);
    expect(isGrouping("repo")).toBe(false);
    expect(isGrouping(null)).toBe(false);
  });

  it("orders pinned sessions first and leaves settled ones out", () => {
    const list = [
      s("ask", "approval", "2026-11-26T09:00:00Z"),
      s("pin-old", "idle", "2026-11-26T08:00:00Z", { pinned: true }),
      s("gone", "question", "2026-11-26T15:00:00Z", { settled: true }),
      s("pin-new", "working", "2026-11-26T10:00:00Z", { pinned: true }),
      s("idle", "idle", "2026-11-26T13:00:00Z"),
      s("both", "idle", "2026-11-26T14:00:00Z", {
        pinned: true,
        settled: true,
      }),
    ];
    expect(orderSessions(list).map((x) => x.id)).toEqual([
      "pin-new",
      "pin-old",
      "ask",
      "idle",
    ]);
    expect(isPinned(list[1])).toBe(true);
    expect(isPinned(list[0])).toBe(false);
    expect(isSettled(list[2])).toBe(true);
    expect(isSettled({})).toBe(false);
  });
});

const ids = (rows: readonly Row[]) =>
  rows.map((r) => [r.session.id, r.children.map((c) => c.id)]);

describe("nest", () => {
  it("nests a session under a parent in the same list, children by activity", () => {
    const got = nest([
      s("c1", "idle", "2026-11-26T09:00:00Z", { parentId: "p" }),
      s("p", "idle", "2026-11-26T08:00:00Z"),
      s("c2", "idle", "2026-11-26T10:00:00Z", { parentId: "p" }),
      s("x", "idle", "2026-11-26T11:00:00Z"),
    ]);
    expect(ids(got)).toEqual([
      ["p", ["c2", "c1"]],
      ["x", []],
    ]);
  });

  it("keeps a session whose parent is not in the list as a row", () => {
    const got = nest([
      s("c", "idle", "2026-11-26T09:00:00Z", { parentId: "elsewhere" }),
    ]);
    expect(ids(got)).toEqual([["c", []]]);
  });

  it("nests one level deep: a grandchild is a row of its own", () => {
    const got = nest([
      s("p", "idle", "2026-11-26T08:00:00Z"),
      s("c", "idle", "2026-11-26T09:00:00Z", { parentId: "p" }),
      s("g", "idle", "2026-11-26T10:00:00Z", { parentId: "c" }),
    ]);
    expect(ids(got)).toEqual([
      ["p", ["c"]],
      ["g", []],
    ]);
  });

  it("sections a row by its most urgent session", () => {
    const [row] = nest([
      s("p", "idle", "2026-11-26T08:00:00Z"),
      s("c1", "working", "2026-11-26T09:00:00Z", { parentId: "p" }),
      s("c2", "question", "2026-11-26T10:00:00Z", { parentId: "p" }),
    ]);
    expect(rowSection(row)).toBe("needs");
    expect(rowSection({ session: row.session, children: [] })).toBe("idle");
  });
});

describe("shelved", () => {
  const at = "2026-11-26T09:00:00Z";
  const list = [
    s("lead", "done", at, { settled: true }),
    s("open", "idle", at),
    s("idle", "idle", at, { parentId: "lead" }),
    s("done", "done", at, { parentId: "lead" }),
    s("failed", "failed", at, { parentId: "lead" }),
    s("grandkid", "idle", at, { parentId: "done" }),
    s("other", "idle", at, { parentId: "open" }),
    s("lost", "idle", at, { parentId: "elsewhere" }),
    s("self", "idle", at, { parentId: "self" }),
    s("unseen", "done", at, { parentId: "lead", unseen: true }),
    s("unseen-idle", "idle", at, { parentId: "lead", unseen: true }),
    s("working", "working", at, { parentId: "lead" }),
    s("queued", "queued", at, { parentId: "lead" }),
    s("question", "question", at, { parentId: "lead" }),
    s("pinned", "idle", at, { parentId: "lead", pinned: true }),
  ];

  it("holds settled sessions and the quiet, seen children of one", () => {
    expect(list.filter(shelved(list)).map((x) => x.id)).toEqual([
      "lead",
      "idle",
      "done",
      "failed",
    ]);
  });

  it("is what orderSessions leaves out", () => {
    const onShelf = shelved(list);
    expect(
      orderSessions(list)
        .map((x) => x.id)
        .sort(),
    ).toEqual(
      list
        .filter((x) => !onShelf(x))
        .map((x) => x.id)
        .sort(),
    );
    expect(orderSessions(list).map((x) => x.id)).not.toContain("done");
  });
});

describe("layouts", () => {
  const proj = (id: string): Project => ({
    id,
    name: id,
    repos: [],
    setup: { state: "none", repos: [] },
    createdAt: "2026-11-26T10:00:00Z",
    defaultModel: "",
  });
  const list = [
    s("pin", "approval", "2026-11-26T08:00:00Z", { pinned: true }),
    s("pin-child", "idle", "2026-11-26T08:30:00Z", { parentId: "pin" }),
    // A settled parent whose child needs the owner.
    s("sp", "idle", "2026-11-26T09:00:00Z", { settled: true }),
    s("sp-child", "question", "2026-11-26T09:30:00Z", { parentId: "sp" }),
    // Its quiet child.
    s("sp-quiet", "done", "2026-11-26T09:40:00Z", { parentId: "sp" }),
    // A parent whose child is settled.
    s("op", "working", "2026-11-26T10:00:00Z"),
    s("op-child", "idle", "2026-11-26T10:30:00Z", {
      parentId: "op",
      settled: true,
    }),
    s("quiet", "idle", "2026-11-26T11:00:00Z", { projectId: "pb" }),
    s("lost", "idle", "2026-11-26T12:00:00Z", { projectId: "gone" }),
  ];

  it("lays out by status: pinned only in pinned, settled apart", () => {
    const got = layoutByStatus(list);
    // A child that is not pinned stays in its section, as orderSessions
    // lists it.
    expect(ids(got.pinned)).toEqual([["pin", []]]);
    expect(ids(got.sections.needs)).toEqual([["sp-child", []]]);
    expect(ids(got.sections.working)).toEqual([["op", []]]);
    expect(ids(got.sections.done)).toEqual([]);
    expect(ids(got.sections.idle)).toEqual([
      ["lost", []],
      ["quiet", []],
      ["pin-child", []],
    ]);
    expect(ids(got.settled)).toEqual([
      ["op-child", []],
      ["sp", ["sp-quiet"]],
    ]);
  });

  it("lays out by project: empty project kept, unknown project last", () => {
    const got = layoutByProject(list, [proj("pb"), proj("p"), proj("pc")]);
    expect(ids(got.pinned)).toEqual([["pin", []]]);
    expect(
      got.projects.map((g) => [
        g.projectId,
        g.project?.id,
        ids(g.sessions),
        g.open,
      ]),
    ).toEqual([
      ["pb", "pb", [["quiet", []]], 1],
      [
        "p",
        "p",
        [
          ["op", []],
          ["sp-child", []],
          ["pin-child", []],
        ],
        4,
      ],
      ["pc", "pc", [], 0],
      [null, undefined, [["lost", []]], 1],
    ]);
    expect(ids(got.settled)).toEqual([
      ["op-child", []],
      ["sp", ["sp-quiet"]],
    ]);
    expect(
      layoutByProject([], [proj("pc")]).projects.map((g) => g.projectId),
    ).toEqual(["pc"]);
  });

  it("keeps every other child of a settled parent a row of its own", () => {
    const kid = (id: string, status: SessionStatus, extra = {}) =>
      s(id, status, "2026-11-26T09:00:00Z", { parentId: "lead", ...extra });
    const list = [
      s("lead", "done", "2026-11-26T08:00:00Z", { settled: true }),
      kid("fresh", "done", { unseen: true }),
      kid("busy", "working"),
      kid("asks", "question"),
      kid("pinned", "done", { pinned: true }),
    ];
    const got = layoutByStatus(list);
    expect(ids(got.pinned)).toEqual([["pinned", []]]);
    expect(ids(got.sections.done)).toEqual([["fresh", []]]);
    expect(ids(got.sections.working)).toEqual([["busy", []]]);
    expect(ids(got.sections.needs)).toEqual([["asks", []]]);
    expect(ids(got.settled)).toEqual([["lead", []]]);
    const byProject = layoutByProject(list, [proj("p")]);
    expect(ids(byProject.pinned)).toEqual([["pinned", []]]);
    expect(ids(byProject.projects[0].sessions)).toEqual([
      ["asks", []],
      ["busy", []],
      ["fresh", []],
    ]);
    expect(ids(byProject.settled)).toEqual([["lead", []]]);
  });

  it("counts a quiet child of a settled parent on the shelf, not as open", () => {
    const list = [
      s("lead", "done", "2026-11-26T08:00:00Z", { settled: true }),
      s("kid", "done", "2026-11-26T09:00:00Z", { parentId: "lead" }),
    ];
    const got = layoutByStatus(list);
    expect(countSessions(got.settled)).toBe(2);
    expect(countSessions(got.sections.idle)).toBe(0);
    const byProject = layoutByProject(list, [proj("p")]);
    expect(countSessions(byProject.settled)).toBe(2);
    expect(byProject.projects[0].open).toBe(0);
    expect(byProject.projects[0].sessions).toEqual([]);
  });

  it("nests the same child under its parent in the open list once that is back", () => {
    const list = [
      s("lead", "done", "2026-11-26T08:00:00Z"),
      s("kid", "done", "2026-11-26T09:00:00Z", { parentId: "lead" }),
    ];
    const got = layoutByStatus(list);
    expect(ids(got.sections.idle)).toEqual([["lead", ["kid"]]]);
    expect(got.settled).toEqual([]);
    const byProject = layoutByProject(list, [proj("p")]);
    expect(ids(byProject.projects[0].sessions)).toEqual([["lead", ["kid"]]]);
    expect(byProject.projects[0].open).toBe(2);
  });

  it("makes a pinned child a row of its own in Pinned, its parent stays", () => {
    const two = [
      s("parent", "working", "2026-11-26T08:00:00Z"),
      s("kid", "idle", "2026-11-26T09:00:00Z", {
        parentId: "parent",
        pinned: true,
      }),
      s("kid2", "idle", "2026-11-26T10:00:00Z", { parentId: "parent" }),
    ];
    const byStatus = layoutByStatus(two);
    expect(ids(byStatus.pinned)).toEqual([["kid", []]]);
    expect(ids(byStatus.sections.working)).toEqual([["parent", ["kid2"]]]);
    // The same order as the rail's and the default selection's.
    expect(orderSessions(two).map((x) => x.id)).toEqual([
      "kid",
      "parent",
      "kid2",
    ]);
    const byProject = layoutByProject(two, [proj("p")]);
    expect(ids(byProject.pinned)).toEqual([["kid", []]]);
    expect(ids(byProject.projects[0].sessions)).toEqual([["parent", ["kid2"]]]);
  });

  it("keeps a project whose open sessions are all pinned out of the idle ones", () => {
    const got = layoutByProject(
      [
        s("pinned", "idle", "2026-11-26T08:00:00Z", { pinned: true }),
        s("aside", "idle", "2026-11-26T08:00:00Z", {
          projectId: "q",
          settled: true,
        }),
        s("ghost", "idle", "2026-11-26T08:00:00Z", {
          projectId: "gone",
          pinned: true,
        }),
      ],
      [proj("p"), proj("q")],
    );
    expect(
      got.projects.map((g) => [g.projectId, g.sessions.length, g.open]),
    ).toEqual([
      ["p", 0, 1],
      ["q", 0, 0],
      [null, 0, 1],
    ]);
  });
});

describe("countSessions", () => {
  it("counts each row's session and its children", () => {
    const rows = nest([
      s("p", "idle", "2026-11-26T08:00:00Z"),
      s("c1", "idle", "2026-11-26T09:00:00Z", { parentId: "p" }),
      s("c2", "idle", "2026-11-26T10:00:00Z", { parentId: "p" }),
      s("x", "idle", "2026-11-26T11:00:00Z"),
    ]);
    expect(rows).toHaveLength(2);
    expect(countSessions(rows)).toBe(4);
    expect(countSessions([])).toBe(0);
  });
});

describe("cutRows", () => {
  const row = (id: string, status: SessionStatus, children: string[] = []) => ({
    session: s(id, status, "2026-11-26T10:00:00Z"),
    children: children.map((c) => s(c, "idle", "2026-11-26T10:00:00Z")),
  });
  const shownIds = (r: { shown: Row[] }) => r.shown.map((x) => x.session.id);

  it("shows every loud row, quiet ones only up to the limit, in order", () => {
    const rows = [
      row("q1", "idle"),
      row("w1", "working"),
      row("q2", "idle"),
      row("n1", "approval"),
      row("q3", "idle"),
      row("w2", "queued"),
    ];
    const got = cutRows(rows, undefined, 3);
    expect(shownIds(got)).toEqual(["w1", "n1", "w2"]);
    expect(got.hidden).toBe(3);
    const roomy = cutRows(rows, undefined, 5);
    expect(shownIds(roomy)).toEqual(["q1", "w1", "q2", "n1", "w2"]);
    expect(roomy.hidden).toBe(1);
  });

  it("always shows the selected session's row", () => {
    const rows = [
      row("q1", "idle"),
      row("q2", "idle"),
      row("q3", "idle", ["q3-child"]),
      row("q4", "idle"),
    ];
    const got = cutRows(rows, "q3-child", 2);
    expect(shownIds(got)).toEqual(["q1", "q3"]);
    expect(got.hidden).toBe(2);
    expect(shownIds(cutRows(rows, "q4", 1))).toEqual(["q4"]);
    expect(cutRows(rows, undefined).hidden).toBe(0);
  });
});

describe("applyAppEvent", () => {
  const base = {
    sessions: [s("a", "idle", "2026-11-26T10:00:00Z")],
    projects: [],
  };

  it("leaves the lists alone for events without a payload or other kinds", () => {
    expect(applyAppEvent(base, { kind: "session.updated" })).toBe(base);
    expect(applyAppEvent(base, { kind: "project.updated" })).toBe(base);
    expect(applyAppEvent(base, { kind: "connections.updated" })).toBe(base);
  });

  it("replaces a known session in place", () => {
    const next = applyAppEvent(base, {
      kind: "session.updated",
      session: { ...base.sessions[0], title: "renamed" },
    });
    expect(next.sessions).toHaveLength(1);
    expect(next.sessions[0].title).toBe("renamed");
  });

  it("keeps the one sandbox's new state", () => {
    const lists = { sessions: [], projects: [] };
    expect(applyAppEvent(lists, { kind: "sandbox.updated" })).toBe(lists);
    const next = applyAppEvent(lists, {
      kind: "sandbox.updated",
      sandbox: { state: "warm" },
    });
    expect(next.sandbox).toEqual({ state: "warm" });
    expect(next.projects).toBe(lists.projects);
  });
});

describe("applyAnswer", () => {
  // "setup" is an answer's older setup state, "failed" the stream's newer.
  const p = (state: "setup" | "failed") => ({
    id: "p1",
    name: "apps",
    repos: [],
    setup: {
      state: state === "setup" ? ("running" as const) : ("failed" as const),
      repos: [],
    },
    createdAt: "2026-11-26T10:00:00Z",
    defaultModel: "",
  });

  it("never sets a project or the sandbox back to an answer's older state", () => {
    // The stream showed failed before the creation's answer (running) came
    // back.
    const lists = {
      sessions: [],
      projects: [p("failed")],
      sandbox: { state: "warm" as const },
    };
    expect(
      applyAnswer(lists, {
        kind: "project.updated",
        projectId: "p1",
        project: p("setup"),
      }),
    ).toBe(lists);
    expect(
      applyAnswer(lists, {
        kind: "sandbox.updated",
        sandbox: { state: "setup" },
      }),
    ).toBe(lists);
  });

  it("takes a known project's new name, not its setup state", () => {
    const lists = { sessions: [], projects: [p("failed")] };
    const renamed = applyAnswer(lists, {
      kind: "project.updated",
      projectId: "p1",
      project: { ...p("setup"), name: "tools" },
    });
    expect(renamed.projects).toEqual([{ ...p("failed"), name: "tools" }]);
  });

  it("takes only the fields the answer's request set", () => {
    // The stream showed another tab's default (sonnet) and name (lab).
    const lists = {
      sessions: [],
      projects: [{ ...p("failed"), name: "lab", defaultModel: "sonnet" }],
    };
    // A rename's answer read before the other tab's default changed.
    const renamed = applyAnswer(lists, {
      kind: "project.updated",
      projectId: "p1",
      project: { ...p("setup"), name: "tools" },
      set: ["name"],
    });
    expect(renamed.projects).toEqual([
      { ...p("failed"), name: "tools", defaultModel: "sonnet" },
    ]);
    // A default's answer read before the other tab's rename.
    const changed = applyAnswer(lists, {
      kind: "project.updated",
      projectId: "p1",
      project: { ...p("setup"), defaultModel: "opus" },
      set: ["defaultModel"],
    });
    expect(changed.projects).toEqual([
      { ...p("failed"), name: "lab", defaultModel: "opus" },
    ]);
    // The set fields unchanged: the lists stay the same object.
    expect(
      applyAnswer(changed, {
        kind: "project.updated",
        projectId: "p1",
        project: { ...p("setup"), name: "other", defaultModel: "opus" },
        set: ["defaultModel"],
      }),
    ).toBe(changed);
    expect(
      applyAnswer(changed, {
        kind: "project.updated",
        projectId: "p1",
        project: { ...p("setup"), name: "lab", defaultModel: "" },
      }),
    ).toBe(changed);
  });

  it("leaves a set field the stream has changed since the request", () => {
    const lists = {
      sessions: [],
      projects: [{ ...p("failed"), defaultModel: "sonnet" }],
    };
    const answer = (was: string | undefined) =>
      applyAnswer(lists, {
        kind: "project.updated",
        projectId: "p1",
        project: { ...p("setup"), defaultModel: "opus" },
        set: ["defaultModel"],
        was: was === undefined ? undefined : { defaultModel: was },
      });
    // The list still holds what the request saw: the answer applies.
    expect(answer("sonnet").projects).toEqual([
      { ...p("failed"), defaultModel: "opus" },
    ]);
    // The stream showed another tab's choice (sonnet) after the request saw
    // none: the stream's value stays.
    expect(answer("")).toBe(lists);
    // No was: applied as before.
    expect(answer(undefined).projects).toEqual([
      { ...p("failed"), defaultModel: "opus" },
    ]);
    // A rename's was is checked the same way.
    expect(
      applyAnswer(lists, {
        kind: "project.updated",
        projectId: "p1",
        project: { ...p("setup"), name: "tools" },
        set: ["name"],
        was: { name: "old" },
      }),
    ).toBe(lists);
  });

  it("adds a created project and applies removals", () => {
    const empty = {
      sessions: [s("a", "idle", "2026-11-26T10:00:00Z")],
      projects: [],
    };
    const added = applyAnswer(empty, {
      kind: "project.updated",
      projectId: "p1",
      project: p("setup"),
    });
    expect(added.projects.map((x) => x.id)).toEqual(["p1"]);
    expect(
      applyAnswer(added, { kind: "project.removed", projectId: "p1" }).projects,
    ).toEqual([]);
    expect(
      applyAnswer(added, { kind: "session.removed", sessionId: "a" }).sessions,
    ).toEqual([]);
  });

  it("adds a started session but never sets a known one back", () => {
    const lists = {
      sessions: [s("a", "working", "2026-11-26T10:00:00Z")],
      projects: [],
    };
    const stale = s("a", "idle", "2026-11-26T09:00:00Z");
    expect(
      applyAnswer(lists, {
        kind: "session.updated",
        sessionId: "a",
        session: stale,
      }),
    ).toBe(lists);
    expect(
      applyAnswer(lists, { kind: "session.updated", sessionId: "b" }),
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
