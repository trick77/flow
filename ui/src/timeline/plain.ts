import type { FoldItem, TimelineItem } from "./fold";

// The merged group of the parts it was made of, by the first: an unchanged
// one stays the same object, or every event would render it again.
const joined = new WeakMap<FoldItem, { parts: FoldItem[]; item: FoldItem }>();

// age orders a turn's groups by when they began: turn:<id>, then turn:<id>:2
// and on (fold.ts). A group cut later stands above the one it came from.
function age(f: FoldItem): number {
  const n = /^turn:.*:(\d+)$/.exec(f.key);
  if (n) return Number(n[1]);
  return f.key.startsWith("turn:") ? 1 : Infinity;
}

// own: a command the owner ran, no step of the agent's.
const own = (f: FoldItem) =>
  f.rows.some((r) => r.type === "tool" && r.origin === "user");

function join(parts: FoldItem[]): FoldItem {
  if (parts.length === 1) return parts[0];
  const first = parts[0];
  const had = joined.get(first);
  if (
    had?.parts.length === parts.length &&
    had.parts.every((p, i) => p === parts[i])
  )
    return had.item;
  // The turn's start is its first group's to say, its clock and outcome the
  // latest's.
  const { seq, selfStarted, trigger, scheduledFor } = first;
  const item: FoldItem = {
    ...parts[parts.length - 1],
    // The oldest's: one the owner opened stays open when it is cut.
    key: parts.reduce((a, b) => (age(b) < age(a) ? b : a)).key,
    seq,
    selfStarted,
    trigger,
    scheduledFor,
    rows: parts.flatMap((p) => p.rows),
  };
  joined.set(first, { parts, item });
  return item;
}

// plainItems is the talk without the course: no markers, no results, and the
// turn's groups they had cut apart as one.
export function plainItems(items: readonly TimelineItem[]): TimelineItem[] {
  const out: TimelineItem[] = [];
  let run: FoldItem[] = [];
  const flush = () => {
    if (run.length > 0) out.push(join(run));
    run = [];
  };
  for (const item of items) {
    if (item.type === "marker" || item.type === "result") continue;
    if (item.type !== "fold" || own(item)) {
      flush();
      out.push(item);
      continue;
    }
    // After its turn's latest group another turn begins.
    if (run[run.length - 1]?.latest) flush();
    run.push(item);
  }
  flush();
  return out;
}
