import { useEffect, useId, useRef, useState } from "react";
import { useTranslation } from "react-i18next";

import type { Course, CourseStep } from "../api/types.gen";
import { formatDateTime } from "../i18n/format";
import { doneCount, needsLook, short, summary, why } from "./model";
import "./course.css";

// Dot is a step's mark: a check when stamped, a sign for what wants a look.
export function Dot({ state }: { state: CourseStep["state"] }) {
  const glyph =
    state === "stale" || state === "overridden"
      ? "!"
      : state === "missing" || state === "refused"
        ? "×"
        : "";
  return (
    <span className="cs-dot" aria-hidden="true">
      {state === "done" ? (
        <svg viewBox="0 0 24 24">
          <path d="M5 12.5l4.5 4.5L19 7.5" />
        </svg>
      ) : (
        glyph
      )}
    </span>
  );
}

// CourseStrip is an orchestrator session's stamps under the recap line: one
// per step, each opening what Flow saw for it. Narrow, the stamped steps fold
// into a count and only those that want a look stay.
export function CourseStrip({ course }: { course: Course }) {
  const { t } = useTranslation("course");
  // By step id: mock and fixes enter the list once they run, which shifts
  // the steps after them.
  const [open, setOpen] = useState<CourseStep["id"] | null>(null);
  const wrap = useRef<HTMLDivElement>(null);
  const popId = useId();

  useEffect(() => {
    if (open === null) return;
    const onDown = (e: MouseEvent) => {
      if (!wrap.current?.contains(e.target as Node)) setOpen(null);
    };
    const onKey = (e: KeyboardEvent) => {
      if (e.key === "Escape") setOpen(null);
    };
    document.addEventListener("mousedown", onDown);
    document.addEventListener("keydown", onKey);
    return () => {
      document.removeEventListener("mousedown", onDown);
      document.removeEventListener("keydown", onKey);
    };
  }, [open]);

  const steps = course.steps;
  const anyLook = steps.some(needsLook);
  // Narrow: the steps that want a look, else the furthest one stamped (the
  // merge stays in view while the release is still to come).
  const furthest = steps.reduce(
    (last, s, i) => (s.state !== "pending" ? i : last),
    -1,
  );
  const keep = (s: CourseStep, i: number) =>
    anyLook ? needsLook(s) : i === (furthest < 0 ? steps.length - 1 : furthest);
  const shown = steps.find((s) => s.id === open);

  return (
    <div className="course-bar" ref={wrap}>
      <div className="course" role="list" aria-label={t("label")}>
        <div className="cs-cnt">
          ✓ {t("stamped", { done: doneCount(course), total: steps.length })}
        </div>
        {!course.guard && (
          <div className="cs-off" title={t("guardOffTitle")}>
            {t("guardOff")}
          </div>
        )}
        {steps.map((s, i) => (
          <div
            role="listitem"
            key={s.id}
            className={"cs-st " + s.state + (keep(s, i) ? " keep" : "")}
          >
            <button
              type="button"
              aria-expanded={open === s.id}
              aria-controls={open === s.id ? popId : undefined}
              onClick={() => setOpen(open === s.id ? null : s.id)}
            >
              <Dot state={s.state} />
              <span className="cs-ln" />
              <span className="cs-lb">
                {t(`step.${s.id}`)}
                {s.round > 1 && (
                  <span
                    className="cs-round"
                    title={t("round", { n: s.round })}
                    aria-label={t("round", { n: s.round })}
                  >
                    {" "}
                    ↺{s.round}
                  </span>
                )}
              </span>
              <span className="cs-sm" title={summary(t, s)}>
                {summary(t, s)}
              </span>
            </button>
          </div>
        ))}
      </div>
      {shown && (
        <div
          id={popId}
          className="cs-pop"
          role="region"
          aria-label={t(`step.${shown.id}`)}
        >
          <h4>
            <span className={shown.state}>
              <Dot state={shown.state} />
            </span>
            {t(`step.${shown.id}`)}
            <span className={"w c-" + shown.state}>
              {t(`state.${shown.state}`)}
            </span>
          </h4>
          {shown.state === "pending" ? (
            <p className="cs-why">{t("nothingYet")}</p>
          ) : (
            <dl>
              <dt>{t("fact")}</dt>
              <dd>{summary(t, shown)}</dd>
              <dt>{t("source")}</dt>
              <dd>{t(`sourceOf.${shown.id}`)}</dd>
              {shown.commit && (
                <>
                  <dt>{t("commit")}</dt>
                  <dd className="cs-sha">{short(shown.commit)}</dd>
                </>
              )}
              {shown.level && (
                <>
                  <dt>{t("level")}</dt>
                  <dd>{shown.level}</dd>
                </>
              )}
              {shown.at && (
                <>
                  <dt>{t("time")}</dt>
                  <dd>{formatDateTime(new Date(shown.at))}</dd>
                </>
              )}
            </dl>
          )}
          {why(t, shown) && <p className="cs-why">{why(t, shown)}</p>}
          <p className="cs-src">{t("footnote")}</p>
        </div>
      )}
    </div>
  );
}
