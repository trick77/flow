import { Fragment, useContext, useState, type ReactNode } from "react";
import { useTranslation } from "react-i18next";

import type {
  AgentCatalog,
  Course,
  CourseStepId,
  Provider,
} from "../api/types.gen";
import { modelLabel, releaseLabel } from "../composer/catalog";
import {
  covered,
  isGoStep,
  summary,
  timeOf,
  unitLabel,
  type Now,
} from "../course/model";
import { useStepName } from "../course/Marks";
import { StepTime } from "../course/StepTime";
import {
  formatClock,
  formatCompact,
  formatDuration,
  formatNumber,
  formatUsd,
  sentence,
} from "../i18n/format";
import { SEP } from "../i18n/middot";
import { Icon } from "../shell/Icon";
import { MainSession, OpenSession, SessionLink } from "../timeline/SessionLink";
import {
  waitRow,
  type Decision,
  type Money,
  type PassLine,
  type RunLine,
  type RunModel,
  type StepLine,
  type Verdicts,
} from "./model";

export function moneyText(money: Money | undefined): string {
  if (!money) return "–";
  const mark = money.atLeast
    ? "≥"
    : money.atMost
      ? "≤"
      : money.estimate
        ? "≈"
        : "";
  return `${mark}${formatUsd(money.usd)}`;
}

export function modelName(
  catalog: AgentCatalog | undefined,
  model: string | undefined,
  provider?: Provider,
): string | undefined {
  if (!model) return undefined;
  if (provider) return modelLabel(catalog, provider, model);
  const p = catalog?.providers.find((x) =>
    x.models.some((m) => m.id === model),
  );
  return p
    ? modelLabel(catalog, p.provider, model)
    : (releaseLabel(model) ?? model);
}

// stepClass is a step's dot. What came since a stamp, or the owner passed
// over, is a hint, not a failure: neither it nor an acceptance check nobody
// could read holds anything.
function stepClass(st: StepLine): string {
  const state = st.step.state;
  if (st.unchecked !== undefined) return "fail";
  if (state === "done") return "ok";
  if (state === "running" || state === "ci") return "run";
  if (state === "stale" || state === "overridden") return "hint";
  if (state === "missing" && st.step.id === "acceptance") return "hint";
  if (state === "failed" || state === "refused" || state === "missing")
    return "fail";
  return "skip";
}

// useTag is the word beside a step whose stamp does not hold;
// undefined for every other.
function useTag(st: StepLine): string | undefined {
  const { t } = useTranslation("course");
  const state = st.step.state;
  if (st.unchecked !== undefined) return t("stamp.missing");
  if (state === "stale") return t("stamp.stale");
  if (state === "missing")
    return t(st.step.id === "acceptance" ? "stamp.open" : "stamp.missing");
  return undefined;
}

function Sep() {
  return <span className="fsep">·</span>;
}

// VerdictFigures says, after a count of objections, how many of them the plan
// writer took. What it rejected is not said: it is the rest.
function VerdictFigures({
  verdicts,
  sep = <Sep />,
}: {
  verdicts: Verdicts;
  sep?: ReactNode;
}) {
  const { t } = useTranslation("course");
  const { of, taken, unrated } = verdicts;
  if (unrated === of)
    return (
      <>
        {sep}
        <span className="nr">{t("sm.notRated")}</span>
      </>
    );
  return (
    <>
      {sep}
      <span>{t("sm.taken", { count: taken })}</span>
      {unrated > 0 && (
        <>
          {sep}
          <span className="nr">{t("sm.notRatedN", { count: unrated })}</span>
        </>
      )}
    </>
  );
}

// Figures are a row's columns after its name and fact: how long it took (so far),
// on which model, for how much. A column without a value stays empty.
function Figures({
  ms,
  running = false,
  model,
  cost,
}: {
  ms?: number;
  running?: boolean;
  model?: string;
  cost?: string;
}) {
  const { t } = useTranslation("factory");
  // Under a minute in seconds: a column of "0m" says nothing.
  const span =
    ms === undefined
      ? undefined
      : ms < 60_000
        ? formatClock(ms)
        : formatDuration(ms);
  return (
    <>
      <span
        className="tl-took"
        title={span && t(running ? "soFar" : "took", { span })}
      >
        {span}
      </span>
      <span className="tl-model" title={model}>
        {model}
      </span>
      <span className="tl-cost">{cost}</span>
    </>
  );
}

function PassRow({
  stepId,
  pass,
  by,
}: {
  stepId: CourseStepId;
  pass: PassLine;
  // Who answered a plan check pass, with how many objections: "MiMo 3".
  by?: string;
}) {
  const { t } = useTranslation("course");
  const label =
    stepId === "plan" && pass.version !== undefined
      ? t("st.version", { n: formatNumber(pass.version) })
      : t(stepId === "mock" ? "res.round" : "res.checkPass", {
          n: formatNumber(pass.n),
        });

  let found: string | undefined;
  if (pass.files !== undefined) {
    found = pass.files.join(", ") || undefined;
  } else if (pass.objections !== undefined) {
    found =
      pass.objections > 0
        ? t("sm.objections", { count: pass.objections })
        : t("res.noObjections");
  } else if (stepId === "code_review") {
    if (pass.cut) found = t("sm.findingsCut");
    else if (pass.count !== undefined) {
      found =
        pass.count > 0
          ? t("sm.findings", { count: pass.count })
          : t("sm.noFindings");
    }
  }

  const time = timeOf(pass.at);
  const facts = [
    time,
    pass.read !== undefined
      ? t("sm.read", { v: formatNumber(pass.read) })
      : undefined,
    pass.level,
    by,
  ].filter((x) => x);
  return (
    <li className="kid pass">
      <div className="tl-line">
        <div className="tl-step">
          <span className="kid-id">{label}</span>
          {found !== undefined && (
            <span>
              {found}
              {pass.verdicts && <VerdictFigures verdicts={pass.verdicts} />}
            </span>
          )}
          <span className="s">
            {facts.map((fact, i) => (
              <Fragment key={i}>
                {i > 0 && <Sep />}
                <span>{fact}</span>
              </Fragment>
            ))}
          </span>
        </div>
        <Figures ms={pass.ms} running={pass.running === true} />
      </div>
    </li>
  );
}

// useListed tells whether a session is there to open: listed, or nothing is
// known of the list.
function useListed() {
  const mainOf = useContext(MainSession);
  return (id: string | undefined): id is string =>
    id !== undefined && (mainOf === null || mainOf(id) !== undefined);
}

// RowName is a row's name; with a session it is the button the whole row
// answers to (factory.css, .row-open). No SessionLink: a child's address is
// its main session's, this very page, so a new tab would not show the child.
function RowName({
  sessionId,
  children,
}: {
  sessionId: string | undefined;
  children: ReactNode;
}) {
  const open = useContext(OpenSession);
  if (sessionId === undefined) return children;
  return (
    <button
      type="button"
      className="row-open"
      onClick={() => open?.(sessionId)}
    >
      {children}
    </button>
  );
}

function RunRow({
  run,
  catalog,
}: {
  run: RunLine;
  catalog: AgentCatalog | undefined;
}) {
  const { t } = useTranslation("factory");
  const listed = useListed();
  const sessionId = listed(run.sessionId) ? run.sessionId : undefined;
  const label = unitLabel(run.title);
  const title = label.title || t(run.followUp ? "followUp" : "unnamedRun");
  const model = modelName(catalog, run.model);

  // A follow-up's cost is in its session's row. An unknown one shows nothing.
  const amount = run.cost && !run.followUp ? moneyText(run.cost) : undefined;
  const tokens =
    run.tokens !== undefined && !run.followUp
      ? t("tokens", { n: formatCompact(run.tokens) })
      : undefined;

  const startMs = Date.parse(run.at);
  const endAt =
    run.ms !== undefined && !Number.isNaN(startMs)
      ? new Date(startMs + run.ms).toISOString()
      : undefined;
  const state =
    run.state === "running" ? (
      <span className="doing">
        <i className="fdot run" aria-hidden="true" />
        {run.doing !== undefined
          ? sentence(run.doing)
          : t(run.waiting ? "waitingOnYou" : "running")}
      </span>
    ) : run.state === "failed" ? (
      <span className="bad">{t("failed")}</span>
    ) : endAt !== undefined ? (
      t("doneAt", { at: timeOf(endAt) })
    ) : (
      t("done")
    );

  const hasCounts = run.added !== undefined || run.removed !== undefined;
  return (
    <li className="kid run">
      <div className="tl-line">
        <div className="tl-step">
          <RowName sessionId={sessionId}>
            {label.code && <span className="kid-id">{label.code}</span>}
            {title}
          </RowName>
          <span className="s">
            {state}
            {hasCounts && (
              <>
                <Sep />
                <span className="counts">
                  <span className="add">+{formatNumber(run.added ?? 0)}</span>{" "}
                  <span className="del">−{formatNumber(run.removed ?? 0)}</span>
                </span>
              </>
            )}
            {tokens !== undefined && (
              <>
                <Sep />
                <span>{tokens}</span>
              </>
            )}
          </span>
        </div>
        <Figures
          ms={run.ms}
          running={run.state === "running"}
          model={model}
          cost={amount}
        />
      </div>
    </li>
  );
}

// useFact is what a step's row says under its name. asked: the decision row
// after it waits on the owner.
function useFact(
  st: StepLine,
  course: Course | undefined,
  waits: boolean,
  asked: boolean,
): string {
  const { t } = useTranslation("course");
  const { t: tf } = useTranslation("factory");
  if (st.breakdown)
    return st.step.state === "done" ? tf("done") : t("state.pending");
  if (st.unchecked !== undefined)
    return t("sm.checkNone", { v: formatNumber(st.unchecked) });
  // Its approval has a row of its own.
  if (st.step.id === "plan" && (st.step.state === "done" || asked))
    return tf("proposed");
  // Two names fit the line.
  if (st.files?.length)
    return st.files.length > 2
      ? tf("pages", { count: st.files.length })
      : st.files.join(", ");
  return summary(t, st.step, {
    course: st.course ?? course,
    wait: waits && "bare",
  });
}

// ReviewerRow is a plan review session: its model, what it raised when the
// check ran once (several passes say it per pass), its log.
function ReviewerRow({
  run,
  st,
  catalog,
}: {
  run: RunLine;
  st: StepLine;
  catalog: AgentCatalog | undefined;
}) {
  const { t } = useTranslation("factory");
  const { t: tc } = useTranslation("course");
  const listed = useListed()(run.id);
  const answer = st.passes.length === 0 ? run.answers?.[0] : undefined;
  // Only a check that failed misses an answer for certain, and a course logged
  // before answers were has none at all. A further pass may ask some of the
  // reviewers: of several without an answer none is named.
  const last = st.step.count || 1;
  const answered = (r: RunLine) => !!r.answers?.some((a) => a.pass === last);
  const without = st.runs.filter(
    (r) => r.answers !== undefined && !answered(r),
  );
  const silent =
    st.step.state === "missing" &&
    !answered(run) &&
    st.runs.some((r) => r.answers?.length) &&
    (last === 1 || without.length === 1);

  let said: ReactNode;
  if (run.state === "running")
    said = (
      <span className="doing">
        <i className="fdot run" aria-hidden="true" />
        {run.doing !== undefined
          ? sentence(run.doing)
          : t(run.waiting ? "waitingOnYou" : "running")}
      </span>
    );
  else if (run.state === "failed")
    said = <span className="bad">{t("failed")}</span>;
  else if (silent) said = <span className="bad">{t("noAnswer")}</span>;
  else if (answer)
    said =
      answer.count > 0 ? (
        <>
          {tc("sm.objections", { count: answer.count })}
          {/* What is missing the step's row says. */}
          {answer.verdicts && (
            <VerdictFigures verdicts={{ ...answer.verdicts, unrated: 0 }} />
          )}
        </>
      ) : (
        sentence(tc("sm.noObjections"))
      );

  return (
    <li className="kid run">
      <div className="tl-line">
        <div className="tl-step">
          <RowName sessionId={listed ? run.id : undefined}>
            <span className="kid-id">
              {modelName(catalog, run.model) ?? t("unnamedRun")}
            </span>
          </RowName>
          {said && <span className="s">{said}</span>}
        </div>
        <Figures cost={run.cost && moneyText(run.cost)} />
      </div>
    </li>
  );
}

// lastOf is when the last of them began, in ms; -Infinity for none.
const lastOf = (lines: readonly { at: string }[]) =>
  Math.max(
    ...lines.map((l) => Date.parse(l.at)).filter((t) => !Number.isNaN(t)),
  );

// lastIn is when the last thing under a step began. The rounds of a spec's
// mock do not count: who checked the spec shows without a click, not they.
const lastIn = (st: StepLine) =>
  lastOf(
    st.planning && st.step.id === "mock" ? st.runs : [...st.runs, ...st.passes],
  );

// newestRun is when the newest run of all began, and its step.
function newestRun(steps: readonly StepLine[]) {
  let newest: { key?: string; at: number } = { at: -Infinity };
  for (const s of steps) {
    const at = lastOf(s.runs);
    if (at > -Infinity && at >= newest.at) newest = { key: s.key, at };
  }
  return newest;
}

// useDecided words a decision of the owner's: as given, or as still to give.
function useDecided() {
  const { t } = useTranslation("factory");
  const name = useStepName();
  return (d: Decision): string => {
    switch (d.kind) {
      case "mock":
        return t(d.given ? "mockAccepted" : "mockWord");
      case "plan":
        if (!d.given) return t("planWord");
        return d.version === undefined
          ? t("planApproved")
          : t("planApprovedIn", { n: formatNumber(d.version) });
      case "go":
        return d.given ? t(`goThrough.${d.through ?? "merge"}`) : t("goWord");
      case "override": {
        const steps = (d.missing ?? []).map((id) => name(id)).join(", ");
        return steps ? t("letThroughWithout", { steps }) : t("letThrough");
      }
    }
  };
}

// DecisionRow is a fixed decision of the owner's between the steps: a person
// in place of the dot, no model and no cost.
function DecisionRow({
  st,
  decision,
  waits,
  word,
}: {
  st: StepLine;
  decision: Decision;
  // The run waits on the owner for it.
  waits: boolean;
  word: ReactNode;
}) {
  const { t } = useTranslation("factory");
  const { t: tc } = useTranslation("course");
  const said = useDecided()(decision);
  const listed = useListed();
  const under = waits
    ? t("waitingOnYou")
    : decision.buildAt !== undefined
      ? t("buildStarted", { at: timeOf(decision.buildAt) })
      : undefined;
  const state = decision.given ? "given" : waits ? "wait" : "coming";
  return (
    <li className={`tl-row dec ${state}`}>
      <span className="tl-dot">
        <Icon name="person" />
      </span>
      {st.at !== undefined ? (
        <StepTime at={st.at} />
      ) : (
        <span className="tl-time" />
      )}
      <div className="tl-body">
        <div className="tl-line">
          <div className="tl-step">
            {/* The spec session's link, only while it is there to open. */}
            {listed(decision.specId) ? (
              <SessionLink id={decision.specId} className="row-open">
                {said}
              </SessionLink>
            ) : (
              said
            )}
            {state === "coming" && (
              <span className="sr-only">{tc("state.pending")}</span>
            )}
          </div>
          {under !== undefined && <div className="s">{under}</div>}
        </div>
        {word}
      </div>
    </li>
  );
}

function StepRow({
  course,
  st,
  waitKey,
  asked,
  live,
  newest,
  word,
  catalog,
}: {
  course: Course | undefined;
  st: StepLine;
  waitKey: string | undefined;
  // The run waits on the owner's decision about this step, at its own row.
  asked: boolean;
  // The run stands here and works, whatever the step's own state: a step is
  // pending until its first pass begins, well after the work on it.
  live: boolean;
  // No run of another step began after the last thing in this one.
  newest: boolean;
  word: ReactNode;
  catalog: AgentCatalog | undefined;
}) {
  const { t } = useTranslation("course");
  const { t: tf } = useTranslation("factory");
  const name = useStepName();
  const tag = useTag(st);
  const preparing = live && st.step.state === "pending";
  // A proposed plan runs on until it is approved: its own work is done.
  const rests = asked && st.step.state === "running";
  const tone = preparing ? "run" : rests ? "ok" : stepClass(st);
  const running =
    preparing ||
    (st.step.state === "running" && !rests) ||
    st.step.state === "ci";
  // A step stands open while it or a run of it works and until a later one has
  // runs of its own; with a failure in it for good (owner decision). The
  // owner's own fold holds, a closed one until the step starts again.
  const unfolded =
    running ||
    newest ||
    tone === "fail" ||
    st.runs.some((r) => r.state !== "done");
  const [folded, setFolded] = useState<boolean>();
  const open = folded === undefined ? unfolded : !folded;
  const [wasRunning, setWasRunning] = useState(running);
  if (running !== wasRunning) {
    setWasRunning(running);
    if (running && folded) setFolded(undefined);
  }

  const stated = useFact(st, course, st.key === waitKey, asked);
  const fact =
    preparing && stated === t("state.pending")
      ? tf(st.breakdown ? "splitting" : "preparing")
      : stated;
  // "not yet" is the empty dot's to say (owner decision), in words only to a
  // screen reader.
  const notYet = fact === t("state.pending");
  // A step without a known cost shows none, no dash (owner decision). A mock's
  // cost stands in the Plan line's amount, and says so.
  const rest = [
    st.objections ? t("sm.objections", { count: st.objections }) : undefined,
    !st.cost && st.costInPlan
      ? tf("costIn", { step: name("plan") })
      : undefined,
  ].filter((x) => x !== undefined);
  // Nor the state's word when the tag beside the name says it.
  const said =
    notYet || st.costOnly || (tag && fact === t(`state.${st.step.state}`))
      ? undefined
      : sentence(fact);
  const meta = said !== undefined || rest.length > 0;
  const expandable = st.passes.length > 0 || st.runs.length > 0;
  // A round of reviewers on several models: the step itself names only the
  // first one's.
  const reviewers = st.runs.filter((r) => r.answers !== undefined);
  const models = new Set(reviewers.map((r) => r.model)).size;
  const model =
    models > 1
      ? tf("models", { count: models })
      : modelName(catalog, st.model, st.step.provider);
  const byPass = (n: number) =>
    reviewers
      .flatMap((r) =>
        (r.answers ?? [])
          .filter((a) => a.pass === n)
          .map(
            (a) =>
              `${modelName(catalog, r.model) ?? ""} ${formatNumber(a.count)}`,
          ),
      )
      .join(", ");

  const line = (
    <>
      <div className="tl-step">
        {st.breakdown ? tf("breakdown") : name(st.step.id, st.step.repo)}
        {st.version !== undefined && (
          <span className="x">
            {t("st.version", { n: formatNumber(st.version) })}
          </span>
        )}
        {st.times !== undefined &&
          st.times > 1 &&
          !(st.step.id === "plan" && st.version !== undefined) && (
            <span className="x">
              {t("st.times", { n: formatNumber(st.times) })}
            </span>
          )}
        {st.units && (
          <span className="x">
            {t("st.units", {
              done: formatNumber(st.units.done),
              total: formatNumber(st.units.total),
            })}
          </span>
        )}
        {tag && <span className={`ftag ${tone}`}>{tag}</span>}
        {expandable && <Icon name="chevRight" className="fchev" />}
        {notYet && <span className="sr-only">{fact}</span>}
      </div>
      {meta && (
        <div className="s">
          {said !== undefined && (
            <span className={tag && `ffact ${tone}`}>{said}</span>
          )}
          {said !== undefined && rest.length > 0 && SEP}
          {said === undefined ? sentence(rest.join(SEP)) : rest.join(SEP)}
          {st.verdicts && <VerdictFigures verdicts={st.verdicts} sep={SEP} />}
        </div>
      )}
      <Figures
        ms={st.ms}
        running={st.running === true}
        model={model}
        cost={st.cost && moneyText(st.cost)}
      />
    </>
  );

  return (
    <li
      className={`tl-row ${tone}${live ? " live" : ""}${st.key === waitKey ? " you" : ""}`}
    >
      <span className="tl-dot" />
      <StepTime at={st.at} />
      <div className="tl-body">
        {expandable ? (
          <details
            open={open}
            // It fires for the step's own folding too: only a state the
            // step did not ask for is the owner's.
            onToggle={(e) => {
              const now = e.currentTarget.open;
              if (now !== open) setFolded(!now);
            }}
          >
            <summary className="tl-line">{line}</summary>
            <ul className="subs">
              {st.passes.map((p) => (
                <PassRow
                  key={`p${p.n}`}
                  stepId={st.step.id}
                  pass={p}
                  by={byPass(p.n)}
                />
              ))}
              {st.runs.map((r) =>
                r.answers !== undefined ? (
                  <ReviewerRow key={r.id} run={r} st={st} catalog={catalog} />
                ) : (
                  <RunRow key={`${r.kind}:${r.id}`} run={r} catalog={catalog} />
                ),
              )}
            </ul>
          </details>
        ) : (
          <div className="tl-line">{line}</div>
        )}
        {word}
      </div>
    </li>
  );
}

// wordKey is the station that shows the orchestrator's latest word: the row
// the run waits on the owner at (waitRow), else where it stands (here; a mock's
// review has the owner's row alone), else the last step it came to. Undefined
// without one: the word then stands under the stations.
export function wordKey(
  steps: readonly StepLine[],
  here: string | undefined,
  waitAt?: string,
): string | undefined {
  const row = (key: string | undefined) =>
    key === undefined ? undefined : steps.find((s) => s.key === key);
  const at =
    row(waitAt) ??
    row(here) ??
    (here !== undefined
      ? steps.find((s) => s.decision?.waits.includes(here))
      : undefined);
  if (at) return at.key;
  return steps
    .filter(
      ({ decision, step: { state } }) =>
        !decision && !["pending", "off", "none"].includes(state),
    )
    .pop()?.key;
}

// begun tells a row the run came to from one still ahead of it.
const begun = ({ decision, step: { state } }: StepLine) =>
  decision ? decision.given : !["pending", "off", "none"].includes(state);

// ownSince is when the orchestrator's own work began: the last thing under a
// step ended, the owner wrote or the turn began, whichever came last. What
// still runs has no end: its ms count up to now.
function ownSince(
  steps: readonly StepLine[],
  starts: readonly (string | undefined)[],
): string | undefined {
  const ends = steps
    .flatMap((s) => [
      ...[s, ...s.passes].filter((l) => !l.running),
      ...s.runs.filter((r) => r.state !== "running"),
    ])
    .map((l) => Date.parse(l.at ?? "") + (l.ms ?? 0));
  const last = Math.max(
    ...[...ends, ...starts.map((at) => Date.parse(at ?? ""))].filter(
      (t) => !Number.isNaN(t),
    ),
  );
  return last > -Infinity ? new Date(last).toISOString() : undefined;
}

// OwnRow is the orchestrator at work between the steps: on the thread only
// while it lasts, its cost stands in the side column.
function OwnRow({
  since,
  first,
}: {
  since: string | undefined;
  // No step has begun: it is between none.
  first: boolean;
}) {
  const { t } = useTranslation("factory");
  return (
    <li className="tl-row run live own">
      <span className="tl-dot" />
      <StepTime at={since} />
      <div className="tl-body">
        <div className="tl-line">
          <div className="tl-step">{t("orchestrating")}</div>
          {!first && <div className="s">{t("betweenSteps")}</div>}
        </div>
      </div>
    </li>
  );
}

export function Run({
  course,
  run,
  here,
  waitKey,
  why,
  working = false,
  word,
  hold = false,
  asked,
  turnAt,
  catalog,
}: {
  course: Course | undefined;
  run: RunModel;
  // The key of the step the run stands at.
  here?: string;
  // The key of the step it waits on the owner at, and what for.
  waitKey?: string;
  why?: Now["why"];
  // The run works, as the status pill says: something here pulses with it.
  working?: boolean;
  // The orchestrator's latest word (Word).
  word?: ReactNode;
  // The word holds a card the owner may be filling in: it stays at its
  // station until that is answered, wherever the run goes on.
  hold?: boolean;
  // When the owner last wrote.
  asked?: string;
  // When the running turn began: not only the owner starts one.
  turnAt?: string;
  catalog?: AgentCatalog;
}) {
  const { t } = useTranslation("factory");
  const waitAt = waitRow(run.steps, waitKey, why);
  // Shipping begins on the owner's word only: without it the work is not on
  // the merge that comes next, nor on a deploy whose release CI still cuts.
  const at = run.steps.find((s) => s.key === here);
  const liveKey =
    working &&
    at &&
    !(
      at.step.state === "pending" &&
      isGoStep(at.step.id) &&
      !(course && covered(course, at.step))
    )
      ? at.key
      : undefined;
  // No station pulses: the work is not on the step it stands at, and the
  // orchestrator's word stays at the last one the run came to. A card stands
  // where the run stands: it can come before the word that the run waits.
  const between =
    working &&
    liveKey === undefined &&
    !run.steps.some((s) => stepClass(s) === "run");
  const wordNow = wordKey(
    run.steps,
    between && at && !hold ? undefined : here,
    waitAt,
  );
  const [held, setHeld] = useState({ at: wordNow, hold });
  const stay =
    hold &&
    held.hold &&
    held.at !== undefined &&
    run.steps.some((s) => s.key === held.at);
  if (!stay && (held.at !== wordNow || held.hold !== hold))
    setHeld({ at: wordNow, hold });
  const wordAt = stay ? held.at : wordNow;
  // The newest run, never going back: a subagent that ended is gone from its
  // step until the turn's usage is in, a background one for good. Its step
  // must not fold for that, nor the one before open again.
  const runNow = newestRun(run.steps);
  const [lastRun, setLastRun] = useState(runNow);
  // At the same time under another step: a run the course counts by now.
  if (
    runNow.at > lastRun.at ||
    (runNow.at === lastRun.at && runNow.key !== lastRun.key)
  )
    setLastRun(runNow);
  const ownAfter = Math.max(
    run.steps.map(begun).lastIndexOf(true),
    run.steps.findIndex((s) => s.key === wordAt),
  );
  // What it started may work on without it: that is not its own work.
  const own =
    between && why !== "children" && why !== "background"
      ? [
          <OwnRow
            key="own"
            since={ownSince(run.steps, [asked, turnAt])}
            first={ownAfter < 0}
          />,
        ]
      : [];

  return (
    <div className="run-card">
      <h2 className="sr-only">{t("run")}</h2>
      <ol className="tline">
        {ownAfter < 0 && own}
        {/* One flat list: a row nested with the orchestrator's would mount
            anew and forget the owner's fold. */}
        {run.steps.flatMap((st, i) => {
          const row = st.decision ? (
            <DecisionRow
              key={st.key}
              st={st}
              decision={st.decision}
              waits={st.key === waitAt}
              word={st.key === wordAt ? word : undefined}
            />
          ) : (
            <StepRow
              key={st.key}
              course={course}
              st={st}
              waitKey={waitAt}
              asked={
                waitAt !== undefined && st.key === waitKey && st.key !== waitAt
              }
              live={st.key === liveKey}
              newest={
                st.key === lastRun.key ||
                (lastIn(st) > -Infinity && lastIn(st) >= lastRun.at)
              }
              word={st.key === wordAt ? word : undefined}
              catalog={catalog}
            />
          );
          return i === ownAfter ? [row, ...own] : [row];
        })}
      </ol>
      {wordAt === undefined && word && <div className="word-off">{word}</div>}
    </div>
  );
}
