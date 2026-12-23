import { useId, useState } from "react";
import { useTranslation } from "react-i18next";

import type { CourseObjection } from "../../api/types.gen";
import { formatNumber } from "../../i18n/format";
import { Mark } from "../Dot";
import type { CheckSaid } from "./data";

const EMPTY = {
  clean: "res.noObjections",
  silent: "res.noAnswer",
  partly: "res.partAnswer",
  unknown: "res.noneRecorded",
} as const;

// CheckResult is the plan check's objections, numbered: the claim, then why
// it is wrong and what to change, each when the reviewer gave it. A check
// that read the plan more than once (passes, the current one last; its
// objections name their pass) gets a tab per pass, the newest chosen until
// the owner picks another; a running pass's tab says so, and one that misses
// an answer (said, by pass).
export function CheckResult({
  objections,
  passes = 1,
  running = false,
  said = [],
}: {
  objections: readonly CourseObjection[];
  passes?: number;
  running?: boolean;
  said?: readonly CheckSaid[];
}) {
  const { t } = useTranslation("course");
  const id = useId();
  // The owner's pick holds while no new pass begins.
  const [pick, setPick] = useState<{ n: number; of: number } | null>(null);
  // A host before passes names none: one list, the last check's.
  const tabbed = passes > 1 && objections.some((o) => o.pass !== undefined);

  const list = (os: readonly CourseObjection[], none?: string) =>
    os.length === 0 ? (
      none && <p className="rs-note">{none}</p>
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
      <div className="rs-tabs" role="tablist" aria-label={t("res.checkPasses")}>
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
