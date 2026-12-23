import { useLayoutEffect, useRef, useState, type CSSProperties } from "react";
import { useTranslation } from "react-i18next";

import {
  formatCompact,
  formatDay,
  formatDayShort,
  formatNumber,
  formatTimeSpan,
  formatUsd,
} from "../i18n/format";
import { ticks, timeTicks, type Bucket, type Measure } from "./report";

// Series is one model in the chart: its key, label and colour.
export interface Series {
  key: string;
  label: string;
  color: string;
}

// ChartMeasure is what the bars stand for: a Measure, or time in ms.
type ChartMeasure = Measure | "time";

function valueText(value: number, measure: ChartMeasure): string {
  if (measure === "time") return formatTimeSpan(value);
  return measure === "cost" ? formatUsd(value) : formatCompact(value);
}

function tickText(
  value: number,
  measure: ChartMeasure,
  whole: boolean,
): string {
  // A time axis starts at a bare 0: "0 s" reads like a unit the steps lack.
  if (measure === "time" && value === 0) return "0";
  if (measure !== "cost") return valueText(value, measure);
  if (whole) return `$${formatNumber(value, { maximumFractionDigits: 0 })}`;
  return formatUsd(value);
}

function labelWidth(text: string): number {
  const ctx = document.createElement("canvas").getContext("2d");
  if (!ctx) return text.length * 6.5;
  ctx.font = '10.5px "Flow Sans", system-ui, sans-serif';
  return ctx.measureText(text).width;
}

function topRoundedPath(
  x: number,
  y: number,
  w: number,
  h: number,
  radius: number,
): string {
  const r = Math.max(0, Math.min(radius, h, w / 2));
  return (
    `M${x},${y + h}` +
    `L${x},${y + r}` +
    `Q${x},${y} ${x + r},${y}` +
    `L${x + w - r},${y}` +
    `Q${x + w},${y} ${x + w},${y + r}` +
    `L${x + w},${y + h}Z`
  );
}

// chartSegments is one bucket's stacked segments, in series order, without
// the empty ones; their values add up to the bucket's total.
export function chartSegments(
  bucket: Bucket,
  series: readonly Series[],
): { series: Series; value: number }[] {
  return series
    .map((s) => ({ series: s, value: bucket.values.get(s.key) ?? 0 }))
    .filter((s) => s.value > 0);
}

// UsageChart draws the report's buckets as a stacked bar chart, hand-built in
// SVG: a measured y gutter, whole-number grid lines, per-column focus and a
// tip beside the bar. A visually hidden table repeats the figures.
export function UsageChart({
  buckets,
  series,
  measure,
  titleId,
  single,
  height = 264,
}: {
  buckets: Bucket[];
  series: Series[];
  measure: ChartMeasure;
  titleId: string;
  single?: string;
  height?: number;
}) {
  const { t } = useTranslation("usage");
  const span = (bucket: Bucket) => {
    const first = formatDay(bucket.first);
    if (bucket.first === bucket.last) return first;
    return t("daySpan", { first, last: formatDay(bucket.last) });
  };
  const host = useRef<HTMLDivElement>(null);
  const tip = useRef<HTMLDivElement>(null);
  const [width, setWidth] = useState(600);
  const [shown, setShown] = useState<number | null>(null);
  const [tipAt, setTipAt] = useState({ left: 0, top: 0 });
  const shownSeries = single ? series.filter((s) => s.key === single) : series;

  // Measured before the first paint: a chart drawn at the default width and
  // redrawn a frame later flickers.
  useLayoutEffect(() => {
    const el = host.current;
    if (!el) return;
    const measure = () =>
      setWidth(Math.max(280, Math.round(el.clientWidth || 600)));
    measure();
    if (typeof ResizeObserver === "undefined") return;
    const observer = new ResizeObserver(measure);
    observer.observe(el);
    return () => observer.disconnect();
  }, []);

  const max = Math.max(0, ...buckets.map((b) => b.total));
  const lines = measure === "time" ? timeTicks(max) : ticks(max, measure);
  const top = lines[lines.length - 1];
  const whole = lines.every((tick) => Math.abs(tick - Math.round(tick)) < 1e-9);
  const baseY = height - 26;
  const plotH = height - 16 - 26;
  const yOf = (value: number) => baseY - (value / top) * plotH;
  const gutter = Math.max(
    ...lines.map((tick) => labelWidth(tickText(tick, measure, whole))),
  );
  const left = Math.ceil(gutter) + 12;
  const right = 6;
  const plotW = Math.max(1, width - left - right);
  const band = plotW / Math.max(1, buckets.length);
  const barW = Math.max(2, Math.min(24, band * 0.62));
  const labelIndexes =
    buckets.length <= 7
      ? buckets.map((_, i) => i)
      : [0, Math.floor((buckets.length - 1) / 2), buckets.length - 1];

  useLayoutEffect(() => {
    if (shown === null) return;
    const el = tip.current;
    const tipW = el?.offsetWidth ?? 180;
    const tipH = el?.offsetHeight ?? 80;
    const cx = left + band * (shown + 0.5);
    const tipLeft = Math.max(0, Math.min(width - tipW, cx - tipW / 2));
    const barTop = baseY - ((buckets[shown]?.total ?? 0) / top) * plotH;
    const above = barTop - tipH - 10;
    setTipAt({ left: tipLeft, top: above < 0 ? barTop + 10 : above });
  }, [shown, left, band, width, buckets, top, plotH, baseY]);

  return (
    <div className={`up-chart${single ? " single" : ""}`} ref={host}>
      <svg
        width={width}
        height={height}
        viewBox={`0 0 ${width} ${height}`}
        role="group"
        aria-labelledby={titleId}
      >
        <g className="up-axis">
          {lines.map((tick) => (
            <text
              key={tick}
              x={left - 8}
              y={Math.round(yOf(tick)) + 0.5}
              textAnchor="end"
              dominantBaseline="middle"
            >
              {tickText(tick, measure, whole)}
            </text>
          ))}
          {lines.map((tick) =>
            tick > 0 ? (
              <line
                key={`g${tick}`}
                className="up-grid"
                x1={left}
                x2={width - right}
                y1={Math.round(yOf(tick)) + 0.5}
                y2={Math.round(yOf(tick)) + 0.5}
              />
            ) : null,
          )}
          <line
            className="up-base"
            x1={left}
            x2={width - right}
            y1={baseY + 0.5}
            y2={baseY + 0.5}
          />
        </g>
        {buckets.map((bucket, i) => {
          const cx = left + band * (i + 0.5);
          const present = chartSegments(bucket, shownSeries);
          let cursor = baseY;
          return (
            <g key={bucket.key}>
              {present.map((segment, index) => {
                const value = segment.value;
                const h = (value / top) * plotH;
                const topmost = index === present.length - 1;
                const drawH = topmost ? h : h - 2;
                const x = cx - barW / 2;
                const y = cursor - drawH;
                cursor -= h;
                if (drawH < 0.6) return null;
                return topmost ? (
                  <path
                    key={segment.series.key}
                    d={topRoundedPath(x, y, barW, drawH, 4)}
                    fill={segment.series.color}
                  />
                ) : (
                  <rect
                    key={segment.series.key}
                    x={x}
                    y={y}
                    width={barW}
                    height={drawH}
                    fill={segment.series.color}
                  />
                );
              })}
            </g>
          );
        })}
        {labelIndexes.map((i) => (
          <text
            key={`l${buckets[i].key}`}
            className="up-xlabel"
            x={left + band * (i + 0.5)}
            y={baseY + 16}
            textAnchor="middle"
            dominantBaseline="hanging"
          >
            {formatDayShort(buckets[i].first)}
          </text>
        ))}
        {buckets.map((bucket, i) => (
          <rect
            key={`h${bucket.key}`}
            className="up-hit"
            x={left + band * i}
            y={16}
            width={band}
            height={plotH}
            tabIndex={0}
            role="img"
            aria-label={`${span(bucket)}, ${valueText(bucket.total, measure)}`}
            onPointerMove={() => setShown(i)}
            onPointerLeave={() => setShown(null)}
            onFocus={() => setShown(i)}
            onBlur={() => setShown(null)}
          />
        ))}
      </svg>
      <div role="status">
        {shown !== null && buckets[shown] && (
          <div
            className="up-tip"
            ref={tip}
            style={{ left: tipAt.left, top: tipAt.top }}
          >
            <p className="up-tip-h">{span(buckets[shown])}</p>
            {shownSeries.map((s) => {
              const value = buckets[shown].values.get(s.key) ?? 0;
              if (value <= 0) return null;
              return (
                <div className="up-tip-row" key={s.key}>
                  <span
                    className="up-dot"
                    style={{ "--dot": s.color } as CSSProperties}
                  />
                  <span className="nm">{s.label}</span>
                  <span className="v">{valueText(value, measure)}</span>
                </div>
              );
            })}
            <div className="up-tip-row tot">
              <span />
              <span className="nm">{t("total")}</span>
              <span className="v">
                {valueText(buckets[shown].total, measure)}
              </span>
            </div>
          </div>
        )}
      </div>
      {/* The box hides it, not the table itself: a table takes its content's
          width whatever its own says, and the page would scroll sideways. */}
      <div className="up-sr">
        <table>
          <caption>
            {single
              ? t("chartSingle", { model: shownSeries[0]?.label ?? single })
              : t("chartTable")}
          </caption>
          <thead>
            <tr>
              <th>{t("chartPeriod")}</th>
              {shownSeries.map((s) => (
                <th key={s.key}>{s.label}</th>
              ))}
              <th>{t("total")}</th>
            </tr>
          </thead>
          <tbody>
            {buckets.map((bucket) => (
              <tr key={bucket.key}>
                <td>{span(bucket)}</td>
                {shownSeries.map((s) => (
                  <td key={s.key}>
                    {valueText(bucket.values.get(s.key) ?? 0, measure)}
                  </td>
                ))}
                <td>{valueText(bucket.total, measure)}</td>
              </tr>
            ))}
          </tbody>
        </table>
      </div>
    </div>
  );
}
