import { Fragment, useLayoutEffect, useRef, type ReactElement } from "react";
import { useTranslation } from "react-i18next";

import {
  COURSE_STEP_ID_VALUES,
  type Course,
  type CourseState,
  type CourseStepId,
} from "../api/types.gen";
import type { StationItem, TimelineItem } from "../timeline/fold";
import type { Trail } from "./BuildChoice";
import { keyOf, markerId, useStepName } from "./Marks";
import {
  offState,
  phaseOf,
  shownSteps,
  stepKey,
  unitsOf,
  type Phase,
} from "./model";
import "./course.css";

// open shows a station's marker: unfolded, in the middle of the view.
function open(key: string) {
  const el = document.getElementById(markerId(key));
  if (!el) return;
  if (el.getAttribute("aria-expanded") === "false") el.click();
  el.scrollIntoView?.({ block: "center", behavior: "smooth" });
}

// Look is how an entry reads: warn for a stamp that wants a look (stale,
// overridden), bad for one that is missing or refused.
type Look = "done" | "run" | "wait" | "pending" | "warn" | "bad";

// Entry is one step in the strip, with its passes in time.
interface Entry {
  key: string;
  id: CourseStepId;
  repo?: string;
  look: Look;
  passes: StationItem[];
}

// stateLook is a step's look by its course state, its passes aside.
const stateLook = (s: CourseState): Look | undefined =>
  s === "running" || s === "ci"
    ? "run"
    : s === "pending"
      ? "pending"
      : s === "stale" || s === "overridden"
        ? "warn"
        : s === "missing" || s === "refused"
          ? "bad"
          : undefined;

// passLook is the look by a step's newest pass: running until it ended.
const passLook = (p: StationItem | undefined): Look =>
  p !== undefined && p.span.end === undefined ? "run" : "done";

const order = (id: CourseStepId) => COURSE_STEP_ID_VALUES.indexOf(id);

function Mark({ look }: { look: Look }) {
  return (
    <span className="stn-d" aria-hidden="true">
      {look === "done" && (
        <svg viewBox="0 0 10 10">
          <path d="M2 5.3 4.1 7.3 8 2.8" />
        </svg>
      )}
    </span>
  );
}

function Arrow() {
  return (
    <svg className="stn-arw" viewBox="0 0 14 10" aria-hidden="true">
      <path d="M1 5h11.5M9 1.8 12.5 5 9 8.2" />
    </svg>
  );
}

// CourseStrip is where the course stands, under the session's title: each
// step once in the course's order, its passes counted, joined by arrows. A
// phase done or still to come folds into one entry; a step's entry opens
// its newest pass's marker in the stream.
export function CourseStrip({
  items,
  course,
  waitsAt,
  tail,
}: {
  items: readonly TimelineItem[];
  course?: Course;
  // The step key the course waits on the owner at.
  waitsAt?: string;
  // A step after the course's (a spec session's Build).
  tail?: Trail;
}) {
  const { t } = useTranslation("course");
  const name = useStepName();
  const nav = useRef<HTMLElement>(null);
  const passes = items.filter((i): i is StationItem => i.type === "station");
  const byKey = new Map<string, StationItem[]>();
  for (const p of passes) {
    const k = keyOf(p);
    byKey.set(k, [...(byKey.get(k) ?? []), p]);
  }
  // The course's steps, then a step seen only by its passes (an older
  // host's course) after the last step that comes no later.
  // A step that does not apply (off) or not in this cycle (none) is left
  // out, its passes with it.
  const steps = course ? shownSteps(course) : [];
  const off = new Set(
    steps.filter((s) => offState(s.state)).map((s) => stepKey(s)),
  );
  const entries: Entry[] = steps
    .filter((s) => !offState(s.state))
    .map((s) => {
      const key = stepKey(s);
      const ps = byKey.get(key) ?? [];
      const look: Look =
        waitsAt === key
          ? "wait"
          : (stateLook(s.state) ?? passLook(ps[ps.length - 1]));
      return { key, id: s.id, repo: s.repo, look, passes: ps };
    });
  for (const [key, ps] of byKey) {
    if (off.has(key) || entries.some((e) => e.key === key)) continue;
    const { step, repo } = ps[0].span;
    const newest = ps[ps.length - 1];
    let at = entries.length;
    while (at > 0 && order(entries[at - 1].id) > order(step)) at--;
    entries.splice(at, 0, {
      key,
      id: step,
      repo,
      look: waitsAt === key ? "wait" : passLook(newest),
      passes: ps,
    });
  }
  // The current entry, at the strip's start: the step running, else the one
  // waiting on the owner, else the newest pass's.
  const newestPass = passes.reduce<StationItem | undefined>(
    (a, p) => (a === undefined || p.seq > a.seq ? p : a),
    undefined,
  );
  const at =
    [...entries].reverse().find((e) => e.look === "run")?.key ??
    entries.find((e) => e.look === "wait")?.key ??
    (newestPass ? keyOf(newestPass) : undefined);
  // A phase folding or unfolding moves the entries: the strip scrolls again.
  const sig = entries.map((e) => `${e.key}:${e.look}`).join(" ");
  useLayoutEffect(() => {
    const el = nav.current;
    const cur = el?.querySelector<HTMLElement>("[data-current]");
    if (!el || !cur) return;
    let prev = cur.previousElementSibling;
    while (prev && !prev.classList.contains("stn")) {
      prev = prev.previousElementSibling;
    }
    // Where each lies with the strip scrolled to its start: the current
    // entry that fits from there leaves the strip at its start.
    const origin = el.getBoundingClientRect().left - el.scrollLeft;
    const left = (prev ?? cur).getBoundingClientRect().left - origin;
    const right = cur.getBoundingClientRect().right - origin;
    const pad = parseFloat(getComputedStyle(el).paddingLeft) || 0;
    el.scrollLeft = right <= el.clientWidth ? 0 : left - pad;
  }, [at, sig]);
  if (passes.length === 0 && !course) return null;
  // The plan's version, the units done, as of the pass.
  const note = (p: StationItem) => {
    if (p.span.step === "units") {
      const units = unitsOf(p.course, "units");
      const done = units.filter((u) => u.state === "done").length;
      return units.length > 0
        ? t("st.units", { done, total: units.length })
        : "";
    }
    const version =
      p.span.step === "plan"
        ? p.course.steps.find((s) => s.id === "plan")?.version
        : undefined;
    return version !== undefined ? t("st.version", { n: version }) : "";
  };
  const step = (e: Entry) => {
    const newest = e.passes[e.passes.length - 1];
    const n = newest ? note(newest) : "";
    const body = (
      <>
        <Mark look={e.look} />
        {name(e.id, e.repo)}
        {e.passes.length > 1 && (
          <span className="stn-n">{t("st.times", { n: e.passes.length })}</span>
        )}
        {n && <span className="stn-n">{n}</span>}
        {e.look === "wait" && <span className="stn-h">{t("st.waiting")}</span>}
      </>
    );
    const cls = `stn ${e.look}`;
    const current = e.key === at || undefined;
    return newest ? (
      <button
        key={e.key}
        type="button"
        className={cls}
        data-current={current}
        onClick={() => open(newest.key)}
      >
        {body}
      </button>
    ) : (
      <span key={e.key} className={cls} data-current={current}>
        {body}
      </span>
    );
  };
  // Consecutive steps of one phase; a phase of two steps or more folds
  // when all are done or all still to come.
  const groups: { phase: Phase; entries: Entry[] }[] = [];
  for (const e of entries) {
    const phase = phaseOf(e.id);
    const last = groups[groups.length - 1];
    if (last?.phase === phase) last.entries.push(e);
    else groups.push({ phase, entries: [e] });
  }
  const pills: ReactElement[] = [];
  for (const g of groups) {
    const look = g.entries[0].look;
    const folds =
      g.entries.length > 1 &&
      (look === "done" || look === "pending") &&
      g.entries.every((e) => e.look === look);
    if (!folds) {
      pills.push(...g.entries.map(step));
      continue;
    }
    const key = `phase-${g.phase}-${g.entries[0].key}`;
    const title = g.entries.map((e) => name(e.id, e.repo)).join(" → ");
    const current = g.entries.some((e) => e.key === at) || undefined;
    const newest = g.entries
      .flatMap((e) => e.passes)
      .reduce<StationItem | undefined>(
        (a, p) => (a === undefined || p.seq > a.seq ? p : a),
        undefined,
      );
    const body = (
      <>
        <Mark look={look} />
        {t(`phase.${g.phase}`)}
      </>
    );
    pills.push(
      newest ? (
        <button
          key={key}
          type="button"
          className={`stn ${look}`}
          title={title}
          data-current={current}
          onClick={() => open(newest.key)}
        >
          {body}
        </button>
      ) : (
        <span
          key={key}
          className={`stn ${look}`}
          title={title}
          data-current={current}
        >
          {body}
        </span>
      ),
    );
  }
  if (tail) {
    pills.push(
      <span key="tail" className={`stn trail ${tail.state}`} title={tail.fact}>
        <Mark look={tail.state} />
        {tail.name}
        {tail.state === "wait" && (
          <span className="stn-h">{t("st.waiting")}</span>
        )}
      </span>,
    );
  }
  return (
    <nav ref={nav} className="strip" aria-label={t("label")}>
      {pills.map((p, i) => (
        <Fragment key={p.key}>
          {i > 0 && <Arrow />}
          {p}
        </Fragment>
      ))}
    </nav>
  );
}
