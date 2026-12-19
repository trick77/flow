import {
  useCallback,
  useEffect,
  useMemo,
  useRef,
  useState,
  type KeyboardEvent,
} from "react";
import { useTranslation } from "react-i18next";

import { errorCode, replyPlan, sendMessage } from "../api";
import type {
  Course,
  CourseGo,
  CourseGoThrough,
  ErrorCode,
  PlanAnswer,
} from "../api/types.gen";
import type { SendOutcome } from "../composer/Composer";
import type { PermissionMode } from "../contract/events.gen";
import { isComposingKey } from "../shell/composingKey";
import type { PlanItem } from "../timeline/fold";
import { continueMode, DEFAULT_MODES } from "../timeline/PlanCard";
import { AcceptanceLine } from "./AcceptanceLine";
import { Mark } from "./Dot";
import {
  firstRepo,
  offState,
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

// WaitKind is what the owner is asked: look at the mock, decide the plan,
// merge, release, deploy, or have a plan check that read an older plan read
// the newest (recheck, optional). A plan waiting with a stale check offers
// the further pass beside Approve, one line.
export type WaitKind =
  "mockReview" | "plan" | "merge" | "release" | "deploy" | "recheck";

// Wait is the course's ask and the repository it is for (merge, release
// with more than one in the cycle).
export interface Wait {
  kind: WaitKind;
  repo?: string;
  // An offer, not a wait: the deploy of a session that never deployed, once
  // its releases are out (deployOffered). now() knows nothing of it, so the
  // sidebar and the composer's bar do not say the owner is waited on.
  offer?: boolean;
}

// waitOf is what the course asks the owner now; undefined when it asks
// nothing. Only while the course waits on the owner, no merge is refused
// (the refusal card carries its buttons) and no message goes out. The plan
// (plan: the newest, while open) waits whether the turn that proposed it
// still runs or has ended; the other steps wait for the owner's next message
// once no turn runs. A repo
// without a pre-push hook has no gate to pass (off): the merge waits on
// nothing else. A stale plan check (staleCheck) offers its further pass
// whatever the course waits on: its button stays off while the session works
// (WaitLine's busy).
export function waitOf(
  course: Course,
  now: Now | undefined,
  plan: PlanItem | undefined,
  o: { idle: boolean; sending: boolean },
): Wait | undefined {
  const asks =
    now?.mode === "you" && !refused(course) && !o.sending ? now : undefined;
  const planned = stepOf(course, "plan") !== undefined;
  if (asks?.why === "plan" && planned && plan?.open) return { kind: "plan" };
  if (planned && staleCheck(course)) return { kind: "recheck" };
  if (now === undefined && o.idle && !o.sending && deployOffered(course))
    return { kind: "deploy", offer: true };
  if (!asks || !o.idle || !asks.step) return undefined;
  const at = asks.step;
  if (at.id === "mock_review" && at.state === "running")
    return { kind: "mockReview" };
  // With several repositories: the gate and merge of the step's own.
  const gate = stepOf(course, "gate", at.repo)?.state;
  if (
    at.id === "merge" &&
    at.state === "pending" &&
    (gate === "done" || gate === "off")
  )
    return { kind: "merge", repo: at.repo };
  // A release the repository's CI cuts (ci, selfRelease) is never the owner's.
  // One whose dispatched run failed is the owner's to ask again.
  if (
    at.id === "release" &&
    (at.state === "pending" || at.state === "failed") &&
    at.selfRelease !== true &&
    stepOf(course, "merge", at.repo)?.state === "done"
  )
    return { kind: "release", repo: at.repo };
  // The deploy once every release is out (one in CI keeps now() on the
  // machine) and none runs; only while the server takes its word.
  if (
    at.id === "deploy" &&
    at.state === "pending" &&
    deployOpen(course) &&
    course.deploy?.state !== "running" &&
    releasesOut(course)
  )
    return { kind: "deploy" };
  return undefined;
}

// deployOpen: the session is offered the deploy tool. A listed deploy step
// alone is not enough: the server refuses a word through deploy (the whole
// message) unless the session is deployable.
function deployOpen(c: Course): boolean {
  return c.deployable === true;
}

// releasesOut: every release of the cycle is out (one in CI is not yet).
function releasesOut(c: Course): boolean {
  return c.steps.every(
    (s) => s.id !== "release" || s.state === "done" || offState(s.state),
  );
}

// deployOffered: the deploy the owner may ask for though nothing waits on
// it. The server lists a deploy step only once the session first called the
// tool: before that, a released cycle has no step left and now() is done.
// Offered once a merge of the cycle is in and every release is out, while
// no deploy runs.
export function deployOffered(c: Course): boolean {
  const listed = stepOf(c, "deploy");
  return (
    deployOpen(c) &&
    !refused(c) &&
    (listed === undefined || listed.state === "pending") &&
    c.deploy?.state !== "running" &&
    c.steps.some((s) => s.id === "merge" && s.state === "done") &&
    releasesOut(c)
  );
}

// othersOpen: another repository than repo still has its merge or release
// to come from the owner; the deploy then is not this repository's to offer.
function othersOpen(c: Course, repo?: string): boolean {
  if (repo === undefined) return false;
  return c.steps.some(
    (s) =>
      s.repo !== undefined &&
      s.repo !== repo &&
      ((s.id === "merge" && (s.state === "pending" || s.state === "refused")) ||
        (s.id === "release" &&
          (s.state === "pending" || s.state === "failed"))),
  );
}

// selfReleasing: repo's release is cut by its own CI (selfRelease, known
// before the merge too; ci once it runs), never asked of the owner.
function selfReleasing(c: Course, repo?: string): boolean {
  const rel = stepOf(c, "release", repo);
  return rel?.selfRelease === true || rel?.state === "ci";
}

// chainOf is how far the owner's word can go from a wait: the steps still to
// come of the waiting repository, in order. The release only while it is the
// owner's to ask (pending, as waitOf asks it; a CI cuts its own), the deploy
// while open and no other repository's merge or release is still to come
// (one click must not deploy with another repository unmerged). Empty for a
// wait that is no merge, release or deploy.
export function chainOf(
  c: Course,
  kind: WaitKind,
  repo?: string,
): CourseGoThrough[] {
  if (kind === "deploy") return ["deploy"];
  if (kind !== "merge" && kind !== "release") return [];
  const chain: CourseGoThrough[] = kind === "merge" ? ["merge"] : [];
  if (
    kind === "release" ||
    (["pending", "failed"].includes(stepOf(c, "release", repo)?.state ?? "") &&
      !selfReleasing(c, repo))
  )
    chain.push("release");
  if (deployOpen(c) && !othersOpen(c, repo)) chain.push("deploy");
  return chain;
}

const FULL = /^(?:[0-9a-f]{40}|[0-9a-f]{64})$/;

// headOf is the commit the owner's word holds for: the course's head, for
// the first (or only) repository only, and only a whole id. Another
// repository's merge commit goes stale with its next fix commit, and the
// server drops a go whose head is not the repository's: none goes there.
export function headOf(c: Course, repo?: string): string | undefined {
  if (repo !== undefined && repo !== firstRepo(c)) return undefined;
  return c.head !== undefined && FULL.test(c.head) ? c.head : undefined;
}

// Say is how a wait line's button tells the orchestrator: a message as the
// owner's, with the owner's word on how far it goes (go) when it carries one.
export interface Say {
  say: (text: string, go?: CourseGo) => void;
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
    (text: string, go?: CourseGo) => {
      if (sending.current) return;
      sending.current = true;
      setBusy(true);
      setFailed(false);
      const { at: from, onSend: echo } = latest.current;
      const messageId = crypto.randomUUID();
      const outcome = sendMessage(sessionId, {
        clientId: messageId,
        text,
        ...(go && { go }),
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

// WaitLine is the line above the composer where the course waits on the
// owner: what it waits for and the buttons that answer, one click each.
// The plan is decided here (approve, or ask for changes with a note); a
// merge, release or deploy goes as far as the chain is picked (Go), with
// the owner's word on the message; the other buttons send their label.
export function WaitLine({
  kind,
  sessionId,
  course,
  plan,
  modes = DEFAULT_MODES,
  modeCap,
  say,
  repo,
  offer = false,
  spec = false,
  reviewer,
  busy = false,
}: {
  kind: WaitKind;
  // The deploy is offered, nothing waits on it (Wait's offer): worded so.
  offer?: boolean;
  sessionId: string;
  course: Course;
  // A spec session: its approval keeps the mode (it stays in plan, capped;
  // the server tells the agent not to build).
  spec?: boolean;
  // The model that reads a spec session's plan (recheck names it).
  reviewer?: string;
  // The session works: a message-sending button stays off (recheck).
  busy?: boolean;
  // The step's repository (owner/name), with more than one in the cycle:
  // the texts name it and the owner's word carries it.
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
  // The plan the note and the failure are for: the next plan starts without.
  const planId = plan?.request.requestId;
  const [notedFor, setNotedFor] = useState(planId);
  if (planId !== undefined && planId !== notedFor) {
    setNotedFor(planId);
    setAsking(false);
    setFeedback("");
    setError(null);
  }
  // How far the owner picked on the chain, for the wait it was picked on.
  const [pick, setPick] = useState<{
    wait: string;
    to: CourseGoThrough;
  } | null>(null);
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
  const mergeReleaseText =
    name === undefined
      ? t("act.mergeRelease")
      : pr !== undefined
        ? t("act.mergeReleaseIn", { pr, repo: name })
        : t("act.mergeReleasePlainIn", { repo: name });
  const releaseLabel =
    name === undefined ? t("act.release") : t("act.releaseIn", { repo: name });
  // The repository's CI cuts its release: the chain holds no Release, the
  // texts never ask the agent for one.
  const ciRelease = kind === "merge" && selfReleasing(course, repo);
  // Through Deploy from a merge: with the release, after the one a CI cuts,
  // or with none in the cycle.
  const mergeDeployText = (chain: readonly CourseGoThrough[]) => {
    const rel = chain.includes("release");
    const ci = !rel && ciRelease;
    if (name === undefined) {
      if (pr === undefined)
        return rel
          ? t("go.mergeReleaseDeployPlain")
          : ci
            ? t("go.mergeDeployCiPlain")
            : t("go.mergeDeployPlain");
      return rel
        ? t("go.mergeReleaseDeploy", { pr })
        : ci
          ? t("go.mergeDeployCi", { pr })
          : t("go.mergeDeploy", { pr });
    }
    if (pr === undefined)
      return rel
        ? t("go.mergeReleaseDeployPlainIn", { repo: name })
        : ci
          ? t("go.mergeDeployCiPlainIn", { repo: name })
          : t("go.mergeDeployPlainIn", { repo: name });
    return rel
      ? t("go.mergeReleaseDeployIn", { pr, repo: name })
      : ci
        ? t("go.mergeDeployCiIn", { pr, repo: name })
        : t("go.mergeDeployIn", { pr, repo: name });
  };
  // goText is the message Go sends through a step of the chain.
  const goText = (chain: readonly CourseGoThrough[], to: CourseGoThrough) => {
    if (to === "merge") return mergeLabel;
    if (to === "release")
      return chain[0] === "merge" ? mergeReleaseText : releaseLabel;
    if (chain[0] === "merge") return mergeDeployText(chain);
    if (chain[0] === "release")
      return name === undefined
        ? t("go.releaseDeploy")
        : t("go.releaseDeployIn", { repo: name });
    return t("go.deploy");
  };
  // stepLabel names a chain of one step on its button.
  const stepLabel = (s: CourseGoThrough) =>
    s === "merge"
      ? mergeLabel
      : s === "release"
        ? releaseLabel
        : t("act.deploy");
  // subOf says in words what Go through a step does, and the step the chain
  // holds past it: a release waits on the owner again, a deploy is offered.
  // A release the CI cuts follows the merge whatever is picked.
  const target = course.deploy?.target;
  const subOf = (chain: readonly CourseGoThrough[], to: CourseGoThrough) => {
    const n = chain.indexOf(to);
    const parts = chain
      .slice(0, n + 1)
      .flatMap((s) =>
        s === "merge"
          ? [
              name === undefined
                ? pr !== undefined
                  ? t("go.merges", { pr })
                  : t("go.mergesPlain")
                : pr !== undefined
                  ? t("go.mergesIn", { pr, repo: name })
                  : t("go.mergesPlainIn", { repo: name }),
              ...(ciRelease
                ? [
                    name === undefined
                      ? t("go.ciReleases")
                      : t("go.ciReleasesIn", { repo: name }),
                  ]
                : []),
            ]
          : s === "release"
            ? [
                name === undefined
                  ? t("go.releases")
                  : t("go.releasesIn", { repo: name }),
              ]
            : [target ? t("go.deploysTo", { target }) : t("go.deploys")],
      );
    const rest = chain[n + 1];
    const tail =
      rest === "release"
        ? t("go.waitsRelease")
        : rest === "deploy"
          ? t("go.offersDeploy")
          : undefined;
    const said = parts.join(t("go.and"));
    return tail ? `${said}${t("go.sep")}${tail}` : said;
  };
  // The owner's word sent with the message: the repository when the wait
  // names one, the commit it holds for; a deploy is the session's.
  const goOf = (to: CourseGoThrough): CourseGo => {
    if (kind === "deploy") return { through: to };
    const head = headOf(course, repo);
    return {
      through: to,
      ...(repo !== undefined && { repo }),
      ...(head !== undefined && { head }),
    };
  };
  const chain = chainOf(course, kind, repo);
  // The chain opens through its last step; a pick holds for its own wait
  // only, a new one opens through the last again.
  const waitKey = `${kind}:${repo ?? ""}`;
  const through: CourseGoThrough =
    pick?.wait === waitKey && chain.includes(pick.to)
      ? pick.to
      : (chain[chain.length - 1] ?? "merge");
  // A message is no answer to the open plan (it waits behind the plan's
  // turn, or expires a plan whose turn ended): with a plan waiting, the
  // further check goes as that plan's answer, which the agent gets now.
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
  // A button whose label is the message it sends.
  const sends = (label: string, primary = false) =>
    button(label, () => say.say(label), primary);
  const go = (to: CourseGoThrough) => say.say(goText(chain, to), goOf(to));
  const acts =
    kind === "mockReview"
      ? [sends(t("act.lookGood"), true)]
      : kind === "plan"
        ? [
            button(t("act.askChanges"), () => setAsking(true)),
            ...(stale ? [button(t("act.checkAgain"), checkAgain)] : []),
            button(t("act.approve"), approve, true),
          ]
        : kind === "recheck"
          ? // Optional: the plan can be approved without it.
            [button(t("act.checkAgain"), checkAgain)]
          : chain.length === 1
            ? [button(stepLabel(chain[0]), () => go(chain[0]), true)]
            : [
                <GoChain
                  key="chain"
                  chain={chain}
                  through={through}
                  onPick={(to) => setPick({ wait: waitKey, to })}
                />,
                button(t("go.go"), () => go(through), true),
              ];
  const sub = chain.length > 1 ? subOf(chain, through) : undefined;
  // A stale check always carries both; "?" only from a host that sends
  // neither, which never marks a check stale.
  const read = stepOf(course, "plan_check")?.read ?? "?";
  const recheck = t("recheck.line", {
    who: reviewer ?? t("recheck.who"),
    read,
    v: planVersion(course) ?? "?",
  });
  // An offered deploy follows the release, or the merge in a cycle without.
  const offered = stepOf(course, "release")
    ? t("wait.deployOffer")
    : t("wait.deployOfferMerged");
  const text =
    kind === "recheck"
      ? recheck
      : kind === "deploy" && offer
        ? offered
        : t(`wait.${kind}`);

  return (
    <div className="wl-wrap">
      <div className="wl">
        <Mark kind="wait" />
        <span className="wl-txt">{text}</span>
        <span className="wl-acts">{acts}</span>
        {sub && <span className="wl-sub">{sub}</span>}
      </div>
      {kind === "merge" && (
        <AcceptanceLine course={course} say={say} off={off} />
      )}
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
              if (isComposingKey(e)) return;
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

// GoChain is how far the owner's word goes: the chain's steps as one radio
// group, filled up to the one picked. Arrow keys move the pick, as in any
// radio group; Go beside it sends.
function GoChain({
  chain,
  through,
  onPick,
}: {
  chain: readonly CourseGoThrough[];
  through: CourseGoThrough;
  onPick: (to: CourseGoThrough) => void;
}) {
  const { t } = useTranslation("course");
  const refs = useRef<(HTMLButtonElement | null)[]>([]);
  const at = chain.indexOf(through);
  const onKeyDown = (e: KeyboardEvent<HTMLSpanElement>) => {
    const n = chain.length;
    const to =
      e.key === "ArrowRight" || e.key === "ArrowDown"
        ? (at + 1) % n
        : e.key === "ArrowLeft" || e.key === "ArrowUp"
          ? (at - 1 + n) % n
          : e.key === "Home"
            ? 0
            : e.key === "End"
              ? n - 1
              : -1;
    if (to < 0) return;
    e.preventDefault();
    onPick(chain[to]);
    refs.current[to]?.focus();
  };
  return (
    <span
      className="go-chain"
      role="radiogroup"
      aria-label={t("go.how")}
      onKeyDown={onKeyDown}
    >
      {chain.map((s, i) => (
        <button
          key={s}
          ref={(el) => {
            refs.current[i] = el;
          }}
          type="button"
          role="radio"
          aria-checked={i === at}
          aria-label={t("go.through", { step: t(`step.${s}`) })}
          tabIndex={i === at ? 0 : -1}
          className={i < at ? "go-seg in" : i === at ? "go-seg end" : "go-seg"}
          onClick={() => onPick(s)}
        >
          {t(`step.${s}`)}
        </button>
      ))}
    </span>
  );
}

// WaitingOn is the composer bar's word on whom the course waits: the
// owner, nobody, or the agents at work, and how far the owner's word goes
// while it stands (go).
export function WaitingOn({
  now,
  go,
}: {
  now: Now | undefined;
  go?: CourseGo;
}) {
  const { t } = useTranslation("course");
  if (now?.mode === "you")
    return (
      <span className="who who-you" role="status">
        {t("who.you")}
      </span>
    );
  if (now?.mode === "work" || now?.mode === "machine") {
    const step = go && t(`step.${go.through}`);
    return (
      <span className="who who-work" role="status">
        {step ? (
          // A phone's bar has room for the short one only (course.css).
          <>
            <span className="who-long">
              {t("who.workingThrough", { step })}
            </span>
            <span className="who-short">{t("who.through", { step })}</span>
          </>
        ) : (
          t("who.working")
        )}
      </span>
    );
  }
  return (
    <span className="who" role="status">
      {t("who.nobody")}
    </span>
  );
}
