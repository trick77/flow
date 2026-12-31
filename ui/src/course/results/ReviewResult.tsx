import { useId, useLayoutEffect, useRef, useState } from "react";
import { useTranslation } from "react-i18next";

import type { CoursePass } from "../../api/types.gen";
import { formatClock, formatNumber } from "../../i18n/format";
import { Mark } from "../Dot";
import { timeOf } from "../model";

// useNewestInView is the ref of a switch of passes: too wide for its place, it
// shows its newest pass, the one chosen, also when that begins while the result
// is open. tabs: how many the switch has, 0 while there is none.
export function useNewestInView(tabs: number) {
  const ref = useRef<HTMLDivElement>(null);
  useLayoutEffect(() => {
    const el = ref.current;
    if (el && tabs > 0) el.scrollLeft = el.scrollWidth;
  }, [tabs]);
  return ref;
}

// ReviewResult is the code review's result: a tab per pass when it ran more
// than once (the newest chosen until the owner picks another), under it the
// pass's findings, the line of a pass that found none, or the line of the
// pass that runs. A pass whose output was cut says its list may miss some.
export function ReviewResult({
  passes,
  level,
}: {
  passes: readonly CoursePass[];
  // The step's level, for a pass that names none.
  level?: string;
}) {
  const { t } = useTranslation("course");
  const id = useId();
  // The owner's pick holds while no new pass begins.
  const [pick, setPick] = useState<{ n: number; of: number } | null>(null);
  const tabsRef = useNewestInView(passes.length);
  if (passes.length === 0) return null;
  const sel =
    pick !== null && pick.of === passes.length ? pick.n : passes.length - 1;

  const label = (p: CoursePass, n: number) =>
    p.end === undefined
      ? t("res.passRunning", { n })
      : p.cut
        ? t("res.passCut", { n })
        : p.count
          ? t("res.passCount", { n, found: formatNumber(p.count) })
          : t("res.passClean", { n });

  const body = (p: CoursePass) => {
    const lvl = p.level ?? level;
    if (p.end === undefined)
      return (
        <div className="rs-line">
          <Mark kind="run" size={12} />
          <span className="rs-txt rs-muted">
            {lvl ? t("res.reading", { level: lvl }) : t("res.readingPlain")}
          </span>
          <span className="rs-tail">
            {t("res.since", { at: timeOf(p.at) })}
          </span>
        </div>
      );
    const findings = p.findings ?? [];
    const count = p.count ?? findings.length;
    if (findings.length === 0 && count === 0 && !p.cut) {
      const ms = Date.parse(p.end) - Date.parse(p.at);
      return (
        <div className="rs-line">
          <Mark kind="done" size={12} />
          <span className="rs-txt">
            <b>{t("res.noFindings")}</b>{" "}
            {lvl
              ? t("res.noFindingsAt", { level: lvl })
              : t("res.noFindingsPlain")}
          </span>
          <span className="rs-tail">
            {Number.isNaN(ms) ? "" : formatClock(ms) + t("res.sep")}
            {timeOf(p.end)}
          </span>
        </div>
      );
    }
    const more = count - findings.length;
    return (
      <>
        {findings.length > 0 ? (
          <ul className="rs-list">
            {findings.map((f, i) => (
              <li key={i}>
                <Mark kind="finding" size={12} />
                <span className="rs-what">
                  {f.file && (
                    <code>
                      {f.file}
                      {f.line !== undefined && `:${f.line}`}
                    </code>
                  )}
                  {f.summary}
                </span>
              </li>
            ))}
          </ul>
        ) : (
          count > 0 && (
            <p className="rs-note">{t("res.findingsNoList", { count })}</p>
          )
        )}
        {findings.length > 0 && more > 0 && (
          <p className="rs-note">{t("res.more", { count: more })}</p>
        )}
        {p.cut && <p className="rs-note">{t("res.cut")}</p>}
      </>
    );
  };

  if (passes.length === 1) return body(passes[0]);
  return (
    <>
      <div
        ref={tabsRef}
        className="seg sm rs-passes"
        role="tablist"
        aria-label={t("res.passes")}
      >
        {passes.map((p, i) => (
          <button
            key={i}
            type="button"
            role="tab"
            id={`${id}-t${i}`}
            aria-selected={i === sel}
            aria-controls={`${id}-p`}
            onClick={() => setPick({ n: i, of: passes.length })}
          >
            <Mark kind={p.end === undefined ? "run" : "done"} size={12} />
            {label(p, i + 1)}
          </button>
        ))}
      </div>
      <div role="tabpanel" id={`${id}-p`} aria-labelledby={`${id}-t${sel}`}>
        {body(passes[sel])}
      </div>
    </>
  );
}
