import type { Course, CourseSpan, CourseStep } from "../api/types.gen";
import type { ActivityRow, FoldItem, TimelineItem } from "../timeline/fold";

// A station of the course with the spans it began and the timeline items that
// belong to it, in timeline order.
export interface Station {
  step: CourseStep;
  spans: CourseSpan[];
  items: TimelineItem[];
}

export interface Assigned {
  // What came before the cycle: before the owner's message that led into it.
  earlier: TimelineItem[];
  // Every step the course lists, in its order, with or without items.
  stations: Station[];
}

// Pieces holds the pieces of split work groups by key from one call to the
// next, so an unchanged piece stays the same object (the timeline's Item is
// memoized). One map per view; each call keeps only the pieces it handed out.
export type Pieces = Map<string, FoldItem>;

// The last piece of a split group and the group it came from: the timeline
// knows its running group by that object (its live line).
const SOURCE = new WeakMap<FoldItem, FoldItem>();

// splitFrom is the group a last piece was split from; undefined for any
// other item.
export function splitFrom(item: TimelineItem): FoldItem | undefined {
  return item.type === "fold" ? SOURCE.get(item) : undefined;
}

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
// 3. An owner message leads: it belongs to the next span when that begins
//    before the next owner message.
// 4. The first span claims everything from the last owner message before it;
//    what came before that is earlier.
export function assign(
  items: readonly TimelineItem[],
  course: Course,
  pieces: Pieces = new Map(),
): Assigned {
  const spans = course.spans ?? [];
  const index = new Map(course.steps.map((s, i) => [s.id, i]));
  const stations: Station[] = course.steps.map((step) => ({
    step,
    spans: spans.filter((sp) => sp.step === step.id),
    items: [],
  }));
  const earlier: TimelineItem[] = [];
  if (spans.length === 0) {
    pieces.clear();
    return { earlier: [...items], stations };
  }
  // The station of each span; a step the course no longer lists keeps the
  // span's items with the span before it.
  const home: number[] = [];
  spans.forEach((sp, k) => home.push(index.get(sp.step) ?? home[k - 1] ?? -1));
  const put = (slot: number, item: TimelineItem) => {
    const at = slot < 0 ? -1 : home[slot];
    (at < 0 ? earlier : stations[at].items).push(item);
  };
  const spanAt = (s: number) => {
    let k = -1;
    while (k + 1 < spans.length && spans[k + 1].seq <= s) k++;
    return k;
  };

  // Each item's place in the log, an item without a seq at the one before.
  const pos: (number | undefined)[] = [];
  items.forEach((it, i) =>
    pos.push(it.seq ?? (i > 0 ? pos[i - 1] : undefined)),
  );
  // Rule 4: from this index on, what lies before the first span is its.
  let from = Infinity;
  items.forEach((it, i) => {
    if (it.type === "user" && (pos[i] ?? -Infinity) < spans[0].seq) from = i;
  });
  const slotOf = (i: number, s: number) => {
    const k = spanAt(s);
    return k >= 0 ? k : i >= from ? 0 : -1;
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
        let j = i + 1;
        while (j < items.length && items[j].type !== "user") j++;
        const until = j < items.length ? (pos[j] ?? Infinity) : Infinity;
        const k = spans.findIndex((sp) => sp.seq > s);
        last = k >= 0 && spans[k].seq < until ? k : slotOf(i, s);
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
      if (n === runs.length - 1) SOURCE.set(piece, item);
      put(run.slot, piece);
    });
    last = runs[runs.length - 1].slot;
  });
  pieces.clear();
  for (const [k, p] of next) pieces.set(k, p);
  return { earlier, stations };
}
