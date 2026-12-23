import type { ReactNode } from "react";
import { useTranslation } from "react-i18next";

import type {
  AgentCatalog,
  SessionStatus,
  SessionSummary,
} from "../api/types.gen";
import type { Now } from "../course/model";
import { useStepName } from "../course/Marks";
import { formatDuration, formatNumber } from "../i18n/format";
import { Icon } from "../shell/Icon";
import { moneyText, modelName } from "./Run";
import { sumCosts, type RunModel } from "./model";

export interface StatusView {
  // None at rest at an open step: neither done nor waiting on anyone.
  tone?: "run" | "sun" | "ok" | "err";
  label: string;
}

function waitsOnOwner(status: SessionStatus): boolean {
  return status === "plan" || status === "question" || status === "approval";
}

// useRunStatus is the page's one word on whom the run waits, the pill beside
// the title: the Next card says for what, nothing else repeats it (owner
// decision). Working, it names how far the owner's word goes while one
// stands (the course's go), else the step. sending: the owner's message is
// on its way, so the run no longer waits on the owner. at: the name of the
// station the run stands at.
export function useRunStatus(
  session: SessionSummary,
  now: Now | undefined,
  at: string | undefined,
  sending = false,
): StatusView {
  const { t } = useTranslation("factory");
  const name = useStepName();
  const working = now?.mode === "work" || now?.mode === "machine";
  if (sending && !working) return { tone: "run", label: t("statusWorking") };
  if (session.status === "failed")
    return { tone: "err", label: t("statusFailed") };
  if (
    now?.mode === "you" ||
    (now === undefined && waitsOnOwner(session.status))
  )
    return { tone: "sun", label: t("statusWaiting") };
  if (working || session.status === "working" || session.status === "queued") {
    const through = now && session.course?.go?.through;
    const step = through ? name(through) : at;
    return {
      tone: "run",
      label: step ? t("workingThrough", { step }) : t("statusWorking"),
    };
  }
  if (now?.mode === "rest" && at)
    return { label: t("statusRests", { step: at }) };
  return { tone: "ok", label: t("statusDone") };
}

export function Summary({
  session,
  run,
  at,
}: {
  session: SessionSummary;
  run: RunModel;
  // The name of the station the run stands at.
  at: string | undefined;
}) {
  const { t } = useTranslation("factory");
  const from = Date.parse(session.createdAt);
  const to = Date.parse(session.endedAt ?? session.lastActivityAt);
  const elapsed =
    Number.isNaN(from) || Number.isNaN(to) ? undefined : to - from;

  return (
    <div className="box-card">
      <div className="box-h">
        <span>{t("summary")}</span>
      </div>
      <dl className="facts">
        <dt>{t("step")}</dt>
        <dd>{at ?? "–"}</dd>
        <dt>{t("sessions")}</dt>
        <dd>{formatNumber(run.sessions)}</dd>
        <dt>{t("duration")}</dt>
        <dd>{elapsed === undefined ? "–" : formatDuration(elapsed)}</dd>
      </dl>
    </div>
  );
}

// CostCard is all the money in one place, the orchestrator's own included:
// under the run it hung below the orchestrator's word, away from the steps it
// adds up with (owner decision).
export function CostCard({
  run,
  usage,
  roles,
  catalog,
}: {
  run: RunModel;
  usage: { stale: boolean; failed: boolean };
  // Who does what on which model: worth knowing, not worth showing always
  // (owner decision), so it folds out.
  roles?: ReactNode;
  catalog: AgentCatalog | undefined;
}) {
  const { t } = useTranslation("factory");
  const { t: tc } = useTranslation("course");
  const steps = sumCosts(
    run.steps.map((s) => s.cost).filter((c) => c !== undefined),
  );

  return (
    <div className="box-card cost-card">
      <div className="box-h">
        <span>{t("cost")}</span>
        <span className="cost-total">{moneyText(run.total)}</span>
      </div>
      {usage.stale && <p className="stale-hint">{t("couldNotRefresh")}</p>}
      <dl className="facts">
        <dt>{t("steps")}</dt>
        <dd>{moneyText(steps)}</dd>
        <dt title={t("orchestratingHint")}>{t("orchestrating")}</dt>
        <dd>{moneyText(run.orchestrating.cost)}</dd>
        {run.earlier && (
          <>
            <dt>{tc("earlier", { count: run.earlier.cycles })}</dt>
            <dd>{moneyText(run.earlier.cost)}</dd>
          </>
        )}
      </dl>
      {run.byModel.length > 0 && (
        <div className="brk">
          <h3 className="brk-h">{t("costByModel")}</h3>
          <div className="model-rows">
            {run.byModel.map((m) => (
              <div className="model-row" key={`${m.provider} ${m.model}`}>
                <span className="nm">
                  {modelName(catalog, m.model, m.provider)}
                </span>
                <span className="amt">{moneyText(m.cost)}</span>
              </div>
            ))}
          </div>
        </div>
      )}
      {roles && (
        <details className="brk">
          <summary className="brk-h">
            {t("roles")}
            <Icon name="chevRight" className="fchev" />
          </summary>
          {roles}
        </details>
      )}
    </div>
  );
}
