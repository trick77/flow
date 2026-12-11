import {
  useCallback,
  useEffect,
  useId,
  useMemo,
  useRef,
  useState,
  type CSSProperties,
  type KeyboardEvent as ReactKeyboardEvent,
} from "react";
import { useTranslation } from "react-i18next";

import { errorCode, getUsage } from "../api";
import type { ErrorCode, UsageModel, UsageReport } from "../api/types.gen";
import { anyModelLabel, useKnownCatalog } from "../composer/catalog";
import {
  formatCompact,
  formatDay,
  formatNumber,
  formatShare,
  formatUsd,
} from "../i18n/format";
import { Page } from "../pages/Page";
import { useMediaQuery } from "../shell";
import { seriesColors, stackOrder } from "./colors";
import {
  buckets,
  cacheShare,
  dayRows,
  days as windowDays,
  modelKey,
  rankModels,
  share,
  total,
  type Breakdown,
  type Measure,
} from "./report";
import { panelId, tabId, Tabs } from "./Tabs";
import { UsageChart, type Series } from "./UsageChart";
import {
  providerLabel,
  TokenKinds,
  UsageModelDialog,
} from "./UsageModelDialog";
import "./usage.css";

type Days = 7 | 30 | 90;

// The page's tabs in bar order, each with its label key.
const TABS = [
  ["overview", "tabOverview"],
  ["models", "tabModels"],
  ["sessions", "tabSessions"],
] as const;

type Tab = (typeof TABS)[number][0];

const isTab = (value: unknown): value is Tab =>
  TABS.some(([tab]) => tab === value);

const STORAGE_KEY = "flow:usage-page:v1";

// readPrefs restores the range, measure and tab; anything else is the
// defaults.
function readPrefs(): { days: Days; measure: Measure; tab: Tab } {
  const fallback = {
    days: 30 as Days,
    measure: "tokens" as Measure,
    tab: "overview" as Tab,
  };
  try {
    const raw = localStorage.getItem(STORAGE_KEY);
    if (!raw) return fallback;
    let stored: unknown;
    try {
      stored = JSON.parse(raw);
    } catch {
      stored = raw;
    }
    const value =
      typeof stored === "object" && stored !== null
        ? (stored as { days?: unknown; measure?: unknown; tab?: unknown })
        : {};
    const dayRaw = value.days ?? stored;
    const measureRaw = value.measure ?? stored;
    const days = dayRaw === 7 || dayRaw === 30 || dayRaw === 90;
    const measure = measureRaw === "cost" || measureRaw === "tokens";
    return {
      days: days ? (dayRaw as Days) : fallback.days,
      measure: measure ? (measureRaw as Measure) : fallback.measure,
      tab: isTab(value.tab) ? value.tab : fallback.tab,
    };
  } catch {
    return fallback;
  }
}

// Segment is one row of radio buttons; the arrow keys move between them.
function Segment<T extends string | number>({
  label,
  options,
  value,
  onChange,
}: {
  label: string;
  options: readonly (readonly [T, string])[];
  value: T;
  onChange: (next: T) => void;
}) {
  const onKeyDown = (e: ReactKeyboardEvent<HTMLSpanElement>) => {
    const step =
      e.key === "ArrowRight" || e.key === "ArrowDown"
        ? 1
        : e.key === "ArrowLeft" || e.key === "ArrowUp"
          ? -1
          : 0;
    if (step === 0) return;
    e.preventDefault();
    const i = options.findIndex(([option]) => option === value);
    const next = options[(i + step + options.length) % options.length][0];
    onChange(next);
    e.currentTarget
      .querySelector<HTMLElement>(`[data-value="${String(next)}"]`)
      ?.focus();
  };
  return (
    <span
      className="log-seg"
      role="radiogroup"
      aria-label={label}
      onKeyDown={onKeyDown}
    >
      {options.map(([option, text]) => (
        <button
          key={String(option)}
          type="button"
          role="radio"
          data-value={String(option)}
          aria-checked={value === option}
          tabIndex={value === option ? 0 : -1}
          onClick={() => onChange(option)}
        >
          {text}
        </button>
      ))}
    </span>
  );
}

// rank is a labelled value in a ranked list; an absent value sorts last.
interface Ranked {
  key: string;
  label: string;
  value?: number;
}

function rank(entries: Ranked[]): Ranked[] {
  return [...entries].sort((a, b) => {
    if (a.value === undefined || b.value === undefined) {
      if (a.value !== b.value) return a.value === undefined ? 1 : -1;
    } else if (a.value !== b.value) {
      return b.value - a.value;
    }
    return a.label.localeCompare(b.label);
  });
}

// RankRows is a ranked list: name, value, a 4px bar and the share. peak lets
// a caller share one scale with a row outside the list.
function RankRows({
  entries,
  totals,
  measure,
  peak,
}: {
  entries: Ranked[];
  totals: number;
  measure: Measure;
  peak?: number;
}) {
  const { t } = useTranslation("usage");
  const scale =
    peak ??
    Math.max(0, ...entries.map((e) => e.value).filter((v) => v !== undefined));
  return (
    <div className="up-rank">
      {entries.map((entry) => (
        <div className="up-rank-row" key={entry.key}>
          <span className="up-rank-nm">{entry.label}</span>
          <span className="up-rank-v">
            {entry.value === undefined
              ? t("none")
              : measure === "cost"
                ? formatUsd(entry.value)
                : formatCompact(entry.value)}
          </span>
          <div className="up-rank-track">
            <span
              style={{
                width: `${
                  entry.value !== undefined && scale > 0
                    ? Math.max(1, Math.round((entry.value / scale) * 100))
                    : 0
                }%`,
              }}
            />
          </div>
          <span className="up-rank-sub">
            {entry.value === undefined
              ? ""
              : formatShare(share(entry.value, totals))}
          </span>
        </div>
      ))}
    </div>
  );
}

const ROLE_KEYS = {
  standard: "roleStandard",
  orchestrator: "roleOrchestrator",
  implementer: "roleImplementer",
  "plan-reviewer": "rolePlanReviewer",
  reviewer: "roleReviewer",
  started: "roleStarted",
  deleted: "roleDeleted",
} as const;

// UsagePage is the usage page: the range and measure over three tabs.
// Overview holds the hero's figures and chart, totals and tokens by type;
// Models the model or day breakdown; Sessions projects, roles and the most
// expensive sessions. One report serves all tabs.
export function UsagePage({ onBack }: { onBack?: () => void }) {
  const { t } = useTranslation("usage");
  const catalog = useKnownCatalog();
  const initial = useMemo(() => readPrefs(), []);
  const [days, setDays] = useState<Days>(initial.days);
  const [measure, setMeasure] = useState<Measure>(initial.measure);
  const [tab, setTab] = useState<Tab>(initial.tab);
  const [breakdown, setBreakdown] = useState<Breakdown>("model");
  const [shown, setShown] = useState<{
    days: number;
    report: UsageReport;
  } | null>(null);
  const [failed, setFailed] = useState<ErrorCode | null>(null);
  const [busy, setBusy] = useState(true);
  const [retry, setRetry] = useState(0);
  const [selected, setSelected] = useState<string | null>(null);
  const [figuresH, setFiguresH] = useState(0);
  const wideChart = useMediaQuery("(min-width: 1101px)");
  const figures = useRef<HTMLDivElement>(null);
  const pageId = useId();
  const chartTitle = `${pageId}-chart`;
  const tabsId = `${pageId}-tabs`;

  useEffect(() => {
    let live = true;
    getUsage(days).then(
      (report) => {
        if (!live) return;
        setShown({ days, report });
        setFailed(null);
        setBusy(false);
      },
      (err: unknown) => {
        if (!live) return;
        // The report belongs to the range it was read for, never to the one
        // that failed: clear it rather than leave another selection's figures.
        setShown(null);
        setFailed(errorCode(err));
        setBusy(false);
      },
    );
    return () => {
      live = false;
    };
  }, [days, retry]);

  useEffect(() => {
    try {
      localStorage.setItem(STORAGE_KEY, JSON.stringify({ days, measure, tab }));
    } catch {
      // Storage may be unavailable; the page works without it.
    }
  }, [days, measure, tab]);

  // The figures exist only on the Overview tab: observe them anew whenever
  // they mount.
  useEffect(() => {
    const el = figures.current;
    if (!el || typeof ResizeObserver === "undefined") return;
    const observer = new ResizeObserver(() => setFiguresH(el.clientHeight));
    observer.observe(el);
    return () => observer.disconnect();
  }, [shown, tab]);

  const report = shown?.report;
  const stale = report !== undefined && shown !== null && shown.days !== days;
  const all = useMemo(() => (report ? windowDays(report) : []), [report]);
  const keys = useMemo(
    () => (report ? report.models.map(modelKey) : []),
    [report],
  );
  const colors = useMemo(() => seriesColors(keys), [keys]);
  const labelOf = useCallback(
    (model: string) =>
      model === "" ? t("unknownModel") : anyModelLabel(catalog, model),
    [catalog, t],
  );
  const labels = useMemo(() => {
    const map = new Map<string, string>();
    for (const m of report?.models ?? [])
      map.set(modelKey(m), m.label ?? labelOf(m.model));
    return map;
  }, [report, labelOf]);

  // A range change drops the dialog before its model can leave the report;
  // picking the shown range again retries a failed read.
  const chooseDays = (next: Days) => {
    if (next === days) {
      if (!failed) return;
      setFailed(null);
      setBusy(true);
      setRetry((n) => n + 1);
      return;
    }
    setSelected(null);
    setFailed(null);
    setBusy(true);
    setDays(next);
  };

  const models = report ? rankModels(report.models, measure) : [];
  const series: Series[] = report
    ? stackOrder(keys).map((key) => ({
        key,
        label: labels.get(key) ?? key,
        color: colors.get(key) ?? "var(--color-series-other)",
      }))
    : [];
  const chartHeight = wideChart
    ? Math.max(264, figuresH > 0 ? Math.round(figuresH - 32) : 0)
    : 264;
  const empty =
    report !== undefined &&
    report.totals.turns === 0 &&
    report.helpers.calls === 0;

  const totalsValue = report
    ? measure === "cost"
      ? (report.totals.costUsd ?? 0)
      : total(report.totals.usage)
    : 0;
  const projects = report
    ? rank(
        report.projects.map((p) => ({
          key: p.projectId,
          label:
            p.projectId === ""
              ? t("noProject")
              : (p.name ?? t("deletedProject")),
          value: measure === "cost" ? p.costUsd : total(p.usage),
        })),
      )
    : [];
  const roleValues = report
    ? report.roles.map((r) => ({
        key: r.role,
        label: t(ROLE_KEYS[r.role]),
        value: measure === "cost" ? r.costUsd : total(r.usage),
      }))
    : [];
  const helperValue = report
    ? measure === "cost"
      ? report.helpers.costUsd
      : report.helpers.inputTokens + report.helpers.outputTokens
    : undefined;
  const rolePeak = Math.max(
    0,
    ...roleValues.map((r) => r.value).filter((v) => v !== undefined),
    helperValue ?? 0,
  );

  return (
    <Page title={t("title")} lead={t("lead")} onBack={onBack}>
      <div className="up-controls">
        <Segment
          label={t("range")}
          options={[
            [7, t("range7")],
            [30, t("range30")],
            [90, t("range90")],
          ]}
          value={days}
          onChange={chooseDays}
        />
        <Segment
          label={t("measure")}
          options={[
            ["cost", t("measureCost")],
            ["tokens", t("measureTokens")],
          ]}
          value={measure}
          onChange={setMeasure}
        />
        {report && all.length > 0 && (
          <span className="up-range">
            {t("window", {
              first: formatDay(all[0]),
              last: formatDay(all[all.length - 1]),
            })}
          </span>
        )}
      </div>
      <Tabs
        label={t("tabs")}
        idBase={tabsId}
        tabs={TABS.map(([id, key]) => [id, t(key)] as const)}
        value={tab}
        onChange={setTab}
      />
      <div
        className="up-panel"
        role="tabpanel"
        id={panelId(tabsId)}
        aria-labelledby={tabId(tabsId, tab)}
        tabIndex={0}
      >
        {failed && (
          <p className="page-error" role="alert">
            {t(failed, { ns: "errors" })}
          </p>
        )}
        {!report ? (
          !failed && <p className="page-note">{t("loading")}</p>
        ) : empty ? (
          <p className="page-note">{t("empty")}</p>
        ) : (
          <div className={stale ? "up-body stale" : "up-body"} aria-busy={busy}>
            {tab === "overview" && (
              <>
                <div className="up-hero">
                  <div className="up-figures" ref={figures}>
                    <div className="up-hero-l">
                      {measure === "cost" ? t("heroCost") : t("heroTokens")}
                    </div>
                    <div className="up-hero-n">
                      {measure === "cost"
                        ? report.totals.costUsd === undefined
                          ? t("none")
                          : formatUsd(report.totals.costUsd)
                        : formatCompact(total(report.totals.usage))}
                    </div>
                    <p className="up-hero-s">
                      {measure === "cost"
                        ? t("heroSubCost", {
                            count: report.totals.sessions,
                            n: formatNumber(report.totals.sessions),
                          })
                        : t("heroSub", {
                            count: report.totals.sessions,
                            n: formatNumber(report.totals.sessions),
                          })}
                    </p>
                    <div className="up-figs">
                      {models.map((m) => {
                        const key = modelKey(m);
                        return (
                          <div
                            className="up-fig"
                            key={key}
                            style={
                              {
                                "--dot": colors.get(key),
                              } as CSSProperties
                            }
                          >
                            <span className="up-dot" />
                            <span className="nm">{labels.get(key) ?? key}</span>
                            <span className="v">
                              {measure === "cost"
                                ? m.costUsd === undefined
                                  ? t("none")
                                  : formatUsd(m.costUsd)
                                : formatCompact(total(m.usage))}
                            </span>
                            <span className="sub">
                              {measure === "cost"
                                ? t("figCost", {
                                    share: formatShare(
                                      share(m.costUsd ?? 0, totalsValue),
                                    ),
                                    tokens: formatCompact(total(m.usage)),
                                  })
                                : t("figTokens", {
                                    share: formatShare(
                                      share(total(m.usage), totalsValue),
                                    ),
                                    cost:
                                      m.costUsd === undefined
                                        ? t("none")
                                        : formatUsd(m.costUsd),
                                  })}
                            </span>
                          </div>
                        );
                      })}
                    </div>
                  </div>
                  <section
                    className="up-chart-sec"
                    aria-labelledby={chartTitle}
                  >
                    <div className="up-sec-h">
                      <h2 className="up-h2" id={chartTitle}>
                        {t(
                          report.days === 90
                            ? measure === "cost"
                              ? "weeklyCost"
                              : "weeklyTokens"
                            : measure === "cost"
                              ? "dailyCost"
                              : "dailyTokens",
                        )}
                      </h2>
                    </div>
                    <UsageChart
                      buckets={buckets(report, measure)}
                      series={series}
                      measure={measure}
                      titleId={chartTitle}
                      height={chartHeight}
                    />
                  </section>
                </div>

                <section className="up-sec" aria-labelledby="up-totals">
                  <div className="up-sec-h">
                    <h2 className="up-h2" id="up-totals">
                      {t("totals")}
                    </h2>
                  </div>
                  <div className="up-totals">
                    {[
                      [
                        t("totProcessed"),
                        formatCompact(total(report.totals.usage)),
                      ],
                      [
                        t("totCached"),
                        formatCompact(report.totals.usage.cacheReadTokens),
                      ],
                      [
                        t("totUncached"),
                        formatCompact(report.totals.usage.inputTokens),
                      ],
                      [
                        t("totOutput"),
                        formatCompact(report.totals.usage.outputTokens),
                      ],
                      [t("totTurns"), formatNumber(report.totals.turns)],
                    ].map(([label, value]) => (
                      <div className="up-tot" key={label}>
                        <div className="l">{label}</div>
                        <div className="v">{value}</div>
                      </div>
                    ))}
                  </div>
                </section>

                <section className="up-sec" aria-labelledby="up-kinds">
                  <div className="up-sec-h">
                    <h3 className="up-h3" id="up-kinds">
                      {t("tokensByType")}
                    </h3>
                    <span className="up-aside">
                      {t("cacheShare", {
                        value: formatShare(cacheShare(report.totals.usage)),
                      })}
                    </span>
                  </div>
                  <TokenKinds usage={report.totals.usage} />
                </section>
              </>
            )}

            {tab === "models" && (
              <section className="up-sec" aria-labelledby="up-breakdown">
                <div className="up-sec-h">
                  <h2 className="up-h2" id="up-breakdown">
                    {t("breakdown")}
                  </h2>
                  <Segment
                    label={t("breakdown")}
                    options={[
                      ["model", t("breakdownModel")],
                      ["day", t("breakdownDay")],
                    ]}
                    value={breakdown}
                    onChange={setBreakdown}
                  />
                </div>
                {breakdown === "model" ? (
                  <ModelTable
                    models={models}
                    colors={colors}
                    labels={labels}
                    measure={measure}
                    total={totalsValue}
                    onOpen={setSelected}
                  />
                ) : (
                  <DayTable report={report} labels={labels} />
                )}
              </section>
            )}

            {tab === "sessions" && (
              <>
                <div className="up-lists">
                  <section className="up-list" aria-labelledby="up-project">
                    <div className="up-sec-h">
                      <h2 className="up-h2" id="up-project">
                        {t("byProject")}
                      </h2>
                    </div>
                    <RankRows
                      entries={projects}
                      totals={totalsValue}
                      measure={measure}
                    />
                  </section>
                  <section className="up-list" aria-labelledby="up-role">
                    <div className="up-sec-h">
                      <h2 className="up-h2" id="up-role">
                        {t("byRole")}
                      </h2>
                    </div>
                    <RankRows
                      entries={roleValues}
                      totals={totalsValue}
                      measure={measure}
                      peak={rolePeak}
                    />
                    {report.helpers.calls > 0 && (
                      <div className="up-outside">
                        <p className="up-caption">{t("outsideTurns")}</p>
                        <div className="up-rank">
                          <div className="up-rank-row">
                            <span className="up-rank-nm">
                              {t("helperCalls")}
                            </span>
                            <span className="up-rank-v">
                              {helperValue === undefined
                                ? t("none")
                                : measure === "cost"
                                  ? formatUsd(helperValue)
                                  : formatCompact(helperValue)}
                            </span>
                            <div className="up-rank-track">
                              <span
                                style={{
                                  width: `${
                                    helperValue !== undefined && rolePeak > 0
                                      ? Math.max(
                                          1,
                                          Math.round(
                                            (helperValue / rolePeak) * 100,
                                          ),
                                        )
                                      : 0
                                  }%`,
                                }}
                              />
                            </div>
                            <span className="up-rank-sub">
                              {helperValue === undefined
                                ? ""
                                : formatShare(share(helperValue, totalsValue))}
                            </span>
                          </div>
                        </div>
                      </div>
                    )}
                  </section>
                </div>

                <section className="up-sec" aria-labelledby="up-sessions">
                  <div className="up-sec-h">
                    <h2 className="up-h2" id="up-sessions">
                      {t("expensiveSessions")}
                    </h2>
                  </div>
                  <div className="up-sess conn">
                    {report.sessions.map((s) => {
                      const key = modelKey({
                        provider: s.provider,
                        model: s.model,
                      });
                      const color =
                        colors.get(key) ?? "var(--color-series-other)";
                      return (
                        <div className="up-sess-row conn-row" key={s.sessionId}>
                          <div className="up-sess-main">
                            <div className="up-sess-title">
                              {s.deleted
                                ? t("deletedSession")
                                : s.title || t("untitledSession")}
                            </div>
                            <div className="up-sess-proj">
                              {s.projectId === ""
                                ? t("noProject")
                                : (s.projectName ?? t("deletedProject"))}
                            </div>
                          </div>
                          <div className="up-sess-model">
                            <span
                              className="up-dot"
                              style={{ "--dot": color } as CSSProperties}
                            />
                            <span className="nm">
                              {labels.get(modelKey(s)) ?? labelOf(s.model)}
                            </span>
                          </div>
                          <div className="up-sess-num mut">
                            {t("sessionTurns", {
                              count: s.turns,
                              n: formatNumber(s.turns),
                            })}
                          </div>
                          <div className="up-sess-num mut">
                            {formatCompact(total(s.usage))}
                          </div>
                          <div className="up-sess-num">
                            {s.costUsd === undefined
                              ? t("none")
                              : formatUsd(s.costUsd)}
                          </div>
                        </div>
                      );
                    })}
                  </div>
                </section>
              </>
            )}
          </div>
        )}
      </div>
      {selected && report && (
        <UsageModelDialog
          report={report}
          modelKey={selected}
          colors={colors}
          measure={measure}
          onClose={() => setSelected(null)}
        />
      )}
    </Page>
  );
}

// ModelTable is the model breakdown: rank, model, cost, share and tokens.
function ModelTable({
  models,
  colors,
  labels,
  measure,
  total: whole,
  onOpen,
}: {
  models: UsageModel[];
  colors: Map<string, string>;
  labels: Map<string, string>;
  measure: Measure;
  total: number;
  onOpen: (key: string) => void;
}) {
  const { t } = useTranslation("usage");
  const { t: tCommon } = useTranslation("common");
  const peak = Math.max(
    0,
    ...models.map((m) =>
      measure === "cost" ? (m.costUsd ?? 0) : total(m.usage),
    ),
  );
  return (
    <div className="up-bd conn">
      <table>
        <thead>
          <tr>
            <th className="idx">{t("colRank")}</th>
            <th>{t("colModel")}</th>
            <th className="num">{t("colCost")}</th>
            <th className="num share">{t("colShare")}</th>
            <th className="num">{t("colTokens")}</th>
          </tr>
        </thead>
        <tbody>
          {models.map((m, i) => {
            const key = modelKey(m);
            const value =
              measure === "cost" ? (m.costUsd ?? 0) : total(m.usage);
            const color = colors.get(key) ?? "var(--color-series-other)";
            return (
              <tr key={key}>
                <td className="idx">{i + 1}</td>
                <td>
                  <button
                    type="button"
                    className="up-bd-model"
                    onClick={() => onOpen(key)}
                    aria-label={t("openModel", {
                      model: labels.get(key) ?? key,
                      provider: providerLabel(
                        m.provider,
                        tCommon("agentClaude"),
                        tCommon("agentOpencode"),
                      ),
                    })}
                  >
                    <span
                      className="up-dot"
                      style={{ "--dot": color } as CSSProperties}
                    />
                    <span className="nm">{labels.get(key) ?? key}</span>
                    <span className="pv">
                      {providerLabel(
                        m.provider,
                        tCommon("agentClaude"),
                        tCommon("agentOpencode"),
                      )}
                    </span>
                    <span className="up-bd-bar">
                      <span
                        style={{
                          width: `${peak > 0 ? Math.max(2, Math.round((value / peak) * 100)) : 0}%`,
                          background: color,
                        }}
                      />
                    </span>
                  </button>
                </td>
                <td className="num">
                  {m.costUsd === undefined ? t("none") : formatUsd(m.costUsd)}
                </td>
                <td className="num share">
                  {formatShare(share(value, whole))}
                </td>
                <td className="num">{formatCompact(total(m.usage))}</td>
              </tr>
            );
          })}
          <tr className="up-bd-total">
            <td className="idx" />
            <td>{t("total")}</td>
            <td className="num">
              {models.every((m) => m.costUsd === undefined)
                ? t("none")
                : formatUsd(
                    models.reduce((sum, m) => sum + (m.costUsd ?? 0), 0),
                  )}
            </td>
            <td className="num share">{formatShare(whole > 0 ? 1 : 0)}</td>
            <td className="num">{formatCompact(totalTokens(models))}</td>
          </tr>
        </tbody>
      </table>
    </div>
  );
}

function totalTokens(models: UsageModel[]): number {
  return models.reduce((sum, m) => sum + total(m.usage), 0);
}

// DayTable is the day breakdown: one cost column per model, newest first.
function DayTable({
  report,
  labels,
}: {
  report: UsageReport;
  labels: Map<string, string>;
}) {
  const { t } = useTranslation("usage");
  const { t: tCommon } = useTranslation("common");
  const rows = dayRows(report);
  const models = [...report.models].sort(
    (a, b) => (b.costUsd ?? 0) - (a.costUsd ?? 0),
  );
  const names = models.map(
    (m) =>
      labels.get(modelKey(m)) ?? (m.model === "" ? t("unknownModel") : m.model),
  );
  const counts = new Map<string, number>();
  for (const name of names) counts.set(name, (counts.get(name) ?? 0) + 1);
  return (
    <>
      <div
        className="up-day-scroll"
        tabIndex={0}
        role="region"
        aria-label={t("dayTable")}
      >
        <table className="up-day">
          <thead>
            <tr>
              <th>{t("colDay")}</th>
              {models.map((m, i) => (
                <th key={modelKey(m)}>
                  {(counts.get(names[i]) ?? 0) > 1
                    ? t("modelWithProvider", {
                        model: names[i],
                        provider: providerLabel(
                          m.provider,
                          tCommon("agentClaude"),
                          tCommon("agentOpencode"),
                        ),
                      })
                    : names[i]}
                </th>
              ))}
              <th>{t("total")}</th>
              <th>{t("colTokens")}</th>
            </tr>
          </thead>
          <tbody>
            {rows.map((row) => (
              <tr key={row.day}>
                <td>{formatDay(row.day)}</td>
                {models.map((m) => {
                  const value = row.models.get(modelKey(m))?.costUsd;
                  return (
                    <td
                      key={modelKey(m)}
                      className={value === undefined ? "none" : undefined}
                    >
                      {value === undefined ? t("none") : formatUsd(value)}
                    </td>
                  );
                })}
                <td className={row.cost === undefined ? "tot none" : "tot"}>
                  {row.cost === undefined ? t("none") : formatUsd(row.cost)}
                </td>
                <td>
                  {row.tokens === 0 ? t("none") : formatCompact(row.tokens)}
                </td>
              </tr>
            ))}
          </tbody>
        </table>
      </div>
      {report.days === 90 && <p className="up-day-note">{t("latest30")}</p>}
    </>
  );
}
