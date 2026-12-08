import type { SessionUsage, TokenUsage, UsageModel } from "../api/types.gen";

// What the usage popover shows, computed from GET
// /api/sessions/{sessionId}/usage. An absent cost is one the provider did not
// report, never zero.

// Under half a cent an amount shows as nothing.
const HALF_CENT = 0.005;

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
// reported; charged to a key, covered by a Claude subscription. lowerBound:
// a turn's cost is missing in it.
export type Money = {
  total?: number;
  charged: number;
  covered: number;
  lowerBound: boolean;
};

// unreportedTurns counts the turns without a reported cost, of the session
// and the ones it started.
export function unreportedTurns(u: SessionUsage): number {
  return u.started.reduce(
    (n, s) => n + s.totals.unreportedTurns,
    u.totals.unreportedTurns,
  );
}

// money adds up the session and the ones it started.
export function money(u: SessionUsage): Money {
  let total: number | undefined;
  let covered = 0;
  for (const { totals } of [u, ...u.started]) {
    total = addCost(total, totals.costUsd);
    covered += totals.apiEquivalentUsd ?? 0;
  }
  const charged = total === undefined ? 0 : total - covered;
  return { total, charged, covered, lowerBound: unreportedTurns(u) > 0 };
}

export type Saved = { model: string; amount: number; share: number };

// Below this share a saving is inside the estimate's error.
const MIN_SAVED_SHARE = 0.01;

// saved is what the composition cost less than its baseline, one model for all
// the tokens; undefined without a baseline, while the total is unknown or a
// lower bound, or when less than a hundredth was saved.
export function saved(u: SessionUsage): Saved | undefined {
  const { total, lowerBound } = money(u);
  if (!u.baseline || total === undefined || lowerBound) return undefined;
  const amount = u.baseline.costUsd - total;
  const share = amount / u.baseline.costUsd;
  // The share comes from floats: one at the limit may fall just under it.
  if (!noticeable(amount) || share < MIN_SAVED_SHARE - 1e-9) return undefined;
  return { model: u.baseline.model, amount, share };
}

// chargedKeys names whose keys were charged. By the amounts, not only the
// credential mode: a session's mode is its current one, turns before a switch
// to the subscription were still charged.
export function chargedKeys(u: SessionUsage): ("claude" | "opencode")[] {
  const keys = new Set<string>();
  for (const { provider, credentialMode, totals } of [u, ...u.started]) {
    const paid = (totals.costUsd ?? 0) - (totals.apiEquivalentUsd ?? 0);
    // Above a float's rounding.
    if (paid < 1e-9) continue;
    keys.add(
      credentialMode === "provider_key" || provider === "opencode"
        ? "opencode"
        : "claude",
    );
  }
  return (["claude", "opencode"] as const).filter((k) => keys.has(k));
}

export type ModelRow = {
  provider: string;
  model: string;
  // This session's turns on the model; 0: only started sessions used it.
  ownTurns: number;
  // Started sessions the model worked in; 0: only this session used it.
  sessions: number;
  usage: TokenUsage;
  costUsd?: number;
};

// modelRows are the models of the session and of the ones it started, the
// highest cost first, those without one last.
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
  for (const s of u.started) for (const m of s.models) add(m, 0, 1);
  return [...rows.values()].sort(
    (a, b) =>
      (b.costUsd ?? -1) - (a.costUsd ?? -1) || a.model.localeCompare(b.model),
  );
}

// unattributed is what the models leave of the cost, of the session and each
// one it started; under half a cent it is none.
export function unattributed(u: SessionUsage): number {
  let rest = 0;
  for (const { totals, models } of [u, ...u.started]) {
    const left = models.reduce(
      (sum, m) => sum - (m.costUsd ?? 0),
      totals.costUsd ?? 0,
    );
    rest += Math.max(0, left);
  }
  return rest < HALF_CENT ? 0 : rest;
}

// allTokens are the tokens of the session and the ones it started.
export function allTokens(u: SessionUsage): TokenUsage {
  return u.started.reduce(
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
export function noticeable(usd: number): boolean {
  return usd >= HALF_CENT;
}
