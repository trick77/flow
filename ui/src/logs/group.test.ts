import type { LogRecord } from "../api/types.gen";
import {
  formatBytes,
  groupRecords,
  janitorText,
  passSummary,
  recordLine,
  recordSummary,
} from "./group";

const SEP = `${String.fromCharCode(0x2002)}·${String.fromCharCode(0x2002)}`;

let next = 100;
const rec = (over: Partial<LogRecord> = {}): LogRecord => ({
  id: next--,
  at: "2026-12-03T10:00:00Z",
  level: "INFO",
  area: "server",
  msg: "hello",
  attrs: {},
  ...over,
});

const jan = (
  run: string,
  sandbox: string,
  attrs: Record<string, string> = {},
  over: Partial<LogRecord> = {},
): LogRecord =>
  rec({
    area: "janitor",
    msg: "janitor",
    sandbox,
    project: "p1",
    attrs: {
      run,
      releases_removed: "2",
      freed_bytes: "1500000",
      docker: "",
      opencode_dropped: "0",
      ...attrs,
    },
    ...over,
  });

describe("formatBytes", () => {
  it("formats B, KB, MB and GB with one decimal", () => {
    expect(formatBytes(0)).toBe("0 B");
    expect(formatBytes(999)).toBe("999 B");
    expect(formatBytes(1000)).toBe("1.0 KB");
    expect(formatBytes(1_536_000)).toBe("1.5 MB");
    expect(formatBytes(2_340_000_000)).toBe("2.3 GB");
    expect(formatBytes(1_234_000_000_000)).toBe("1'234.0 GB");
  });
});

describe("groupRecords", () => {
  it("folds a run's records into one row, whatever lies between, never a start run", () => {
    const rows = groupRecords([
      rec({ msg: "top" }),
      jan("r1", "a"),
      jan("r1", "b", {}, { level: "WARN" }),
      jan("r1", "c"),
      jan("start", "d"),
      jan("start", "e"),
      jan("r2", "f"),
      rec({ msg: "between" }),
      jan("r2", "g"),
    ]);
    expect(rows.map((r) => r.kind)).toEqual([
      "record",
      "pass",
      "record",
      "record",
      "pass",
      "record",
    ]);
    const pass = rows[1];
    if (pass.kind !== "pass") throw new Error("not a pass");
    expect(pass.members.map((m) => m.sandbox)).toEqual(["a", "b", "c"]);
    const r2 = rows[4];
    if (r2.kind !== "pass") throw new Error("not a pass");
    expect(r2.members.map((m) => m.sandbox)).toEqual(["f", "g"]);
    // The highest level of its members, the newest member's time.
    expect(pass.level).toBe("WARN");
    expect(pass.at).toBe(pass.members[0].at);
    // Keys are unique.
    expect(new Set(rows.map((r) => r.key)).size).toBe(rows.length);
  });

  it("keeps a pass's key when older members load below", () => {
    const top = [jan("r9", "a"), jan("r9", "b")];
    const [before] = groupRecords(top);
    const [after] = groupRecords([...top, jan("r9", "c")]);
    expect(after.kind).toBe("pass");
    expect(after.key).toBe(before.key);
  });

  it("keeps a pass's key when a newer member arrives on top", () => {
    const top = [jan("r9", "a"), jan("r9", "b")];
    const [before] = groupRecords(top);
    const newer = jan(
      "r9",
      "z",
      {},
      { id: top[0].id + 100, at: "2026-12-03T10:05:00Z" },
    );
    const rows = groupRecords([newer, ...top]);
    const after = rows[0];
    if (after.kind !== "pass") throw new Error("not a pass");
    expect(rows).toHaveLength(1);
    expect(after.key).toBe(before.key);
    expect(after.at).toBe(newer.at);
    expect(after.members[0]).toBe(newer);
    expect(after.members).toHaveLength(3);
  });

  it("two passes sharing a run id, more than an hour apart, stay two rows", () => {
    const rows = groupRecords([
      jan("r5", "a", {}, { at: "2026-12-03T10:00:00Z" }),
      jan("r5", "b", {}, { at: "2026-12-03T09:59:00Z" }),
      rec({ msg: "between", at: "2026-12-02T12:00:00Z" }),
      jan("r5", "c", {}, { at: "2026-12-02T10:00:00Z" }),
      jan("r5", "d", {}, { at: "2026-12-02T09:59:00Z" }),
    ]);
    expect(rows.map((r) => r.kind)).toEqual(["pass", "record", "pass"]);
    const [newer, , older] = rows;
    if (newer.kind !== "pass" || older.kind !== "pass") {
      throw new Error("not a pass");
    }
    expect(newer.members.map((m) => m.sandbox)).toEqual(["a", "b"]);
    expect(older.members.map((m) => m.sandbox)).toEqual(["c", "d"]);
    expect(newer.key).toBe("pr5");
    expect(older.key).not.toBe(newer.key);
  });

  it("folds members 59 minutes apart", () => {
    const rows = groupRecords([
      jan("r6", "a", {}, { at: "2026-12-03T10:00:00Z" }),
      jan("r6", "b", {}, { at: "2026-12-03T09:01:00Z" }),
    ]);
    expect(rows).toHaveLength(1);
    const [pass] = rows;
    if (pass.kind !== "pass") throw new Error("not a pass");
    expect(pass.members).toHaveLength(2);
  });

  it("folds a pass interrupted by sandbox starts into one row", () => {
    const rows = groupRecords([
      jan("r7", "s1", { releases_removed: "0", freed_bytes: "0" }),
      jan("start", "s1", { releases_removed: "0", freed_bytes: "0" }),
      jan("r7", "s2", { releases_removed: "0", freed_bytes: "0" }),
      jan("start", "s2", { releases_removed: "0", freed_bytes: "0" }),
      jan("r7", "s3", { releases_removed: "1", freed_bytes: "53300000" }),
      jan("start", "s3", { releases_removed: "0", freed_bytes: "0" }),
    ]);
    expect(rows.map((r) => r.kind)).toEqual([
      "pass",
      "record",
      "record",
      "record",
    ]);
    const pass = rows[0];
    if (pass.kind !== "pass") throw new Error("not a pass");
    expect(pass.members).toHaveLength(3);
    expect(passSummary(pass.members)).toBe(
      ["3 sandboxes", "1 release removed", "53.3 MB freed"].join(SEP),
    );
  });
});

describe("summaries", () => {
  it("says what the janitor did on one sandbox", () => {
    expect(recordSummary(jan("start", "sb-1"))).toBe(
      "sb-1: 2 releases removed, 1.5 MB freed",
    );
    expect(
      recordSummary(
        jan("start", "sb-1", {
          releases_removed: "1",
          docker: "Total reclaimed space: 1GB\nimages: 3",
          opencode_dropped: "2",
        }),
      ),
    ).toBe(
      "sb-1: 1 release removed, 1.5 MB freed, docker Total reclaimed space: 1GB; images: 3, 2 OpenCode sessions dropped",
    );
    const lost = jan(
      "r1",
      "sb-2",
      { err: "dial" },
      {
        msg: "janitor: sandbox not reached",
        level: "WARN",
      },
    );
    expect(recordSummary(lost)).toBe("sb-2: not reached");
    expect(janitorText(lost)).toBe("not reached");
  });

  it("gives other records up to four pairs, columns first, no area or run", () => {
    const r = rec({
      project: "p1",
      session: "s1",
      attrs: { area: "x", run: "y", a: "1", b: "2", c: "3" },
    });
    expect(recordSummary(r, (id) => (id === "p1" ? "alpha" : undefined))).toBe(
      "project=alpha session=s1 a=1 b=2",
    );
    expect(recordSummary(rec())).toBe("");
  });

  it("sums a pass", () => {
    const members = [
      jan("r1", "a", { opencode_dropped: "1" }),
      jan("r1", "b", { releases_removed: "3", freed_bytes: "500000" }),
      jan("r1", "c", {}, { msg: "janitor: sandbox not reached" }),
    ];
    expect(passSummary(members)).toBe(
      [
        "3 sandboxes",
        "5 releases removed",
        "2.0 MB freed",
        "1 OpenCode session dropped",
        "1 not reached",
      ].join(SEP),
    );
    expect(passSummary([jan("r1", "a")])).toBe(
      ["1 sandbox", "2 releases removed", "1.5 MB freed"].join(SEP),
    );
  });

  it("copies a record as one line", () => {
    const r = rec({
      at: "2026-12-03T10:00:00Z",
      level: "ERROR",
      area: "auth",
      msg: "sign-in refused",
      project: "p1",
      attrs: { err: "bad state", n: "2" },
    });
    expect(recordLine(r)).toBe(
      '2026-12-03T10:00:00Z ERROR auth sign-in refused project=p1 err="bad state" n=2',
    );
  });
});
