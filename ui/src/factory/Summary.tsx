import type { ReactNode } from "react";
import { useTranslation } from "react-i18next";

import type {
  AgentCatalog,
  SessionStatus,
  SessionSummary,
} from "../api/types.gen";
import type { Now } from "../course/model";
import { useStepName } from "../course/Marks";
import { formatDuration, formatNumber, formatTime } from "../i18n/format";
import { Icon } from "../shell/Icon";
import { moneyText, modelName } from "./Run";
import type { RunModel } from "./model";

export interface StatusView {
  tone: "run" | "sun" | "ok" | "err";
  label: string;
}

function waitsOnOwner(status: SessionStatus): boolean {
  return status === "plan" || status === "question" || status === "approval";
}

// useRunStatus is the page's one word on whom the run waits, the pill beside
// the title: the Next card says for what, nothing else repeats it (owner
// decision). Working, it names how far the owner's word goes while one
// stands (the course's go), else the step. sending: the owner's message is
// on its way, so the run no longer waits on the owner.
export function useRunStatus(
  session: SessionSummary,
  now: Now | undefined,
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
    const step = through
      ? name(through)
      : now?.step
        ? name(now.step.id, now.step.repo)
        : undefined;
    return {
      tone: "run",
      label: step ? t("workingThrough", { step }) : t("statusWorking"),
    };
  }
  return { tone: "ok", label: t("statusDone") };
}

export function Summary({
  session,
  run,
  usage,
  now,
  roles,
  catalog,
}: {
  session: SessionSummary;
  run: RunModel;
  usage: { stale: boolean; failed: boolean };
  now: Now | undefined;
  // Who does what on which model: worth knowing, not worth showing always
  // (owner decision), so it folds out.
  roles?: ReactNode;
  catalog: AgentCatalog | undefined;
}) {
  const { t } = useTranslation("factory");
  const name = useStepName();
  const step = now?.step ? name(now.step.id, now.step.repo) : "–";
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
        <dd>{step}</dd>
        <dt>{t("sessions")}</dt>
        <dd>{formatNumber(run.sessions)}</dd>
        <dt>{t("duration")}</dt>
        <dd>{elapsed === undefined ? "–" : formatDuration(elapsed)}</dd>
        <dt>{t("cost")}</dt>
        <dd>
          <span>{moneyText(run.total)}</span>
          {run.asOf !== undefined && (
            <span className="asof">
              {" "}
              {t("asOf", { at: formatTime(new Date(run.asOf)) })}
            </span>
          )}
          {usage.stale && (
            <span className="stale-hint"> {t("couldNotRefresh")}</span>
          )}
        </dd>
      </dl>
      {run.byModel.length > 0 && (
        <div className="brk">
          <h3 className="brk-h">{t("costByModel")}</h3>
          <div className="model-rows">
            {run.byModel.map((m) => (
              <div className="model-row" key={m.model}>
                <span className="nm">
                  {m.label ?? modelName(catalog, m.model) ?? m.model}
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
