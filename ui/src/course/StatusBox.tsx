import { useEffect, useId, useRef, useState } from "react";
import { useTranslation } from "react-i18next";

import { sendMessage } from "../api";
import type { Course } from "../api/types.gen";
import type { BackgroundTask } from "../timeline/fold";
import { useFormatDuration, useNow } from "../timeline/time";
import { Dot } from "./Dot";
import {
  actorsOf,
  current,
  doneCount,
  refused,
  stepOf,
  summary,
  type Now,
} from "./model";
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

// Act is a button of the box: its label, what it sends, and the label of
// its second click when the first only arms it (a release).
interface Act {
  key: "lookGood" | "merge" | "mergeRelease" | "release";
  primary?: boolean;
  confirm?: "mergeReleaseConfirm" | "releaseConfirm";
}

// actsOf is the next step the box offers: only while no turn runs and the
// course waits on the owner at the station the step ends. A refused merge
// offers nothing here: the refusal card below carries its buttons. A repo
// without a pre-push hook has no gate to pass (off): the merge waits on
// nothing else.
function actsOf(course: Course, now: Now | undefined, idle: boolean): Act[] {
  if (!idle || now?.mode !== "you" || refused(course)) return [];
  const at = now.step;
  if (at?.id === "mock_review" && at.state === "running")
    return [{ key: "lookGood", primary: true }];
  const gate = stepOf(course, "gate")?.state;
  if (
    at?.id === "merge" &&
    at.state === "pending" &&
    (gate === "done" || gate === "off")
  )
    return [
      { key: "mergeRelease", confirm: "mergeReleaseConfirm" },
      { key: "merge", primary: true },
    ];
  if (
    at?.id === "release" &&
    at.state === "pending" &&
    stepOf(course, "merge")?.state === "done"
  )
    return [{ key: "release", primary: true, confirm: "releaseConfirm" }];
  return [];
}

// StatusBox is docked on the composer of a session with a course: on whom
// the course waits and why, who works, the stations as a checklist, and the
// next step as buttons that tell the orchestrator. Once nothing is left to
// wait for it folds to one line.
export function StatusBox({
  sessionId,
  course,
  now,
  tasks,
  running,
  idle,
}: {
  sessionId: string;
  course: Course;
  // now: where the course stands; undefined once nothing is left to wait for.
  now: Now | undefined;
  // tasks: the session's running background tasks and subagent calls.
  tasks: readonly BackgroundTask[];
  // running: the sessions it started that run.
  running: readonly { id: string; title: string; startedAt?: string }[];
  // idle: no turn is open, a message now starts one.
  idle: boolean;
}) {
  const { t } = useTranslation("course");
  const since = useSince(now?.since);
  const clock = useNow();
  const duration = useFormatDuration();
  const listId = useId();
  // The checklist opened: a complete course's, or the narrow view's.
  const [open, setOpen] = useState(false);
  const [busy, setBusy] = useState(false);
  const [failed, setFailed] = useState(false);
  // A message went out at this current step: the buttons stay off until the
  // stream shows the turn it starts (no longer idle) or the course moves on,
  // so a second click does not send it again.
  const cur = current(course);
  const at = cur ? `${cur.id}:${cur.state}` : "";
  const [sent, setSent] = useState<string | null>(null);
  if (sent !== null && (!idle || sent !== at)) setSent(null);
  const sending = useRef(false);
  // The button its first click armed: the next click on it sends.
  const [armed, setArmed] = useState<Act["key"] | null>(null);
  const armedRef = useRef<HTMLButtonElement | null>(null);

  // An armed button disarms on any press outside it and on Escape, wherever
  // the focus is: a click does not focus a button in every browser.
  useEffect(() => {
    if (!armed) return;
    const down = (e: PointerEvent) => {
      if (!armedRef.current?.contains(e.target as Node)) setArmed(null);
    };
    const key = (e: KeyboardEvent) => {
      if (e.key === "Escape") setArmed(null);
    };
    document.addEventListener("pointerdown", down, true);
    document.addEventListener("keydown", key, true);
    return () => {
      document.removeEventListener("pointerdown", down, true);
      document.removeEventListener("keydown", key, true);
    };
  }, [armed]);

  const acts = actsOf(course, now, idle);
  // A button no longer offered is no longer armed.
  const armedShown = acts.some((a) => a.key === armed) ? armed : null;

  const say = (a: Act) => {
    if (a.confirm && armedShown !== a.key) {
      setArmed(a.key);
      return;
    }
    if (sending.current) return;
    sending.current = true;
    setArmed(null);
    setBusy(true);
    setFailed(false);
    const from = at;
    sendMessage(sessionId, {
      clientId: crypto.randomUUID(),
      text: t(`boxText.${a.key}`),
    })
      .then(() => setSent(from))
      .catch(() => setFailed(true))
      .finally(() => {
        sending.current = false;
        setBusy(false);
      });
  };

  const guard = course.guard ? null : (
    <span className="sb-guard" title={t("guardOffTitle")}>
      {t("guardOff")}
    </span>
  );
  const list = (folded: boolean) => (
    <ul id={listId} className={folded ? "sb-checks sb-fold" : "sb-checks"}>
      {course.steps.map((s) => {
        const fact = summary(t, s);
        const wait = now?.mode === "you" && now.step?.id === s.id;
        return (
          <li key={s.id} className={s.state + (wait ? " sb-wait" : "")}>
            <Dot state={s.state} />
            <span className="sb-nm">{t(`step.${s.id}`)}</span>
            <span className="sb-fact" title={fact}>
              {fact}
            </span>
          </li>
        );
      })}
    </ul>
  );

  if (!now) {
    const pr = stepOf(course, "merge")?.pr;
    return (
      <section className="sb sb-done" aria-label={t("box.label")}>
        <div className="sb-head">
          <button
            type="button"
            className="sb-sum"
            aria-expanded={open}
            aria-controls={open ? listId : undefined}
            onClick={() => setOpen((o) => !o)}
          >
            <span className="done">
              <Dot state="done" />
            </span>
            <b>
              {t("box.complete")}
              {pr !== undefined && (
                <>&ensp;·&ensp;{t("sm.mergeDone", { pr })}</>
              )}
            </b>
            <span className="sb-chev" aria-hidden="true" />
          </button>
          {guard}
        </div>
        {open && list(false)}
      </section>
    );
  }

  const actors = actorsOf(now, tasks, running, {
    push: t("actor.push"),
    pushWhat: t("actor.pushWhat"),
    session: t("actor.session"),
  });
  return (
    <section className={"sb m-" + now.mode} aria-label={t("box.label")}>
      <div className="sb-head">
        <span className="sb-mk" aria-hidden="true" />
        {/* The live region holds what changes with the course, not the clocks. */}
        <b className="sb-who" role="status">
          {t(`mode.${now.mode}`)}
          {now.step && <>&ensp;·&ensp;{t(`step.${now.step.id}`)}</>}
        </b>
        {since && <span className="sb-since">{since}</span>}
        <span className="sb-why">{t(`nowWhy.${now.why}`)}</span>
        {acts.length > 0 && (
          <span className="sb-acts">
            {acts.map((a) => {
              const arm = armedShown === a.key;
              return (
                <button
                  key={a.key}
                  ref={arm ? armedRef : undefined}
                  type="button"
                  className={
                    "sb-btn" + (a.primary ? " pri" : "") + (arm ? " arm" : "")
                  }
                  disabled={busy || sent !== null}
                  onClick={() => say(a)}
                  onBlur={arm ? () => setArmed(null) : undefined}
                >
                  {t(arm && a.confirm ? `box.${a.confirm}` : `box.${a.key}`)}
                </button>
              );
            })}
          </span>
        )}
      </div>
      {failed && (
        <p className="sb-fail" role="alert">
          {t("messageFailed")}
        </p>
      )}
      {actors.length > 0 && (
        <ul className="sb-actors">
          {actors.map((a) => {
            const start =
              a.startedAt === undefined ? NaN : Date.parse(a.startedAt);
            return (
              <li key={a.key}>
                <span className="sb-role">{a.role}</span>
                <span className="sb-what" title={a.what}>
                  {a.what}
                </span>
                {a.brief && <em>{t("perBrief")}</em>}
                {!Number.isNaN(start) && (
                  <span className="sb-time">
                    {duration(Math.max(0, clock - start))}
                  </span>
                )}
              </li>
            );
          })}
        </ul>
      )}
      {actors.some((a) => a.brief) && (
        <p className="sb-fine">{t("perBriefFine")}</p>
      )}
      <div className="sb-tail">
        <button
          type="button"
          className="sb-tog"
          aria-expanded={open}
          aria-controls={listId}
          onClick={() => setOpen((o) => !o)}
        >
          {t("box.stations", {
            done: doneCount(course),
            total: course.steps.length,
          })}
          <span className="sb-chev" aria-hidden="true" />
        </button>
        {guard}
      </div>
      {list(!open)}
    </section>
  );
}
