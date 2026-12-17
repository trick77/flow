import { useId } from "react";
import { useTranslation } from "react-i18next";

import type { UsageReport, UsageTimeSession } from "../api/types.gen";
import { formatNumber, formatShare, formatTimeSpan } from "../i18n/format";
import { share, TIME_SERIES, timeBuckets } from "./report";
import { UsageChart, type Series } from "./UsageChart";

// The series' colours; usage.css names both in .up-time-agent and
// .up-time-wait for the theme scanner.
const COLORS: Record<(typeof TIME_SERIES)[number], string> = {
  agent: "var(--color-series-2)",
  waiting: "var(--color-border-strong)",
};

// TimeTab is the Usage page's Time tab: the sessions' agent time apart from
// the time they waited for the owner, by day, its medians and the sessions
// with the most agent time.
export function TimeTab({ report }: { report: UsageReport }) {
  const { t } = useTranslation("usage");
  const id = useId();
  const chartTitle = `${id}-chart`;
  const listTitle = `${id}-list`;
  const time = report.time;
  const session = time.agentMs + time.waitingMs;
  const series: Series[] = TIME_SERIES.map((key) => ({
    key,
    label: t(key === "agent" ? "timeAgent" : "timeWaiting"),
    color: COLORS[key],
  }));
  const longest = time.longest[0];
  const merged = time.mergedSessions > 0;
  const titleOf = (s: UsageTimeSession) =>
    s.deleted && !s.title
      ? t("deletedSession")
      : s.title || t("untitledSession");

  return (
    <>
      <div className="up-hero">
        <div className="up-figures">
          <div className="up-hero-l">{t("timeHero")}</div>
          <div className="up-hero-n">{formatTimeSpan(time.agentMs)}</div>
          <p className="up-hero-s">
            {t("timeHeroSub", {
              count: time.sessions,
              n: formatNumber(time.sessions),
              merged: formatNumber(time.mergedSessions),
            })}
          </p>
          <div className="up-figs">
            <Figure
              dot="up-time-agent"
              name={t("timeAgent")}
              value={formatTimeSpan(time.agentMs)}
              sub={t("timeAgentSub", {
                share: formatShare(share(time.agentMs, session)),
              })}
            />
            <Figure
              dot="up-time-wait"
              name={t("timeWaiting")}
              value={formatTimeSpan(time.waitingMs)}
              sub={t("timeWaitingSub")}
            />
            <Figure
              dot="up-time-ring"
              name={t("timeSession")}
              value={formatTimeSpan(session)}
              sub={t("timeSessionSub")}
            />
          </div>
        </div>
        <section className="up-chart-sec" aria-labelledby={chartTitle}>
          <div className="up-sec-h">
            <h2 className="up-h2" id={chartTitle}>
              {t(report.days === 90 ? "weeklySessionTime" : "dailySessionTime")}
            </h2>
          </div>
          <div className="up-time-legend">
            <span>
              <span className="up-dot up-time-agent" />
              {t("timeAgent")}
            </span>
            <span>
              <span className="up-dot up-time-wait" />
              {t("timeWaiting")}
            </span>
          </div>
          <UsageChart
            buckets={timeBuckets(report)}
            series={series}
            measure="time"
            titleId={chartTitle}
          />
        </section>
      </div>

      <section className="up-sec up-tiles">
        <Tile
          label={t("tileSessionAgent")}
          value={merged ? formatTimeSpan(time.medianSessionAgentMs) : t("none")}
          sub={
            merged
              ? t("tileSessionAgentSub", {
                  value: formatTimeSpan(time.medianSessionMs),
                })
              : t("tileSessionNone")
          }
        />
        <Tile
          label={t("tileLongest")}
          value={longest ? formatTimeSpan(longest.agentMs) : t("none")}
          sub={longest ? titleOf(longest) : ""}
        />
        <Tile
          label={t("tileTurn")}
          value={formatTimeSpan(time.medianTurnMs)}
          sub={t("sessionTurns", {
            count: time.turns,
            n: formatNumber(time.turns),
          })}
        />
        <Tile
          label={t("tileWait")}
          value={formatTimeSpan(time.medianWaitMs)}
          sub={t("tileWaitSub")}
        />
      </section>

      {time.longest.length > 0 && (
        <section className="up-sec" aria-labelledby={listTitle}>
          <div className="up-sec-h">
            <h2 className="up-h2" id={listTitle}>
              {t("longestSessions")}
            </h2>
            <span className="up-aside">{t("longestAside")}</span>
          </div>
          <div className="up-sess up-time-list">
            <div className="up-sess-row up-time-row head" aria-hidden="true">
              <span>{t("colSession")}</span>
              <span className="up-time-opt">{t("colSplit")}</span>
              <span className="up-sess-num">{t("colAgent")}</span>
              <span className="up-sess-num up-time-opt">{t("colWaiting")}</span>
              <span className="up-sess-num up-time-opt">{t("colTurns")}</span>
            </div>
            {time.longest.map((s) => (
              <div className="up-sess-row up-time-row" key={s.sessionId}>
                <div className="up-sess-main">
                  <div className="up-sess-title">{titleOf(s)}</div>
                  <div className="up-sess-proj">
                    {s.projectId === ""
                      ? t("noProject")
                      : (s.projectName ?? t("deletedProject"))}
                  </div>
                </div>
                <div
                  className="up-time-split up-time-opt"
                  role="img"
                  aria-label={t("timeSplit", {
                    agent: formatTimeSpan(s.agentMs),
                    waiting: formatTimeSpan(s.waitingMs),
                  })}
                >
                  <span
                    style={{
                      width: `${Math.round(share(s.agentMs, s.agentMs + s.waitingMs) * 100)}%`,
                    }}
                  />
                </div>
                <div className="up-sess-num">{formatTimeSpan(s.agentMs)}</div>
                <div className="up-sess-num mut up-time-opt">
                  {formatTimeSpan(s.waitingMs)}
                </div>
                <div className="up-sess-num mut up-time-opt">
                  {formatNumber(s.turns)}
                </div>
              </div>
            ))}
          </div>
        </section>
      )}
    </>
  );
}

// Figure is one line under the hero: a swatch, name, value and its sub line.
function Figure({
  dot,
  name,
  value,
  sub,
}: {
  dot: string;
  name: string;
  value: string;
  sub: string;
}) {
  return (
    <div className="up-fig">
      <span className={`up-dot ${dot}`} />
      <span className="nm">{name}</span>
      <span className="v">{value}</span>
      <span className="sub">{sub}</span>
    </div>
  );
}

// Tile is one stat tile: label, value and a sub line.
function Tile({
  label,
  value,
  sub,
}: {
  label: string;
  value: string;
  sub: string;
}) {
  return (
    <div className="up-tile">
      <div className="l">{label}</div>
      <div className="v">{value}</div>
      <div className="s">{sub}</div>
    </div>
  );
}
