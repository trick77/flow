import { useEffect, useState } from "react";

import { getUsageLimits } from "../api";
import type { AgentCatalog, UsageLimits } from "../api/types.gen";
import { type Choice, defaultAuth, specCapable } from "./catalog";

// From this share of Fable's weekly limit on, a spec begins on Opus.
const FABLE_FULL = 0.9;

// fableFull: the account's weekly Fable limit is used up to FABLE_FULL or
// refuses already. No report is room: the window reset since the last one, or
// the account has not run yet.
export function fableFull(answer: UsageLimits): boolean {
  // Despite its name, Fable's own weekly window (timeline/Cards.tsx).
  const l = answer.limits.find(
    (x) =>
      x.provider === "claude" && x.limitType === "seven_day_overage_included",
  );
  return !!l && (l.status === "rejected" || (l.utilization ?? 0) >= FABLE_FULL);
}

// knownFull is the last answer, kept across mounts: a form opened again must
// not begin on Fable and jump (as knownDefault, identity.ts).
let knownFull = false;

// resetFableLimit drops the kept answer (tests).
export function resetFableLimit(): void {
  knownFull = false;
}

// useFableLimit reads the limit each time the new-session view shows. settled:
// this showing's read answered or failed; a failed one keeps the last answer.
export function useFableLimit(hidden: boolean): {
  full: boolean;
  settled: boolean;
} {
  const [full, setFull] = useState(knownFull);
  const [settled, setSettled] = useState(false);
  const [wasHidden, setWasHidden] = useState(hidden);
  if (hidden !== wasHidden) {
    setWasHidden(hidden);
    setSettled(false);
  }
  useEffect(() => {
    if (hidden) return;
    let live = true;
    getUsageLimits().then(
      (answer) => {
        if (!live) return;
        knownFull = fableFull(answer);
        setFull(knownFull);
        setSettled(true);
      },
      () => {
        if (live) setSettled(true);
      },
    );
    return () => {
      live = false;
    };
  }, [hidden]);
  return { full, settled };
}

// specDefault is the model a spec session begins on: Fable, or Opus once
// Fable's limit is nearly used up. Undefined when that model is not offered or
// Claude runs on an API key, which has no such limit: the usual defaults hold.
export function specDefault(
  catalog: AgentCatalog,
  full: boolean,
): Choice | undefined {
  const provider = catalog.providers.find((p) => p.provider === "claude");
  if (!provider || defaultAuth(provider) === "api_key") return undefined;
  const family = full ? "claude-opus-" : "claude-fable-";
  return provider.models
    .filter((m) => m.id.startsWith(family))
    .map((model) => ({ provider, model }))
    .find(specCapable);
}
