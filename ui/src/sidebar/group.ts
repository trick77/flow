import type {
  CourseUnit,
  Project,
  SessionSummary,
  SidebarGrouping,
} from "../api/types.gen";
import {
  deployOffered,
  now,
  offState,
  refused,
  type Now,
} from "../course/model";
import { buildOf, isSpec, specFrozen, specLinks } from "../shell/specs";
import { shownStatus, type RowState, type Shown } from "./status";

export type SectionId = "needs" | "working" | "done" | "idle";

// SECTION_ORDER is the sections by urgency: the most urgent of a row's
// sessions places it (rowSection).
const SECTION_ORDER: readonly SectionId[] = [
  "needs",
  "working",
  "done",
  "idle",
];

// SHOWN_ORDER is the sections top to bottom: Working last, folded until the
// owner opens it (but for the row being read); a working session needs
// nothing from the owner.
export const SHOWN_ORDER: readonly SectionId[] = [
  "needs",
  "done",
  "idle",
  "working",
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

// byCreation: oldest first, the id breaking ties.
const byCreation = (a: SessionSummary, b: SessionSummary) =>
  Date.parse(a.createdAt) - Date.parse(b.createdAt) || a.id.localeCompare(b.id);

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
const isPinned = (s: Pick<SessionSummary, "pinned">) => s.pinned === true;

// hostOf is the id of the main row a session stands under: a started
// session's parent, a spec's build (the one built from it or the one a
// revision is for) while that is listed; undefined for a main row. The build
// being no child is a guard only: the server makes a build from a spec as the
// owner's session, without a parent, so groups never nest.
function hostOf(
  s: SessionSummary,
  byId: ReadonlyMap<string, SessionSummary>,
): string | undefined {
  if (isChild(s)) return s.parentId;
  const build = byId.get(buildOf(s) ?? "");
  return build && !isChild(build) ? build.id : undefined;
}

// Row is a main session with its children: a build's specs first, then the
// sessions it started.
export interface Row {
  session: SessionSummary;
  children: SessionSummary[];
  // superseded: the main session is a spec on its own row (its build not
  // listed) that a revision sent later replaced (specLinks).
  superseded?: boolean;
}

// subagentUnits are the units a session ran as subagents, as its course counts
// them: no sessions, so no children. A unit run as a started session is a
// child already.
export const subagentUnits = (
  s: Pick<SessionSummary, "course">,
): CourseUnit[] => (s.course?.units ?? []).filter((u) => !u.session);

// Line is one line under a main row.
export type Line =
  | { kind: "session"; session: SessionSummary }
  | { kind: "unit"; unit: CourseUnit };

const startOf = (l: Line) =>
  Date.parse(l.kind === "unit" ? l.unit.at : l.session.createdAt);

// startedLines are the lines under a row after its specs: the sessions it
// started and the units it ran as subagents, in one list, oldest first by
// when each started.
export function startedLines(row: Row): Line[] {
  const lines: Line[] = [
    ...row.children
      .filter((c) => !isSpec(c))
      .map((session): Line => ({ kind: "session", session })),
    ...subagentUnits(row.session).map((unit): Line => ({ kind: "unit", unit })),
  ];
  // The sort is stable: lines that started together keep this order.
  return lines.sort((a, b) => startOf(a) - startOf(b));
}

// hasLines: the row has something to unfold.
export const hasLines = (row: Row) =>
  row.children.length > 0 || subagentUnits(row.session).length > 0;

// nest makes a row of every main session, in the input's order, its children
// (a build's specs, then the sessions it started) oldest first (not by
// activity: their lines must not jump, and a new one comes in below). A
// started session whose parent is not a row here is shown nowhere; a spec
// whose build is not listed is a row.
export function nest(sessions: readonly SessionSummary[]): Row[] {
  const all = new Map(sessions.map((s) => [s.id, s]));
  const rows: Row[] = sessions
    .filter((s) => hostOf(s, all) === undefined)
    .map((session) => ({
      session,
      children: [],
      superseded: isSpec(session) && specLinks(session, sessions).superseded,
    }));
  const byId = new Map(rows.map((r) => [r.session.id, r]));
  for (const s of sessions) {
    const host = hostOf(s, all);
    if (host !== undefined) byId.get(host)?.children.push(s);
  }
  for (const r of rows) {
    r.children.sort(
      (a, b) => Number(isChild(a)) - Number(isChild(b)) || byCreation(a, b),
    );
  }
  return rows;
}

// ownSection is where a session stands by itself: a built spec rests, the
// owner talks to its build.
const ownSection = (s: SessionSummary): SectionId =>
  specFrozen(s) ? "idle" : sectionOf(s);

// childBusy: a child waits for the owner or works; a built spec, a sent
// revision and an ended session rest whatever their status says.
export const childBusy = (c: SessionSummary) =>
  isBusy(c) && !specFrozen(c) && !c.endedAt;

// endedSpec is a row's newest open revision whose end (done, failed) the
// owner has not seen: the build's row tells of it, the revision stopped. One
// done and approved is being delivered to its build, frozen once sent.
export function endedSpec(row: Row): SessionSummary | undefined {
  return row.children
    .filter(
      (c) =>
        isSpec(c) &&
        !specFrozen(c) &&
        sectionOf(c) === "done" &&
        !(c.status === "done" && c.specApprovedAt),
    )
    .sort(byCreation)[0];
}

// rowSection is the main session's section, raised by a child that waits for
// the owner or works; how a child ended counts for nothing, but an open
// revision's unseen end. What waits on the owner (waitOn) stands in Needs
// you, whether a status carries it or not: a quiet limit must never hide it.
export function rowSection(row: Row): SectionId {
  if (waitOn(row) !== undefined) return "needs";
  let best = SECTION_ORDER.indexOf(ownSection(row.session));
  for (const c of row.children) {
    if (!childBusy(c)) continue;
    best = Math.min(best, SECTION_ORDER.indexOf(sectionOf(c)));
  }
  if (endedSpec(row)) best = Math.min(best, SECTION_ORDER.indexOf("done"));
  return SECTION_ORDER[best];
}

// busyChild is a row's most urgent running child (one that waits for the
// owner before one that works, then the newest) and how many others run.
export function busyChild(
  row: Row,
): { child: SessionSummary; more: number } | undefined {
  const busy = row.children.filter(childBusy).sort(byCreation).reverse();
  if (busy.length === 0) return undefined;
  const child = busy.find((c) => sectionOf(c) === "needs") ?? busy[0];
  return { child, more: busy.length - 1 };
}

// steeredNow is where a main row's steered course stands (now), read from
// the session's status as the row shows it and the sessions it started, as
// the session's view reads it. Undefined without one: a course that ships is
// not steered, an approved spec waits only for what builds it (Ready), a
// built one rests (now; its build's row speaks).
export function steeredNow(row: Row): Now | undefined {
  const s = row.session;
  if (!s.course || s.course.ship) return undefined;
  if (isSpec(s) && s.specApprovedAt) return undefined;
  return now(
    {
      status: shownStatus(s),
      turnStartedAt: s.turnStartedAt,
      lastActivityAt: s.lastActivityAt,
      course: s.course,
      kind: s.kind,
      builtBy: s.builtBy,
      revisionSentAt: s.revisionSentAt,
      asksOwner: s.asksOwner,
      openPulls: s.openPulls,
      overtaken: s.overtaken,
    },
    row.children.filter(isChild),
  );
}

// restsOnAsk: the session rests on a reply that asks the owner in plain text
// (asksOwner), which its status does not say. Its own background tasks go
// first, and a spec past its approval waits on the choice of its build alone.
const restsOnAsk = (s: SessionSummary): boolean =>
  s.asksOwner === true &&
  shownStatus(s) === "done" &&
  !(isSpec(s) && (s.specApprovedAt || specFrozen(s)));

// revisionAsks: an open revision under the row rests on such a reply. It
// raises its build as one that waits by its status does (childBusy).
const revisionAsks = (row: Row) =>
  row.children.some((c) => isSpec(c) && restsOnAsk(c));

// Evidence is what shows that a row waits on the owner: a request on a card
// (approval, question, plan; its own or a child's), a reply that ends with a
// question, a merge Flow refused, a pull request open on GitHub, a release
// whose run failed.
export type Evidence = "card" | "reply" | "refused" | "pull" | "release";

const COURSE_EVIDENCE: Partial<Record<Now["why"], Evidence>> = {
  refused: "refused",
  pull: "pull",
  failed: "release",
  asked: "reply",
};

// waitOn is the evidence that the row waits on the owner; undefined: it does
// not, and a step still open or an unknown is no evidence. The one place that
// decides it: section, status, counters read it. A card keeps its word over
// all else. For the rest work that still runs goes first: a turn and
// background tasks before a refused merge too, a child and a release in CI
// only after it. A failed turn says failed.
export function waitOn(row: Row): Evidence | undefined {
  const s = row.session;
  const busy = row.children.filter(childBusy);
  if (ownSection(s) === "needs" || busy.some((c) => sectionOf(c) === "needs"))
    return "card";
  if (revisionAsks(row)) return "reply";
  const own = shownStatus(s);
  if (own !== "idle" && own !== "done") return undefined;
  const c = s.course;
  if (c && !c.ship) {
    const n = steeredNow(row);
    const on = n?.mode === "you" ? COURSE_EVIDENCE[n.why] : undefined;
    // now() knows the sessions it started, not a revision of its spec at work.
    return on !== "refused" && busy.some(isSpec) ? undefined : on;
  }
  // No course, or one that only ships: nothing steers it, now() reads none.
  if (c && refused(c, s.overtaken)) return "refused";
  if (busy.length > 0) return undefined;
  if (
    !s.overtaken?.release &&
    c?.steps.some((x) => x.id === "release" && x.state === "failed")
  )
    return "release";
  if (s.openPulls?.length) return "pull";
  return restsOnAsk(s) ? "reply" : undefined;
}

// waitsSince is when a row that waits (waitOn) began to: the last activity of
// the session that asks, which is the nearest Flow has; a refused merge has
// its own time.
export function waitsSince(row: Row): string {
  const s = row.session;
  const on = waitOn(row);
  if (on === "refused") {
    const at = s.course?.steps.find(
      (x) => x.id === "merge" && x.state === "refused",
    )?.at;
    if (at) return at;
  }
  if (on === "card" && ownSection(s) !== "needs")
    return busyChild(row)?.child.lastActivityAt ?? s.lastActivityAt;
  if (on === "reply" && !restsOnAsk(s))
    return (
      row.children.find((c) => isSpec(c) && restsOnAsk(c))?.lastActivityAt ??
      s.lastActivityAt
    );
  return s.lastActivityAt;
}

// shipped: the row's work is out and nothing of it is left for the owner:
// merged, released and deployed as far as its course has those steps, seen,
// resting, no question open, no deploy on offer. Leaving it then sets it
// aside (useAutoDone). A fix made after the merge without a new cycle leaves
// the steps done: a red gate or commits not pushed say so (pushed ones do
// not, a rebase merge leaves them ahead of the base). A row stays that the
// owner wants in sight: pinned, or taken back and idle since.
export function shipped(row: Row): boolean {
  const s = row.session;
  const c = s.course;
  if (!c || isSpec(s) || isPinned(s) || isSettled(s)) return false;
  const own = shownStatus(s);
  if (own !== "idle" && own !== "done") return false;
  if (s.unseen || s.scheduled || (s.queued ?? 0) > 0) return false;
  if (waitOn(row) !== undefined || row.children.some(childBusy)) return false;
  // A revision of its spec not sent yet is still talked about.
  if (row.children.some((k) => isSpec(k) && !specFrozen(k))) return false;
  if (s.reopenedAt && Date.parse(s.reopenedAt) >= Date.parse(s.lastActivityAt))
    return false;
  if (c.work?.some((w) => w.gateFailed || (w.ahead > 0 && !w.pushed)))
    return false;
  if (c.deploy && c.deploy.state !== "done") return false;
  if (deployOffered(c, s.overtaken)) return false;
  return (
    c.steps.some((x) => x.id === "merge" && x.state === "done") &&
    c.steps.every(
      (x) =>
        !(x.id === "merge" || x.id === "release" || x.id === "deploy") ||
        x.state === "done" ||
        offState(x.state),
    )
  );
}

// rowStatus is the status a main row shows: its own, unless a child's is more
// urgent. Open, a working child says so on its own line; one that waits for
// the owner shows on the main row all the same: the main session asks. A
// folded row with nothing more to say (shownEnded) shows how an open revision
// ended. A wait no status carries (waitOn) says so above all of it but a
// card's own status.
export function rowStatus(row: Row, open = false): RowState {
  const on = waitOn(row);
  if (on !== undefined && on !== "card") return "waits";
  const own = shownStatus(row.session);
  const busy = busyChild(row)?.child;
  if (busy === undefined) {
    const ended = shownEnded(row, open);
    return ended ? shownStatus(ended) : own;
  }
  const mine = sectionOf(row.session);
  if (mine === "needs") return own;
  if (sectionOf(busy) === "needs") return busy.status;
  return open || mine === "working" ? own : shownStatus(busy);
}

// shownEnded is the ended revision (endedSpec) whose status the folded main
// row shows (open, the revision's own line shows it): no child busy, and the
// main session's own says no more than idle or a seen done; a failed revision
// also outranks the main session's own done. Its own failed keeps its word.
export function shownEnded(row: Row, open = false): SessionSummary | undefined {
  if (open || busyChild(row) !== undefined) return undefined;
  const ended = endedSpec(row);
  if (ended === undefined) return undefined;
  const own = shownStatus(row.session);
  if (own === "idle") return ended;
  if (own !== "done") return undefined;
  const seen = sectionOf(row.session) === "idle";
  return seen || shownStatus(ended) === "failed" ? ended : undefined;
}

// rowShelved: the row stands on the Done shelf, its main session settled and
// no child waiting or working, no open revision asking or its end unseen.
const rowShelved = (row: Row) =>
  isSettled(row.session) &&
  !row.children.some(childBusy) &&
  !revisionAsks(row) &&
  endedSpec(row) === undefined;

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
// rowSection, settled rows apart. A pinned row that waits for the owner
// stands in Needs you like any other, and goes back to Pinned after: one
// place says what waits.
export function layoutByStatus(
  sessions: readonly SessionSummary[],
): StatusLayout {
  const { pinned, open, settled } = splitRows(sessions);
  const asks = (r: Row) => rowSection(r) === "needs";
  const sections: Record<SectionId, Row[]> = {
    needs: pinned.filter(asks),
    working: [],
    done: [],
    idle: [],
  };
  for (const r of open) sections[rowSection(r)].push(r);
  for (const id of SECTION_ORDER) sections[id].sort(byRowActivity);
  return { pinned: pinned.filter((r) => !asks(r)), sections, settled };
}

// Hold is where the selected row stood when the owner picked it: its section
// and its index there. While it stays selected it keeps that place, whatever
// its status and activity do; its dot and word stay live. The row the owner
// works in must not move under the hand: sending would drop it into Working,
// last and folded. Only the owner moves it (pin, shelf, another pick), but for
// one held in Working or Needs you: it leaves once it works or waits no more
// (useHold).
export interface Hold {
  rowId: string;
  section: SectionId;
  index: number;
  // above: the rows above it then. One that leaves the list takes its line
  // with it, or the held row would swap places with the one below.
  above: readonly string[];
  // answered: it left Needs you without working since (useHold).
  answered?: boolean;
  // settling: it left Working and has not worked since (useHold).
  settling?: boolean;
}

const idsTo = (list: readonly Row[], index: number) =>
  list.slice(0, index).map((r) => r.session.id);

// heldIndex is the hold's index in list as it is now: less the rows above it
// that left.
function heldIndex(list: readonly Row[], hold: Hold): number {
  const left = hold.above.filter(
    (id) => !list.some((r) => r.session.id === id),
  ).length;
  return Math.max(0, hold.index - left);
}

// placeInStatus is a row's place by status; undefined when it is pinned (and
// does not wait), on the shelf or not listed (no hold there).
export function placeInStatus(
  layout: StatusLayout,
  rowId: string,
): Hold | undefined {
  for (const section of SECTION_ORDER) {
    const list = layout.sections[section];
    const index = list.findIndex((r) => r.session.id === rowId);
    if (index >= 0) return { rowId, section, index, above: idsTo(list, index) };
  }
  return undefined;
}

// moveTo puts the row with id at index in list (clamped), taken out of where
// it is; the list unchanged without it.
function moveTo(list: Row[], row: Row, index: number): Row[] {
  const rest = list.filter((r) => r !== row);
  rest.splice(Math.min(index, rest.length), 0, row);
  return rest;
}

// holdInStatus puts the held row back at its place; nothing changes while it
// is pinned, on the shelf or not listed, nor while it needs the owner: then
// it must stand in Needs you, counted there (and in the title's badge).
export function holdInStatus(
  layout: StatusLayout,
  hold: Hold | undefined,
): StatusLayout {
  if (hold === undefined) return layout;
  const now = placeInStatus(layout, hold.rowId);
  if (now === undefined || now.section === "needs") return layout;
  const index = heldIndex(layout.sections[hold.section], hold);
  if (now.section === hold.section && now.index === index) return layout;
  const row = layout.sections[now.section][now.index];
  const sections = { ...layout.sections };
  sections[now.section] = sections[now.section].filter((r) => r !== row);
  sections[hold.section] = moveTo(sections[hold.section], row, index);
  return { ...layout, sections };
}

// orderRows is the sidebar's top-to-bottom order by status (also the rail's):
// pinned rows first, then the sections; the shelf is left out. hold keeps the
// selected row where it stood.
export function orderRows(
  sessions: readonly SessionSummary[],
  hold?: Hold,
): Row[] {
  const { pinned, sections } = holdInStatus(layoutByStatus(sessions), hold);
  return [...pinned, ...SHOWN_ORDER.flatMap((id) => sections[id])];
}

// orderSessions is orderRows' main sessions: the default selection's order.
export function orderSessions(
  sessions: readonly SessionSummary[],
): SessionSummary[] {
  return orderRows(sessions).map((r) => r.session);
}

interface ProjectRows {
  // The project's id; null for sessions of projects the list does not hold
  // (not loaded, or failed to load): they must not vanish.
  projectId: string | null;
  project?: Project;
  sessions: Row[];
  // The project's main sessions not on the shelf, pinned ones included: a
  // project with none is not shown; one whose open sessions are all pinned is.
  open: number;
}

interface ProjectLayout {
  pinned: Row[];
  projects: ProjectRows[];
  settled: Row[];
}

// layoutByProject is the "By project" layout: pinned rows, one section per
// project (an empty one too), the rows of unknown projects last and only when
// they have open sessions, settled rows apart. Projects lead with the one the
// owner last started a main session in, shelved or not: only the owner moves
// a section, never an agent's work, a schedule's run or the shelf, so the list
// stays calm while sessions run. Projects without such a session follow in
// the list's order.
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
  const started = new Map<ProjectRows, number>();
  for (const s of sessions) {
    if (isChild(s) || s.scheduleId) continue;
    const sec = of(s.projectId);
    const at = Date.parse(s.createdAt);
    if (!Number.isNaN(at) && at > (started.get(sec) ?? -Infinity)) {
      started.set(sec, at);
    }
  }
  const byStart = [...known.values()]
    .map((sec, i) => ({ sec, i, at: started.get(sec) ?? -Infinity }))
    .sort((a, b) => b.at - a.at || a.i - b.i)
    .map((x) => x.sec);
  const out = [...byStart, other]
    .filter((sec) => sec.projectId !== null || sec.open > 0)
    .map((sec) => ({ ...sec, sessions: sec.sessions.sort(byRowActivity) }));
  return { pinned, projects: out, settled };
}

// placeInProject is a row's place by project: index among its project's rows,
// section its rowSection (whether it stands behind the working line);
// undefined when it is pinned, on the shelf or not listed.
export function placeInProject(
  layout: ProjectLayout,
  rowId: string,
): Hold | undefined {
  for (const p of layout.projects) {
    const index = p.sessions.findIndex((r) => r.session.id === rowId);
    if (index >= 0) {
      return {
        rowId,
        section: rowSection(p.sessions[index]),
        index,
        above: idsTo(p.sessions, index),
      };
    }
  }
  return undefined;
}

// holdInProject puts the held row back at its index among its project's
// rows (a row never changes project); whether it stands behind the working
// line is heldSection's.
export function holdInProject(
  layout: ProjectLayout,
  hold: Hold | undefined,
): ProjectLayout {
  if (hold === undefined) return layout;
  const projects = layout.projects.map((p) => {
    const row = p.sessions.find((r) => r.session.id === hold.rowId);
    return row === undefined
      ? p
      : {
          ...p,
          sessions: moveTo(p.sessions, row, heldIndex(p.sessions, hold)),
        };
  });
  return { ...layout, projects };
}

// heldSection is a row's section as the list places it: the held row's from
// its hold, unless it needs the owner (holdInStatus).
export function heldSection(row: Row, hold: Hold | undefined): SectionId {
  const own = rowSection(row);
  return hold !== undefined && row.session.id === hold.rowId && own !== "needs"
    ? hold.section
    : own;
}

const QUIET_LIMIT = 5;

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
