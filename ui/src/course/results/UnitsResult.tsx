import { useContext } from "react";
import { useTranslation } from "react-i18next";

import type { CourseUnit } from "../../api/types.gen";
import { formatNumber } from "../../i18n/format";
import { OpenUnit } from "../../timeline/reveal";
import { MainSession, OpenSession } from "../../timeline/SessionLink";
import { useFormatDuration } from "../../timeline/time";
import { Mark, type MarkKind } from "../Dot";
import { unitLabel } from "../model";

export { unitLabel };

const MARK: Record<CourseUnit["state"], MarkKind> = {
  done: "done",
  running: "run",
  failed: "failed",
};

// UnitsResult is the units step's table: a row per unit with its code,
// title, files, lines added and time, and a total once one is done. A
// running unit shows no figures; a started session's are not seen here (a
// dash), and the total then says it counts what was seen.
// A unit's title opens it as its line in the sidebar does: one run as a
// subagent shows its call in the build (sessionId's stream), one run as a
// session opens that session, whatever page the table stands on.
export function UnitsResult({
  units,
  total,
  sessionId,
}: {
  units: readonly CourseUnit[];
  // How long the step took once done; the total's time.
  total?: number;
  // The build whose course the table shows.
  sessionId?: string;
}) {
  const { t } = useTranslation("course");
  const duration = useFormatDuration();
  const openUnit = useContext(OpenUnit);
  const openSession = useContext(OpenSession);
  const mainOf = useContext(MainSession);
  // A unit session no longer listed opens nothing: an unlisted id would
  // fall to the app's own pick (as SessionLink's listedOnly).
  const listed = (id: string) => mainOf === null || mainOf(id) !== undefined;
  const opener = (u: CourseUnit) =>
    u.session
      ? openSession && listed(u.id) && (() => openSession(u.id))
      : openUnit && sessionId && (() => openUnit(sessionId, u.id));
  if (units.length === 0) return null;
  const done = units.filter((u) => u.state === "done");
  const seen = done.filter((u) => !u.session);
  const blind = units.some((u) => u.session);
  const files = seen.reduce((n, u) => n + (u.files ?? 0), 0);
  const added = seen.reduce((n, u) => n + (u.added ?? 0), 0);
  const all = done.length === units.length;
  const dash = <span title={t("res.notSeen")}>–</span>;
  return (
    <div className="rs-units" role="table">
      <div className="rs-th" role="row">
        <span role="columnheader" />
        <span role="columnheader">{t("res.colUnit")}</span>
        <span role="columnheader">{t("res.colTitle")}</span>
        <span role="columnheader" className="r fc">
          {t("res.colFiles")}
        </span>
        <span role="columnheader" className="r">
          {t("res.colLines")}
        </span>
        <span role="columnheader" className="r">
          {t("res.colTime")}
        </span>
      </div>
      {units.map((u, i) => {
        const l = unitLabel(u.title);
        const figures = u.state !== "running";
        const open = opener(u);
        return (
          <div
            key={u.id}
            role="row"
            className={u.state === "running" ? "rs-runr" : u.state}
          >
            <span role="cell" className="mkc">
              <Mark kind={MARK[u.state]} size={12} />
            </span>
            <span role="cell" className="cd">
              {l.code ?? t("res.unit", { n: i + 1 })}
            </span>
            <span role="cell" title={l.title}>
              {open ? (
                <button type="button" className="rs-unit" onClick={open}>
                  {l.title || (l.code ?? t("res.unit", { n: i + 1 }))}
                </button>
              ) : (
                l.title
              )}
            </span>
            <span role="cell" className="r fc">
              {figures && (u.session ? dash : formatNumber(u.files ?? 0))}
            </span>
            <span role="cell" className="r add">
              {figures && (u.session ? dash : `+${formatNumber(u.added ?? 0)}`)}
            </span>
            <span role="cell" className="r dur">
              {figures && u.ms !== undefined ? duration(u.ms) : ""}
            </span>
          </div>
        );
      })}
      {done.length > 0 && (
        <div className="rs-tot" role="row">
          <span role="cell" />
          <span role="cell" />
          <span role="cell">
            {all
              ? t("res.unitsAll", { count: units.length })
              : t("res.unitsOf", { done: done.length, total: units.length })}
            {blind && (
              <span className="rs-seen">
                {t("res.sep")}
                {t("res.seen")}
              </span>
            )}
          </span>
          <span role="cell" className="r fc">
            {formatNumber(files)}
          </span>
          <span role="cell" className="r add">
            +{formatNumber(added)}
          </span>
          <span role="cell" className="r">
            {all && total !== undefined ? duration(total) : ""}
          </span>
        </div>
      )}
    </div>
  );
}
