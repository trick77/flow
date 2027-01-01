import { useContext } from "react";
import { useTranslation } from "react-i18next";

import type { CourseStep, CourseStepId } from "../api/types.gen";
import { modelLabel, useLoadedCatalog } from "../composer/catalog";
import type { MarkerItem, ResultItem } from "../timeline/fold";
import { ListedSession } from "../timeline/SessionLink";
import {
  formatClock,
  formatDuration,
  formatNumber,
  sentence,
} from "../i18n/format";
import { repoName } from "../shell/repos";
import { stepKey, stepOf, summary, took } from "./model";
import { resultData, resultOf } from "./results";
import { StepTime } from "./StepTime";
import "./course.css";

// keyOf is the step key (stepKey) of a marker's pass.
export function keyOf(item: MarkerItem): string {
  return stepKey({ id: item.span.step, repo: item.span.repo });
}

// MarkState is how a marker reads: done once its pass ended,
// waiting on the owner, running, or at rest: a pass that never ended in a
// session that runs no more (a frozen spec, rest).
type MarkState = "done" | "wait" | "run" | "rest";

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
function useStepModel() {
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

// StepMarker is where a pass of a step began: a divider in the stream, in the
// factory run's columns: when it began, the step, its fact as of that pass,
// what it took and its model. It folds its section, the items up to the next
// marker.
export function StepMarker({
  item,
  open,
  wait,
  rest = false,
  newest,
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
  onToggle: () => void;
}) {
  const { t } = useTranslation("course");
  const name = useStepName();
  const modelOf = useStepModel();
  const sp = item.span;
  const state = markState(item, wait, rest);
  const step = stepOf(item.course, sp.step, sp.repo);
  const said =
    step && state !== "rest"
      ? summary(t, step, { course: item.course, wait })
      : "";
  // An ended plan not approved is no longer being drafted: its version says
  // which.
  const fact =
    state === "done" &&
    sp.step === "plan" &&
    step?.state === "running" &&
    step.version
      ? t("st.version", { n: formatNumber(step.version) })
      : said;
  const ms = sp.end !== undefined ? took([sp]) : undefined;
  // Only the newest pass is its step's state; an earlier one ended.
  const failed =
    newest &&
    state === "done" &&
    (step?.state === "missing" ||
      step?.state === "failed" ||
      step?.state === "refused");
  const model = modelOf(step);
  return (
    <button
      type="button"
      className={`mk ${failed ? "fail" : state}`}
      aria-expanded={open}
      onClick={onToggle}
    >
      <span className="mk-d" aria-hidden="true" />
      <StepTime at={sp.at} className="mk-t" />
      <b>{name(sp.step, sp.repo)}</b>
      <span className="mk-f">{fact && sentence(fact)}</span>
      <span className="mk-took">
        {ms !== undefined &&
          (ms < 60_000 ? formatClock(ms) : formatDuration(ms))}
      </span>
      <span className="mk-m" title={model}>
        {model}
      </span>
      <i className="mk-chev" aria-hidden="true" />
    </button>
  );
}

// ResultRow is what a step produced, as its newest course change left it;
// nothing for a step with no more to show than its marker says.
export function ResultRow({
  item,
  sessionId,
}: {
  item: ResultItem;
  sessionId: string;
}) {
  const { t } = useTranslation("course");
  const name = useStepName();
  const step = stepOf(item.course, item.step, item.repo);
  const data = step && resultData(item.course, step);
  if (!step || !data) return null;
  return (
    <section className="res" aria-label={name(step.id, step.repo)}>
      <header className="res-h">
        <b>{name(step.id, step.repo)}</b>
        <span className="res-f">
          {summary(t, step, { course: item.course })}
        </span>
      </header>
      <div className="res-b">{resultOf(data, sessionId)}</div>
    </section>
  );
}
