import { useId, useState } from "react";
import { useTranslation } from "react-i18next";

import type { PlanItem } from "../../timeline/fold";
import { Markdown } from "../../timeline/Markdown";
import { Mark } from "../Dot";
import { timeOf } from "../model";

const HEADING = /^ {0,3}#{1,6}[ \t]+(.+?)[ \t#]*$/m;

// planDoc splits a plan's Markdown into its title, the first heading, and
// the rest; without a heading the title is empty and the body all of it.
export function planDoc(md: string): { title: string; body: string } {
  const m = HEADING.exec(md);
  if (!m) return { title: "", body: md };
  return {
    title: m[1],
    body: (md.slice(0, m.index) + md.slice(m.index + m[0].length)).trim(),
  };
}

// PlanResult is the plan as a document: its title, its body, and where the
// owner's decision stands (approved at the plan step's stamp). With more
// than one plan proposed in the cycle (plans, in stream order) a tab per
// version over it, the newest chosen until the owner picks another; an
// older one shows as it was, replaced by the newest. The tabs are numbered
// so the newest is the course's version when the host counts them (a plan
// a mock round took back is no version), else from 1 in stream order.
export function PlanResult({
  plans,
  version,
  at,
}: {
  plans: readonly PlanItem[];
  version?: number;
  at?: string;
}) {
  const { t } = useTranslation("course");
  const id = useId();
  // The owner's pick holds while no new version comes.
  const [pick, setPick] = useState<{ n: number; of: number } | null>(null);
  if (plans.length === 0) return null;
  const last = plans.length - 1;
  const sel = pick !== null && pick.of === plans.length ? pick.n : last;
  const first = Math.max(1, (version ?? plans.length) - last);
  const label = (i: number) => first + i;

  const doc = (item: PlanItem, i: number) => {
    const { title, body } = planDoc(item.request.plan);
    const decision = item.resolved?.decision;
    const newest = i === last;
    const status = !newest
      ? t("res.replaced", { n: label(last) })
      : item.open
        ? t("res.awaiting")
        : decision === "approved"
          ? t("res.approved", { at: timeOf(at) }).trim()
          : decision === "rejected"
            ? t("res.rejected")
            : t("res.expired");
    const tone = !newest
      ? " dim"
      : item.open
        ? " sun"
        : decision === "approved"
          ? ""
          : " muted";
    return (
      <div className="rs-card rs-doc">
        <div className="rs-doc-h">
          <h4>{title || t("res.planTitle")}</h4>
          <span className={"rs-st" + tone}>{status}</span>
        </div>
        {body !== "" && (
          <div className="answer plan-body rs-doc-b">
            <Markdown text={body} />
          </div>
        )}
      </div>
    );
  };

  if (plans.length === 1) return doc(plans[0], 0);
  const newest = plans[last];
  return (
    <>
      <div className="rs-tabs" role="tablist" aria-label={t("res.versions")}>
        {plans.map((p, i) => (
          <button
            key={p.key}
            type="button"
            role="tab"
            id={`${id}-t${i}`}
            aria-selected={i === sel}
            aria-controls={`${id}-p`}
            onClick={() => setPick({ n: i, of: plans.length })}
          >
            <Mark
              kind={i === last && newest.open ? "wait" : "done"}
              size={12}
            />
            {t("res.version", { n: label(i) })}
          </button>
        ))}
      </div>
      <div role="tabpanel" id={`${id}-p`} aria-labelledby={`${id}-t${sel}`}>
        {doc(plans[sel], sel)}
      </div>
    </>
  );
}
