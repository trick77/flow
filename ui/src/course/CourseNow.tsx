import { useTranslation } from "react-i18next";

import { useFormatDuration, useNow } from "../timeline/time";
import type { Now } from "./model";
import "./course.css";

// useSince is how long ago an ISO time was, as text; empty without one.
export function useSince(at: string | undefined): string {
  const { t } = useTranslation("course");
  const clock = useNow();
  const duration = useFormatDuration();
  const start = at === undefined ? NaN : Date.parse(at);
  return Number.isNaN(start)
    ? ""
    : t("since", { d: duration(Math.max(0, clock - start)) });
}

// CourseNow is the course in the session's head: on whom it waits, at which
// step, for how long; only its name once it waits on nobody. It folds the
// course away and brings it back.
export function CourseNow({
  now,
  folded,
  onToggle,
  short = false,
}: {
  now: Now | undefined;
  folded: boolean;
  onToggle: () => void;
  // short: only on whom it waits, where the head has no room.
  short?: boolean;
}) {
  const { t } = useTranslation("course");
  const since = useSince(now?.since);
  const where = [now?.step && t(`step.${now.step.id}`), since]
    .filter(Boolean)
    .join(", ");
  return (
    <button
      type="button"
      className={"cn" + (now ? " m-" + now.mode : "")}
      aria-expanded={!folded}
      title={t(folded ? "showCourse" : "hideCourse")}
      aria-label={now && short ? t(`mode.${now.mode}`) : undefined}
      onClick={onToggle}
    >
      {now && <i className="cn-dot" aria-hidden="true" />}
      {now
        ? t(short ? `modeShort.${now.mode}` : `mode.${now.mode}`)
        : t("label")}
      {!short && where && <span className="cn-where">{where}</span>}
      <i className="cn-chev" aria-hidden="true" />
    </button>
  );
}
