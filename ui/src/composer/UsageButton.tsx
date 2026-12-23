import { useContext, useEffect, useState, type ReactNode } from "react";
import { useTranslation } from "react-i18next";

import type {
  AgentCatalog,
  Provider,
  SessionRole,
  SessionUsage,
  TokenUsage,
  UsageStarted,
  UsageTotals,
} from "../api/types.gen";
import {
  formatClock,
  formatCompact,
  formatNumber,
  formatShare,
  formatUsd,
  formatUsdRough,
} from "../i18n/format";
import { useAgentName } from "../shell/agents";
import { Icon } from "../shell/Icon";
import type { TurnWork } from "../timeline/fold";
import { useNow } from "../timeline/time";
import { anyModelLabel, modelLabel } from "./catalog";
import {
  allTokens,
  cacheShare,
  costOf,
  modelRows,
  money,
  others,
  promptTokens,
  saved,
  tokenTotal,
  unattributed,
  unreportedTurns,
  type ModelRow,
} from "./usage";
import {
  SharedUsage,
  useUsagePopup,
  useUsageRead,
  type TurnEnded,
  type UsageState,
  type UsageTurn,
} from "./usagePopup";

// The token kinds in the order the bar and the legend show them, named as
// the usage page names them.
const KINDS = [
  { tokens: "inputTokens", name: "kindInput", cls: "usage-k-in" },
  { tokens: "outputTokens", name: "kindOutput", cls: "usage-k-out" },
  { tokens: "cacheReadTokens", name: "kindCacheRead", cls: "usage-k-read" },
  {
    tokens: "cacheWriteTokens",
    name: "kindCacheWrite",
    cls: "usage-k-write",
  },
] as const satisfies readonly {
  tokens: keyof TokenUsage;
  name: string;
  cls: string;
}[];

// useCost writes an amount: a mark for one no provider reported, and as a
// lower bound one some cost is missing in, else as an estimate one with a
// running turn's work in it.
function useCost(): (
  value: number | undefined,
  mark?: { atLeast?: boolean; estimate?: boolean },
) => string {
  const { t } = useTranslation("composer");
  return (value, { atLeast, estimate } = {}) => {
    if (value === undefined) return t("usageNone");
    const amount = formatUsd(value);
    if (atLeast) return t("usageAtLeastFigure", { amount });
    return estimate ? `≈${amount}` : amount;
  };
}

// UsageButton opens the session's cost above the composer: what the work
// costs at API prices, the cost per model, the tokens by kind (of one model
// on a click), the sessions it started and the server's own helper calls.
// The button carries no figure, and nothing is read until it opens.
export function UsageButton({
  sessionId,
  turn,
  ended,
  role,
  catalog,
}: {
  sessionId: string;
  turn: UsageTurn;
  // The composer's count of turn ends (useTurnEnded of turn): an end brings
  // new figures.
  ended: TurnEnded;
  role?: SessionRole;
  // Names the models.
  catalog?: AgentCatalog;
}) {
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

  return (
    <div
      className="usage-wrap"
      ref={wrap}
      onKeyDown={onKeyDown}
      onBlur={onBlur}
    >
      <button
        ref={button}
        className="usage-btn"
        type="button"
        aria-expanded={open}
        aria-haspopup="dialog"
        aria-label={t("usageOpen")}
        title={t("usageOpen")}
        onClick={toggle}
      >
        <Icon name="usage" />
      </button>
      {open && (
        // Focusable: a click inside keeps the focus, so Escape still closes.
        <div
          ref={dialog}
          className="bg-pop usage-pop"
          role="dialog"
          aria-label={t("usageTitle")}
          tabIndex={-1}
        >
          <UsagePanel
            key={sessionId}
            sessionId={sessionId}
            role={role}
            turn={turn}
            ends={ends}
            justEnded={justEnded}
            catalog={catalog}
          />
        </div>
      )}
    </div>
  );
}

interface PanelProps {
  sessionId: string;
  role?: SessionRole;
  turn: UsageTurn;
  // The turn ends seen, before the panel opened too.
  ends: number;
  // A turn ended right before the panel opened.
  justEnded: boolean;
  catalog?: AgentCatalog;
}

// UsagePanel shows the page's own reading of the session's usage where it has
// one (SharedUsage), else one it reads itself.
function UsagePanel(props: PanelProps) {
  const shared = useContext(SharedUsage);
  return shared?.sessionId === props.sessionId ? (
    <SharedPanel {...props} state={shared.state} refresh={shared.refresh} />
  ) : (
    <OwnPanel {...props} />
  );
}

// OwnPanel reads the usage as it opens and again when a turn ends.
function OwnPanel(props: PanelProps) {
  const { state } = useUsageRead(props.sessionId, props.ends, props.justEnded);
  return <PanelState {...props} state={state} />;
}

// SharedPanel has the page read anew as it opens; the page reads on a turn's
// end.
function SharedPanel({
  refresh,
  ...props
}: PanelProps & { state: UsageState; refresh: () => void }) {
  useEffect(() => refresh(), [refresh]);
  return <PanelState {...props} />;
}

function PanelState({
  state,
  role,
  turn,
  catalog,
}: Pick<PanelProps, "role" | "turn" | "catalog"> & { state: UsageState }) {
  const { t } = useTranslation("composer");

  if (state.state === "loading") {
    return <p className="usage-note">{t("usageLoading")}</p>;
  }
  if (state.state === "failed") {
    return (
      <p className="usage-note bad" role="alert">
        {t(state.error, { ns: "errors" })}
      </p>
    );
  }
  return (
    <UsageView
      usage={state.usage}
      stale={state.stale}
      role={role}
      turn={turn}
      catalog={catalog}
    />
  );
}

function UsageView({
  usage,
  stale,
  role,
  turn,
  catalog,
}: {
  usage: SessionUsage;
  // The last turn may lack in it.
  stale: boolean;
  role?: SessionRole;
  turn: UsageTurn;
  catalog?: AgentCatalog;
}) {
  const { t } = useTranslation("composer");
  // The model whose tokens show, null: all of them.
  const [picked, setPicked] = useState<string | null>(null);

  const helpers = usage.helpers.calls > 0 && <Helpers usage={usage} />;
  const hints = stale && (
    <Hint icon="info" calm>
      {t("usageStale")}
    </Hint>
  );
  // The log's open turn, its work known: none while the host is gone.
  const work = turn.open ? turn.work : undefined;
  const counted = others(usage);
  // The first turn, running: its estimate is a figure already.
  const nothing = usage.totals.turns === 0 && money(usage).total === undefined;
  const estimate = usage.open?.costUsd !== undefined;
  if (nothing && counted.length === 0) {
    return (
      <>
        {work ? (
          <Running work={work} startedAt={turn.startedAt} estimate={estimate}>
            {hints}
          </Running>
        ) : (
          <section className="usage-sec">
            <p className="usage-hero-s">{t("usageEmpty")}</p>
            {hints}
          </section>
        )}
        {helpers}
      </>
    );
  }
  const running = work && (
    <Running work={work} startedAt={turn.startedAt} estimate={estimate} />
  );

  const rows = modelRows(usage);
  const row = rows.find((r) => rowKey(r) === picked);
  return (
    <>
      <Head
        usage={usage}
        catalog={catalog}
        openSince={work ? turn.startedAt : undefined}
      >
        {hints}
      </Head>
      {running}
      <Models
        usage={usage}
        rows={rows}
        picked={row && rowKey(row)}
        onPick={(key) => setPicked(key === picked ? null : key)}
        catalog={catalog}
      />
      <Tokens
        all={allTokens(usage)}
        row={row}
        onAll={() => setPicked(null)}
        catalog={catalog}
      />
      {counted.length > 0 && (
        <Sessions usage={usage} role={role} catalog={catalog} />
      )}
      {helpers}
    </>
  );
}

function rowKey(r: ModelRow): string {
  return `${r.provider} ${r.model}`;
}

function rowLabel(catalog: AgentCatalog | undefined, r: ModelRow): string {
  return modelLabel(catalog, r.provider as Provider, r.model);
}

export function Hint({
  icon,
  calm = false,
  children,
}: {
  icon: "alert" | "info";
  calm?: boolean;
  children: ReactNode;
}) {
  return (
    <div className={calm ? "usage-hint calm" : "usage-hint"}>
      <Icon name={icon} />
      <span>{children}</span>
    </div>
  );
}

// Running: the open turn's work so far. Its cost comes with its end; until
// then the figures around it hold an estimate, if there is one (estimate). The
// tokens are its subagents' alone, a lower bound.
function Running({
  work,
  startedAt,
  estimate,
  children,
}: {
  work: TurnWork;
  startedAt?: string;
  estimate: boolean;
  children?: ReactNode;
}) {
  const { t } = useTranslation("composer");
  const now = useNow();
  const started = startedAt === undefined ? NaN : Date.parse(startedAt);
  const { tools, tokens } = work;
  return (
    <section className="usage-sec">
      <div className="usage-hero-l">{t("usageRunningTitle")}</div>
      <div className="usage-facts">
        {!Number.isNaN(started) && (
          <span>
            {t("usageRunningFor", { duration: formatClock(now - started) })}
          </span>
        )}
        <span>
          {t("usageRunningTools", { count: tools, n: formatNumber(tools) })}
        </span>
        {tokens !== undefined && (
          <span>{t("usageRunningTokens", { n: formatCompact(tokens) })}</span>
        )}
      </div>
      <Hint icon="info" calm>
        {t(estimate ? "usageRunningEstimate" : "usageRunningTurn")}
      </Hint>
      {children}
    </section>
  );
}

// A turn the ledger lacks: its start, the ledger's turns it is to come
// after, its end once seen (ms).
type Unledgered = { since: number; base: number; endedAt?: number };

// useUnledgered is the time of the turns the ledger does not count yet: the
// open one so far, and an ended one until the ledger has more turns than
// before it (the server writes it a moment after the log's end, and a queued
// turn may start at once). Without it the time would drop back at each end.
function useUnledgered(
  openSince: string | undefined,
  turns: number,
  now: number,
): number {
  const [list, setList] = useState<Unledgered[]>([]);
  const since = openSince === undefined ? NaN : Date.parse(openSince);
  const open = list.find((u) => u.endedAt === undefined);
  // Adjusted while rendering: the props tell what changed.
  let next = list;
  if (open && open.since !== since) {
    next = next.map((u) => (u === open ? { ...u, endedAt: now } : u));
  }
  next = next.filter((u) => u.endedAt === undefined || turns <= u.base);
  if (!Number.isNaN(since) && open?.since !== since) {
    const pending = next.filter((u) => u.endedAt !== undefined).length;
    next = [...next, { since, base: turns + pending }];
  }
  if (next.length !== list.length || next.some((u, i) => u !== list[i])) {
    setList(next);
  }
  return next.reduce(
    (ms, u) => ms + Math.max(0, (u.endedAt ?? now) - u.since),
    0,
  );
}

// Head: the one figure and how much work it was. The ledger counts ended
// turns only: a turn running for hours would leave the time far behind, so
// the turns it lacks are added to it.
function Head({
  usage,
  catalog,
  openSince,
  children,
}: {
  usage: SessionUsage;
  catalog?: AgentCatalog;
  // The open turn's start, its work known.
  openSince?: string;
  children?: ReactNode;
}) {
  const { t } = useTranslation("composer");
  const now = useNow();
  const cost = useCost();
  const { total, lowerBound, estimate } = money(usage);
  const { turns } = usage.totals;
  const durationMs =
    usage.totals.durationMs + useUnledgered(openSince, turns, now);
  const unreported = unreportedTurns(usage);
  const tokens = formatCompact(tokenTotal(allTokens(usage)));
  const saving = saved(usage);
  const model = saving && anyModelLabel(catalog, saving.model);
  return (
    <section className="usage-sec">
      <div className="usage-hero-l">{t("usageApiCost")}</div>
      {total === undefined ? (
        <div className="usage-hero-n none">{t("usageNotReported")}</div>
      ) : (
        // A lower bound says so in the hint below.
        <div className="usage-hero-n">
          {cost(total, { estimate: estimate && !lowerBound })}
        </div>
      )}
      <div className="usage-facts">
        <span>{t("usageTurns", { count: turns, n: formatNumber(turns) })}</span>
        <span>{t("usageWorking", { duration: formatClock(durationMs) })}</span>
        <span>
          {usage.linked.length > 0
            ? t("usageTokensFactGroup", { n: tokens })
            : usage.started.length > 0
              ? t("usageTokensFactAll", { n: tokens })
              : t("usageTokensFact", { n: tokens })}
        </span>
      </div>
      {saving && (
        <div className="usage-saved" title={t("usageSavedHint", { model })}>
          <span>
            <b>
              {t("usageSavedAmount", { amount: formatUsdRough(saving.amount) })}
            </b>{" "}
            {t("usageSavedThan", { model })}
          </span>
          <span className="pct">
            {t("usageSavedShare", { share: formatShare(saving.share) })}
          </span>
          {saving.skipped > 0 && (
            <span className="skipped">
              {t("usageSavedSkipped", {
                count: saving.skipped,
                n: formatNumber(saving.skipped),
              })}
            </span>
          )}
        </div>
      )}
      {unreported > 0 && (
        <Hint icon="alert">
          {t(total === undefined ? "usageUnreportedAll" : "usageUnreported", {
            count: unreported,
            n: formatNumber(unreported),
          })}
        </Hint>
      )}
      {children}
    </section>
  );
}

// Models: one row and bar per model; a click shows its tokens below.
function Models({
  usage,
  rows,
  picked,
  onPick,
  catalog,
}: {
  usage: SessionUsage;
  rows: readonly ModelRow[];
  picked: string | undefined;
  onPick: (key: string) => void;
  catalog?: AgentCatalog;
}) {
  const { t } = useTranslation("composer");
  const cost = useCost();
  const max = Math.max(0, ...rows.map((r) => r.costUsd ?? 0));
  const rest = unattributed(usage);
  const noteOf = ({ ownTurns, sessions }: ModelRow) => {
    const note: string[] = [];
    if (ownTurns > 0) {
      note.push(
        t("usageModelTurns", {
          n: formatNumber(ownTurns),
          of: formatNumber(usage.totals.turns),
        }),
      );
    }
    if (sessions > 0) {
      note.push(
        t("usageModelSessions", { count: sessions, n: formatNumber(sessions) }),
      );
    }
    return note.join(t("usageSep"));
  };
  return (
    <section className="usage-sec">
      <div className="usage-sec-h">
        <h3>{t("usageByModel")}</h3>
        <span className="r">{t("usageByModelCols")}</span>
      </div>
      {rows.map((r) => {
        const key = rowKey(r);
        const label = rowLabel(catalog, r);
        return (
          <button
            key={key}
            className="usage-mrow"
            type="button"
            aria-pressed={key === picked}
            title={t("usageShowModel", { model: label })}
            onClick={() => onPick(key)}
          >
            <span className="nm">
              <span className="t">{label}</span>
              <span className="x">{noteOf(r)}</span>
            </span>
            <span className="tk">{formatCompact(tokenTotal(r.usage))}</span>
            <span className="c">{cost(r.costUsd, r)}</span>
            <span className="bar">
              {r.costUsd !== undefined && r.costUsd > 0 && (
                <span style={{ width: `${(r.costUsd / max) * 100}%` }} />
              )}
            </span>
          </button>
        );
      })}
      {rest > 0 && (
        <div className="usage-mrow rest">
          <span className="nm">
            <span className="t">{t("usageUnattributed")}</span>
          </span>
          <span className="tk" />
          <span className="c">{formatUsd(rest)}</span>
        </div>
      )}
    </section>
  );
}

// Tokens: one bar of four kinds with its legend, and what the cache saved,
// for all models or the picked one. Its height is the same for each (the
// cache line keeps its room), so picking one moves nothing around it.
function Tokens({
  all,
  row,
  onAll,
  catalog,
}: {
  all: TokenUsage;
  row: ModelRow | undefined;
  onAll: () => void;
  catalog?: AgentCatalog;
}) {
  const { t } = useTranslation("composer");
  const tokens = row?.usage ?? all;
  const total = tokenTotal(tokens);
  const share = cacheShare(tokens);
  return (
    <section className="usage-sec">
      <div className="usage-sec-h">
        <h3>{t("usageTokens")}</h3>
        {row && (
          <>
            <span aria-hidden="true">{t("usageSep").trim()}</span>
            <b>{rowLabel(catalog, row)}</b>
            <button
              className="all"
              type="button"
              onClick={(e) => {
                // The button goes: the popover takes the focus, so Escape
                // still closes it.
                e.currentTarget
                  .closest<HTMLElement>('[role="dialog"]')
                  ?.focus({ preventScroll: true });
                onAll();
              }}
            >
              {t("usageAllModels")}
            </button>
          </>
        )}
        <span className="r">
          {t("usageTokensTotal", { n: formatCompact(total) })}
        </span>
      </div>
      <div
        className="usage-seg"
        role="img"
        aria-label={KINDS.map(
          (k) =>
            `${t(k.name, { ns: "usage" })} ${formatCompact(tokens[k.tokens])}`,
        ).join(", ")}
      >
        {KINDS.filter((k) => tokens[k.tokens] > 0).map((k) => (
          <span
            key={k.tokens}
            className={k.cls}
            style={{ flex: `${tokens[k.tokens]} 1 0` }}
          />
        ))}
      </div>
      <div className="usage-legend">
        {KINDS.map((k) => (
          <div key={k.tokens}>
            <i className={k.cls} />
            <span className="n">{t(k.name, { ns: "usage" })}</span>
            <span className="v">{formatCompact(tokens[k.tokens])}</span>
            <span className="p">
              {formatShare(total === 0 ? 0 : tokens[k.tokens] / total)}
            </span>
          </div>
        ))}
      </div>
      {cacheShare(all) !== undefined && (
        <div className="usage-cache">
          {share !== undefined && (
            <>
              <span className="big">{formatShare(share)}</span>
              <span className="txt">
                {t("usageCacheShare", {
                  read: formatCompact(tokens.cacheReadTokens),
                  prompt: formatCompact(promptTokens(tokens)),
                })}
              </span>
            </>
          )}
        </div>
      )}
    </section>
  );
}

// Sessions: this one's share of the total, then each other one's: the spec
// and build group's first, then the sessions started.
function Sessions({
  usage,
  role,
  catalog,
}: {
  usage: SessionUsage;
  role?: SessionRole;
  catalog?: AgentCatalog;
}) {
  const { t } = useTranslation("composer");
  const agentName = useAgentName();
  const cost = useCost();
  const sessionCost = (s: SessionUsage | UsageStarted) => {
    const { total, lowerBound, estimate } = costOf(s);
    return cost(total, { atLeast: lowerBound, estimate });
  };
  const turnsOf = ({ turns }: UsageTotals) =>
    t("usageTurns", { count: turns, n: formatNumber(turns) });
  const own: string[] = [
    agentName(usage.provider as Provider),
    turnsOf(usage.totals),
  ];
  const orchestrator =
    role === "orchestrator" || (role === undefined && !!usage.composition);
  if (orchestrator) own.unshift(t("usageRoleOrchestrator"));
  const roleOf = (s: UsageStarted) => {
    if (s.link === "spec") return t("usageRoleSpec");
    if (s.link === "revision") return t("usageRoleRevision");
    if (s.link === "build") return t("usageRoleBuild");
    if (s.reviewRole === "plan-reviewer") return t("usageRolePlanReviewer");
    if (s.reviewRole === "reviewer") return t("usageRoleReviewer");
    return s.worksIn ? t("usageRoleImplementer") : t("usageRoleStarted");
  };
  const noteOf = (s: UsageStarted) => {
    const note: string[] = [roleOf(s)];
    if (s.model) {
      note.push(modelLabel(catalog, s.provider as Provider, s.model));
    }
    note.push(agentName(s.provider as Provider), turnsOf(s.totals));
    return note.join(t("usageSep"));
  };
  return (
    <section className="usage-sec">
      <div className="usage-sec-h">
        <h3>{t("usageSessions")}</h3>
      </div>
      <div className="usage-xrow">
        <span className="nm">
          <span className="t">{t("usageThisSession")}</span>
        </span>
        <span className="d">{own.join(t("usageSep"))}</span>
        <span className="c">{sessionCost(usage)}</span>
      </div>
      {[
        ...usage.linked.filter((s) => s.link),
        ...usage.started,
        ...usage.linked.filter((s) => !s.link),
      ].map((s) => {
        const title = s.title || t("usageUntitled");
        return (
          <div className="usage-xrow" key={s.sessionId}>
            <span className="nm">
              <span className="t" title={title}>
                {title}
              </span>
            </span>
            <span className="d" title={noteOf(s)}>
              {noteOf(s)}
            </span>
            <span className="c">{sessionCost(s)}</span>
          </div>
        );
      })}
    </section>
  );
}

// Helpers: the server's own model calls for the session, on another key.
function Helpers({ usage }: { usage: SessionUsage }) {
  const { t } = useTranslation("composer");
  const cost = useCost();
  const { calls, inputTokens, outputTokens, costUsd } = usage.helpers;
  return (
    <section className="usage-sec">
      <div className="usage-sec-h">
        <h3>{t("usageNotInTotal")}</h3>
      </div>
      <div className="usage-xrow">
        <span className="nm">
          <span className="t">{t("usageHelperCalls")}</span>
        </span>
        <span className="d">
          {t("usageHelperNote", {
            count: calls,
            n: formatNumber(calls),
            tokens: formatCompact(inputTokens + outputTokens),
          })}
        </span>
        <span className="c">{cost(costUsd)}</span>
      </div>
      <Hint icon="info" calm>
        {t("usageHelperHint")}
      </Hint>
    </section>
  );
}
