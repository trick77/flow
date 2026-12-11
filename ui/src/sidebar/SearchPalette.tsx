import {
  useCallback,
  useEffect,
  useId,
  useLayoutEffect,
  useMemo,
  useRef,
  useState,
  type KeyboardEvent,
} from "react";
import { useTranslation } from "react-i18next";

import { listArchivedSessions } from "../api";
import type { Project, SessionSummary } from "../api/types.gen";
import { formatDateTime, formatNumber } from "../i18n/format";
import { AgentPill } from "../shell/AgentPill";
import { ProjectBadge } from "../shell/ProjectBadge";
import { Icon } from "../shell/Icon";
import { useSessionTitle } from "../shell/sessionTitle";
import { NARROW, useMediaQuery } from "../shell/useMediaQuery";
import { isChild } from "./group";
import {
  ARCHIVED_LIMIT,
  searchProjects,
  searchSessions,
  type Part,
} from "./search";
import { isScratch } from "./scratch";
import { shownStatus, statusClass, statusKey } from "./status";

// The recap snippet's width on a narrow screen (search.ts snippet).
const NARROW_RECAP = 80;

// The list grows and shrinks with its content up to this share of the
// viewport, then scrolls.
const MAX_SHARE = 0.6;

const FOCUSABLE =
  'a[href], button:not(:disabled), input:not(:disabled), textarea:not(:disabled), select:not(:disabled), [tabindex]:not([tabindex="-1"])';

const contentHeight = (el: HTMLElement) => el.scrollHeight;

export function Marked({ parts }: { parts: Part[] }) {
  return (
    <>
      {parts.map((p, i) =>
        p.hit ? <mark key={i}>{p.text}</mark> : <span key={i}>{p.text}</span>,
      )}
    </>
  );
}

// SearchPalette is the session search: a modal over the app with one input
// and the matching sessions. Up and Down move, Enter opens, Escape or a click
// beside it closes; focus stays inside while it is open and goes back to
// where it was when it closes. With onOpenArchived it also loads the archived
// sessions once and lists the matching ones below the others; one of them
// opens the archived page filtered by the query. measure is the list content's height, a
// seam for tests (jsdom lays nothing out).
export function SearchPalette({
  sessions,
  projects,
  onSelect,
  onNewSession,
  onOpenArchived,
  onClose,
  measure = contentHeight,
}: {
  sessions: readonly SessionSummary[];
  projects: readonly Project[];
  onSelect: (id: string) => void;
  // Starts a new session in a project; without it no project is listed.
  onNewSession?: (projectId: string) => void;
  // Opens the archived page with the query as its filter, at the session id
  // when one was chosen; without it no archived session is listed.
  onOpenArchived?: (query: string, id?: string) => void;
  onClose: () => void;
  measure?: (el: HTMLElement) => number;
}) {
  const { t } = useTranslation("sidebar");
  const titleOf = useSessionTitle();
  const id = useId();
  const titleId = `${id}-title`;
  const listId = `${id}-list`;
  const optionId = (i: number) => `${id}-opt-${i}`;
  const [query, setQuery] = useState("");
  // The active option by its key, not its place: the archived matches arrive
  // later and move the projects below them.
  const [activeKey, setActiveKey] = useState<string | null>(null);
  const [height, setHeight] = useState<number>();
  const dialog = useRef<HTMLDivElement>(null);
  const input = useRef<HTMLInputElement>(null);
  const content = useRef<HTMLDivElement>(null);
  // The archived sessions, loaded on the first query; a failed load lists
  // none.
  const [archived, setArchived] = useState<readonly SessionSummary[]>([]);
  const [asked, setAsked] = useState(false);
  const wantsArchived = onOpenArchived !== undefined && asked;

  useEffect(() => {
    if (!wantsArchived) return;
    let live = true;
    listArchivedSessions().then(
      (list) => {
        if (live) setArchived(list.items);
      },
      () => {},
    );
    return () => {
      live = false;
    };
  }, [wantsArchived]);

  const names = useMemo(
    () => new Map(projects.map((p) => [p.id, p.name])),
    [projects],
  );
  // The projects by id, for their badges' colours.
  const byId = useMemo(
    () => new Map(projects.map((p) => [p.id, p])),
    [projects],
  );
  // What a session row shows of its project, and so what the search looks
  // at: the name, the kind for a scratch project (its number is hidden, a
  // match on it would mark nothing). other: the text for a gone project.
  const shownProject = useCallback(
    (pid: string, other: string) => {
      const p = byId.get(pid);
      if (p && isScratch(p)) return t("scratchKind");
      return names.get(pid) ?? other;
    },
    [byId, names, t],
  );
  // A row's project, highlighted; a scratch project's pill carries its name
  // in the tooltip.
  const proj = (id: string, parts: Part[]) => {
    const p = byId.get(id);
    const scratch = p !== undefined && isScratch(p);
    return (
      <span
        className={scratch ? "pal-proj kind-pill" : "pal-proj"}
        title={scratch ? p.name : undefined}
      >
        <Marked parts={parts} />
      </span>
    );
  };
  // A narrow palette shows a short recap line: a shorter snippet keeps its
  // hit in view.
  const narrow = useMediaQuery(NARROW);
  const { items: results, total } = useMemo(
    () =>
      searchSessions(
        sessions,
        (pid) => shownProject(pid, ""),
        query,
        narrow ? NARROW_RECAP : undefined,
      ),
    [sessions, shownProject, query, narrow],
  );
  // An archived session's project: "Other" for a gone one, as on the
  // archived page, so both find the same.
  const archivedProject = useCallback(
    (pid: string) => shownProject(pid, t("otherProjects")),
    [shownProject, t],
  );
  // The archived matches: only for a query, never the recent list.
  const { items: archivedAll, total: archivedTotal } = useMemo(
    () =>
      query.trim() === ""
        ? { items: [], total: 0 }
        : searchSessions(
            archived,
            archivedProject,
            query,
            narrow ? NARROW_RECAP : undefined,
          ),
    [archived, archivedProject, query, narrow],
  );
  const archivedHits = archivedAll.slice(0, ARCHIVED_LIMIT);
  // More archived matches than listed: one more option opens them all.
  const archivedMore = archivedTotal - archivedHits.length;
  const archivedCount = archivedHits.length + (archivedMore > 0 ? 1 : 0);
  // Projects to start a session in, after the sessions: the matching ones,
  // or every one while there is no session to list.
  const none = sessions.every(isChild);
  const projectHits = useMemo(
    () => (onNewSession ? searchProjects(projects, query, none) : []),
    [onNewSession, projects, query, none],
  );
  const count = results.length + archivedCount + projectHits.length;
  const keys = [
    ...results.map((r) => `s-${r.session.id}`),
    ...archivedHits.map((r) => `a-${r.session.id}`),
    ...(archivedMore > 0 ? ["a-more"] : []),
    ...projectHits.map((p) => `p-${p.projectId}`),
  ];
  const current = Math.max(activeKey ? keys.indexOf(activeKey) : 0, 0);
  const setActive = (i: number) => setActiveKey(keys[i] ?? null);

  // Focus moves in on open and back to the trigger on close.
  useEffect(() => {
    const before = document.activeElement;
    input.current?.focus();
    return () => {
      if (before instanceof HTMLElement && before.isConnected) before.focus();
    };
  }, []);

  // The list's height follows its content, clamped; CSS animates the change.
  useLayoutEffect(() => {
    const fit = () => {
      if (!content.current) return;
      const max = Math.round(window.innerHeight * MAX_SHARE);
      setHeight(Math.min(measure(content.current), max));
    };
    fit();
    window.addEventListener("resize", fit);
    return () => window.removeEventListener("resize", fit);
  }, [results, archivedCount, projectHits.length, measure]);

  const activeId = count > 0 ? optionId(current) : undefined;
  // The active option stays in view.
  useEffect(() => {
    if (activeId) {
      document.getElementById(activeId)?.scrollIntoView?.({ block: "nearest" });
    }
  }, [activeId]);

  const choose = (i: number) => {
    const r = results[i];
    const a = i - results.length;
    const p = projectHits[a - archivedCount];
    if (r) onSelect(r.session.id);
    else if (a >= 0 && a < archivedCount && onOpenArchived)
      onOpenArchived(query.trim(), archivedHits[a]?.session.id);
    else if (p && onNewSession) onNewSession(p.projectId);
    else return;
    onClose();
  };

  const onKeyDown = (e: KeyboardEvent<HTMLDivElement>) => {
    switch (e.key) {
      case "Escape":
        e.preventDefault();
        e.stopPropagation();
        onClose();
        return;
      case "ArrowDown":
      case "ArrowUp": {
        e.preventDefault();
        if (count === 0) return;
        const step = e.key === "ArrowDown" ? 1 : -1;
        setActive((current + step + count) % count);
        return;
      }
      case "Enter":
        if (e.nativeEvent.isComposing) return;
        e.preventDefault();
        choose(current);
        return;
      case "Tab": {
        // The trap: Tab cycles through the dialog's own controls.
        const items = Array.from(
          dialog.current?.querySelectorAll<HTMLElement>(FOCUSABLE) ?? [],
        );
        e.preventDefault();
        if (items.length === 0) return;
        const at = items.indexOf(document.activeElement as HTMLElement);
        const next = e.shiftKey
          ? (at - 1 + items.length) % items.length
          : (at + 1) % items.length;
        items[next].focus();
        return;
      }
    }
  };

  const typed = query.trim() !== "";
  // Hits below the sessions: archived ones and projects.
  const others = archivedCount + projectHits.length;
  return (
    <div
      className="pal-scrim"
      onMouseDown={(e) => {
        if (e.target === e.currentTarget) onClose();
      }}
    >
      <div
        className="pal"
        role="dialog"
        aria-modal="true"
        aria-labelledby={titleId}
        ref={dialog}
        onKeyDown={onKeyDown}
        // A click on the dialog's text or list keeps focus in the input;
        // focus on the body would leave the dialog deaf to its keys.
        onMouseDown={(e) => {
          if (e.target !== input.current) e.preventDefault();
        }}
      >
        <h2 className="sr" id={titleId}>
          {t("search")}
        </h2>
        <div className="pal-in">
          <Icon name="search" />
          <input
            ref={input}
            type="text"
            role="combobox"
            aria-expanded={count > 0}
            aria-controls={listId}
            aria-autocomplete="list"
            aria-activedescendant={activeId}
            aria-label={t("search")}
            placeholder={t("searchPlaceholder")}
            autoComplete="off"
            spellCheck={false}
            value={query}
            onChange={(e) => {
              setQuery(e.target.value);
              setActiveKey(null);
              if (e.target.value.trim() !== "") setAsked(true);
            }}
          />
          <kbd className="pal-kbd">{t("searchEsc")}</kbd>
        </div>
        <div className="pal-body" style={{ height }}>
          <div ref={content} className="pal-content">
            {(results.length > 0 || others === 0 || !typed) && (
              <div className="pal-h" aria-hidden="true">
                {!typed
                  ? t("searchRecent")
                  : total > results.length
                    ? t("searchMatchesFirst", {
                        shown: formatNumber(results.length),
                        n: formatNumber(total),
                      })
                    : t("searchMatches", {
                        count: total,
                        n: formatNumber(total),
                      })}
              </div>
            )}
            {results.length === 0 && (!typed || others === 0) && (
              <p className="pal-empty" role="status">
                {typed ? t("searchNone") : t("searchNoSessions")}
              </p>
            )}
            <ul
              className="pal-list"
              role="listbox"
              id={listId}
              aria-label={typed ? t("searchMatchesLabel") : t("searchRecent")}
            >
              {results.map((r, i) => (
                <li
                  key={r.session.id}
                  id={optionId(i)}
                  role="option"
                  aria-selected={i === current}
                  className="pal-opt"
                  onMouseMove={() => i !== current && setActive(i)}
                  onMouseDown={(e) => e.preventDefault()}
                  onClick={() => choose(i)}
                >
                  <ProjectBadge
                    project={byId.get(r.session.projectId)}
                    name={names.get(r.session.projectId) ?? ""}
                  />
                  <span className="pal-main">
                    <span className="pal-title">
                      {r.session.titlePending ? (
                        titleOf(r.session)
                      ) : (
                        <Marked parts={r.title} />
                      )}
                    </span>
                    <span className="pal-sub">
                      {proj(r.session.projectId, r.project)}
                      {r.session.branch !== "" && (
                        <>
                          <Icon name="branch" />
                          <span className="pal-branch" title={r.session.branch}>
                            <Marked parts={r.branch} />
                          </span>
                        </>
                      )}
                    </span>
                    {r.recap && (
                      <span className="pal-recap">
                        <Marked parts={r.recap} />
                      </span>
                    )}
                  </span>
                  <span className="pal-right">
                    <span
                      className={`status ${statusClass(shownStatus(r.session))}`}
                    >
                      {t(statusKey(shownStatus(r.session)))}
                    </span>
                    <AgentPill
                      provider={r.session.provider}
                      role={r.session.role}
                      composition={r.session.composition}
                    />
                  </span>
                </li>
              ))}
              {archivedCount > 0 && (
                <li className="pal-h pal-h-in" role="presentation">
                  {t("searchArchived")}
                </li>
              )}
              {archivedHits.map((r, j) => {
                const i = results.length + j;
                return (
                  <li
                    key={`a-${r.session.id}`}
                    id={optionId(i)}
                    role="option"
                    aria-selected={i === current}
                    className="pal-opt"
                    onMouseMove={() => i !== current && setActive(i)}
                    onMouseDown={(e) => e.preventDefault()}
                    onClick={() => choose(i)}
                  >
                    <ProjectBadge
                      project={byId.get(r.session.projectId)}
                      name={
                        names.get(r.session.projectId) ?? t("otherProjects")
                      }
                    />
                    <span className="pal-main">
                      <span className="pal-title">
                        {r.session.titlePending ? (
                          titleOf(r.session)
                        ) : (
                          <Marked parts={r.title} />
                        )}
                      </span>
                      <span className="pal-sub">
                        {proj(r.session.projectId, r.project)}
                        {r.session.branch !== "" && (
                          <>
                            <Icon name="branch" />
                            <span
                              className="pal-branch"
                              title={r.session.branch}
                            >
                              <Marked parts={r.branch} />
                            </span>
                          </>
                        )}
                      </span>
                      {r.recap && (
                        <span className="pal-recap">
                          <Marked parts={r.recap} />
                        </span>
                      )}
                    </span>
                    <span className="pal-right">
                      {r.session.archivedAt && (
                        <span className="pal-at">
                          {t("searchArchivedAt", {
                            at: formatDateTime(new Date(r.session.archivedAt)),
                          })}
                        </span>
                      )}
                    </span>
                  </li>
                );
              })}
              {archivedMore > 0 &&
                (() => {
                  const i = results.length + archivedHits.length;
                  return (
                    <li
                      key="a-more"
                      id={optionId(i)}
                      role="option"
                      aria-selected={i === current}
                      className="pal-opt pal-more"
                      onMouseMove={() => i !== current && setActive(i)}
                      onMouseDown={(e) => e.preventDefault()}
                      onClick={() => choose(i)}
                    >
                      <span className="pal-main">
                        <span className="pal-title">
                          {t("searchArchivedMore", {
                            count: archivedMore,
                            n: formatNumber(archivedMore),
                          })}
                        </span>
                      </span>
                    </li>
                  );
                })()}
              {projectHits.length > 0 && (
                <li className="pal-h pal-h-in" role="presentation">
                  {t("searchProjects")}
                </li>
              )}
              {projectHits.map((p, j) => {
                const i = results.length + archivedCount + j;
                const name = names.get(p.projectId) ?? "";
                return (
                  <li
                    key={`p-${p.projectId}`}
                    id={optionId(i)}
                    role="option"
                    aria-selected={i === current}
                    aria-label={t("newSessionIn", { project: name })}
                    className="pal-opt"
                    onMouseMove={() => i !== current && setActive(i)}
                    onMouseDown={(e) => e.preventDefault()}
                    onClick={() => choose(i)}
                  >
                    <ProjectBadge project={byId.get(p.projectId)} name={name} />
                    <span className="pal-main">
                      <span className="pal-title">
                        <Marked parts={p.name} />
                      </span>
                      <span className="pal-sub">{t("newSession")}</span>
                    </span>
                    <span className="pal-right" aria-hidden="true">
                      <Icon name="plus" />
                    </span>
                  </li>
                );
              })}
            </ul>
          </div>
        </div>
      </div>
    </div>
  );
}
