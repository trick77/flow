import { useCallback } from "react";
import { useTranslation } from "react-i18next";

import type { SessionSummary } from "../api/types.gen";
import { formatDate } from "../i18n/format";

// A spec session and the build it belongs to, as the session list tells it
// (docs/architecture.md, "Session kind": From a spec, Built, Revision). The
// server's fields are the only source: builtBy says a spec is built,
// revisionSentAt that a revision reached its build, revisionOf which build a
// revision is for.

type S = SessionSummary;

export const isSpec = (s: Pick<S, "kind">) => s.kind === "spec";

// isOrchestrated: a build an orchestrator runs; the sessions it started carry
// the build mark. It decides nothing about where specs stand: every build
// holds its specs.
export const isOrchestrated = (s: Pick<S, "role">) => s.role === "orchestrator";

// specFrozen: built, or a revision sent to its build. Read-only: the owner
// talks to the build session.
export const specFrozen = (s: Pick<S, "kind" | "builtBy" | "revisionSentAt">) =>
  isSpec(s) && (!!s.builtBy || !!s.revisionSentAt);

// buildOf is the build session a spec belongs to: the one built from it, or
// the one a revision is for. Undefined: not built, no revision.
export const buildOf = (s: Pick<S, "kind" | "builtBy" | "revisionOf">) =>
  isSpec(s) ? s.builtBy || s.revisionOf || undefined : undefined;

// specReady: approved and waiting to be built. A revision never is: its plan
// goes to its build by itself.
export const specReady = (
  s: Pick<S, "kind" | "specApprovedAt" | "builtBy" | "revisionOf">,
) => isSpec(s) && !!s.specApprovedAt && !s.builtBy && !s.revisionOf;

// readySpecs are the project's ready specs a new build can start from, not
// archived, newest approval first.
export function readySpecs(
  sessions: readonly S[],
  projectId: string | undefined,
): S[] {
  return sessions
    .filter((s) => s.projectId === projectId && specReady(s) && !s.archivedAt)
    .sort(
      (a, b) =>
        Date.parse(b.specApprovedAt ?? "") -
          Date.parse(a.specApprovedAt ?? "") || a.id.localeCompare(b.id),
    );
}

// specVersion is the plan's version as the spec session's course counts it;
// undefined while the course has not said.
export function specVersion(s: Pick<S, "course">): number | undefined {
  const v = s.course?.steps.find((st) => st.id === "plan")?.version;
  return v !== undefined && v > 0 ? v : undefined;
}

const byCreation = (a: S, b: S) =>
  Date.parse(b.createdAt) - Date.parse(a.createdAt) || a.id.localeCompare(b.id);

// specsOf are a build's listed specs, newest first: the one it was started
// from and its revisions.
export function specsOf(
  build: Pick<S, "id" | "specId">,
  sessions: readonly S[],
) {
  return sessions
    .filter(
      (s) =>
        isSpec(s) &&
        ((!!build.specId && s.id === build.specId) ||
          s.revisionOf === build.id),
    )
    .sort(byCreation);
}

// currentSpecId is the spec a build works by now: the revision sent last,
// else the one it was started from.
export function currentSpecId(
  build: Pick<S, "id" | "specId">,
  sessions: readonly S[],
): string | undefined {
  let at = -Infinity;
  let id = build.specId || undefined;
  for (const s of sessions) {
    if (s.revisionOf !== build.id || !s.revisionSentAt) continue;
    const sent = Date.parse(s.revisionSentAt);
    if (sent > at) {
      at = sent;
      id = s.id;
    }
  }
  return id;
}

// openRevisionOf is the build's revision not sent yet: one at a time.
export const openRevisionOf = (buildId: string, sessions: readonly S[]) =>
  sessions.find(
    (s) => s.revisionOf === buildId && !s.revisionSentAt && !s.archivedAt,
  );

// SpecLinks is what a session's view shows of the specs and builds around
// it: a spec's build, a build's spec.
export interface SpecLinks {
  // A spec: the build it belongs to (buildOf), that build when listed, the
  // build's revision being written, and whether a later revision holds now.
  buildId?: string;
  build?: S;
  openRevision?: S;
  superseded: boolean;
  // A build: the spec it works by now (currentSpecId), when listed.
  currentId?: string;
  current?: S;
}

export function specLinks(s: S, sessions: readonly S[]): SpecLinks {
  const find = (id: string | undefined) =>
    id ? sessions.find((x) => x.id === id) : undefined;
  if (!isSpec(s)) {
    const currentId = currentSpecId(s, sessions);
    return { superseded: false, currentId, current: find(currentId) };
  }
  const buildId = buildOf(s);
  if (!buildId) return { superseded: false };
  const build = find(buildId);
  const specId = build?.specId ?? (s.builtBy ? s.id : undefined);
  const current = currentSpecId({ id: buildId, specId }, sessions);
  return {
    buildId,
    build,
    openRevision: openRevisionOf(buildId, sessions),
    superseded: specFrozen(s) && current !== undefined && current !== s.id,
  };
}

// archiveGroup is what an archive of the session takes along, as the server
// does (docs/architecture.md, "Lifecycles"): a build, its spec and its
// revisions; an open revision goes alone, a spec not built too. The sessions
// they started go with them (not listed here).
export function archiveGroup(id: string, sessions: readonly S[]): string[] {
  const s = sessions.find((x) => x.id === id);
  if (!s) return [id];
  if (isSpec(s) && s.revisionOf && !s.revisionSentAt) return [id];
  const buildId = isSpec(s) ? buildOf(s) : id;
  if (!buildId) return [id];
  const build = sessions.find((x) => x.id === buildId);
  const ids = new Set([id, buildId]);
  for (const x of sessions) {
    if (
      x.id === build?.specId ||
      (x.revisionOf === buildId && isSpec(x)) ||
      (x.builtBy === buildId && isSpec(x))
    ) {
      ids.add(x.id);
    }
  }
  return [...ids];
}

// useSpecFacts words a spec by its plan: "v3 · approved 12.12.2026", "v3 ·
// superseded", "v4 · being written"; the version left out while unknown.
// lead: the words start a line (the sidebar), so without a version the state
// is capitalised: "Approved 12.12.2026".
export function useSpecFacts({ lead = false }: { lead?: boolean } = {}): (
  s: S,
  superseded?: boolean,
) => string {
  const { t } = useTranslation("common");
  return useCallback(
    (s, superseded = false) => {
      const v = specVersion(s);
      const cap = lead && v === undefined;
      const state = superseded
        ? t(cap ? "specSupersededLead" : "specSuperseded")
        : s.specApprovedAt
          ? t(cap ? "specApprovedOnLead" : "specApprovedOn", {
              date: formatDate(new Date(s.specApprovedAt)),
            })
          : t(cap ? "specWritingLead" : "specWriting");
      return v === undefined
        ? state
        : `${t("specVersion", { n: v })}${t("specSeparator")}${state}`;
    },
    [t, lead],
  );
}
