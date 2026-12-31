import { Fragment, type ReactNode } from "react";
import { useTranslation } from "react-i18next";

import type {
  ErrorCode,
  Project,
  Schedule,
  ScheduleRun,
  ScheduleRunTarget,
  SessionSummary,
} from "../api/types.gen";
import {
  formatDateTime,
  formatNumber,
  formatTime,
  isToday,
} from "../i18n/format";
import { ProjectBadge } from "../shell/ProjectBadge";
import { sectionOf } from "../sidebar/group";

// How many of a schedule's projects a row names before "+n".
const BADGES = 3;

// The middot between the parts of a line, an en space on each side: plain
// spaces read cramped.
const ENSP = String.fromCharCode(0x2002);
export function useSeparator(): string {
  const { t } = useTranslation("schedules");
  return `${ENSP}${t("separator")}${ENSP}`;
}

// LoadFailed says that the list of schedules could not be loaded, and why,
// with a button that loads it again.
export function LoadFailed({
  error,
  onRetry,
}: {
  error: ErrorCode;
  onRetry: () => void;
}) {
  const { t } = useTranslation("schedules");
  return (
    <p className="page-error" role="alert">
      {t("loadFailed")} {t(error, { ns: "errors" })}{" "}
      <button type="button" className="btn sm" onClick={onRetry}>
        {t("retry")}
      </button>
    </p>
  );
}

// Joined puts the separator between the parts that are there.
export function Joined({ parts }: { parts: readonly ReactNode[] }) {
  const sep = useSeparator();
  const shown = parts.filter((p) => p !== null && p !== false && p !== "");
  return (
    <>
      {shown.map((p, i) => (
        <Fragment key={i}>
          {i > 0 && sep}
          {p}
        </Fragment>
      ))}
    </>
  );
}

// ProjectBadges are a schedule's projects in its order: the first three with
// badge and name, then how many more.
export function ProjectBadges({
  ids,
  projects,
  className,
}: {
  ids: readonly string[];
  projects: readonly Project[];
  className: string;
}) {
  const { t } = useTranslation("schedules");
  const byId = new Map(projects.map((p) => [p.id, p]));
  const known = ids.flatMap((id) => byId.get(id) ?? []);
  const more = known.length - BADGES;
  return (
    <span className={className}>
      {known.length === 0 && <span>{t("noProjects")}</span>}
      {known.slice(0, BADGES).map((p) => (
        <span key={p.id} className="sch-p">
          <ProjectBadge project={p} />
          <span>{p.name}</span>
        </span>
      ))}
      {more > 0 && (
        <span
          className="sch-plus"
          title={known
            .slice(BADGES)
            .map((p) => p.name)
            .join(t("listSeparator"))}
        >
          <span aria-hidden="true">
            {t("moreProjects", { n: formatNumber(more) })}
          </span>
          <span className="sr">
            {t("moreProjectsLabel", { count: more, n: formatNumber(more) })}
          </span>
        </span>
      )}
    </span>
  );
}

// Toggle is the switch that pauses and resumes a schedule.
export function Toggle({
  on,
  label,
  disabled,
  onChange,
}: {
  on: boolean;
  label: string;
  disabled?: boolean;
  onChange: (on: boolean) => void;
}) {
  return (
    <button
      type="button"
      role="switch"
      className="sch-tog"
      aria-checked={on}
      aria-label={label}
      title={label}
      disabled={disabled}
      onClick={() => onChange(!on)}
    />
  );
}

// TargetState is a target's status, or needs: its session waits for the
// owner, or leftOpen: it ended as changed or nothing with something undone.
export type TargetState = ScheduleRunTarget["status"] | "needs" | "leftOpen";

// LiveSession finds a session in the app's live list.
export type LiveSession = (id: string) => SessionSummary | undefined;

// targetState follows the live session list where it holds the target's
// session: a target's waiting flag changes without a schedule.updated.
export function targetState(
  tg: ScheduleRunTarget,
  live: LiveSession,
): TargetState {
  if (tg.leftOpen && (tg.status === "changed" || tg.status === "nothing")) {
    return "leftOpen";
  }
  if (tg.status !== "running") return tg.status;
  const s = tg.sessionId ? live(tg.sessionId) : undefined;
  const waits = s ? sectionOf(s) === "needs" : tg.waiting;
  return waits ? "needs" : "running";
}

export type PillTone = "changed" | "failed" | "running" | "needs" | "plain";

const toneClass: Record<PillTone, string> = {
  changed: "sun",
  failed: "err",
  running: "cold",
  needs: "accent",
  plain: "mute",
};

// Pill is a run's or a target's state in a word.
export function Pill({
  tone,
  dot = false,
  children,
}: {
  tone: PillTone;
  dot?: boolean;
  children: ReactNode;
}) {
  return (
    <span className={`pill ${toneClass[tone]}`}>
      {dot && <span className="sch-dot" aria-hidden="true" />}
      {children}
    </span>
  );
}

const statusKeys = {
  pending: "statusPending",
  running: "statusRunning",
  needs: "statusNeeds",
  changed: "statusChanged",
  leftOpen: "statusLeftOpen",
  nothing: "statusNothing",
  unreported: "statusUnreported",
  failed: "statusFailed",
} as const satisfies Record<TargetState, string>;

const stateTone: Record<TargetState, PillTone> = {
  pending: "running",
  running: "running",
  needs: "needs",
  changed: "changed",
  leftOpen: "changed",
  nothing: "plain",
  // An unreported run stays under Unseen; a changed one goes to Done.
  unreported: "changed",
  failed: "failed",
};

const hasDot = (state: TargetState) =>
  state === "changed" || state === "leftOpen";

// TargetPill is one target's state.
export function TargetPill({ state }: { state: TargetState }) {
  const { t } = useTranslation("schedules");
  return (
    <Pill tone={stateTone[state]} dot={hasDot(state)}>
      {t(statusKeys[state])}
    </Pill>
  );
}

// ReleasedPill: the target's run released what does not run yet.
export function ReleasedPill() {
  const { t } = useTranslation("schedules");
  return (
    <Pill tone="changed" dot>
      {t("statusReleased")}
    </Pill>
  );
}

// countStates counts a run's targets by state.
export function countStates(
  run: ScheduleRun,
  live: LiveSession,
): Record<TargetState, number> {
  const n: Record<TargetState, number> = {
    pending: 0,
    running: 0,
    needs: 0,
    changed: 0,
    leftOpen: 0,
    nothing: 0,
    unreported: 0,
    failed: 0,
  };
  for (const tg of run.targets) n[targetState(tg, live)] += 1;
  return n;
}

// RunPill is a whole run's state: "Needs you" or "Running" while a target is
// open; then one project's state, or of several a pill per count of those that
// did not end with nothing to do.
export function RunPill({
  run,
  live,
}: {
  run: ScheduleRun;
  live: LiveSession;
}) {
  const { t } = useTranslation("schedules");
  const sep = useSeparator();
  if (run.targets.length === 0) return null;
  const n = countStates(run, live);
  if (n.needs > 0) return <TargetPill state="needs" />;
  if (n.running + n.pending > 0) return <TargetPill state="running" />;
  if (run.targets.length === 1) {
    return <TargetPill state={targetState(run.targets[0], live)} />;
  }
  const counts = (
    [
      ["changed", "countChanged"],
      ["leftOpen", "countLeftOpen"],
      ["failed", "countFailed"],
      ["unreported", "countUnreported"],
    ] as const
  ).filter(([state]) => n[state] > 0);
  if (counts.length === 0) return <TargetPill state="nothing" />;
  return (
    <span className="sch-pills">
      {counts.map(([state, key], i) => (
        <Fragment key={state}>
          {/* The gap parts them for the eye only. */}
          {i > 0 && <span className="sr-only">{sep}</span>}
          <Pill tone={stateTone[state]} dot={hasDot(state)}>
            {t(key, { n: formatNumber(n[state]) })}
          </Pill>
        </Fragment>
      ))}
    </span>
  );
}

// useWhen words a schedule's times: a past one "Today, 06:12" or the date,
// the next run "next tomorrow, 06:12".
export function useWhen() {
  const { t } = useTranslation("schedules");
  const past = (iso: string) => {
    const at = new Date(iso);
    return isToday(at)
      ? t("today", { time: formatTime(at) })
      : formatDateTime(at);
  };
  const next = (iso: string) => {
    const at = new Date(iso);
    const now = new Date();
    if (isToday(at, now)) return t("nextToday", { time: formatTime(at) });
    const tomorrow = new Date(now);
    tomorrow.setDate(now.getDate() + 1);
    return isToday(at, tomorrow)
      ? t("nextTomorrow", { time: formatTime(at) })
      : t("nextAt", { at: formatDateTime(at) });
  };
  return { past, next };
}

// knownSchedule is the schedule a session's scheduleId names, while the
// list holds it: a session keeps the id of a deleted schedule until it is
// read again.
export function knownSchedule(
  schedules: readonly Schedule[],
  s: Pick<SessionSummary, "scheduleId">,
): Schedule | undefined {
  return s.scheduleId === undefined
    ? undefined
    : schedules.find((x) => x.id === s.scheduleId);
}

// scheduleAttention is the number on the sidebar's Schedules row: the live
// sessions a known schedule started that are unseen, the changed runs whose
// session Flow set aside, the runs with nothing changed that left something
// open, and the failed runs that left no session to look at.
export function scheduleAttention(
  schedules: readonly Schedule[],
  sessions: readonly SessionSummary[],
): number {
  const unseen = sessions.filter(
    (s) => s.unseen && knownSchedule(schedules, s) !== undefined,
  ).length;
  return schedules.reduce((n, x) => n + x.unacknowledged, unseen);
}
