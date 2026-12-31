import { useState } from "react";
import { useTranslation } from "react-i18next";

import { acknowledgeSignal, errorCode } from "../api";
import type { ErrorCode, Project, Signal } from "../api/types.gen";
import { formatDate, formatNumber, formatTime } from "../i18n/format";
import { Page } from "../pages/Page";
import { Icon } from "../shell/Icon";
import { ProjectBadge } from "../shell/ProjectBadge";
import { byNewest, FindingShort, LoadFailed, SignalPill } from "./parts";
import "./signals.css";

// The tabs: what still wants a look, what is over, everything.
type Tab = "open" | "done" | "all";

const tabs: readonly Tab[] = ["open", "done", "all"];

const tabKeys = {
  open: "tabOpen",
  done: "tabDone",
  all: "tabAll",
} as const satisfies Record<Tab, string>;

// isOpen is a signal the Open tab shows: one whose run is not over, or one
// that counts on the owner until it is acknowledged.
export function isOpen(s: Signal): boolean {
  return s.status === "pending" || s.status === "running" || s.attention;
}

const sameDay = (a: Date, b: Date) =>
  a.getFullYear() === b.getFullYear() &&
  a.getMonth() === b.getMonth() &&
  a.getDate() === b.getDate();

// SignalsPage lists the signals an outside scanner pushed to Flow: one row
// per repository, newest first. A row opens the signal's own page; one that
// counts on the owner has Acknowledge, which marks it as looked at.
export function SignalsPage({
  signals,
  loaded,
  error,
  projects,
  onReload,
  onOpen,
  onOpenSession,
  onBack,
}: {
  signals: Signal[];
  loaded: boolean;
  error: ErrorCode | null;
  projects: Project[];
  // Loads the list again: after a load that failed and after an acknowledge.
  onReload: () => void;
  onOpen: (signalId: string) => void;
  onOpenSession: (sessionId: string) => void;
  onBack?: () => void;
}) {
  const { t } = useTranslation("signals");
  const [tab, setTab] = useState<Tab>("open");
  // The signal whose acknowledge is under way; its button waits for the answer.
  const [busy, setBusy] = useState<string | null>(null);
  const [ackError, setAckError] = useState<ErrorCode | null>(null);
  const counts: Record<Tab, number> = {
    open: signals.filter(isOpen).length,
    done: signals.filter((s) => !isOpen(s)).length,
    all: signals.length,
  };
  const shown = [...signals]
    .sort(byNewest)
    .filter((s) => tab === "all" || (tab === "open") === isOpen(s));
  const ack = (s: Signal) => {
    setBusy(s.id);
    setAckError(null);
    acknowledgeSignal(s.id).then(
      () => {
        setBusy(null);
        onReload();
      },
      (err: unknown) => {
        setBusy(null);
        setAckError(errorCode(err));
      },
    );
  };
  const action = (
    <div className="seg" role="tablist" aria-label={t("tabsLabel")}>
      {tabs.map((k) => (
        <button
          key={k}
          type="button"
          role="tab"
          aria-selected={tab === k}
          onClick={() => setTab(k)}
        >
          {t(tabKeys[k])}
          <span className="sig-n">{formatNumber(counts[k])}</span>
        </button>
      ))}
    </div>
  );
  return (
    <Page
      title={t("title")}
      lead={<span className="sig-lead">{t("lead")}</span>}
      action={action}
      onBack={onBack}
    >
      {ackError && (
        <p className="page-error" role="alert">
          {t("ackFailed")} {t(ackError, { ns: "errors" })}
        </p>
      )}
      {error ? (
        <LoadFailed error={error} onRetry={onReload} />
      ) : !loaded ? (
        <p className="page-note">{t("loading")}</p>
      ) : shown.length === 0 ? (
        <div className="page-note">
          <p>{t("empty")}</p>
          <p>{t("emptyHint")}</p>
        </div>
      ) : (
        <ul className="sig-list" aria-label={t("title")}>
          {shown.map((s) => (
            <SignalRow
              key={s.id}
              signal={s}
              projects={projects}
              busy={busy === s.id}
              onOpen={() => onOpen(s.id)}
              onOpenSession={onOpenSession}
              onAck={() => ack(s)}
            />
          ))}
        </ul>
      )}
      <p className="list-foot">{t("listFoot")}</p>
    </Page>
  );
}

// SignalRow is one signal: when its push came, its repository and project,
// its findings in one line and the step its run is at or what it ended as.
// The row opens the signal's own page, which has all five steps; its session
// and its acknowledge stand above that.
function SignalRow({
  signal: s,
  projects,
  busy,
  onOpen,
  onOpenSession,
  onAck,
}: {
  signal: Signal;
  projects: readonly Project[];
  busy: boolean;
  onOpen: () => void;
  onOpenSession: (sessionId: string) => void;
  onAck: () => void;
}) {
  const { t } = useTranslation("signals");
  const at = new Date(s.createdAt);
  // eslint-disable-next-line react-hooks/purity -- each render asks which day it is, a kept one would be stale after midnight
  const today = new Date();
  const project = projects.find((p) => p.id === s.projectId);
  const session =
    s.sessionId !== undefined && !s.sessionArchived ? s.sessionId : undefined;
  // The line under the findings: why it failed, why no session started, or
  // what the agent reported.
  const note = s.error
    ? s.error
    : s.status === "unmatched"
      ? t("unmatchedNote", { repo: s.repo })
      : s.summary;
  return (
    <li className={s.attention ? "sig-row ack" : "sig-row"}>
      <div className="sig-at">
        <span className="t">{formatTime(at)}</span>
        <span>{sameDay(at, today) ? t("today") : formatDate(at)}</span>
      </div>
      <button type="button" className="sig-main" onClick={onOpen}>
        <span className="sig-head">
          <span className="repo">{s.repo}</span>
          {s.projectId === undefined ? (
            <span className="p dim">{t("noProject")}</span>
          ) : (
            <span className="p">
              <ProjectBadge project={project} name={s.projectName} />
              <span>{s.projectName}</span>
            </span>
          )}
          <span className="src">
            <Icon name="shield" />
            {t("source")}
          </span>
        </span>
        <FindingShort findings={s.findings} />
        {note && (
          <span className={s.error ? "sig-note bad" : "sig-note"}>{note}</span>
        )}
      </button>
      <div className="sig-end">
        <SignalPill signal={s} />
        {session && (
          <button
            type="button"
            className="sig-lnk"
            onClick={() => onOpenSession(session)}
          >
            {t("openSession")}
          </button>
        )}
        {s.attention && (
          <button
            type="button"
            className="btn sm"
            disabled={busy}
            onClick={onAck}
          >
            {t("acknowledge")}
          </button>
        )}
      </div>
    </li>
  );
}
