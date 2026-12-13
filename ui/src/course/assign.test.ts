import type { Course, CourseSpan, CourseStep } from "../api/types.gen";
import type {
  ActivityRow,
  FoldItem,
  TextItem,
  TimelineItem,
  UserItem,
} from "../timeline/fold";
import { assign, cycleOf, talks, type Pieces } from "./assign";

const step = (
  id: CourseStep["id"],
  state: CourseStep["state"] = "done",
): CourseStep => ({ id, state, round: 1 });

const span = (
  s: CourseStep["id"],
  seq: number,
  at = "2026-12-12T08:00:00Z",
  end?: string,
): CourseSpan => ({ step: s, seq, at, ...(end && { end }) });

const course = (steps: CourseStep[], spans: CourseSpan[]): Course => ({
  steps,
  spans,
});

const user = (
  key: string,
  seq?: number,
  ts = "2026-12-12T08:00:00Z",
): UserItem => ({
  type: "user",
  key,
  text: key,
  ts,
  origin: "user",
  ...(seq !== undefined && { seq }),
});

const text = (key: string, seq?: number): TextItem => ({
  type: "text",
  key,
  text: key,
  live: false,
  ...(seq !== undefined && { seq }),
});

const row = (key: string, seq?: number): ActivityRow => ({
  type: "thought",
  key,
  text: key,
  ...(seq !== undefined && { seq }),
});

const fold = (
  key: string,
  rows: ActivityRow[],
  more: Partial<FoldItem> = {},
): FoldItem => ({
  type: "fold",
  key,
  running: false,
  latest: true,
  rows,
  seq: rows[0]?.seq,
  ...more,
});

const keys = (items: TimelineItem[]) => items.map((i) => i.key);

// By station id, the keys of its items.
const by = (items: TimelineItem[], c: Course, pieces?: Pieces) => {
  const out = assign(items, c, pieces);
  return {
    earlier: keys(out.earlier),
    ...Object.fromEntries(out.stations.map((s) => [s.step.id, keys(s.items)])),
  } as Record<string, string[]>;
};

const build = [step("plan"), step("units"), step("code_review"), step("gate")];

describe("assign", () => {
  it("lists every step of the course, with its spans, items or not", () => {
    const c = course(build, [span("plan", 10), span("units", 20)]);
    const out = assign([text("a", 12)], c);
    expect(out.stations.map((s) => s.step.id)).toEqual([
      "plan",
      "units",
      "code_review",
      "gate",
    ]);
    expect(out.stations[1].spans).toEqual([span("units", 20)]);
    expect(out.stations[3].items).toEqual([]);
  });

  it("puts an item into the span begun last at or before its seq", () => {
    const c = course(build, [span("plan", 10), span("units", 20)]);
    expect(
      by([text("a", 10), text("b", 19), text("c", 20), text("d", 25)], c),
    ).toMatchObject({ plan: ["a", "b"], units: ["c", "d"] });
  });

  it("puts an item without a seq where the one before it went", () => {
    const c = course(build, [span("plan", 10), span("units", 20)]);
    expect(
      by([text("a", 15), text("b"), text("c", 21), text("d")], c),
    ).toMatchObject({ plan: ["a", "b"], units: ["c", "d"] });
  });

  it("lets an owner message sent between stations lead into the next, with what follows it", () => {
    // Gate ended at 08:10; the owner's message after it leads into Merge
    // with the rows before the merge command.
    const c = course(
      [step("gate"), step("merge"), step("release")],
      [
        span("gate", 10, "2026-12-12T08:00:00Z", "2026-12-12T08:10:00Z"),
        span("merge", 20, "2026-12-12T08:20:00Z", "2026-12-12T08:20:04Z"),
        span("release", 30, "2026-12-12T08:21:00Z", "2026-12-12T08:21:02Z"),
      ],
    );
    const go = user("go", 15, "2026-12-12T08:15:00Z");
    expect(
      by(
        [
          user("push", 5, "2026-12-12T07:59:00Z"),
          text("g", 11),
          go,
          fold("turn", [row("look", 16), row("merge", 20), row("rel", 30)]),
          text("done", 33),
        ],
        c,
      ),
    ).toMatchObject({
      gate: ["push", "g"],
      merge: ["go", "turn"],
      release: ["turn@30", "done"],
    });
    // Without a next span the message stays where rule 1 puts it.
    expect(
      by(
        [user("push", 5), text("g", 11), go],
        course(
          [step("gate")],
          [span("gate", 10, "2026-12-12T08:00:00Z", "2026-12-12T08:10:00Z")],
        ),
      ),
    ).toMatchObject({ gate: ["push", "g", "go"] });
  });

  it("gives what came after the last span's end to the later station the course stands at", () => {
    // The gate passed at 08:10; the merge waits on the owner, no span yet.
    const c = course(
      [step("gate"), step("merge", "pending"), step("release", "pending")],
      [span("gate", 10, "2026-12-12T08:00:00Z", "2026-12-12T08:10:00Z")],
    );
    const timed = (key: string, seq: number, startedAt: string) =>
      ({ ...row(key, seq), type: "tool", startedAt }) as unknown as ActivityRow;
    const out = assign(
      [
        user("push", 5, "2026-12-12T07:59:00Z"),
        fold("turn", [
          timed("push", 10, "2026-12-12T08:00:00Z"),
          timed("view", 14, "2026-12-12T08:10:05Z"),
        ]),
        text("merge?", 16),
      ],
      c,
    );
    const by = Object.fromEntries(
      out.stations.map((s) => [s.step.id, keys(s.items)]),
    );
    expect(by).toEqual({
      gate: ["push", "turn"],
      merge: ["turn@14", "merge?"],
      release: [],
    });
    // No pass of its own: its spans and passes stay empty.
    expect(out.stations[1].spans).toEqual([]);
    expect(out.stations[1].passes).toEqual([]);
    // The course standing at the gate's own station: nothing moves.
    const at = course(
      [step("gate", "running"), step("merge", "pending")],
      [span("gate", 10, "2026-12-12T08:00:00Z", "2026-12-12T08:10:00Z")],
    );
    expect(
      assign([user("push", 5), text("merge?", 16)], at).stations[0].items,
    ).toHaveLength(2);
  });

  it("lets the agent's text after a station's work lead into the station the course stands at", () => {
    // The mock was built, its texts announce the review that waits now.
    const c = course(
      [step("mock"), step("mock_review", "running")],
      [span("mock", 10), span("mock_review", 20)],
    );
    expect(
      by(
        [
          user("go", 5),
          fold("build", [row("w", 11)]),
          text("up", 18),
          text("look", 19),
        ],
        c,
      ),
    ).toMatchObject({ mock: ["go", "build"], mock_review: ["up", "look"] });
    // Without work before it the text answers the owner where it is; a
    // station the course does not stand at keeps its texts.
    expect(by([user("go", 5), text("up", 18)], c)).toMatchObject({
      mock: ["go", "up"],
    });
    const past = course(
      [step("mock"), step("mock_review"), step("plan", "running")],
      [span("mock", 10), span("mock_review", 20), span("plan", 30)],
    );
    expect(
      by([user("go", 5), fold("build", [row("w", 11)]), text("up", 18)], past),
    ).toMatchObject({ mock: ["go", "build", "up"] });
  });

  it("keeps an owner message in a station still open at its time, the reply with it", () => {
    // Mock review waits for the owner; it ends only with the plan proposed
    // later. The answer and the agent's reply stay in Mock review.
    const c = course(
      [step("mock_review"), step("plan_check"), step("plan")],
      [
        span("mock_review", 10, "2026-12-12T08:00:00Z", "2026-12-12T08:30:00Z"),
        span("plan_check", 20, "2026-12-12T08:20:00Z", "2026-12-12T08:25:00Z"),
        span("plan", 30, "2026-12-12T08:29:00Z"),
      ],
    );
    expect(
      by(
        [
          user("go", 5),
          text("look", 11),
          user("right", 15, "2026-12-12T08:10:00Z"),
          text("writing", 16),
          text("check", 21),
          text("plan", 31),
        ],
        c,
      ),
    ).toMatchObject({
      mock_review: ["go", "look", "right", "writing"],
      plan_check: ["check"],
      plan: ["plan"],
    });
    // An interjection while units run stays in the units; so does one into
    // a span with no end at all.
    const units = course(build, [
      span("units", 10, "2026-12-12T08:00:00Z"),
      span("code_review", 20),
    ]);
    expect(
      by(
        [user("go", 5), text("a", 11), user("also", 12), text("b", 13)],
        units,
      ),
    ).toMatchObject({ units: ["go", "a", "also", "b"], code_review: [] });
  });

  it("gives the first span what came from the last owner message before it", () => {
    const c = course(build, [span("plan", 10), span("units", 20)]);
    expect(
      by(
        [
          user("old", 1),
          text("a", 2),
          user("go", 5),
          text("b", 6),
          text("c", 11),
        ],
        c,
      ),
    ).toMatchObject({ earlier: ["old", "a"], plan: ["go", "b", "c"] });
    // No owner message before it: all before it is earlier.
    expect(by([text("a", 2), text("b", 11)], c)).toMatchObject({
      earlier: ["a"],
      plan: ["b"],
    });
  });

  it("gives the first station all before the first span in the first cycle, in no pass", () => {
    // The plan is checked before it is proposed: plan_check's span comes
    // first, the plan's only at the proposal.
    const c = course(
      [step("plan", "running"), step("plan_check"), step("units", "pending")],
      [span("plan_check", 10), span("plan", 20)],
    );
    const items = [
      user("ask", 1),
      fold("fold:2", [row("r1", 2), row("r2", 4), row("r3", 11)]),
      user("steer", 3),
      text("a", 5),
      text("check", 12),
      text("plan", 21),
    ];
    const out = assign(items, c, new Map(), true);
    expect(keys(out.earlier)).toEqual([]);
    const [plan, check] = out.stations;
    expect(keys(plan.items)).toEqual(["ask", "fold:2", "steer", "a", "plan"]);
    expect(plan.passes.map((p) => keys(p.items))).toEqual([["plan"]]);
    expect(keys(check.items)).toEqual(["fold:2@10", "check"]);
    // The same log without the flag: the last owner message cuts.
    expect(by(items, c).earlier).toEqual(["ask", "fold:2"]);
  });

  it("gives a first cycle's lead to the first span's station when the plan never ran", () => {
    const c = course(
      [step("plan", "pending"), step("units", "running")],
      [span("units", 10)],
    );
    const out = assign(
      [user("ask", 1), text("a", 2), user("more", 5), text("b", 11)],
      c,
      new Map(),
      true,
    );
    expect(keys(out.earlier)).toEqual([]);
    expect(keys(out.stations[0].items)).toEqual([]);
    expect(keys(out.stations[1].items)).toEqual(["ask", "a", "more", "b"]);
    expect(out.stations[1].passes.map((p) => keys(p.items))).toEqual([["b"]]);
  });

  it("keeps the fallback when a plan came before the first span (a new plan after an approval)", () => {
    const c = course(
      [step("plan", "running"), step("plan_check", "done")],
      [span("plan_check", 10), span("plan", 20)],
    );
    const planA: TimelineItem = {
      type: "plan",
      key: "planA",
      seq: 3,
    } as unknown as TimelineItem;
    const out = assign(
      [user("ask", 1), planA, user("again", 5), text("c", 11)],
      c,
      new Map(),
      true,
    );
    expect(keys(out.earlier)).toEqual(["ask", "planA"]);
  });

  it("splits a work group where a span begins, the clock on the last piece", () => {
    const c = course(build, [
      span("plan", 1),
      span("units", 10),
      span("code_review", 20),
      span("gate", 30),
    ]);
    const group = fold(
      "fold:9",
      [row("r1", 9), row("r2", 12), row("r3"), row("r4", 22), row("r5", 31)],
      {
        running: true,
        startedAt: "2026-12-12T08:00:00Z",
        selfStarted: true,
      },
    );
    const out = assign([user("u", 0), group], c);
    const pieces = out.stations.flatMap((s) =>
      s.items.filter((i): i is FoldItem => i.type === "fold"),
    );
    expect(pieces.map((p) => [p.key, p.rows.map((r) => r.key)])).toEqual([
      ["fold:9", ["r1"]],
      ["fold:9@10", ["r2", "r3"]],
      ["fold:9@20", ["r4"]],
      ["fold:9@30", ["r5"]],
    ]);
    expect(out.stations[0].items[0].key).toBe("u");
    // Earlier pieces: no clock, not running; the turn's start on the first.
    expect(pieces[0]).toMatchObject({ running: false, selfStarted: true });
    expect(pieces[0].startedAt).toBeUndefined();
    expect(pieces[1]).toMatchObject({ running: false, latest: false });
    expect(pieces[1].selfStarted).toBeUndefined();
    expect(pieces[3]).toMatchObject({
      running: true,
      latest: true,
      startedAt: "2026-12-12T08:00:00Z",
    });
    expect(pieces[3].selfStarted).toBeUndefined();
  });

  it("splits one turn's group over units, review and gate", () => {
    const c = course(build, [
      span("units", 10),
      span("code_review", 20),
      span("gate", 30),
    ]);
    const group = fold("turn", [row("a", 11), row("b", 21), row("c", 31)], {
      durationMs: 5000,
      outcome: "completed",
    });
    const out = by([user("go", 5), group], c);
    expect(out).toMatchObject({
      units: ["go", "turn"],
      code_review: ["turn@20"],
      gate: ["turn@30"],
    });
    const gate = assign([user("go", 5), group], c).stations[3]
      .items[0] as FoldItem;
    expect(gate).toMatchObject({ durationMs: 5000, outcome: "completed" });
  });

  it("keeps a group within one span whole, as the same object", () => {
    const c = course(build, [span("units", 10), span("code_review", 20)]);
    const group = fold("g", [row("a", 11), row("b", 12)]);
    const out = assign([user("go", 5), group], c);
    expect(out.stations[1].items[1]).toBe(group);
  });

  it("never moves a row back to an earlier piece", () => {
    const c = course(build, [span("units", 10), span("code_review", 20)]);
    // A row spliced above with an older seq stays in the later piece.
    const out = by(
      [user("go", 5), fold("g", [row("a", 11), row("b", 21), row("c", 12)])],
      c,
    );
    expect(out).toMatchObject({ units: ["go", "g"], code_review: ["g@20"] });
  });

  it("holds a station's second pass with its first, in timeline order", () => {
    const c = course(build, [
      span("units", 10),
      span("code_review", 20),
      span("units", 30),
      span("code_review", 40),
    ]);
    expect(
      by(
        [
          user("go", 5),
          text("u1", 11),
          text("r1", 21),
          text("u2", 31),
          text("r2", 41),
        ],
        c,
      ),
    ).toMatchObject({ units: ["go", "u1", "u2"], code_review: ["r1", "r2"] });
  });

  it("groups a station's items by pass, a split piece and a led message with the pass they went to", () => {
    const c = course(build, [
      span("units", 10),
      span("code_review", 20, "2026-12-12T08:00:00Z", "2026-12-12T08:05:00Z"),
      span("units", 30),
      span("code_review", 40),
    ]);
    const out = assign(
      [
        user("go", 5),
        text("u1", 11),
        fold("g", [row("a", 12), row("b", 21)]),
        // After the review's end: leads into the second units pass.
        user("more", 25, "2026-12-12T08:06:00Z"),
        text("x", 26),
        text("u2", 31),
        text("r2", 41),
      ],
      c,
    );
    const passes = (id: string) =>
      out.stations
        .find((s) => s.step.id === id)
        ?.passes.map((p) => [p.span.seq, keys(p.items)]);
    expect(passes("units")).toEqual([
      [10, ["go", "u1", "g"]],
      [30, ["more", "x", "u2"]],
    ]);
    expect(passes("code_review")).toEqual([
      [20, ["g@20"]],
      [40, ["r2"]],
    ]);
    expect(passes("gate")).toEqual([]);
  });

  it("hands out the same pieces and items for an unchanged timeline", () => {
    const c = course(build, [span("units", 10), span("code_review", 20)]);
    const pieces: Pieces = new Map();
    const t = text("t", 11);
    const before = fold("g", [row("a", 11), row("b", 21)], { running: true });
    const first = assign([t, before], c, pieces);
    // The running group grows: a new object with one row more.
    const grown = { ...before, rows: [...before.rows, row("c", 22)] };
    const second = assign([t, grown], c, pieces);
    expect(second.stations[1].items[0]).toBe(t);
    // The first piece did not change: the same object.
    expect(second.stations[1].items[1]).toBe(first.stations[1].items[1]);
    // The last one did.
    expect(second.stations[2].items[0]).not.toBe(first.stations[2].items[0]);
    // Unchanged again: the same last piece too.
    const third = assign([t, grown], c, pieces);
    expect(third.stations[2].items[0]).toBe(second.stations[2].items[0]);
  });

  it("gives everything to the first station without spans, a group whole", () => {
    const fresh = build.map((s) => step(s.id, "pending"));
    const g = fold("g", [row("a", 2), row("b", 3)], { running: true });
    const items = [user("go", 1), g];
    const out = assign(items, course(fresh, []));
    expect(out.earlier).toEqual([]);
    expect(out.stations[0].items).toEqual(items);
    expect(out.stations[0].items[1]).toBe(g);
    expect(out.stations[0].passes).toEqual([]);
    expect(out.stations.slice(1).every((s) => s.items.length === 0)).toBe(true);
    // No step at all: nothing to hold them but earlier.
    expect(by([text("a", 1)], course([], []))).toEqual({ earlier: ["a"] });
  });

  it("hands the first station's items over to the rules once its span begins", () => {
    const fresh = build.map((s) => step(s.id, "pending"));
    const pieces: Pieces = new Map();
    const old = user("old", 1);
    const a = text("a", 2);
    const go = user("go", 5);
    const b = text("b", 6);
    const g = fold("g", [row("r", 7), row("s", 21)], { running: true });
    const items = [old, a, go, b, g];
    expect(by(items, course(fresh, []), pieces)).toEqual({
      earlier: [],
      plan: ["old", "a", "go", "b", "g"],
      units: [],
      code_review: [],
      gate: [],
    });
    const begun = course(
      [step("plan", "done"), step("units", "running"), ...fresh.slice(2)],
      [span("plan", 10), span("units", 20)],
    );
    const out = assign(items, begun, pieces);
    expect(keys(out.earlier)).toEqual(["old", "a"]);
    expect(keys(out.stations[0].items)).toEqual(["go", "b", "g"]);
    expect(keys(out.stations[1].items)).toEqual(["g@20"]);
    expect(out.earlier[0]).toBe(old);
    expect(out.earlier[1]).toBe(a);
    expect(out.stations[0].items[0]).toBe(go);
    expect(out.stations[0].items[1]).toBe(b);
  });
});

describe("talk and work", () => {
  const card = (
    type: "question" | "permission" | "plan",
    key: string,
    seq: number,
  ) => ({ type, key, seq }) as unknown as TimelineItem;
  const other = (
    type:
      | "files"
      | "todo"
      | "notice"
      | "preview"
      | "child-started"
      | "child-reported"
      | "resumed",
    key: string,
    seq: number,
  ) => ({ type, key, seq }) as unknown as TimelineItem;

  it("tells the conversation from the work", () => {
    for (const it of [
      user("u", 1),
      text("t", 1),
      card("question", "q", 1),
      card("permission", "p", 1),
      card("plan", "pl", 1),
    ])
      expect(talks(it)).toBe(true);
    for (const it of [
      fold("f", [row("r", 1)]),
      other("files", "fi", 1),
      other("todo", "to", 1),
      other("notice", "n", 1),
      other("preview", "pv", 1),
      other("child-started", "cs", 1),
      other("child-reported", "cr", 1),
      other("resumed", "re", 1),
    ])
      expect(talks(it)).toBe(false);
  });

  it("splits each station and each of its passes", () => {
    const c = course(
      [step("plan"), step("units", "running")],
      [span("plan", 10), span("units", 20), span("units", 30)],
    );
    const out = assign(
      [
        user("go", 5),
        text("p", 11),
        fold("f1", [row("a", 12)]),
        text("u1", 21),
        other("files", "fi", 22),
        user("again", 31),
        fold("f2", [row("b", 32)]),
      ],
      c,
    );
    const [plan, units] = out.stations;
    expect(keys(plan.talk)).toEqual(["go", "p"]);
    expect(keys(plan.work)).toEqual(["f1"]);
    expect(keys(units.talk)).toEqual(["u1", "again"]);
    expect(keys(units.work)).toEqual(["fi", "f2"]);
    expect(keys(units.passes[0].talk)).toEqual(["u1"]);
    expect(keys(units.passes[0].work)).toEqual(["fi"]);
    expect(keys(units.passes[1].talk)).toEqual(["again"]);
    expect(keys(units.passes[1].work)).toEqual(["f2"]);
  });

  it("splits the first station's items before any span", () => {
    const out = assign(
      [user("go", 1), fold("f", [row("a", 2)])],
      course([step("plan", "pending")], []),
    );
    expect(keys(out.stations[0].talk)).toEqual(["go"]);
    expect(keys(out.stations[0].work)).toEqual(["f"]);
  });
});

describe("earlier cycles", () => {
  const steps = [step("plan"), step("units", "running")];

  it("cuts the log where the newest earlier cycle ended", () => {
    const c: Course = {
      ...course(steps, [span("units", 60)]),
      earlier: [{ seq: 20 }, { seq: 50, pr: 20 }],
    };
    // The next cycle's first message without a span yet, and an owner
    // message long before: the cut decides, not the last owner message.
    const out = assign(
      [
        user("old", 1),
        text("a", 21),
        text("b", 49),
        text("c", 50),
        user("next", 51),
        text("d", 55),
        text("e", 61),
      ],
      c,
    );
    expect(keys(out.earlier)).toEqual(["old", "a", "b"]);
    expect(keys(out.stations[1].items)).toEqual(["c", "next", "d", "e"]);
  });

  it("puts all of a cycle that began no station yet in its first one", () => {
    const c: Course = {
      ...course([step("plan", "pending"), step("units", "pending")], []),
      earlier: [{ seq: 50 }],
    };
    const out = assign([text("a", 10), user("next", 50), text("b", 51)], c);
    expect(keys(out.earlier)).toEqual(["a"]);
    expect(keys(out.stations[0].items)).toEqual(["next", "b"]);
  });

  it("files the newest earlier cycle's items by its own spans", () => {
    const entry = {
      seq: 50,
      steps: [step("plan"), step("units"), step("merge")],
      spans: [span("plan", 10), span("units", 20), span("merge", 40)],
    };
    const out = cycleOf(
      [
        text("older", 2),
        user("go", 8),
        text("p", 11),
        text("u", 21),
        text("m", 41),
      ],
      entry,
    );
    expect(keys(out.before)).toEqual(["older"]);
    expect(out.stations.map((s) => [s.step.id, keys(s.items)])).toEqual([
      ["plan", ["go", "p"]],
      ["units", ["u"]],
      ["merge", ["m"]],
    ]);
  });

  it("gives the new cycle the owner's message that opened it, with the reply", () => {
    const entry = {
      seq: 50,
      steps: [step("plan"), step("units")],
      spans: [span("plan", 10), span("units", 20)],
    };
    const c: Course = {
      ...course(steps, [span("units", 50)]),
      earlier: [entry],
    };
    // The message and the reply come before the cut, the new turn's reads
    // too: all of it is the new cycle's.
    const out = assign(
      [
        user("go", 5),
        text("p", 11),
        fold("old", [row("o1", 21)]),
        text("report", 30),
        user("fix", 40),
        user("also", 41),
        text("on it", 42),
        fold("reads", [row("r1", 43), row("r2", 50)]),
      ],
      c,
    );
    expect(keys(out.earlier)).toEqual(["go", "p", "old", "report"]);
    expect(keys(out.stations[1].items)).toEqual([
      "fix",
      "also",
      "on it",
      "reads",
    ]);
  });

  it("keeps the cut when the old cycle's work runs past the message or a span began after it", () => {
    const entry = {
      seq: 50,
      steps: [step("plan"), step("units")],
      spans: [span("plan", 10), span("units", 30)],
    };
    const c: Course = {
      ...course(steps, [span("units", 50)]),
      earlier: [entry],
    };
    // A span of the earlier cycle began after the message.
    expect(
      keys(assign([user("go", 5), text("p", 11), user("fix", 25)], c).earlier),
    ).toEqual(["go", "p", "fix"]);
    // A group of the turn before the message goes on past it.
    const late = { ...c, earlier: [{ ...entry, spans: [span("plan", 10)] }] };
    expect(
      keys(
        assign(
          [
            user("go", 5),
            fold("old", [row("o1", 11), row("o2", 45)]),
            user("fix", 40),
            text("t", 51),
          ],
          late,
        ).earlier,
      ),
    ).toEqual(["go", "old", "fix"]);
  });

  it("splits a work group that crosses the cut, the new round's part the current cycle's", () => {
    const entry = {
      seq: 210,
      steps: [step("plan"), step("units"), step("merge")],
      spans: [span("plan", 10), span("units", 20), span("merge", 200)],
    };
    const c: Course = {
      ...course(
        [
          step("plan"),
          step("units", "running"),
          step("code_review", "pending"),
        ],
        [span("units", 210), span("code_review", 220)],
      ),
      earlier: [entry],
    };
    // One turn merges (200) and starts the next unit (210, the cut), with no
    // text between, and runs on into the review (220).
    const group = fold(
      "turn",
      [row("merge", 200), row("agent", 210), row("review", 220)],
      { running: true, trigger: "cron" },
    );
    const items = [text("p", 11), group];
    const pieces: Pieces = new Map();
    const out = assign(items, c, pieces);
    expect(keys(out.earlier)).toEqual(["p", "turn"]);
    const old = out.earlier[1] as FoldItem;
    expect(old.rows.map((r) => r.key)).toEqual(["merge"]);
    expect(old.running).toBe(false);
    expect(old.trigger).toBe("cron");
    expect(keys(out.stations[1].items)).toEqual(["turn@210"]);
    expect(keys(out.stations[2].items)).toEqual(["turn@220"]);
    const tail = out.stations[2].items[0] as FoldItem;
    expect(tail.running).toBe(true);
    expect(tail.trigger).toBeUndefined();
    // The older cycle files its piece by its own spans.
    const older = cycleOf(out.earlier, entry);
    expect(older.stations.map((s) => [s.step.id, keys(s.items)])).toEqual([
      ["plan", ["p"]],
      ["units", []],
      ["merge", ["turn"]],
    ]);
    // Unchanged, the same pieces.
    const again = assign(items, c, pieces);
    expect(again.earlier[1]).toBe(out.earlier[1]);
    expect(again.stations[1].items[0]).toBe(out.stations[1].items[0]);
  });

  it("keeps all earlier items in one thread when the entry has no steps", () => {
    const items = [text("a", 2), text("b", 3)];
    expect(cycleOf(items, { seq: 50, pr: 3 })).toEqual({
      before: items,
      stations: [],
    });
    expect(cycleOf(items, undefined).before).toEqual(items);
  });
});
