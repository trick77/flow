import {
  createContext,
  useCallback,
  useEffect,
  useLayoutEffect,
  useRef,
  useState,
  type FocusEvent,
  type KeyboardEvent,
  type RefObject,
} from "react";

import { errorCode, getSessionUsage } from "../api";
import type { ErrorCode, SessionUsage } from "../api/types.gen";
import { lastRead, useReadState, type ReadState } from "../shell/lastRead";
import { usePopup } from "../shell/useMenu";
import type { TurnWork } from "../timeline/fold";
import { clipAncestor, popupRoom } from "./Picker";

// The wait between the reads after a turn's end, and how many follow the
// first.
const RETRY_MS = 1500;
const RETRIES = 3;
// How long after a turn's end the server may still lack it.
const SETTLE_MS = 3000;

// The session's turn as its log has it. startedAt tells one turn from the
// next; work is what the open one did so far.
export type UsageTurn = {
  open: boolean;
  startedAt?: string;
  work?: TurnWork;
};

// useTurnEnds counts the turns seen to end: the open one closed, or another
// is open in its place.
function useTurnEnds(
  { open, startedAt }: UsageTurn,
  onEnd: () => void,
): number {
  const [ends, setEnds] = useState(0);
  const last = useRef<UsageTurn>({ open, startedAt });
  const ended = useRef(onEnd);
  useEffect(() => {
    ended.current = onEnd;
  });
  useEffect(() => {
    const was = last.current;
    const next =
      was.startedAt !== undefined &&
      startedAt !== undefined &&
      was.startedAt !== startedAt;
    // An open turn's start stays known while the log does not tell it.
    last.current = {
      open,
      startedAt: open ? (startedAt ?? was.startedAt) : undefined,
    };
    if (!was.open || (open && !next)) return;
    ended.current();
    setEnds((n) => n + 1);
  }, [open, startedAt]);
  return ends;
}

// When the session's turns ended, as one owner saw it: how many, and the last
// one's time (performance.now).
export type TurnEnded = { ends: number; endedAt: RefObject<number> };

export function useTurnEnded(turn: UsageTurn): TurnEnded {
  const endedAt = useRef(-Infinity);
  const ends = useTurnEnds(turn, () => {
    endedAt.current = performance.now();
  });
  return { ends, endedAt };
}

// The least height the cap leaves a popover, in px: below that it would be
// a bare line, its figures out of reach.
const MIN_FIT = 120;

// fitAbove caps the popover d, placed on box, to the room above box, where
// that is less than its CSS height.
function fitAbove(d: HTMLElement, box: HTMLElement) {
  d.style.maxHeight = "";
  // Less the gap the popover keeps to the box (.bg-pop's bottom); the
  // opening scale grows from its bottom edge, which stays put.
  const gap =
    box.getBoundingClientRect().top - d.getBoundingClientRect().bottom;
  const max = Math.max(popupRoom(box).above - Math.max(gap, 0), MIN_FIT);
  if (max < parseFloat(getComputedStyle(d).maxHeight))
    d.style.maxHeight = `${max}px`;
}

// useFitAbove gives the open popover in dialog, placed above the composer, no
// more height than the room above it: on a phone its CSS height runs up
// behind the header, its top out of sight, and it then has nothing to
// scroll, a swipe scrolls the thread. Fitted again as the composer or the
// area above it changes size (an attachment strip, a banner, the window).
export function useFitAbove(
  open: boolean,
  dialog: RefObject<HTMLElement | null>,
) {
  useLayoutEffect(() => {
    const d = open ? dialog.current : null;
    const box = d?.offsetParent;
    if (!d || !(box instanceof HTMLElement)) return;
    const fit = () => fitAbove(d, box);
    fit();
    window.addEventListener("resize", fit);
    let ro: ResizeObserver | undefined;
    if (typeof ResizeObserver !== "undefined") {
      ro = new ResizeObserver(fit);
      // The border box: the composer grows by more than its content.
      ro.observe(box, { box: "border-box" });
      const clip = clipAncestor(box);
      if (clip) ro.observe(clip, { box: "border-box" });
    }
    return () => {
      window.removeEventListener("resize", fit);
      ro?.disconnect();
    };
  }, [open, dialog]);
}

// useUsagePopup is a popover of the session's figures above the composer:
// opening it focuses it, Escape closes it and focuses its button, the focus
// moving out of wrap closes it. onKeyDown and onBlur go on wrap. ends counts
// the turns seen to end, justEnded: it opened right after one did.
export function useUsagePopup({ ends, endedAt }: TurnEnded): {
  open: boolean;
  wrap: RefObject<HTMLDivElement | null>;
  button: RefObject<HTMLButtonElement | null>;
  dialog: RefObject<HTMLDivElement | null>;
  toggle: () => void;
  onKeyDown: (e: KeyboardEvent<HTMLDivElement>) => void;
  onBlur: (e: FocusEvent<HTMLDivElement>) => void;
  ends: number;
  justEnded: boolean;
} {
  const [open, setOpen, wrap] = usePopup();
  const button = useRef<HTMLButtonElement>(null);
  const dialog = useRef<HTMLDivElement>(null);
  // The popover opened right after a turn's end.
  const [justEnded, setJustEnded] = useState(false);

  // The focus in the popover: Escape closes it wherever the focus was.
  useEffect(() => {
    if (open) dialog.current?.focus({ preventScroll: true });
  }, [open]);

  useFitAbove(open, dialog);

  const toggle = () => {
    if (!open) setJustEnded(performance.now() - endedAt.current < SETTLE_MS);
    setOpen(!open);
  };

  const onKeyDown = (e: KeyboardEvent<HTMLDivElement>) => {
    if (!open || e.key !== "Escape") return;
    e.preventDefault();
    e.stopPropagation();
    setOpen(false);
    button.current?.focus();
  };

  const onBlur = (e: FocusEvent<HTMLDivElement>) => {
    // null: the focus went nowhere, or the window lost it.
    const to = e.relatedTarget;
    if (to !== null && !e.currentTarget.contains(to)) setOpen(false);
  };

  return {
    open,
    wrap,
    button,
    dialog,
    toggle,
    onKeyDown,
    onBlur,
    ends,
    justEnded,
  };
}

export type UsageState =
  | { state: "loading" }
  | { state: "failed"; error: ErrorCode }
  // stale: the figures could not be read since a turn ended or a refresh.
  | { state: "ready"; usage: SessionUsage; stale: boolean };

// UsageReading is the figures read so far; refresh reads them once more.
export type UsageReading = { state: UsageState; refresh: () => void };

// SharedUsage is the reading of a page that shows the session's cost itself:
// the popover over it shows the same reading, never one of its own, so the
// two cannot differ.
export const SharedUsage = createContext<
  (UsageReading & { sessionId: string }) | undefined
>(undefined);

type UsageOpts = { turns?: boolean; tail?: number };

// The last figures per session and what was asked for with them.
const usageReads = lastRead<SessionUsage>({
  sessionOf: (key) => key.split(" ")[0],
});
const usageKey = (sessionId: string, opts?: UsageOpts) =>
  `${sessionId} ${opts?.turns ? "turns" : ""} ${opts?.tail ?? ""}`;

// warmUsage reads the figures ahead of the view that shows them.
export function warmUsage(sessionId: string, opts?: UsageOpts): void {
  usageReads.once(usageKey(sessionId, opts), () =>
    getSessionUsage(sessionId, opts),
  );
}

export function useUsageReadState(
  sessionId: string,
  opts?: UsageOpts,
): ReadState {
  return useReadState(usageReads, usageKey(sessionId, opts));
}

// useUsageRead reads the usage on mount and again when a turn ends, the
// figures so far (of an earlier view too) staying until the new ones are in
// (or the read failed). The
// browser can see a turn end before the server has all of it in its ledger
// (the turn and its models are written apart): after a turn's end it reads
// once more, then on until an answer has more turns than the figures before
// the end, RETRIES times in all. With no such figures to tell by, once more is
// all. ends: the turn ends seen, before the mount too. justEnded: a turn ended
// right before the mount. The caller keys it by session. Of two reads on their
// way (a refresh beside a retry) the later one's answer stands.
export function useUsageRead(
  sessionId: string,
  ends: number,
  justEnded: boolean,
  opts?: UsageOpts,
): UsageReading {
  const turns = opts?.turns;
  const tail = opts?.tail;
  const [state, setState] = useState<UsageState>(() => {
    const usage = usageReads.get(usageKey(sessionId, { turns, tail }));
    return usage
      ? { state: "ready", usage, stale: false }
      : { state: "loading" };
  });
  // One read ahead may answer after the mount, before this view's own read.
  const read = useUsageReadState(sessionId, { turns, tail });
  if (state.state !== "ready" && read === "answered") {
    const usage = usageReads.get(usageKey(sessionId, { turns, tail }));
    if (usage) setState({ state: "ready", usage, stale: false });
  }
  const [endsBefore] = useState(ends);
  const afterEnd = justEnded || ends !== endsBefore;
  // The turns of the figures in state.
  const inState =
    state.state === "ready" ? state.usage.totals.turns : undefined;
  const held = useRef(inState);
  // Those of a read ahead came by no read of this view's (readOnce).
  useEffect(() => {
    held.current ??= inState;
  }, [inState]);
  // The reads by number: the last one sent, the newest with figures.
  const sent = useRef(0);
  const answered = useRef(0);

  // readOnce puts a read's answer in state, unless the caller dropped it or a
  // later read answered first; it returns the turns read. last: no read
  // follows a failed one.
  const readOnce = useCallback(
    async (dropped: () => boolean, last: boolean) => {
      const n = ++sent.current;
      const old = () => dropped() || n < answered.current;
      const key = usageKey(sessionId, { turns, tail });
      const known = usageReads.ticket(key);
      try {
        const answer = await getSessionUsage(sessionId, { turns, tail });
        if (old()) return undefined;
        answered.current = n;
        const usage = known() ? usageReads.put(key, answer) : answer;
        held.current = usage.totals.turns;
        setState((s) =>
          s.state === "ready" && s.usage === usage && !s.stale
            ? s
            : { state: "ready", usage, stale: false },
        );
        return usage.totals.turns;
      } catch (err) {
        // Not an answer: an earlier read still on its way may bring figures.
        if (old()) return undefined;
        if (known()) usageReads.fail(key);
        setState((s) =>
          s.state === "ready"
            ? { ...s, stale: s.stale || last }
            : { state: "failed", error: errorCode(err) },
        );
        return undefined;
      }
    },
    [sessionId, turns, tail],
  );

  // The reader mounted now: a refresh's answer after it is dropped.
  const reader = useRef<object | undefined>(undefined);
  useEffect(() => {
    reader.current = readOnce;
    return () => {
      reader.current = undefined;
    };
  }, [readOnce]);
  const refresh = useCallback(() => {
    void readOnce(() => reader.current !== readOnce, true);
  }, [readOnce]);

  useEffect(() => {
    let cancelled = false;
    let timer: ReturnType<typeof setTimeout> | undefined;
    const before = held.current;
    const retries = !afterEnd ? 0 : before === undefined ? 1 : RETRIES;

    // read is the sequence's nth read, the first being 0.
    const read = async (n: number) => {
      const got = await readOnce(() => cancelled, n === retries);
      if (cancelled) return;
      const bringsTurn =
        before !== undefined && got !== undefined && got > before;
      if (n < retries && !(n > 0 && bringsTurn)) {
        timer = setTimeout(() => void read(n + 1), RETRY_MS);
      }
    };
    void read(0);
    return () => {
      cancelled = true;
      clearTimeout(timer);
    };
  }, [readOnce, ends, afterEnd]);

  return { state, refresh };
}
