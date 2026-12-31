import { useContext, useRef, useState } from "react";
import { useTranslation } from "react-i18next";

import { errorCode, interruptTurn } from "../api";
import type { SessionSummary } from "../api/types.gen";
import { useEscapeStop, useStoppedTurn } from "../composer/useEscapeStop";
import { clear, showFailure, useOwnedSlots } from "../notify";
import { OpenSession, SessionLink } from "../timeline/SessionLink";
import { Icon } from "./Icon";
import { specFrozen, specVersion, type SpecLinks } from "./specs";

// SpecMark follows the title in the header. A spec session's: the sheet, its
// kind and version, where it stands (approved, read-only, superseded). A
// build's: a link to the spec it works by now (links.current), "From spec
// v4".
export function SpecMark({
  session,
  links,
}: {
  session: SessionSummary;
  links: SpecLinks;
}) {
  const { t } = useTranslation("common");
  const words = (s: SessionSummary | undefined, kind: string) => {
    const v = s && specVersion(s);
    return v === undefined ? kind : `${kind} ${t("specVersion", { n: v })}`;
  };
  if (session.kind !== "spec") {
    if (!links.currentId) return null;
    return (
      <SessionLink
        id={links.currentId}
        className="spec-mark spec-mark-link"
        listedOnly
      >
        <Icon name="sheet" />
        <span>{words(links.current, t("fromSpec"))}</span>
      </SessionLink>
    );
  }
  const state = links.superseded
    ? t("specSuperseded")
    : specFrozen(session)
      ? t("specReadOnly")
      : session.specApprovedAt
        ? t("specApproved")
        : undefined;
  const kind = words(session, t(session.revisionOf ? "revision" : "spec"));
  return (
    <span className="spec-mark" title={t("specSession")}>
      <Icon name="sheet" />
      <span>{state ? `${kind}${t("specHeadSeparator")}${state}` : kind}</span>
    </span>
  );
}

// FrozenBar stands in for the composer of a session the owner does not talk
// to: a built spec, a session another one started. text names the session
// to talk to, lead opens it (its id, the button's words). A built spec's
// other way out: a revision (the one being written, revisionId, else a new
// one: onRevise). A turn still open (sessionId, running: one sent just
// before the freeze) keeps its Stop, by the button or Esc.
export function FrozenBar({
  text,
  lead,
  revisionId,
  onRevise,
  sessionId,
  running = false,
  turnStartedAt,
}: {
  text: string;
  lead?: { id: string; label: string };
  revisionId?: string;
  onRevise?: () => void;
  sessionId?: string;
  running?: boolean;
  turnStartedAt?: string;
}) {
  const { t } = useTranslation("shell");
  const open = useContext(OpenSession);
  const [stopping, setStopping] = useState(false);
  const slot = `frozen-stop-${sessionId ?? ""}`;
  useOwnedSlots(slot);
  const [stopped, markStopped] = useStoppedTurn(running, turnStartedAt);
  const stop = () => {
    if (!sessionId) return;
    markStopped(true);
    clear(slot);
    setStopping(true);
    interruptTurn(sessionId)
      .catch((err: unknown) => {
        markStopped(false);
        showFailure(slot, { code: errorCode(err) });
      })
      .finally(() => setStopping(false));
  };
  const dock = useRef<HTMLDivElement>(null);
  useEscapeStop(dock, running && sessionId && !stopped ? stop : undefined);
  return (
    <div className="dock-in" ref={dock}>
      <div className="frozen" role="status">
        <Icon name="lock" />
        <span className="frozen-t">{text}</span>
        {running && sessionId && (
          <button
            type="button"
            className="btn sm frozen-stop"
            aria-label={t("stop", { ns: "composer" })}
            title={stopped ? undefined : t("stopTitle", { ns: "composer" })}
            disabled={stopping}
            onClick={stop}
          >
            <Icon name="stop" />
            {t("stopLabel", { ns: "composer" })}
          </button>
        )}
        {lead && open && (
          <button
            type="button"
            className="btn sm"
            onClick={() => open(lead.id)}
          >
            {lead.label}
          </button>
        )}
        {revisionId && open ? (
          <button
            type="button"
            className="btn sm"
            onClick={() => open(revisionId)}
          >
            {t("openRevision")}
          </button>
        ) : (
          onRevise && (
            <button type="button" className="btn sm" onClick={onRevise}>
              {t("revise")}
            </button>
          )
        )}
      </div>
    </div>
  );
}
