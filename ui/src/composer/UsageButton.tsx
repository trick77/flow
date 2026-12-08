import {
  useEffect,
  useRef,
  useState,
  type KeyboardEvent,
  type ReactNode,
} from "react";
import { useTranslation } from "react-i18next";

import { errorCode, getSessionUsage } from "../api";
import type {
  AgentCatalog,
  ErrorCode,
  Provider,
  SessionRole,
  SessionUsage,
  TokenUsage,
  UsageStarted,
  UsageTotals,
} from "../api/types.gen";
import {
  formatCompact,
  formatNumber,
  formatShare,
  formatUsd,
} from "../i18n/format";
import { AgentPill } from "../shell/AgentPill";
import { Icon } from "../shell/Icon";
import { usePopup } from "../shell/useMenu";
import { useFormatDuration } from "../timeline/time";
import { modelLabel } from "./catalog";
import {
  allTokens,
  cacheShare,
  chargedKeys,
  modelRows,
  money,
  noticeable,
  promptTokens,
  tokenTotal,
  unattributed,
  unreportedTurns,
  type ModelRow,
} from "./usage";

// The wait before the second read after a turn's end.
const RETRY_MS = 1500;
// How long after a turn's end the server may still lack it.
const SETTLE_MS = 3000;

// The token kinds in the order the bar and the legend show them.
const KINDS = [
  { tokens: "inputTokens", name: "usageKindInput", cls: "usage-k-in" },
  { tokens: "outputTokens", name: "usageKindOutput", cls: "usage-k-out" },
  {
    tokens: "cacheReadTokens",
    name: "usageKindCacheRead",
    cls: "usage-k-read",
  },
  {
    tokens: "cacheWriteTokens",
    name: "usageKindCacheWrite",
    cls: "usage-k-write",
  },
] as const satisfies readonly {
  tokens: keyof TokenUsage;
  name: string;
  cls: string;
}[];

const keyNames = {
  claude: "usageKeyClaude",
  opencode: "usageKeyOpenCode",
} as const;

// useCost writes an amount: a mark for one no provider reported, and as a
// lower bound one some cost is missing in.
function useCost(): (value: number | undefined, atLeast?: boolean) => string {
  const { t } = useTranslation("composer");
  return (value, atLeast = false) => {
    if (value === undefined) return t("usageNone");
    const amount = formatUsd(value);
    return atLeast ? t("usageAtLeastFigure", { amount }) : amount;
  };
}

// The session's turn as its log has it. startedAt tells one turn from the
// next.
export type UsageTurn = { open: boolean; startedAt?: string };

// useTurnEnds counts the turns seen to end: the open one closed, or another
// is open in its place.
function useTurnEnds({ open, startedAt }: UsageTurn, onEnd: () => void) {
  const [ends, setEnds] = useState(0);
  const last = useRef<UsageTurn>({ open, startedAt });
  const ended = useRef(onEnd);
  useEffect(() => {
    ended.current = onEnd;
  });
  useEffect(() => {
    const was = last.current;
    const next =
      was.startedAt !== undefined &&
      startedAt !== undefined &&
      was.startedAt !== startedAt;
    // An open turn's start stays known while the log does not tell it.
    last.current = {
      open,
      startedAt: open ? (startedAt ?? was.startedAt) : undefined,
    };
    if (!was.open || (open && !next)) return;
    ended.current();
    setEnds((n) => n + 1);
  }, [open, startedAt]);
  return ends;
}

// UsageButton opens the session's cost above the composer: what the work
// costs at API prices and who paid, the cost per model, the tokens by kind
// (of one model on a click), the sessions it started and the server's own
// helper calls. The button carries no figure, and nothing is read until it
// opens.
export function UsageButton({
  sessionId,
  turn,
  role,
  catalog,
}: {
  sessionId: string;
  // Its end brings new figures.
  turn: UsageTurn;
  role?: SessionRole;
  // Names the models.
  catalog?: AgentCatalog;
}) {
  const { t } = useTranslation("composer");
  const [open, setOpen, wrap] = usePopup();
  const button = useRef<HTMLButtonElement>(null);
  const dialog = useRef<HTMLDivElement>(null);
  // The popover opened right after a turn's end.
  const [justEnded, setJustEnded] = useState(false);

  // When the last turn ended.
  const endedAt = useRef(-Infinity);
  const ends = useTurnEnds(turn, () => {
    endedAt.current = performance.now();
  });

  // The focus in the popover: Escape closes it wherever the focus was.
  useEffect(() => {
    if (open) dialog.current?.focus({ preventScroll: true });
  }, [open]);

  const toggle = () => {
    if (!open) setJustEnded(performance.now() - endedAt.current < SETTLE_MS);
    setOpen(!open);
  };

  const onKeyDown = (e: KeyboardEvent<HTMLDivElement>) => {
    if (!open || e.key !== "Escape") return;
    e.preventDefault();
    e.stopPropagation();
    setOpen(false);
    button.current?.focus();
  };

  return (
    <div className="usage-wrap" ref={wrap} onKeyDown={onKeyDown}>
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
            turnOpen={turn.open}
            ends={ends}
            justEnded={justEnded}
            catalog={catalog}
          />
        </div>
      )}
    </div>
  );
}

type UsageState =
  | { state: "loading" }
  | { state: "failed"; error: ErrorCode }
  | { state: "ready"; usage: SessionUsage };

// UsagePanel reads the usage as it opens and again when a turn ends, the
// figures so far staying until the new ones are in (or the read failed). The
// browser can see a turn end before the server has all of it in its ledger
// (the turn and its models are written apart): after a turn's end it reads
// once more.
function UsagePanel({
  sessionId,
  role,
  turnOpen,
  ends,
  justEnded,
  catalog,
}: {
  sessionId: string;
  role?: SessionRole;
  turnOpen: boolean;
  // The turn ends seen, before the panel opened too.
  ends: number;
  // A turn ended right before the panel opened.
  justEnded: boolean;
  catalog?: AgentCatalog;
}) {
  const { t } = useTranslation("composer");
  const [state, setState] = useState<UsageState>({ state: "loading" });
  const [endsBefore] = useState(ends);
  const twice = justEnded || ends !== endsBefore;

  useEffect(() => {
    let cancelled = false;
    let timer: ReturnType<typeof setTimeout> | undefined;
    const read = () =>
      getSessionUsage(sessionId).then(
        (usage) => {
          if (!cancelled) setState({ state: "ready", usage });
        },
        (err: unknown) => {
          if (cancelled) return;
          setState((s) =>
            s.state === "ready"
              ? s
              : { state: "failed", error: errorCode(err) },
          );
        },
      );
    void read().then(() => {
      if (!cancelled && twice) timer = setTimeout(() => void read(), RETRY_MS);
    });
    return () => {
      cancelled = true;
      clearTimeout(timer);
    };
  }, [sessionId, ends, twice]);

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
      role={role}
      turnOpen={turnOpen}
      catalog={catalog}
    />
  );
}

function UsageView({
  usage,
  role,
  turnOpen,
  catalog,
}: {
  usage: SessionUsage;
  role?: SessionRole;
  turnOpen: boolean;
  catalog?: AgentCatalog;
}) {
  const { t } = useTranslation("composer");
  // The model whose tokens show, null: all of them.
  const [picked, setPicked] = useState<string | null>(null);

  const helpers = usage.helpers.calls > 0 && <Helpers usage={usage} />;
  const running = turnOpen && (
    <Hint icon="info" calm>
      {t("usageRunningTurn")}
    </Hint>
  );
  if (usage.totals.turns === 0 && usage.started.length === 0) {
    return (
      <>
        <section className="usage-sec">
          <p className="usage-hero-s">{t("usageEmpty")}</p>
          {running}
        </section>
        {helpers}
      </>
    );
  }

  const rows = modelRows(usage);
  const row = rows.find((r) => rowKey(r) === picked);
  return (
    <>
      <Head usage={usage}>{running}</Head>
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
      {usage.started.length > 0 && (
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

function Hint({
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

// Head: the one figure, who paid it, and how much work it was.
function Head({
  usage,
  children,
}: {
  usage: SessionUsage;
  children?: ReactNode;
}) {
  const { t } = useTranslation("composer");
  const duration = useFormatDuration();
  const { total, charged, covered, lowerBound } = money(usage);
  const keys = chargedKeys(usage)
    .map((k) => t(keyNames[k]))
    .join(", ");
  const { turns, durationMs } = usage.totals;
  const unreported = unreportedTurns(usage);
  const tokens = formatCompact(tokenTotal(allTokens(usage)));
  return (
    <section className="usage-sec">
      <div className="usage-hero-l">{t("usageApiCost")}</div>
      {total === undefined ? (
        <div className="usage-hero-n none">{t("usageNotReported")}</div>
      ) : lowerBound ? (
        <div
          className="usage-hero-n"
          role="img"
          aria-label={t("usageAtLeast", { amount: formatUsd(total) })}
        >
          {t("usageAtLeastFigure", { amount: formatUsd(total) })}
        </div>
      ) : (
        <div className="usage-hero-n">{formatUsd(total)}</div>
      )}
      {covered > 0 && noticeable(charged) ? (
        <div className="usage-split">
          <div>
            <span>{t("usageCharged")}</span>
            <em>{keys}</em>
            <b>{formatUsd(charged)}</b>
          </div>
          <div>
            <span>{t("usageNotChargedRow")}</span>
            <em>{t("usageSubscription")}</em>
            <b>{formatUsd(covered)}</b>
          </div>
        </div>
      ) : covered > 0 ? (
        <div className="usage-hero-s">{t("usageNothingCharged")}</div>
      ) : charged > 0 ? (
        <div className="usage-hero-s">{t("usageAllCharged", { keys })}</div>
      ) : null}
      <div className="usage-facts">
        <span>{t("usageTurns", { count: turns, n: formatNumber(turns) })}</span>
        <span>{t("usageWorking", { duration: duration(durationMs) })}</span>
        <span>
          {usage.started.length > 0
            ? t("usageTokensFactAll", { n: tokens })
            : t("usageTokensFact", { n: tokens })}
        </span>
      </div>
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
            <span className="c">{cost(r.costUsd)}</span>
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
          (k) => `${t(k.name)} ${formatCompact(tokens[k.tokens])}`,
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
            <span className="n">{t(k.name)}</span>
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

// Sessions: this one's share of the total and each started one's.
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
  const cost = useCost();
  const sessionCost = (totals: UsageTotals) =>
    cost(totals.costUsd, totals.unreportedTurns > 0);
  const turnsOf = ({ turns }: UsageTotals) =>
    t("usageTurns", { count: turns, n: formatNumber(turns) });
  const { costUsd, apiEquivalentUsd } = usage.totals;
  const own: string[] = [turnsOf(usage.totals)];
  const orchestrator =
    role === "orchestrator" || (role === undefined && !!usage.composition);
  if (orchestrator) own.unshift(t("usageRoleOrchestrator"));
  if (
    costUsd !== undefined &&
    apiEquivalentUsd !== undefined &&
    !noticeable(costUsd - apiEquivalentUsd)
  ) {
    own.push(t("usageNotCharged"));
  }
  const noteOf = (s: UsageStarted) => {
    const note: string[] = [
      s.worksIn ? t("usageRoleImplementer") : t("usageRoleStarted"),
    ];
    if (s.model) {
      note.push(modelLabel(catalog, s.provider as Provider, s.model));
    }
    note.push(turnsOf(s.totals));
    return note.join(t("usageSep"));
  };
  return (
    <section className="usage-sec">
      <div className="usage-sec-h">
        <h3>{t("usageSessions")}</h3>
      </div>
      <div className="usage-xrow">
        <span className="nm">
          <AgentPill
            provider={usage.provider as Provider}
            role={orchestrator ? "orchestrator" : undefined}
            composition={usage.composition}
          />
          <span className="t">{t("usageThisSession")}</span>
        </span>
        <span className="d">{own.join(t("usageSep"))}</span>
        <span className="c">{sessionCost(usage.totals)}</span>
      </div>
      {usage.started.map((s) => {
        const title = s.title || t("usageUntitled");
        return (
          <div className="usage-xrow" key={s.sessionId}>
            <span className="nm">
              <AgentPill provider={s.provider as Provider} />
              <span className="t" title={title}>
                {title}
              </span>
            </span>
            <span className="d" title={noteOf(s)}>
              {noteOf(s)}
            </span>
            <span className="c">{sessionCost(s.totals)}</span>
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
