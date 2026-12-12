import { useTranslation } from "react-i18next";

import type { CourseUnit } from "../../api/types.gen";
import { formatNumber } from "../../i18n/format";
import { useFormatDuration } from "../../timeline/time";
import { Mark, type MarkKind } from "../Dot";

const CODE = /^([^\s:]{1,8}):\s+(.+)$/s;

// unitLabel is a unit's code and title: a title "<code>: <rest>" with a code
// of at most 8 characters gives both; any other has no code (the table
// numbers it) and the whole title.
export function unitLabel(title: string | undefined): {
  code?: string;
  title: string;
} {
  const m = CODE.exec(title ?? "");
  return m ? { code: m[1], title: m[2] } : { title: title ?? "" };
}

const MARK: Record<CourseUnit["state"], MarkKind> = {
  done: "done",
  running: "run",
  failed: "failed",
};

// UnitsResult is the units station's table: a row per unit with its code,
// title, files, lines added and time, and a total once one is done. A
// running unit shows no figures; a started session's are not seen here (a
// dash), and the total then says it counts what was seen.
export function UnitsResult({
  units,
  total,
}: {
  units: readonly CourseUnit[];
  // How long the station took once done; the total's time.
  total?: number;
}) {
  const { t } = useTranslation("course");
  const duration = useFormatDuration();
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
              {l.title}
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
