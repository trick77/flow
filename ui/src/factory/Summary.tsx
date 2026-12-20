import { useTranslation } from "react-i18next";

import type {
  AgentCatalog,
  SessionStatus,
  SessionSummary,
} from "../api/types.gen";
import type { Now } from "../course/model";
import { useStepName } from "../course/Marks";
import { formatDuration, formatNumber, formatTime } from "../i18n/format";
import { moneyText, modelName } from "./Run";
import type { RunModel } from "./model";

export interface StatusView {
  tone: "run" | "sun" | "ok" | "err";
  label: string;
}

function waitsOnOwner(status: SessionStatus): boolean {
  return status === "plan" || status === "question" || status === "approval";
}

export function useRunStatus(
  session: SessionSummary,
  now: Now | undefined,
): StatusView {
  const { t } = useTranslation("factory");
  const name = useStepName();
  if (session.status === "failed")
    return { tone: "err", label: t("statusFailed") };
  if (
    now?.mode === "you" ||
    (now === undefined && waitsOnOwner(session.status))
  )
    return { tone: "sun", label: t("statusWaiting") };
  if (
    now?.mode === "work" ||
    now?.mode === "machine" ||
    session.status === "working" ||
    session.status === "queued"
  ) {
    const step = now?.step ? name(now.step.id, now.step.repo) : undefined;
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
  catalog,
}: {
  session: SessionSummary;
  run: RunModel;
  usage: { stale: boolean; failed: boolean };
  now: Now | undefined;
  catalog: AgentCatalog | undefined;
}) {
  const { t } = useTranslation("factory");
  const name = useStepName();
  const status = useRunStatus(session, now);
  const waiting =
    now?.mode === "you" || (now === undefined && waitsOnOwner(session.status))
      ? t("waitingYou")
      : now?.mode === "machine"
        ? t("waitingMachine")
        : t("waitingNobody");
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
        <dt>{t("state")}</dt>
        <dd>
          <span className={`label-pill sig-pill pill-${status.tone}`}>
            {status.label}
          </span>
        </dd>
        <dt>{t("waitingOn")}</dt>
        <dd>{waiting}</dd>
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
    </div>
  );
}
