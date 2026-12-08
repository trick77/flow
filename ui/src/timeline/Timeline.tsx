import {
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

import type { SessionRole } from "../api/types.gen";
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
import type { Folded, Thinking, TimelineItem } from "./fold";
import { PermissionCard } from "./PermissionCard";
import { PlanCard } from "./PlanCard";
import { PreviewCard } from "./PreviewCard";
import { QuestionCard } from "./QuestionCard";
import { SecretCard } from "./SecretCard";

// What the question and plan cards need of the session besides its id.
export interface CardContext {
  // The catalog's permission modes and the session's cap and mode, for the
  // mode an approved plan continues in; its role picks that mode's default.
  modes?: readonly PermissionMode[];
  modeCap?: PermissionMode;
  mode?: PermissionMode;
  role?: SessionRole;
  // Hands a question over to the composer.
  onAnswerInComposer?: () => void;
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
  mode,
  role,
  onAnswerInComposer,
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
        />
      );
    case "plan":
      return (
        <PlanCard
          item={item}
          sessionId={sessionId}
          modes={modes}
          modeCap={modeCap}
          mode={mode}
          role={role}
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
  }
});

// At the bottom, give or take rounding (fractional pixels, zoom).
const BOTTOM_PX = 4;

const OPENS =
  '.fold-btn[aria-expanded="false"], .files-toggle[aria-expanded="false"]';

function atBottom(el: HTMLElement): boolean {
  return el.scrollHeight - el.scrollTop - el.clientHeight <= BOTTOM_PX;
}

// Keys that scroll the view up.
const UP_KEYS = new Set(["ArrowUp", "PageUp", "Home"]);

// nestedScrollsUp: an element between target and the scroller can still
// scroll up itself, so the input moves it and not the timeline.
function nestedScrollsUp(
  target: EventTarget | null,
  scroller: HTMLElement,
): boolean {
  for (
    let el = target instanceof Element ? target : null;
    el && el !== scroller;
    el = el.parentElement
  ) {
    if (el.scrollTop > 0 && el.scrollHeight > el.clientHeight) {
      const y = getComputedStyle(el).overflowY;
      if (y === "auto" || y === "scroll" || y === "overlay") return true;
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
// The longest the timeline stays hidden, whatever the stream does.
const REVEAL_MAX_MS = 5000;

// useReveal: whether the timeline shows yet. Hidden while the stream reads
// the log back, so the view does not race down from the top; it follows to
// the bottom unseen and appears there. The read-back ends with the stream's
// stream.caught_up: shown in that very render, so the pin lands before paint.
// Without it, with a quiet gap in durable events (live text deltas do not
// count): a short one once the summary's seq is reached, a longer one before.
// A stream with no read-back (no summary seq, or an empty log) shows at once.
// Once shown, it stays.
function useReveal(folded: Folded): boolean {
  const { caughtUp, readSeq, ended } = folded;
  const [shown, setShown] = useState(
    ended || (caughtUp && (!folded.replay || readSeq === 0)),
  );
  // Set during render, not in an effect: no timer, no extra frame.
  if (ended && !shown) setShown(true);
  const hasItems = folded.items.length > 0;
  // Every new durable event restarts the gap.
  useEffect(() => {
    if (shown || (!caughtUp && !hasItems)) return;
    const id = setTimeout(() => setShown(true), caughtUp ? QUIET_MS : STALL_MS);
    return () => clearTimeout(id);
  }, [shown, caughtUp, hasItems, readSeq]);
  useEffect(() => {
    if (shown || hasItems) return;
    const id = setTimeout(() => setShown(true), EMPTY_MS);
    return () => clearTimeout(id);
  }, [shown, hasItems]);
  useEffect(() => {
    if (shown) return;
    const id = setTimeout(() => setShown(true), REVEAL_MAX_MS);
    return () => clearTimeout(id);
  }, [shown]);
  return shown || ended;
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
function useFollow(hasDock: boolean) {
  const scroller = useRef<HTMLDivElement>(null);
  const content = useRef<HTMLDivElement>(null);
  const dock = useRef<HTMLDivElement>(null);
  const stick = useRef(true);
  const lastTop = useRef(0);

  const follow = useCallback(() => {
    const el = scroller.current;
    if (!el) return;
    if (stick.current) el.scrollTop = el.scrollHeight;
    lastTop.current = el.scrollTop;
  }, []);
  // pin follows again from the bottom, whatever input came before.
  const pin = useCallback(() => {
    stick.current = true;
    follow();
  }, [follow]);

  // Every render: new events, live text.
  useLayoutEffect(follow);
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
      if (sc && atBottom(sc) && !rollingDown()) stick.current = true;
      follow();
    });
    ro.observe(el);
    if (hasDock && dock.current) ro.observe(dock.current);
    return () => ro.disconnect();
  }, [follow, hasDock]);

  const onScroll = useCallback((e: UIEvent<HTMLDivElement>) => {
    const el = e.currentTarget;
    if (atBottom(el)) stick.current = true;
    else if (el.scrollTop < lastTop.current) stick.current = false;
    lastTop.current = el.scrollTop;
  }, []);

  const onClickCapture = useCallback((e: MouseEvent<HTMLDivElement>) => {
    const target = e.target as Element;
    if (dock.current?.contains(target)) return;
    // Toggles that open content in the flow; a picker's popover does not.
    if (target.closest(OPENS)) stick.current = false;
  }, []);

  // leave stops following for input that scrolls up, when there is room up
  // and no block inside the timeline (a long code block) takes the scroll.
  const leave = useCallback((target?: EventTarget | null) => {
    const el = scroller.current;
    if (!el || el.scrollTop <= 0) return;
    if (target !== undefined && nestedScrollsUp(target, el)) return;
    stick.current = false;
  }, []);
  const touchY = useRef<number | undefined>(undefined);
  const onWheel = useCallback(
    (e: WheelEvent<HTMLDivElement>) => {
      if (e.deltaY < 0) leave(e.target);
    },
    [leave],
  );
  const onTouchStart = useCallback((e: TouchEvent<HTMLDivElement>) => {
    touchY.current = e.touches[0]?.clientY;
  }, []);
  const onTouchMove = useCallback(
    (e: TouchEvent<HTMLDivElement>) => {
      const y = e.touches[0]?.clientY;
      // A finger moving down drags the content down: the view goes up.
      if (
        y !== undefined &&
        touchY.current !== undefined &&
        y > touchY.current
      ) {
        leave(e.target);
      }
      touchY.current = y;
    },
    [leave],
  );
  const onKeyDown = useCallback(
    (e: KeyboardEvent<HTMLDivElement>) => {
      if (editable(e.target)) return;
      if (UP_KEYS.has(e.key) || (e.key === " " && e.shiftKey)) leave();
    },
    [leave],
  );
  // A press on the scroller itself, not its content or the composer: its
  // scrollbar. A release at the bottom (a drag back down, a click that moved nothing)
  // follows again; it can come anywhere, so the window hears it. A cancelled
  // press ends the same way.
  const onPointerDown = useCallback(
    (e: PointerEvent<HTMLDivElement>) => {
      if (e.target !== e.currentTarget) return;
      leave();
      const up = () => {
        window.removeEventListener("pointerup", up);
        window.removeEventListener("pointercancel", up);
        const el = scroller.current;
        if (el && atBottom(el)) stick.current = true;
      };
      window.addEventListener("pointerup", up);
      window.addEventListener("pointercancel", up);
    },
    [leave],
  );

  return {
    scroller,
    content,
    dock,
    pin,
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
  ...ctx
}: {
  sessionId: string;
  folded: Folded;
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
  // Shown after the last item, followed like one.
  after?: ReactNode;
  // The composer, pinned to the scroller's bottom: the scrollbar runs the
  // full height behind it.
  dock?: ReactNode;
} & CardContext) {
  const { t } = useTranslation("timeline");
  const {
    scroller,
    content,
    dock: dockRef,
    pin,
    handlers,
  } = useFollow(dock != null);
  const shown = useReveal(folded);
  // Input on the blank pane while hidden (a wheel, a key) must not leave the
  // view mid-log: it appears at the bottom.
  useLayoutEffect(() => {
    if (shown) pin();
  }, [shown, pin]);
  // The running turn's latest group, when it is the last item: its line is
  // the working indicator, with the clock and the step or "Thinking…".
  // Anything below it (the agent's text, a card) hands that to the
  // indicator at the bottom: one live indication, always the lowest.
  const last = folded.items[folded.items.length - 1];
  const tail =
    last?.type === "fold" && last.running && last.latest ? last : undefined;
  // The callback by reference: a new function each render of the parent
  // would re-render every item.
  const answer = useRef(ctx.onAnswerInComposer);
  useLayoutEffect(() => {
    answer.current = ctx.onAnswerInComposer;
  });
  const hasAnswer = ctx.onAnswerInComposer !== undefined;
  const onAnswerInComposer = useMemo(
    () => (hasAnswer ? () => answer.current?.() : undefined),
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
  const late = !working && folded.lateWork;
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
  const items = readOnly
    ? folded.items.filter((item) => !waits(item))
    : folded.items;

  return (
    <div
      className={shown ? "timeline" : "timeline timeline-pending"}
      ref={scroller}
      {...handlers}
    >
      <div
        className={shown ? "tl" : "tl tl-pending"}
        role="log"
        aria-label={t("label")}
        aria-busy={shown ? undefined : true}
        ref={content}
      >
        <SandboxWarm.Provider value={sandboxWarm}>
          {items.map((item) => (
            <Item
              key={item.key}
              item={item}
              sessionId={sessionId}
              provider={provider ?? folded.provider}
              // Only a group shows a stop: a turn's start or end leaves the
              // other memoised items alone.
              taskStop={item.type === "fold" && taskStop}
              readOnly={readOnly}
              live={item === tail}
              thinking={item === tail ? folded.thinking : undefined}
              modes={ctx.modes}
              modeCap={ctx.modeCap}
              mode={ctx.mode}
              role={ctx.role}
              onAnswerInComposer={onAnswerInComposer}
            />
          ))}
        </SandboxWarm.Provider>
        {(working || late) && !tail && (
          <WorkingIndicator
            tool={folded.openTool}
            thinking={folded.thinking}
            startedAt={folded.turnStartedAt}
            late={late}
            lateCount={folded.backgroundTasks.length}
          />
        )}
        {after}
      </div>
      {/* The state of work for screen readers, once per change: the steps
          stay in the log, read on demand. */}
      <div className="sr" role="status" aria-live="polite">
        {next.moved && state && t(`workState.${state}`)}
      </div>
      {dock != null && (
        <div className="dock" ref={dockRef}>
          {dock}
        </div>
      )}
    </div>
  );
}
