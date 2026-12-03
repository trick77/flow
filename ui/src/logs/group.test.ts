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
  it("folds adjacent janitor records of one run, never a start run", () => {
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
      "pass",
    ]);
    const pass = rows[1];
    if (pass.kind !== "pass") throw new Error("not a pass");
    expect(pass.members.map((m) => m.sandbox)).toEqual(["a", "b", "c"]);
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
