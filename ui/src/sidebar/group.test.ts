import type { Project, SessionStatus, SessionSummary } from "../api/types.gen";
import { SESSION_STATUS_VALUES } from "../api/types.gen";
import {
  groupByProject,
  groupSessions,
  isGrouping,
  lastUse,
  orderSessions,
  sectionOf,
} from "./group";
import { applyAnswer, applyAppEvent } from "./useSessions";

function s(id: string, status: SessionStatus, at: string): SessionSummary {
  return {
    id,
    projectId: "p",
    title: id,
    provider: "claude",
    model: "m",
    mode: "ask",
    status,
    unseen: false,
    repos: [],
    branch: "b",
    lastActivityAt: at,
    createdAt: at,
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
      sandbox: { state: "warm" },
      createdAt: "2026-11-26T10:00:00Z",
      defaultModel: "",
    });
    const at = (id: string, projectId: string, t: string) => ({
      ...s(id, "idle", t),
      projectId,
    });
    const got = groupByProject(
      [
        at("a1", "pa", "2026-11-26T10:00:00Z"),
        at("x", "gone", "2026-11-26T10:00:00Z"),
        at("b1", "pb", "2026-11-26T10:00:00Z"),
        at("a2", "pa", "2026-11-26T12:00:00Z"),
      ],
      [proj("pb", "beta"), proj("pa", "alpha"), proj("pc", "empty")],
    );
    expect(
      got.map((g) => [g.projectId, g.name, g.sessions.map((x) => x.id)]),
    ).toEqual([
      ["pb", "beta", ["b1"]],
      ["pa", "alpha", ["a2", "a1"]],
      ["pc", "empty", []],
      [null, undefined, ["x"]],
    ]);
    expect(got[2].project?.sandbox.state).toBe("warm");
    // Without sessions of unknown projects there is no "Other".
    expect(
      groupByProject([], [proj("pc", "empty")]).map((g) => g.projectId),
    ).toEqual(["pc"]);
  });

  it("knows when each project was last worked in", () => {
    const proj = (id: string, lastUsedAt?: string): Project => ({
      id,
      name: id,
      repos: [],
      sandbox: { state: "warm", lastUsedAt },
      createdAt: "2026-11-26T10:00:00Z",
      defaultModel: "",
    });
    const at = (id: string, projectId: string, t: string) => ({
      ...s(id, "idle", t),
      projectId,
    });
    const got = lastUse(
      [
        at("a1", "pa", "2026-11-26T10:00:00Z"),
        at("a2", "pa", "2026-11-26T12:00:00Z"),
        at("b1", "pb", "2026-11-20T10:00:00Z"),
        at("bad", "pd", "not a time"),
      ],
      [
        proj("pa", "2026-11-25T10:00:00Z"),
        proj("pb", "2026-11-27T10:00:00Z"),
        proj("pc"),
        proj("pd"),
      ],
    );
    expect(got.get("pa")).toBe(Date.parse("2026-11-26T12:00:00Z"));
    expect(got.get("pb")).toBe(Date.parse("2026-11-27T10:00:00Z"));
    expect(got.has("pc")).toBe(false);
    expect(got.has("pd")).toBe(false);
  });

  it("accepts only the two groupings", () => {
    expect(isGrouping("status")).toBe(true);
    expect(isGrouping("project")).toBe(true);
    expect(isGrouping("repo")).toBe(false);
    expect(isGrouping(null)).toBe(false);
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

  it("puts a sandbox's new state on its project", () => {
    const p = (id: string) => ({
      id,
      name: id,
      repos: [],
      sandbox: { state: "setup" as const },
      createdAt: "2026-11-26T10:00:00Z",
      defaultModel: "",
    });
    const lists = { sessions: [], projects: [p("p1"), p("p2")] };
    expect(
      applyAppEvent(lists, { kind: "sandbox.updated", projectId: "p1" }),
    ).toBe(lists);
    const next = applyAppEvent(lists, {
      kind: "sandbox.updated",
      projectId: "p1",
      sandbox: { state: "warm" },
    });
    expect(next.projects.map((x) => x.sandbox.state)).toEqual([
      "warm",
      "setup",
    ]);
  });
});

describe("applyAnswer", () => {
  const p = (state: "setup" | "failed") => ({
    id: "p1",
    name: "apps",
    repos: [],
    sandbox: { state },
    createdAt: "2026-11-26T10:00:00Z",
    defaultModel: "",
  });

  it("never sets a project back to an answer's older state", () => {
    // The stream showed failed before the creation's answer (setup) came back.
    const lists = { sessions: [], projects: [p("failed")] };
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
        projectId: "p1",
        sandbox: { state: "setup" },
      }),
    ).toBe(lists);
  });

  it("takes a known project's new name, not its sandbox", () => {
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
