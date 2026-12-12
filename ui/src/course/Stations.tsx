import { Fragment, useId, useMemo, useState, type ReactNode } from "react";
import { useTranslation } from "react-i18next";

import type { Course, CourseStep, CourseStepId } from "../api/types.gen";
import type { TimelineItem } from "../timeline/fold";
import { useFormatDuration } from "../timeline/time";
import { assign, cycleOf, type Pieces, type Station } from "./assign";
import { Dot } from "./Dot";
import { current, summary, timeOf, type Now } from "./model";
import { Work } from "./Work";
import "./course.css";

// took is the time the station's finished passes took, in ms; undefined
// while none finished.
function took(st: Station): number | undefined {
  let sum: number | undefined;
  for (const sp of st.spans) {
    if (sp.end === undefined) continue;
    const ms = Date.parse(sp.end) - Date.parse(sp.at);
    if (!Number.isNaN(ms)) sum = (sum ?? 0) + Math.max(0, ms);
  }
  return sum;
}

// holderOf is the station holding the timeline's last item (its last piece,
// when assign split it); undefined when none does (it came before the cycle).
// Items are filed by their place in the log, the stations listed in course
// order: the newest conversation may sit in a station before others with
// items.
function holderOf(
  stations: Station[],
  items: readonly TimelineItem[],
): CourseStepId | undefined {
  const last = items[items.length - 1];
  if (last === undefined) return undefined;
  // A later piece's key is the group's and its span's seq after "@".
  const rank = (key: string) =>
    key === last.key
      ? -Infinity
      : key.startsWith(`${last.key}@`)
        ? Number(key.slice(last.key.length + 1))
        : undefined;
  let best: { id: CourseStepId; rank: number } | undefined;
  for (const st of stations)
    for (const it of st.items) {
      const r = rank(it.key);
      if (r !== undefined && (best === undefined || r >= best.rank))
        best = { id: st.step.id, rank: r };
    }
  return best?.id;
}

// Mark is a station's sign at the row's start: a filled check when done,
// a ring and dot while it waits on the owner, a breathing ring while it runs,
// a struck ring when it does not happen, an empty ring still to come; a
// stamp that wants a look keeps the course's own sign.
function Mark({ state, wait }: { state: CourseStep["state"]; wait: boolean }) {
  if (wait)
    return (
      <svg className="st-mk" viewBox="0 0 16 16" aria-hidden="true">
        <circle
          cx="8"
          cy="8"
          r="6.4"
          fill="none"
          stroke="#e0b46a"
          strokeWidth="1.6"
        />
        <circle cx="8" cy="8" r="3" fill="#e0b46a" />
      </svg>
    );
  switch (state) {
    case "done":
      return (
        <svg className="st-mk" viewBox="0 0 16 16" aria-hidden="true">
          <circle cx="8" cy="8" r="7" fill="#5fa97a" />
          <path
            d="M4.9 8.3l2.1 2.1 4.2-4.5"
            fill="none"
            stroke="#1b1b1a"
            strokeWidth="1.8"
            strokeLinecap="round"
            strokeLinejoin="round"
          />
        </svg>
      );
    case "running":
      return <span className="st-mk st-run" aria-hidden="true" />;
    case "off":
    case "none":
      return (
        <svg className="st-mk" viewBox="0 0 16 16" aria-hidden="true">
          <circle
            cx="8"
            cy="8"
            r="6.2"
            fill="none"
            stroke="#3a3a37"
            strokeWidth="1.5"
          />
          <path
            d="M5.4 8h5.2"
            stroke="#6f6d66"
            strokeWidth="1.5"
            strokeLinecap="round"
          />
        </svg>
      );
    case "pending":
      return (
        <svg className="st-mk" viewBox="0 0 16 16" aria-hidden="true">
          <circle
            cx="8"
            cy="8"
            r="6.2"
            fill="none"
            stroke="#4b4a46"
            strokeWidth="1.5"
          />
        </svg>
      );
  }
  return <Dot state={state} />;
}

// shows: a render prop gave something to show.
const shows = (n: ReactNode) => n !== undefined && n !== null && n !== false;

const NONE: ReadonlySet<string> = new Set();

// Stations is an orchestrator session's content: the course's stations as one
// accordion, a row per station in course order. A station's body holds, top
// to bottom, its result, the line that waits on the owner, the conversation
// (the owner's messages, the agent's texts, the cards; a divider before every
// later pass) and one folded work line with everything else. Open: the
// station the course stands at (once through, the last with items), and
// every station with a card that waits on the owner, which stays open. The
// owner's toggles hold until the course moves on. A finished earlier cycle
// is one folded block above.
export function Stations({
  course,
  items,
  renderItem,
  now,
  waiting = NONE,
  working = null,
  result,
  wait,
}: {
  course: Course;
  items: TimelineItem[];
  renderItem: (item: TimelineItem) => ReactNode;
  // The timeline's working indicator (null when none shows): at the end of
  // the followed station, above its follow marker.
  working?: ReactNode;
  // Where the course stands: a station waiting on the owner says so.
  now?: Now;
  // The keys of the cards that wait on the owner now, as the timeline counts
  // them (a request of a turn that went on does not).
  waiting?: ReadonlySet<string>;
  // What the station produced, first in its body; nothing shows when it
  // gives nothing (the row's fact already says the stamp).
  result?: (st: Station) => ReactNode;
  // The line that waits on the owner, under the result.
  wait?: (st: Station) => ReactNode;
}) {
  const { t } = useTranslation("course");
  const duration = useFormatDuration();
  const id = useId();
  const [pieces] = useState<Pieces>(() => new Map());
  const [olderPieces] = useState<Pieces>(() => new Map());
  const { earlier, stations } = useMemo(
    () => assign(items, course, pieces),
    [items, course, pieces],
  );
  const newest = course.earlier?.[course.earlier.length - 1];
  const cycle = useMemo(
    () => cycleOf(earlier, newest, olderPieces),
    [earlier, newest, olderPieces],
  );
  const here = current(course)?.id;
  const [choice, setChoice] = useState<{
    at?: CourseStepId;
    open: Partial<Record<CourseStepId, boolean>>;
  }>({ at: here, open: {} });
  // The course moved on: the defaults apply again.
  if (choice.at !== here) setChoice({ at: here, open: {} });
  const chosen = choice.at === here ? choice.open : {};
  const [earlierOpen, setEarlierOpen] = useState(false);
  const [olderOpen, setOlderOpen] = useState<
    Partial<Record<CourseStepId, boolean>>
  >({});

  // What each station's slots give, asked once per render.
  const slots = new Map(
    stations.map((st) => [
      st.step.id,
      { result: result?.(st), wait: wait?.(st) },
    ]),
  );
  // A station opens when it has something to show.
  const openable = (st: Station) => {
    const s = slots.get(st.step.id);
    return st.items.length > 0 || shows(s?.result) || shows(s?.wait);
  };

  // Open by default: the station the course stands at; once through, the
  // last with items. One standing empty gives way to the station holding
  // the newest item, else the last with items before it. And those holding
  // a waiting card.
  const holder = holderOf(stations, items);
  const upTo = stations.findIndex((s) => s.step.id === here);
  const last = (list: Station[]) => [...list].reverse().find(openable)?.step.id;
  const anchor =
    here === undefined
      ? last(stations)
      : upTo >= 0 && openable(stations[upTo])
        ? here
        : (holder ?? last(stations.slice(0, upTo + 1)));
  const held = (st: Station) => st.items.some((it) => waiting.has(it.key));
  const byDefault = (st: Station) => st.step.id === anchor || held(st);
  // The station following keeps in view: the one holding the newest item;
  // without one, the last open by default, else the current one's header.
  const followed =
    holder ?? [...stations].reverse().find(byDefault)?.step.id ?? here;

  const divider = (st: Station, n: number, at: string) => (
    <p className="st-div">
      {st.step.id === "mock" || st.step.id === "mock_review"
        ? t("st.roundN", { n: n + 1 })
        : t("st.passN", { n: n + 1 })}
      &ensp;·&ensp;
      <span className="st-div-tm">{timeOf(at)}</span>
    </p>
  );

  // The conversation by pass, a divider before every later pass with items;
  // the first station before any span began holds its talk without one.
  const thread = (st: Station) =>
    st.passes.length === 0
      ? st.talk.map(renderItem)
      : st.passes.map((p, n) => (
          <Fragment key={`${p.span.seq}`}>
            {n > 0 &&
              p.talk.length + p.work.length > 0 &&
              divider(st, n, p.span.at)}
            {p.talk.map(renderItem)}
          </Fragment>
        ));

  const row = (
    st: Station,
    o: {
      key: string;
      open: boolean;
      openable: boolean;
      pinned?: boolean;
      toggle: () => void;
      wait?: boolean;
      current?: boolean;
      mark?: ReactNode;
      result?: ReactNode;
      line?: ReactNode;
      live?: TimelineItem;
    },
  ) => {
    const step = st.step;
    const sid = step.id;
    const name = t(`step.${sid}`);
    const fact = summary(t, step);
    const n = st.spans.length;
    const passes =
      n > 1
        ? sid === "mock" || sid === "mock_review"
          ? t("st.round", { n })
          : t("st.passes", { n })
        : "";
    const ms = took(st);
    const latest = st.spans[n - 1];
    const time = timeOf(latest?.end ?? latest?.at);
    const body = `${id}-${o.key}`;
    return (
      <li
        key={o.key}
        className={
          `st-row ${step.state}` +
          (o.open ? " open" : "") +
          (o.wait ? " st-wait" : "")
        }
        aria-current={o.current ? "step" : undefined}
      >
        <button
          type="button"
          className="st-h"
          disabled={!o.openable}
          aria-expanded={o.openable ? o.open : undefined}
          aria-controls={o.open ? body : undefined}
          aria-disabled={o.pinned || undefined}
          aria-label={t("st.label", { name, fact })}
          onClick={() => {
            if (!o.pinned) o.toggle();
          }}
        >
          <Mark state={step.state} wait={o.wait === true} />
          <span className="st-nm">{name}</span>
          <span className="st-sm">
            <span className="st-fact" title={fact}>
              {fact}
            </span>
            {passes && <span className="st-note">{passes}</span>}
          </span>
          <span className="st-du">{ms === undefined ? "" : duration(ms)}</span>
          <span className="st-tm">{time}</span>
          <i
            className={o.openable ? "st-chev" : "st-nochev"}
            aria-hidden="true"
          />
        </button>
        {!o.open && o.mark}
        {o.open && (
          <div className="st-b" id={body}>
            {shows(o.result) && <div className="st-part">{o.result}</div>}
            {shows(o.line) && <div className="st-part">{o.line}</div>}
            {st.talk.length > 0 && (
              <div className="st-thr">
                <p className="st-sub">{t("st.talk")}</p>
                {thread(st)}
              </div>
            )}
            {st.work.length > 0 && (
              <Work items={st.work} renderItem={renderItem} live={o.live} />
            )}
            {o.mark}
          </div>
        )}
      </li>
    );
  };

  const stationRow = (st: Station) => {
    const sid = st.step.id;
    const can = openable(st);
    const pinned = held(st);
    const open = can && (pinned || (chosen[sid] ?? byDefault(st)));
    const s = slots.get(sid);
    // The station holds the newest item, a group of the running turn: the
    // agent works here now.
    const tail = st.items[st.items.length - 1];
    const live =
      holder === sid && tail?.type === "fold" && tail.running
        ? tail
        : undefined;
    return row(st, {
      live,
      key: sid,
      open,
      openable: can,
      pinned,
      toggle: () => setChoice({ at: here, open: { ...chosen, [sid]: !open } }),
      wait: now?.mode === "you" && now.step?.id === sid,
      current: sid === here,
      // The followed station ends in the working row, then the marker.
      mark: followed === sid && (
        <>
          {working}
          <i className="st-end" data-follow-end="" />
        </>
      ),
      result: s?.result,
      line: s?.wait,
    });
  };

  // The earlier cycle's stations: closed until the owner opens one.
  const olderRow = (st: Station) => {
    const sid = st.step.id;
    const can = st.items.length > 0;
    const open = can && olderOpen[sid] === true;
    return row(st, {
      key: `earlier-${sid}`,
      open,
      openable: can,
      toggle: () => setOlderOpen((o) => ({ ...o, [sid]: !open })),
    });
  };

  const earlierFact: string[] = [];
  if (newest?.pr !== undefined)
    earlierFact.push(t("st.earlierMerged", { pr: newest.pr }));
  if (newest?.version)
    earlierFact.push(t("st.earlierReleased", { version: newest.version }));
  const earlierText =
    earlierFact.length > 0 ? earlierFact.join(" · ") : t("st.earlierFact");
  const earlierBody = `${id}-earlier`;
  const showEarlier = earlier.length > 0 || cycle.stations.length > 0;

  return (
    <div className="st" role="group" aria-label={t("label")}>
      {showEarlier && (
        <ul className="st-acc">
          <li
            className={
              "st-row st-erl" +
              (newest ? " done" : " pending") +
              (earlierOpen ? " open" : "")
            }
          >
            <button
              type="button"
              className="st-h"
              aria-expanded={earlierOpen}
              aria-controls={
                earlierOpen && cycle.before.length > 0 ? earlierBody : undefined
              }
              aria-label={t("st.label", {
                name: t("st.earlier"),
                fact: earlierText,
              })}
              onClick={() => setEarlierOpen((o) => !o)}
            >
              <Mark state={newest ? "done" : "pending"} wait={false} />
              <span className="st-nm">{t("st.earlier")}</span>
              <span className="st-sm">
                <span className="st-fact">{earlierText}</span>
              </span>
              <span className="st-du" />
              <span className="st-tm">
                {timeOf(newest?.releasedAt ?? newest?.mergedAt)}
              </span>
              <i className="st-chev" aria-hidden="true" />
            </button>
            {earlierOpen && cycle.before.length > 0 && (
              <div className="st-b" id={earlierBody}>
                <div className="st-thr">{cycle.before.map(renderItem)}</div>
              </div>
            )}
          </li>
          {earlierOpen && cycle.stations.map(olderRow)}
        </ul>
      )}
      {stations.length > 0 && (
        <ul className="st-acc">{stations.map(stationRow)}</ul>
      )}
      {/* No station followed (none open, the course through): at the end. */}
      {!stations.some((s) => s.step.id === followed) && working}
    </div>
  );
}
