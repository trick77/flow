import { useEffect, useLayoutEffect, useRef, type ReactNode } from "react";
import { useTranslation } from "react-i18next";

import type { AgentCatalog, SessionSummary } from "../api/types.gen";
import { useLoadedCatalog } from "../composer/catalog";
import { stepKey, type Now } from "../course/model";
import { useStepName } from "../course/Marks";
import { InNextCard } from "../course/WaitLine";
import { formatDateTime } from "../i18n/format";
import { SEP } from "../i18n/middot";
import { RecapLine, RecapNote, type Recap } from "../shell/Recap";
import { Icon } from "../shell/Icon";
import { ProjectBadge } from "../shell/ProjectBadge";
import { Run } from "./Run";
import { CostCard, Summary, useRunStatus } from "./Summary";
import { Word } from "./Word";
import { BREAKDOWN, type RunModel, type latest } from "./model";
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
  // The orchestrator's requests that wait on the owner, for its word.
  cards?: ReactNode;
  // ready: the content is complete, the latest word is the latest.
  ready?: boolean;
  // talking: the conversation shows in place of the run. Both stay mounted.
  talking?: boolean;
  // bar: a row above both views (a phone's switch between them).
  bar?: ReactNode;
  onTalk?: () => void;
  conversation: ReactNode;
  composer: ReactNode;
  // The composition's roles, for the Summary card.
  roles?: ReactNode;
  catalog?: AgentCatalog;
}

// slotsFilled: what moves into the page (Moved) is in. It comes with a render
// after the one that made its places, before the same paint.
const slotsFilled = (page: HTMLElement) =>
  [...page.querySelectorAll(".moved")].every(
    (slot) =>
      slot.childElementCount > 0 || slot.parentElement?.closest(".moved"),
  );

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
  cards,
  ready = false,
  talking = false,
  bar,
  onTalk,
  conversation,
  composer,
  roles,
  catalog: catalogProp,
}: FactoryViewProps) {
  const { t } = useTranslation("factory");
  const name = useStepName();
  const loadedCatalog = useLoadedCatalog();
  const catalog = catalogProp ?? loadedCatalog;
  // The course stands at the units while the work is still being split.
  const splitting =
    now?.step?.id === "units" &&
    run.steps.some((s) => s.breakdown && s.step.state === "pending");
  const here = splitting
    ? BREAKDOWN
    : now?.step
      ? stepKey(now.step)
      : undefined;
  const step = splitting
    ? t("breakdown")
    : now?.step
      ? name(now.step.id, now.step.repo)
      : undefined;
  const status = useRunStatus(session, now, step, sending);
  const asksOn = asks === true;
  const waitKey = now?.mode === "you" && !sending ? here : undefined;
  const hasNext = next !== undefined && next !== null && next !== false;
  // A failed run goes on with the owner's reply only, whatever its course.
  const failed = session.status === "failed";
  const nextWaiting = !sending && (asksOn || failed || now?.mode === "you");

  // What the owner can do, never that they are waited on: the pill says that.
  const rests = !sending && now?.mode === "rest";
  const task =
    !nextWaiting && !rests
      ? undefined
      : asksOn || (!rests && !failed)
        ? !asksOn && now?.why === "pull"
          ? t("pullOpen", { number: now.pull })
          : !asksOn && now?.why === "failed"
            ? t("releaseFailed")
            : t("asks")
        : step
          ? t("stoppedAt", { step })
          : t("stopped");

  const toDo = hasNext || task !== undefined;

  // Opened, the page shows the orchestrator's word, once: before the paint
  // that brings its complete content, unless the owner has scrolled already.
  // Hidden (another page, the conversation) it has no layout: then as soon as
  // it shows.
  const page = useRef<HTMLDivElement>(null);
  const brought = useRef(false);
  const bring = (el: HTMLElement) => {
    brought.current = true;
    if (el.scrollTop === 0)
      el.querySelector(".word")?.scrollIntoView({
        block: "nearest",
        behavior: "instant",
      });
  };
  useLayoutEffect(() => {
    const el = page.current;
    if (!ready || brought.current || !el || el.clientHeight === 0) return;
    if (slotsFilled(el)) bring(el);
  });
  useEffect(() => {
    const el = page.current;
    if (!ready || brought.current || !el) return;
    if (typeof ResizeObserver === "undefined") return;
    const ro = new ResizeObserver(() => {
      if (!brought.current) {
        if (el.clientHeight === 0) return;
        bring(el);
      }
      ro.disconnect();
    });
    ro.observe(el);
    return () => ro.disconnect();
  }, [ready]);

  return (
    <div className="factory run-view">
      {bar && <div className="factory-bar">{bar}</div>}
      <div className="page" ref={page} hidden={talking}>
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
                {session.branch !== "" && (
                  <>
                    {SEP}
                    <span className="lead-branch">
                      <Icon name="branch" />
                      <span className="sr-only">{t("branch")} </span>
                      <span className="mono">{session.branch}</span>
                    </span>
                  </>
                )}
              </p>
            </div>
            <span className={`pill ${status.tone ?? "mute"}`} role="status">
              {status.label}
            </span>
          </div>

          <RecapLine recap={recap} />

          <div className="d-grid">
            <div className="d-main">
              <Run
                course={session.course}
                run={run}
                here={here}
                waitKey={waitKey}
                why={now?.why}
                working={status.tone === "run"}
                word={
                  latest.you || latest.said || cards ? (
                    <Word
                      latest={latest}
                      cards={cards}
                      you={nextWaiting}
                      working={status.tone === "run"}
                    />
                  ) : undefined
                }
                hold={Boolean(cards)}
                asked={latest.you?.ts}
                turnAt={session.turnStartedAt}
                catalog={catalog}
              />
            </div>
            <div className="d-side">
              <RecapNote recap={recap} />
              <Summary session={session} run={run} at={step} />
              <CostCard
                run={run}
                usage={usage}
                roles={roles}
                catalog={catalog}
              />
              {/* What the owner can do stands first in the column, in the
                  colour of a wait only when the run waits (factory.css). */}
              <div
                className={`box-card${toDo ? " card-do" : ""}${nextWaiting ? " card-you" : ""}`}
              >
                <h2 className={toDo ? "sr-only" : "box-h"}>{t("next")}</h2>
                {hasNext ? (
                  <div className="factory-next-slot">{next}</div>
                ) : task !== undefined ? (
                  <>
                    <p className={nextWaiting ? "next-line you" : "next-line"}>
                      {task}
                    </p>
                    {/* A request from before the owner's last message has no
                        card at the station: the thread holds it. */}
                    {asksOn && !cards && (
                      <div className="side-acts">
                        <button type="button" className="btn" onClick={onTalk}>
                          {t("openConversation")}
                        </button>
                      </div>
                    )}
                  </>
                ) : (
                  <p className="next-line">{t("nothingToDo")}</p>
                )}
              </div>
            </div>
          </div>
        </div>
      </div>
      <div className="factory-talk" hidden={!talking}>
        <InNextCard.Provider value={!talking}>
          {conversation}
        </InNextCard.Provider>
      </div>
      {/* Under both views, never mounted anew: a switch keeps the draft. */}
      <div className={talking ? "dock factory-dock talk" : "dock factory-dock"}>
        {composer}
      </div>
    </div>
  );
}
