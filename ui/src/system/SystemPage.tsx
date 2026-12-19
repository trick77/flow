import { useEffect, useMemo, useState } from "react";
import { useTranslation } from "react-i18next";

import {
  errorCode,
  getSandbox,
  getSystem,
  getSystemHistory,
  getSystemOperations,
  listHarnesses,
  sandboxDot,
} from "../api";
import type {
  ErrorCode,
  Harness,
  Sandbox,
  SandboxState,
  SystemHistory,
  SystemLive,
  SystemOperations,
  SystemPoint,
  SystemSize,
  SystemStatus,
} from "../api/types.gen";
import {
  formatAgo,
  formatBytes,
  formatDate,
  formatDuration,
  formatNumber,
  formatShare,
  formatTime,
} from "../i18n/format";
import { Page } from "../pages/Page";
import { useReveal } from "../pages/useReveal";
import { Segment } from "../shell";
import { extremes, uptime, type Point } from "./history";
import { LineChart } from "./LineChart";
import { Meter } from "./Meter";
import "./system.css";

const HISTORY_RANGES = ["1h", "24h", "7d", "14d"] as const;
const OPS_RANGES = ["24h", "7d", "30d"] as const;
type HistoryRange = (typeof HISTORY_RANGES)[number];
type OpsRange = (typeof OPS_RANGES)[number];

const STORAGE_KEY = "flow:system-page:v1";
// The status is read this often while the page is visible (ms), the history
// and the operations this often.
const POLL = 5000;
const HISTORY_POLL = 60_000;

// readPrefs restores both ranges; anything unknown is 24h.
function readPrefs(): { history: HistoryRange; operations: OpsRange } {
  const fallback = { history: "24h" as const, operations: "24h" as const };
  try {
    const raw = localStorage.getItem(STORAGE_KEY);
    if (!raw) return fallback;
    const stored: unknown = JSON.parse(raw);
    if (typeof stored !== "object" || stored === null) return fallback;
    const { history, operations } = stored as Record<string, unknown>;
    return {
      history: HISTORY_RANGES.find((r) => r === history) ?? fallback.history,
      operations:
        OPS_RANGES.find((r) => r === operations) ?? fallback.operations,
    };
  } catch {
    return fallback;
  }
}

const RANGE_KEYS = {
  "1h": "range1h",
  "24h": "range24h",
  "7d": "range7d",
  "14d": "range14d",
  "30d": "range30d",
} as const;

// The short names of the sandbox's states; the row's label says "Sandbox".
const STATE_KEYS = {
  none: "stateNone",
  setup: "stateSetup",
  warm: "stateWarm",
  stopping: "stateStopping",
  stopped: "stateStopped",
  failed: "stateFailed",
} as const satisfies Record<SandboxState, string>;

// The states in which the sandbox has no figures to give.
const DOWN_STATES: readonly SandboxState[] = ["none", "stopped", "failed"];

// useStatus reads the system status and the sandbox at once and every POLL
// while the page is visible, and again when it shows; one read at a time. A
// failed read keeps the last good answer.
function useStatus() {
  const [status, setStatus] = useState<SystemStatus | null>(null);
  const [sandbox, setSandbox] = useState<Sandbox | null>(null);
  const [failed, setFailed] = useState<ErrorCode | null>(null);
  // When the last answer came: the page's "now" for ages and uptime.
  const [now, setNow] = useState(() => Date.now());
  useEffect(() => {
    let alive = true;
    let asking = false;
    const ask = () => {
      if (asking) return;
      asking = true;
      void Promise.allSettled([getSystem(), getSandbox()]).then(([s, sb]) => {
        asking = false;
        if (!alive) return;
        setNow(Date.now());
        if (s.status === "fulfilled") {
          setStatus(s.value);
          setFailed(null);
        } else {
          setFailed(errorCode(s.reason));
        }
        if (sb.status === "fulfilled") setSandbox(sb.value);
      });
    };
    const tick = () => {
      if (!document.hidden) ask();
    };
    ask();
    const timer = setInterval(tick, POLL);
    document.addEventListener("visibilitychange", tick);
    return () => {
      alive = false;
      clearInterval(timer);
      document.removeEventListener("visibilitychange", tick);
    };
  }, []);
  return { status, sandbox, failed, now };
}

// Loaded is a read's last answer for the range it was asked for, and why the
// newest read failed if it did.
interface Loaded<R, T> {
  range: R;
  data?: T;
  failed?: ErrorCode;
}

// useRanged reads for a range on mount, on a range change, and every `every`
// ms while the page is visible and again when it shows; an answer for a range
// no longer chosen, or after unmount, is dropped.
function useRanged<R extends string, T>(
  range: R,
  read: (range: R) => Promise<T>,
  every: number,
): Loaded<R, T> | null {
  const [loaded, setLoaded] = useState<Loaded<R, T> | null>(null);
  useEffect(() => {
    let alive = true;
    const load = () => {
      read(range).then(
        (data) => {
          if (alive) setLoaded({ range, data });
        },
        (err: unknown) => {
          if (!alive) return;
          // The failure shows, the range's last good answer stays.
          setLoaded((l) => ({
            range,
            data: l?.range === range ? l.data : undefined,
            failed: errorCode(err),
          }));
        },
      );
    };
    const tick = () => {
      if (!document.hidden) load();
    };
    load();
    const timer = setInterval(tick, every);
    document.addEventListener("visibilitychange", tick);
    return () => {
      alive = false;
      clearInterval(timer);
      document.removeEventListener("visibilitychange", tick);
    };
  }, [range, read, every]);
  return loaded;
}

const COUNTER_KEYS = {
  turn_error: "counterTurnError",
  turn_lost: "counterTurnLost",
  provider_error: "counterProviderError",
  flow_restart: "counterFlowRestart",
} as const;

const WAIT_KEYS = {
  owner_approval: "waitOwnerApproval",
  owner_question: "waitOwnerQuestion",
  owner_plan: "waitOwnerPlan",
  check_queue: "waitCheckQueue",
  started_sessions: "waitStartedSessions",
} as const;

const DISK_KEYS = {
  "/": "diskRoot",
  "/srv/flow-home": "diskHome",
  "/srv/flow-work": "diskWork",
} as const;

const SIZE_KEYS = {
  "go-build": "sizeGoBuild",
  "go-mod": "sizeGoMod",
  npm: "sizeNpm",
  "golangci-lint": "sizeGolangciLint",
} as const;

function keyOf<K extends string, V>(map: Record<K, V>, key: string) {
  return Object.prototype.hasOwnProperty.call(map, key)
    ? map[key as K]
    : undefined;
}

type Row = "cpu" | "memory" | "processes";

const pick: Record<
  Row,
  { mean: (p: SystemPoint) => number; peak: (p: SystemPoint) => number }
> = {
  cpu: { mean: (p) => p.cpuAvg, peak: (p) => p.cpuMax },
  memory: { mean: (p) => p.memAvg, peak: (p) => p.memMax },
  processes: { mean: (p) => p.processesAvg, peak: (p) => p.processesMax },
};

const percentText = (v: number) =>
  formatNumber(v / 100, { style: "percent", maximumFractionDigits: 0 });
const countText = (v: number) => formatNumber(v, { maximumFractionDigits: 0 });

// SystemPage is the system page: the builds running, the sandbox's load now
// and over a range, what fills its disks, and how sessions and turns went.
// grace overrides how long it holds its content back for the first reads.
export function SystemPage({
  onBack,
  grace,
}: {
  onBack?: () => void;
  grace?: number;
}) {
  const { t } = useTranslation("system");
  const initial = useMemo(() => readPrefs(), []);
  const [historyRange, setHistoryRange] = useState<HistoryRange>(
    initial.history,
  );
  const [opsRange, setOpsRange] = useState<OpsRange>(initial.operations);
  // null until the list answers; a failed read lists none.
  const [harnesses, setHarnesses] = useState<Harness[] | null>(null);
  const { status, sandbox, failed, now } = useStatus();
  const history = useRanged(historyRange, getSystemHistory, HISTORY_POLL);
  const ops = useRanged(opsRange, getSystemOperations, HISTORY_POLL);
  const revealed = useReveal(
    (status !== null || failed !== null) &&
      history !== null &&
      ops !== null &&
      harnesses !== null,
    grace,
  );

  useEffect(() => {
    let alive = true;
    listHarnesses().then(
      (list) => {
        if (alive) setHarnesses(list);
      },
      () => {
        if (alive) setHarnesses([]);
      },
    );
    return () => {
      alive = false;
    };
  }, []);

  useEffect(() => {
    try {
      localStorage.setItem(
        STORAGE_KEY,
        JSON.stringify({ history: historyRange, operations: opsRange }),
      );
    } catch {
      // Storage may be unavailable; the page works without it.
    }
  }, [historyRange, opsRange]);

  const dateTime = (d: Date) =>
    t("dateTime", { date: formatDate(d), time: formatTime(d) });
  const ago = (iso: string) => {
    const ms = now - new Date(iso).getTime();
    return formatAgo(ms);
  };
  const sep = t("sep");
  const live = status?.live;
  // Without live figures, a stopped sandbox says so; any other state (or an
  // unknown one) means the figures did not come.
  const down = sandbox !== null && DOWN_STATES.includes(sandbox.state);

  if (!revealed) {
    return (
      <Page title={t("title")} lead={t("lead")} onBack={onBack}>
        {null}
      </Page>
    );
  }

  return (
    <Page title={t("title")} lead={t("lead")} onBack={onBack}>
      <section className="sys-sec" aria-labelledby="sys-versions">
        <div className="sys-sec-h">
          <h2 className="sys-h2" id="sys-versions">
            {t("versions")}
          </h2>
        </div>
        {failed && (
          <p className="page-error" role="alert">
            {t(failed, { ns: "errors" })}
          </p>
        )}
        {!status && !failed && <p className="page-note">{t("loading")}</p>}
        {status && (
          <Versions
            status={status}
            sandbox={sandbox}
            harnesses={harnesses ?? []}
            now={now}
            dateTime={dateTime}
            ago={ago}
          />
        )}
      </section>

      <section className="sys-sec" aria-labelledby="sys-resources">
        <div className="sys-sec-h ctl">
          <h2 className="sys-h2" id="sys-resources">
            {t("resources")}
          </h2>
          <Segment
            label={t("range")}
            options={HISTORY_RANGES.map((r) => [r, t(RANGE_KEYS[r])] as const)}
            value={historyRange}
            onChange={setHistoryRange}
          />
        </div>
        {history?.failed && (
          <p className="page-error" role="alert">
            {t(history.failed, { ns: "errors" })}
          </p>
        )}
        {!history && <p className="page-note">{t("loading")}</p>}
        {status && !live && (
          <p className="sys-note">
            {(() => {
              if (!down) return t("unavailableNote");
              const points = history?.data?.points ?? [];
              const last = points[points.length - 1];
              return last
                ? t("stoppedAt", { at: dateTime(new Date(last.at)) })
                : t("stopped");
            })()}
          </p>
        )}
        {(history || live) && (
          <Resources
            live={live}
            down={down}
            history={history?.data}
            range={history?.range ?? historyRange}
            now={now}
            dateTime={dateTime}
          />
        )}
        <ResourcesFoot status={status} history={history?.data} sep={sep} />
      </section>

      <section className="sys-sec" aria-labelledby="sys-storage">
        <div className="sys-sec-h">
          <h2 className="sys-h2" id="sys-storage">
            {t("storage")}
          </h2>
        </div>
        {!status && !failed && <p className="page-note">{t("loading")}</p>}
        {status && live && <Storage live={live} ago={ago} />}
        {status && !live && (
          <p className="sys-note">
            {down ? t("storageStopped") : t("storageUnavailable")}
          </p>
        )}
        {status && (
          <div className="sys-db">
            <span className="nm">
              {t("database")}
              <span className="k">{t("databaseWhere")}</span>
            </span>
            <span className="v">{formatBytes(status.databaseBytes)}</span>
          </div>
        )}
      </section>

      <section className="sys-sec" aria-labelledby="sys-operations">
        <div className="sys-sec-h ctl">
          <h2 className="sys-h2" id="sys-operations">
            {t("operations")}
          </h2>
          <Segment
            label={t("range")}
            options={OPS_RANGES.map((r) => [r, t(RANGE_KEYS[r])] as const)}
            value={opsRange}
            onChange={setOpsRange}
          />
        </div>
        {ops?.failed && (
          <p className="page-error" role="alert">
            {t(ops.failed, { ns: "errors" })}
          </p>
        )}
        {!ops && <p className="page-note">{t("loading")}</p>}
        {ops?.data && <Operations ops={ops.data} range={ops.range} />}
      </section>
    </Page>
  );
}

function Versions({
  status,
  sandbox,
  harnesses,
  now,
  dateTime,
  ago,
}: {
  status: SystemStatus;
  sandbox: Sandbox | null;
  harnesses: Harness[];
  now: number;
  dateTime: (d: Date) => string;
  ago: (iso: string) => string | null;
}) {
  const { t } = useTranslation("system");
  const sep = t("sep");
  const up = uptime(status.startedAt, now);
  const lastUsed = sandbox?.lastUsedAt ? ago(sandbox.lastUsedAt) : undefined;
  return (
    <div className="sys-kv">
      <div className="sys-kv-row">
        <span className="k">{t("flow")}</span>
        <span className="v">{status.version}</span>
      </div>
      {sandbox?.flowdVersion && (
        <div className="sys-kv-row">
          <span className="k">{t("flowd")}</span>
          <span className="v">{sandbox.flowdVersion}</span>
        </div>
      )}
      {harnesses.map((h) => (
        <div className="sys-kv-row" key={h.id}>
          <span className="k">{h.name}</span>
          <span className="v">
            {h.pinned}{" "}
            <span className="m">
              {t("pinned")}
              {h.latest && sep + t("latest", { version: h.latest })}
            </span>
            {h.updateAvailable && (
              <span className="hint">{t("updateAvailable")}</span>
            )}
          </span>
        </div>
      ))}
      {sandbox && (
        <div className="sys-kv-row">
          <span className="k">{t("sandbox")}</span>
          <span className="v">
            <span className={`sys-state tone-${sandboxDot(sandbox)}`}>
              <span className="chip-dot" aria-hidden="true" />
              {STATE_KEYS[sandbox.state]
                ? t(STATE_KEYS[sandbox.state])
                : sandbox.state}
            </span>
            {lastUsed !== undefined && (
              <span className="m">
                {sep +
                  (lastUsed === null
                    ? t("lastUsedNow")
                    : t("lastUsedAgo", { ago: lastUsed }))}
              </span>
            )}
          </span>
        </div>
      )}
      {up && (
        <div className="sys-kv-row">
          <span className="k">{t("uptime")}</span>
          <span className="v">
            {formatDuration(up.ms)}
            <span className="m">
              {sep + t("since", { at: dateTime(up.since) })}
            </span>
          </span>
        </div>
      )}
    </div>
  );
}

function Resources({
  live,
  down,
  history,
  range,
  now,
  dateTime,
}: {
  live?: SystemLive;
  // The sandbox is stopped: a row without a figure says "not running".
  down: boolean;
  history?: SystemHistory;
  range: HistoryRange;
  now: number;
  dateTime: (d: Date) => string;
}) {
  const { t } = useTranslation("system");
  const points = history?.points ?? [];
  const last = points[points.length - 1];
  const step = (history?.stepSeconds ?? 60) * 1000;
  const from = history ? new Date(history.from).getTime() : now;
  const to = history ? new Date(history.to).getTime() : now;
  const series = (row: Row): Point[] =>
    points.map((p) => ({ t: new Date(p.at).getTime(), v: pick[row].mean(p) }));

  const rows: {
    row: Row;
    name: string;
    value?: string;
    meter?: { value: number; max: number };
    sub: string;
    format: (v: number) => string;
  }[] = [
    {
      row: "cpu",
      name: t("cpu"),
      value: live && percentText(live.cpuSomeAvg10),
      meter: live && { value: live.cpuSomeAvg10, max: 100 },
      sub: live ? t("cpuSub") : t("cpuSubShort"),
      format: percentText,
    },
    {
      row: "memory",
      name: t("memory"),
      value: live && formatBytes(live.memCurrent),
      meter: live && { value: live.memCurrent, max: live.memMax },
      sub: live
        ? live.memMax > 0
          ? t("ofLimit", {
              used: formatBytes(live.memCurrent),
              limit: formatBytes(live.memMax),
              share: formatShare(live.memCurrent / live.memMax),
            })
          : t("noLimit")
        : last && last.memLimit > 0
          ? t("limit", { value: formatBytes(last.memLimit) })
          : "",
      format: formatBytes,
    },
    {
      row: "processes",
      name: t("processes"),
      value:
        live && (live.processes > 0 ? countText(live.processes) : t("none")),
      meter: live && { value: live.processes, max: live.processLimit },
      sub: live
        ? live.processLimit > 0
          ? t("ofLimit", {
              used: countText(live.processes),
              limit: countText(live.processLimit),
              share: formatShare(live.processes / live.processLimit),
            })
          : ""
        : last && last.processLimit > 0
          ? t("limit", { value: countText(last.processLimit) })
          : "",
      format: countText,
    },
  ];

  return (
    <div className="sys-res">
      {rows.map((r) => {
        const range2 = extremes(points, pick[r.row].mean, pick[r.row].peak);
        return (
          <div className="sys-res-row" key={r.row} data-row={r.row}>
            <div className="sys-res-l">
              <div className="sys-res-h">
                <span className="nm">{r.name}</span>
                {r.value !== undefined ? (
                  <span className="v">{r.value}</span>
                ) : (
                  <span className="v mut">
                    {down ? t("notRunning") : t("unavailable")}
                  </span>
                )}
              </div>
              {r.meter && (
                <Meter value={r.meter.value} max={r.meter.max} label={r.name} />
              )}
              {r.sub && <div className="sys-res-sub">{r.sub}</div>}
            </div>
            <div className="sys-spark">
              <LineChart
                series={[{ key: r.row, label: r.name, points: series(r.row) }]}
                from={from}
                to={to}
                step={step}
                formatValue={r.format}
                formatTime={(time) => dateTime(new Date(time))}
                title={t("chartTitle", { name: r.name, range })}
              />
              <div className="sys-spark-mm">
                <span>
                  <span className="lab">{t("chartMax")}</span>
                  {range2 ? r.format(range2.max) : t("none")}
                </span>
                <span>
                  <span className="lab">{t("chartMin")}</span>
                  {range2 ? r.format(range2.min) : t("none")}
                </span>
              </div>
            </div>
          </div>
        );
      })}
    </div>
  );
}

function ResourcesFoot({
  status,
  history,
  sep,
}: {
  status: SystemStatus | null;
  history?: SystemHistory;
  sep: string;
}) {
  const { t } = useTranslation("system");
  const points = history?.points ?? [];
  const limit =
    status?.live?.memMax || points[points.length - 1]?.memLimit || 0;
  const host = status?.hostMemoryBytes;
  if (!host && !limit) return null;
  return (
    <div className="sys-res-foot">
      {host ? (
        <>
          {t("hostMemory")} <b>{formatBytes(host)}</b>
        </>
      ) : null}
      {host && limit ? sep : null}
      {limit ? t("sandboxLimit", { size: formatBytes(limit) }) : null}
    </div>
  );
}

function Storage({
  live,
  ago,
}: {
  live: SystemLive;
  ago: (iso: string) => string | null;
}) {
  const { t } = useTranslation("system");
  const sized = live.sizedAt ? ago(live.sizedAt) : undefined;
  const largest = Math.max(0, ...live.sizes.map((s) => s.bytes));
  const sizeName = (s: SystemSize) => {
    if (s.kind === "project") return s.name;
    if (s.kind === "docker") return t("sizeDocker");
    if (s.kind === "logs") return t("sizeLogs");
    const key = keyOf(SIZE_KEYS, s.name);
    return key ? t(key) : s.name;
  };
  return (
    <>
      <div className="sys-fs">
        {live.disks.map((d) => {
          const key = keyOf(DISK_KEYS, d.mount);
          const name = key ? t(key) : d.mount;
          return (
            <div className="sys-fs-row" key={d.mount}>
              <span className="nm">
                {name}
                <span className="k">{d.mount}</span>
              </span>
              <Meter value={d.used} max={d.total} label={name} />
              <span className="v">
                {formatBytes(d.used)}{" "}
                <span className="m">
                  {t("diskOf", {
                    total: formatBytes(d.total),
                    share: formatShare(d.total > 0 ? d.used / d.total : 0),
                  })}
                </span>
              </span>
            </div>
          );
        })}
      </div>
      <div className="sys-sec-h">
        <h3 className="sys-h3">{t("uses")}</h3>
        {sized !== undefined && (
          <span className="sys-aside">
            {sized === null ? t("sizedNow") : t("sizedAgo", { ago: sized })}
          </span>
        )}
      </div>
      {sized === undefined ? (
        <p className="sys-note">{t("measuring")}</p>
      ) : (
        <div className="sys-rank">
          {live.sizes.map((s) => (
            <div
              className="sys-rank-row"
              key={`${s.kind}:${s.name}`}
              data-kind={s.kind}
            >
              <span className="sys-rank-nm">
                {sizeName(s)}
                {s.kind === "project" && (
                  <span className="k">{t("kindProject")}</span>
                )}
              </span>
              <span className="sys-rank-v">{formatBytes(s.bytes)}</span>
              <span className="sys-rank-track">
                <span
                  style={{
                    width: `${largest > 0 ? (s.bytes / largest) * 100 : 0}%`,
                  }}
                />
              </span>
            </div>
          ))}
        </div>
      )}
    </>
  );
}

function Operations({
  ops,
  range,
}: {
  ops: SystemOperations;
  range: OpsRange;
}) {
  const { t } = useTranslation("system");
  const longest = Math.max(0, ...ops.waits.map((w) => w.totalMs));
  const totals: [string, string, string][] = [
    [t("sessionsRunning"), countText(ops.sessionsRunning), t("now")],
    [t("sessionsWaiting"), countText(ops.sessionsWaiting), t("now")],
    [t("sessionsIdle"), countText(ops.sessionsIdle), t("now")],
    [t("turns"), countText(ops.turns), t("inRange", { range })],
    [
      t("errorRate"),
      ops.turns > 0
        ? formatNumber(ops.turnErrors / ops.turns, {
            style: "percent",
            maximumFractionDigits: 1,
          })
        : t("none"),
      t("inRange", { range }),
    ],
  ];
  return (
    <>
      <div className="sys-totals">
        {totals.map(([label, value, sub]) => (
          <div className="sys-tot" key={label}>
            <div className="l">{label}</div>
            <div className="v">{value}</div>
            <div className="s">{sub}</div>
          </div>
        ))}
      </div>
      <div className="sys-lists">
        <section className="sys-list" aria-labelledby="sys-reliability">
          <div className="sys-sec-h">
            <h3 className="sys-h3" id="sys-reliability">
              {t("reliability")}
            </h3>
          </div>
          <div className="sys-rank">
            {ops.counters.map((c) => {
              const key = keyOf(COUNTER_KEYS, c.counter);
              return (
                <div className="sys-rank-row" key={c.counter}>
                  <span className="sys-rank-nm">
                    {key ? t(key) : c.counter}
                  </span>
                  <span className={`sys-rank-v${c.count ? "" : " zero"}`}>
                    {countText(c.count)}
                  </span>
                </div>
              );
            })}
          </div>
        </section>
        <section className="sys-list" aria-labelledby="sys-waiting">
          <div className="sys-sec-h">
            <h3 className="sys-h3" id="sys-waiting">
              {t("waiting")}
            </h3>
          </div>
          <div className="sys-rank">
            {ops.waits.map((w) => {
              const key = keyOf(WAIT_KEYS, w.reason);
              return (
                <div className="sys-rank-row" key={w.reason}>
                  <span className="sys-rank-nm">{key ? t(key) : w.reason}</span>
                  <span className={`sys-rank-v${w.totalMs ? "" : " zero"}`}>
                    {formatDuration(w.totalMs)}
                  </span>
                  <span className="sys-rank-track">
                    <span
                      className={w.totalMs ? undefined : "none"}
                      style={{
                        width: `${longest > 0 ? (w.totalMs / longest) * 100 : 0}%`,
                      }}
                    />
                  </span>
                  <span className="sys-rank-sub">
                    {t("times", { count: w.count, n: countText(w.count) })}
                  </span>
                </div>
              );
            })}
          </div>
        </section>
      </div>
    </>
  );
}
