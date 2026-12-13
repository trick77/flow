import {
  useEffect,
  useId,
  useLayoutEffect,
  useRef,
  useState,
  type ReactNode,
} from "react";
import { useTranslation } from "react-i18next";

import { errorCode, listArchivedSessions } from "../api";
import type { ErrorCode, Project, SessionSummary } from "../api/types.gen";
import { CourseLine } from "../course/CourseLine";
import { formatDateTime, formatNumber } from "../i18n/format";
import { shortBranch } from "../shell/branch";
import { Icon } from "../shell/Icon";
import { ProjectBadge } from "../shell/ProjectBadge";
import { useSessionTitle } from "../shell/sessionTitle";
import { contains, highlight, terms } from "../sidebar/search";
import { isScratch } from "../sidebar/scratch";
import { Marked } from "../sidebar/SearchPalette";
import { specBuilt, specsBuilt } from "../sidebar/status";
import { Page } from "./Page";

// A row's archive time, in milliseconds; none (an older server) sorts last.
const archivedMs = (s: SessionSummary) => {
  const at = s.archivedAt ? Date.parse(s.archivedAt) : NaN;
  return Number.isNaN(at) ? -Infinity : at;
};

// ArchivedRecap is a row's recap, clamped to two lines; the fold opens it in
// full and shows only while the clamp cuts something off or it is open.
// Open, the clamp is off and nothing can be measured: the last closed
// measurement stands.
function ArchivedRecap({
  text,
  open,
  onToggle,
  children,
}: {
  // The recap itself: measured again when it changes.
  text: string;
  open: boolean;
  onToggle: () => void;
  children: ReactNode;
}) {
  const { t } = useTranslation("projects");
  const id = useId();
  const ref = useRef<HTMLParagraphElement>(null);
  const [clipped, setClipped] = useState(false);

  useLayoutEffect(() => {
    const el = ref.current;
    if (!el || open) return;
    const measure = () => setClipped(el.scrollHeight > el.clientHeight);
    measure();
    if (typeof ResizeObserver === "undefined") return;
    const ro = new ResizeObserver(measure);
    ro.observe(el);
    return () => ro.disconnect();
  }, [open, text]);

  return (
    <>
      <p id={id} ref={ref} className="arch-recap">
        {children}
      </p>
      {(clipped || open) && (
        <div className="arch-fold fold">
          <button
            type="button"
            className="fold-btn"
            aria-expanded={open}
            aria-controls={id}
            onClick={onToggle}
          >
            {t(open ? "archivedLess" : "archivedMore")}
            <span className="chev" />
          </button>
        </div>
      )}
    </>
  );
}

// ArchivedPage lists the archived sessions, newest archive first. A list
// only: an archived session does not open (its view is not made for one).
// Loaded when the page opens and again whenever rev changes: the app bumps
// it on every session.removed of its stream and when an archive it sent on
// the way here has ended. From the search: initialQuery is the filter it
// opens with, focusId the row it scrolls to, marks and opens the recap of.
export function ArchivedPage({
  projects,
  sessions = [],
  rev = 0,
  initialQuery = "",
  focusId,
  onBack,
}: {
  projects: Project[];
  // The listed sessions: a build among them marks its spec built.
  sessions?: readonly SessionSummary[];
  rev?: number;
  initialQuery?: string;
  focusId?: string;
  onBack?: () => void;
}) {
  const { t } = useTranslation("projects");
  const titleOf = useSessionTitle();
  const [items, setItems] = useState<SessionSummary[] | null>(null);
  const [error, setError] = useState<ErrorCode | null>(null);
  const [query, setQuery] = useState(initialQuery);
  // The rows whose recap is open in full, by session id: kept across filtering
  // and reloads.
  const [open, setOpen] = useState<ReadonlySet<string>>(
    () => new Set(focusId ? [focusId] : []),
  );
  const focusRow = useRef<HTMLLIElement>(null);
  const loaded = items !== null;
  const toggle = (id: string) =>
    setOpen((cur) => {
      const next = new Set(cur);
      if (!next.delete(id)) next.add(id);
      return next;
    });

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

  // The row from the search comes into view once the list is there.
  useEffect(() => {
    if (loaded) focusRow.current?.scrollIntoView?.({ block: "center" });
  }, [loaded]);

  const byId = new Map(projects.map((p) => [p.id, p]));
  const words = terms(query);
  // A spec being built shows no course line, as in the sidebar (specBuilt):
  // its builds archived or still listed.
  const builds = specsBuilt([...(items ?? []), ...sessions]);
  // What a row shows of its project, and so what the filter looks at: the
  // name, "Other" for a gone one, the kind for a scratch project (its number
  // is hidden, a match on it would mark nothing).
  const projectName = (s: SessionSummary) => {
    const p = byId.get(s.projectId);
    if (p && isScratch(p)) return t("scratchKind", { ns: "sidebar" });
    return p?.name ?? t("otherProjects", { ns: "sidebar" });
  };
  // A row stays when every term is in its title, project, full branch or
  // recap; the order stays (newest archive first).
  const shown = (items ?? []).filter((s) =>
    words.every((w) =>
      [s.title, projectName(s), s.branch, s.recap ?? ""].some((f) =>
        contains(f, w),
      ),
    ),
  );
  // The terms marked; without any, the plain text.
  const mark = (text: string) =>
    words.length > 0 ? <Marked parts={highlight(text, words)} /> : text;
  // A row's project, marked; a scratch project's pill carries its name in
  // the tooltip.
  const proj = (s: SessionSummary) => {
    const p = byId.get(s.projectId);
    return p && isScratch(p) ? (
      <span className="nm kind-pill" title={p.name}>
        {mark(projectName(s))}
      </span>
    ) : (
      <span className="nm">{mark(projectName(s))}</span>
    );
  };
  return (
    <Page title={t("archivedTitle")} lead={t("archivedLead")} onBack={onBack}>
      {error ? (
        <p className="page-error" role="alert">
          {t(error, { ns: "errors" })}
        </p>
      ) : items === null ? (
        <p className="page-note">{t("archivedLoading")}</p>
      ) : items.length === 0 ? (
        <p className="page-note">{t("archivedEmpty")}</p>
      ) : (
        <>
          <label className="arch-filter">
            <Icon name="search" />
            <input
              type="text"
              value={query}
              onChange={(e) => setQuery(e.target.value)}
              placeholder={t("archivedFilter")}
              aria-label={t("archivedFilterLabel")}
              autoComplete="off"
            />
            <span className="arch-count">
              {words.length > 0
                ? t("archivedShown", {
                    shown: formatNumber(shown.length),
                    n: formatNumber(items.length),
                  })
                : null}
            </span>
          </label>
          {shown.length === 0 ? (
            <p className="page-note">{t("archivedNoMatch")}</p>
          ) : (
            <ul className="arch-list" aria-label={t("archivedTitle")}>
              {shown.map((s) => {
                const isOpen = open.has(s.id);
                return (
                  <li
                    key={s.id}
                    ref={s.id === focusId ? focusRow : undefined}
                    className={[
                      "arch-row",
                      isOpen && "open",
                      s.id === focusId && "hit",
                    ]
                      .filter(Boolean)
                      .join(" ")}
                  >
                    <span className="arch-proj">
                      <ProjectBadge project={byId.get(s.projectId)} />
                      {proj(s)}
                    </span>
                    <span className="arch-title">{mark(titleOf(s))}</span>
                    <span className="arch-branch">
                      {s.branch !== "" && (
                        <>
                          <Icon name="branch" />
                          <span className="mono" title={s.branch}>
                            {mark(shortBranch(s.branch))}
                          </span>
                        </>
                      )}
                    </span>
                    {s.course && !specBuilt(s, builds) && (
                      <span className="arch-course">
                        <CourseLine course={s.course} />
                      </span>
                    )}
                    <span className="arch-at">
                      {s.archivedAt
                        ? t("archivedAt", {
                            at: formatDateTime(new Date(s.archivedAt)),
                          })
                        : null}
                    </span>
                    {s.recap && (
                      <ArchivedRecap
                        text={s.recap}
                        open={isOpen}
                        onToggle={() => toggle(s.id)}
                      >
                        {mark(s.recap)}
                      </ArchivedRecap>
                    )}
                  </li>
                );
              })}
            </ul>
          )}
        </>
      )}
    </Page>
  );
}
