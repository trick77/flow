import type {
  Project,
  SessionSummary,
  SidebarGrouping,
} from "../api/types.gen";

export type SectionId = "needs" | "working" | "done" | "idle";

export const SECTION_ORDER: readonly SectionId[] = [
  "needs",
  "working",
  "done",
  "idle",
];

// sectionOf follows docs/events.md: Needs you = approval, question, plan;
// Working = working, queued; Unseen (id done) = done, failed while unseen;
// Seen (id idle) = the rest (a done or failed session the owner has seen
// among them).
export function sectionOf(
  s: Pick<SessionSummary, "status" | "unseen">,
): SectionId {
  switch (s.status) {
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

export type Sections = Record<SectionId, SessionSummary[]>;

// byActivity: most recent activity first, the id breaking ties.
export const byActivity = (a: SessionSummary, b: SessionSummary) =>
  Date.parse(b.lastActivityAt) - Date.parse(a.lastActivityAt) ||
  a.id.localeCompare(b.id);

// groupSessions sorts sessions into the sections, most recent activity first.
export function groupSessions(sessions: readonly SessionSummary[]): Sections {
  const out: Sections = { needs: [], working: [], done: [], idle: [] };
  for (const s of sessions) out[sectionOf(s)].push(s);
  for (const id of SECTION_ORDER) out[id].sort(byActivity);
  return out;
}

export const isSettled = (s: Pick<SessionSummary, "settled">) =>
  s.settled === true;
export const isPinned = (s: Pick<SessionSummary, "pinned">) =>
  s.pinned === true;

// shelved tells which sessions stand on the Done shelf: a settled one, and
// a quiet child (sectionOf idle, not unseen, not pinned) of a settled one,
// though not settled itself.
export function shelved(
  sessions: readonly SessionSummary[],
): (s: SessionSummary) => boolean {
  const settled = new Set(sessions.filter(isSettled).map((s) => s.id));
  return (s) =>
    isSettled(s) ||
    (!isPinned(s) &&
      !s.unseen &&
      s.parentId !== undefined &&
      s.parentId !== s.id &&
      settled.has(s.parentId) &&
      sectionOf(s) === "idle");
}

// orderSessions is the sidebar's top-to-bottom order by status (also the
// rail's order and the default selection's): pinned sessions first, then the
// sections; shelved sessions are left out, they must not be picked by
// default.
export function orderSessions(
  sessions: readonly SessionSummary[],
): SessionSummary[] {
  const onShelf = shelved(sessions);
  const open = sessions.filter((s) => !onShelf(s));
  const pinned = open.filter(isPinned).sort(byActivity);
  const g = groupSessions(open.filter((s) => !isPinned(s)));
  return [...pinned, ...SECTION_ORDER.flatMap((id) => g[id])];
}

// Row is a session with the sessions it started, one level deep: a child's
// own children are rows of their own.
export interface Row {
  session: SessionSummary;
  children: SessionSummary[];
}

// nest makes a session a child only when its parent is in the same list: one
// whose parent is elsewhere (on the shelf, pinned, not loaded) is a row of
// its own. Which list a session is in is splitRows' rule. Rows keep the
// input's order, children by latest activity.
export function nest(sessions: readonly SessionSummary[]): Row[] {
  const ids = new Set(sessions.map((s) => s.id));
  const hasParent = (s: SessionSummary) =>
    s.parentId !== undefined && s.parentId !== s.id && ids.has(s.parentId);
  // Roots: no parent in the list. Only a root takes children (depth 1); a
  // child's own children are rows of their own.
  const roots = new Set(sessions.filter((s) => !hasParent(s)).map((s) => s.id));
  const children = new Map<string, SessionSummary[]>();
  const rows: Row[] = [];
  for (const s of sessions) {
    const p = s.parentId;
    if (p !== undefined && hasParent(s) && roots.has(p)) {
      const list = children.get(p);
      if (list) list.push(s);
      else children.set(p, [s]);
    } else {
      rows.push({ session: s, children: [] });
    }
  }
  for (const r of rows) {
    r.children = (children.get(r.session.id) ?? []).sort(byActivity);
  }
  return rows;
}

// rowSection is the most urgent section among a row's session and children.
export function rowSection(row: Row): SectionId {
  let best = SECTION_ORDER.indexOf(sectionOf(row.session));
  for (const c of row.children) {
    best = Math.min(best, SECTION_ORDER.indexOf(sectionOf(c)));
  }
  return SECTION_ORDER[best];
}

// countSessions counts the sessions in rows: each row's own and its
// children. Counts in the sidebar are sessions, not rows.
export function countSessions(rows: readonly Row[]): number {
  let n = 0;
  for (const r of rows) n += 1 + r.children.length;
  return n;
}

const byRowActivity = (a: Row, b: Row) => byActivity(a.session, b.session);

// splitRows takes shelved and pinned sessions out first and nests each part
// on its own, as orderSessions orders them: a child that needs the owner,
// works, is queued or is unseen is never buried under a settled parent and
// stays a row of its own; a quiet one follows the parent onto the shelf; a
// settled child of an open parent leaves it; a pinned child is a row of its
// own in Pinned.
function splitRows(sessions: readonly SessionSummary[]): {
  pinned: Row[];
  open: Row[];
  settled: Row[];
} {
  const onShelf = shelved(sessions);
  const open = sessions.filter((s) => !onShelf(s));
  return {
    pinned: nest(open.filter(isPinned)).sort(byRowActivity),
    open: nest(open.filter((s) => !isPinned(s))),
    settled: nest(sessions.filter(onShelf)).sort(byRowActivity),
  };
}

export interface StatusLayout {
  pinned: Row[];
  sections: Record<SectionId, Row[]>;
  settled: Row[];
}

// layoutByStatus is the "By status" layout: pinned rows, the sections by
// each row's most urgent session, settled rows apart.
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

export interface ProjectRows {
  // The project's id; null for sessions of projects the list does not hold
  // (not loaded, or failed to load): they must not vanish.
  projectId: string | null;
  project?: Project;
  sessions: Row[];
  // The project's sessions not on the shelf, pinned ones included: a project
  // with none is idle; one whose open sessions are all pinned is not.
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
  const onShelf = shelved(sessions);
  for (const s of sessions) if (!onShelf(s)) of(s.projectId).open++;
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
        r.children.some((c) => c.id === selectedId)));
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
