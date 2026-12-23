import { useCallback } from "react";
import { useTranslation } from "react-i18next";

import type { SessionSummary } from "../api/types.gen";
import { formatDate } from "../i18n/format";

// A spec session and the build it belongs to, as the session list tells it
// (docs/processes.md, Session kind: From a spec, Built, Revision). The
// server's fields are the only source: builtBy says a spec is built,
// revisionSentAt that a revision reached its build, revisionOf which build a
// revision is for.

type S = SessionSummary;

export const isSpec = (s: Pick<S, "kind">) => s.kind === "spec";

// specFrozen: built, or a revision sent to its build. Read-only: the owner
// talks to the build session.
export const specFrozen = (s: Pick<S, "kind" | "builtBy" | "revisionSentAt">) =>
  isSpec(s) && (!!s.builtBy || !!s.revisionSentAt);

// buildOf is the build session a spec belongs to: the one built from it, or
// the one a revision is for. Undefined: not built, no revision.
export const buildOf = (s: Pick<S, "kind" | "builtBy" | "revisionOf">) =>
  isSpec(s) ? s.builtBy || s.revisionOf || undefined : undefined;

// specReady: approved and waiting to be built. A revision never is: its plan
// goes to its build by itself, and one sent stays built once that build is
// deleted (revisionOf gone).
export const specReady = (
  s: Pick<
    S,
    "kind" | "specApprovedAt" | "builtBy" | "revisionOf" | "revisionSentAt"
  >,
) => isSpec(s) && !!s.specApprovedAt && !specFrozen(s) && !s.revisionOf;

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
const openRevisionOf = (buildId: string, sessions: readonly S[]) =>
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
// does (docs/lifecycles.md, "Lifecycles"): a build, its spec and its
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
  const { t: ts } = useTranslation("sidebar");
  return useCallback(
    (s, superseded = false) => {
      // The sidebar's rows are narrow, so is its middot's gap (i18n/middot.ts).
      const sep = lead ? ts("liveSeparator") : t("specSeparator");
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
        : `${t("specVersion", { n: v })}${sep}${state}`;
    },
    [t, ts, lead],
  );
}
