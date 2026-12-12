import type {
  Course,
  CourseEarlier,
  CourseSpan,
  CourseStep,
} from "../api/types.gen";
import type { ActivityRow, FoldItem, TimelineItem } from "../timeline/fold";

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
  // ended at; without one, before the owner's message that led into it.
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
  const a = assign(
    items,
    { guard: false, steps: entry.steps, spans: entry.spans },
    pieces,
  );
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
//    earlier, and the first span claims every later one before it. Without,
//    the first span claims everything from the last owner message before
//    it; what came before that is earlier.
// Each station's items are grouped by pass: the span of that station their
// slot falls to. Without any span every item of the cycle is the first
// station's, with no pass.
export function assign(
  all: readonly TimelineItem[],
  course: Course,
  pieces: Pieces = new Map(),
): Assigned {
  const spans = course.spans ?? [];
  const index = new Map(course.steps.map((s, i) => [s.id, i]));
  const stations: Station[] = course.steps.map((step) => {
    const own = spans.filter((sp) => sp.step === step.id);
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
  // Rule 4: the newest earlier cycle's end cuts the log.
  const cut = course.earlier?.[course.earlier.length - 1]?.seq;
  const earlier: TimelineItem[] =
    cut === undefined ? [] : all.filter((_, i) => (at[i] ?? -Infinity) < cut);
  const items =
    cut === undefined ? all : all.filter((_, i) => (at[i] ?? -Infinity) >= cut);
  const pos =
    cut === undefined ? at : at.filter((s) => (s ?? -Infinity) >= cut);
  if (spans.length === 0) {
    // No station began yet: the whole conversation is the first one's, until
    // its span begins and rule 4 takes over.
    pieces.clear();
    if (stations.length === 0)
      return { earlier: [...earlier, ...items], stations };
    stations[0].items.push(...items);
    return { earlier, stations: parted(stations) };
  }
  // The station of each span and its pass there; a step the course no longer
  // lists keeps the span's items with the span before it.
  const home: number[] = [];
  const pass: number[] = [];
  const count = new Map<number, number>();
  spans.forEach((sp, k) => {
    const st = index.get(sp.step);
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
    const at = slot < 0 ? -1 : home[slot];
    if (at < 0) {
      earlier.push(item);
      return;
    }
    stations[at].items.push(item);
    stations[at].passes[pass[slot]].items.push(item);
  };
  const spanAt = (s: number) => {
    let k = -1;
    while (k + 1 < spans.length && spans[k + 1].seq <= s) k++;
    return k;
  };

  // Rule 4: from this index on, what lies before the first span is its.
  let from = cut === undefined ? Infinity : 0;
  if (cut === undefined)
    items.forEach((it, i) => {
      if (it.type === "user" && (pos[i] ?? -Infinity) < spans[0].seq) from = i;
    });
  // Rule 3: an owner message between stations moves what follows it up to
  // this slot's beginning there.
  let lead = -1;
  const slotOf = (i: number, s: number) => {
    const k = spanAt(s);
    return Math.max(k >= 0 ? k : i >= from ? 0 : -1, lead);
  };

  const next: Pieces = new Map();
  const keep = (p: FoldItem): FoldItem => {
    const before = pieces.get(p.key);
    const out = before !== undefined && same(before, p) ? before : p;
    next.set(out.key, out);
    return out;
  };

  let last = -1;
  items.forEach((item, i) => {
    const prev = i > 0 ? last : i >= from ? 0 : -1;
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
    const {
      selfStarted,
      trigger,
      scheduledFor,
      key: _key,
      rows: _rows,
      seq: _seq,
      ...tail
    } = item;
    runs.forEach((run, n) => {
      // A later piece's key is its group's and the slot's span: the timeline
      // knows the running group's last piece by that prefix.
      const key = n === 0 ? item.key : `${item.key}@${spans[run.slot].seq}`;
      const seq = n === 0 ? item.seq : run.rows[0].seq;
      // The turn's start stays on the first piece, its clock on the last.
      const start = n === 0 ? { selfStarted, trigger, scheduledFor } : {};
      const piece = keep(
        defined(
          n === runs.length - 1
            ? { ...tail, ...start, type: "fold", key, rows: run.rows, seq }
            : {
                ...start,
                type: "fold",
                key,
                running: false,
                latest: false,
                rows: run.rows,
                seq,
              },
        ),
      );
      put(run.slot, piece);
    });
    last = runs[runs.length - 1].slot;
  });
  pieces.clear();
  for (const [k, p] of next) pieces.set(k, p);
  return { earlier, stations: parted(stations) };
}
