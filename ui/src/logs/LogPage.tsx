import {
  Fragment,
  useCallback,
  useEffect,
  useMemo,
  useRef,
  useState,
  type KeyboardEvent as ReactKeyboardEvent,
  type ReactNode,
} from "react";
import { useTranslation } from "react-i18next";

import { errorCode, listLogs, type LogQuery } from "../api";
import type { ErrorCode, LogRecord, Project } from "../api/types.gen";
import { formatDate, formatTime } from "../i18n/format";
import { copyText } from "../pages/clipboard";
import { Page } from "../pages/Page";
import {
  groupRecords,
  janitorText,
  levelRank,
  passSummary,
  recordLine,
  recordPairs,
  recordSummary,
  type Row,
} from "./group";
import "./logs.css";

// The areas the server logs under (backend: each area's "area" attr).
export const LOG_AREAS = [
  "janitor",
  "sandboxes",
  "sessions",
  "auth",
  "github",
  "configsync",
  "credentials",
  "helper",
  "server",
] as const;

type LevelFilter = "all" | "warn" | "error";

const PAGE = 200;
const DEBOUNCE_MS = 300;

interface Filters {
  level: LevelFilter;
  area: string;
  project: string;
  q: string;
}

interface Shown {
  filters: Filters;
  records: LogRecord[];
  more: boolean;
}

function query(f: Filters): LogQuery {
  return {
    level: f.level === "all" ? undefined : f.level,
    area: f.area || undefined,
    project: f.project || undefined,
    q: f.q || undefined,
  };
}

// merge puts two newest-first lists together, newest first, each id once.
function merge(a: readonly LogRecord[], b: readonly LogRecord[]): LogRecord[] {
  const byId = new Map<number, LogRecord>();
  for (const r of a) byId.set(r.id, r);
  for (const r of b) byId.set(r.id, r);
  return [...byId.values()].sort((x, y) => y.id - x.id);
}

const dayOf = (at: string) => formatDate(new Date(at));

// dayLabel is a day line's text: todayText for today, else the date.
const dayLabel = (day: string, todayText: string) =>
  day === formatDate(new Date()) ? todayText : day;

// LogPage shows the server's stored log, newest first, with filters on level,
// area, project and text. A janitor pass folds into one row. While open it
// follows the log: every logRev (a log.recorded frame) reads the records
// above the newest shown. The newest warning on screen, unfiltered, marks the
// log seen (the sidebar's dot); an announced alert counts once it is shown.
export function LogPage({
  projects,
  logRev,
  markSeen,
  onBack,
}: {
  projects: Project[];
  logRev: number;
  // Not read: an announced alert is marked seen only once it is on screen.
  logAlertId?: number;
  markSeen: (id: number) => void;
  onBack?: () => void;
}) {
  const { t } = useTranslation("logs");
  const [level, setLevel] = useState<LevelFilter>("all");
  const [area, setArea] = useState("");
  const [project, setProject] = useState("");
  const [qInput, setQInput] = useState("");
  const [q, setQ] = useState("");
  // The records with the filters they were read with: under other filters
  // they are not shown (a read from the top is under way).
  const [data, setData] = useState<Shown | null>(null);
  const [failed, setFailed] = useState<{
    filters: Filters;
    code: ErrorCode;
  } | null>(null);
  const [older, setOlder] = useState(false);
  const [open, setOpen] = useState<ReadonlySet<string>>(new Set());

  const filters = useMemo<Filters>(
    () => ({ level, area, project, q }),
    [level, area, project, q],
  );
  const records = data?.filters === filters ? data.records : null;
  const more = data?.filters === filters && data.more;
  const error = failed?.filters === filters ? failed.code : null;
  // data as the last answer left it, for the follow-up reads (newer, older):
  // each applies only while its filters still hold.
  const shown = useRef<Shown | null>(null);
  const show = useCallback((next: Shown) => {
    shown.current = next;
    setData(next);
  }, []);

  useEffect(() => {
    const id = setTimeout(() => setQ(qInput.trim()), DEBOUNCE_MS);
    return () => clearTimeout(id);
  }, [qInput]);

  // A frame came while nothing was shown yet (a read from the top under way):
  // follow once that read is shown.
  const followShown = useRef(false);

  // followNewer reads everything above the newest shown, page by page: an
  // after read answers oldest first, more says newer records remain. An
  // empty list reads from the top instead, keeping its more (Load older). It
  // stops when the filters change under it.
  const followNewer = useCallback(async () => {
    const cur = shown.current;
    if (!cur) {
      followShown.current = true;
      return;
    }
    if (cur.records.length === 0) {
      const page = await listLogs({ ...query(cur.filters), limit: PAGE });
      const now = shown.current;
      if (now?.filters !== cur.filters) return;
      show({
        filters: now.filters,
        records: merge(now.records, page.records),
        more: now.records.length === 0 ? page.more : now.more,
      });
      return;
    }
    let after = cur.records[0].id;
    for (;;) {
      const page = await listLogs({
        ...query(cur.filters),
        after,
        limit: PAGE,
      });
      const now = shown.current;
      if (now?.filters !== cur.filters || page.records.length === 0) return;
      show({
        ...now,
        records: merge([...page.records].reverse(), now.records),
      });
      after = Math.max(after, ...page.records.map((r) => r.id));
      if (!page.more) return;
    }
  }, [show]);

  // One follow loop at a time: a frame during one asks for one more round
  // after it, never a read in parallel.
  const following = useRef(false);
  const again = useRef(false);
  const follow = useCallback(async () => {
    if (following.current) {
      again.current = true;
      return;
    }
    following.current = true;
    try {
      do {
        again.current = false;
        try {
          await followNewer();
        } catch {
          // The next frame tries again; the list stays as it is.
        }
      } while (again.current);
    } finally {
      following.current = false;
    }
  }, [followNewer]);

  // Filters changed (or the page opened): read from the top.
  useEffect(() => {
    let live = true;
    shown.current = null;
    listLogs({ ...query(filters), limit: PAGE }).then(
      (page) => {
        if (!live) return;
        setFailed(null);
        show({ filters, records: page.records, more: page.more });
        if (followShown.current) {
          followShown.current = false;
          void follow();
        }
      },
      (err: unknown) => {
        if (live) setFailed({ filters, code: errorCode(err) });
      },
    );
    return () => {
      live = false;
    };
  }, [filters, show, follow]);

  // A log.recorded frame: read what is above the newest shown.
  const lastRev = useRef(logRev);
  useEffect(() => {
    if (logRev === lastRev.current) return;
    lastRev.current = logRev;
    void follow();
  }, [logRev, follow]);

  const loadOlder = useCallback(() => {
    const cur = shown.current;
    if (!cur || cur.records.length === 0) return;
    const before = cur.records[cur.records.length - 1].id;
    setOlder(true);
    listLogs({ ...query(cur.filters), before, limit: PAGE }).then(
      (page) => {
        setOlder(false);
        const now = shown.current;
        if (now?.filters !== cur.filters) return;
        setFailed(null);
        show({
          filters: now.filters,
          records: merge(now.records, page.records),
          more: page.more,
        });
      },
      (err: unknown) => {
        setOlder(false);
        if (shown.current?.filters === cur.filters) {
          setFailed({ filters: cur.filters, code: errorCode(err) });
        }
      },
    );
  }, [show]);

  // The warnings on screen have been seen, the newest of them marks it. Only
  // unfiltered (the level aside): under an area, project or text filter a
  // newer warning elsewhere would be cleared unseen.
  const narrowed = area !== "" || project !== "" || q !== "";
  const newestAlert = useMemo(
    () =>
      (records ?? []).reduce(
        (top, r) => (levelRank(r.level) > 0 && r.id > top ? r.id : top),
        0,
      ),
    [records],
  );
  useEffect(() => {
    if (!narrowed && newestAlert > 0) markSeen(newestAlert);
  }, [narrowed, newestAlert, markSeen]);

  const names = useMemo(
    () => new Map(projects.map((p) => [p.id, p.name])),
    [projects],
  );
  const projectName = useCallback((id: string) => names.get(id), [names]);
  const rows = useMemo(() => groupRecords(records ?? []), [records]);
  const toggle = (key: string) =>
    setOpen((s) => {
      const next = new Set(s);
      if (!next.delete(key)) next.add(key);
      return next;
    });

  const filtered = level !== "all" || area !== "" || project !== "" || q !== "";
  const list: ReactNode[] = [];
  let day = "";
  for (const row of rows) {
    const at = row.kind === "pass" ? row.at : row.record.at;
    const d = dayOf(at);
    if (d !== day) {
      day = d;
      list.push(
        <li key={`d${d}-${row.key}`} className="log-day">
          <span>{dayLabel(d, t("today"))}</span>
        </li>,
      );
    }
    list.push(
      <LogRow
        key={row.key}
        row={row}
        open={open.has(row.key)}
        onToggle={() => toggle(row.key)}
        projectName={projectName}
      />,
    );
  }

  return (
    <Page title={t("title")} lead={t("lead")} onBack={onBack}>
      <div className="log-filters" role="group" aria-label={t("filters")}>
        <LevelSwitch level={level} onChange={setLevel} />
        <select
          className="input log-project"
          aria-label={t("project")}
          value={project}
          onChange={(e) => setProject(e.target.value)}
        >
          <option value="">{t("allProjects")}</option>
          {projects.map((p) => (
            <option key={p.id} value={p.id}>
              {p.name}
            </option>
          ))}
        </select>
        <input
          type="search"
          className="input log-search"
          aria-label={t("search")}
          placeholder={t("searchPlaceholder")}
          value={qInput}
          onChange={(e) => setQInput(e.target.value)}
        />
        <div className="log-areas" role="group" aria-label={t("area")}>
          {["", ...LOG_AREAS].map((a) => (
            <button
              key={a || "all"}
              type="button"
              className="chip log-chip"
              aria-pressed={area === a}
              onClick={() => setArea(a)}
            >
              {a || t("allAreas")}
            </button>
          ))}
        </div>
      </div>
      {error && (
        <p className="page-error" role="alert">
          {t(error, { ns: "errors" })}
        </p>
      )}
      {records === null ? (
        !error && <p className="page-note">{t("loading")}</p>
      ) : records.length === 0 ? (
        <p className="page-note">
          {filtered ? t("emptyFiltered") : t("empty")}
        </p>
      ) : (
        <>
          <ul className="log-list" aria-label={t("list")}>
            {list}
          </ul>
          {more && (
            <button
              type="button"
              className="btn sm log-older"
              disabled={older}
              onClick={loadOlder}
            >
              {older ? t("loadingOlder") : t("loadOlder")}
            </button>
          )}
        </>
      )}
    </Page>
  );
}

// LevelSwitch is the minimum level, a radio group of three; the arrow keys
// move between them.
function LevelSwitch({
  level,
  onChange,
}: {
  level: LevelFilter;
  onChange: (l: LevelFilter) => void;
}) {
  const { t } = useTranslation("logs");
  const options: [LevelFilter, string][] = [
    ["all", t("levelAll")],
    ["warn", t("levelWarn")],
    ["error", t("levelError")],
  ];
  const onKeyDown = (e: ReactKeyboardEvent<HTMLSpanElement>) => {
    const step =
      e.key === "ArrowRight" || e.key === "ArrowDown"
        ? 1
        : e.key === "ArrowLeft" || e.key === "ArrowUp"
          ? -1
          : 0;
    if (step === 0) return;
    e.preventDefault();
    const i = options.findIndex(([l]) => l === level);
    const next = options[(i + step + options.length) % options.length][0];
    onChange(next);
    e.currentTarget
      .querySelector<HTMLElement>(`[data-level="${next}"]`)
      ?.focus();
  };
  return (
    <span
      className="log-seg"
      role="radiogroup"
      aria-label={t("level")}
      onKeyDown={onKeyDown}
    >
      {options.map(([l, label]) => (
        <button
          key={l}
          type="button"
          role="radio"
          data-level={l}
          aria-checked={level === l}
          tabIndex={level === l ? 0 : -1}
          onClick={() => onChange(l)}
        >
          {label}
        </button>
      ))}
    </span>
  );
}

function LevelLabel({ level }: { level: LogRecord["level"] }) {
  const { t } = useTranslation("logs");
  return (
    <span className={`log-lvl lvl-${level.toLowerCase()}`}>
      {t(`level${level}`)}
    </span>
  );
}

// LogRow is one row: a record, or a folded janitor pass. Expanded, a record
// shows every attr and a Copy button, a pass its members.
function LogRow({
  row,
  open,
  onToggle,
  projectName,
}: {
  row: Row;
  open: boolean;
  onToggle: () => void;
  projectName: (id: string) => string | undefined;
}) {
  const { t } = useTranslation("logs");
  const pass = row.kind === "pass";
  const level = pass ? row.level : row.record.level;
  const at = pass ? row.at : row.record.at;
  const areaName = pass ? "janitor" : row.record.area;
  const msg = pass ? t("janitorPass") : row.record.msg;
  const summary = pass
    ? passSummary(row.members)
    : recordSummary(row.record, projectName);
  return (
    <li className={`log-item${open ? " open" : ""}`}>
      <button
        type="button"
        className="log-row"
        aria-expanded={open}
        onClick={onToggle}
      >
        <span className="log-time">{formatTime(new Date(at))}</span>
        <LevelLabel level={level} />
        <span className="log-area">{areaName}</span>
        <span className="log-main">
          <span className="log-msg">{msg}</span>
          {summary && <span className="log-sum">{summary}</span>}
        </span>
      </button>
      {open &&
        (pass ? (
          <ul className="log-members">
            {row.members.map((m, i) => {
              // A day line before the first member of another day than the
              // one above it (the row's, for the first member).
              const d = dayOf(m.at);
              const above = i === 0 ? row.at : row.members[i - 1].at;
              return (
                <Fragment key={m.id}>
                  {d !== dayOf(above) && (
                    <li className="log-member-day">
                      {dayLabel(d, t("today"))}
                    </li>
                  )}
                  <li className="log-member">
                    <span className="log-time">
                      {formatTime(new Date(m.at))}
                    </span>
                    <LevelLabel level={m.level} />
                    <span className="log-member-sbx">{m.sandbox}</span>
                    <span className="log-member-proj">
                      {m.project ? (projectName(m.project) ?? "") : ""}
                    </span>
                    <span className="log-member-text">{janitorText(m)}</span>
                  </li>
                </Fragment>
              );
            })}
          </ul>
        ) : (
          <RecordDetail record={row.record} />
        ))}
    </li>
  );
}

type CopyState = "idle" | "copied" | "failed";

function RecordDetail({ record }: { record: LogRecord }) {
  const { t } = useTranslation("logs");
  const [copy, setCopy] = useState<CopyState>("idle");
  useEffect(() => {
    if (copy === "idle") return;
    const id = setTimeout(() => setCopy("idle"), 1500);
    return () => clearTimeout(id);
  }, [copy]);
  const pairs = recordPairs(record);
  return (
    <div className="log-detail">
      {pairs.length > 0 && (
        <pre className="log-attrs" aria-label={t("attrs")}>
          {pairs.map(([k, v]) => `${k}=${v}`).join("\n")}
        </pre>
      )}
      <button
        type="button"
        className="btn sm log-copy"
        onClick={() =>
          void copyText(recordLine(record)).then((ok) =>
            setCopy(ok ? "copied" : "failed"),
          )
        }
      >
        <span key={copy} className={copy !== "idle" ? "swap" : undefined}>
          {copy === "copied"
            ? t("copied")
            : copy === "failed"
              ? t("copyFailed")
              : t("copy")}
        </span>
      </button>
    </div>
  );
}
