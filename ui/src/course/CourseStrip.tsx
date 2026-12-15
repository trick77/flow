import { useLayoutEffect, useRef } from "react";
import { useTranslation } from "react-i18next";

import type { Course, CourseState, CourseStep } from "../api/types.gen";
import type { StationItem, TimelineItem } from "../timeline/fold";
import type { Trail } from "./BuildChoice";
import { keyOf, markerId, markState, useStepName } from "./Marks";
import { shownSteps, stepKey, unitsOf } from "./model";
import "./course.css";

// open shows a station's marker: unfolded, in the middle of the view.
function open(key: string) {
  const el = document.getElementById(markerId(key));
  if (!el) return;
  if (el.getAttribute("aria-expanded") === "false") el.click();
  el.scrollIntoView?.({ block: "center", behavior: "smooth" });
}

// CourseStrip is where the course stands, under the session's title: its
// passes in time (a step again for each pass), then the steps still to
// come. A pass opens its marker in the stream.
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
  // The current station (the newest pass still open, else the newest) at
  // the strip's start, the steps to come to its right; one earlier station
  // stays in view before it.
  const running = passes.filter((p) => p.span.end === undefined);
  const at = (running[running.length - 1] ?? passes[passes.length - 1])?.key;
  useLayoutEffect(() => {
    const el = nav.current;
    const cur = el?.querySelector<HTMLElement>("[data-current]");
    if (!el || !cur) return;
    const prev = cur.previousElementSibling as HTMLElement | null;
    const left = (prev ?? cur).getBoundingClientRect().left;
    el.scrollLeft += left - el.getBoundingClientRect().left - 8;
  }, [at]);
  if (passes.length === 0 && !course) return null;
  const newest = new Map(passes.map((p) => [keyOf(p), p]));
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
  // Before the passes the steps begun with no pass seen (a course known only
  // from git, an older host's without spans), after them the steps to come;
  // each as its state says.
  const steps = course ? shownSteps(course) : [];
  const unseen = steps.filter(
    (s) => s.state !== "pending" && !newest.has(stepKey(s)),
  );
  const coming = steps.filter((s) => s.state === "pending");
  const stateOf = (s: CourseState) =>
    s === "running" || s === "ci"
      ? "run"
      : s === "pending" || s === "off" || s === "none"
        ? "pending"
        : "done";
  const plain = (s: CourseStep) => (
    <span key={`step-${stepKey(s)}`} className={`stn ${stateOf(s.state)}`}>
      <span className="stn-d" aria-hidden="true" />
      {name(s.id, s.repo)}
    </span>
  );
  return (
    <nav ref={nav} className="strip" aria-label={t("label")}>
      {unseen.map(plain)}
      {passes.map((p) => {
        const state = markState(
          p,
          waitsAt === keyOf(p) && newest.get(keyOf(p)) === p,
        );
        return (
          <button
            key={p.key}
            type="button"
            data-current={p.key === at || undefined}
            className={`stn ${state}`}
            onClick={() => open(p.key)}
          >
            <span className="stn-d" aria-hidden="true" />
            {name(p.span.step, p.span.repo)}
            {note(p) && <span className="stn-n">{note(p)}</span>}
          </button>
        );
      })}
      {coming.map(plain)}
      {tail && (
        <span className={`stn ${tail.state}`} title={tail.fact}>
          <span className="stn-d" aria-hidden="true" />
          {tail.name}
        </span>
      )}
    </nav>
  );
}
