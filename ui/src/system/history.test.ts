import { nearest, niceTicks, scale, segments, uptime } from "./history";

const pts = (...ts: number[]) => ts.map((t) => ({ t, v: t * 2 }));

describe("segments", () => {
  it("splits at a missing bucket", () => {
    expect(
      segments(pts(0, 10, 30, 40), 10).map((r) => r.map((p) => p.t)),
    ).toEqual([
      [0, 10],
      [30, 40],
    ]);
  });
});

describe("scale", () => {
  it.each([
    ["a spread", [10, 20], {}, { lo: 9, hi: 21 }],
    ["a fixed top", [10, 20], { yMax: 100 }, { lo: 0, hi: 100 }],
    ["an axis", [3, 37], { axis: true }, { lo: 0, hi: 40 }],
  ])("scales %s", (_, values, opts, want) => {
    expect(scale(values, opts)).toEqual(want);
  });
});

describe("niceTicks", () => {
  it("rounds up to a tick", () => {
    expect(niceTicks(37)).toEqual([0, 10, 20, 30, 40]);
  });
});

describe("nearest", () => {
  it("finds the closest time", () => {
    expect(nearest([0, 10, 20], 6)).toBe(1);
    expect(nearest([], 5)).toBe(-1);
  });
});

describe("uptime", () => {
  it("is how long since the start, null for garbage", () => {
    const start = "2026-12-05T10:02:00Z";
    expect(uptime(start, Date.parse(start) + 3_600_000)?.ms).toBe(3_600_000);
    expect(uptime("soon", 0)).toBeNull();
  });
});
