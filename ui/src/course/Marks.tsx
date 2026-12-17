import { useContext } from "react";
import { useTranslation } from "react-i18next";

import type { CourseStep, CourseStepId } from "../api/types.gen";
import { modelLabel, useLoadedCatalog } from "../composer/catalog";
import type { MarkerItem, ResultItem } from "../timeline/fold";
import { ListedSession } from "../timeline/SessionLink";
import { useFormatDuration } from "../timeline/time";
import { repoName, stepKey, stepOf, summary, timeOf, took } from "./model";
import { resultData, resultOf } from "./results";
import { StampMark } from "./StampMark";
import "./course.css";

// markerId is the element id of a step's marker: the slip scrolls to it.
export function markerId(key: string): string {
  return `mk-${key}`;
}

// openMarker shows a step's marker: unfolded, in the middle of the view.
export function openMarker(key: string) {
  const el = document.getElementById(markerId(key));
  if (!el) return;
  if (el.getAttribute("aria-expanded") === "false") el.click();
  el.scrollIntoView?.({ block: "center", behavior: "smooth" });
}

// keyOf is the step key (stepKey) of a marker's pass.
export function keyOf(item: MarkerItem): string {
  return stepKey({ id: item.span.step, repo: item.span.repo });
}

// MarkState is how a marker reads: done once its pass ended,
// waiting on the owner, running, or at rest: a pass that never ended in a
// session that runs no more (a frozen spec, rest).
export type MarkState = "done" | "wait" | "run" | "rest";

export function markState(
  item: MarkerItem,
  wait: boolean,
  rest = false,
): MarkState {
  if (wait) return "wait";
  if (item.span.end !== undefined) return "done";
  return rest ? "rest" : "run";
}

// useStepName is a step's name, with its repository when it names one.
export function useStepName() {
  const { t } = useTranslation("course");
  return (id: CourseStepId, repo?: string) => {
    const name: string = t(`step.${id}`);
    return repo === undefined
      ? name
      : t("mark.inRepo", { name, repo: repoName(repo) });
  };
}

// useStepModel is the model a step's latest pass ran on, as the catalog
// names it: the course's, a spec step's its spec session's while listed;
// undefined for a step no model runs or one its host told none of.
export function useStepModel() {
  const catalog = useLoadedCatalog();
  const listed = useContext(ListedSession);
  return (step: CourseStep | undefined): string | undefined => {
    if (!step) return undefined;
    let { provider, model } = step;
    if (step.id === "spec" && step.spec) {
      const s = listed?.(step.spec.sessionId);
      provider = s?.provider;
      model = s?.model;
    }
    if (!model) return undefined;
    return provider ? modelLabel(catalog, provider, model) : model;
  };
}

// StepModel is a step's model after its name, a middot before it.
function StepModel({
  model,
  className,
}: {
  model: string | undefined;
  className: string;
}) {
  const { t } = useTranslation("course");
  if (!model) return null;
  return (
    <span className={className}>
      {t("sm.sep")}
      {model}
    </span>
  );
}

// StepMarker is where a pass of a step began: a divider in the stream
// with the step's fact as of that pass, when it began or, once done, the
// slip's stamp at its end and what it took. It
// folds its section, the items up to the next marker.
export function StepMarker({
  item,
  open,
  wait,
  rest = false,
  newest,
  current,
  onToggle,
}: {
  item: MarkerItem;
  open: boolean;
  // The course waits on the owner at this pass.
  wait: boolean;
  // The session runs no more (a frozen spec): a pass never ended rests, its
  // running fact ("awaiting your look") is no longer true.
  rest?: boolean;
  // The stream's newest pass of its step: its step's state is this pass's.
  newest: boolean;
  // A pass of the current cycle: only these carry the step key the slip
  // reads (useStepInView); the slip shows the current cycle only.
  current: boolean;
  onToggle: () => void;
}) {
  const { t } = useTranslation("course");
  const duration = useFormatDuration();
  const name = useStepName();
  const modelOf = useStepModel();
  const sp = item.span;
  const state = markState(item, wait, rest);
  const step = stepOf(item.course, sp.step, sp.repo);
  const fact =
    step && state !== "rest"
      ? summary(t, step, { course: item.course, wait })
      : "";
  const ms = sp.end !== undefined ? took([sp]) : undefined;
  // An ended pass is done unless it is its step's newest and the step is
  // not (a refused merge, a red gate): that one keeps its bare time.
  const passed = !newest || step?.state === "done";
  // Done: the slip's stamp at the pass's end, then what it took.
  const time =
    state === "done" && passed && ms !== undefined ? (
      <>
        <StampMark stamp="done" at={sp.end} />
        <span>{duration(ms)}</span>
      </>
    ) : (
      [timeOf(sp.at), ms !== undefined ? duration(ms) : ""]
        .filter((s) => s !== "")
        .join(t("res.sep"))
    );
  return (
    <button
      type="button"
      id={markerId(item.key)}
      data-step={current ? keyOf(item) : undefined}
      className={`mk ${state}`}
      aria-expanded={open}
      onClick={onToggle}
    >
      <span className="mk-d" aria-hidden="true" />
      <b>{name(sp.step, sp.repo)}</b>
      <StepModel model={modelOf(step)} className="mk-m" />
      <span className="mk-f">{fact}</span>
      <span className="mk-t">{time}</span>
      <i className="mk-chev" aria-hidden="true" />
    </button>
  );
}

// ResultRow is a step's result as one course change left it: the newest of
// its step in full, an earlier one as one line with the fact it had then.
export function ResultRow({
  item,
  full,
  sessionId,
}: {
  item: ResultItem;
  full: boolean;
  sessionId: string;
}) {
  const { t } = useTranslation("course");
  const name = useStepName();
  const modelOf = useStepModel();
  const step = stepOf(item.course, item.step, item.repo);
  if (!step) return null;
  const fact = summary(t, step, { course: item.course });
  const data = full ? resultData(item.course, step) : undefined;
  return (
    <section
      className={data ? "res" : "res res-old"}
      aria-label={name(step.id, step.repo)}
    >
      <header className="res-h">
        <b>{name(step.id, step.repo)}</b>
        <StepModel model={modelOf(step)} className="res-m" />
        <span className="res-f">{fact}</span>
        {!data && <span className="res-t">{timeOf(item.at)}</span>}
      </header>
      {data && <div className="res-b">{resultOf(data, sessionId)}</div>}
    </section>
  );
}
