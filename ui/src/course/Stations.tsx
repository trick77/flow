import { Fragment, useId, useMemo, useState, type ReactNode } from "react";
import { useTranslation } from "react-i18next";

import type { Course, CourseSpan, CourseStep } from "../api/types.gen";
import type { PlanItem, TimelineItem, UserItem } from "../timeline/fold";
import { useFormatDuration, useNow } from "../timeline/time";
import {
  assign,
  cycleOf,
  firstCycle,
  type Pieces,
  type Station,
} from "./assign";
import { Dot, Mark as Sign } from "./Dot";
import {
  begins,
  repoName,
  shownCurrent,
  shownSteps,
  staleCheck,
  stepKey,
  summary,
  timeOf,
  took,
  type Now,
} from "./model";
import { Work } from "./Work";
import "./course.css";

// Elapsed is a running station's time, ticking: its ended passes and the
// open one up to now, or the time since since.
function Elapsed({ spans, since }: { spans: CourseSpan[]; since?: string }) {
  const clock = useNow();
  const duration = useFormatDuration();
  const ms =
    since !== undefined ? clock - Date.parse(since) : took(spans, clock);
  return ms === undefined || Number.isNaN(ms) ? null : (
    <>{duration(Math.max(0, ms))}</>
  );
}

// holderOf is the station holding the timeline's last item (its last piece,
// when assign split it); undefined when none does (it came before the cycle).
// Items are filed by their place in the log, the stations listed in course
// order: the newest conversation may sit in a station before others with
// items.
function holderOf(
  stations: Station[],
  items: readonly TimelineItem[],
): string | undefined {
  const last = items[items.length - 1];
  if (last === undefined) return undefined;
  // A later piece's key is the group's and its span's seq after "@".
  const rank = (key: string) =>
    key === last.key
      ? -Infinity
      : key.startsWith(`${last.key}@`)
        ? Number(key.slice(last.key.length + 1))
        : undefined;
  let best: { key: string; rank: number } | undefined;
  for (const st of stations)
    for (const it of st.items) {
      const r = rank(it.key);
      if (r !== undefined && (best === undefined || r >= best.rank))
        best = { key: stepKey(st.step), rank: r };
    }
  return best?.key;
}

// byRepo lays rows out under their repository: with more than one in the
// cycle a head line before the first station of each repository's gate,
// merge and release. Nothing changes with one.
function byRepo(
  stations: Station[],
  row: (st: Station) => ReactNode,
  head: (repo: string) => ReactNode,
): ReactNode[] {
  const out: ReactNode[] = [];
  let prev: string | undefined;
  for (const st of stations) {
    const repo = st.step.repo;
    if (repo !== undefined && repo !== prev) out.push(head(repo));
    prev = repo;
    out.push(row(st));
  }
  return out;
}

// Mark is a station's sign at the row's start: a filled check when done,
// a ring and dot while it waits on the owner, a breathing ring while it runs,
// a struck ring when it does not happen, an empty ring still to come; a
// stamp that wants a look keeps the course's own sign.
function Mark({ state, wait }: { state: CourseStep["state"]; wait: boolean }) {
  if (wait) return <Sign kind="wait" />;
  switch (state) {
    case "done":
      return <Sign kind="done" />;
    // ci: the repository's CI cuts the release; it runs, not on the owner.
    case "running":
    case "ci":
      return <Sign kind="run" />;
    case "off":
    case "none":
      return <Sign kind="skip" />;
    case "pending":
      return <Sign kind="pending" />;
  }
  return <Dot state={state} />;
}

// inOrder is the stations as the list shows them: the plan check before the
// plan. The course lists the check after the plan, but it runs before each
// proposal it belongs to (the first, and a further pass the owner asks for
// in the answer to a waiting plan): the plan station holds what came last
// and the decision waiting on the owner.
function inOrder(stations: Station[]): Station[] {
  const plan = stations.findIndex((s) => s.step.id === "plan");
  const check = stations.findIndex((s) => s.step.id === "plan_check");
  if (plan < 0 || check !== plan + 1) return stations;
  const out = [...stations];
  [out[plan], out[check]] = [out[check], out[plan]];
  return out;
}

// shows: a render prop gave something to show.
const shows = (n: ReactNode) => n !== undefined && n !== null && n !== false;

const NONE: ReadonlySet<string> = new Set();

// Trail is a station after the course's, kept by the view rather than the
// course (a spec session's Build): its row as the others', its body the
// view's. It waits on the owner, is not due yet (pending), or is done.
export interface Trail {
  key: string;
  name: string;
  fact: string;
  state: "wait" | "pending" | "done";
  at?: string;
  body?: ReactNode;
}

// Said is what a station's conversation shows: a timeline item, or a plan's
// decision whose time is not known (a bubble without one).
type Said = TimelineItem | { type: "decided"; key: string; text: string };

// Stations is an orchestrator session's content: the course's stations as one
// accordion, a row per station in course order, the plan check before the
// plan (inOrder). A station's body reads in time, top to bottom: the
// conversation (the owner's messages, the agent's texts, the cards; a divider
// before every later pass), one folded work line with everything else, its
// result, and last the line that waits on the owner: where the view follows.
// A running station's result comes before its work line: the live work is
// the newest. Open: the
// station the course stands at (once through, the last with items), and
// every station with a card that waits on the owner, which stays open. The
// owner's toggles hold until the course moves on. A finished earlier cycle
// is one folded block above. A trail station follows the course's last;
// while it is open by default and the agent does not work, no station of the
// course opens by itself.
export function Stations({
  course,
  items,
  renderItem,
  now,
  waiting = NONE,
  working = null,
  result,
  wait,
  inResult,
  trail,
}: {
  course: Course;
  items: TimelineItem[];
  // A station after the course's (Trail).
  trail?: Trail;
  renderItem: (item: TimelineItem) => ReactNode;
  // The timeline's working indicator (null when none shows): at the end of
  // the followed station, above its follow marker.
  working?: ReactNode;
  // Where the course stands: a station waiting on the owner says so.
  now?: Now;
  // The keys of the cards that wait on the owner now, as the timeline counts
  // them (a request of a turn that went on does not).
  waiting?: ReadonlySet<string>;
  // What the station produced, after its talk and work; nothing shows when it
  // gives nothing (the row's fact already says the stamp).
  result?: (st: Station) => ReactNode;
  // The line that waits on the owner, at the station's end.
  wait?: (st: Station) => ReactNode;
  // The item shows in the station's result: its conversation leaves it out.
  inResult?: (st: Station, item: TimelineItem) => boolean;
}) {
  const { t } = useTranslation("course");
  const duration = useFormatDuration();
  const id = useId();
  const [pieces] = useState<Pieces>(() => new Map());
  const [olderPieces] = useState<Pieces>(() => new Map());
  // Only the steps the list shows file items: a hidden one began nothing.
  const { earlier, stations } = useMemo(
    () =>
      assign(
        items,
        { ...course, steps: shownSteps(course) },
        pieces,
        firstCycle(course),
      ),
    [items, course, pieces],
  );
  const newest = course.earlier?.[course.earlier.length - 1];
  const cycle = useMemo(
    () =>
      cycleOf(
        earlier,
        newest?.steps
          ? {
              ...newest,
              steps: shownSteps({ steps: newest.steps, spans: newest.spans }),
            }
          : newest,
        olderPieces,
      ),
    [earlier, newest, olderPieces],
  );
  // A fresh course while the agent works: nothing stamped, no span yet. The
  // first station that holds items stands for where it is (the turn's start
  // on): not the spec a build started from.
  const opening = stations.find((s) => s.step.id !== "spec");
  const fresh =
    now?.mode === "work" &&
    !course.spans?.length &&
    !stations.some((s) => begins(s.step))
      ? opening && stepKey(opening.step)
      : undefined;
  // Stations by key (stepKey): with several repositories a step id is no
  // longer one station.
  const here = useMemo(() => {
    const s = shownCurrent(course);
    return s && stepKey(s);
  }, [course]);
  const [choice, setChoice] = useState<{
    at?: string;
    open: Partial<Record<string, boolean>>;
  }>({ at: here, open: {} });
  // The course moved on: the defaults apply again.
  if (choice.at !== here) setChoice({ at: here, open: {} });
  const chosen = choice.at === here ? choice.open : {};
  const [decisions] = useState(() => new Map<string, UserItem>());
  const [earlierOpen, setEarlierOpen] = useState(false);
  const [olderOpen, setOlderOpen] = useState<Partial<Record<string, boolean>>>(
    {},
  );

  // What each station's slots give, asked once per render.
  const slots = new Map(
    stations.map((st) => [
      stepKey(st.step),
      { result: result?.(st), wait: wait?.(st) },
    ]),
  );
  // A station opens when it has something to show.
  const openable = (st: Station) => {
    const s = slots.get(stepKey(st.step));
    return st.items.length > 0 || shows(s?.result) || shows(s?.wait);
  };

  // Open by default: the station the course stands at; once through, the
  // last with items. One standing empty gives way to the station holding
  // the newest item, else the last with items before it. And those holding
  // a waiting card. Last and before: as the list shows them (listed).
  const listed = inOrder(stations);
  const holder = holderOf(listed, items);
  const upTo = listed.findIndex((s) => stepKey(s.step) === here);
  const last = (list: Station[]) => {
    const st = [...list].reverse().find(openable);
    return st && stepKey(st.step);
  };
  const trailBody = trail?.body !== undefined;
  // Open by default: a trail station waiting or running with a body.
  const trailOpenByDefault = trailBody && trail?.state !== "done";
  // A trail station open while the agent does not work: that is where the
  // owner looks, no station of the course opens by itself.
  const past = trailOpenByDefault && now?.mode !== "work";
  const anchor = past
    ? undefined
    : here === undefined
      ? last(listed)
      : upTo >= 0 && openable(listed[upTo])
        ? here
        : (holder ?? last(listed.slice(0, upTo + 1)));
  const held = (st: Station) => st.items.some((it) => waiting.has(it.key));
  // A stale plan check asks the owner whether to check again, at the plan
  // station: open too, and marked as waiting while the course waits on the
  // owner (not while the agent revises the plan).
  const stale = staleCheck(course);
  const looked = (st: Station) =>
    stale !== undefined && now?.mode === "you" && st.step.id === "plan";
  const byDefault = (st: Station) =>
    stepKey(st.step) === anchor || held(st) || (looked(st) && openable(st));
  // The station following keeps in view: the one the course waits on the
  // owner at, its line at its end; else the one holding the newest item;
  // without one, the last open by default, else the current one's header.
  // With the trail station where the owner looks, the end of it all.
  const asking =
    now?.mode === "you" && now.step !== undefined
      ? listed.find(
          (st) =>
            stepKey(st.step) === stepKey(now.step as CourseStep) &&
            shows(slots.get(stepKey(st.step))?.wait),
        )
      : undefined;
  const opened = [...listed].reverse().find(byDefault);
  const followed = past
    ? undefined
    : ((asking && stepKey(asking.step)) ??
      holder ??
      (opened && stepKey(opened.step)) ??
      here);
  // The trail station turned (waiting to running to done): its default
  // applies again.
  const trailTurn = trail?.state;
  const [trailChoice, setTrailChoice] = useState<{
    turn?: string;
    open?: boolean;
  }>({ turn: trailTurn });
  if (trailChoice.turn !== trailTurn) setTrailChoice({ turn: trailTurn });
  const trailOpen = trailBody && (trailChoice.open ?? trailOpenByDefault);

  const divider = (st: Station, n: number, at: string) => (
    <p className="st-div">
      {st.step.id === "mock" || st.step.id === "mock_review"
        ? t("st.roundN", { n: n + 1 })
        : t("st.passN", { n: n + 1 })}
      &ensp;·&ensp;
      <span className="st-div-tm">{timeOf(at)}</span>
    </p>
  );

  // A plan decided is the owner's answer: a bubble after the plan, as if
  // said ("Approve", or the changes asked for). The log keeps no time of the
  // decision: the station's newest decided plan takes the plan step's stamp,
  // an older one's bubble shows no time. The same object while it reads the
  // same (the timeline's Item is memoized).
  const decision = (st: Station, plan: PlanItem): Said | undefined => {
    const r = plan.resolved;
    if (!r) return undefined;
    const text =
      r.decision === "approved"
        ? t("act.approve")
        : r.decision === "rejected"
          ? r.feedback?.trim() || t("act.askChanges")
          : undefined;
    if (text === undefined) return undefined;
    const key = `${plan.key}:decision`;
    const newest = [...st.items]
      .reverse()
      .find((it): it is PlanItem => it.type === "plan" && !!it.resolved);
    const ts = newest === plan ? st.step.at : undefined;
    if (ts === undefined) return { type: "decided", key, text };
    const had = decisions.get(key);
    if (had?.text === text && had.ts === ts) return had;
    const item: UserItem = { type: "user", key, text, ts, origin: "user" };
    decisions.set(key, item);
    return item;
  };

  // The talk the conversation shows: what the result does not, and the
  // owner's plan decisions. An earlier cycle's station has no result: its
  // conversation shows all of its talk.
  const said = (st: Station, talk: TimelineItem[], older: boolean) =>
    talk.flatMap((it): Said[] => {
      const out = !older && inResult?.(st, it) ? [] : [it];
      const d = it.type === "plan" ? decision(st, it) : undefined;
      return d ? [...out, d] : out;
    });
  const sayOne = (it: Said) =>
    it.type === "decided" ? (
      <div key={it.key} className="u-msg">
        <div className="bubble">{it.text}</div>
      </div>
    ) : (
      renderItem(it)
    );

  // The conversation by pass, a divider before every later pass with items.
  // The first station holds what came before any span without a pass: the
  // first cycle's ask and what led to its plan, before its passes.
  const thread = (st: Station, older: boolean) => {
    if (st.passes.length === 0) return said(st, st.talk, older).map(sayOne);
    const inPass = new Set(st.passes.flatMap((p) => p.talk));
    return [
      ...said(
        st,
        st.talk.filter((it) => !inPass.has(it)),
        older,
      ).map(sayOne),
      ...st.passes.map((p, n) => (
        <Fragment key={`${p.span.seq}`}>
          {n > 0 &&
            p.talk.length + p.work.length > 0 &&
            divider(st, n, p.span.at)}
          {said(st, p.talk, older).map(sayOne)}
        </Fragment>
      )),
    ];
  };

  const row = (
    st: Station,
    o: {
      key: string;
      open: boolean;
      openable: boolean;
      pinned?: boolean;
      toggle: () => void;
      wait?: boolean;
      // Marked as waiting though the course does not stand here.
      look?: boolean;
      current?: boolean;
      mark?: ReactNode;
      result?: ReactNode;
      line?: ReactNode;
      live?: TimelineItem;
      // A row of the current cycle: its fact reads the course's results.
      course?: Course;
      // The fresh course's first station: it stands for the agent at work.
      fresh?: boolean;
      // A row of the earlier cycle: no result, all of its talk shows.
      older?: boolean;
    },
  ) => {
    const step = st.step;
    const sid = step.id;
    const name = t(`step.${sid}`);
    // Its repository's name for the reader that hears no head line.
    const heard =
      step.repo !== undefined
        ? t("st.inRepo", { name, repo: repoName(step.repo) })
        : name;
    const fact = o.fresh
      ? t("st.working")
      : summary(t, step, { course: o.course, wait: o.wait });
    const n = st.spans.length;
    // The pill: the mock's round, the review's passes, another station's
    // passes when it ran more than once.
    const reviews = o.course?.passes?.length ?? n;
    const rounds = Math.max(step.round, n);
    // The plan's: the version of its newest plan, when the host counts them.
    const passes =
      sid === "plan" && step.version !== undefined
        ? t("st.version", { n: step.version })
        : sid === "mock" || sid === "mock_review"
          ? rounds > 1
            ? t("st.round", { n: rounds })
            : ""
          : sid === "code_review"
            ? reviews > 1
              ? t("st.passes", { n: reviews })
              : ""
            : n > 1
              ? t("st.passes", { n })
              : "";
    // Running: the time so far, ticking, and no time of day. Waiting on the
    // owner: the time its passes took up to the wait, and since when it
    // waits. Else what its passes took and when the last ended. The mock
    // review's time is the owner's: no duration.
    const running = o.fresh || (step.state === "running" && !o.wait);
    const latest = st.spans[n - 1];
    const stopped = o.wait && now?.since ? Date.parse(now.since) : undefined;
    const spent =
      sid === "mock_review"
        ? undefined
        : took(st.spans, Number.isNaN(stopped) ? undefined : stopped);
    // A wait stamped as it began (the plan at its proposal) took nothing
    // worth a figure.
    const ms =
      o.wait && spent !== undefined && spent < 1000 ? undefined : spent;
    const du = running ? (
      <Elapsed spans={st.spans} since={o.fresh ? now?.since : undefined} />
    ) : ms === undefined ? (
      ""
    ) : (
      duration(ms)
    );
    const time = running
      ? ""
      : o.wait
        ? timeOf(now?.since ?? latest?.at)
        : // The spec ran in another session: when it was approved.
          timeOf(latest?.end ?? latest?.at ?? (sid === "spec" ? step.at : ""));
    const body = `${id}-${o.key}`;
    const state = o.fresh ? "running" : step.state;
    // A stale plan check waits on the owner too (check again or approve),
    // whatever station the course stands at.
    const waits = o.wait === true || o.look === true;
    return (
      <li
        key={o.key}
        className={
          `st-row ${state}` +
          (o.open ? " open" : "") +
          (waits ? " st-wait" : "")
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
          aria-label={t("st.label", { name: heard, fact })}
          onClick={() => {
            if (!o.pinned) o.toggle();
          }}
        >
          <Mark state={state} wait={waits} />
          <span className="st-nm">{name}</span>
          <span className="st-sm">
            <span className="st-fact" title={fact}>
              {fact}
            </span>
            {passes && <span className="st-note">{passes}</span>}
          </span>
          <span className="st-du">{du}</span>
          <span className="st-tm">{time}</span>
          <i
            className={o.openable ? "st-chev" : "st-nochev"}
            aria-hidden="true"
          />
        </button>
        {!o.open && o.mark}
        {o.open && (
          <div className="st-b" id={body}>
            {said(st, st.talk, o.older === true).length > 0 && (
              <div className="st-thr">
                <p className="st-sub">{t("st.talk")}</p>
                {thread(st, o.older === true)}
              </div>
            )}
            {/* Running, the newest is the work: its live row stays next to
                the working row, the result before it. */}
            {running && shows(o.result) && (
              <div className="st-part">{o.result}</div>
            )}
            {st.work.length > 0 && (
              <Work items={st.work} renderItem={renderItem} live={o.live} />
            )}
            {!running && shows(o.result) && (
              <div className="st-part">{o.result}</div>
            )}
            {shows(o.line) && <div className="st-line">{o.line}</div>}
            {o.mark}
          </div>
        )}
      </li>
    );
  };

  const stationRow = (st: Station) => {
    const sid = stepKey(st.step);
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
      course,
      fresh: sid === fresh,
      key: sid,
      open,
      openable: can,
      pinned,
      toggle: () => setChoice({ at: here, open: { ...chosen, [sid]: !open } }),
      wait:
        now?.mode === "you" &&
        now.step !== undefined &&
        stepKey(now.step) === sid,
      look: looked(st),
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
    const sid = stepKey(st.step);
    const can = st.items.length > 0;
    const open = can && olderOpen[sid] === true;
    return row(st, {
      older: true,
      key: `earlier-${sid}`,
      open,
      openable: can,
      toggle: () => setOlderOpen((o) => ({ ...o, [sid]: !open })),
    });
  };

  // The trail station's row: as a station's, its body the view's.
  const trailRow = (tr: Trail) => {
    const body = `${id}-trail-${tr.key}`;
    const can = trailBody;
    return (
      <li
        key={`trail-${tr.key}`}
        className={
          "st-row" +
          (tr.state === "wait"
            ? " st-wait"
            : tr.state === "pending"
              ? " pending"
              : " done") +
          (trailOpen ? " open" : "")
        }
      >
        <button
          type="button"
          className="st-h"
          disabled={!can}
          aria-expanded={can ? trailOpen : undefined}
          aria-controls={trailOpen ? body : undefined}
          aria-label={t("st.label", { name: tr.name, fact: tr.fact })}
          onClick={() => setTrailChoice({ turn: trailTurn, open: !trailOpen })}
        >
          <Sign kind={tr.state} />
          <span className="st-nm">{tr.name}</span>
          <span className="st-sm">
            <span className="st-fact" title={tr.fact}>
              {tr.fact}
            </span>
          </span>
          <span className="st-tm wide">{timeOf(tr.at)}</span>
          <i className={can ? "st-chev" : "st-nochev"} aria-hidden="true" />
        </button>
        {trailOpen && (
          <div className="st-b" id={body}>
            {tr.body}
          </div>
        )}
      </li>
    );
  };

  // The head line over one repository's gate, merge and release.
  const repoHead = (cycle: string) => (repo: string) => (
    <li
      key={`repo-${cycle}-${repo}`}
      className="st-repo"
      aria-label={t("st.repo", { repo })}
      title={repo}
    >
      {repoName(repo)}
    </li>
  );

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
          {earlierOpen &&
            byRepo(inOrder(cycle.stations), olderRow, repoHead("earlier"))}
        </ul>
      )}
      {(stations.length > 0 || trail) && (
        <ul className="st-acc">
          {byRepo(listed, stationRow, repoHead("now"))}
          {trail && trailRow(trail)}
        </ul>
      )}
      {/* No station followed (none open, the course through): at the end. */}
      {!stations.some((s) => stepKey(s.step) === followed) && working}
      {past && <i className="st-end" data-follow-end="" />}
    </div>
  );
}
