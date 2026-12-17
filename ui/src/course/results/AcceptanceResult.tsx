import { useTranslation } from "react-i18next";

import type { CourseAcceptance, CourseCriterion } from "../../api/types.gen";
import { Mark, type MarkKind } from "../Dot";

const MARK: Record<CourseCriterion["result"], MarkKind> = {
  met: "done",
  not_met: "failed",
  changed: "wait",
  not_checked: "skip",
};

// Spans is a plain line whose `code` shows as code. No Markdown: a line of a
// spec or of the check is not to make links, lists or headings here.
function Spans({ text }: { text: string }) {
  return text
    .split(/`([^`]+)`/)
    .map((s, i) => (i % 2 ? <code key={i}>{s}</code> : s));
}

// Criteria are acceptance criteria as the check left them: the criterion in
// the spec's words, what the check found and where, and its word on it.
export function Criteria({ items }: { items: readonly CourseCriterion[] }) {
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
                {c.evidence && <code>{c.evidence.replace(/`/g, "")}</code>}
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

// AcceptanceResult is what the check of the build against its spec answered:
// every criterion, then what was built that the spec does not ask for.
export function AcceptanceResult({
  acceptance,
}: {
  acceptance: CourseAcceptance;
}) {
  const { t } = useTranslation("course");
  const extras = acceptance.extras ?? [];
  return (
    <>
      <Criteria items={acceptance.criteria} />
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
    </>
  );
}
