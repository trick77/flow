import type { SessionSummary } from "../api/types.gen";
import {
  ORCHESTRATED,
  ORCHESTRATED_MIMO,
  ORCHESTRATED_OPENCODE,
} from "./agents";

// Way is how the owner started a session, as its recap's meta line names
// it: a spec session (spec), a build straight from a message on one model
// (adhoc), a build of an approved spec on one model (planned), an
// orchestrated build (reviewed).
export type Way = "spec" | "adhoc" | "planned" | "reviewed";

type WayFacts = Pick<
  SessionSummary,
  "kind" | "role" | "fromSpec" | "parentId" | "reviewRole"
>;

// wayOf is the session's way; undefined for a session another one started
// (its kind icon says what it is), whatever else it carries. First match
// wins. worksIn alone is no such session: a planned build forked from its
// spec works in the spec's worktrees without a parent.
export function wayOf(s: WayFacts): Way | undefined {
  if (s.parentId || s.reviewRole) return undefined;
  if (s.kind === "spec") return "spec";
  if (s.role === "orchestrator") return "reviewed";
  if (s.fromSpec) return "planned";
  return "adhoc";
}

// Ladder is what guards a session's work, read from its facts, not its way:
// an orchestrator from before compositions needed a spec had no plan up
// front, but its code is reviewed.
export interface Ladder {
  plan: boolean;
  check: boolean;
  review: boolean;
}

export function ladderOf(s: WayFacts): Ladder {
  const planned = s.kind === "spec" || Boolean(s.fromSpec);
  return {
    plan: planned,
    check: planned,
    review: s.role === "orchestrator",
  };
}

// compositionShortKey is the common key of a composition's short name for
// the meta line; undefined for one this UI does not know (shown by its id).
// No id is an orchestrator from before there were several: Claude only.
export function compositionShortKey(
  id: string | undefined,
):
  | "wayCompositionClaude"
  | "wayCompositionDeepseek"
  | "wayCompositionMimo"
  | undefined {
  switch (id || ORCHESTRATED) {
    case ORCHESTRATED:
      return "wayCompositionClaude";
    case ORCHESTRATED_OPENCODE:
      return "wayCompositionDeepseek";
    case ORCHESTRATED_MIMO:
      return "wayCompositionMimo";
    default:
      return undefined;
  }
}
