import type {
  SessionUsage,
  TokenUsage,
  UsageModel,
  UsageStarted,
} from "../api/types.gen";

// What the usage popover shows, computed from GET
// /api/sessions/{sessionId}/usage. An absent cost is one the provider did not
// report, never zero. The figures cover the session and its others: so every
// session of a spec and build group shows the same total.

// others are the sessions counted with this one: those it started, and the
// other sessions of its spec and build group with the ones they started.
export function others(u: SessionUsage): UsageStarted[] {
  return [...u.started, ...u.linked];
}

// Under half a cent an amount shows as nothing.
const HALF_CENT = 0.005;

// tokenTotal is all four token lanes added up (the usage page's too).
export function tokenTotal(u: TokenUsage): number {
  return (
    u.inputTokens + u.outputTokens + u.cacheReadTokens + u.cacheWriteTokens
  );
}

export function addTokens(a: TokenUsage, b: TokenUsage): TokenUsage {
  return {
    inputTokens: a.inputTokens + b.inputTokens,
    outputTokens: a.outputTokens + b.outputTokens,
    cacheReadTokens: a.cacheReadTokens + b.cacheReadTokens,
    cacheWriteTokens: a.cacheWriteTokens + b.cacheWriteTokens,
  };
}

function addCost(a: number | undefined, b: number | undefined) {
  if (a === undefined) return b;
  return b === undefined ? a : a + b;
}

// total: what the work costs at API prices, undefined when no cost was
// reported. lowerBound: a turn's cost is missing in it.
export type Money = {
  total?: number;
  lowerBound: boolean;
};

// unreportedTurns counts the turns without a reported cost, of the session
// and its others.
export function unreportedTurns(u: SessionUsage): number {
  return others(u).reduce(
    (n, s) => n + s.totals.unreportedTurns,
    u.totals.unreportedTurns,
  );
}

// money adds up the session and its others.
export function money(u: SessionUsage): Money {
  let total: number | undefined;
  for (const { totals } of [u, ...others(u)]) {
    total = addCost(total, totals.costUsd);
  }
  return { total, lowerBound: unreportedTurns(u) > 0 };
}

// skipped: the turns the comparison left out.
export type Saved = {
  model: string;
  amount: number;
  share: number;
  skipped: number;
};

// Below this share a saving is inside the estimate's error.
const MIN_SAVED_SHARE = 0.01;

// saved is what the compared turns cost less than their baseline, one model
// for all their tokens; undefined without a baseline or when less than a
// hundredth was saved.
export function saved(u: SessionUsage): Saved | undefined {
  const b = u.baseline;
  if (!b) return undefined;
  const amount = b.costUsd - b.comparedCostUsd;
  const share = amount / b.costUsd;
  // The share comes from floats: one at the limit may fall just under it.
  if (!noticeable(amount) || share < MIN_SAVED_SHARE - 1e-9) return undefined;
  return { model: b.model, amount, share, skipped: b.skippedTurns };
}

export type ModelRow = {
  provider: string;
  model: string;
  // This session's turns on the model; 0: only its others used it.
  ownTurns: number;
  // Other sessions the model worked in; 0: only this session used it.
  sessions: number;
  usage: TokenUsage;
  costUsd?: number;
};

// modelRows are the models of the session and of its others, the highest cost
// first, those without one last.
export function modelRows(u: SessionUsage): ModelRow[] {
  const rows = new Map<string, ModelRow>();
  const add = (m: UsageModel, ownTurns: number, sessions: number) => {
    const key = `${m.provider} ${m.model}`;
    const row = rows.get(key);
    rows.set(key, {
      provider: m.provider,
      model: m.model,
      ownTurns: (row?.ownTurns ?? 0) + ownTurns,
      sessions: (row?.sessions ?? 0) + sessions,
      usage: row ? addTokens(row.usage, m.usage) : m.usage,
      costUsd: addCost(row?.costUsd, m.costUsd),
    });
  };
  for (const m of u.models) add(m, m.turns, 0);
  for (const s of others(u)) for (const m of s.models) add(m, 0, 1);
  return [...rows.values()].sort(
    (a, b) =>
      (b.costUsd ?? -1) - (a.costUsd ?? -1) || a.model.localeCompare(b.model),
  );
}

// unattributed is what the models leave of the cost, of the session and each
// of its others; under half a cent it is none.
export function unattributed(u: SessionUsage): number {
  let rest = 0;
  for (const { totals, models } of [u, ...others(u)]) {
    const left = models.reduce(
      (sum, m) => sum - (m.costUsd ?? 0),
      totals.costUsd ?? 0,
    );
    rest += Math.max(0, left);
  }
  return rest < HALF_CENT ? 0 : rest;
}

// allTokens are the tokens of the session and its others.
export function allTokens(u: SessionUsage): TokenUsage {
  return others(u).reduce(
    (sum, s) => addTokens(sum, s.totals.usage),
    u.totals.usage,
  );
}

// cacheShare is how much of what the models read came from the cache;
// undefined when they read nothing.
export function cacheShare(t: TokenUsage): number | undefined {
  const prompt = promptTokens(t);
  return prompt === 0 ? undefined : t.cacheReadTokens / prompt;
}

// promptTokens is what the models read.
export function promptTokens(t: TokenUsage): number {
  return t.inputTokens + t.cacheReadTokens + t.cacheWriteTokens;
}

// noticeable is whether an amount shows as more than nothing.
function noticeable(usd: number): boolean {
  return usd >= HALF_CENT;
}
