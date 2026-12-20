import { useTranslation } from "react-i18next";

import type { AgentCatalog, CourseObjection } from "../api/types.gen";
import { modelLabel } from "../composer/catalog";
import { Spans } from "../course/results/Spans";
import { formatNumber } from "../i18n/format";
import { SessionLink } from "../timeline/SessionLink";
import type { CheckView, Reader } from "./model";

// PlanCheck is the side card of the plan check: each reviewer with its
// objections, a click on one says why and what to change.
export function PlanCheck({
  check,
  catalog,
}: {
  check: CheckView;
  catalog?: AgentCatalog;
}) {
  const { t } = useTranslation("spec");
  const said = ({ reading, answer }: Reader) =>
    reading
      ? t("reading")
      : !answer
        ? t("noAnswer")
        : answer.count === 0
          ? t("noObjections")
          : t("objections", { count: answer.count });
  const foot = check.unread
    ? t("unread")
    : check.read !== undefined
      ? t(check.stale ? "readStale" : "read", { n: formatNumber(check.read) })
      : undefined;
  return (
    <div className="box-card">
      <div className="box-h">
        <span>{t("check")}</span>
      </div>
      {check.readers.map((r) => (
        <div key={r.id} className="rv">
          <div className="rv-h">
            <SessionLink id={r.id} listedOnly>
              {r.session
                ? modelLabel(catalog, r.session.provider, r.session.model)
                : t("reviewer")}
            </SessionLink>
            <span>{said(r)}</span>
          </div>
          <Objections list={r.answer?.objections ?? []} />
        </div>
      ))}
      {check.unnamed.length > 0 && (
        <div className="rv">
          <Objections list={check.unnamed} />
        </div>
      )}
      {foot && <div className="rv rv-foot">{foot}</div>}
    </div>
  );
}

function Objections({ list }: { list: readonly CourseObjection[] }) {
  const { t } = useTranslation("spec");
  return list.map((o, i) => {
    const head = (
      <>
        <b>{formatNumber(i + 1)}</b>
        <span>
          <Spans text={o.claim} />
        </span>
      </>
    );
    if (!o.why && !o.change)
      return (
        <p key={i} className="rv-claim">
          {head}
        </p>
      );
    return (
      <details key={i}>
        <summary className="rv-claim">{head}</summary>
        <dl>
          {o.why && (
            <>
              <dt>{t("why")}</dt>
              <dd>
                <Spans text={o.why} />
              </dd>
            </>
          )}
          {o.change && (
            <>
              <dt>{t("change")}</dt>
              <dd>
                <Spans text={o.change} />
              </dd>
            </>
          )}
        </dl>
      </details>
    );
  });
}
