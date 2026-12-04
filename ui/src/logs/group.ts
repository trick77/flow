import type { LogLevel, LogRecord } from "../api/types.gen";
import i18n from "../i18n";
import { formatNumber } from "../i18n/format";

// The janitor's records (backend sandboxes/manager_janitor.go): one per
// sandbox and pass, "janitor" with what it removed, or "not reached". A
// pass's records share the run attr; a run after a sandbox start is "start"
// and stands alone.
const JANITOR_AREA = "janitor";
const JANITOR_MSG = "janitor";
const NOT_REACHED_MSG = "janitor: sandbox not reached";
const START_RUN = "start";

// The middot between a pass summary's parts, an en space each side.
const SEP = `${String.fromCharCode(0x2002)}·${String.fromCharCode(0x2002)}`;

const t = (key: string, options?: Record<string, unknown>): string =>
  i18n.t(key as never, { ns: "logs", ...options }) as string;

// A row of the log list: one record, or a janitor pass folded into one.
export type Row =
  | { kind: "record"; key: string; record: LogRecord }
  | {
      kind: "pass";
      key: string;
      run: string;
      // The highest level of its members.
      level: LogLevel;
      // Its newest member's time.
      at: string;
      // Newest first, as the list.
      members: LogRecord[];
    };

const RANK: Record<LogLevel, number> = { INFO: 0, WARN: 1, ERROR: 2 };

export function levelRank(level: LogLevel): number {
  return RANK[level] ?? 0;
}

// passRun is the run a record folds into a pass by; "" for a record that
// stands alone.
function passRun(r: LogRecord): string {
  if (r.area !== JANITOR_AREA) return "";
  const run = r.attrs.run ?? "";
  return run === START_RUN ? "" : run;
}

// The run id is 32 random bits, so two passes can share one; a pass never
// pauses an hour between sandboxes.
const PASS_GAP_MS = 60 * 60 * 1000;

type PassRow = Extract<Row, { kind: "pass" }>;

// groupRecords folds the janitor records of one pass into one row, at the
// position of its newest member, however many other records lie between
// them; a record more than PASS_GAP_MS before its run's open row's oldest
// member starts a new pass row of that run. Every other record is a row of
// its own, in list order. records: newest first.
export function groupRecords(records: readonly LogRecord[]): Row[] {
  const rows: Row[] = [];
  const passes = new Map<string, { row: PassRow; n: number }>();
  for (const r of records) {
    const run = passRun(r);
    if (run === "") {
      rows.push({ kind: "record", key: `r${r.id}`, record: r });
      continue;
    }
    const open = passes.get(run);
    if (open) {
      const oldest = open.row.members[open.row.members.length - 1];
      if (Date.parse(oldest.at) - Date.parse(r.at) <= PASS_GAP_MS) {
        open.row.members.push(r);
        if (levelRank(r.level) > levelRank(open.row.level)) {
          open.row.level = r.level;
        }
        continue;
      }
    }
    const n = open ? open.n + 1 : 1;
    const row: PassRow = {
      kind: "pass",
      // The newest row of a run is p<run>, each older one p<run>~2, ~3, …
      // counted from the newest down: the key holds when older members load
      // below and when a newer member arrives on top (an open pass stays
      // open).
      key: n === 1 ? `p${run}` : `p${run}~${n}`,
      run,
      level: r.level,
      at: r.at,
      members: [r],
    };
    passes.set(run, { row, n });
    rows.push(row);
  }
  return rows;
}

const UNITS = ["bytesKB", "bytesMB", "bytesGB"] as const;

// formatBytes is a byte count as B, KB, MB or GB (powers of 1000), with one
// decimal above bytes; the unit labels come from the logs namespace.
export function formatBytes(n: number): string {
  if (!Number.isFinite(n) || n < 1000) {
    return t("bytesB", { n: formatNumber(Number.isFinite(n) ? n : 0) });
  }
  let v = n;
  let unit: (typeof UNITS)[number] = "bytesKB";
  for (const u of UNITS) {
    v /= 1000;
    unit = u;
    if (v < 1000) break;
  }
  return t(unit, {
    n: formatNumber(v, { minimumFractionDigits: 1, maximumFractionDigits: 1 }),
  });
}

const int = (s: string | undefined): number => {
  const n = Number(s);
  return Number.isFinite(n) ? n : 0;
};

// isJanitorReport says whether r is one of the janitor's per-sandbox records.
export function isJanitorReport(r: LogRecord): boolean {
  return (
    r.area === JANITOR_AREA &&
    (r.msg === JANITOR_MSG || r.msg === NOT_REACHED_MSG)
  );
}

function notReached(r: LogRecord): boolean {
  return r.area === JANITOR_AREA && r.msg === NOT_REACHED_MSG;
}

// janitorText is what one janitor record says about its sandbox, without the
// sandbox: "3 releases removed, 1.2 MB freed[, docker …][, 2 OpenCode
// sessions dropped]" or "not reached".
export function janitorText(r: LogRecord): string {
  if (notReached(r)) return t("notReached");
  const parts = [
    t("releasesRemoved", { count: int(r.attrs.releases_removed) }),
    t("freed", { bytes: formatBytes(int(r.attrs.freed_bytes)) }),
  ];
  const docker = (r.attrs.docker ?? "")
    .trim()
    .replace(/\s*\n\s*/g, "; ")
    .replace(/\s+/g, " ");
  if (docker !== "") parts.push(t("docker", { text: docker }));
  const dropped = int(r.attrs.opencode_dropped);
  if (dropped > 0) parts.push(t("openCodeDropped", { count: dropped }));
  return parts.join(", ");
}

// The record's attrs as key/value pairs: project, sandbox and session first
// (the record's columns; a project by its name when known), then the rest.
export function recordPairs(
  r: LogRecord,
  projectName?: (id: string) => string | undefined,
): [string, string][] {
  const pairs: [string, string][] = [];
  if (r.project) pairs.push(["project", projectName?.(r.project) ?? r.project]);
  if (r.sandbox) pairs.push(["sandbox", r.sandbox]);
  if (r.session) pairs.push(["session", r.session]);
  for (const [k, v] of Object.entries(r.attrs)) pairs.push([k, v]);
  return pairs;
}

const MAX_PAIRS = 4;

// recordSummary is a record's one line under its message: a janitor record's
// report, otherwise up to four key=value pairs (area and run left out).
export function recordSummary(
  r: LogRecord,
  projectName?: (id: string) => string | undefined,
): string {
  if (isJanitorReport(r)) {
    return `${r.sandbox || t("unknownSandbox")}: ${janitorText(r)}`;
  }
  return recordPairs(r, projectName)
    .filter(([k]) => k !== "area" && k !== "run")
    .slice(0, MAX_PAIRS)
    .map(([k, v]) => `${k}=${v}`)
    .join(" ");
}

// passSummary is a folded pass's line: "4 sandboxes · 9 releases removed ·
// 1.2 GB freed[ · 2 OpenCode sessions dropped][ · 1 not reached]".
export function passSummary(members: readonly LogRecord[]): string {
  const sandboxes = new Set(members.map((m) => m.sandbox || `#${m.id}`)).size;
  let releases = 0;
  let freed = 0;
  let dropped = 0;
  let unreached = 0;
  for (const m of members) {
    if (notReached(m)) {
      unreached++;
      continue;
    }
    releases += int(m.attrs.releases_removed);
    freed += int(m.attrs.freed_bytes);
    dropped += int(m.attrs.opencode_dropped);
  }
  const parts = [
    t("sandboxes", { count: sandboxes }),
    t("releasesRemoved", { count: releases }),
    t("freed", { bytes: formatBytes(freed) }),
  ];
  if (dropped > 0) parts.push(t("openCodeDropped", { count: dropped }));
  if (unreached > 0) parts.push(t("notReachedCount", { count: unreached }));
  return parts.join(SEP);
}

// quote leaves a plain value as it is and quotes one with spaces, quotes or
// an equals sign, so a copied line splits back into its pairs.
function quote(v: string): string {
  return /[\s"=]/.test(v) || v === "" ? JSON.stringify(v) : v;
}

// recordLine is the whole record as one line of text, for the clipboard:
// at level area msg k=v….
export function recordLine(r: LogRecord): string {
  const pairs = recordPairs(r).map(([k, v]) => `${k}=${quote(v)}`);
  return [r.at, r.level, r.area, r.msg, ...pairs].join(" ");
}
