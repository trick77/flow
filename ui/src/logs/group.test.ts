import type { LogRecord } from "../api/types.gen";
import { groupRecords, passSummary, recordLine, recordSummary } from "./group";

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
      run_id: run,
      releases_removed: "2",
      freed_bytes: "1500000",
      ...attrs,
    },
    ...over,
  });

describe("groupRecords", () => {
  it("folds a run's records into one row, whatever lies between, never a start run", () => {
    const rows = groupRecords([
      rec({ msg: "top" }),
      jan("r1", "a"),
      jan("r1", "b", {}, { level: "WARN" }),
      jan("start", "d"),
      jan("start", "e"),
      rec({ msg: "between" }),
      jan("r1", "c"),
    ]);
    expect(rows.map((r) => r.kind)).toEqual([
      "record",
      "pass",
      "record",
      "record",
      "record",
    ]);
    const pass = rows[1];
    if (pass.kind !== "pass") throw new Error("not a pass");
    expect(pass.members.map((m) => m.sandbox)).toEqual(["a", "b", "c"]);
    expect(pass.level).toBe("WARN");
  });

  it("folds the records of an older server, and tells a sandbox not reached in both wordings", () => {
    const old = rec({
      area: "janitor",
      msg: "janitor: sandbox not reached",
      sandbox: "a",
      attrs: { run: "r1" },
    });
    const now = rec({
      area: "janitor",
      msg: "sandbox not reached",
      sandbox: "a",
      attrs: { run_id: "r1" },
    });
    for (const r of [old, now]) {
      expect(groupRecords([r])[0].kind).toBe("pass");
      expect(recordSummary(r)).toBe("a: not reached");
    }
  });

  it("keeps a pass's key when older members load below", () => {
    const top = [jan("r9", "a"), jan("r9", "b")];
    const [before] = groupRecords(top);
    const [after] = groupRecords([...top, jan("r9", "c")]);
    expect(after.key).toBe(before.key);
  });

  it("two passes sharing a run id, more than an hour apart, stay two rows", () => {
    const rows = groupRecords([
      jan("r5", "a", {}, { at: "2026-12-03T10:00:00Z" }),
      jan("r5", "b", {}, { at: "2026-12-02T10:00:00Z" }),
    ]);
    expect(rows).toHaveLength(2);
  });
});

describe("summaries", () => {
  it("says what the janitor did on one sandbox, and other records' pairs", () => {
    expect(recordSummary(jan("start", "sb-1"))).toBe(
      "sb-1: 2 releases removed, 1.5 MB freed",
    );
    const r = rec({ project: "p1", attrs: { a: "1" } });
    expect(recordSummary(r, () => "alpha")).toBe("project=alpha a=1");
  });

  it("sums a pass", () => {
    expect(
      passSummary([
        jan("r1", "a"),
        jan("r1", "b", { releases_removed: "3", freed_bytes: "500000" }),
      ]),
    ).toBe(["2 sandboxes", "5 releases removed", "2.0 MB freed"].join(SEP));
  });

  it("copies a record as one line", () => {
    const r = rec({
      level: "ERROR",
      area: "auth",
      msg: "sign-in refused",
      attrs: { err: "bad state" },
    });
    expect(recordLine(r)).toBe(
      '2026-12-03T10:00:00Z ERROR auth sign-in refused err="bad state"',
    );
  });
});
