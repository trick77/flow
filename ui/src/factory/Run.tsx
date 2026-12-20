import { useContext, useState } from "react";
import { useTranslation } from "react-i18next";

import type {
  AgentCatalog,
  Course,
  CourseStepId,
  Provider,
} from "../api/types.gen";
import { modelLabel } from "../composer/catalog";
import { summary, timeOf, unitLabel } from "../course/model";
import { useStepName } from "../course/Marks";
import {
  calendarDay,
  formatCompact,
  formatDateTime,
  formatDayShort,
  formatDuration,
  formatNumber,
  formatTime,
  formatUsd,
  isToday,
} from "../i18n/format";
import { Icon } from "../shell/Icon";
import { MainSession, OpenSession, SessionLink } from "../timeline/SessionLink";
import type { Money, PassLine, RunLine, RunModel, StepLine } from "./model";

export function moneyText(money: Money | undefined): string {
  if (!money) return "–";
  const mark = money.atLeast ? "≥" : money.atMost ? "≤" : "";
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
  return p ? modelLabel(catalog, p.provider, model) : model;
}

function stepClass(state: StepLine["step"]["state"]): string {
  if (state === "done") return "ok";
  if (state === "running" || state === "ci") return "run";
  if (state === "failed" || state === "refused" || state === "missing")
    return "fail";
  return "skip";
}

function Sep() {
  return <span className="fsep">·</span>;
}

// StepTime is a step's start in the narrow time column: the time of day, under
// its day when that is not today (both on one line do not fit), the whole date
// on hover.
function StepTime({ at }: { at: string | undefined }) {
  if (!at) return <span className="tl-time">–</span>;
  const d = new Date(at);
  return (
    <span className="tl-time" title={formatDateTime(d)}>
      {!isToday(d) && (
        <span className="tl-day">{formatDayShort(calendarDay(d))}</span>
      )}
      {formatTime(d)}
    </span>
  );
}

function PassRow({ stepId, pass }: { stepId: CourseStepId; pass: PassLine }) {
  const { t } = useTranslation("course");
  const label =
    stepId === "plan" && pass.version !== undefined
      ? t("st.version", { n: formatNumber(pass.version) })
      : t("res.checkPass", { n: formatNumber(pass.n) });

  let found: string | undefined;
  if (pass.objections !== undefined) {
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
  return (
    <li className="kid pass">
      <div className="tl-line">
        <div className="tl-step">
          <span className="kid-id">{label}</span>
          {found !== undefined && <span>{found}</span>}
          <div className="s">
            {time && <span>{time}</span>}
            {pass.read !== undefined && (
              <>
                {time && <Sep />}
                <span>{t("sm.read", { v: formatNumber(pass.read) })}</span>
              </>
            )}
            {pass.level !== undefined && (
              <>
                {(time || pass.read !== undefined) && <Sep />}
                <span>{pass.level}</span>
              </>
            )}
            {pass.ms !== undefined && (
              <>
                {(time ||
                  pass.read !== undefined ||
                  pass.level !== undefined) && <Sep />}
                <span>{formatDuration(pass.ms)}</span>
              </>
            )}
          </div>
        </div>
      </div>
    </li>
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
  const open = useContext(OpenSession);
  const label = unitLabel(run.title);
  const title = label.title || t("unnamedRun");
  const model = modelName(catalog, run.model);

  let amount: string;
  if (run.cost) amount = moneyText(run.cost);
  else if (run.tokens !== undefined)
    amount = t("tokens", { n: formatCompact(run.tokens) });
  else amount = "–";

  const startMs = Date.parse(run.at);
  const endAt =
    run.ms !== undefined && !Number.isNaN(startMs)
      ? new Date(startMs + run.ms).toISOString()
      : undefined;
  const state =
    run.state === "running" ? (
      <span className="doing">
        <i className="fdot run" aria-hidden="true" />
        {run.doing ?? (run.waiting ? t("waitingOnYou") : t("running"))}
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
          {label.code && <span className="kid-id">{label.code}</span>}
          {title}
          <div className="s">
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
            {run.ms !== undefined && (
              <>
                <Sep />
                <span>{formatDuration(run.ms)}</span>
              </>
            )}
            {run.sessionId && (
              <>
                <Sep />
                <button
                  type="button"
                  className="flnk"
                  onClick={() => open?.(run.sessionId!)}
                >
                  {t("open")}
                </button>
              </>
            )}
          </div>
        </div>
        <span className="tl-plain">
          {[model, amount].filter(Boolean).join(" · ")}
        </span>
      </div>
    </li>
  );
}

function StepRow({
  course,
  st,
  waitKey,
  catalog,
}: {
  course: Course | undefined;
  st: StepLine;
  waitKey: string | undefined;
  catalog: AgentCatalog | undefined;
}) {
  const { t } = useTranslation("course");
  const name = useStepName();
  const running = st.step.state === "running" || st.step.state === "ci";
  const [open, setOpen] = useState(running);
  const [wasRunning, setWasRunning] = useState(running);
  if (running !== wasRunning) {
    setWasRunning(running);
    if (running) setOpen(true);
  }

  const fact = summary(t, st.step, {
    course,
    wait: st.key === waitKey && "bare",
  });
  const duration = st.ms !== undefined ? formatDuration(st.ms) : undefined;
  // "not yet" is the empty dot's to say (owner decision), in words only to a
  // screen reader.
  const notYet = fact === t("state.pending");
  const meta = [notYet ? undefined : fact, duration]
    .filter(Boolean)
    .join(" · ");
  const expandable = st.passes.length > 0 || st.runs.length > 0;
  const model = modelName(catalog, st.model, st.step.provider);
  // The spec session's link, only while the session is there to open.
  const mainOf = useContext(MainSession);
  const spec =
    st.step.spec &&
    (mainOf === null || mainOf(st.step.spec.sessionId) !== undefined)
      ? st.step.spec
      : undefined;

  const line = (
    <>
      <div className="tl-step">
        {name(st.step.id, st.step.repo)}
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
        {expandable && <Icon name="chevRight" className="fchev" />}
        {notYet && <span className="sr-only">{fact}</span>}
        {(meta || spec) && (
          <div className="s">
            {meta}
            {meta && spec && <Sep />}
            {spec && (
              <SessionLink id={spec.sessionId} className="flnk">
                {t("open", { ns: "factory" })}
              </SessionLink>
            )}
          </div>
        )}
      </div>
      <span className="tl-plain">
        {[model, moneyText(st.cost)].filter(Boolean).join(" · ")}
      </span>
    </>
  );

  return (
    <li className={`tl-row ${stepClass(st.step.state)}`}>
      <span className="tl-dot" />
      <StepTime at={st.at} />
      <div className="tl-body">
        {expandable ? (
          <details open={open} onToggle={(e) => setOpen(e.currentTarget.open)}>
            <summary className="tl-line">{line}</summary>
            <ul className="subs">
              {st.passes.map((p) => (
                <PassRow key={`p${p.n}`} stepId={st.step.id} pass={p} />
              ))}
              {st.runs.map((r) => (
                <RunRow key={`${r.kind}:${r.id}`} run={r} catalog={catalog} />
              ))}
            </ul>
          </details>
        ) : (
          <div className="tl-line">{line}</div>
        )}
      </div>
    </li>
  );
}

export function Run({
  course,
  run,
  waitKey,
  catalog,
}: {
  course: Course | undefined;
  run: RunModel;
  waitKey?: string;
  catalog?: AgentCatalog;
}) {
  const { t } = useTranslation("factory");
  const { t: tc } = useTranslation("course");
  const orchestrationModel = modelName(catalog, run.orchestrating.model);
  const earlier = run.earlier;
  const earlierLabel = earlier
    ? tc("wo.earlier", { count: earlier.cycles })
    : undefined;

  return (
    <div className="box-card">
      <div className="box-h">
        <span>{t("run")}</span>
      </div>
      <ol className="tline">
        {run.steps.map((st) => (
          <StepRow
            key={st.key}
            course={course}
            st={st}
            waitKey={waitKey}
            catalog={catalog}
          />
        ))}
      </ol>
      <div className="run-foot">
        <div className="sumrow">
          <div className="tl-body">
            <div className="tl-line">
              <div className="tl-step">
                {t("orchestrating")}
                <div className="s">{t("orchestratingHint")}</div>
              </div>
              <span className="tl-plain">
                {[orchestrationModel, moneyText(run.orchestrating.cost)]
                  .filter(Boolean)
                  .join(" · ")}
              </span>
            </div>
          </div>
        </div>
        {earlier && earlierLabel && (
          <details className="earlier">
            <summary className="sumrow">
              <div className="tl-body">
                <div className="tl-line">
                  <div className="tl-step">{earlierLabel}</div>
                  <span className="tl-plain">{moneyText(earlier.cost)}</span>
                </div>
              </div>
            </summary>
          </details>
        )}
        <div className="sumrow total">
          <div className="tl-body">
            <div className="tl-line">
              <div className="tl-step">{t("total")}</div>
              <span className="tl-plain">{moneyText(run.total)}</span>
            </div>
          </div>
        </div>
      </div>
    </div>
  );
}
