import { type ReactNode } from "react";
import { useTranslation } from "react-i18next";

import type {
  ErrorCode,
  SessionSummary,
  Signal,
  SignalFinding,
} from "../api/types.gen";
import { formatNumber } from "../i18n/format";

// The middot between the parts of a line, an en space on each side: plain
// spaces read cramped.
const ENSP = String.fromCharCode(0x2002);
export function useSeparator(): string {
  const { t } = useTranslation("signals");
  return `${ENSP}${t("separator")}${ENSP}`;
}

// byNewest is the list's order: the newest push first.
export function byNewest(a: Signal, b: Signal): number {
  return Date.parse(b.createdAt) - Date.parse(a.createdAt);
}

// signalAttention is the number on the sidebar's Signals row: the signals
// that count on the owner until they are acknowledged.
export function signalAttention(signals: readonly Signal[]): number {
  return signals.filter((s) => s.attention).length;
}

// knownSignal is the signal a session was started for, while the list holds
// it: a session keeps the id of a signal Flow removed until it is read again.
export function knownSignal(
  signals: readonly Signal[],
  s: Pick<SessionSummary, "signalId">,
): Signal | undefined {
  return s.signalId === undefined
    ? undefined
    : signals.find((x) => x.id === s.signalId);
}

// LoadFailed says that the list of signals could not be loaded, and why,
// with a button that loads it again.
export function LoadFailed({
  error,
  onRetry,
}: {
  error: ErrorCode;
  onRetry: () => void;
}) {
  const { t } = useTranslation("signals");
  return (
    <p className="page-error" role="alert">
      {t("loadFailed")} {t(error, { ns: "errors" })}{" "}
      <button type="button" className="btn sm" onClick={onRetry}>
        {t("retry")}
      </button>
    </p>
  );
}

export type FoldedFinding = Omit<
  SignalFinding,
  "image" | "productId" | "running"
> & {
  key: string;
  affected: { image: string; productId: string; running: string }[];
};

// foldFindings folds the findings fixed the same way into one row: one
// vulnerability, package and fix, with the images it runs on.
export function foldFindings(
  findings: readonly SignalFinding[],
): FoldedFinding[] {
  const rows = new Map<string, FoldedFinding>();
  for (const f of findings) {
    const key = JSON.stringify([
      f.vulnId,
      f.ecosystem,
      f.package,
      f.version,
      f.fixedIn,
    ]);
    const { image, productId, running, ...rest } = f;
    let row = rows.get(key);
    if (!row) {
      row = { ...rest, triggers: [...f.triggers], key, affected: [] };
      rows.set(key, row);
    }
    if (f.level === "now") row.level = "now";
    for (const g of f.triggers) {
      if (!row.triggers.includes(g)) row.triggers.push(g);
    }
    const a = { image, productId, running };
    if (
      !row.affected.some(
        (x) =>
          x.image === a.image &&
          x.productId === a.productId &&
          x.running === a.running,
      )
    ) {
      row.affected.push(a);
    }
  }
  return [...rows.values()];
}

// leadFinding is the finding a row shows: the one due first, else the first.
export function leadFinding<T extends { level: string }>(
  findings: readonly T[],
): T | undefined {
  return findings.find((f) => f.level === "now") ?? findings[0];
}

// findingLine is one finding as a plain line: the vulnerability, the
// package and the version it moves, and the version that fixes it.
export function findingLine(f: SignalFinding): string {
  return `${f.vulnId} ${f.package} ${f.version} → ${f.fixedIn}`;
}

// LevelChip is a finding's level: now (due at once) or soon.
export function LevelChip({ level }: { level: string }) {
  const { t } = useTranslation("signals");
  const soon = level === "soon";
  return (
    <span className={`lvl ${soon ? "soon" : "now"}`}>
      {soon ? t("levelSoon") : level === "now" ? t("levelNow") : level}
    </span>
  );
}

// FindingShort is a signal's folded findings in one line: the lead row's
// level, its id and the package it moves, the images it affects beside it,
// then how many more rows there are.
export function FindingShort({
  findings,
}: {
  findings: readonly SignalFinding[];
}) {
  const { t } = useTranslation("signals");
  const sep = useSeparator();
  const folded = foldFindings(findings);
  const lead = leadFinding(folded);
  if (!lead) return null;
  const more = folded.length - 1;
  return (
    <span className="sig-find">
      <LevelChip level={lead.level} />
      <span className="txt">
        {lead.vulnId}
        {sep}
        {lead.package} {lead.version} → {lead.fixedIn}
      </span>
      {lead.affected.length > 1 && (
        <span className="imgs">
          {t("separator")}
          {ENSP}
          {t("images", {
            count: lead.affected.length,
            n: formatNumber(lead.affected.length),
          })}
        </span>
      )}
      {more > 0 && (
        <span className="more">
          <span aria-hidden="true">{t("more", { n: formatNumber(more) })}</span>
          <span className="sr">
            {t("findingsCount", {
              count: folded.length,
              n: formatNumber(folded.length),
            })}
          </span>
        </span>
      )}
    </span>
  );
}

// The five steps of a run, in the order they happen; the fifth is the result
// the agent reported at the end.
export const stepKeys = [
  "stepPlan",
  "stepBuild",
  "stepGate",
  "stepDeploy",
  "stepResult",
] as const;

type StepState = "done" | "skip" | "current" | "wait" | "fail" | "todo";

const tickClass: Record<StepState, string> = {
  done: "d",
  skip: "s",
  current: "c",
  wait: "w",
  fail: "x",
  todo: "",
};

// stepStates is what Flow saw of the run, one state per step. A step's time
// makes it done; a later time makes an empty step before it skipped. The
// first step without a time is the one the run is at: while it runs the
// current one (wider, waiting for the owner when its session waits), once it
// ended where it stopped (red on a failure, waiting while the owner is to
// release and deploy, skipped when there was nothing to do).
export function stepStates(s: Signal): StepState[] {
  const times = [
    s.progress.planCheckAt,
    s.progress.buildingAt,
    s.progress.gateAt,
    s.progress.deployedAt,
  ];
  const over = s.status !== "pending" && s.status !== "running";
  const failed = s.status === "failed" || s.status === "unreported";
  const states: StepState[] = times.map((at, i) =>
    at !== undefined
      ? "done"
      : times.slice(i + 1).some((x) => x !== undefined)
        ? "skip"
        : "todo",
  );
  const at = states.indexOf("todo");
  if (at >= 0) {
    states[at] = failed
      ? "fail"
      : s.status === "nothing"
        ? "skip"
        : s.status === "changed"
          ? at === 3
            ? "wait"
            : "skip"
          : s.waiting
            ? "wait"
            : "current";
    if (over) {
      for (let i = at + 1; i < states.length; i++) {
        states[i] = failed ? "todo" : "skip";
      }
    }
  }
  states.push(resultState(s, states, failed));
  return states;
}

// The fifth step is the result: the outcome the run ended with.
function resultState(
  s: Signal,
  states: StepState[],
  failed: boolean,
): StepState {
  if (failed)
    return states.some((x) => x === "fail" || x === "todo") ? "todo" : "fail";
  return s.status === "changed" || s.status === "nothing" ? "done" : "todo";
}

// activeStep is the step a run is at: the first one not done, else its
// result.
function activeStep(states: StepState[]): number {
  const at = states.findIndex(
    (x) => x === "fail" || x === "wait" || x === "current",
  );
  return at >= 0 ? at : states.length - 1;
}

// StepStrip is a run's five steps as ticks: the one it is at wider (red when
// it stopped there, gold while the owner is asked), the ones it skipped
// dashed. Under them the step it is at and its number.
export function StepStrip({ signal: s }: { signal: Signal }) {
  const { t } = useTranslation("signals");
  if (s.status === "unmatched") {
    return (
      <div className="steps">
        <div className="step-txt">
          <span className="sig-dim">{t("notStarted")}</span>
        </div>
      </div>
    );
  }
  const states = stepStates(s);
  const at = activeStep(states);
  return (
    <div className="steps">
      <div className="ticks" aria-hidden="true">
        {states.map((st, i) => (
          <i key={i} className={tickClass[st] || undefined} />
        ))}
      </div>
      <div className="step-txt">
        <b className={states[at] === "fail" ? "bad" : undefined}>
          {t(stepKeys[at])}
        </b>
        <span>
          {t("stepCount", {
            n: formatNumber(at + 1),
            total: formatNumber(states.length),
          })}
        </span>
      </div>
    </div>
  );
}

export type PillTone = "ok" | "err" | "sun" | "mute" | "cold" | "run";

const toneClass: Record<PillTone, string> = {
  ok: "pill-ok",
  err: "pill-err",
  sun: "pill-sun",
  mute: "pill-mute",
  cold: "pill-cold",
  run: "pill-run",
};

// Pill is a signal's state in a word.
export function Pill({
  tone,
  children,
}: {
  tone: PillTone;
  children: ReactNode;
}) {
  return (
    <span className={`label-pill sig-pill ${toneClass[tone]}`}>{children}</span>
  );
}

// SignalPill is what a signal ended as, or the step its run is at while it
// runs.
export function SignalPill({ signal: s }: { signal: Signal }) {
  const { t } = useTranslation("signals");
  switch (s.status) {
    case "pending":
      return <Pill tone="cold">{t("statusQueued")}</Pill>;
    case "running":
      return <Pill tone="run">{t(stepKeys[activeStep(stepStates(s))])}</Pill>;
    case "changed":
      return (
        <Pill tone="ok">
          {t(s.progress.deployedAt ? "statusFixed" : "statusAwaiting")}
        </Pill>
      );
    case "nothing":
      return <Pill tone="mute">{t("statusNothing")}</Pill>;
    case "failed":
    case "unreported":
      return <Pill tone="err">{t("statusFailed")}</Pill>;
    default:
      return <Pill tone="sun">{t("statusNoProject")}</Pill>;
  }
}
