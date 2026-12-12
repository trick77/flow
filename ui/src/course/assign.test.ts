import type { Course, CourseSpan, CourseStep } from "../api/types.gen";
import type {
  ActivityRow,
  FoldItem,
  TextItem,
  TimelineItem,
  UserItem,
} from "../timeline/fold";
import { assign, splitFrom, type Pieces } from "./assign";

const step = (
  id: CourseStep["id"],
  state: CourseStep["state"] = "done",
): CourseStep => ({ id, state, round: 1 });

const span = (s: CourseStep["id"], seq: number): CourseSpan => ({
  step: s,
  seq,
  at: "2026-12-12T08:00:00Z",
});

const course = (steps: CourseStep[], spans: CourseSpan[]): Course => ({
  guard: true,
  steps,
  spans,
});

const user = (key: string, seq?: number): UserItem => ({
  type: "user",
  key,
  text: key,
  ts: "2026-12-12T08:00:00Z",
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

  it("lets an owner message lead into the span that begins after it", () => {
    const c = course(build, [span("plan", 10), span("units", 20)]);
    // The message comes before the units span, which begins before the
    // next message: it belongs to the units.
    expect(
      by([text("a", 12), user("u1", 15), text("b", 17), text("c", 22)], c),
    ).toMatchObject({ plan: ["a", "b"], units: ["u1", "c"] });
    // Another message comes first: the first one stays where it is.
    expect(
      by([user("u1", 15), user("u2", 18), text("c", 22)], c),
    ).toMatchObject({ plan: ["u1"], units: ["u2", "c"] });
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
    expect(splitFrom(pieces[3])).toBe(group);
    expect(splitFrom(pieces[0])).toBeUndefined();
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
    expect(splitFrom(third.stations[2].items[0])).toBe(grown);
  });

  it("leaves everything earlier without spans", () => {
    const items = [text("a", 1)];
    expect(by(items, course(build, []))).toMatchObject({ earlier: ["a"] });
  });
});
