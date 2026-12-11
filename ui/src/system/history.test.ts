import {
  extremes,
  nearest,
  niceTicks,
  scale,
  segments,
  uptime,
} from "./history";

const pts = (...ts: number[]) => ts.map((t) => ({ t, v: t * 2 }));

describe("segments", () => {
  it.each([
    ["no points", [], []],
    ["one point", [0], [[0]]],
    ["evenly spaced", [0, 10, 20, 30], [[0, 10, 20, 30]]],
    ["within 1.5 steps", [0, 10, 25], [[0, 10, 25]]],
    [
      "a missing bucket",
      [0, 10, 30, 40],
      [
        [0, 10],
        [30, 40],
      ],
    ],
    ["two gaps", [0, 20, 21, 50], [[0], [20, 21], [50]]],
  ])("splits %s", (_, times, runs) => {
    expect(segments(pts(...times), 10).map((r) => r.map((p) => p.t))).toEqual(
      runs,
    );
  });
});

describe("extremes", () => {
  it("is null without a point", () => {
    expect(
      extremes(
        [],
        () => 0,
        () => 0,
      ),
    ).toBeNull();
  });

  it.each([
    [[{ a: 5, p: 9 }], { min: 5, max: 9 }],
    [
      [
        { a: 5, p: 9 },
        { a: 2, p: 4 },
        { a: 7, p: 12 },
      ],
      { min: 2, max: 12 },
    ],
    // A peak below the mean (rounding) never lowers the max.
    [[{ a: 6, p: 5 }], { min: 6, max: 6 }],
  ])("takes the lowest mean and the highest peak of %j", (points, want) => {
    expect(
      extremes(
        points,
        (p) => p.a,
        (p) => p.p,
      ),
    ).toEqual(want);
  });
});

describe("scale", () => {
  it.each([
    ["no values", [], {}, { lo: 0, hi: 1 }],
    ["a spread", [10, 20], {}, { lo: 9, hi: 21 }],
    ["never below zero", [0, 100], {}, { lo: 0, hi: 110 }],
    ["a flat line", [4, 4], {}, { lo: 2, hi: 6 }],
    ["a flat zero line", [0, 0], {}, { lo: 0, hi: 1 }],
    ["a fixed top", [10, 20], { yMax: 100 }, { lo: 0, hi: 100 }],
    ["a top below the values", [10, 120], { yMax: 100 }, { lo: 0, hi: 120 }],
    ["an axis", [3, 37], { axis: true }, { lo: 0, hi: 40 }],
  ])("scales %s", (_, values, opts, want) => {
    expect(scale(values, opts)).toEqual(want);
  });
});

describe("niceTicks", () => {
  it.each([
    [0, [0, 1]],
    [37, [0, 10, 20, 30, 40]],
    [100, [0, 25, 50, 75, 100]],
    [8, [0, 2, 4, 6, 8]],
    [0.3, [0, 0.1, 0.2, 0.30000000000000004]],
  ])("rounds %d up to a tick", (max, want) => {
    expect(niceTicks(max)).toEqual(want);
  });
});

describe("nearest", () => {
  it.each([
    [[], 5, -1],
    [[10], 0, 0],
    [[0, 10, 20], 4, 0],
    [[0, 10, 20], 5, 0],
    [[0, 10, 20], 6, 1],
    [[0, 10, 20], 99, 2],
  ])("finds the time in %j closest to %d", (times, t, want) => {
    expect(nearest(times, t)).toBe(want);
  });
});

describe("uptime", () => {
  it("is how long since the start", () => {
    const start = "2026-12-05T10:02:00Z";
    const now = Date.parse(start) + 3_600_000;
    expect(uptime(start, now)).toEqual({
      ms: 3_600_000,
      since: new Date(start),
    });
  });

  it("is zero for a start in the future and null for garbage", () => {
    expect(uptime("2026-12-05T10:02:00Z", 0)?.ms).toBe(0);
    expect(uptime("soon", 0)).toBeNull();
  });
});
