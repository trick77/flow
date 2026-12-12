import { useTranslation } from "react-i18next";

import type { BackgroundTask } from "../timeline/fold";
import { useFormatDuration, useNow } from "../timeline/time";
import type { Now } from "./model";
import "./course.css";

// useSince is how long ago an ISO time was, as text; empty without one.
function useSince(at: string | undefined): string {
  const { t } = useTranslation("course");
  const clock = useNow();
  const duration = useFormatDuration();
  const start = at === undefined ? NaN : Date.parse(at);
  return Number.isNaN(start)
    ? ""
    : t("since", { d: duration(Math.max(0, clock - start)) });
}

// Actor is one that works for the course right now.
export interface Actor {
  key: string;
  // Who: a subagent's type, "session", "git push".
  role: string;
  what: string;
  startedAt?: string;
  // brief: what is the orchestrator's wording of the task, not something
  // Flow saw.
  brief?: boolean;
}

// actorsOf lists who works: the push the gate runs in, the subagents, the
// started sessions that run.
export function actorsOf(
  now: Now,
  tasks: readonly BackgroundTask[],
  children: readonly { id: string; title: string; startedAt?: string }[],
  names: { push: string; session: string; pushWhat: string },
): Actor[] {
  const out: Actor[] = [];
  if (now.why === "gate")
    out.push({
      key: "push",
      role: names.push,
      what: names.pushWhat,
      startedAt: now.since,
    });
  for (const t of tasks)
    if (t.kind === "agent")
      out.push({
        key: t.taskId,
        role: t.agentType ?? t.kind,
        what: t.label,
        startedAt: t.startedAt,
        brief: true,
      });
  for (const c of children)
    out.push({
      key: c.id,
      role: names.session,
      what: c.title,
      startedAt: c.startedAt,
    });
  return out;
}

// NowCard says where the course stands above the composer: on whom it waits,
// at which step, why, and who works. It offers nothing to press: answers,
// approvals and the merge pass stay where they are.
export function NowCard({
  now,
  tasks,
  running,
}: {
  now: Now;
  // tasks: the session's running background tasks and subagent calls.
  tasks: readonly BackgroundTask[];
  // running: the sessions it started that run.
  running: readonly { id: string; title: string; startedAt?: string }[];
}) {
  const { t } = useTranslation("course");
  const actors = actorsOf(now, tasks, running, {
    push: t("actor.push"),
    pushWhat: t("actor.pushWhat"),
    session: t("actor.session"),
  });
  const since = useSince(now.since);
  const clock = useNow();
  const duration = useFormatDuration();
  return (
    <div className={"cn-card m-" + now.mode}>
      {/* The live region holds what changes with the course, not the clocks. */}
      <div className="cn-head">
        <b role="status">
          {t(`mode.${now.mode}`)}
          {now.step && <>&ensp;·&ensp;{t(`step.${now.step.id}`)}</>}
        </b>
        {since && <span>{since}</span>}
      </div>
      <p>{t(`nowWhy.${now.why}`)}</p>
      {actors.length > 0 && (
        <ul>
          {actors.map((a) => {
            const start =
              a.startedAt === undefined ? NaN : Date.parse(a.startedAt);
            return (
              <li key={a.key}>
                <span className="cn-role">{a.role}</span>
                <span className="cn-what" title={a.what}>
                  {a.what}
                </span>
                {a.brief && <em>{t("perBrief")}</em>}
                {!Number.isNaN(start) && (
                  <span className="cn-time">
                    {duration(Math.max(0, clock - start))}
                  </span>
                )}
              </li>
            );
          })}
        </ul>
      )}
      {actors.some((a) => a.brief) && (
        <p className="cn-fine">{t("perBriefFine")}</p>
      )}
    </div>
  );
}
