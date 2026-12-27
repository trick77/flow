import { useId, useState } from "react";
import { useTranslation } from "react-i18next";

import type { Course } from "../api/types.gen";
import { acceptanceFact, deviations, stepOf } from "./model";
import {
  AcceptanceResult,
  Criteria,
  Defects,
} from "./results/AcceptanceResult";
import type { Say } from "./WaitLine";

// AcceptanceLine is the acceptance check under a merge that waits on the
// owner: how many criteria of the spec are met, the ones that are not open,
// as are the defects it saw, the rest on a click. It holds nothing: Go stays
// as it is. A deviation can be sent back as a fix; a check that is missing or
// from before the last changes can be asked for. Nothing in a course without
// the step.
export function AcceptanceLine({
  sessionId,
  course,
  say,
  off,
}: {
  sessionId: string;
  course: Course;
  say: Say;
  // The line's buttons are off (a message is on its way, the session works).
  off: boolean;
}) {
  const { t } = useTranslation("course");
  const id = useId();
  const [all, setAll] = useState(false);
  const step = stepOf(course, "acceptance");
  if (!step || !["done", "stale", "missing"].includes(step.state)) return null;
  const a = course.acceptance;
  const again = step.state !== "done" || !a;
  const open = a ? deviations(a) : [];
  const fix = open.filter((c) => c.result !== "not_checked").map((c) => c.id);
  const send = (label: string, text: string) => (
    <button
      type="button"
      className="btn"
      disabled={off}
      onClick={() => say.say(text)}
    >
      {label}
    </button>
  );
  return (
    <section className="wl-acc" aria-label={t("step.acceptance")}>
      <div className="wl-acc-h">
        <span className="wl-acc-t">
          <b>{t("step.acceptance")}</b>
          {t("acc.lead")}
          {acceptanceFact(t, step, a) ?? t("sm.acceptMissing")}
        </span>
        {a && (
          <button
            type="button"
            className="wl-acc-all"
            aria-expanded={all}
            aria-controls={id}
            onClick={() => setAll(!all)}
          >
            {all ? t("acc.less") : t("acc.all")}
          </button>
        )}
        {again
          ? send(
              a ? t("acc.again") : t("acc.check"),
              a ? t("acc.againText") : t("acc.checkText"),
            )
          : fix.length > 0 &&
            send(t("acc.fix"), t("acc.fixText", { ids: fix.join(", ") }))}
      </div>
      {a && (
        <div id={id}>
          {all ? (
            <AcceptanceResult sessionId={sessionId} acceptance={a} />
          ) : (
            <>
              {open.length > 0 && (
                <Criteria sessionId={sessionId} items={open} />
              )}
              <Defects sessionId={sessionId} items={a.defects ?? []} />
            </>
          )}
        </div>
      )}
    </section>
  );
}
