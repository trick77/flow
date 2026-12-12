import { useTranslation } from "react-i18next";

import type { PlanItem } from "../../timeline/fold";
import { Markdown } from "../../timeline/Markdown";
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
// owner's decision stands (approved at the plan step's stamp).
export function PlanResult({ item, at }: { item: PlanItem; at?: string }) {
  const { t } = useTranslation("course");
  const { title, body } = planDoc(item.request.plan);
  const decision = item.resolved?.decision;
  const status = item.open
    ? t("res.awaiting")
    : decision === "approved"
      ? t("res.approved", { at: timeOf(at) }).trim()
      : decision === "rejected"
        ? t("res.rejected")
        : t("res.expired");
  return (
    <div className="rs-card rs-doc">
      <div className="rs-doc-h">
        <h4>{title || t("res.planTitle")}</h4>
        <span
          className={
            "rs-st" +
            (item.open ? " sun" : decision === "approved" ? "" : " muted")
          }
        >
          {status}
        </span>
      </div>
      {body !== "" && (
        <div className="answer plan-body rs-doc-b">
          <Markdown text={body} />
        </div>
      )}
    </div>
  );
}
