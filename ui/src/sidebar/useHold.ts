import { useState } from "react";

import type { Project, SessionSummary } from "../api/types.gen";
import {
  layoutByProject,
  layoutByStatus,
  nest,
  placeInProject,
  placeInStatus,
  type Hold,
} from "./group";

export interface Holds {
  // The held row: the selected session's, kept while a page (Settings,
  // Usage, …) shows and nothing is selected, until another session is.
  rowId?: string;
  status?: Hold;
  project?: Hold;
}

const same = (a: Hold | undefined, b: Hold | undefined) =>
  a === b ||
  (a !== undefined &&
    b !== undefined &&
    a.rowId === b.rowId &&
    a.section === b.section &&
    a.index === b.index);

// keep is the hold to go on with: the one taken while the row stays where a
// hold applies, a fresh one when it comes there (picked, unpinned, off the
// shelf), none while it is not (pinned, shelved, not listed).
const keep = (held: Hold | undefined, now: Hold | undefined) =>
  now === undefined || held === undefined || held.rowId !== now.rowId
    ? now
    : held;

// keepByStatus is keep, but a row held in Working leaves it once it works no
// more: Working is mostly folded, an ended session would stay out of sight
// there. It is held anew where it comes to, so the next message does not take
// it back. One that asks keeps its hold: it goes back once answered.
const keepByStatus = (held: Hold | undefined, now: Hold | undefined) =>
  held?.section === "working" &&
  now !== undefined &&
  now.section !== "working" &&
  now.section !== "needs"
    ? now
    : keep(held, now);

// useHold is where the selected session's row stood when the owner picked
// it, by status (the list and the rail) and by project (Hold). Taken in the
// render, like the drawer's state: a hold one render late would let the row
// jump for a frame.
export function useHold(
  sessions: readonly SessionSummary[],
  projects: readonly Project[],
  selectedId: string | undefined,
): Holds {
  const [holds, setHolds] = useState<Holds>({});
  const picked =
    selectedId === undefined
      ? undefined
      : nest(sessions).find(
          (r) =>
            r.session.id === selectedId ||
            r.children.some((c) => c.id === selectedId),
        )?.session.id;
  const rowId = picked ?? holds.rowId;
  const next: Holds =
    rowId === undefined
      ? {}
      : {
          rowId,
          status: keepByStatus(
            holds.status,
            placeInStatus(layoutByStatus(sessions), rowId),
          ),
          project: keep(
            holds.project,
            placeInProject(layoutByProject(sessions, projects), rowId),
          ),
        };
  if (
    next.rowId !== holds.rowId ||
    !same(next.status, holds.status) ||
    !same(next.project, holds.project)
  ) {
    setHolds(next);
  }
  return next;
}
