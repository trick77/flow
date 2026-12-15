import { useCallback, useEffect, useMemo, useRef, useState } from "react";
import { useTranslation } from "react-i18next";

import { errorCode, replyPlan, sendMessage } from "../api";
import type { Course, ErrorCode, PlanAnswer } from "../api/types.gen";
import type { SendOutcome } from "../composer/Composer";
import type { PermissionMode } from "../contract/events.gen";
import type { PlanItem } from "../timeline/fold";
import { continueMode, DEFAULT_MODES } from "../timeline/PlanCard";
import type { Station } from "./assign";
import { Mark } from "./Dot";
import {
  planVersion,
  pullOf,
  refused,
  repoName,
  shownCurrent,
  staleCheck,
  stepKey,
  stepOf,
  type Now,
} from "./model";
import "./course.css";

// WaitKind is what the owner is asked at a station: look at the mock,
// decide the plan, merge, release, or have a plan check that read an older
// plan read the newest (recheck, optional). Both plan asks belong to the plan
// station: a plan waiting with a stale check offers the further pass beside
// Approve, one line at the station's end.
export type WaitKind = "mockReview" | "plan" | "merge" | "release" | "recheck";

// openPlanOf is the station's newest plan item while it waits for a
// decision.
export function openPlanOf(st: Station): PlanItem | undefined {
  if (st.step.id !== "plan") return undefined;
  const plan = [...st.items]
    .reverse()
    .find((it): it is PlanItem => it.type === "plan");
  return plan?.open ? plan : undefined;
}

// waitOf is what the station asks the owner now; undefined when it asks
// nothing. Only while the course waits on the owner, no merge is refused
// (the refusal card carries its buttons) and no message goes out. The plan
// waits inside the turn that proposed it; the other steps wait for the
// owner's next message once no turn runs. A repo without a pre-push hook has
// no gate to pass (off): the merge waits on nothing else. A stale plan check
// (staleCheck) offers its further pass at the plan station whatever the
// course waits on, with the waiting plan's decision when one waits: its
// button stays off while the session works (WaitLine's busy).
export function waitOf(
  st: Station,
  course: Course,
  now: Now | undefined,
  o: { idle: boolean; sending: boolean },
): WaitKind | undefined {
  const asks =
    now?.mode === "you" && !refused(course) && !o.sending ? now : undefined;
  if (asks?.why === "plan" && openPlanOf(st)) return "plan";
  if (st.step.id === "plan" && staleCheck(course)) return "recheck";
  if (!asks) return undefined;
  if (!o.idle || !asks.step || stepKey(asks.step) !== stepKey(st.step))
    return undefined;
  const at = asks.step;
  if (at.id === "mock_review" && at.state === "running") return "mockReview";
  // With several repositories: the gate and merge of the station's own.
  const gate = stepOf(course, "gate", at.repo)?.state;
  if (
    at.id === "merge" &&
    at.state === "pending" &&
    (gate === "done" || gate === "off")
  )
    return "merge";
  // A release the repository's CI cuts (ci) is never the owner's.
  if (
    at.id === "release" &&
    at.state === "pending" &&
    stepOf(course, "merge", at.repo)?.state === "done"
  )
    return "release";
  return undefined;
}

// Say is how a wait line's button tells the orchestrator: its label goes out
// as the owner's message.
export interface Say {
  say: (text: string) => void;
  // A message is on its way or went out at this step: the buttons stay off.
  held: boolean;
  failed: boolean;
}

// useSay sends a wait line's messages for a session. It lives with the
// session's view, not the line: the line goes while the message is on its
// way, and its guard and failure must outlast that. A message that went out
// holds the buttons until the turn it starts shows (no longer idle) or the
// course moves on (at changes), so a second click does not send it again.
// onSend shows the message at once, as the composer's own (an echo).
export function useSay(
  sessionId: string,
  course: Course | undefined,
  idle: boolean,
  onSend?: (
    echo: { messageId: string; text: string; ts: string },
    outcome: Promise<SendOutcome>,
  ) => void,
): Say {
  const cur = course ? shownCurrent(course) : undefined;
  const at = cur ? `${stepKey(cur)}:${cur.state}` : "";
  const [busy, setBusy] = useState(false);
  const [failed, setFailed] = useState(false);
  const [sent, setSent] = useState<string | null>(null);
  if (sent !== null && (!idle || sent !== at)) setSent(null);
  const sending = useRef(false);
  // The step and the echo's sink as of the last render, for the click.
  const latest = useRef({ at, onSend });
  useEffect(() => {
    latest.current = { at, onSend };
  });
  const say = useCallback(
    (text: string) => {
      if (sending.current) return;
      sending.current = true;
      setBusy(true);
      setFailed(false);
      const { at: from, onSend: echo } = latest.current;
      const messageId = crypto.randomUUID();
      const outcome = sendMessage(sessionId, {
        clientId: messageId,
        text,
      }).then(
        (): SendOutcome => ({ ok: true }),
        (err: unknown): SendOutcome => ({
          ok: false,
          error: errorCode(err),
          // Nothing goes back into a box: the line says it failed.
          returned: true,
        }),
      );
      echo?.({ messageId, text, ts: new Date().toISOString() }, outcome);
      void outcome.then((r) => {
        sending.current = false;
        setBusy(false);
        if (r.ok) setSent(from);
        else setFailed(true);
      });
    },
    [sessionId],
  );
  const held = busy || sent !== null;
  return useMemo(() => ({ say, held, failed }), [say, held, failed]);
}

// WaitLine is the line in the open station where the course waits on the
// owner: what it waits for and the buttons that answer, one click each.
// The plan is decided here (approve, or ask for changes with a note); the
// other buttons send their label to the orchestrator.
export function WaitLine({
  kind,
  sessionId,
  course,
  plan,
  modes = DEFAULT_MODES,
  modeCap,
  say,
  repo,
  spec = false,
  reviewer,
  busy = false,
}: {
  kind: WaitKind;
  sessionId: string;
  course: Course;
  // A spec session: its approval keeps the mode (it stays in plan, capped;
  // the server tells the agent not to build).
  spec?: boolean;
  // The model that reads a spec session's plan (recheck names it).
  reviewer?: string;
  // The session works: a message-sending button stays off (recheck).
  busy?: boolean;
  // The station's repository (owner/name), with more than one in the cycle:
  // the merge and release buttons name it.
  repo?: string;
  // The plan waiting for a decision (kind plan; kind recheck while one
  // waits: the further check is then asked for in its answer).
  plan?: PlanItem;
  // The catalog's modes and the session's cap: the mode an approval
  // continues in, as the plan card picks it.
  modes?: readonly PermissionMode[];
  modeCap?: PermissionMode;
  say: Say;
}) {
  const { t } = useTranslation("course");
  const [asking, setAsking] = useState(false);
  const [feedback, setFeedback] = useState("");
  // The request answered here. A recheck line outlives the plan it answered
  // (the check can stay stale against the next one): that plan's answer
  // holds the buttons, and so does an answered plan gone (resolved) until
  // the turn it starts shows (busy), or a Check again would go out twice.
  // The next plan's line is free.
  const [answered, setAnswered] = useState<string | null>(null);
  const [error, setError] = useState<ErrorCode | null>(null);
  if (busy && answered !== null && plan === undefined) setAnswered(null);
  const decided =
    answered !== null &&
    (plan === undefined || answered === plan.request.requestId);

  const reply = (answer: PlanAnswer) => {
    if (!plan) return;
    const requestId = plan.request.requestId;
    setAnswered(requestId);
    setError(null);
    replyPlan(sessionId, requestId, answer).catch((err: unknown) => {
      setAnswered(null);
      setError(errorCode(err));
    });
  };
  const approve = () => {
    if (spec) {
      reply({ decision: "approved" });
      return;
    }
    const next = continueMode(modes, modeCap);
    reply(
      next ? { decision: "approved", mode: next } : { decision: "approved" },
    );
  };
  const sendFeedback = () => {
    const text = feedback.trim();
    reply({ decision: "rejected", ...(text === "" ? {} : { feedback: text }) });
  };

  const pr = pullOf(course, repo)?.number ?? stepOf(course, "merge", repo)?.pr;
  const name = repo !== undefined ? repoName(repo) : undefined;
  const mergeLabel =
    name === undefined
      ? pr !== undefined
        ? t("act.merge", { pr })
        : t("act.mergePlain")
      : pr !== undefined
        ? t("act.mergeIn", { pr, repo: name })
        : t("act.mergePlainIn", { repo: name });
  const mergeReleaseLabel =
    name === undefined
      ? t("act.mergeRelease")
      : pr !== undefined
        ? t("act.mergeReleaseIn", { pr, repo: name })
        : t("act.mergeReleasePlainIn", { repo: name });
  const releaseLabel =
    name === undefined ? t("act.release") : t("act.releaseIn", { repo: name });
  // A message would wait behind the open plan's turn: with a plan waiting,
  // the further check goes as that plan's answer, which the agent gets now.
  const checkAgain = () => {
    if (plan) reply({ decision: "rejected", feedback: t("recheck.ask") });
    else say.say(t("act.checkAgain"));
  };
  // A plan waiting while the check read an older one: the further pass
  // goes as its answer, beside Approve.
  const stale = kind === "plan" && staleCheck(course) !== undefined;
  const off = kind === "plan" ? decided : decided || say.held || busy;
  const button = (label: string, onClick: () => void, primary = false) => (
    <button
      key={label}
      type="button"
      className={primary ? "btn primary" : "btn"}
      disabled={off}
      onClick={onClick}
    >
      {label}
    </button>
  );
  const sends = (label: string, primary = false) =>
    button(label, () => say.say(label), primary);
  const acts =
    kind === "mockReview"
      ? [sends(t("act.lookGood"), true)]
      : kind === "plan"
        ? [
            button(t("act.askChanges"), () => setAsking(true)),
            ...(stale ? [button(t("act.checkAgain"), checkAgain)] : []),
            button(t("act.approve"), approve, true),
          ]
        : kind === "merge"
          ? [sends(mergeReleaseLabel), sends(mergeLabel, true)]
          : kind === "recheck"
            ? // Optional: the plan can be approved without it.
              [button(t("act.checkAgain"), checkAgain)]
            : [sends(releaseLabel, true)];
  // A stale check always carries both; "?" only from a host that sends
  // neither, which never marks a check stale.
  const read = stepOf(course, "plan_check")?.read ?? "?";
  const recheck = t("recheck.line", {
    who: reviewer ?? t("recheck.who"),
    read,
    v: planVersion(course) ?? "?",
  });
  const text = kind === "recheck" ? recheck : t(`wait.${kind}`);

  return (
    <div className="wl-wrap">
      <div className="wl">
        <Mark kind="wait" />
        <span className="wl-txt">{text}</span>
        <span className="wl-acts">{acts}</span>
      </div>
      {stale && <p className="wl-fine wl-stale">{recheck}</p>}
      {(kind === "recheck" || stale) && (
        <p className="wl-fine">{t("recheck.fine", { read })}</p>
      )}
      {kind !== "plan" && say.failed && (
        <p className="wl-fail" role="alert">
          {t("messageFailed")}
        </p>
      )}
      {(kind === "plan" || kind === "recheck") && error && (
        <p className="wl-fail" role="alert">
          {t(error, { ns: "errors" })}
        </p>
      )}
      {kind === "plan" && asking && (
        <div className="wl-fb">
          <textarea
            className="plan-fb"
            rows={2}
            aria-label={t("planFeedback", { ns: "timeline" })}
            placeholder={t("planFeedback", { ns: "timeline" })}
            value={feedback}
            readOnly={decided}
            autoFocus
            onChange={(e) => setFeedback(e.target.value)}
            onKeyDown={(e) => {
              if (e.repeat) return;
              // Safari: the Enter confirming an IME candidate comes after
              // compositionend, isComposing false, keyCode 229.
              if (e.nativeEvent.isComposing || e.nativeEvent.keyCode === 229)
                return;
              if (e.key !== "Enter" || e.shiftKey) return;
              e.preventDefault();
              // A bare rejection goes only through the button.
              if (!decided && feedback.trim() !== "") sendFeedback();
            }}
          />
          <div className="wl-fb-acts">
            <button
              type="button"
              className="btn ghost"
              disabled={decided}
              onClick={() => setAsking(false)}
            >
              {t("cancel", { ns: "timeline" })}
            </button>
            <button
              type="button"
              className="btn primary"
              disabled={decided}
              onClick={sendFeedback}
            >
              {t("sendFeedback", { ns: "timeline" })}
            </button>
          </div>
        </div>
      )}
    </div>
  );
}

// WaitingOn is the composer bar's word on whom the course waits: the
// owner, nobody, or the agents at work.
export function WaitingOn({ now }: { now: Now | undefined }) {
  const { t } = useTranslation("course");
  if (now?.mode === "you")
    return (
      <span className="who who-you" role="status">
        {t("who.you")}
      </span>
    );
  if (now?.mode === "work" || now?.mode === "machine")
    return (
      <span className="who who-work" role="status">
        {t("who.working")}
      </span>
    );
  return (
    <span className="who" role="status">
      {t("who.nobody")}
    </span>
  );
}
