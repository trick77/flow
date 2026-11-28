import {
  useCallback,
  useEffect,
  useLayoutEffect,
  useRef,
  type MouseEvent,
  type UIEvent,
} from "react";
import { useTranslation } from "react-i18next";

import type { PermissionMode, Provider } from "../contract/events.gen";
import { ActivityFold } from "./Activity";
import {
  AssistantText,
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
import { QuestionCard } from "./QuestionCard";

// What the question and plan cards need of the session besides its id.
export interface CardContext {
  // The catalog's permission modes and the session's cap and mode, for the
  // mode an approved plan continues in.
  modes?: readonly PermissionMode[];
  modeCap?: PermissionMode;
  mode?: PermissionMode;
  // Hands a question over to the composer.
  onAnswerInComposer?: () => void;
}

function Item({
  item,
  sessionId,
  provider,
  thinking,
  ctx,
}: {
  item: TimelineItem;
  sessionId: string;
  provider?: Provider;
  thinking?: Thinking;
  ctx: CardContext;
}) {
  switch (item.type) {
    case "question":
      return (
        <QuestionCard
          item={item}
          sessionId={sessionId}
          provider={provider}
          onAnswerInComposer={ctx.onAnswerInComposer}
        />
      );
    case "plan":
      return (
        <PlanCard
          item={item}
          sessionId={sessionId}
          modes={ctx.modes}
          modeCap={ctx.modeCap}
          mode={ctx.mode}
        />
      );
    case "user":
      return <UserMessage item={item} />;
    case "fold":
      return <ActivityFold fold={item} thinking={thinking} />;
    case "text":
      return <AssistantText item={item} />;
    case "todo":
      return <TodoList item={item} />;
    case "permission":
      return (
        <PermissionCard item={item} sessionId={sessionId} provider={provider} />
      );
    case "files":
      return <FilesCard item={item} />;
    case "resumed":
      return <ResumedDivider item={item} />;
    case "notice":
      return <NoticeRow item={item} />;
  }
}

// At the bottom, give or take rounding (fractional pixels, zoom).
const BOTTOM_PX = 4;

const OPENS =
  '.fold-btn[aria-expanded="false"], .files-toggle[aria-expanded="false"]';

function atBottom(el: HTMLElement): boolean {
  return el.scrollHeight - el.scrollTop - el.clientHeight <= BOTTOM_PX;
}

// useFollow keeps the view at the bottom while the owner is there and leaves
// it alone once they scroll up: any scroll upwards stops following, reaching
// the bottom again resumes it. Opening a group or row is the owner reading:
// it stops following too, so what they opened stays where they clicked.
function useFollow() {
  const scroller = useRef<HTMLDivElement>(null);
  const content = useRef<HTMLDivElement>(null);
  const stick = useRef(true);
  const lastTop = useRef(0);

  const follow = useCallback(() => {
    const el = scroller.current;
    if (!el) return;
    if (stick.current) el.scrollTop = el.scrollHeight;
    lastTop.current = el.scrollTop;
  }, []);

  // Every render: new events, live text.
  useLayoutEffect(follow);
  // Size changes no render of this component sees: a row's own state,
  // fonts. A group closed again at the bottom moves no scroll position, so
  // no scroll event says the owner is back there: the resize does.
  useEffect(() => {
    const el = content.current;
    if (!el || typeof ResizeObserver === "undefined") return;
    const ro = new ResizeObserver(() => {
      const sc = scroller.current;
      if (sc && atBottom(sc)) stick.current = true;
      follow();
    });
    ro.observe(el);
    return () => ro.disconnect();
  }, [follow]);

  const onScroll = useCallback((e: UIEvent<HTMLDivElement>) => {
    const el = e.currentTarget;
    if (atBottom(el)) stick.current = true;
    else if (el.scrollTop < lastTop.current) stick.current = false;
    lastTop.current = el.scrollTop;
  }, []);

  const onClickCapture = useCallback((e: MouseEvent<HTMLDivElement>) => {
    const target = e.target as Element;
    // Toggles that open content in the flow; a picker's popover does not.
    if (target.closest(OPENS)) stick.current = false;
  }, []);

  return { scroller, content, onScroll, onClickCapture };
}

// Timeline renders a folded session; it follows new content while the owner
// is at the bottom and leaves the scroll alone when they read further up.
export function Timeline({
  sessionId,
  folded,
  working,
  provider,
  ...ctx
}: {
  sessionId: string;
  folded: Folded;
  working: boolean;
  provider?: Provider;
} & CardContext) {
  const { t } = useTranslation("timeline");
  const { scroller, content, onScroll, onClickCapture } = useFollow();
  // The running turn's latest group, when it is the last item: its line is
  // the working indicator, with the step or the thinking estimate.
  const last = folded.items[folded.items.length - 1];
  const tail =
    last?.type === "fold" && last.running && last.latest ? last : undefined;

  return (
    <div
      className="timeline"
      ref={scroller}
      onScroll={onScroll}
      onClickCapture={onClickCapture}
    >
      <div className="tl" role="log" aria-label={t("label")} ref={content}>
        {folded.items.map((item) => (
          <Item
            key={item.key}
            item={item}
            sessionId={sessionId}
            provider={provider ?? folded.provider}
            thinking={item === tail ? folded.thinking : undefined}
            ctx={ctx}
          />
        ))}
        {working && !tail && (
          <WorkingIndicator tool={folded.openTool} thinking={folded.thinking} />
        )}
      </div>
    </div>
  );
}
