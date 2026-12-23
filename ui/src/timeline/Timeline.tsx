import {
  useContext,
  memo,
  useCallback,
  useEffect,
  useLayoutEffect,
  useMemo,
  useRef,
  useState,
  type KeyboardEvent,
  type MouseEvent,
  type PointerEvent,
  type ReactNode,
  type TouchEvent,
  type UIEvent,
  type WheelEvent,
} from "react";
import { useTranslation } from "react-i18next";

import {
  capabilitiesOf,
  taskStoppable,
  useLoadedCatalog,
} from "../composer/catalog";
import type {
  PermissionMode,
  Provider,
  SessionStatus,
  TurnOrigin,
} from "../contract/events.gen";
import { ActivityFold } from "./Activity";
import { SandboxWarm } from "./Attachments";
import {
  AssistantText,
  ChildReportedCard,
  ChildStartedCard,
  FilesCard,
  NoticeRow,
  ResumedDivider,
  TodoList,
  UserMessage,
  WorkingIndicator,
} from "./Cards";
import { keyOf, ResultRow, StepMarker } from "../course/Marks";
import { stepKey } from "../course/model";
import type {
  Folded,
  FoldItem,
  MarkerItem,
  Thinking,
  TimelineItem,
} from "./fold";
import { Icon } from "../shell/Icon";
import { Moved } from "./Moved";
import { PermissionCard } from "./PermissionCard";
import { plainItems } from "./plain";
import { PlanCard } from "./PlanCard";
import { PreviewCard } from "./PreviewCard";
import { QuestionCard } from "./QuestionCard";
import { RevealContext, revealKey, ShownCall, useRevealAsk } from "./reveal";
import { SecretCard } from "./SecretCard";
import { SpecPlans } from "./SpecPlans";
import { useTail, type TailRow } from "./useTail";

// What the question and plan cards need of the session besides its id.
interface CardContext {
  // The catalog's permission modes and the session's cap, for the mode an
  // approved plan continues in.
  modes?: readonly PermissionMode[];
  modeCap?: PermissionMode;
  // Hands a question, by its request id, over to the composer.
  onAnswerInComposer?: (requestId: string) => void;
  // The course's wait line decides the open plan: its card has no buttons.
  planBelow?: boolean;
  // A question whose turn has ended is answered only while the session's
  // status waits on the owner (SessionView): its card then has no buttons.
  questionBare?: boolean;
}

// waits: the item is a request the owner has not answered yet.
export function waits(item: TimelineItem): boolean {
  switch (item.type) {
    case "question":
    case "plan":
      return item.open;
    case "permission":
      return item.decision === undefined;
    default:
      return false;
  }
}

// waitingItems are the requests the owner is waited on for now. A request
// from a turn that went on (an undecided permission) is no wait of ours.
export function waitingItems(
  status: Folded["status"],
  items: readonly TimelineItem[],
): TimelineItem[] {
  if (status !== "approval" && status !== "question" && status !== "plan")
    return [];
  // A user message or a turn the agent began opens the current turn; only
  // the requests after it wait now.
  let from = 0;
  for (let i = 0; i < items.length; i++) {
    const item = items[i];
    if (item.type === "user" || (item.type === "fold" && item.selfStarted)) {
      from = i + 1;
    }
  }
  return items.slice(from).filter(waits);
}

// Item is one timeline item. Memoized: the fold hands out the same object for
// an item no new event changed, so an event re-renders only what it touched.
export const Item = memo(function Item({
  item,
  sessionId,
  provider,
  taskStop,
  readOnly = false,
  live,
  thinking,
  modes,
  modeCap,
  onAnswerInComposer,
  planBelow,
  questionBare,
}: {
  item: TimelineItem;
  sessionId: string;
  provider?: Provider;
  // A background task's stop is offered (taskStoppable).
  taskStop: boolean;
  // Only looked at: no stop of the owner's command.
  readOnly?: boolean;
  // The running turn's latest group as the last item: the live line.
  live: boolean;
  thinking?: Thinking;
} & CardContext) {
  switch (item.type) {
    case "question":
      return (
        <QuestionCard
          item={item}
          sessionId={sessionId}
          provider={provider}
          onAnswerInComposer={onAnswerInComposer}
          bare={questionBare}
        />
      );
    case "plan":
      return (
        <PlanCard
          item={item}
          sessionId={sessionId}
          modes={modes}
          modeCap={modeCap}
          bare={planBelow}
        />
      );
    case "user":
      return <UserMessage item={item} sessionId={sessionId} />;
    case "fold":
      return (
        <ActivityFold
          fold={item}
          sessionId={sessionId}
          taskStop={taskStop}
          readOnly={readOnly}
          live={live}
          thinking={thinking}
        />
      );
    case "text":
      return <AssistantText item={item} />;
    case "todo":
      return <TodoList item={item} />;
    case "permission":
      // A secret request is a permission request with its own card.
      return item.request.kind === "secret" ? (
        <SecretCard item={item} sessionId={sessionId} provider={provider} />
      ) : (
        <PermissionCard item={item} sessionId={sessionId} provider={provider} />
      );
    case "files":
      return <FilesCard item={item} />;
    case "resumed":
      return <ResumedDivider item={item} />;
    case "notice":
      return <NoticeRow item={item} />;
    case "preview":
      return <PreviewCard item={item} sessionId={sessionId} />;
    case "child-started":
      return <ChildStartedCard item={item} />;
    case "child-reported":
      return <ChildReportedCard item={item} />;
    case "result":
      return <ResultRow item={item} sessionId={sessionId} />;
    case "marker":
      return null;
  }
});

// weightOf: what rendering the item costs, for the size of a fill step
// (useTail): the length of a text the Markdown reads, a group's rows.
function weightOf(item: TimelineItem): number {
  switch (item.type) {
    case "text":
    case "user":
      return item.text.length;
    case "plan":
      return item.request.plan.length;
    case "fold":
      return item.rows.length;
    default:
      return 1;
  }
}

// WaitTrace is where a request that waits on the owner came: one line, the
// card itself shows last.
function WaitTrace({ item }: { item: TimelineItem }) {
  const { t } = useTranslation("timeline");
  const what =
    item.type === "plan" || item.type === "question" ? item.type : "permission";
  return <p className="trace">{t(`trace.${what}`)}</p>;
}

// At the bottom, give or take rounding (fractional pixels, zoom).
const BOTTOM_PX = 4;

// The .tl top padding (index.css): the first row stays clear of the timeline's
// 32px top fade; a waiting card starts below it, not under it.
const CARD_TOP_PX = 40;

const OPENS = '.fold-btn[aria-expanded="false"], .mk[aria-expanded="false"]';

// How many frames a row asked for (reveal.ts) is waited for once its group
// opens: it mounts with the next render, a roll takes ROLL_MS. A hang guard,
// well beyond both.
const REVEAL_FRAMES = 600;

export function atBottom(el: HTMLElement): boolean {
  return el.scrollHeight - el.scrollTop - el.clientHeight <= BOTTOM_PX;
}

// Further than this from the end, the jump button shows.
const JUMP_PX = 48;

function nearBottom(el: HTMLElement): boolean {
  return el.scrollHeight - el.scrollTop - el.clientHeight <= JUMP_PX;
}

// quoted: a value as a quoted CSS attribute selector string.
function quoted(value: string): string {
  return `"${value.replace(/\\/g, "\\\\").replace(/"/g, '\\"')}"`;
}

// cardAt: the card of the item with this key inside the timeline content.
function cardAt(
  content: HTMLElement | null,
  key: string,
): HTMLElement | undefined {
  return (
    content?.querySelector<HTMLElement>(`[data-testid=${quoted(key)}]`) ??
    undefined
  );
}

// A waiting card the follow logic targets: the session's own item (id is its
// key) or an after-slot group (id is after:<data-waits>).
interface WaitingEntry {
  id: string;
  el?: HTMLElement;
}

// Keys that scroll the view up.
const UP_KEYS = new Set(["ArrowUp", "PageUp", "Home"]);
// Keys that scroll the view at all.
const SCROLL_KEYS = new Set([...UP_KEYS, "ArrowDown", "PageDown", "End", " "]);

// nestedScrolls: an element between target and the scroller can still scroll
// in this direction itself, so the input moves it and not the timeline.
function nestedScrolls(
  target: EventTarget | null,
  scroller: HTMLElement,
  up: boolean,
): boolean {
  for (
    let el = target instanceof Element ? target : null;
    el && el !== scroller;
    el = el.parentElement
  ) {
    if (el.scrollHeight > el.clientHeight) {
      const y = getComputedStyle(el).overflowY;
      if (y !== "auto" && y !== "scroll" && y !== "overlay") continue;
      if (
        up ? el.scrollTop > 0 : el.scrollTop + el.clientHeight < el.scrollHeight
      ) {
        return true;
      }
    }
  }
  return false;
}

function editable(target: EventTarget | null): boolean {
  return (
    target instanceof HTMLElement &&
    (target.isContentEditable ||
      target.closest("input, textarea, select") !== null)
  );
}

// The stream says when its read-back is over (stream.caught_up); the timers
// below are the fallback for a stream without it (a sandbox still on an older
// flowd until its next warm-up).
// Read back to the summary's seq and no new event for this long: the
// read-back is over. The summary's seq can lag behind the log, so reaching
// it alone is not the end.
const QUIET_MS = 150;
// Short of the summary's seq, a pause this long ends the read-back: a
// network pause inside the burst is shorter, a summary seq ahead of the log
// never comes.
const STALL_MS = 600;
// No item at all this long after mount: a stopped sandbox or an empty
// stream shows its empty timeline rather than nothing.
const EMPTY_MS = 1500;
// The longest the timeline stays hidden with no frames held back, whatever
// the stream does. A hold has its own longest (useSessionStream).
const REVEAL_MAX_MS = 5000;

// useReveal: whether the timeline shows yet. Hidden while the stream reads
// the log back, so the view does not race down from the top; it follows to
// the bottom unseen and appears there. The read-back ends with the stream's
// stream.caught_up: shown in that very render, so the pin lands before paint.
// Without it, with a quiet gap in durable events (live text deltas do not
// count): a short one once the summary's seq is reached, a longer one before.
// A stream with no read-back (no summary seq, or an empty log) shows at once.
// Once shown, it stays. onRested is told, before that paint, when the timers
// ended the read-back rather than the marker; for a timeline that showed at
// once too, whose view may still wait for its log.
function useReveal(folded: Folded, onRested?: () => void): boolean {
  const { caughtUp, readSeq, ended, reading } = folded;
  const [shown, setShown] = useState(
    ended || (caughtUp && (!folded.replay || readSeq === 0)),
  );
  // Set during render, not in an effect: no timer, no extra frame.
  if (ended && !shown) setShown(true);
  const [rested, setRested] = useState(false);
  const over = ended || rested;
  const hasItems = folded.items.length > 0;
  const quiet = caughtUp && (hasItems || readSeq > 0);
  // No timer runs while frames are held back (reading): what stands is behind
  // the stream, and the hold has its own end.
  // Every new durable event restarts the gap.
  useEffect(() => {
    if (over || reading || (!quiet && !hasItems)) return;
    const id = setTimeout(() => setRested(true), quiet ? QUIET_MS : STALL_MS);
    return () => clearTimeout(id);
  }, [over, reading, quiet, hasItems, readSeq]);
  useEffect(() => {
    if (over || reading || hasItems) return;
    const id = setTimeout(() => setRested(true), EMPTY_MS);
    return () => clearTimeout(id);
  }, [over, reading, hasItems]);
  useEffect(() => {
    if (over || reading) return;
    const id = setTimeout(() => setRested(true), REVEAL_MAX_MS);
    return () => clearTimeout(id);
  }, [over, reading]);
  const told = useRef(onRested);
  useLayoutEffect(() => {
    told.current = onRested;
  });
  useLayoutEffect(() => {
    if (rested) told.current?.();
  }, [rested]);
  return shown || over;
}

// useFollow keeps the view at the bottom while the owner is there and leaves
// it alone once they scroll up: any scroll upwards stops following, reaching
// the bottom again resumes it. The owner's input stops it at once (wheel or
// keys up, a finger dragging down, a press on the scrollbar), not only the
// scroll it causes: a render landing between the input and its scroll event
// would pull the view back down. Opening a group or row is the owner
// reading: it stops following too, so what they opened stays where they
// clicked. The composer lives inside the scroller: a click in it opens
// nothing in the flow, its growth (more lines, a queue) keeps a following
// view at the bottom. A wheel or drag over it still scrolls the timeline.
// A waiting card puts its own start at the view's top instead (rest): taller
// than the view, it would show only its end. That hold lasts until the card
// is answered (then the next waiting card's start) or the owner scrolls; until
// then size changes keep the start on top.
function useFollow(
  hasDock: boolean,
  waiting: { current: WaitingEntry | undefined },
  evaluate: { current: (reveal: boolean) => void },
) {
  const scroller = useRef<HTMLDivElement>(null);
  const content = useRef<HTMLDivElement>(null);
  const dock = useRef<HTMLDivElement>(null);
  const stick = useRef(true);
  // The view rests at a card's start: a following view would pull it down.
  const held = useRef(false);
  // Which card holds the view.
  const heldCardRef = useRef<WaitingEntry | undefined>(undefined);
  // The owner has not scrolled since that rest: sizes may re-align the card.
  const untouched = useRef(false);
  // A rest asked for while the view had no layout (hidden under a page).
  const pending = useRef(false);
  const lastTop = useRef(0);
  // The view stands away from the end: the jump button shows. Never without
  // layout (hidden under a page).
  const [away, setAway] = useState(false);
  const mark = useCallback(() => {
    const el = scroller.current;
    if (el) setAway(el.clientHeight !== 0 && !nearBottom(el));
  }, []);

  const follow = useCallback(() => {
    const el = scroller.current;
    if (!el) return;
    if (stick.current) el.scrollTop = el.scrollHeight;
    lastTop.current = el.scrollTop;
    mark();
  }, [mark]);
  // pin follows again from the bottom, whatever input came before.
  const pin = useCallback(() => {
    stick.current = true;
    held.current = false;
    heldCardRef.current = undefined;
    pending.current = false;
    follow();
  }, [follow]);
  // jump is the owner's own way to the end (the arrow): as a scroll of
  // theirs, it lets go of a resting card for good.
  const jump = useCallback(() => {
    untouched.current = false;
    pin();
  }, [pin]);
  // rest puts a card's start at the view's top, but never below the end: a
  // card that fits leaves the view at the bottom and keeps following.
  const rest = useCallback(
    (el: HTMLElement, entry: WaitingEntry) => {
      const sc = scroller.current;
      if (!sc) return;
      // No layout (hidden under a page): rest once the view shows again.
      if (sc.clientHeight === 0) {
        pending.current = true;
        return;
      }
      const top =
        el.getBoundingClientRect().top -
        sc.getBoundingClientRect().top +
        sc.scrollTop;
      const max = sc.scrollHeight - sc.clientHeight;
      const target = Math.min(Math.max(0, top - CARD_TOP_PX), max);
      sc.scrollTop = target;
      lastTop.current = sc.scrollTop;
      mark();
      pending.current = false;
      untouched.current = true;
      if (Math.abs(max - target) > BOTTOM_PX) {
        stick.current = false;
        held.current = true;
        heldCardRef.current = entry;
      } else {
        stick.current = true;
        held.current = false;
        heldCardRef.current = undefined;
      }
    },
    [mark],
  );
  // restore applies a rest asked for without layout once there is one: the
  // first waiting card's start (or the end when no card waits).
  const restore = useCallback(() => {
    if (!pending.current) return;
    pending.current = false;
    const entry = waiting.current;
    if (entry?.el !== undefined) {
      rest(entry.el, entry);
      return;
    }
    pin();
  }, [pin, rest, waiting]);
  // show puts a row the owner asked for at the view's top and leaves the view
  // there, as their own scroll would: nothing holds it, it follows again only
  // from the bottom. False without layout (hidden under a page).
  const show = useCallback(
    (el: HTMLElement): boolean => {
      const sc = scroller.current;
      if (!sc || sc.clientHeight === 0) return false;
      const top =
        el.getBoundingClientRect().top -
        sc.getBoundingClientRect().top +
        sc.scrollTop;
      const max = sc.scrollHeight - sc.clientHeight;
      sc.scrollTop = Math.min(Math.max(0, top - CARD_TOP_PX), max);
      lastTop.current = sc.scrollTop;
      mark();
      stick.current = atBottom(sc);
      held.current = false;
      heldCardRef.current = undefined;
      untouched.current = false;
      pending.current = false;
      return true;
    },
    [mark],
  );
  const following = useCallback(() => stick.current, []);
  const heldCard = useCallback(() => heldCardRef.current, []);
  const untouchedSinceRest = useCallback(() => untouched.current, []);

  // Every render: new events, live text.
  useLayoutEffect(() => {
    follow();
  });
  // Size changes no render of this component sees: a row's own state,
  // fonts. A group closed again at the bottom moves no scroll position, so
  // no scroll event says the owner is back there: the resize does.
  useEffect(() => {
    const el = content.current;
    if (!el || typeof ResizeObserver === "undefined") return;
    // A fold rolling open looks "at the bottom" each frame: re-arming chases it.
    const rollingDown = () =>
      el.querySelector('[data-rolling="down"]') !== null;
    const ro = new ResizeObserver(() => {
      const sc = scroller.current;
      if (!sc) return;
      // Hidden under a page: no sizes to measure. The show sees them again.
      if (sc.clientHeight === 0) return;
      if (pending.current) restore();
      // Waiting groups in the after slot change without a render; a held,
      // untouched card re-aligns here too.
      evaluate.current(false);
      if (atBottom(sc) && !rollingDown()) {
        stick.current = true;
        held.current = false;
        heldCardRef.current = undefined;
      }
      follow();
    });
    ro.observe(el);
    if (hasDock && dock.current) ro.observe(dock.current);
    // A composer outside the scroller takes its height as it grows.
    else if (scroller.current) ro.observe(scroller.current);
    return () => ro.disconnect();
  }, [follow, hasDock, restore, evaluate]);

  const onScroll = useCallback(
    (e: UIEvent<HTMLDivElement>) => {
      const el = e.currentTarget;
      // The event of a scroll made just before a page hid the view: without
      // layout every place is the bottom.
      if (el.clientHeight === 0) return;
      if (atBottom(el)) {
        stick.current = true;
        held.current = false;
        heldCardRef.current = undefined;
      } else if (el.scrollTop < lastTop.current) {
        stick.current = false;
      }
      lastTop.current = el.scrollTop;
      mark();
    },
    [mark],
  );

  const onClickCapture = useCallback((e: MouseEvent<HTMLDivElement>) => {
    const target = e.target as Element;
    if (dock.current?.contains(target)) return;
    // Hidden: a click in a card shown elsewhere (cardSlot).
    if (scroller.current?.clientHeight === 0) return;
    // Toggles that open content in the flow; a picker's popover does not.
    if (target.closest(OPENS)) {
      stick.current = false;
      held.current = false;
      heldCardRef.current = undefined;
      untouched.current = false;
    }
  }, []);

  // leave stops following for input that scrolls up, when there is room up
  // and no block inside the timeline (a long code block) takes the scroll.
  const leave = useCallback((target?: EventTarget | null) => {
    const el = scroller.current;
    if (!el || el.scrollTop <= 0) return;
    if (target !== undefined && nestedScrolls(target, el, true)) return;
    stick.current = false;
    held.current = false;
    heldCardRef.current = undefined;
  }, []);
  // touch: the owner's own scroll input, either way; a rest no longer realigns.
  const touch = useCallback(() => {
    untouched.current = false;
  }, []);
  const touchY = useRef<number | undefined>(undefined);
  const onWheel = useCallback(
    (e: WheelEvent<HTMLDivElement>) => {
      const el = scroller.current;
      if (!el) return;
      const up = e.deltaY < 0;
      if (nestedScrolls(e.target, el, up)) return;
      touch();
      if (up) leave();
    },
    [leave, touch],
  );
  const onTouchStart = useCallback((e: TouchEvent<HTMLDivElement>) => {
    touchY.current = e.touches[0]?.clientY;
  }, []);
  const onTouchMove = useCallback(
    (e: TouchEvent<HTMLDivElement>) => {
      const y = e.touches[0]?.clientY;
      if (y !== undefined && touchY.current !== undefined) {
        // A finger moving down drags the content down: the view goes up.
        const up = y > touchY.current;
        const el = scroller.current;
        if (el && !nestedScrolls(e.target, el, up)) {
          touch();
          if (up) leave();
        }
      }
      touchY.current = y;
    },
    [leave, touch],
  );
  const onKeyDown = useCallback(
    (e: KeyboardEvent<HTMLDivElement>) => {
      if (editable(e.target)) return;
      if (!SCROLL_KEYS.has(e.key)) return;
      touch();
      if (UP_KEYS.has(e.key) || (e.key === " " && e.shiftKey)) leave();
    },
    [leave, touch],
  );
  // A press on the scroller itself, not its content or the composer: its
  // scrollbar. A release at the bottom (a drag back down, a click that moved nothing)
  // follows again; it can come anywhere, so the window hears it. A press that
  // moved nothing puts the hold back as it was. A cancelled press ends the same.
  // The window's listeners go on release, on a next press and on unmount.
  const release = useRef<(() => void) | null>(null);
  useEffect(() => () => release.current?.(), []);
  const onPointerDown = useCallback(
    (e: PointerEvent<HTMLDivElement>) => {
      if (e.target !== e.currentTarget) return;
      release.current?.();
      const el = scroller.current;
      const top = el?.scrollTop ?? 0;
      const wasStick = stick.current;
      const wasHeld = held.current;
      const wasHeldCard = heldCardRef.current;
      const wasUntouched = untouched.current;
      touch();
      leave();
      const off = () => {
        window.removeEventListener("pointerup", up);
        window.removeEventListener("pointercancel", up);
        if (release.current === off) release.current = null;
      };
      const up = () => {
        off();
        const sc = scroller.current;
        if (!sc) return;
        if (sc.scrollTop === top) {
          stick.current = wasStick;
          held.current = wasHeld;
          heldCardRef.current = wasHeldCard;
          untouched.current = wasUntouched;
          return;
        }
        if (atBottom(sc)) {
          stick.current = true;
          held.current = false;
          heldCardRef.current = undefined;
        }
      };
      window.addEventListener("pointerup", up);
      window.addEventListener("pointercancel", up);
      release.current = off;
    },
    [leave, touch],
  );

  // keepFromEnd puts the view this far above the content's end, following
  // nothing: an owner's place kept across a swap of what the view shows.
  const keepFromEnd = useCallback(
    (fromEnd: number) => {
      const el = scroller.current;
      if (!el) return;
      el.scrollTop = el.scrollHeight - fromEnd;
      lastTop.current = el.scrollTop;
      mark();
    },
    [mark],
  );
  return {
    scroller,
    content,
    dock,
    away,
    jump,
    pin,
    rest,
    show,
    keepFromEnd,
    following,
    heldCard,
    untouchedSinceRest,
    handlers: {
      onScroll,
      onClickCapture,
      onWheel,
      onTouchStart,
      onTouchMove,
      onKeyDown,
      onPointerDown,
    },
  };
}

// usePlace remembers the seq of the first row a commit rendered, for the
// render that swaps the list under the view.
function usePlace() {
  const seq = useRef<number | undefined>(undefined);
  const place = useCallback(() => seq.current, []);
  const remember = useCallback((at: number | undefined) => {
    seq.current = at;
  }, []);
  return { place, remember };
}

// WorkState is what the live region says: the state of work, not its steps.
function workState(
  working: boolean,
  status?: SessionStatus,
): "working" | "waiting" | "done" | "failed" | undefined {
  if (working) return "working";
  switch (status) {
    case "queued":
      return "working";
    case "approval":
    case "question":
    case "plan":
      return "waiting";
    case "done":
      return "done";
    case "failed":
      return "failed";
    default:
      return undefined;
  }
}

// Timeline renders a folded session; it follows new content while the owner
// is at the bottom and leaves the scroll alone when they read further up.
export function Timeline({
  sessionId,
  folded,
  working,
  provider,
  turnOpen,
  turnOrigin,
  sandboxWarm = true,
  readOnly = false,
  after,
  dock,
  pinAt,
  preview,
  waitsAt,
  rests = false,
  plain = false,
  cardSlot,
  afterSlot,
  onRested,
  ...ctx
}: {
  sessionId: string;
  folded: Folded;
  // The log came to rest without its stream saying that it is read
  // (useReveal): what the timeline has is what there is.
  onRested?: () => void;
  // The end of a long log, folded on its own (useLogPreview): shown at the
  // bottom while the read-back is short of it. Its waiting cards answer; the
  // rest is only looked at (no stops).
  preview?: Folded;
  working: boolean;
  provider?: Provider;
  // The turn as the composer's background chip sees it (a sandbox that does
  // not run has none open); absent: the folded turn.
  turnOpen?: boolean;
  turnOrigin?: TurnOrigin;
  // The session's sandbox runs: images it could not read are read again
  // when it turns warm.
  sandboxWarm?: boolean;
  // Only looked at: no request that waits, no stop of a task or command.
  readOnly?: boolean;
  // Shown last, after the waiting cards, followed like them. An element in
  // it marked data-waits is a waiting card (the value identifies it): the
  // view rests at its start by the same rules as the session's own waiting
  // cards.
  after?: ReactNode;
  // Where the waiting cards and after show while another view stands in for
  // this one (Moved); null shows them here, absent they never move. A plan
  // the wait line decides (planBelow) stays.
  cardSlot?: HTMLElement | null;
  afterSlot?: HTMLElement | null;
  // The step key (stepKey) the course waits on the owner at: its newest
  // marker says so.
  waitsAt?: string;
  // The session runs no more (a frozen spec): a step's pass that never
  // ended rests in its marker, neither running nor waiting.
  rests?: boolean;
  // The talk alone, without the course's markers and results: every session
  // but a spec. An orchestrator's run shows in the factory view, a build on
  // one model has no steps to show (owner decision).
  plain?: boolean;
  // The composer, pinned to the scroller's bottom: the scrollbar runs the
  // full height behind it.
  dock?: ReactNode;
  // A change is the owner's own send: the view goes to the end and follows
  // again, wherever they read, unless a waiting card holds it.
  pinAt?: number;
} & CardContext) {
  const { t } = useTranslation("timeline");
  const specPlans = useContext(SpecPlans);
  const waitingRef = useRef<WaitingEntry | undefined>(undefined);
  const evaluateRef = useRef<(reveal: boolean) => void>(() => {});
  const {
    scroller,
    content,
    dock: dockRef,
    away,
    jump,
    pin,
    rest,
    show,
    keepFromEnd,
    following,
    heldCard,
    untouchedSinceRest,
    handlers,
  } = useFollow(dock != null, waitingRef, evaluateRef);
  const shown = useReveal(folded, onRested);
  // The owner's own folding of step markers, by key.
  const [opened, setOpened] = useState<Partial<Record<string, boolean>>>({});
  // The preview shows until the read-back holds all of it (useLogPreview
  // drops it then), whatever the reveal's timers say: they may show the
  // read-back while it still stands at the log's start. Once shown, the view
  // stays: the read-back that replaces it holds its end.
  const previewing = preview !== undefined && !folded.ended;
  const [previewed, setPreviewed] = useState(false);
  if (previewing && !previewed) setPreviewed(true);
  const visible = shown || previewing || previewed;
  // The preview and the whole log are two lists: at the swap the rendered rows
  // start anew (useTail), no later than at the first row the preview showed:
  // the owner's place is there at once, and no row they saw is mounted anew,
  // which would close a group they opened.
  const { place, remember } = usePlace();
  const [list, setList] = useState<{
    epoch: number;
    previewing: boolean;
    from?: number;
  }>({ epoch: 0, previewing });
  let rowsOf = list;
  if (list.previewing !== previewing) {
    rowsOf = {
      epoch: list.epoch + 1,
      previewing,
      from: previewing ? undefined : place(),
    };
    setList(rowsOf);
  }
  // Not before the timeline shows: a log read half holds requests long decided.
  const cardsTo = visible ? cardSlot : cardSlot && null;
  const cardsAway = cardsTo != null;
  // What the items and the working row show.
  const view = previewing ? preview : folded;
  const told = useMemo(
    () => (plain ? plainItems(view.items) : view.items),
    [plain, view.items],
  );
  // A preview's waiting cards are answered there: the owner's gates
  // (a plan, a permission, a question) are what a long session opens for.
  const items = readOnly ? told.filter((item) => !waits(item)) : told;
  // A call asked for from outside (a unit's line in the sidebar): once the
  // log holds its row, the marker's section and the group around it open (the
  // group by itself, ActivityFold), and the row comes to the view's top when
  // they have rolled open. A call the log does not hold moves nothing.
  const ask = useRevealAsk();
  const askKey = ask ? revealKey(ask) : undefined;
  let askFound = false;
  let askGroup: string | undefined;
  let askSection: string | undefined;
  if (askKey !== undefined) {
    let at: string | undefined;
    for (const it of items) {
      if (it.type === "marker") at = it.key;
      else if (it.type === "fold" && it.rows.some((r) => r.key === askKey)) {
        askFound = true;
        askGroup = it.key;
        askSection = at;
        break;
      }
    }
  }
  const [askOpened, setAskOpened] = useState<number | undefined>(undefined);
  if (ask !== undefined && askFound && askOpened !== ask.n) {
    setAskOpened(ask.n);
    if (askSection !== undefined) {
      const key = askSection;
      setOpened((o) => ({ ...o, [key]: true }));
    }
  }
  // The ask answered (or given up on): the groups below hear of it no more,
  // so one the owner folded since does not open again when it mounts anew.
  const [askDone, setAskDone] = useState<number | undefined>(undefined);
  const askN = ask?.n;
  const askBelow = ask !== undefined && askDone !== ask.n ? ask : undefined;
  // The first request of the turn that waits now: its card opens at the view's
  // top; a second card arriving moves nothing while the first holds.
  const waitingSig = waitingItems(view.status, items)
    .map((item) => item.key)
    .join("\n");
  // The same keys for the parent's layout; one set per change.
  const waitingSet = useMemo(
    () => new Set(waitingSig === "" ? [] : waitingSig.split("\n")),
    [waitingSig],
  );
  const waitingSigBefore = useRef("");
  const waitingFirstBefore = useRef<string | undefined>(undefined);
  // evaluateWaiting applies the waiting-card rules to the session's own items
  // and the after-slot groups, which change without a render of this
  // component. Both the layout effect below and the ResizeObserver call it.
  const evaluateWaiting = useCallback(
    (reveal: boolean) => {
      if (!visible) return;
      const box = content.current;
      // Cards shown elsewhere are new to this view once they are back.
      const own = waitingSig === "" || cardsAway ? [] : waitingSig.split("\n");
      const groups = box
        ? [...box.querySelectorAll<HTMLElement>("[data-waits]")]
        : [];
      const entries: WaitingEntry[] = [
        ...own.map((key) => ({ id: key, el: cardAt(box, key) })),
        ...groups.map((el) => ({
          id: `after:${el.dataset.waits ?? ""}`,
          el,
        })),
      ];
      const first = entries[0];
      waitingRef.current = first;
      const sig = entries.map((entry) => entry.id).join("\n");
      const before = waitingSigBefore.current;
      const firstBefore = waitingFirstBefore.current;
      waitingSigBefore.current = sig;
      waitingFirstBefore.current = first?.id;
      if (reveal) {
        if (first?.el !== undefined) rest(first.el, first);
        else pin();
        return;
      }
      // The held card still waits: keep the view, re-align an untouched one.
      const held = heldCard();
      if (held !== undefined) {
        const current = entries.find((entry) => entry.id === held.id);
        if (current !== undefined) {
          if (
            untouchedSinceRest() &&
            scroller.current?.clientHeight !== 0 &&
            current.el !== undefined
          ) {
            rest(current.el, current);
          }
          return;
        }
        // The held card was answered: the next card, or the end.
        if (first?.el !== undefined) rest(first.el, first);
        else if (first === undefined) pin();
        return;
      }
      // Following: a new first card rests; a later one only for an untouched
      // view (a second may now not fit), never after the owner touched it.
      if (following() && first?.el !== undefined && sig !== before) {
        const beforeIds = before === "" ? [] : before.split("\n");
        const isNew = first.id !== firstBefore;
        const added = entries.some((entry) => !beforeIds.includes(entry.id));
        if (isNew || (added && untouchedSinceRest())) rest(first.el, first);
      }
    },
    [
      visible,
      waitingSig,
      cardsAway,
      content,
      scroller,
      waitingRef,
      rest,
      pin,
      following,
      heldCard,
      untouchedSinceRest,
    ],
  );
  const shownBefore = useRef(false);
  useLayoutEffect(() => {
    evaluateRef.current = evaluateWaiting;
  }, [evaluateWaiting]);
  // A waiting card opens at the top, so a card taller than the view shows its
  // start; without one the view appears at the bottom, whatever input came
  // while hidden. A card that arrives while the view follows rests the first
  // card again; a card that holds keeps the view where it is until it is
  // answered. An owner who scrolled up stays.
  // A preview shows as the read-back would: at its end or its first waiting
  // card. Its swap for the read-back is a reveal again for a view that
  // follows; an owner who scrolled up in the preview, or a card holding the
  // view, keeps the distance from the end, the read-back's end being the
  // preview's.
  const previewingBefore = useRef(false);
  const previewHeight = useRef(0);
  useLayoutEffect(() => {
    const reveal = !shownBefore.current;
    shownBefore.current = visible;
    const swapped = previewingBefore.current && !previewing;
    previewingBefore.current = previewing;
    const top = scroller.current?.scrollTop;
    if (swapped && top !== undefined && !following()) {
      keepFromEnd(previewHeight.current - top);
      return;
    }
    evaluateWaiting(reveal || swapped);
  }, [visible, previewing, evaluateWaiting, scroller, following, keepFromEnd]);
  // The preview's height at its last layout, for the swap above.
  useLayoutEffect(() => {
    if (previewing && scroller.current)
      previewHeight.current = scroller.current.scrollHeight;
  });
  const pinBefore = useRef(pinAt);
  useLayoutEffect(() => {
    if (pinAt === pinBefore.current) return;
    pinBefore.current = pinAt;
    // A waiting card holding the view keeps it: the send may not answer it,
    // and an answered card hands the view to the end by itself.
    if (heldCard() !== undefined) return;
    pin();
  }, [pinAt, pin, heldCard]);
  // The group whose call the turn waits for right now, if one runs.
  const calls = view.runningTools ?? [];
  const runs = calls[calls.length - 1]?.toolId;
  const atWork =
    runs === undefined
      ? undefined
      : told.find(
          (i): i is FoldItem =>
            i.type === "fold" &&
            i.rows.some((r) => r.type === "tool" && r.toolId === runs),
        );
  // The running turn's latest group, when it is the last item and no other
  // group's call runs: its line is the working indicator, with the clock and
  // the step or "Thinking…".
  // Anything below it (the agent's text, a card) hands that to the
  // indicator at the bottom: one live indication, always the lowest.
  const last = told[told.length - 1];
  const tail =
    last?.type === "fold" &&
    last.running &&
    last.latest &&
    (atWork === undefined || atWork === last)
      ? last
      : undefined;
  // The callback by reference: a new function each render of the parent
  // would re-render every item.
  const answer = useRef(ctx.onAnswerInComposer);
  useLayoutEffect(() => {
    answer.current = ctx.onAnswerInComposer;
  });
  const hasAnswer = ctx.onAnswerInComposer !== undefined;
  const onAnswerInComposer = useMemo(
    () =>
      hasAnswer
        ? (requestId: string) => answer.current?.(requestId)
        : undefined,
    [hasAnswer],
  );
  const state = workState(working, folded.status);
  // The live region speaks of changes only: not at mount, not while the
  // stream reads the log back to where the session stood when opened. The
  // render in which the stream's caught_up first arrives is read back too:
  // the read-back and the marker often come in one batch, with no render
  // while replay holds.
  const [heard, setHeard] = useState({
    base: state,
    moved: false,
    readBack: folded.readBack,
  });
  let next = heard;
  if (folded.replay || (folded.readBack && !heard.readBack)) {
    if (
      heard.base !== state ||
      heard.moved ||
      heard.readBack !== folded.readBack
    )
      next = { base: state, moved: false, readBack: folded.readBack };
  } else if (!heard.moved && state !== heard.base) {
    next = { ...heard, moved: true };
  }
  if (next !== heard) setHeard(next);
  // No turn runs and work of an earlier one does: the indicator says so.
  const late = !working && view.lateWork;
  const indicator =
    (working || late) && !tail ? (
      <WorkingIndicator
        tool={view.openTool}
        rows={atWork?.rows}
        thinking={view.thinking}
        startedAt={view.turnStartedAt}
        late={late}
        lateCount={view.backgroundTasks.length}
        landing={
          view.backgroundTasks.find((b) => b.landing !== undefined)?.landing
        }
      />
    ) : null;
  // One background task stops by its id now: the agent's capabilities and
  // the open turn, the same rule and turn state as the composer's background
  // chip. The app shell loads the catalog; until it has, the stop stays
  // offered.
  const catalog = useLoadedCatalog();
  const taskStop =
    !readOnly &&
    taskStoppable(
      capabilitiesOf(catalog, provider ?? folded.provider),
      turnOpen ?? folded.turnOpen,
      turnOpen === undefined ? folded.turnOrigin : turnOrigin,
    );
  const renderItem = (item: TimelineItem) => {
    const isLive = item === tail;
    return (
      <Item
        key={item.key}
        item={item}
        sessionId={sessionId}
        provider={provider ?? folded.provider}
        // Only a group shows a stop: a turn's start or end leaves the
        // other memoised items alone.
        taskStop={!previewing && item.type === "fold" && taskStop}
        readOnly={readOnly || previewing}
        live={isLive}
        thinking={isLive ? view.thinking : undefined}
        modes={ctx.modes}
        modeCap={ctx.modeCap}
        onAnswerInComposer={onAnswerInComposer}
        planBelow={ctx.planBelow}
        questionBare={ctx.questionBare}
      />
    );
  };
  // The stream, in time: a step's marker folds its section (the items up
  // to the next marker), open by default for the newest marker and while it
  // holds something from the owner's last word (a message, an answered
  // request) on. Only a step's newest result shows.
  // What waits on the owner leaves a trace where it came and shows last.
  const newest = new Map<string, TimelineItem>();
  let lastMark: MarkerItem | undefined;
  let spoke = -Infinity;
  for (const it of items) {
    if (it.type === "result")
      newest.set(`result:${stepKey({ id: it.step, repo: it.repo })}`, it);
    if (it.type === "marker") {
      newest.set(`marker:${keyOf(it)}`, it);
      lastMark = it;
    }
    const answered =
      (it.type === "plan" ||
        it.type === "question" ||
        it.type === "permission") &&
      !waits(it);
    if ((it.type === "user" || answered) && it.seq !== undefined)
      spoke = Math.max(spoke, it.seq);
  }
  const outdated = (it: TimelineItem) =>
    it.type === "result" &&
    newest.get(`result:${stepKey({ id: it.step, repo: it.repo })}`) !== it;
  const waitMark =
    waitsAt !== undefined ? newest.get(`marker:${waitsAt}`) : undefined;
  // The sections holding something from the owner's last word on.
  const recent = new Set<MarkerItem>();
  let section: MarkerItem | undefined;
  for (const it of items) {
    if (it.type === "marker") section = it;
    else if (section && (it.seq ?? spoke) >= spoke) recent.add(section);
  }
  const briefPlans = specPlans !== null;
  const stays = (it: TimelineItem) =>
    it.type === "plan" && ctx.planBelow === true;
  const stream: ReactNode[] = [];
  // What stream holds, row by row, for the cut below.
  const rows: TailRow[] = [];
  const asks: TimelineItem[] = [];
  let hidden = false;
  for (const it of items) {
    if (it.type === "marker") {
      const open = opened[it.key] ?? (it === lastMark || recent.has(it));
      hidden = !open;
      stream.push(
        <StepMarker
          key={it.key}
          item={it}
          open={open}
          wait={it === waitMark}
          rest={rests}
          newest={newest.get(`marker:${keyOf(it)}`) === it}
          onToggle={() => setOpened((o) => ({ ...o, [it.key]: !open }))}
        />,
      );
      rows.push({ key: it.key, seq: it.seq, weight: 1 });
    } else if (waitingSet.has(it.key)) {
      asks.push(it);
      // A spec session's plan card is as short as its trace.
      if (!hidden && !(briefPlans && it.type === "plan")) {
        const key = `trace:${it.key}`;
        stream.push(<WaitTrace key={key} item={it} />);
        rows.push({ key, seq: it.seq, weight: 1 });
      }
    } else if ((!hidden || it === tail) && !outdated(it)) {
      // The running group is the live line: a fold never hides it.
      stream.push(renderItem(it));
      rows.push({ key: it.key, seq: it.seq, weight: weightOf(it) });
    }
  }
  // Only the last rows render at first, the older ones follow in steps. Those
  // do not pause short of a call asked for, its section's marker included.
  const need = askBelow && (askSection ?? askGroup);
  // The preview's page can begin inside a group the whole log starts earlier:
  // its first row is then the last one before that seq.
  const { from } = rowsOf;
  let fromSeq = from;
  if (from !== undefined) {
    let holds = -Infinity;
    for (const { seq } of rows)
      if (seq !== undefined && seq <= from) holds = Math.max(holds, seq);
    if (holds !== -Infinity) fromSeq = holds;
  }
  const start = useTail(rows, {
    scroller,
    content,
    active: visible,
    following,
    need,
    epoch: rowsOf.epoch,
    fromSeq,
  });
  useLayoutEffect(() => {
    if (previewing)
      remember(rows.slice(start).find((r) => r.seq !== undefined)?.seq);
  });
  // The frames are counted once the asked call's group renders: until then
  // the fill is on its way there.
  const askReady =
    askFound &&
    visible &&
    askOpened === askN &&
    askDone !== askN &&
    !rows.slice(0, start).some((r) => r.key === askGroup);
  useEffect(() => {
    if (!askReady || askKey === undefined) return;
    let frame = 0;
    let tries = 0;
    const step = () => {
      const box = content.current;
      const el = cardAt(box, askKey);
      if (el && box?.querySelector("[data-rolling]") == null && show(el)) {
        setAskDone(askN);
        return;
      }
      if (++tries < REVEAL_FRAMES) frame = requestAnimationFrame(step);
      else setAskDone(askN);
    };
    frame = requestAnimationFrame(step);
    return () => cancelAnimationFrame(frame);
  }, [askReady, askKey, askN, content, show]);
  // Away from the end, an arrow leads back there: above the composer, in the
  // dock when the timeline holds one, else at the scroller's lower edge.
  const arrow = visible && away && (
    <div className="tl-jump-at">
      <button
        type="button"
        className="tl-jump"
        aria-label={t("jumpToLatest")}
        title={t("jumpToLatest")}
        // The focus stays where it is: in the composer, as a rule.
        onMouseDown={(e) => e.preventDefault()}
        onClick={jump}
      >
        <Icon name="arrowDown" />
      </button>
    </div>
  );
  return (
    <div
      className={`timeline${visible ? "" : " timeline-pending"}`}
      ref={scroller}
      {...handlers}
    >
      <div
        className={visible ? "tl" : "tl tl-pending"}
        role="log"
        aria-label={t("label")}
        // The rows a fill brings are history, no news to read out.
        aria-busy={shown && !previewing && start === 0 ? undefined : true}
        ref={content}
      >
        {previewing && <div className="tl-preview">{t("previewEarlier")}</div>}
        <RevealContext.Provider value={askBelow}>
          <ShownCall.Provider value={askFound ? askKey : undefined}>
            <SandboxWarm.Provider value={sandboxWarm}>
              {stream.slice(start)}
              {indicator}
              {cardsTo === undefined ? (
                asks.map((it) => renderItem(it))
              ) : (
                <>
                  {asks.filter(stays).map((it) => renderItem(it))}
                  <Moved to={cardsTo}>
                    {asks
                      .filter((it) => !stays(it))
                      .map((it) => renderItem(it))}
                  </Moved>
                </>
              )}
            </SandboxWarm.Provider>
          </ShownCall.Provider>
        </RevealContext.Provider>
        {afterSlot === undefined ? (
          !previewing && after
        ) : (
          <Moved to={afterSlot}>
            {(!previewing || afterSlot !== null) && after}
          </Moved>
        )}
      </div>
      {/* The state of work for screen readers, once per change: the steps
          stay in the log, read on demand. */}
      <div className="sr" role="status" aria-live="polite">
        {next.moved && state && t(`workState.${state}`)}
      </div>
      {dock != null ? (
        <div className="dock" ref={dockRef}>
          {arrow}
          {dock}
        </div>
      ) : (
        arrow
      )}
    </div>
  );
}
