import { useTranslation } from "react-i18next";

import type {
  CourseAcceptance,
  CourseCriterion,
  CourseDefect,
} from "../../api/types.gen";
import { previewsOn, usePreviewSession } from "../../preview/PreviewContext";
import { useOpenPreview } from "../../preview/useOpenPreview";
import { Mark, type MarkKind } from "../Dot";
import { Spans } from "./Spans";

const MARK: Record<CourseCriterion["result"], MarkKind> = {
  met: "done",
  not_met: "failed",
  changed: "wait",
  not_checked: "skip",
};

// Proof is where the check saw it: a screenshot opens in the session's files
// preview, anything else is named; so is a screenshot while previews are off.
function Proof({
  sessionId,
  where,
  to,
}: {
  sessionId: string;
  where: string;
  to?: string;
}) {
  const { t } = useTranslation("course");
  const { open } = useOpenPreview(sessionId);
  const previews = usePreviewSession();
  if (to === undefined || !previewsOn(previews))
    return <code>{where.replace(/`/g, "")}</code>;
  return (
    <button type="button" className="rs-link" onClick={() => void open(0, to)}>
      {t("acc.screenshot")}
    </button>
  );
}

// Criteria are acceptance criteria as the check left them: the criterion in
// the spec's words, what the check found and where, and its word on it.
export function Criteria({
  sessionId,
  items,
}: {
  sessionId: string;
  items: readonly CourseCriterion[];
}) {
  const { t } = useTranslation("course");
  return (
    <ul className="rs-list rs-criteria">
      {items.map((c) => (
        <li key={c.id}>
          <Mark kind={MARK[c.result]} size={12} />
          <span className="rs-what">
            <b>{c.id}</b> <Spans text={c.text} />
            {(c.note || c.evidence) && (
              <span className="rs-subl">
                {c.note && <Spans text={c.note} />}
                {c.note && c.evidence && t("res.sep")}
                {c.evidence && (
                  <Proof sessionId={sessionId} where={c.evidence} to={c.to} />
                )}
              </span>
            )}
          </span>
          <span className={`rs-tail acc-${c.result}`}>
            {t(`acc.${c.result}`)}
          </span>
        </li>
      ))}
    </ul>
  );
}

// Defects are what the check saw broken in the running UI and no criterion
// names. Told only: nothing is sent back for them by itself.
export function Defects({
  sessionId,
  items,
}: {
  sessionId: string;
  items: readonly CourseDefect[];
}) {
  const { t } = useTranslation("course");
  if (items.length === 0) return null;
  return (
    <>
      <p className="rs-note">{t("acc.defects")}</p>
      <ul className="rs-list">
        {items.map((d, i) => (
          <li key={i}>
            <Mark kind="finding" size={12} />
            <span className="rs-what">
              <Spans text={d.what} />
              {d.where && (
                <span className="rs-subl">
                  <Proof sessionId={sessionId} where={d.where} to={d.to} />
                </span>
              )}
            </span>
          </li>
        ))}
      </ul>
    </>
  );
}

// AcceptanceResult is what the check of the build against its spec answered:
// every criterion, then what was built that the spec does not ask for, then
// the defects it saw.
export function AcceptanceResult({
  sessionId,
  acceptance,
}: {
  sessionId: string;
  acceptance: CourseAcceptance;
}) {
  const { t } = useTranslation("course");
  const extras = acceptance.extras ?? [];
  return (
    <>
      <Criteria sessionId={sessionId} items={acceptance.criteria} />
      {extras.length > 0 && (
        <>
          <p className="rs-note">{t("acc.extras")}</p>
          <ul className="rs-list">
            {extras.map((x, i) => (
              <li key={i}>
                <Mark kind="finding" size={12} />
                <span className="rs-what">
                  <Spans text={x.what} />
                  {x.where && (
                    <span className="rs-subl">
                      <code>{x.where}</code>
                    </span>
                  )}
                </span>
              </li>
            ))}
          </ul>
        </>
      )}
      <Defects sessionId={sessionId} items={acceptance.defects ?? []} />
    </>
  );
}
