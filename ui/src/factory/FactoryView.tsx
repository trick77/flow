import { useEffect, useRef, useState, type ReactNode } from "react";
import { useTranslation } from "react-i18next";

import type { AgentCatalog, SessionSummary } from "../api/types.gen";
import { useLoadedCatalog } from "../composer/catalog";
import { stepKey, type Now } from "../course/model";
import { useStepName } from "../course/Marks";
import { formatDateTime } from "../i18n/format";
import { SEP } from "../i18n/middot";
import { RecapLine, RecapNote, type Recap } from "../shell/Recap";
import { Icon } from "../shell/Icon";
import { ProjectBadge } from "../shell/ProjectBadge";
import { Latest } from "./Latest";
import { Run } from "./Run";
import { Summary, useRunStatus } from "./Summary";
import type { RunModel, latest } from "./model";
import "../signals/signals.css";
import "./factory.css";

export interface FactoryViewProps {
  session: SessionSummary;
  projectName?: string;
  run: RunModel;
  usage: { stale: boolean; failed: boolean };
  now?: Now;
  recap: Recap;
  latest: ReturnType<typeof latest>;
  next?: ReactNode;
  asks?: boolean;
  // sending: the owner's message is on its way; the run waits on them no more.
  sending?: boolean;
  conversation: ReactNode;
  composer: ReactNode;
  // The composition's roles, for the Summary card.
  roles?: ReactNode;
  catalog?: AgentCatalog;
}

export function FactoryView({
  session,
  projectName,
  run,
  usage,
  now,
  recap,
  latest,
  next,
  asks,
  sending = false,
  conversation,
  composer,
  roles,
  catalog: catalogProp,
}: FactoryViewProps) {
  const { t } = useTranslation("factory");
  const name = useStepName();
  const loadedCatalog = useLoadedCatalog();
  const catalog = catalogProp ?? loadedCatalog;
  const status = useRunStatus(session, now, sending);
  const asksOn = asks === true;
  const [conversationOpen, setConversationOpen] = useState(asksOn);
  const [wasAsks, setWasAsks] = useState(asksOn);
  const details = useRef<HTMLDetailsElement>(null);

  if (asksOn !== wasAsks) {
    setWasAsks(asksOn);
    if (asksOn) setConversationOpen(true);
  }

  useEffect(() => {
    if (asksOn) details.current?.scrollIntoView?.({ block: "nearest" });
  }, [asksOn]);

  const openConversation = () => {
    setConversationOpen(true);
    details.current?.scrollIntoView?.({ block: "nearest" });
  };

  const waitKey =
    now?.mode === "you" && now.step ? stepKey(now.step) : undefined;
  const step = now?.step ? name(now.step.id, now.step.repo) : undefined;
  const hasNext = next !== undefined && next !== null && next !== false;
  // A failed run goes on with the owner's reply only, whatever its course.
  const failed = session.status === "failed";
  const nextWaiting = !sending && (asksOn || failed || now?.mode === "you");

  // What the owner can do, never that they are waited on: the pill says that.
  const task = !nextWaiting
    ? undefined
    : asksOn || (now?.why !== "stopped" && !failed)
      ? t("asks")
      : step
        ? t("stoppedAt", { step })
        : t("stopped");

  return (
    <div className="factory">
      <div className="page">
        <div className="page-in">
          <div className="page-top">
            <div className="page-head">
              <span className="sig-head">
                <span className="src">
                  <Icon name="agent" />
                  {t("orchestrator")}
                </span>
                {projectName !== undefined && (
                  <span className="p">
                    <ProjectBadge name={projectName} />
                    <span>{projectName}</span>
                  </span>
                )}
              </span>
              <h1 className="page-title">{session.title}</h1>
              <p className="page-lead">
                {t("started", {
                  at: formatDateTime(new Date(session.createdAt)),
                })}
                {SEP}
                <span className="lead-branch">
                  <Icon name="branch" />
                  <span className="sr-only">{t("branch")} </span>
                  <span className="mono">{session.branch}</span>
                </span>
              </p>
            </div>
            <span
              className={`label-pill sig-pill pill-${status.tone}`}
              role="status"
            >
              {status.label}
            </span>
          </div>

          <RecapLine recap={recap} />

          <div className="d-grid">
            <div className="d-main">
              <Run
                course={session.course}
                run={run}
                waitKey={waitKey}
                catalog={catalog}
              />
              <details
                ref={details}
                className="raw"
                open={conversationOpen}
                onToggle={(e) => setConversationOpen(e.currentTarget.open)}
              >
                <summary>
                  <Icon name="chevRight" />
                  {t("conversation")}
                </summary>
                <div className="factory-conversation">{conversation}</div>
              </details>
            </div>
            <div className="d-side">
              <RecapNote recap={recap} />
              <Summary
                session={session}
                run={run}
                usage={usage}
                now={now}
                roles={roles}
                catalog={catalog}
              />
              <div className={nextWaiting ? "box-card card-you" : "box-card"}>
                <div className="box-h">
                  <span>{t("next")}</span>
                </div>
                {hasNext ? (
                  <div className="factory-next-slot">{next}</div>
                ) : task !== undefined ? (
                  <>
                    <p className="next-line you">{task}</p>
                    <div className="side-acts">
                      <button
                        type="button"
                        className="btn"
                        onClick={openConversation}
                      >
                        {t("openConversation")}
                      </button>
                    </div>
                  </>
                ) : (
                  <p className="next-line">{t("nothingToDo")}</p>
                )}
              </div>
              <Latest latest={latest} />
            </div>
          </div>
        </div>

        <div className="dock factory-dock">{composer}</div>
      </div>
    </div>
  );
}
