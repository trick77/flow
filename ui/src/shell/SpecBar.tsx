import { useContext, useState } from "react";
import { useTranslation } from "react-i18next";

import { errorCode, interruptTurn } from "../api";
import type { SessionSummary } from "../api/types.gen";
import { clear, show, useOwnedSlots } from "../notify";
import { OpenSession, SessionLink } from "../timeline/SessionLink";
import { Icon } from "./Icon";
import { specFrozen, specVersion, type SpecLinks } from "./specs";

// EN is an en space, as a literal one trips eslint: a middot in a title
// takes one each side.
const SEP = `${String.fromCharCode(0x2002)}·${String.fromCharCode(0x2002)}`;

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
      <SessionLink id={links.currentId} className="spec-mark" listedOnly>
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
      <span>{state ? `${kind}${SEP}${state}` : kind}</span>
    </span>
  );
}

// FrozenBar stands in for a built spec's composer: it takes no message, the
// owner talks to its build session. Its ways out: the build, and a
// revision (the one being written, else a new one: onRevise). A turn still
// open (sessionId, running: one sent just before the freeze) keeps its Stop.
export function FrozenBar({
  links,
  onRevise,
  sessionId,
  running = false,
}: {
  links: SpecLinks;
  onRevise?: () => void;
  sessionId?: string;
  running?: boolean;
}) {
  const { t } = useTranslation("shell");
  const open = useContext(OpenSession);
  const revision = links.openRevision;
  const [stopping, setStopping] = useState(false);
  const slot = `frozen-stop-${sessionId ?? ""}`;
  useOwnedSlots(slot);
  const stop = () => {
    if (!sessionId) return;
    clear(slot);
    setStopping(true);
    interruptTurn(sessionId)
      .catch((err: unknown) =>
        show(slot, {
          title: t("actionFailed", { ns: "notify" }),
          body: t(errorCode(err), { ns: "errors" }),
          icon: "alert",
          error: true,
        }),
      )
      .finally(() => setStopping(false));
  };
  return (
    <div className="dock-in">
      <div className="frozen" role="status">
        <Icon name="lock" />
        <span className="frozen-t">
          {t(links.superseded ? "frozenSuperseded" : "frozenBuilt")}
        </span>
        {running && sessionId && (
          <button
            type="button"
            className="btn sm frozen-stop"
            aria-label={t("stop", { ns: "composer" })}
            disabled={stopping}
            onClick={stop}
          >
            <Icon name="stop" />
            {t("stopLabel", { ns: "composer" })}
          </button>
        )}
        {links.buildId && open && (
          <button
            type="button"
            className="btn sm"
            onClick={() => open(links.buildId ?? "")}
          >
            {t("openBuild")}
          </button>
        )}
        {revision && open ? (
          <button
            type="button"
            className="btn sm"
            onClick={() => open(revision.id)}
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
