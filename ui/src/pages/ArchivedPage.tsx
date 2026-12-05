import { useEffect, useState, type ReactNode } from "react";
import { useTranslation } from "react-i18next";

import { errorCode, listArchivedSessions } from "../api";
import type { ErrorCode, Project, SessionSummary } from "../api/types.gen";
import { formatDateTime } from "../i18n/format";
import { shortBranch } from "../shell/branch";
import { Icon } from "../shell/Icon";
import { ProjectBadge } from "../shell/ProjectBadge";
import { Page } from "./Page";

// A row's archive time, in milliseconds; none (an older server) sorts last.
const archivedMs = (s: SessionSummary) => {
  const at = s.archivedAt ? Date.parse(s.archivedAt) : NaN;
  return Number.isNaN(at) ? -Infinity : at;
};

// ArchivedPage lists the archived sessions, newest archive first. A list
// only: an archived session does not open (its view is not made for one).
// Loaded when the page opens and again whenever rev changes: the app bumps
// it on every session.removed of its stream and when an archive it sent on
// the way here has ended.
export function ArchivedPage({
  projects,
  rev = 0,
  nav,
  onBack,
}: {
  projects: Project[];
  rev?: number;
  nav: ReactNode;
  onBack?: () => void;
}) {
  const { t } = useTranslation("projects");
  const [items, setItems] = useState<SessionSummary[] | null>(null);
  const [error, setError] = useState<ErrorCode | null>(null);

  useEffect(() => {
    // A reload keeps the list shown until its answer; only the newest
    // answer counts.
    let live = true;
    listArchivedSessions().then(
      (list) => {
        if (!live) return;
        setError(null);
        setItems(
          [...list.items].sort(
            (a, b) => archivedMs(b) - archivedMs(a) || a.id.localeCompare(b.id),
          ),
        );
      },
      (err: unknown) => {
        if (live) setError(errorCode(err));
      },
    );
    return () => {
      live = false;
    };
  }, [rev]);

  const byId = new Map(projects.map((p) => [p.id, p]));
  return (
    <Page
      title={t("archivedTitle")}
      lead={t("archivedLead")}
      nav={nav}
      onBack={onBack}
    >
      {error ? (
        <p className="page-error" role="alert">
          {t(error, { ns: "errors" })}
        </p>
      ) : items === null ? (
        <p className="page-note">{t("archivedLoading")}</p>
      ) : items.length === 0 ? (
        <p className="page-note">{t("archivedEmpty")}</p>
      ) : (
        <ul className="arch-list" aria-label={t("archivedTitle")}>
          {items.map((s) => {
            const project = byId.get(s.projectId);
            return (
              <li key={s.id} className="arch-row">
                <span className="arch-proj">
                  <ProjectBadge project={project} />
                  <span className="nm">
                    {project?.name ?? t("otherProjects", { ns: "sidebar" })}
                  </span>
                </span>
                <span className="arch-title">{s.title}</span>
                <span className="arch-branch">
                  <Icon name="branch" />
                  <span className="mono" title={s.branch}>
                    {shortBranch(s.branch)}
                  </span>
                </span>
                <span className="arch-at">
                  {s.archivedAt
                    ? t("archivedAt", {
                        at: formatDateTime(new Date(s.archivedAt)),
                      })
                    : null}
                </span>
              </li>
            );
          })}
        </ul>
      )}
    </Page>
  );
}
