import { useMemo } from "react";
import { useTranslation } from "react-i18next";

import type { EventSourceCtor } from "../api";
import type { AgentCatalog, SessionSummary } from "../api/types.gen";
import { sectionOf } from "../sidebar/group";
import { foldEvents, useSessionStream } from "../timeline";
import { SessionLink } from "../timeline/SessionLink";
import { Item, waits } from "../timeline/Timeline";
import { useSessionTitle } from "./sessionTitle";
import "./shell.css";

// ChildRequest is what one child asks of the owner now: its waiting cards
// under a line naming it. Mounted only while it waits: its stream closes with
// it. Until the log is read back a request further down may be answered
// already, so nothing shows.
function ChildRequest({
  child,
  catalog,
  EventSource,
}: {
  child: SessionSummary;
  catalog?: AgentCatalog;
  EventSource?: EventSourceCtor;
}) {
  const { t } = useTranslation("shell");
  const titleOf = useSessionTitle();
  const stream = useSessionStream(child.id, {
    EventSource,
    sinceSeq: child.lastSeq,
  });
  const folded = useMemo(() => foldEvents(stream), [stream]);
  const items = folded.caughtUp ? folded.items.filter(waits) : [];
  if (items.length === 0) return null;
  const title = titleOf(child);
  return (
    <div
      className="child-req"
      role="group"
      aria-label={t("childAsks", { title })}
      data-waits={child.id}
    >
      <div className="child-req-h">
        <SessionLink id={child.id}>{title}</SessionLink>
      </div>
      {items.map((item) => (
        <Item
          key={item.key}
          item={item}
          sessionId={child.id}
          provider={child.provider}
          taskStop={false}
          live={false}
          modes={catalog?.modes}
          modeCap={child.modeCap}
          mode={child.mode}
          role={child.role}
        />
      ))}
    </div>
  );
}

// ChildRequests shows, in the main session's view, what its children wait for
// the owner to answer; the answers go to the child that asks.
export function ChildRequests({
  sessions,
  catalog,
  EventSource,
}: {
  // The main session's children.
  sessions: readonly SessionSummary[];
  catalog?: AgentCatalog;
  EventSource?: EventSourceCtor;
}) {
  return sessions
    .filter((s) => sectionOf(s) === "needs")
    .map((s) => (
      <ChildRequest
        key={s.id}
        child={s}
        catalog={catalog}
        EventSource={EventSource}
      />
    ));
}
