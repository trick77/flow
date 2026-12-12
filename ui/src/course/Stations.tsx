import { Fragment, useId, useMemo, useState, type ReactNode } from "react";
import { useTranslation } from "react-i18next";

import type { Course, CourseStepId } from "../api/types.gen";
import type { TimelineItem } from "../timeline/fold";
import { useFormatDuration } from "../timeline/time";
import { assign, type Pieces, type Station } from "./assign";
import { Dot } from "./Dot";
import { current, PHASES, phaseOf, summary, timeOf, type Now } from "./model";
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

const NONE: ReadonlySet<string> = new Set();

// Stations is an orchestrator session's content: the course's stations as an
// accordion in its three parts, each holding the timeline items that belong
// to it (assign), a divider before every pass after the first. Open: the
// station holding the timeline's last item (else the last station with items
// at or before the one the course stands at, any with none current), and
// every station with a card that waits on the owner. The owner's toggles hold
// until the course moves on.
export function Stations({
  course,
  items,
  renderItem,
  now,
  waiting = NONE,
  working = null,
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
}) {
  const { t } = useTranslation("course");
  const duration = useFormatDuration();
  const id = useId();
  const [pieces] = useState<Pieces>(() => new Map());
  const { earlier, stations } = useMemo(
    () => assign(items, course, pieces),
    [items, course, pieces],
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

  // Open by default: the station holding the newest item; without one, the
  // last station with items up to the current one (the current one itself
  // when it has items). And those holding a waiting card.
  const holder = holderOf(stations, items);
  const upTo = stations.findIndex((s) => s.step.id === here);
  const anchor =
    holder ??
    stations
      .slice(0, upTo < 0 ? stations.length : upTo + 1)
      .reverse()
      .find((s) => s.items.length > 0)?.step.id;
  const held = (st: Station) => st.items.some((it) => waiting.has(it.key));
  const byDefault = (st: Station) => st.step.id === anchor || held(st);
  // The station following keeps in view: the one holding the newest item;
  // without one, the last open by default, else the current one's header.
  const followed =
    holder ?? [...stations].reverse().find(byDefault)?.step.id ?? here;

  // A station's items by pass, a divider before every later one with items;
  // the first station before any span began holds its items without one.
  const thread = (st: Station) =>
    st.passes.length === 0
      ? st.items.map(renderItem)
      : st.passes.map((p, n) => (
          <Fragment key={`${p.span.seq}`}>
            {n > 0 && p.items.length > 0 && (
              <p className="st-div">
                <span>
                  {st.step.id === "mock" || st.step.id === "mock_review"
                    ? t("st.roundN", { n: n + 1 })
                    : t("st.passN", { n: n + 1 })}
                </span>
                <span className="st-div-tm">{timeOf(p.span.at)}</span>
              </p>
            )}
            {p.items.map(renderItem)}
          </Fragment>
        ));

  const row = (st: Station) => {
    const step = st.step;
    const sid = step.id;
    const has = st.items.length > 0;
    const pinned = held(st);
    const open = has && (pinned || (chosen[sid] ?? byDefault(st)));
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
    const youWait = now?.mode === "you" && now.step?.id === sid;
    const body = `${id}-${sid}`;
    // The followed station ends in the working row, then the marker.
    const mark = followed === sid && (
      <>
        {working}
        <i className="st-end" data-follow-end="" />
      </>
    );
    return (
      <li
        key={sid}
        className={
          `st-row ${step.state}` +
          (open ? " open" : "") +
          (youWait ? " st-wait" : "")
        }
        aria-current={sid === here ? "step" : undefined}
      >
        <button
          type="button"
          className="st-h"
          disabled={!has}
          aria-expanded={has ? open : undefined}
          aria-controls={open ? body : undefined}
          aria-disabled={pinned || undefined}
          aria-label={t("st.label", { name, fact })}
          onClick={() => {
            if (pinned) return;
            setChoice({ at: here, open: { ...chosen, [sid]: !open } });
          }}
        >
          <Dot state={step.state} />
          <span className="st-txt">
            <span className="st-nm">{name}</span>
            <span className="st-sm">
              <span className="st-fact" title={fact}>
                {fact}
              </span>
              {passes && <span className="st-pass">{passes}</span>}
            </span>
          </span>
          <span className="st-du">{ms === undefined ? "" : duration(ms)}</span>
          <span className="st-tm">{time}</span>
          <i className={has ? "st-chev" : undefined} aria-hidden="true" />
        </button>
        {!open && mark}
        {open && (
          <div className="st-b" id={body}>
            <div className="st-thr">{thread(st)}</div>
            {mark}
          </div>
        )}
      </li>
    );
  };

  const groups = PHASES.map(
    ([phase]) =>
      [phase, stations.filter((s) => phaseOf(s.step.id) === phase)] as const,
  ).filter(([, list]) => list.length > 0);
  const earlierBody = `${id}-earlier`;

  return (
    <div className="st" role="group" aria-label={t("label")}>
      {earlier.length > 0 && (
        <ul className="st-acc">
          <li className={"st-row st-earlier" + (earlierOpen ? " open" : "")}>
            <button
              type="button"
              className="st-h"
              aria-expanded={earlierOpen}
              aria-controls={earlierOpen ? earlierBody : undefined}
              aria-label={t("st.label", {
                name: t("st.earlier"),
                fact: t("st.earlierFact"),
              })}
              onClick={() => setEarlierOpen((o) => !o)}
            >
              <span className="st-none" />
              <span className="st-txt">
                <span className="st-nm">{t("st.earlier")}</span>
                <span className="st-sm">
                  <span className="st-fact">{t("st.earlierFact")}</span>
                </span>
              </span>
              <span className="st-du" />
              <span className="st-tm" />
              <i className="st-chev" aria-hidden="true" />
            </button>
            {earlierOpen && (
              <div className="st-b" id={earlierBody}>
                <div className="st-thr">{earlier.map(renderItem)}</div>
              </div>
            )}
          </li>
        </ul>
      )}
      {groups.map(([phase, list]) => (
        <section key={phase} aria-labelledby={`${id}-${phase}`}>
          <h3 className="st-ph" id={`${id}-${phase}`}>
            {t(`phase.${phase}`)}
          </h3>
          <ul className="st-acc">{list.map(row)}</ul>
        </section>
      ))}
      {/* No station followed (none open, the course through): at the end. */}
      {!stations.some((s) => s.step.id === followed) && working}
    </div>
  );
}
