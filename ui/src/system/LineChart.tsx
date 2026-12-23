import {
  useId,
  useLayoutEffect,
  useMemo,
  useRef,
  useState,
  type KeyboardEvent as ReactKeyboardEvent,
  type PointerEvent as ReactPointerEvent,
} from "react";
import { useTranslation } from "react-i18next";

// The Usage page draws this chart too.
import "../i18n/lazy/system";
import { nearest, niceTicks, scale, segments, type Point } from "./history";
import "./system.css";

// LineSeries is one line: its key, label and points (oldest first); dashed
// draws it dashed.
export interface LineSeries {
  key: string;
  label: string;
  points: Point[];
  dashed?: boolean;
}

const DAY = 24 * 60 * 60 * 1000;

function labelWidth(text: string): number {
  return text.length * 6.2;
}

function path(
  run: Point[],
  x: (t: number) => number,
  y: (v: number) => number,
) {
  return run
    .map(
      (p, i) =>
        `${i === 0 ? "M" : "L"}${x(p.t).toFixed(1)} ${y(p.v).toFixed(1)}`,
    )
    .join("");
}

// heldPath is a step line: each value holds until the next point, the last
// one up to end; a point before start enters at start.
function heldPath(
  points: Point[],
  start: number,
  end: number,
  x: (t: number) => number,
  y: (v: number) => number,
) {
  const at = (t: number) => x(Math.min(end, Math.max(start, t))).toFixed(1);
  return (
    points
      .map((p, i) =>
        i === 0
          ? `M${at(p.t)} ${y(p.v).toFixed(1)}`
          : `H${at(p.t)}V${y(p.v).toFixed(1)}`,
      )
      .join("") + `H${at(end)}`
  );
}

// LineChart draws series over a time window as lines, hand-built in SVG. A
// line breaks where a sample is missing (consecutive points more than 1.5
// steps apart); a single series gets a faint area under it. Hover and focus
// (the arrow keys step) show the nearest time's values; a visually hidden
// table repeats them. axis adds y ticks and day labels; without it the chart
// is the compact form beside a figure. hold draws each series as a step line
// whose value holds until its next point and its last up to `to`, without
// gaps; step then plays no part.
export function LineChart({
  series,
  from,
  to,
  step,
  yMax,
  height,
  formatValue,
  formatTime,
  formatDay,
  title,
  limit,
  axis = false,
  hold = false,
}: {
  series: LineSeries[];
  from: number;
  to: number;
  step: number;
  yMax?: number;
  height?: number;
  formatValue: (v: number) => string;
  formatTime: (t: number) => string;
  // The axis' day labels; formatTime without it.
  formatDay?: (t: number) => string;
  title: string;
  limit?: { value: number; label: string };
  axis?: boolean;
  hold?: boolean;
}) {
  const { t } = useTranslation("system");
  const host = useRef<HTMLDivElement>(null);
  const tip = useRef<HTMLDivElement>(null);
  const [width, setWidth] = useState(600);
  const [shown, setShown] = useState<number | null>(null);
  const [tipLeft, setTipLeft] = useState(0);
  const statusId = useId();
  const h = height ?? (axis ? 200 : 56);

  // Measured before the first paint: a chart drawn at the default width and
  // redrawn a frame later flickers.
  useLayoutEffect(() => {
    const el = host.current;
    if (!el) return;
    const measure = () =>
      setWidth(Math.max(120, Math.round(el.clientWidth || 600)));
    measure();
    if (typeof ResizeObserver === "undefined") return;
    const observer = new ResizeObserver(measure);
    observer.observe(el);
    return () => observer.disconnect();
  }, []);

  const times = useMemo(() => {
    const set = new Set<number>();
    for (const s of series) for (const p of s.points) set.add(p.t);
    return [...set].sort((a, b) => a - b);
  }, [series]);
  const values = useMemo(() => {
    const all = series.flatMap((s) => s.points.map((p) => p.v));
    if (limit) all.push(limit.value);
    return all;
  }, [series, limit]);
  const { lo, hi } = scale(values, { yMax, axis });
  const ticks = axis ? niceTicks(hi) : [];

  const top = axis ? 8 : 4;
  const bottom = axis ? 22 : 4;
  const left = axis
    ? Math.ceil(Math.max(...ticks.map((v) => labelWidth(formatValue(v))))) + 10
    : 0;
  const right = axis ? 6 : 0;
  const plotW = Math.max(1, width - left - right);
  const plotH = Math.max(1, h - top - bottom);
  const baseY = h - bottom;
  // Points are buckets' starts: the last one sits one step before the end.
  // Held values are reports: the last one holds up to the window's end.
  const end = Math.max(from + 1, hold ? to : to - step);
  const xOf = (time: number) => left + ((time - from) / (end - from)) * plotW;
  const yOf = (v: number) =>
    top + (1 - (v - lo) / Math.max(hi - lo, 1e-9)) * plotH;

  // A held series' value at a time is its last point up to it.
  const valueAt = (s: LineSeries, time: number): Point | undefined => {
    if (!hold) return s.points.find((p) => p.t === time);
    let v: number | undefined;
    for (const p of s.points) {
      if (p.t > time) break;
      v = p.v;
    }
    return v === undefined ? undefined : { t: time, v };
  };

  const shownTime = shown !== null ? times[shown] : undefined;
  const tipX = shownTime !== undefined ? xOf(shownTime) : null;

  useLayoutEffect(() => {
    if (tipX === null) return;
    const tipW = tip.current?.offsetWidth ?? 120;
    setTipLeft(Math.max(0, Math.min(width - tipW, tipX - tipW / 2)));
  }, [tipX, width]);

  const onPointerMove = (e: ReactPointerEvent<HTMLDivElement>) => {
    if (times.length === 0) return;
    const rect = e.currentTarget.getBoundingClientRect();
    const x = e.clientX - rect.left;
    const time = from + ((x - left) / plotW) * (end - from);
    setShown(nearest(times, time));
  };
  const onKeyDown = (e: ReactKeyboardEvent<HTMLDivElement>) => {
    if (times.length === 0) return;
    const last = times.length - 1;
    let next: number | null = null;
    const at = shown ?? last;
    if (e.key === "ArrowLeft") next = Math.max(0, at - 1);
    else if (e.key === "ArrowRight") next = Math.min(last, at + 1);
    else if (e.key === "Home") next = 0;
    else if (e.key === "End") next = last;
    else if (e.key === "Escape") {
      setShown(null);
      return;
    }
    if (next === null) return;
    e.preventDefault();
    setShown(next);
  };

  const single = series.length === 1;
  const firstPoints = series[0]?.points ?? [];
  const lastPoint = firstPoints[firstPoints.length - 1];
  // The data ends before the window does: mark where.
  const endMark =
    !hold && lastPoint !== undefined && end - lastPoint.t > step * 1.5
      ? xOf(lastPoint.t)
      : null;
  const days: number[] = [];
  if (axis) {
    const d = new Date(from);
    d.setHours(0, 0, 0, 0);
    for (let at = d.getTime() + DAY; at < to; at += DAY) days.push(at);
  }
  const every = Math.max(1, Math.ceil(days.length / 7));
  const dayLabels = days.filter((_, i) => i % every === 0);

  return (
    <div className={axis ? "sys-chart axis" : "sys-chart"} ref={host}>
      <div
        className="sys-plot"
        style={{ height: h }}
        tabIndex={times.length > 0 ? 0 : undefined}
        role="group"
        aria-label={title}
        aria-describedby={statusId}
        onPointerMove={onPointerMove}
        onPointerLeave={() => setShown(null)}
        onFocus={() => setShown(times.length > 0 ? times.length - 1 : null)}
        onBlur={() => setShown(null)}
        onKeyDown={onKeyDown}
      >
        <svg
          width={width}
          height={h}
          viewBox={`0 0 ${width} ${h}`}
          aria-hidden="true"
        >
          {ticks.map((tick) => (
            <g key={tick}>
              {tick > 0 && (
                <line
                  className="sys-grid"
                  x1={left}
                  x2={width - right}
                  y1={Math.round(yOf(tick)) + 0.5}
                  y2={Math.round(yOf(tick)) + 0.5}
                />
              )}
              <text
                x={left - 8}
                y={Math.round(yOf(tick)) + 0.5}
                textAnchor="end"
                dominantBaseline="middle"
              >
                {formatValue(tick)}
              </text>
            </g>
          ))}
          {dayLabels.map((day) => (
            <text
              key={day}
              x={xOf(day)}
              y={baseY + 8}
              textAnchor="middle"
              dominantBaseline="hanging"
            >
              {(formatDay ?? formatTime)(day)}
            </text>
          ))}
          <line
            className="sys-base"
            x1={left}
            x2={width - right}
            y1={baseY - 0.5}
            y2={baseY - 0.5}
          />
          {limit && limit.value >= lo && limit.value <= hi && (
            <g className="sys-limit">
              <line
                x1={left}
                x2={width - right}
                y1={Math.round(yOf(limit.value)) + 0.5}
                y2={Math.round(yOf(limit.value)) + 0.5}
              />
              <text
                x={width - right}
                y={Math.round(yOf(limit.value)) - 4}
                textAnchor="end"
              >
                {limit.label}
              </text>
            </g>
          )}
          {series.map((s, i) => {
            const cls = `sys-line${i > 0 ? " dim" : ""}${s.dashed ? " dashed" : ""}`;
            if (hold) {
              if (s.points.length === 0) return null;
              const d = heldPath(s.points, from, end, xOf, yOf);
              const x0 = xOf(Math.max(from, s.points[0].t)).toFixed(1);
              return (
                <g key={s.key} data-series={s.key}>
                  {single && (
                    <path className="sys-area" d={`${d}V${baseY}H${x0}Z`} />
                  )}
                  <path className={cls} data-run="" d={d} />
                </g>
              );
            }
            const runs = segments(s.points, step);
            return (
              <g key={s.key} data-series={s.key}>
                {single &&
                  runs.map((run) =>
                    run.length > 1 ? (
                      <path
                        key={`a${run[0].t}`}
                        className="sys-area"
                        d={`${path(run, xOf, yOf)}L${xOf(run[run.length - 1].t).toFixed(1)} ${baseY}L${xOf(run[0].t).toFixed(1)} ${baseY}Z`}
                      />
                    ) : null,
                  )}
                {runs.map((run) =>
                  run.length > 1 ? (
                    <path
                      key={run[0].t}
                      className={cls}
                      data-run=""
                      d={path(run, xOf, yOf)}
                    />
                  ) : (
                    <circle
                      key={run[0].t}
                      className={`${cls} lone`}
                      data-run=""
                      cx={xOf(run[0].t)}
                      cy={yOf(run[0].v)}
                      r={1.4}
                    />
                  ),
                )}
              </g>
            );
          })}
          {endMark !== null && (
            <line
              className="sys-gapmark"
              x1={endMark}
              x2={endMark}
              y1={top}
              y2={baseY}
            />
          )}
          {shownTime !== undefined && (
            <g>
              <line
                className="sys-guide"
                x1={xOf(shownTime)}
                x2={xOf(shownTime)}
                y1={0}
                y2={baseY}
              />
              {series.map((s) => {
                const p = valueAt(s, shownTime);
                return p ? (
                  <circle
                    key={s.key}
                    className="sys-dot"
                    cx={xOf(p.t)}
                    cy={yOf(p.v)}
                    r={3.5}
                  />
                ) : null;
              })}
            </g>
          )}
        </svg>
        {times.length === 0 && (
          <div className="sys-chart-empty">{t("noSamples")}</div>
        )}
      </div>
      <div role="status" id={statusId}>
        {shownTime !== undefined && (
          <div
            className="sys-tip"
            ref={tip}
            style={{ left: tipLeft, bottom: h + 8 }}
          >
            {single ? (
              <p className="sys-tip-h">
                {(() => {
                  const p = valueAt(series[0], shownTime);
                  return p ? formatValue(p.v) : t("none");
                })()}
              </p>
            ) : (
              series.map((s) => {
                const p = valueAt(s, shownTime);
                return (
                  <div className="sys-tip-row" key={s.key}>
                    <span className="nm">{s.label}</span>
                    <span className="v">
                      {p ? formatValue(p.v) : t("none")}
                    </span>
                  </div>
                );
              })
            )}
            <div className="sys-tip-t">{formatTime(shownTime)}</div>
          </div>
        )}
      </div>
      <table className="sys-sr">
        <caption>{title}</caption>
        <thead>
          <tr>
            <th>{t("chartTime")}</th>
            {series.map((s) => (
              <th key={s.key}>{s.label}</th>
            ))}
          </tr>
        </thead>
        <tbody>
          {times.map((time) => (
            <tr key={time}>
              <td>{formatTime(time)}</td>
              {series.map((s) => {
                const p = valueAt(s, time);
                return <td key={s.key}>{p ? formatValue(p.v) : t("none")}</td>;
              })}
            </tr>
          ))}
        </tbody>
      </table>
    </div>
  );
}
