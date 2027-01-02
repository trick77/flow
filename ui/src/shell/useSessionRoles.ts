import { useEffect, useState } from "react";

import { getSessionRoles } from "../api";
import type { SessionRoleEntry, SessionSummary } from "../api/types.gen";
import { wayOf } from "./wayOf";

// readersOf names the sessions that read the plan an orchestrated build works
// by, with their models: those it started, its spec session did, or a
// revision of it. Sorted: the list's order moves with every message.
function readersOf(
  session: SessionSummary,
  sessions: readonly SessionSummary[],
): string {
  const group = new Set([session.id]);
  if (session.specId) group.add(session.specId);
  for (const s of sessions) if (s.revisionOf === session.id) group.add(s.id);
  return sessions
    .filter(
      (s) =>
        s.reviewRole === "plan-reviewer" &&
        s.parentId !== undefined &&
        group.has(s.parentId),
    )
    .map((s) => `${s.id} ${s.model}`)
    .sort()
    .join("\n");
}

// useSessionRoles is who works in an orchestrated build, as the server tells
// it; undefined for any other session and until the first answer for this one.
// ends counts its ended turns. Reads again on what may change the answer: a
// turn's end, the session's own model, effort or composition, a plan reader
// that came, went or changed its model. Only the latest read's answer counts;
// a failed one leaves the list as it was.
export function useSessionRoles(
  session: SessionSummary,
  sessions: readonly SessionSummary[],
  ends: number,
): readonly SessionRoleEntry[] | undefined {
  const [answer, setAnswer] = useState<{
    sessionId: string;
    roles: readonly SessionRoleEntry[];
  }>();
  const { id, model, effort, composition } = session;
  const reviewed = wayOf(session) === "reviewed";
  const readers = reviewed ? readersOf(session, sessions) : "";
  useEffect(() => {
    if (!reviewed) return;
    let current = true;
    getSessionRoles(id).then(
      ({ roles }) => {
        if (current) setAnswer({ sessionId: id, roles });
      },
      () => {},
    );
    return () => {
      current = false;
    };
  }, [reviewed, id, ends, model, effort, composition, readers]);
  return reviewed && answer?.sessionId === id ? answer.roles : undefined;
}
