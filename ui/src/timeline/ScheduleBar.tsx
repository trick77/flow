import { useState } from "react";
import { useTranslation } from "react-i18next";

import type { ScheduleItem } from "../contract/events.gen";
import { Icon } from "../shell/Icon";
import { formatWhen } from "./schedule";

// ScheduleRow is one scheduled prompt: when it fires, whether it repeats,
// when next, and its prompt cut to a line (all of it on hover, or opened).
// A one-shot with a known time says "Once at 02:11": its cron is in the
// sandbox's time zone, not the owner's, and would read as a contradiction
// next to that time.
function ScheduleRow({ item }: { item: ScheduleItem }) {
  const { t } = useTranslation("timeline");
  const [open, setOpen] = useState(false);
  const next = item.nextAt !== undefined ? Date.parse(item.nextAt) : NaN;
  const known = !Number.isNaN(next);
  const once = !item.recurring && known;
  return (
    <li className={open ? "sched open" : "sched"}>
      <span className="sched-when">
        {once
          ? t("scheduleOnceAt", { time: formatWhen(next) })
          : item.recurring
            ? (item.humanSchedule ?? item.schedule)
            : item.schedule}
      </span>
      {!once && (
        <span className="sched-kind">
          {t(item.recurring ? "scheduleRecurring" : "scheduleOnce")}
        </span>
      )}
      {known && !once && (
        <span className="sched-next">
          {t("scheduleNext", { time: formatWhen(next) })}
        </span>
      )}
      <button
        type="button"
        className="sched-prompt"
        title={item.prompt}
        aria-expanded={open}
        onClick={() => setOpen(!open)}
      >
        {item.prompt}
      </button>
    </li>
  );
}

// ScheduleBar is what the agent has scheduled in the session, from the last
// schedule.updated snapshot: nothing shows when nothing is scheduled. Owners
// cancel one by telling the session, so it has no delete.
export function ScheduleBar({ items }: { items?: readonly ScheduleItem[] }) {
  const { t } = useTranslation("timeline");
  if (items === undefined || items.length === 0) return null;
  return (
    <div className="sched-bar" role="group" aria-label={t("scheduleBar")}>
      <div className="sched-h">
        <Icon name="clock" />
        <span>{t("scheduleBar")}</span>
      </div>
      <ul>
        {items.map((item) => (
          <ScheduleRow key={item.id} item={item} />
        ))}
      </ul>
    </div>
  );
}
