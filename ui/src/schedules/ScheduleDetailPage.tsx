import { Fragment, useEffect, useState, type ReactNode } from "react";
import { useTranslation } from "react-i18next";

import { acknowledgeSchedule, errorCode, listScheduleRuns } from "../api";
import {
  ERROR_CODE_VALUES,
  type AgentCatalog,
  type AppEvent,
  type ErrorCode,
  type Project,
  type Schedule,
  type ScheduleRun,
  type ScheduleRunTarget,
  type SessionSummary,
} from "../api/types.gen";
import {
  deployKey,
  DeployLines,
  madeRelease,
  releasedBy,
  useDeploys,
  type Deploys,
} from "../deploy";
import { formatClock, formatNumber, formatUsd } from "../i18n/format";
import { Page } from "../pages/Page";
import { Icon } from "../shell/Icon";
import { ProjectBadge } from "../shell/ProjectBadge";
import {
  countStates,
  Joined,
  LoadFailed,
  ProjectBadges,
  ReleasedPill,
  RunPill,
  TargetPill,
  targetState,
  Toggle,
  useWhen,
  type LiveSession,
  type TargetState,
} from "./parts";
import { ScheduleDialog } from "./ScheduleDialog";
import { DisabledNote, liveOf, WhenLine } from "./SchedulesPage";
import { useScheduleActions } from "./useScheduleActions";
import "./schedules.css";

// ScheduleDetailPage is one schedule's own page: what it is, its switch,
// Edit and Run now, and its runs, newest first. The runs are read when the
// page opens and again with every schedule.updated of this schedule (the
// app's list then holds another object for it). Opening it marks the runs
// that count on Schedules as seen.
export function ScheduleDetailPage({
  scheduleId,
  schedules,
  loaded,
  error,
  projects,
  sessions,
  catalog,
  onApply,
  onRetry,
  onList,
  onOpenSession,
  onOpenArchived,
  onBack,
}: {
  scheduleId: string;
  schedules: Schedule[];
  loaded: boolean;
  error: ErrorCode | null;
  // Loads the list again, after a load that failed.
  onRetry: () => void;
  projects: Project[];
  sessions: readonly SessionSummary[];
  catalog?: AgentCatalog;
  onApply: (e: AppEvent) => void;
  // Back to the list of schedules.
  onList: () => void;
  onOpenSession: (sessionId: string) => void;
  // Shows an archived session's row in the archive.
  onOpenArchived: (sessionId: string) => void;
  onBack?: () => void;
}) {
  const { t } = useTranslation("schedules");
  const schedule = schedules.find((s) => s.id === scheduleId);
  const up = (
    <button type="button" className="sch-back" onClick={onList}>
      <Icon name="back" />
      {t("back")}
    </button>
  );
  if (!schedule) {
    return (
      <Page title={t("title")} lead={t("lead")} above={up} onBack={onBack}>
        {error ? (
          <LoadFailed error={error} onRetry={onRetry} />
        ) : (
          <p className="page-note">{t(loaded ? "notFound" : "loading")}</p>
        )}
      </Page>
    );
  }
  return (
    <Detail
      schedule={schedule}
      projects={projects}
      sessions={sessions}
      catalog={catalog}
      onApply={onApply}
      onOpenSession={onOpenSession}
      onOpenArchived={onOpenArchived}
      onBack={onBack}
      above={up}
    />
  );
}

function Detail({
  schedule: s,
  projects,
  sessions,
  catalog,
  onApply,
  onOpenSession,
  onOpenArchived,
  onBack,
  above,
}: {
  schedule: Schedule;
  projects: Project[];
  sessions: readonly SessionSummary[];
  catalog?: AgentCatalog;
  onApply: (e: AppEvent) => void;
  onOpenSession: (sessionId: string) => void;
  onOpenArchived: (sessionId: string) => void;
  onBack?: () => void;
  above: ReactNode;
}) {
  const { t } = useTranslation("schedules");
  const actions = useScheduleActions(s, onApply);
  const live = liveOf(sessions);
  const [editing, setEditing] = useState(false);
  const [runs, setRuns] = useState<ScheduleRun[] | null>(null);
  const [runsError, setRunsError] = useState<ErrorCode | null>(null);

  // Only a session still open tells what it released; the servers are asked
  // when one did.
  const released = runs?.some((r) =>
    r.targets.some((tg) => {
      const c = tg.sessionId ? live(tg.sessionId)?.course : undefined;
      return c?.release !== undefined || c?.releases !== undefined;
    }),
  );
  const deploys = useDeploys(undefined, released === true);

  useEffect(() => {
    // A reload keeps the runs shown until its answer; only the newest
    // answer counts.
    let current = true;
    listScheduleRuns(s.id).then(
      (list) => {
        if (!current) return;
        setRunsError(null);
        setRuns(list.items);
      },
      (err: unknown) => {
        if (current) setRunsError(errorCode(err));
      },
    );
    return () => {
      current = false;
    };
  }, [s]);

  // Seen by being here; a failure leaves the number for the next visit.
  const unacknowledged = s.unacknowledged > 0;
  useEffect(() => {
    if (unacknowledged) acknowledgeSchedule(s.id).catch(() => {});
  }, [s.id, unacknowledged]);

  return (
    <Page
      title={s.name}
      above={above}
      kicker={
        <ProjectBadges
          ids={s.projectIds}
          projects={projects}
          className="sch-proj"
        />
      }
      lead={
        <>
          <WhenLine schedule={s} enabled={actions.enabled} catalog={catalog} />
          <DisabledNote schedule={s} />
        </>
      }
      onBack={onBack}
      action={
        <div className="sch-acts">
          <button
            type="button"
            className="btn"
            onClick={() => setEditing(true)}
          >
            {t("edit")}
          </button>
          <button
            type="button"
            className="btn"
            disabled={actions.busy}
            onClick={actions.runNow}
          >
            {t("runNow")}
          </button>
          <Toggle
            on={actions.enabled}
            label={t("toggle", { name: s.name })}
            disabled={actions.busy}
            onChange={actions.setEnabled}
          />
        </div>
      }
    >
      <section
        className="sch-runs"
        aria-label={t("runsLabel", { name: s.name })}
      >
        <div className="sch-runs-h">
          <Joined
            parts={[t("runs"), s.projectIds.length > 1 && t("runsPerProject")]}
          />
        </div>
        {runsError && (
          <p className="page-error" role="alert">
            {t("runsFailed")} {t(runsError, { ns: "errors" })}
          </p>
        )}
        {runs === null
          ? !runsError && <p className="page-note">{t("runsLoading")}</p>
          : runs.length === 0 && <p className="page-note">{t("runsEmpty")}</p>}
        {runs?.map((run) => (
          <RunGroup
            key={run.id}
            run={run}
            projects={projects}
            live={live}
            deploys={deploys}
            onOpenSession={onOpenSession}
            onOpenArchived={onOpenArchived}
          />
        ))}
      </section>
      {editing && (
        <ScheduleDialog
          schedule={s}
          projects={projects}
          onSaved={(saved) => {
            onApply({
              kind: "schedule.updated",
              schedule: saved,
              scheduleId: saved.id,
            });
            setEditing(false);
          }}
          onClose={() => setEditing(false)}
        />
      )}
    </Page>
  );
}

// useTargetText is the line beside a target's pill: the agent's sentence,
// else what its state means; for a failed one, why.
function useTargetText() {
  const { t } = useTranslation("schedules");
  const failure = (code: string) => {
    if ((ERROR_CODE_VALUES as readonly string[]).includes(code)) {
      return t(code as ErrorCode, { ns: "errors" });
    }
    if (code === "timeout") return t("errorTimeout");
    if (code === "" || code === "session_failed")
      return t("errorSessionFailed");
    return t("errorOther", { code });
  };
  return (tg: ScheduleRunTarget, state: TargetState) => {
    if (state === "needs") return t("waitingForYou");
    if (state === "failed") return failure(tg.error);
    if (tg.summary !== "") return tg.summary;
    if (state === "unreported") {
      // The owner archived or deleted the session before its run was over.
      return tg.error === "session_removed"
        ? t("sessionRemoved")
        : t("unreported");
    }
    if (state === "running") return t("working");
    if (state === "pending") return t("pending");
    return "";
  };
}

// runCost is what a run's sessions cost together; undefined when none of
// them says.
function runCost(targets: readonly ScheduleRunTarget[]): number | undefined {
  const known = targets.flatMap((tg) => tg.costUsd ?? []);
  return known.length > 0 ? known.reduce((a, b) => a + b, 0) : undefined;
}

// Summary is a run's sentence, two lines of it until a click shows it whole:
// what a run left undone stands at its end.
function Summary({
  text,
  more,
  quiet = false,
}: {
  text: string;
  // more shows under it once open.
  more?: string;
  quiet?: boolean;
}) {
  const [open, setOpen] = useState(false);
  const cls = ["sum", quiet && "quiet", open && "open"]
    .filter(Boolean)
    .join(" ");
  if (text === "") return <span className={cls} />;
  return (
    <button
      type="button"
      className={cls}
      aria-expanded={open}
      onClick={() => setOpen((o) => !o)}
    >
      <span>{text}</span>
      {open && more && <span>{more}</span>}
    </button>
  );
}

// RunGroup is one run. Of one project: a single line. Of several: a line
// with its totals, below it each project that did not end with nothing to
// do, and those that did folded into one line.
function RunGroup({
  run,
  projects,
  live,
  deploys,
  onOpenSession,
  onOpenArchived,
}: {
  run: ScheduleRun;
  projects: readonly Project[];
  live: LiveSession;
  deploys: Deploys;
  onOpenSession: (sessionId: string) => void;
  onOpenArchived: (sessionId: string) => void;
}) {
  const { t } = useTranslation("schedules");
  const when = useWhen();
  const textOf = useTargetText();
  const none = t("noValue");
  const usd = (v: number | undefined) =>
    v === undefined ? none : formatUsd(v);
  const at = (
    <span className="at when">
      {when.past(run.slotAt)}
      {run.manual && <span className="sch-manual">{t("manual")}</span>}
    </span>
  );
  // Where a target's session is: open in the list, archived, or never made.
  const sessionLink = (tg: ScheduleRunTarget, project: string) => {
    const session = tg.sessionId ? live(tg.sessionId) : undefined;
    if (session) {
      return (
        <button
          type="button"
          className="sch-open"
          aria-label={t("openSessionOf", { project })}
          onClick={() => onOpenSession(session.id)}
        >
          {t("openSession")}
        </button>
      );
    }
    const archived = tg.sessionArchived ? tg.sessionId : undefined;
    if (archived !== undefined) {
      return (
        <button
          type="button"
          className="sch-open"
          aria-label={t("openArchivedOf", { project })}
          onClick={() => onOpenArchived(archived)}
        >
          {t("sessionArchived")}
        </button>
      );
    }
    return (
      <span className="gone">
        {t(
          tg.sessionId || tg.sessionArchived ? "sessionArchived" : "noSession",
        )}
      </span>
    );
  };
  // Below it the spec session the run started for what it left open.
  const where = (tg: ScheduleRunTarget, project: string) => {
    const spec = tg.specSessionId;
    return (
      <>
        {sessionLink(tg, project)}
        {spec !== undefined && (
          <button
            type="button"
            className="sch-open spec"
            aria-label={t("openSpecOf", { project })}
            onClick={() =>
              live(spec) ? onOpenSession(spec) : onOpenArchived(spec)
            }
          >
            {t("openSpec")}
          </button>
        )}
      </>
    );
  };
  // How long a target took. Whether it ended is the end's to say, not the
  // duration's: the API leaves a duration of 0 out (a session that ended
  // before its target was started). One that failed before it had a session
  // never started and took no time to speak of.
  const took = (tg: ScheduleRunTarget) => {
    if (tg.finishedAt === undefined) return t("stillRunning");
    if (tg.durationMs !== undefined) return formatClock(tg.durationMs);
    return tg.startedAt === undefined ? none : formatClock(0);
  };
  // A project's name as it is now; a deleted one's (the target has lost its
  // projectId) as the run stored it, said to be deleted.
  const nameOf = (tg: ScheduleRunTarget) =>
    tg.projectId === undefined
      ? t("projectGone", { name: tg.projectName })
      : (projects.find((p) => p.id === tg.projectId)?.name ?? tg.projectName);

  // The deploy targets a run's session released for and that do not run it
  // yet, or that the owner deploys from here.
  const owedOf = (tg: ScheduleRunTarget) => {
    const session = tg.sessionId ? live(tg.sessionId) : undefined;
    if (tg.status !== "changed" || !session?.course) return [];
    return (deploys.listed?.targets ?? []).filter(
      (d) =>
        d.projectId === tg.projectId &&
        (releasedBy(session, d) ||
          (madeRelease(session, d) &&
            deploys.runs[deployKey(d)] !== undefined)),
    );
  };
  const pillOf = (tg: ScheduleRunTarget, state: TargetState) =>
    owedOf(tg).some((d) => d.behind) ? (
      <ReleasedPill />
    ) : (
      <TargetPill state={state} />
    );
  const linesOf = (tg: ScheduleRunTarget) => {
    const owed = owedOf(tg);
    return (
      owed.length > 0 && (
        <div className="sch-deploy">
          <DeployLines targets={owed} deploys={deploys} framed />
        </div>
      )
    );
  };

  if (run.targets.length === 1) {
    const tg = run.targets[0];
    const state = targetState(tg, live);
    const text = textOf(tg, state);
    return (
      <div
        className="sch-rungroup"
        role="group"
        aria-label={when.past(run.slotAt)}
      >
        <div className="sch-run">
          {at}
          <span className="pl">{pillOf(tg, state)}</span>
          <Summary text={text} quiet={state === "nothing"} />
          <span className="num">{took(tg)}</span>
          <span className="num">{usd(tg.costUsd)}</span>
          <span className="lnk">{where(tg, nameOf(tg))}</span>
        </div>
        {linesOf(tg)}
      </div>
    );
  }

  const n = countStates(run, live);
  const total = run.targets.length;
  const counts = [
    n.changed > 0 && t("countChanged", { n: formatNumber(n.changed) }),
    n.leftOpen > 0 && t("countLeftOpen", { n: formatNumber(n.leftOpen) }),
    n.failed > 0 && t("countFailed", { n: formatNumber(n.failed) }),
    n.unreported > 0 && t("countUnreported", { n: formatNumber(n.unreported) }),
    n.running + n.needs > 0 &&
      t("countRunning", { n: formatNumber(n.running + n.needs) }),
    n.pending > 0 && t("countPending", { n: formatNumber(n.pending) }),
    n.nothing > 0 &&
      (n.nothing === total
        ? t("allNothing")
        : t("countNothing", { n: formatNumber(n.nothing) })),
  ].filter(Boolean);
  const sentence = t("runSentence", {
    projects: t("projects", { count: total, n: formatNumber(total) }),
    counts: counts.join(t("listSeparator")),
  });
  const isQuiet = (tg: ScheduleRunTarget) =>
    targetState(tg, live) === "nothing" && tg.specSessionId === undefined;
  const quiet = run.targets.filter(isQuiet);
  const loud = run.targets.filter((tg) => !isQuiet(tg));
  const quietNames = quiet.map(nameOf).join(t("listSeparator"));
  const allQuiet = loud.length === 0;
  return (
    <div
      className="sch-rungroup"
      role="group"
      aria-label={when.past(run.slotAt)}
    >
      <div className="sch-run slot">
        {at}
        <span className="pl">
          <RunPill run={run} live={live} />
        </span>
        <Summary
          text={sentence}
          more={allQuiet ? quietNames : undefined}
          quiet={allQuiet}
        />
        <span className="num">
          {run.finishedAt
            ? formatClock(
                Date.parse(run.finishedAt) - Date.parse(run.startedAt),
              )
            : t("stillRunning")}
        </span>
        <span className="num">{usd(runCost(run.targets))}</span>
        <span className="lnk">
          {allQuiet && <span className="gone">{t("sessionArchived")}</span>}
        </span>
      </div>
      {loud.map((tg) => {
        const state = targetState(tg, live);
        const text = textOf(tg, state);
        const project = projects.find((p) => p.id === tg.projectId);
        return (
          <Fragment key={tg.id}>
            <div className="sch-run sub">
              <span className="at">
                <ProjectBadge project={project} name={tg.projectName} />
                <span className="nm">{nameOf(tg)}</span>
              </span>
              <span className="pl">{pillOf(tg, state)}</span>
              <Summary text={text} />
              <span className="num">{took(tg)}</span>
              <span className="num">{usd(tg.costUsd)}</span>
              <span className="lnk">{where(tg, nameOf(tg))}</span>
            </div>
            {linesOf(tg)}
          </Fragment>
        );
      })}
      {quiet.length > 0 && !allQuiet && (
        <div className="sch-run sub quietrow">
          <span className="at">
            {t("projects", {
              count: quiet.length,
              n: formatNumber(quiet.length),
            })}
          </span>
          <span className="pl">
            <TargetPill state="nothing" />
          </span>
          <Summary text={quietNames} quiet />
          <span className="num" />
          <span className="num">{usd(runCost(quiet))}</span>
          <span className="lnk">
            <span className="gone">{t("sessionArchived")}</span>
          </span>
        </div>
      )}
    </div>
  );
}
