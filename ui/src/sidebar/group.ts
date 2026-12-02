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

// orderSessions is the sidebar's top-to-bottom order by status (also the
// rail's order and the default selection's): pinned sessions first, then the
// sections; settled sessions are left out, they must not be picked by
// default.
export function orderSessions(
  sessions: readonly SessionSummary[],
): SessionSummary[] {
  const open = sessions.filter((s) => !isSettled(s));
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

// nest makes a session a child only when its parent is in the same list
// (a parent elsewhere, settled or not loaded, must not hide it); rows keep
// the input's order, children by latest activity.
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

const byRowActivity = (a: Row, b: Row) => byActivity(a.session, b.session);

// splitRows separates settled sessions first and nests each part on its own:
// a child that needs the owner is never buried under a settled parent, and a
// settled child leaves its parent.
function splitRows(sessions: readonly SessionSummary[]): {
  pinned: Row[];
  open: Row[];
  settled: Row[];
} {
  const settled = nest(sessions.filter(isSettled)).sort(byRowActivity);
  const rest = nest(sessions.filter((s) => !isSettled(s)));
  return {
    pinned: rest.filter((r) => isPinned(r.session)).sort(byRowActivity),
    open: rest.filter((r) => !isPinned(r.session)),
    settled,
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
}

export interface ProjectLayout {
  pinned: Row[];
  projects: ProjectRows[];
  settled: Row[];
}

// layoutByProject is the "By project" layout: pinned rows, one section per
// project in the project list's order (an empty one too), the rows of
// unknown projects last and only when there are any, settled rows apart.
export function layoutByProject(
  sessions: readonly SessionSummary[],
  projects: readonly Project[],
): ProjectLayout {
  const { pinned, open, settled } = splitRows(sessions);
  const known = new Map<string, ProjectRows>(
    projects.map((p) => [p.id, { projectId: p.id, project: p, sessions: [] }]),
  );
  const other: ProjectRows = { projectId: null, sessions: [] };
  for (const r of open) {
    (known.get(r.session.projectId) ?? other).sessions.push(r);
  }
  const out = [...known.values(), other]
    .filter((sec) => sec.projectId !== null || sec.sessions.length > 0)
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

export interface ProjectSection {
  // The project's id; null for sessions of projects the list does not hold
  // (not loaded, or failed to load): they must not vanish.
  projectId: string | null;
  project?: Project;
  name?: string;
  sessions: SessionSummary[];
}

// groupByProject is the "By project" grouping: one section per project, one
// without sessions too (a new project must show before its first session),
// in the project list's order, sessions by latest activity; the sessions of
// unknown projects last, that section only when it holds any.
export function groupByProject(
  sessions: readonly SessionSummary[],
  projects: readonly Project[],
): ProjectSection[] {
  const known = new Map<string, ProjectSection>(
    projects.map((p) => [
      p.id,
      { projectId: p.id, project: p, name: p.name, sessions: [] },
    ]),
  );
  const other: ProjectSection = { projectId: null, sessions: [] };
  for (const s of sessions) (known.get(s.projectId) ?? other).sessions.push(s);
  return [...known.values(), other]
    .filter((sec) => sec.projectId !== null || sec.sessions.length > 0)
    .map((sec) => ({ ...sec, sessions: sec.sessions.sort(byActivity) }));
}

// lastUse is when each project was last worked in, in milliseconds: the
// later of its latest session activity and its sandbox's lastUsedAt (the
// server sets that on a sandbox start only, so it covers a project whose
// sessions are all archived). A project with neither is missing.
export function lastUse(
  sessions: readonly SessionSummary[],
  projects: readonly Project[],
): Map<string, number> {
  const out = new Map<string, number>();
  const note = (id: string, iso: string | undefined) => {
    const at = iso ? Date.parse(iso) : NaN;
    if (!Number.isNaN(at) && at > (out.get(id) ?? -Infinity)) out.set(id, at);
  };
  for (const s of sessions) note(s.projectId, s.lastActivityAt);
  for (const p of projects) note(p.id, p.sandbox.lastUsedAt);
  return out;
}

// isGrouping guards a stored or received value.
export function isGrouping(v: unknown): v is SidebarGrouping {
  return v === "status" || v === "project";
}
