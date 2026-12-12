import { useId, useState, type ReactNode } from "react";
import { useTranslation } from "react-i18next";

import type { TimelineItem } from "../timeline/fold";
import { HeadlessFolds } from "../timeline/Activity";
import "./course.css";

// stepsOf is how many steps the work holds: a group's tool calls, one for
// every other item.
export function stepsOf(items: readonly TimelineItem[]): number {
  let n = 0;
  for (const it of items)
    n +=
      it.type === "fold" ? it.rows.filter((r) => r.type === "tool").length : 1;
  return n;
}

// Work is a station's work line: one quiet line with its count, folded by
// default; open, the items as the timeline renders them, a group's rows
// without the group's own line. Folded while the agent works there, the
// running group's own live line shows under it: the clock and the step are
// the one sign that work goes on.
export function Work({
  items,
  renderItem,
  live,
}: {
  items: readonly TimelineItem[];
  renderItem: (item: TimelineItem) => ReactNode;
  // The running group the station's work ends in, while it is followed.
  live?: TimelineItem;
}) {
  const { t } = useTranslation("course");
  const [open, setOpen] = useState(false);
  const id = useId();
  return (
    <div className="st-work">
      <button
        type="button"
        className="st-work-h"
        aria-expanded={open}
        aria-controls={open ? id : undefined}
        onClick={() => setOpen(!open)}
      >
        {t("st.work", { count: stepsOf(items) })}
        <i className="st-chev" aria-hidden="true" />
      </button>
      {!open && live !== undefined && (
        <div className="st-work-live">{renderItem(live)}</div>
      )}
      {open && (
        <div className="st-work-b" id={id}>
          <HeadlessFolds.Provider value={true}>
            {items.map(renderItem)}
          </HeadlessFolds.Provider>
        </div>
      )}
    </div>
  );
}
