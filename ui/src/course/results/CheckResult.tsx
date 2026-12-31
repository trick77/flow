import { Fragment, useId, useState } from "react";
import { useTranslation } from "react-i18next";

import type { CourseCheckAnswer, CourseObjection } from "../../api/types.gen";
import { modelLabel, useLoadedCatalog } from "../../composer/catalog";
import { formatNumber } from "../../i18n/format";
import { Mark } from "../Dot";
import type { CheckSaid } from "./data";
import { useNewestInView } from "./ReviewResult";

const EMPTY = {
  clean: "res.noObjections",
  silent: "res.noAnswer",
  partly: "res.partAnswer",
  unknown: "res.noneRecorded",
} as const;

// VerdictMark is what the plan writer made of an objection: a check, or a
// quiet cross: a rejected one is no failure. Empty without a verdict.
function VerdictMark({ verdict }: Pick<CourseObjection, "verdict">) {
  const { t } = useTranslation("course");
  if (!verdict) return <span className="rs-vm" />;
  return (
    <span className="rs-vm" role="img" aria-label={t(`res.${verdict}`)}>
      {verdict === "taken" ? (
        <Mark kind="done" size={12} />
      ) : (
        <svg className="rs-x" viewBox="0 0 16 16" aria-hidden="true">
          <circle cx="8" cy="8" r="6.2" />
          <path d="M5.8 5.8l4.4 4.4M10.2 5.8l-4.4 4.4" />
        </svg>
      )}
    </span>
  );
}

// bySession groups objections by the reviewer that raised them, in the order
// the reviewers answered.
function bySession(os: readonly CourseObjection[]) {
  const groups = new Map<string | undefined, CourseObjection[]>();
  for (const o of os)
    groups.set(o.session, [...(groups.get(o.session) ?? []), o]);
  return [...groups];
}

// CheckResult is the plan check's objections, numbered: the claim, then why
// it is wrong and what to change, each when the reviewer gave it. A check
// that read the plan more than once (passes, the current one last; its
// objections name their pass) gets a tab per pass, the newest chosen until
// the owner picks another; a running pass's tab says so, and one that misses
// an answer (said, by pass). Once the plan writer gave its verdicts, a pass
// shows those instead: taken, or rejected and the reason, under each
// reviewer's model (answers) when more than one objected.
export function CheckResult({
  objections,
  passes = 1,
  running = false,
  said = [],
  answers = [],
}: {
  objections: readonly CourseObjection[];
  passes?: number;
  running?: boolean;
  said?: readonly CheckSaid[];
  answers?: readonly CourseCheckAnswer[];
}) {
  const { t } = useTranslation("course");
  const id = useId();
  const catalog = useLoadedCatalog();
  // The owner's pick holds while no new pass begins.
  const [pick, setPick] = useState<{ n: number; of: number } | null>(null);
  // A host before passes names none: one list, the last check's.
  const tabbed = passes > 1 && objections.some((o) => o.pass !== undefined);
  const tabsRef = useNewestInView(tabbed ? passes : 0);

  const modelOf = ({ session, pass = passes }: CourseObjection) => {
    const a = answers.find((x) => x.session === session && x.pass === pass);
    return a?.model && a.provider
      ? modelLabel(catalog, a.provider, a.model)
      : a?.model;
  };

  const rated = (os: readonly CourseObjection[]) => {
    const groups = bySession(os);
    return groups.map(([session, own]) => {
      return (
        <Fragment key={session ?? ""}>
          {groups.length > 1 && (
            <h4 className="rs-by">{modelOf(own[0]) || t("res.reviewer")}</h4>
          )}
          <ol className="rs-list rs-objections rs-rated">
            {own.map((o, i) => (
              <li key={i}>
                <span className="rs-n">{formatNumber(i + 1)}</span>
                <VerdictMark verdict={o.verdict} />
                <span className="rs-what">
                  {o.claim}
                  {o.models !== undefined && o.models > 1 && (
                    <span className="rs-agree">
                      {t("res.models", { count: o.models })}
                    </span>
                  )}
                  {o.verdict === "rejected" && o.reason && (
                    <span className="rs-subl">{o.reason}</span>
                  )}
                </span>
              </li>
            ))}
          </ol>
        </Fragment>
      );
    });
  };

  const list = (os: readonly CourseObjection[], none?: string) =>
    os.length === 0 ? (
      none && <p className="rs-note">{none}</p>
    ) : os.some((o) => o.verdict) ? (
      rated(os)
    ) : (
      <ol className="rs-list rs-objections">
        {os.map((o, i) => (
          <li key={i}>
            <span className="rs-n">{formatNumber(i + 1)}</span>
            <span className="rs-what">
              {o.claim}
              {o.why && (
                <span className="rs-subl">{t("res.why", { text: o.why })}</span>
              )}
              {o.change && (
                <span className="rs-subl">
                  {t("res.change", { text: o.change })}
                </span>
              )}
            </span>
          </li>
        ))}
      </ol>
    );

  if (!tabbed) return objections.length === 0 ? null : list(objections);
  const sel = pick !== null && pick.of === passes ? pick.n : passes;
  const saidOf = (n: number) => said[n - 1] ?? "unknown";
  const nums = Array.from({ length: passes }, (_, i) => i + 1);
  return (
    <>
      <div
        ref={tabsRef}
        className="seg sm rs-passes"
        role="tablist"
        aria-label={t("res.checkPasses")}
      >
        {nums.map((n) => (
          <button
            key={n}
            type="button"
            role="tab"
            id={`${id}-t${n}`}
            aria-selected={n === sel}
            aria-controls={`${id}-p`}
            onClick={() => setPick({ n, of: passes })}
          >
            <Mark
              kind={
                running && n === passes
                  ? "run"
                  : saidOf(n) === "silent" || saidOf(n) === "partly"
                    ? "failed"
                    : "done"
              }
              size={12}
            />
            {t("res.checkPass", { n })}
          </button>
        ))}
      </div>
      <div role="tabpanel" id={`${id}-p`} aria-labelledby={`${id}-t${sel}`}>
        {list(
          objections.filter((o) => o.pass === sel),
          // A pass that still reads has said nothing yet.
          running && sel === passes ? undefined : t(EMPTY[saidOf(sel)]),
        )}
      </div>
    </>
  );
}
