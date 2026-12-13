import type {
  Project,
  SessionSummary,
  SidebarGrouping,
} from "../api/types.gen";
import { shownStatus, type Shown } from "./status";

export type SectionId = "needs" | "working" | "done" | "idle";

export const SECTION_ORDER: readonly SectionId[] = [
  "needs",
  "working",
  "done",
  "idle",
];

// sectionOf follows docs/events.md: Needs you = approval, question, plan;
// Working = working, queued, or background tasks running (shownStatus);
// Unseen (id done) = done, failed while unseen; Seen (id idle) = the rest (a
// done or failed session the owner has seen among them).
export function sectionOf(
  s: Shown & Pick<SessionSummary, "unseen">,
): SectionId {
  switch (shownStatus(s)) {
    case "approval":
    case "question":
    case "plan":
      return "needs";
    case "working":
    case "queued":
      return "working";
    case "done":
    case "failed":
      return s.unseen ? "done" : "idle";
    default:
      return "idle";
  }
}

// byActivity: most recent activity first, the id breaking ties.
export const byActivity = (a: SessionSummary, b: SessionSummary) =>
  Date.parse(b.lastActivityAt) - Date.parse(a.lastActivityAt) ||
  a.id.localeCompare(b.id);

// byCreation: newest first, the id breaking ties.
const byCreation = (a: SessionSummary, b: SessionSummary) =>
  Date.parse(b.createdAt) - Date.parse(a.createdAt) || a.id.localeCompare(b.id);

// isChild: another session started it; any other is a main session. Pin,
// done, archive and status belong to the main session.
export const isChild = (s: Pick<SessionSummary, "parentId">) =>
  s.parentId !== undefined && s.parentId !== "";

// isBusy: it waits for the owner or works.
export const isBusy = (s: Shown & Pick<SessionSummary, "unseen">) => {
  const id = sectionOf(s);
  return id === "needs" || id === "working";
};

// turnOpen: its turn runs or waits for the owner; background tasks left by
// an ended turn do not count (no turn to interrupt).
export const turnOpen = (s: Pick<SessionSummary, "status" | "unseen">) =>
  isBusy({ status: s.status, unseen: s.unseen });

export const isSettled = (s: Pick<SessionSummary, "settled">) =>
  s.settled === true;
export const isPinned = (s: Pick<SessionSummary, "pinned">) =>
  s.pinned === true;

// isSpecBuild: a session the owner started from a spec session (specId).
// Unlike a started child it is a session of its own: its pin, done, archive
// and status are its own, and how it ended counts.
export const isSpecBuild = (s: Pick<SessionSummary, "parentId" | "specId">) =>
  !isChild(s) && !!s.specId;

// specHost is the spec session a build nests under: its spec while that is
// listed, not archived and a main session, and on the same side of the pin
// and the Done shelf, so nesting moves the build nowhere it would not stand
// by itself (a build pinned alone, or set aside apart from its spec, stays
// a row of its own).
function specHost(
  s: SessionSummary,
  byId: ReadonlyMap<string, SessionSummary>,
): SessionSummary | undefined {
  if (!isSpecBuild(s)) return undefined;
  const spec = byId.get(s.specId ?? "");
  if (!spec || spec.kind !== "spec" || spec.archivedAt || isChild(spec)) {
    return undefined;
  }
  if (isPinned(s) && !isPinned(spec)) return undefined;
  if (isSettled(s) !== isSettled(spec)) return undefined;
  return spec;
}

// Row is a main session with its children: the sessions it started, and for
// a spec session the builds started from it (specHost).
export interface Row {
  session: SessionSummary;
  children: SessionSummary[];
  // A spec session's row: the sessions each nested build started, by the
  // build's id. They have no row of their own to stand under but the build's
  // inside this one.
  started?: Map<string, SessionSummary[]>;
}

// buildRow is a nested build's own row inside its spec's: the build and the
// sessions it started.
export const buildRow = (row: Row, build: SessionSummary): Row => ({
  session: build,
  children: row.started?.get(build.id) ?? [],
});

// family is everything a row holds below its main session: its children and
// the sessions its nested builds started.
export const family = (row: Row): SessionSummary[] => [
  ...row.children,
  ...[...(row.started?.values() ?? [])].flat(),
];

// nest makes a row of every main session, in the input's order, its children
// newest first (not by activity: their lines must not jump). A child is never
// a row: one whose parent is not a row here, nor a build nested in one, is
// shown nowhere. A build nests under its spec (specHost), else it is a row.
export function nest(sessions: readonly SessionSummary[]): Row[] {
  const all = new Map(sessions.map((s) => [s.id, s]));
  const rows: Row[] = sessions
    .filter((s) => !isChild(s) && !specHost(s, all))
    .map((session) => ({ session, children: [] }));
  const byId = new Map(rows.map((r) => [r.session.id, r]));
  // The nested builds' started sessions, filled below: a child may come
  // before its build in the input.
  const nested = new Map<string, SessionSummary[]>();
  for (const s of sessions) {
    if (isChild(s)) continue;
    const host = specHost(s, all);
    const row = host && byId.get(host.id);
    if (!row) continue;
    row.children.push(s);
    const kids: SessionSummary[] = [];
    nested.set(s.id, kids);
    (row.started ??= new Map()).set(s.id, kids);
  }
  for (const s of sessions) {
    if (!isChild(s)) continue;
    const id = s.parentId ?? "";
    (byId.get(id)?.children ?? nested.get(id))?.push(s);
  }
  for (const r of rows) r.children.sort(byCreation);
  for (const kids of nested.values()) kids.sort(byCreation);
  return rows;
}

// rowSection is the main session's section, raised by a child that waits for
// the owner or works, a nested build's own children too; how a started child
// ended counts for nothing, how a build did does (an unseen done build raises
// its spec's row to Unseen).
export function rowSection(row: Row): SectionId {
  let best = SECTION_ORDER.indexOf(sectionOf(row.session));
  for (const c of family(row)) {
    if (!isBusy(c) && !isSpecBuild(c)) continue;
    best = Math.min(best, SECTION_ORDER.indexOf(sectionOf(c)));
  }
  return SECTION_ORDER[best];
}

// busyChild is a row's most urgent running child (one that waits for the
// owner before one that works, then the newest) and how many others run; a
// session a nested build started counts, so the folded spec row names it.
export function busyChild(
  row: Row,
): { child: SessionSummary; more: number } | undefined {
  const busy = family(row).filter(isBusy).sort(byCreation);
  if (busy.length === 0) return undefined;
  const child = busy.find((c) => sectionOf(c) === "needs") ?? busy[0];
  return { child, more: busy.length - 1 };
}

// rowStatus is the status a main row shows: its own, unless a child's is more
// urgent. Open, a working child says so on its own line; one that waits for
// the owner shows on the main row all the same: the main session asks.
export function rowStatus(row: Row, open = false): SessionSummary["status"] {
  const own = shownStatus(row.session);
  const busy = busyChild(row)?.child;
  if (busy === undefined) return own;
  const mine = sectionOf(row.session);
  if (mine === "needs") return own;
  if (sectionOf(busy) === "needs") return busy.status;
  return open || mine === "working" ? own : shownStatus(busy);
}

// rowShelved: the row stands on the Done shelf, its main session settled and
// no child waiting or working.
const rowShelved = (row: Row) =>
  isSettled(row.session) && !family(row).some(isBusy);

// shelved tells which sessions stand on the Done shelf: the shelved rows'
// main sessions and their children.
export function shelved(
  sessions: readonly SessionSummary[],
): (s: SessionSummary) => boolean {
  const ids = new Set(
    nest(sessions)
      .filter(rowShelved)
      .flatMap((r) => [r.session.id, ...r.children.map((c) => c.id)]),
  );
  return (s) => ids.has(s.id) || (isChild(s) && ids.has(s.parentId ?? ""));
}

const byRowActivity = (a: Row, b: Row) => byActivity(a.session, b.session);

// splitRows parts the rows as their main sessions are: the shelf, pinned, the
// rest.
function splitRows(sessions: readonly SessionSummary[]): {
  pinned: Row[];
  open: Row[];
  settled: Row[];
} {
  const rows = nest(sessions);
  const open = rows.filter((r) => !rowShelved(r));
  return {
    pinned: open.filter((r) => isPinned(r.session)).sort(byRowActivity),
    open: open.filter((r) => !isPinned(r.session)),
    settled: rows.filter(rowShelved).sort(byRowActivity),
  };
}

export interface StatusLayout {
  pinned: Row[];
  sections: Record<SectionId, Row[]>;
  settled: Row[];
}

// layoutByStatus is the "By status" layout: pinned rows, the sections by
// rowSection, settled rows apart.
export function layoutByStatus(
  sessions: readonly SessionSummary[],
): StatusLayout {
  const { pinned, open, settled } = splitRows(sessions);
  const sections: Record<SectionId, Row[]> = {
    needs: [],
    working: [],
    done: [],
    idle: [],
  };
  for (const r of open) sections[rowSection(r)].push(r);
  for (const id of SECTION_ORDER) sections[id].sort(byRowActivity);
  return { pinned, sections, settled };
}

// orderRows is the sidebar's top-to-bottom order by status (also the rail's):
// pinned rows first, then the sections; the shelf is left out.
export function orderRows(sessions: readonly SessionSummary[]): Row[] {
  const { pinned, sections } = layoutByStatus(sessions);
  return [...pinned, ...SECTION_ORDER.flatMap((id) => sections[id])];
}

// orderSessions is orderRows' main sessions: the default selection's order.
export function orderSessions(
  sessions: readonly SessionSummary[],
): SessionSummary[] {
  return orderRows(sessions).map((r) => r.session);
}

export interface ProjectRows {
  // The project's id; null for sessions of projects the list does not hold
  // (not loaded, or failed to load): they must not vanish.
  projectId: string | null;
  project?: Project;
  sessions: Row[];
  // The project's main sessions not on the shelf, pinned ones included: a
  // project with none is idle; one whose open sessions are all pinned is not.
  open: number;
}

export interface ProjectLayout {
  pinned: Row[];
  projects: ProjectRows[];
  settled: Row[];
}

// layoutByProject is the "By project" layout: pinned rows, one section per
// project in the project list's order (an empty one too), the rows of
// unknown projects last and only when they have open sessions, settled rows
// apart.
export function layoutByProject(
  sessions: readonly SessionSummary[],
  projects: readonly Project[],
): ProjectLayout {
  const { pinned, open, settled } = splitRows(sessions);
  const known = new Map<string, ProjectRows>(
    projects.map((p) => [
      p.id,
      { projectId: p.id, project: p, sessions: [], open: 0 },
    ]),
  );
  const other: ProjectRows = { projectId: null, sessions: [], open: 0 };
  const of = (projectId: string) => known.get(projectId) ?? other;
  for (const r of [...pinned, ...open]) of(r.session.projectId).open++;
  for (const r of open) of(r.session.projectId).sessions.push(r);
  const out = [...known.values(), other]
    .filter((sec) => sec.projectId !== null || sec.open > 0)
    .map((sec) => ({ ...sec, sessions: sec.sessions.sort(byRowActivity) }));
  return { pinned, projects: out, settled };
}

export const QUIET_LIMIT = 5;

// cutRows keeps a long list short: loud rows (not seen-idle, or holding the
// selected session) always show, quiet ones fill what the limit leaves, in
// order; the rest is counted as hidden.
export function cutRows(
  rows: readonly Row[],
  selectedId: string | undefined,
  limit = QUIET_LIMIT,
): { shown: Row[]; hidden: number } {
  const loud = (r: Row) =>
    rowSection(r) !== "idle" ||
    (selectedId !== undefined &&
      (r.session.id === selectedId ||
        family(r).some((c) => c.id === selectedId)));
  let room = Math.max(0, limit - rows.filter(loud).length);
  const shown: Row[] = [];
  for (const r of rows) {
    if (loud(r)) shown.push(r);
    else if (room > 0) {
      shown.push(r);
      room--;
    }
  }
  return { shown, hidden: rows.length - shown.length };
}

// lastUse is when each project was last worked in, in milliseconds: its
// latest session activity. The one sandbox's lastUsedAt says nothing about a
// project. A project without sessions is missing.
export function lastUse(
  sessions: readonly SessionSummary[],
): Map<string, number> {
  const out = new Map<string, number>();
  for (const s of sessions) {
    const at = s.lastActivityAt ? Date.parse(s.lastActivityAt) : NaN;
    if (!Number.isNaN(at) && at > (out.get(s.projectId) ?? -Infinity)) {
      out.set(s.projectId, at);
    }
  }
  return out;
}

// byLastUse orders projects most recently used first: their latest session
// activity (lastUse), else their creation (no session left: all archived,
// or none yet); the list's order breaks ties.
export function byLastUse(
  projects: readonly Project[],
  used: ReadonlyMap<string, number>,
): Project[] {
  const at = (p: Project) => {
    const u = used.get(p.id);
    if (u !== undefined) return u;
    const c = Date.parse(p.createdAt);
    return Number.isNaN(c) ? -Infinity : c;
  };
  return projects
    .map((p, i) => ({ p, i, at: at(p) }))
    .sort((a, b) => b.at - a.at || a.i - b.i)
    .map((x) => x.p);
}

// isGrouping guards a stored or received value.
export function isGrouping(v: unknown): v is SidebarGrouping {
  return v === "status" || v === "project";
}
