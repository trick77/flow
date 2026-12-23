import {
  startTransition,
  useEffect,
  useInsertionEffect,
  useLayoutEffect,
  useRef,
  useState,
  type RefObject,
} from "react";

// What a list starts with: rows enough to fill the window and a bit, by a low
// guess of their height, so that a wrong one shows no gap. Each row more is
// work before the first paint.
const TAIL_VIEWS = 1.25;
const ROW_PX = 32;
const CHAR_PX = 0.2;
// Stands in for the height of a window that has none (a background tab).
const WINDOW_PX = 900;
// The most one fill step mounts. React renders it in slices, but puts it into
// the page in one go, and the browser then walks the whole list, however few
// rows are new: larger steps block longer, smaller ones cost more in all.
const STEP_ROWS = 40;
const STEP_WEIGHT = 16_000;
// A step not in the page after this long is being started over by other
// updates (a stream, typing): the rest comes in steps nothing interrupts, each
// this many times smaller.
const LAND_MS = 1000;
const SMALLER = 4;
// No scroll event for this long: the owner's scrolling is over. A timer, as
// older Safari has no scrollend.
const SCROLL_QUIET_MS = 150;
// A scroll event this close to where the fill left the view is the fill's
// own: the browser rounds positions.
const OWN_PX = 1;

export interface TailRow {
  key: string;
  seq?: number;
  weight: number;
}

// The first rendered row, for one epoch: a row, not a count, so rows arriving
// at the end leave it where it is. No key: every row is rendered, for good.
interface Boundary {
  epoch: number;
  key?: string;
  // Stands in for a key that is gone (a folded section, a card that turned
  // into its trace).
  seq?: number;
}

function boundaryAt(
  rows: readonly TailRow[],
  start: number,
  epoch: number,
): Boundary {
  if (start <= 0) return { epoch };
  let seq: number | undefined;
  for (let i = start; i < rows.length && seq === undefined; i++)
    seq = rows[i].seq;
  return { epoch, key: rows[start].key, seq };
}

// tailOf: the start of the last rows that fill the window, one at least.
function tailOf(rows: readonly TailRow[]): number {
  let left = (window.innerHeight || WINDOW_PX) * TAIL_VIEWS;
  let start = rows.length;
  while (start > 0 && left > 0) left -= ROW_PX + rows[--start].weight * CHAR_PX;
  return start;
}

// stepTo: where a step from start on ends, at least one row further up.
function stepTo(rows: readonly TailRow[], start: number, part: number): number {
  let to = start - 1;
  let weight = rows[to].weight;
  while (to > 0 && start - to < STEP_ROWS / part) {
    weight += rows[to - 1].weight;
    if (weight > STEP_WEIGHT / part) break;
    to--;
  }
  return to;
}

// gapTo: how far below its list's top a row stands.
const gapTo = (row: Element) =>
  row.getBoundingClientRect().top -
  (row.parentElement?.getBoundingClientRect().top ?? 0);

const fromSeqOn = (rows: readonly TailRow[], seq: number | undefined) =>
  seq === undefined
    ? -1
    : rows.findIndex((r) => r.seq !== undefined && r.seq >= seq);

function startOf(rows: readonly TailRow[], at: Boundary): number {
  if (at.key === undefined) return 0;
  const byKey = rows.findIndex((r) => r.key === at.key);
  return Math.max(0, byKey !== -1 ? byKey : fromSeqOn(rows, at.seq));
}

// useTail: the first of a long list's rows to render, 0 once all are. The last
// ones come first, the older ones in steps that give way to input. The view
// does not move while rows arrive above it: it follows the end, or each step
// puts it back by what it grew. That takes layout: a view that neither follows
// nor has any (hidden under a page) gets its rows once it shows again.
export function useTail(
  rows: readonly TailRow[],
  opts: {
    scroller: RefObject<HTMLElement | null>;
    content: RefObject<HTMLElement | null>;
    // false: nothing is decided yet (the timeline is still hidden), as with
    // no rows. The last rows stand in, whichever they are by then.
    active: boolean;
    // The view follows the end: it needs no correction, and its scroll
    // events are not the owner's.
    following: () => boolean;
    // The key of a row waited for: the fill goes there without pausing. Not in
    // the first commit, which would then hold all rows after it.
    need?: string;
    // A change means the rows are another list: the start is decided anew.
    epoch: number;
    // A new epoch starts no later than at the first row with a seq from here
    // on: what the list before it showed stays.
    fromSeq?: number;
  },
): number {
  const { scroller, content, active, following, need, epoch, fromSeq } = opts;
  const [boundary, setBoundary] = useState<Boundary>();

  const needed = rows.findIndex((r) => r.key === need);

  let start: number;
  if (boundary?.epoch !== epoch) {
    const place = fromSeqOn(rows, fromSeq);
    start = tailOf(rows);
    if (place !== -1) start = Math.min(start, place);
    // Set during render, not in an effect: the first commit that shows the
    // rows is cut already.
    if (active && rows.length > 0) setBoundary(boundaryAt(rows, start, epoch));
  } else {
    start = startOf(rows, boundary);
    if (start === 0 && boundary.key !== undefined && rows.length > 0)
      setBoundary(boundaryAt(rows, 0, epoch));
  }

  const urgent = needed !== -1 && needed < start;
  const latest = useRef({ rows, start, urgent, epoch, following });
  useLayoutEffect(() => {
    latest.current = { rows, start, urgent, epoch, following };
  });
  // The part of a pixel above the content (evenOut).
  const pad = useRef(0);
  const wake = useRef<(() => void) | null>(null);
  const landed = useRef<(() => void) | null>(null);
  // The browser's own scroll anchoring would correct a step a second time. Off
  // from the commit, before anything reads the layout, to the correction, and
  // no longer: it holds the owner's place when a row above changes its height.
  useInsertionEffect(() => {
    scroller.current?.style.setProperty("overflow-anchor", "none");
  }, [boundary, scroller]);
  // A new boundary is in the page: corrected before it is painted.
  useLayoutEffect(() => {
    landed.current?.();
    scroller.current?.style.removeProperty("overflow-anchor");
  }, [boundary, scroller]);

  const going = active && start > 0;
  useEffect(() => {
    const el = scroller.current;
    if (!going || el === null) return;
    // The list whose steps are small.
    let smallOf: number | undefined;
    // The step under way: the first rendered row and how far below the
    // content's top it stood, which no scroll in the meantime changes. from:
    // the boundary it moves.
    let under:
      | {
          epoch: number;
          from: Boundary;
          row: Element;
          gap: number;
          laidOut: boolean;
        }
      | undefined;
    // Where the last step left the view, and what rounding it is short of: a
    // scroll position is whole pixels in some browsers, and it would add up.
    let own = NaN;
    let owed = 0;
    let step: ReturnType<typeof setTimeout> | undefined;
    let land: ReturnType<typeof setTimeout> | undefined;
    let quiet: ReturnType<typeof setTimeout> | undefined;

    // The owner scrolls: a step now would stutter under them. Not when they
    // are about to run out of rows, nor while a row is waited for.
    const paused = () =>
      quiet !== undefined &&
      !latest.current.urgent &&
      el.scrollTop >= el.clientHeight;

    const laidOut = () => el.clientHeight > 0;
    // Nothing could put the view back after a step.
    const blocked = () => !laidOut() && !latest.current.following();

    // evenOut makes a step's growth above a view at the end whole pixels: the
    // browser rounds the end's scroll position, and the lines in view would
    // snap by one wherever the content's height gets another fraction.
    const evenOut = (grew: number) => {
      const box = content.current;
      const next = (((pad.current - grew) % 1) + 1) % 1;
      if (box === null || next === pad.current) return;
      pad.current = next;
      box.style.marginTop = `${next}px`;
      el.scrollTop = el.scrollHeight;
    };

    const fill = () => {
      const now = latest.current;
      const small = smallOf === now.epoch;
      const to = stepTo(now.rows, now.start, small ? SMALLER : 1);
      const set = () => setBoundary(boundaryAt(now.rows, to, now.epoch));
      const row = content.current?.querySelector(":scope > :not(.tl-preview)");
      if (row)
        under = {
          epoch: now.epoch,
          from: boundaryAt(now.rows, now.start, now.epoch),
          row,
          gap: gapTo(row),
          laidOut: laidOut(),
        };
      if (small) {
        // An update that is no transition: React renders it in one go.
        set();
        return;
      }
      land = setTimeout(() => {
        land = undefined;
        smallOf = latest.current.epoch;
        next();
      }, LAND_MS);
      startTransition(set);
    };

    // A timer, not an animation frame: those stand still in a background tab.
    const next = () => {
      if (step !== undefined || land !== undefined) return;
      step = setTimeout(() => {
        step = undefined;
        if (!blocked() && !paused() && latest.current.start > 0) fill();
      }, 0);
    };

    const onScroll = () => {
      if (latest.current.following()) return;
      if (Math.abs(el.scrollTop - own) <= OWN_PX) return;
      clearTimeout(quiet);
      quiet = setTimeout(() => {
        quiet = undefined;
        next();
      }, SCROLL_QUIET_MS);
      if (!paused()) next();
    };

    // The view shows again: what waited for its layout goes on.
    const sized =
      typeof ResizeObserver === "undefined"
        ? undefined
        : new ResizeObserver(() => {
            if (laidOut()) next();
          });
    sized?.observe(el);
    el.addEventListener("scroll", onScroll, { passive: true });
    wake.current = next;
    landed.current = () => {
      const done = under;
      under = undefined;
      clearTimeout(land);
      land = undefined;
      const now = latest.current;
      const grown = done?.epoch === now.epoch && done.row.isConnected;
      if (grown && now.following()) {
        if (done.laidOut && laidOut()) evenOut(gapTo(done.row) - done.gap);
      } else if (grown) {
        // Hidden or shown since it was measured: nobody knows what it grew.
        // Taken back before the paint, for a later step to bring.
        if (done.laidOut !== laidOut()) {
          setBoundary(done.from);
          return;
        }
        const to = el.scrollTop + gapTo(done.row) - done.gap + owed;
        el.scrollTop = to;
        own = el.scrollTop;
        owed = (to - own) % 1;
      }
      next();
    };
    next();
    return () => {
      wake.current = null;
      landed.current = null;
      sized?.disconnect();
      clearTimeout(step);
      clearTimeout(land);
      clearTimeout(quiet);
      el.removeEventListener("scroll", onScroll);
    };
  }, [going, scroller, content]);

  // A row waited for ends a pause that runs already.
  useEffect(() => {
    if (urgent) wake.current?.();
  }, [urgent]);

  return start;
}
