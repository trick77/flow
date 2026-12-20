import {
  useLayoutEffect,
  useRef,
  useState,
  type KeyboardEvent,
  type MouseEvent,
} from "react";
import { useTranslation } from "react-i18next";

import type { UsageTurn as EndedTurn } from "../api/types.gen";
import type { ContextUsage } from "../contract/events.gen";
import {
  formatCompact,
  formatDate,
  formatDateTime,
  formatNumber,
  formatTime,
} from "../i18n/format";
import type { Compaction } from "../timeline/fold";
import { contextMeter, type ContextMeter } from "./contextMeter";
import { Hint } from "./UsageButton";
import {
  useUsagePopup,
  useUsageRead,
  type TurnEnded,
  type UsageState,
} from "./usagePopup";

// The ring's radius and circumference in its 18x18 viewBox.
const RING_R = 6.5;
const RING_C = 2 * Math.PI * RING_R;

// The chart draws the last turns only: a column and its gap take at least
// 4px, and a phone-wide popover has about 330px.
const CHART_TURNS = 60;

const noCompactions: readonly Compaction[] = [];

// timeOf is a turn's end: the time alone when it was today.
function timeOf(turn: EndedTurn): string {
  const at = new Date(turn.endedAt);
  return formatDate(at) === formatDate(new Date())
    ? formatTime(at)
    : formatDateTime(at);
}

const percent = (m: ContextMeter) =>
  formatNumber(m.whole / 100, { style: "percent" });

interface Props {
  sessionId: string;
  // Without a limit the ring shows only while its popover is open.
  context: ContextUsage | undefined;
  // The turn ends its owner saw: each brings a new column.
  ended: TurnEnded;
  // "opencode" does not report its compactions.
  provider?: string;
  compactions: readonly Compaction[];
  // The one of them the context still comes from.
  compacted?: Compaction;
}

// ContextButton is the context window's ring, the last of the bar's left group
// after the "+" and the cost icon. It opens a popover above the composer: the
// window's fill, and the context at the end of each turn with the compactions
// marked. The turns are read as it opens.
export function ContextButton({
  sessionId,
  context,
  ended,
  provider,
  compactions,
  compacted,
}: Props) {
  const { t } = useTranslation("composer");
  const {
    open,
    wrap,
    button,
    dialog,
    toggle,
    onKeyDown,
    onBlur,
    ends,
    justEnded,
  } = useUsagePopup(ended);

  const meter = contextMeter(context);
  // A report without a limit does not take the popover away.
  if (!meter && !open) return null;

  const usage =
    meter &&
    t("contextUsage", {
      used: formatCompact(meter.tokens),
      limit: formatCompact(meter.limit),
    });
  // The arc is the exact share, clamped to the full circle: a window below
  // its limit always leaves a gap.
  const fill =
    meter && (Math.min(meter.tokens, meter.limit) / meter.limit) * RING_C;

  return (
    <div className="ctx-wrap" ref={wrap} onKeyDown={onKeyDown} onBlur={onBlur}>
      <button
        ref={button}
        className="ctx-ring"
        type="button"
        data-tone={meter?.tone ?? "calm"}
        aria-expanded={open}
        aria-haspopup="dialog"
        aria-label={usage ? t("contextOpen", { usage }) : t("contextLabel")}
        onClick={toggle}
      >
        {/* The tooltip sits inside the button: on the button itself it would
            repeat the figures as its accessible description. */}
        <span className="ctx-ring-in" title={usage}>
          <svg viewBox="0 0 18 18" aria-hidden="true">
            <circle className="ctx-ring-track" cx="9" cy="9" r={RING_R} />
            {fill !== undefined && (
              <circle
                className="ctx-ring-fill"
                cx="9"
                cy="9"
                r={RING_R}
                strokeDasharray={`${fill} ${RING_C}`}
              />
            )}
          </svg>
        </span>
      </button>
      {open && (
        // Focusable: a click inside keeps the focus, so Escape still closes.
        <div
          ref={dialog}
          className="bg-pop usage-pop ctx-pop"
          role="dialog"
          aria-label={t("contextLabel")}
          tabIndex={-1}
        >
          <ContextPanel
            key={sessionId}
            sessionId={sessionId}
            context={context}
            meter={meter}
            openCode={provider === "opencode"}
            compactions={provider === "opencode" ? noCompactions : compactions}
            compacted={compacted}
            ends={ends}
            justEnded={justEnded}
          />
        </div>
      )}
    </div>
  );
}

function ContextPanel({
  sessionId,
  context,
  meter,
  openCode,
  compactions,
  compacted,
  ends,
  justEnded,
}: {
  sessionId: string;
  context: ContextUsage | undefined;
  meter: ContextMeter | undefined;
  openCode: boolean;
  compactions: readonly Compaction[];
  compacted: Compaction | undefined;
  ends: number;
  justEnded: boolean;
}) {
  const { state } = useUsageRead(sessionId, ends, justEnded, {
    turns: true,
    tail: CHART_TURNS,
  });
  return (
    <>
      <Hero
        context={context}
        meter={meter}
        openCode={openCode}
        compactions={compactions}
        compacted={compacted}
        turns={state.state === "ready" ? state.usage.totals.turns : undefined}
      />
      <Turns state={state} openCode={openCode} compactions={compactions} />
    </>
  );
}

// Hero: the fill, what it means for the conversation, and the counts.
function Hero({
  context,
  meter,
  openCode,
  compactions,
  compacted,
  turns,
}: {
  context: ContextUsage | undefined;
  // The context's fill, absent without a limit.
  meter: ContextMeter | undefined;
  openCode: boolean;
  compactions: readonly Compaction[];
  compacted: Compaction | undefined;
  // Absent until read.
  turns: number | undefined;
}) {
  const { t } = useTranslation("composer");
  const sentence = () => {
    if (!meter) {
      return context && context.tokens > 0
        ? t("contextSentenceNoLimitUsed", {
            used: formatCompact(context.tokens),
          })
        : t("contextSentenceNoLimit");
    }
    const used = formatCompact(meter.tokens);
    const limit = formatCompact(meter.limit);
    if (openCode) return t("contextSentenceOpenCode", { used, limit });
    if (
      compacted?.preTokens !== undefined &&
      compacted.postTokens !== undefined
    ) {
      const before = formatCompact(compacted.preTokens);
      return t("contextSentenceCompacted", { used, limit, before });
    }
    if (meter.tone === "full") return t("contextSentenceFull", { used, limit });
    if (meter.tone === "warn") return t("contextSentenceWarn", { used, limit });
    return t("contextSentenceCalm", { used, limit });
  };
  return (
    <section className="usage-sec">
      <div className="usage-hero-l">{t("contextLabel")}</div>
      {meter ? (
        <div className="usage-hero-n" data-tone={meter.tone}>
          {percent(meter)}
        </div>
      ) : (
        <div className="usage-hero-n none">{t("usageNone")}</div>
      )}
      <p className="usage-hero-s">{sentence()}</p>
      {(turns !== undefined || !openCode) && (
        <div className="usage-facts">
          {turns !== undefined && (
            <span>
              {t("usageTurns", { count: turns, n: formatNumber(turns) })}
            </span>
          )}
          {!openCode && (
            <span>
              {compactions.length === 0
                ? t("contextNoCompactions")
                : t("contextCompactions", {
                    count: compactions.length,
                    n: formatNumber(compactions.length),
                  })}
            </span>
          )}
        </div>
      )}
    </section>
  );
}

// marksOf maps a turn's seq to the compaction that ran in it, of several the
// newest. The first listed turn after a compaction need not be the one it ran
// in: that one may not be listed.
function marksOf(
  turns: readonly EndedTurn[],
  compactions: readonly Compaction[],
): Map<number, Compaction> {
  const marks = new Map<number, Compaction>();
  for (const c of compactions) {
    const turn = turns.find(({ seq }) => seq > c.seq);
    if (!turn) continue;
    const at = Date.parse(c.ts);
    if (Date.parse(turn.startedAt) <= at && at <= Date.parse(turn.endedAt)) {
      marks.set(turn.seq, c);
    }
  }
  return marks;
}

// nearestColumn is the index of the chart's column nearest to x.
function nearestColumn(chart: Element, x: number): number {
  let nearest = 0;
  let least = Infinity;
  [...chart.children].forEach((col, i) => {
    const { left, right } = col.getBoundingClientRect();
    const away = Math.max(left - x, x - right, 0);
    if (away < least) {
      least = away;
      nearest = i;
    }
  });
  return nearest;
}

// Turns: one column per ended turn, as high as its share of its own limit at
// its end; empty for a turn without one. The mouse or the arrow keys show a
// column's figures.
function Turns({
  state,
  openCode,
  compactions,
}: {
  state: UsageState;
  openCode: boolean;
  compactions: readonly Compaction[];
}) {
  const { t } = useTranslation("composer");
  // The seq of the turn whose figures show: a new turn moves the columns.
  const [shownSeq, setShownSeq] = useState<number | null>(null);

  if (state.state === "loading") {
    return <p className="usage-note">{t("contextLoading")}</p>;
  }
  if (state.state === "failed") {
    return (
      <p className="usage-note bad" role="alert">
        {t(state.error, { ns: "errors" })}
      </p>
    );
  }
  const stale = state.stale && (
    <Hint icon="info" calm>
      {t("usageStale")}
    </Hint>
  );
  // The last ones, or all of them from a server that does not know tail.
  const listed = state.usage.turns ?? [];
  if (listed.length === 0) {
    return (
      <div className="usage-note">
        {t("contextNoTurns")}
        {stale}
      </div>
    );
  }
  const turns = listed.slice(-CHART_TURNS);
  // The turns before the drawn ones.
  const before = state.usage.totals.turns - turns.length;
  const meters = turns.map(({ context }) => contextMeter(context));
  if (meters.every((m) => m === undefined)) {
    return (
      <div className="usage-note">
        {t("contextNoContext")}
        {stale}
      </div>
    );
  }
  const last = meters[meters.length - 1];
  const count = turns.length;
  const n = formatNumber(count);
  const marks = marksOf(listed, compactions);
  // -1: none.
  const shown = turns.findIndex(({ seq }) => seq === shownSeq);

  const onKeyDown = (e: KeyboardEvent<HTMLDivElement>) => {
    if (e.altKey || e.ctrlKey || e.metaKey || e.shiftKey) return;
    let to: number;
    if (e.key === "Home") to = 0;
    else if (e.key === "End") to = count - 1;
    else if (e.key === "ArrowRight") to = Math.min(shown + 1, count - 1);
    else if (e.key === "ArrowLeft") {
      to = shown < 0 ? count - 1 : Math.max(shown - 1, 0);
    } else return;
    e.preventDefault();
    e.stopPropagation();
    setShownSeq(turns[to].seq);
  };

  // On the chart, not on each column: the tip stays over the gaps.
  const onMouseMove = (e: MouseEvent<HTMLDivElement>) =>
    setShownSeq(turns[nearestColumn(e.currentTarget, e.clientX)].seq);

  return (
    <section className="usage-sec">
      <div className="usage-sec-h">
        <h3>{t("contextPerTurn")}</h3>
        <span className="r">{t("contextChartTop")}</span>
      </div>
      <div className="ctx-plot">
        <div
          className="ctx-chart"
          role="img"
          tabIndex={0}
          aria-label={
            last
              ? t("contextChartLabel", { count, n, share: percent(last) })
              : t("contextChartLabelBare", { count, n })
          }
          onKeyDown={onKeyDown}
          onBlur={() => setShownSeq(null)}
          onMouseMove={onMouseMove}
          onMouseLeave={() => setShownSeq(null)}
        >
          {turns.map((turn, i) => {
            const m = meters[i];
            const cls = ["ctx-col"];
            if (m && m.tone !== "calm") cls.push(m.tone);
            if (marks.has(turn.seq)) cls.push("cmp");
            if (i === shown) cls.push("on");
            return (
              <span key={turn.seq} className={cls.join(" ")}>
                {m && <i style={{ height: `${Math.max(3, m.percent)}%` }} />}
              </span>
            );
          })}
        </div>
        {/* Always there, and not in the chart: an image's content is not
            read out, nor is a status that appears with its text. */}
        <div role="status">
          {shown >= 0 && (
            <Tip
              index={shown}
              number={before + shown + 1}
              turn={turns[shown]}
              meter={meters[shown]}
              mark={marks.get(turns[shown].seq)}
            />
          )}
        </div>
      </div>
      <div className="ctx-cap">
        <span>
          {before > 0
            ? t("contextChartCaptionLast", { n })
            : t("contextChartCaption")}
        </span>
        {turns.some(({ seq }) => marks.has(seq)) && (
          <span className="r">
            <i className="dot" />
            {t("contextCompactedMark")}
          </span>
        )}
      </div>
      {stale}
      {openCode && (
        <Hint icon="info" calm>
          {t("contextOpenCodeDrops")}
        </Hint>
      )}
    </section>
  );
}

// The gap between the tip and the chart (.ctx-tip), in px.
const TIP_GAP = 6;

// placeTip puts the tip above the chart, or below it where the popover,
// scrolled or capped, cuts it off above and it fits whole below. Cut off on
// both sides it stays above: below, it would lengthen the popover's scroll.
function placeTip(el: HTMLElement, chart: Element, pop: Element) {
  const p = pop.getBoundingClientRect();
  const c = chart.getBoundingClientRect();
  // The popover clips inside its border.
  const above = c.top - p.top - pop.clientTop;
  const below = p.top + pop.clientTop + pop.clientHeight - c.bottom;
  const need = el.offsetHeight + TIP_GAP;
  el.classList.toggle("below", need > above && need <= below);
}

// Tip: the shown column's figures, over the column but within the chart.
function Tip({
  index,
  number,
  turn,
  meter,
  mark,
}: {
  // The column's place in the chart.
  index: number;
  // The turn's in the session, from 1.
  number: number;
  turn: EndedTurn;
  meter: ContextMeter | undefined;
  mark: Compaction | undefined;
}) {
  const { t } = useTranslation("composer");
  const tip = useRef<HTMLDivElement>(null);
  // Every render: its own width and the column's place both change.
  useLayoutEffect(() => {
    const el = tip.current;
    const chart = el?.closest(".ctx-plot")?.querySelector(".ctx-chart");
    const col = chart?.children[index] as HTMLElement | undefined;
    if (!el || !chart || !col) return;
    const left = col.offsetLeft + col.offsetWidth / 2 - el.offsetWidth / 2;
    const max = chart.clientWidth - el.offsetWidth;
    el.style.left = `${Math.max(0, Math.min(left, max))}px`;
    const pop = el.closest('[role="dialog"]');
    if (!pop) return;
    const side = () => placeTip(el, chart, pop);
    side();
    // The popover scrolls or changes height under a pointer that stays on
    // the column: no render, the side is checked here.
    pop.addEventListener("scroll", side, { passive: true });
    const ro =
      typeof ResizeObserver === "undefined"
        ? undefined
        : new ResizeObserver(side);
    ro?.observe(pop);
    return () => {
      pop.removeEventListener("scroll", side);
      ro?.disconnect();
    };
  });
  return (
    <div className="ctx-tip" ref={tip}>
      <b>
        {t("contextTipTurn", {
          n: formatNumber(number),
          time: timeOf(turn),
        })}
      </b>
      {turn.context && turn.context.limit === undefined && (
        <span>
          <em>{t("contextTipContext")}</em>
          {formatCompact(turn.context.tokens)}
        </span>
      )}
      {meter && (
        <>
          <span>
            <em>{t("contextTipContext")}</em>
            {t("contextTipOf", {
              used: formatCompact(meter.tokens),
              limit: formatCompact(meter.limit),
            })}
          </span>
          <span>
            <em>{t("contextTipShare")}</em>
            {percent(meter)}
          </span>
        </>
      )}
      {mark?.preTokens !== undefined && mark.postTokens !== undefined && (
        <span>
          <em>{t("contextTipCompacted")}</em>
          {t("contextTipFromTo", {
            before: formatCompact(mark.preTokens),
            after: formatCompact(mark.postTokens),
          })}
        </span>
      )}
    </div>
  );
}
