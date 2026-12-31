import { useId, useMemo, useState, type ReactNode } from "react";
import { useTranslation } from "react-i18next";

import type { AgentCatalog, Course, SessionSummary } from "../api/types.gen";
import { modelLabel } from "../composer/catalog";
import { timeOf } from "../course/model";
import { InNextCard } from "../course/WaitLine";
import { formatNumber } from "../i18n/format";
import { SEP } from "../i18n/middot";
import { Icon } from "../shell/Icon";
import { ProjectBadge } from "../shell/ProjectBadge";
import { useMediaQuery } from "../shell/useMediaQuery";
import { RecapLine, RecapNote, type Recap } from "../shell/Recap";
import { specFrozen, type SpecLinks } from "../shell/specs";
import { Markdown } from "../timeline/Markdown";
import { planChanges } from "../timeline/planChanges";
import { SessionLink } from "../timeline/SessionLink";
import { checkView, type CheckView, type SpecDoc } from "./model";
import { PlanCheck } from "./PlanCheck";
import "../signals/signals.css";
import "../factory/factory.css";
import "../shell/recapframe.css";
import "./spec.css";

export interface SpecViewProps {
  session: SessionSummary;
  sessions: readonly SessionSummary[];
  links: SpecLinks;
  projectName?: string;
  catalog?: AgentCatalog;
  // The steered course, as the conversation's markers read it.
  course?: Course;
  // The newest plan; without one there is only the conversation.
  doc?: SpecDoc;
  recap: Recap;
  // What the owner can do now, filled by the timeline (Moved).
  next?: ReactNode;
  // waits: the session waits on the owner; asks: for an answer only the
  // conversation holds; stopped: the session goes on only with the owner's
  // reply; works: a turn runs or the owner's message is on its
  // way.
  waits: boolean;
  asks: boolean;
  stopped: boolean;
  works: boolean;
  // talking: the conversation shows in place of the page. Both stay mounted.
  talking: boolean;
  // bar: a row above both views (a phone's switch between them).
  bar?: ReactNode;
  onTalk: () => void;
  conversation: ReactNode;
  composer: ReactNode;
}

// STACKED: the page is one column (factory.css, .d-grid), its side cards below
// the whole plan. What the owner can do then stands above the composer.
const STACKED = "(max-width: 1079px)";

// SpecView is a spec session: the plan as the page, what waits on the owner
// and the plan check beside it; the conversation takes its place on the
// header's switch.
export function SpecView(props: SpecViewProps) {
  const { doc, talking, bar, recap, conversation, composer } = props;
  const { course, session, sessions } = props;
  const stacked = useMediaQuery(STACKED);
  const docked =
    stacked && doc !== undefined && !talking && props.next !== undefined;
  const check = useMemo(
    () => course && checkView(course, session.id, sessions),
    [course, session.id, sessions],
  );
  return (
    <div className="factory spec-view">
      {bar && <div className="factory-bar">{bar}</div>}
      {/* Before the first plan the recap has no page to stand on. */}
      {!doc && recap.text && (
        <div className="rf-top">
          <div className="rf-top-in">
            <RecapLine recap={recap} />
          </div>
        </div>
      )}
      {doc && <SpecPage {...props} doc={doc} check={check} docked={docked} />}
      <div className="factory-talk" hidden={!talking}>
        <InNextCard.Provider value={!talking}>
          {conversation}
        </InNextCard.Provider>
      </div>
      {/* Under both views, never mounted anew: a switch keeps the draft. */}
      <div className={talking ? "dock factory-dock talk" : "dock factory-dock"}>
        {docked && <NextBar {...props} check={check} />}
        {composer}
      </div>
    </div>
  );
}

// yoursOf: the session waits on the owner. reply: only with a reply to go on;
// answer: for what only the conversation holds, or no line says.
function yoursOf(props: SpecViewProps) {
  const { next, waits, asks, stopped, works, session } = props;
  const yours = (waits || asks || session.status === "failed") && !works;
  // What the owner can do that the timeline fills no line for.
  const reply = !next && stopped && !works && !asks;
  return { yours, reply, answer: asks || (!next && yours && !reply) };
}

// NextBody is what the owner can do now, in the Next card or the bar.
function NextBody(props: SpecViewProps) {
  const { next, onTalk } = props;
  const { t } = useTranslation("spec");
  const { yours, reply, answer } = yoursOf(props);
  return (
    <>
      {next && <div className="factory-next-slot">{next}</div>}
      {answer && (
        <>
          <p className="next-line you">{t("asks")}</p>
          <div className="side-acts">
            <button type="button" className="btn" onClick={onTalk}>
              {t("openConversation")}
            </button>
          </div>
        </>
      )}
      {reply && (
        <p className={yours ? "next-line you" : "next-line"}>{t("stopped")}</p>
      )}
      {!next && !answer && !reply && (
        <p className="next-line">{t("nothingToDo")}</p>
      )}
    </>
  );
}

// NextBar is the Next card above the composer, where the page is one column:
// the plan is answered without scrolling past it. The plan check's objections
// open right there, so the short way is no blind one.
function NextBar(props: SpecViewProps & { check?: CheckView }) {
  const { check, catalog } = props;
  const { t } = useTranslation("spec");
  const id = useId();
  const [open, setOpen] = useState(false);
  const { yours } = yoursOf(props);
  // Unnamed ones may be in a reviewer's count already: never added up.
  const count = Math.max(
    check?.readers.reduce((n, r) => n + (r.answer?.count ?? 0), 0) ?? 0,
    check?.unnamed.length ?? 0,
  );
  return (
    <div className="dock-in">
      <section
        className={yours ? "next-bar card-you" : "next-bar"}
        aria-label={t("next")}
      >
        <div className="next-bar-h">
          <span>{t("next")}</span>
          {count > 0 && (
            <button
              type="button"
              aria-expanded={open}
              aria-controls={id}
              onClick={() => setOpen((o) => !o)}
            >
              {t("objections", { count })}
              <span className="chev" aria-hidden="true" />
            </button>
          )}
        </div>
        {check && count > 0 && (
          <div id={id} className="next-bar-check" hidden={!open}>
            <PlanCheck check={check} catalog={catalog} />
          </div>
        )}
        <NextBody {...props} />
      </section>
    </div>
  );
}

// useStatus is the page's pill: what the session does now, else where the
// spec stands.
function useStatus({ session, links, waits, asks, works }: SpecViewProps): {
  tone?: "run" | "sun" | "ok" | "err";
  label: string;
} {
  const { t } = useTranslation("spec");
  if (links.superseded) return { label: t("statusSuperseded") };
  if (specFrozen(session)) return { tone: "ok", label: t("statusBuilt") };
  if (works) return { tone: "run", label: t("statusWorking") };
  if (session.status === "failed")
    return { tone: "err", label: t("statusFailed") };
  if (waits || asks) return { tone: "sun", label: t("statusWaiting") };
  return session.specApprovedAt
    ? { tone: "ok", label: t("statusApproved") }
    : { label: t("statusIdle") };
}

function SpecPage(
  props: SpecViewProps & { doc: SpecDoc; check?: CheckView; docked: boolean },
) {
  const { session, links, projectName, catalog, course, doc } = props;
  const { recap, next, talking, check, docked } = props;
  const { t } = useTranslation("spec");
  const status = useStatus(props);
  const text = doc.plan.request.plan;
  const before = doc.before;
  const changes = useMemo(
    () => (before ? planChanges(before.text, text) : undefined),
    [before?.text, text], // eslint-disable-line react-hooks/exhaustive-deps
  );
  const marked = changes !== undefined && changes.lines.size > 0;
  const since =
    changes && (marked || changes.removed)
      ? before?.version !== undefined
        ? t(marked ? "changed" : "shortened", {
            n: formatNumber(before.version),
          })
        : t(marked ? "changedPlain" : "shortenedPlain")
      : undefined;
  const plans = course?.spans?.filter((s) => s.step === "plan") ?? [];
  const proposed = plans[plans.length - 1]?.at;
  const at = session.specApprovedAt
    ? t("approvedAt", { at: timeOf(session.specApprovedAt) })
    : timeOf(proposed);
  const n = doc.version !== undefined ? formatNumber(doc.version) : undefined;
  const lead = [
    n === undefined
      ? at
      : at === ""
        ? t("version", { n })
        : t("versionAt", { n, at }),
    modelLabel(catalog, session.provider, session.model),
  ].filter((s) => s !== "");
  const frozen = specFrozen(session);
  const build = links.build;
  const { yours, reply, answer } = yoursOf(props);
  const toDo = next !== undefined || answer || reply;
  return (
    <div className="page" hidden={talking}>
      <div className="page-in">
        <div className="page-top">
          <div className="page-head">
            <span className="sig-head">
              <span className="src">
                <Icon name="sheet" />
                {t(session.revisionOf ? "kindRevision" : "kind")}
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
              {lead.join(SEP)}
              {session.branch && (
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
            {since && (
              <p className={marked ? "chg-since marked" : "chg-since"}>
                {since}
              </p>
            )}
            <div className="answer plan-body spec-doc">
              <Markdown
                text={text}
                criteria
                changed={marked ? changes.lines : undefined}
              />
            </div>
          </div>
          <div className="d-side">
            {/* A frozen spec asks nothing; a request of a session it started
                still shows. */}
            {!docked && (!frozen || next) && (
              <div
                className={`box-card${toDo ? " card-do" : ""}${yours ? " card-you" : ""}`}
              >
                <h2 className={toDo ? "sr-only" : "box-h"}>{t("next")}</h2>
                <NextBody {...props} />
              </div>
            )}
            {links.buildId && (
              <div className="box-card">
                <div className="box-h">
                  <span>
                    {t(session.revisionOf ? "revisionOf" : "builtBy")}
                  </span>
                </div>
                <div className="went">
                  {build && (
                    <>
                      <SessionLink id={build.id} listedOnly>
                        {build.title}
                      </SessionLink>
                      <span>
                        {modelLabel(catalog, build.provider, build.model)}
                      </span>
                    </>
                  )}
                  {session.revisionOf && (
                    <span>
                      {t(session.revisionSentAt ? "sent" : "willSend")}
                    </span>
                  )}
                </div>
              </div>
            )}
            {check && <PlanCheck check={check} catalog={catalog} />}
            <RecapNote recap={recap} />
          </div>
        </div>
      </div>
    </div>
  );
}
