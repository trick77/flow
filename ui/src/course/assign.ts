import type {
  Course,
  CourseEarlier,
  CourseSpan,
  CourseStep,
} from "../api/types.gen";
import type { ActivityRow, FoldItem, TimelineItem } from "../timeline/fold";
import { current, offState, spanKey, stepKey } from "./model";

// A station's items split in two: talk is what the owner reads (their
// messages, the agent's texts, the cards that ask them), work is the rest
// (tool groups, files, todos, notices, previews, started sessions).
export interface Parted {
  talk: TimelineItem[];
  work: TimelineItem[];
}

// One pass of a station: its span and the items that belong to it.
export interface Pass extends Parted {
  span: CourseSpan;
  items: TimelineItem[];
}

// A station of the course with the spans it began and the timeline items that
// belong to it, in timeline order, and the same items by pass (one per span).
export interface Station extends Parted {
  step: CourseStep;
  spans: CourseSpan[];
  items: TimelineItem[];
  passes: Pass[];
}

export interface Assigned {
  // What came before the cycle: before the seq the newest earlier cycle
  // ended at; without one, before the owner's message that led into it;
  // nothing in the first cycle.
  earlier: TimelineItem[];
  // Every step the course lists, in its order, with or without items.
  stations: Station[];
}

// talks: the item is part of the conversation, not of the work.
export function talks(item: TimelineItem): boolean {
  switch (item.type) {
    case "user":
    case "text":
    case "question":
    case "permission":
    case "plan":
      return true;
    default:
      return false;
  }
}

function part(items: readonly TimelineItem[]): Parted {
  const talk: TimelineItem[] = [];
  const work: TimelineItem[] = [];
  for (const it of items) (talks(it) ? talk : work).push(it);
  return { talk, work };
}

// parted fills each station's and pass's talk and work from its items.
function parted(stations: Station[]): Station[] {
  for (const st of stations) {
    Object.assign(st, part(st.items));
    for (const p of st.passes) Object.assign(p, part(p.items));
  }
  return stations;
}

// Cycle is the newest earlier cycle as stations: its items filed by its own
// spans, and what lies before them (an older cycle's, or all of them when
// the entry kept no steps or spans).
export interface Cycle {
  before: TimelineItem[];
  stations: Station[];
}

// cycleOf files the items of earlier cycles (assign's earlier) into the
// newest one's stations, as assign files the current cycle's.
export function cycleOf(
  items: readonly TimelineItem[],
  entry: CourseEarlier | undefined,
  pieces: Pieces = new Map(),
): Cycle {
  if (!entry?.steps?.length || !entry.spans?.length) {
    pieces.clear();
    return { before: [...items], stations: [] };
  }
  const a = assign(items, { steps: entry.steps, spans: entry.spans }, pieces);
  return { before: a.earlier, stations: a.stations };
}

// Pieces holds the pieces of split work groups by key from one call to the
// next, so an unchanged piece stays the same object (the timeline's Item is
// memoized). One map per view; each call keeps only the pieces it handed out.
export type Pieces = Map<string, FoldItem>;

// same: two pieces show the same, row by row.
function same(a: FoldItem, b: FoldItem): boolean {
  const ka = Object.keys(a) as (keyof FoldItem)[];
  if (ka.length !== Object.keys(b).length) return false;
  for (const k of ka) {
    if (k === "rows") {
      if (
        a.rows.length !== b.rows.length ||
        a.rows.some((r, i) => r !== b.rows[i])
      )
        return false;
    } else if (a[k] !== b[k]) return false;
  }
  return true;
}

// defined drops the fields that are undefined, so two equal pieces have the
// same keys.
function defined(f: FoldItem): FoldItem {
  for (const k of Object.keys(f) as (keyof FoldItem)[])
    if (f[k] === undefined) delete f[k];
  return f;
}

// piecesOf splits a work group into pieces of its rows, each with its key:
// the turn's start stays on the first piece, its clock and outcome on the
// last; a piece's seq is its first row's (the first keeps the group's).
function piecesOf(
  item: FoldItem,
  parts: readonly { key: string; rows: ActivityRow[] }[],
): FoldItem[] {
  const {
    selfStarted,
    trigger,
    scheduledFor,
    key: _key,
    rows: _rows,
    seq: _seq,
    ...tail
  } = item;
  return parts.map(({ key, rows }, n) => {
    const seq = n === 0 ? item.seq : rows[0].seq;
    const start = n === 0 ? { selfStarted, trigger, scheduledFor } : {};
    return defined(
      n === parts.length - 1
        ? { ...tail, ...start, type: "fold", key, rows, seq }
        : {
            ...start,
            type: "fold",
            key,
            running: false,
            latest: false,
            rows,
            seq,
          },
    );
  });
}

// holds: the station can hold the session's items. The spec station stands
// for another session's work (the approved spec a build started from): the
// build's first message and what follows belong to the station after it.
function holds(st: Station): boolean {
  return st.step.id !== "spec";
}

// Thread is the log cut at a moment: what came before it, for the stations,
// and what came from then on, a plain thread below them.
export interface Thread {
  before: TimelineItem[];
  after: TimelineItem[];
}

// threadFrom cuts the log at since (a spec session's continue into building:
// its course stays as it was, the build goes on below it). The first owner
// message or tool row stamped at or after since opens the thread; an item
// without a time goes with the one before it, the log's order being time's.
// A work group whose rows cross the moment is split there as by assign's
// rule 2, the later piece keyed by the group's key and its first row's seq.
export function threadFrom(
  all: readonly TimelineItem[],
  since: string | undefined,
  pieces: Pieces = new Map(),
): Thread {
  const from = since === undefined ? NaN : Date.parse(since);
  if (Number.isNaN(from)) {
    pieces.clear();
    return { before: [...all], after: [] };
  }
  const late = (t: string | undefined) =>
    t !== undefined && Date.parse(t) >= from;
  const next: Pieces = new Map();
  const keep = (p: FoldItem): FoldItem => {
    const had = pieces.get(p.key);
    const out = had !== undefined && same(had, p) ? had : p;
    next.set(out.key, out);
    return out;
  };
  let cut = -1;
  let split: [FoldItem, FoldItem] | undefined;
  for (let i = 0; i < all.length && cut < 0; i++) {
    const it = all[i];
    if (it.type === "user" || it.type === "resumed") {
      if (late(it.ts)) cut = i;
    } else if (it.type === "fold") {
      // A turn started from then on is the thread's whole.
      const k = late(it.startedAt)
        ? 0
        : it.rows.findIndex((r) =>
            late((r as { startedAt?: string }).startedAt),
          );
      if (k === 0) cut = i;
      else if (k > 0) {
        cut = i;
        const [a, b] = piecesOf(it, [
          { key: it.key, rows: it.rows.slice(0, k) },
          {
            key: `${it.key}@${it.rows[k].seq ?? "thread"}`,
            rows: it.rows.slice(k),
          },
        ]).map(keep);
        split = [a, b];
      }
    }
  }
  pieces.clear();
  for (const [k, p] of next) pieces.set(k, p);
  if (cut < 0) return { before: [...all], after: [] };
  if (split)
    return {
      before: [...all.slice(0, cut), split[0]],
      after: [split[1], ...all.slice(cut + 1)],
    };
  return { before: all.slice(0, cut), after: all.slice(cut) };
}

// FIRST is the slot of what came before the first span in the first cycle:
// the first station's, in no pass.
const FIRST = -2;

// The ways back that open a new cycle: a new plan after an approval, from a
// step of units on. plan_check to plan stays in the cycle.
const newPlan = new Set<string>([
  "units",
  "code_review",
  "fixes",
  "gate",
  "merge",
  "release",
  "deploy",
]);

// firstCycle: the course has had no cycle before this one. One closed with a
// merge left an earlier entry, one closed without left a way back to plan.
export function firstCycle(course: Course): boolean {
  return (
    !course.earlier?.length &&
    !course.backs?.some((b) => b.to === "plan" && newPlan.has(b.from))
  );
}

// cutOf is where the current cycle begins in the log (rule 4): the seq the
// newest earlier cycle ended at, or the owner's message before it that
// opened the new one.
function cutOf(
  all: readonly TimelineItem[],
  earlier: readonly CourseEarlier[] | undefined,
): number | undefined {
  const entry = earlier?.[earlier.length - 1];
  if (!entry) return undefined;
  const cut = entry.seq;
  // Without its spans nothing tells the cycle's last talk from the next
  // one's first.
  if (!entry.spans?.length) return cut;
  // The message must come after every span of the earlier cycle and after
  // the cycle before it: one before belongs to them.
  const floor = Math.max(
    earlier?.[earlier.length - 2]?.seq ?? -Infinity,
    ...(entry.spans ?? []).map((sp) => sp.seq),
  );
  let u = -1;
  all.forEach((it, i) => {
    if (it.type === "user" && it.seq !== undefined && it.seq < cut) u = i;
  });
  const msg = all[u];
  if (msg?.seq === undefined || msg.seq <= floor) return cut;
  const from = msg.seq;
  // Work of a turn before the message that runs on past it: the cut stays.
  const old = all.some(
    (it, i) =>
      it.type === "fold" &&
      i < u &&
      it.rows.some((r) => r.seq !== undefined && r.seq >= from && r.seq < cut),
  );
  if (old) return cut;
  // Messages sent right before it open the cycle with it.
  let first = u;
  while (first > 0) {
    const prev = all[first - 1];
    if (prev.type !== "user" || prev.seq === undefined || prev.seq <= floor)
      break;
    first--;
  }
  return all[first].seq ?? from;
}

// standingFrom is rule 5's span: from the first item or row past the end
// of the last span, for the later station the course stands at that began
// none. Undefined when the course stands nowhere later, the last span runs,
// or nothing dated shows where its end falls in the log.
function standingFrom(
  items: readonly TimelineItem[],
  course: Course,
): CourseSpan | undefined {
  const spans = course.spans ?? [];
  const last = spans.reduce<CourseSpan | undefined>(
    (a, sp) => (a === undefined || sp.seq > a.seq ? sp : a),
    undefined,
  );
  if (last?.end === undefined) return undefined;
  const here = current(course);
  if (!here) return undefined;
  const key = stepKey(here);
  if (spans.some((sp) => spanKey(sp) === key)) return undefined;
  const ids = course.steps.map(stepKey);
  if (ids.indexOf(key) <= ids.indexOf(spanKey(last))) return undefined;
  const end = Date.parse(last.end);
  // Every place in the log from the last span on, with its time when known:
  // an owner message's, a tool row's start.
  const marks: { seq: number; t?: number }[] = [];
  const mark = (seq: number | undefined, t?: string) => {
    if (seq === undefined || seq < last.seq) return;
    const ms = t === undefined ? NaN : Date.parse(t);
    marks.push(Number.isNaN(ms) ? { seq } : { seq, t: ms });
  };
  for (const it of items) {
    if (it.type === "fold")
      for (const r of it.rows)
        mark(r.seq, (r as { startedAt?: string }).startedAt);
    else mark(it.seq, it.type === "user" ? it.ts : undefined);
  }
  marks.sort((a, b) => a.seq - b.seq);
  let k = -1;
  marks.forEach((m, i) => {
    if (m.t !== undefined && m.t <= end) k = i;
  });
  const next = k >= 0 ? marks.find((m) => m.seq > marks[k].seq) : undefined;
  return (
    next && {
      step: here.id,
      seq: next.seq,
      at: last.end,
      ...(here.repo !== undefined ? { repo: here.repo } : {}),
    }
  );
}

// leadsInto is rule 6: by item index, the slot of the span of the station
// the course stands at that the agent's text leads into: the texts right
// before one of its spans begins, after the tool work before it, with no
// tool work or owner message between (a card of files or a notice may be).
function leadsInto(
  items: readonly TimelineItem[],
  pos: readonly (number | undefined)[],
  spans: readonly CourseSpan[],
  course: Course,
): Map<number, number> {
  const lead = new Map<number, number>();
  const here = current(course);
  if (!here) return lead;
  const key = stepKey(here);
  spans.forEach((sp, slot) => {
    if (spanKey(sp) !== key) return;
    const found = items.findIndex(
      (it, i) =>
        (pos[i] ?? -Infinity) >= sp.seq ||
        (it.type === "fold" &&
          it.rows.some((r) => (r.seq ?? -Infinity) >= sp.seq)),
    );
    // Nothing from its beginning on: it began after the last item.
    const j = found < 0 ? items.length : found;
    // A group running into the beginning: work lies between.
    if (j < items.length && (pos[j] ?? -Infinity) < sp.seq) return;
    // Only after the work of the span before, within it: what follows the
    // owner's message there, with nothing done yet, answers it in place.
    const before = Math.max(
      -Infinity,
      ...spans.filter((p) => p.seq < sp.seq).map((p) => p.seq),
    );
    const texts: number[] = [];
    for (let i = j - 1; i >= 0; i--) {
      const it = items[i];
      if (it.type === "user") return;
      const inside =
        (pos[i] ?? -Infinity) >= before ||
        (it.type === "fold" &&
          it.rows.some((r) => (r.seq ?? -Infinity) >= before));
      if (!inside) return;
      if (it.type === "fold") {
        for (const k of texts) lead.set(k, slot);
        return;
      }
      if (it.type === "text") texts.push(i);
    }
  });
  return lead;
}

// assign sorts the timeline's items into the course's stations by where in
// the log each span began. A slot below is a span's index; -1 is earlier.
// 1. An item belongs to the span with the greatest seq at or before its own;
//    one without a seq goes where the item before it went.
// 2. A work group whose rows cross a span's beginning is split there; its
//    clock and outcome stay on the last piece.
// 3. An owner message sent once the span it falls into had ended (the
//    session stood between stations) leads: it and what follows it up to the
//    next span's beginning belong to that next span. One sent while its span
//    was open stays there with what follows (rule 1).
// 4. With earlier cycles, an item before the seq the newest one ended at is
//    earlier, and the first span claims every later one before it. In the
//    first cycle nothing is earlier: what came before the first span (the
//    owner's ask, the agent finding out what to plan) is the first
//    station's, without a pass. Else (a cycle closed without a merge left no
//    entry) the first span claims everything from the last owner message
//    before it; what came before that is earlier.
//    The owner's message that opened the new cycle, with what followed it up
//    to the cut, is the new cycle's: the cut moves back to it when no span
//    of the earlier cycle began after it and no work of a turn before it
//    runs on past it. A work group whose rows cross the cut is split there
//    as by rule 2.
// 5. Once the last span ended and the course stands at a later station that
//    began no span yet (the merge waiting on the owner), what came after
//    that end is that station's, without a pass.
// 6. The agent's texts between the tool work before a span of the station
//    the course stands at and its beginning lead into it ("the mock is up",
//    "here is the plan").
// Each station's items are grouped by pass: the span of that station their
// slot falls to. Without any span every item of the cycle is the first
// station's, with no pass.
// first: the course is in its first cycle (firstCycle); an earlier cycle's
// stations (cycleOf) never are.
export function assign(
  all: readonly TimelineItem[],
  course: Course,
  pieces: Pieces = new Map(),
  first = false,
): Assigned {
  // By key: with several repositories gate, merge and release come once per
  // repository, each with its own spans.
  const index = new Map(course.steps.map((s, i) => [stepKey(s), i]));
  const stations: Station[] = course.steps.map((step) => {
    const key = stepKey(step);
    const own = (course.spans ?? []).filter((sp) => spanKey(sp) === key);
    return {
      step,
      spans: own,
      items: [],
      talk: [],
      work: [],
      passes: own.map((span) => ({ span, items: [], talk: [], work: [] })),
    };
  });
  // Each item's place in the log, an item without a seq at the one before.
  const at: (number | undefined)[] = [];
  all.forEach((it, i) => at.push(it.seq ?? (i > 0 ? at[i - 1] : undefined)));
  const next: Pieces = new Map();
  const keep = (p: FoldItem): FoldItem => {
    const before = pieces.get(p.key);
    const out = before !== undefined && same(before, p) ? before : p;
    next.set(out.key, out);
    return out;
  };
  // Rule 4: the newest earlier cycle's end cuts the log. A work group whose
  // rows cross it is split there as at a span's beginning (rule 2): the later
  // piece, keyed by the cut, is the current cycle's. Its own splits key by
  // the group's key.
  const cut = cutOf(all, course.earlier);
  const cutFrom = new Map<TimelineItem, string>();
  const earlier: TimelineItem[] = [];
  const items: TimelineItem[] = [];
  const pos: (number | undefined)[] = [];
  all.forEach((it, i) => {
    if (cut === undefined || (at[i] ?? -Infinity) >= cut) {
      items.push(it);
      pos.push(at[i]);
      return;
    }
    const k =
      it.type === "fold"
        ? it.rows.findIndex((r) => r.seq !== undefined && r.seq >= cut)
        : -1;
    if (it.type !== "fold" || k <= 0) {
      earlier.push(it);
      return;
    }
    const [before, after] = piecesOf(it, [
      { key: it.key, rows: it.rows.slice(0, k) },
      { key: `${it.key}@${cut}`, rows: it.rows.slice(k) },
    ]).map(keep);
    earlier.push(before);
    items.push(after);
    pos.push(after.seq);
    cutFrom.set(after, it.key);
  });
  // Rule 5: a span without a pass for the station the course stands at.
  const spans = [...(course.spans ?? [])];
  const standing = standingFrom(items, course);
  if (standing) spans.push(standing);
  if (spans.length === 0) {
    // No station began yet: the whole conversation is the first one's, until
    // its span begins and rule 4 takes over.
    pieces.clear();
    const opening = stations.findIndex(holds);
    if (opening < 0) return { earlier: [...earlier, ...items], stations };
    stations[opening].items.push(...items);
    return { earlier, stations: parted(stations) };
  }
  // The station of each span and its pass there; a step the course no longer
  // lists keeps the span's items with the span before it.
  const home: number[] = [];
  const pass: number[] = [];
  const count = new Map<number, number>();
  spans.forEach((sp, k) => {
    const st = index.get(spanKey(sp));
    if (sp === standing && st !== undefined) {
      home.push(st);
      pass.push(-1);
      return;
    }
    if (st === undefined) {
      home.push(home[k - 1] ?? -1);
      pass.push(pass[k - 1] ?? -1);
      return;
    }
    const n = count.get(st) ?? 0;
    count.set(st, n + 1);
    home.push(st);
    pass.push(n);
  });
  const put = (slot: number, item: TimelineItem) => {
    if (slot === FIRST) {
      stations[opening].items.push(item);
      return;
    }
    const at = slot < 0 ? -1 : home[slot];
    if (at < 0) {
      earlier.push(item);
      return;
    }
    stations[at].items.push(item);
    if (pass[slot] >= 0) stations[at].passes[pass[slot]].items.push(item);
  };
  const spanAt = (s: number) => {
    let k = -1;
    while (k + 1 < spans.length && spans[k + 1].seq <= s) k++;
    return k;
  };

  // Rule 4. In the first cycle nothing is earlier: what lies before the
  // first span is the opening station's, without a pass (pre).
  // The station that holds it: the first one this round has before the
  // first span's, when it runs at all (it began a span, or the plan being
  // checked before it is proposed); else the first span's. A step without a
  // plan this round, or one still to come, holds nothing.
  const live = stations.findIndex((s) => holds(s) && !offState(s.step.state));
  const runs =
    live >= 0 &&
    (home[0] < 0 || live < home[0]) &&
    (stations[live].spans.length > 0 ||
      stations[live].step.state !== "pending" ||
      (stations[live].step.id === "plan" &&
        stations[home[0]]?.step.id === "plan_check"));
  const opening = runs ? live : home[0];
  // A plan before the first span was proposed in a cycle before this one (a
  // new plan after an approval, before any unit, leaves no other trace): the
  // first cycle's plan begins its own span.
  const firstSpan = Math.min(...spans.map((sp) => sp.seq));
  const replanned = items.some(
    (it, i) => it.type === "plan" && (pos[i] ?? -Infinity) < firstSpan,
  );
  const pre =
    cut === undefined && first && !replanned && opening >= 0 ? FIRST : -1;
  // Else from this index on, what lies before the first span is its.
  let from = cut === undefined ? Infinity : 0;
  if (cut === undefined && pre !== FIRST)
    items.forEach((it, i) => {
      if (it.type === "user" && (pos[i] ?? -Infinity) < spans[0].seq) from = i;
    });
  // Rule 3: an owner message between stations moves what follows it up to
  // this slot's beginning there.
  let lead = -1;
  const slotOf = (i: number, s: number) => {
    const k = spanAt(s);
    const own = k >= 0 ? k : i >= from ? 0 : pre;
    return lead >= 0 ? Math.max(own, lead) : own;
  };

  // Rule 6: the agent's texts right before the span of the station the
  // course stands at lead into it.
  const into = leadsInto(items, pos, spans, course);

  let last = -1;
  items.forEach((item, i) => {
    const prev = i > 0 ? last : i >= from ? 0 : pre;
    const led = into.get(i);
    if (led !== undefined) {
      last = led;
      put(last, item);
      return;
    }
    if (item.type === "user") {
      const s = pos[i];
      if (s === undefined) {
        last = prev;
      } else {
        const k = spanAt(s);
        const end = k >= 0 ? spans[k].end : undefined;
        const after = spans.findIndex((sp) => sp.seq > s);
        if (
          end !== undefined &&
          after >= 0 &&
          Date.parse(item.ts) >= Date.parse(end)
        )
          lead = after;
        last = slotOf(i, s);
      }
      put(last, item);
      return;
    }
    const own = item.seq !== undefined ? slotOf(i, item.seq) : prev;
    if (item.type !== "fold" || item.rows.length === 0) {
      last = own;
      put(last, item);
      return;
    }
    // Rule 2: runs of rows by slot, never back: a row spliced above a later
    // one stays in that one's piece.
    const runs: { slot: number; rows: ActivityRow[] }[] = [];
    let slot: number | undefined;
    for (const row of item.rows) {
      const mine = row.seq !== undefined ? slotOf(i, row.seq) : (slot ?? own);
      slot = slot === undefined ? mine : Math.max(slot, mine);
      const run = runs[runs.length - 1];
      if (run?.slot === slot) run.rows.push(row);
      else runs.push({ slot, rows: [row] });
    }
    if (runs.length === 1) {
      last = runs[0].slot;
      put(last, item);
      return;
    }
    // A later piece's key is its group's and the slot's span: the timeline
    // knows the running group's last piece by that prefix.
    const base = cutFrom.get(item) ?? item.key;
    const split = piecesOf(
      item,
      runs.map((run, n) => ({
        key: n === 0 ? item.key : `${base}@${spans[run.slot].seq}`,
        rows: run.rows,
      })),
    );
    runs.forEach((run, n) => put(run.slot, keep(split[n])));
    last = runs[runs.length - 1].slot;
  });
  pieces.clear();
  for (const [k, p] of next) pieces.set(k, p);
  return { earlier, stations: parted(stations) };
}
