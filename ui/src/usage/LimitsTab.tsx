import { useEffect, useId, useState } from "react";
import { useTranslation } from "react-i18next";

import { errorCode, getUsageLimits } from "../api";
import type { ErrorCode, UsageLimit, UsageLimits } from "../api/types.gen";
import {
  formatAgo,
  formatDate,
  formatDateTime,
  formatDayShort,
  formatShare,
  formatTime,
} from "../i18n/format";
import { useReveal } from "../pages/useReveal";
import { LineChart, type LineSeries } from "../system/LineChart";
import { Meter } from "../system/Meter";

// The limits are read again this often while the tab is visible (ms).
const POLL = 60_000;
const WEEK = 7 * 24 * 60 * 60 * 1000;

const LABELS = {
  five_hour: "limitFiveHour",
  seven_day: "limitSevenDay",
  seven_day_opus: "limitSevenDayOpus",
  seven_day_sonnet: "limitSevenDaySonnet",
  // Despite its name, Fable's own weekly window (timeline/Cards.tsx).
  seven_day_overage_included: "limitSevenDayFable",
} as const;

const known = (limitType: string): limitType is keyof typeof LABELS =>
  Object.prototype.hasOwnProperty.call(LABELS, limitType);

// The overage credits stay in the ledger, not on the tab: neither as a row
// nor as a chart series.
const shown = (l: { limitType: string }) => l.limitType !== "overage";

// The windows that lead, in this order; the rest follow as returned.
const FIRST = ["five_hour", "seven_day"];

const keyOf = (l: { provider: string; limitType: string }) =>
  `${l.provider}/${l.limitType}`;

function rankOf(limitType: string): number {
  const i = FIRST.indexOf(limitType);
  return i < 0 ? FIRST.length : i;
}

// ordered puts the leading windows first; the sort is stable, so the rest
// keep the server's order.
function ordered<T extends { limitType: string }>(items: readonly T[]): T[] {
  return [...items].sort((a, b) => rankOf(a.limitType) - rankOf(b.limitType));
}

// localDay is the browser-local calendar day of a time as YYYY-MM-DD.
function localDay(t: number): string {
  const d = new Date(t);
  const pad = (n: number) => String(n).padStart(2, "0");
  return `${d.getFullYear()}-${pad(d.getMonth() + 1)}-${pad(d.getDate())}`;
}

// Report is one reported utilisation and when its window resets.
type Report = { t: number; v: number; resets?: number };

// withResets orders a series' reports and ends a held value at its window's
// reset when that comes before the next report (or now): the series drops to
// 0 there, a reset window starts empty.
function withResets(reports: readonly Report[], now: number) {
  const sorted = [...reports].sort((a, b) => a.t - b.t);
  const out: { t: number; v: number }[] = [];
  sorted.forEach((p, i) => {
    out.push({ t: p.t, v: p.v });
    const next = i + 1 < sorted.length ? sorted[i + 1].t : now;
    if (p.resets !== undefined && p.resets > p.t && p.resets < next) {
      out.push({ t: p.resets, v: 0 });
    }
  });
  return out;
}

// useLimits reads the limits on mount and every POLL while the page is
// visible, and again when it shows; one read at a time. A failed read keeps
// the last good answer.
function useLimits(fixedNow?: number) {
  const [data, setData] = useState<UsageLimits | null>(null);
  const [failed, setFailed] = useState<ErrorCode | null>(null);
  // When the last answer came: the tab's "now" for ages and the chart.
  const [now, setNow] = useState(() => fixedNow ?? Date.now());
  useEffect(() => {
    let alive = true;
    let asking = false;
    const ask = () => {
      if (asking) return;
      asking = true;
      getUsageLimits().then(
        (answer) => {
          asking = false;
          if (!alive) return;
          setNow(fixedNow ?? Date.now());
          setData(answer);
          setFailed(null);
        },
        (err: unknown) => {
          asking = false;
          if (!alive) return;
          setFailed(errorCode(err));
        },
      );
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
  }, [fixedNow]);
  return { data, failed, now };
}

// LimitsTab is the Usage page's Limits tab: the Claude subscription's limit
// windows as last reported, and their utilisation over the last 7 days.
// now fixes the clock for ages and the chart window.
export function LimitsTab({ now: fixedNow }: { now?: number }) {
  const { t } = useTranslation("usage");
  const { data: answer, failed, now } = useLimits(fixedNow);
  const data = answer && {
    limits: answer.limits.filter(shown),
    history: answer.history.filter(shown),
  };
  const revealed = useReveal(data !== null || failed !== null);
  const id = useId();
  const headingId = `${id}-h`;
  const chartId = `${id}-chart`;

  const label = (limitType: string): string =>
    known(limitType) ? t(LABELS[limitType]) : limitType;

  if (!data) {
    return failed ? (
      <p className="page-error" role="alert">
        {t(failed, { ns: "errors" })}
      </p>
    ) : (
      revealed && <p className="page-note">{t("loading")}</p>
    );
  }

  const error = failed && (
    <p className="page-error" role="alert">
      {t(failed, { ns: "errors" })}
    </p>
  );

  if (data.limits.length === 0 && data.history.length === 0) {
    return (
      <>
        {error}
        <p className="page-note">{t("limitsEmpty")}</p>
      </>
    );
  }

  const from = now - WEEK;
  const byKey = new Map<
    string,
    { key: string; label: string; points: Report[] }
  >();
  // Series follow the rows' order; history-only types come after.
  for (const l of ordered(data.limits)) {
    byKey.set(keyOf(l), {
      key: keyOf(l),
      label: label(l.limitType),
      points: [],
    });
  }
  for (const p of ordered(data.history)) {
    const key = keyOf(p);
    let s = byKey.get(key);
    if (!s) {
      s = { key, label: label(p.limitType), points: [] };
      byKey.set(key, s);
    }
    const resets = p.resetsAt ? Date.parse(p.resetsAt) : NaN;
    s.points.push({
      t: Date.parse(p.at),
      v: p.utilization,
      resets: Number.isNaN(resets) ? undefined : resets,
    });
  }
  const series: LineSeries[] = [...byKey.values()]
    .filter((s) => s.points.length > 0)
    .map((s, i) => ({
      key: s.key,
      label: s.label,
      points: withResets(s.points, now),
      dashed: i > 0,
    }));

  return (
    <section className="up-sec" aria-labelledby={headingId}>
      {error}
      <div className="up-sec-h">
        <h2 className="up-h2" id={headingId}>
          {t("limitsHeading")}
        </h2>
      </div>
      {data.limits.length > 0 && (
        <div className="up-lim">
          {ordered(data.limits).map((l) => (
            <LimitRow
              key={keyOf(l)}
              limit={l}
              label={label(l.limitType)}
              now={now}
            />
          ))}
        </div>
      )}
      {series.length > 0 && (
        <section className="up-lim-chart" aria-labelledby={chartId}>
          <div className="up-sec-h">
            <h3 className="up-h3" id={chartId}>
              {t("limitsChart")}
            </h3>
            <span className="up-aside">
              {t("window", {
                first: formatDate(new Date(from)),
                last: formatDate(new Date(now)),
              })}
            </span>
          </div>
          <div className="up-lim-legend">
            {series.map((s, i) => (
              <span key={s.key}>
                <svg width="18" height="8" aria-hidden="true">
                  <line
                    className={`sys-line${i > 0 ? " dim dashed" : ""}`}
                    x1="1"
                    x2="17"
                    y1="4"
                    y2="4"
                  />
                </svg>
                {s.label}
              </span>
            ))}
            <span>
              <svg width="18" height="8" aria-hidden="true">
                <g className="sys-limit">
                  <line x1="1" x2="17" y1="4.5" y2="4.5" />
                </g>
              </svg>
              {t("limitLine")}
            </span>
          </div>
          <LineChart
            series={series}
            from={from}
            to={now}
            step={60_000}
            yMax={1}
            hold
            axis
            limit={{ value: 1, label: t("limitLine") }}
            formatValue={formatShare}
            formatTime={(time) => formatDateTime(new Date(time))}
            formatDay={(time) => formatDayShort(localDay(time))}
            title={t("limitsChartTitle")}
          />
        </section>
      )}
      <p className="up-lim-note">{t("limitsNote")}</p>
    </section>
  );
}

// LimitRow is one limit window: name, meter, percent, when it resets and how
// long its state has not changed.
function LimitRow({
  limit,
  label,
  now,
}: {
  limit: UsageLimit;
  label: string;
  now: number;
}) {
  const { t } = useTranslation("usage");
  const resets = limit.resetsAt ? new Date(limit.resetsAt) : null;
  const valid = resets !== null && !Number.isNaN(resets.getTime());
  const unchanged = formatAgo(now - Date.parse(limit.changedAt));
  const parts = [
    valid &&
      t("limitResets", {
        time:
          localDay(resets.getTime()) === localDay(now)
            ? formatTime(resets)
            : formatDateTime(resets),
      }),
    unchanged === null
      ? t("limitChangedNow")
      : t("limitUnchanged", { duration: unchanged }),
  ].filter((p): p is string => typeof p === "string");
  const used = limit.utilization;
  return (
    <div className="up-lim-row">
      <span className="nm">{label}</span>
      <span className="pc">
        {used === undefined ? t("none") : formatShare(used)}
      </span>
      {used !== undefined && (
        <div className="mt">
          <Meter value={used} max={1} label={label} />
        </div>
      )}
      <span className="sub">
        {parts.join(t("limitSep"))}
        {limit.status === "rejected" && (
          <>
            {t("limitSep")}
            <span className="up-lim-hit">{t("limitReached")}</span>
          </>
        )}
      </span>
    </div>
  );
}
