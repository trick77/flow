import {
  Fragment,
  useEffect,
  useRef,
  useState,
  type KeyboardEvent as ReactKeyboardEvent,
  type ReactNode,
} from "react";
import { createPortal } from "react-dom";
import { useTranslation } from "react-i18next";

import type {
  ErrorCode,
  Project,
  SessionSummary,
  SidebarGrouping,
} from "../api/types.gen";
import { formatNumber } from "../i18n/format";
import { AgentPill } from "../shell/AgentPill";
import { projectBadge } from "../shell/badge";
import { SIDEBAR_ID } from "../shell/drawer";
import { sandboxBusy, sandboxDot } from "../api";
import { sandboxLabelKey } from "../shell/Header";
import { Icon, type IconName } from "../shell/Icon";
import { UserMenu } from "../shell/UserMenu";
import {
  cutRows,
  isSettled,
  layoutByProject,
  layoutByStatus,
  orderSessions,
  rowSection,
  SECTION_ORDER,
  type Row,
  type SectionId,
} from "./group";
import { RelativeTime } from "./RelativeTime";
import { SearchPalette } from "./SearchPalette";
import { isSearchShortcut, shortcutKey } from "./shortcut";
import { showsTime, statusClass, statusKey } from "./status";
import { useFolds } from "./useFolds";
import "./sidebar.css";

const sectionKeys = {
  needs: "sectionNeeds",
  working: "sectionWorking",
  done: "sectionDone",
  idle: "sectionIdle",
} as const satisfies Record<SectionId, string>;

// RowStatus is the row's top right: the status word, or for an idle or a
// seen done row how long ago its last activity was (showsTime). A settled
// session always shows its time: the owner set it aside, its word is moot.
function RowStatus({ session }: { session: SessionSummary }) {
  const { t } = useTranslation("sidebar");
  if (showsTime(session) || isSettled(session)) {
    return <RelativeTime className="s-time" at={session.lastActivityAt} />;
  }
  return (
    <span className={`status ${statusClass(session.status)}`}>
      {t(statusKey(session.status))}
    </span>
  );
}

// SessionRow is one session. Under its project's head (inProject) the
// project line would repeat the head: the title takes its place, beside
// the status. A child (a session another one started) sits indented under
// its parent in that two-line layout too; a parent says how many it started
// (childCount).
function SessionRow({
  session,
  project,
  selected,
  onSelect,
  inProject = false,
  child = false,
  childCount = 0,
}: {
  session: SessionSummary;
  project?: Project;
  selected: boolean;
  onSelect: (id: string) => void;
  inProject?: boolean;
  child?: boolean;
  childCount?: number;
}) {
  const { t } = useTranslation("sidebar");
  const name = project?.name ?? "";
  const settled = isSettled(session);
  const unseen = session.unseen && !settled;
  const twoLine = inProject || child;
  const status = (
    <span className="s-right">
      <RowStatus session={session} />
    </span>
  );
  const title = <span className="s-title">{session.title}</span>;
  return (
    <button
      className={
        "srow" +
        (unseen ? " unseen" : "") +
        (twoLine ? " in-proj" : "") +
        (child ? " child" : "") +
        (settled ? " settled" : "")
      }
      type="button"
      aria-current={selected ? "true" : undefined}
      aria-description={unseen ? t("unseen") : undefined}
      onClick={() => onSelect(session.id)}
    >
      {twoLine ? (
        <>
          {title}
          {status}
        </>
      ) : (
        <>
          <span className="s-proj">
            <span className="mono-badge" aria-hidden="true">
              {projectBadge(name)}
            </span>
            <span>{name}</span>
          </span>
          {status}
          {title}
        </>
      )}
      <span className="s-branch">
        <Icon name="branch" />
        <span>{session.branch}</span>
        {session.repos.length > 1 && (
          <span className="s-repos">
            {t("repoCount", {
              count: session.repos.length,
              n: formatNumber(session.repos.length),
            })}
          </span>
        )}
        {childCount > 0 && (
          <span className="s-repos">
            {t("childCount", {
              count: childCount,
              n: formatNumber(childCount),
            })}
          </span>
        )}
      </span>
      <span className="s-right">
        <AgentPill provider={session.provider} role={session.role} />
      </span>
    </button>
  );
}

// SandboxDot is a project's sandbox state as a dot, named for screen readers
// and in its tooltip.
function SandboxDotMark({ project }: { project: Project }) {
  const { t } = useTranslation("shell");
  const label = t(
    sandboxLabelKey(project.sandbox.state, sandboxBusy(project.sandbox)),
  );
  return (
    <span
      className={`sb-dot dot-${sandboxDot(project.sandbox)}`}
      role="img"
      aria-label={label}
      title={label}
    />
  );
}

// AddButton is the "+" that starts a new session in one project.
function AddButton({
  project,
  onAdd,
}: {
  project: Project;
  onAdd: (projectId: string) => void;
}) {
  const { t } = useTranslation("sidebar");
  const label = t("newSessionIn", { project: project.name });
  return (
    <button
      type="button"
      className="icon-btn sb-add"
      aria-label={label}
      title={label}
      onClick={() => onAdd(project.id)}
    >
      <Icon name="plus" />
    </button>
  );
}

// Chevron is a fold button's mark, turned down while open.
function Chevron({ open }: { open: boolean }) {
  return <Icon name="chevRight" className={open ? "chev open" : "chev"} />;
}

// FoldHeading is a section's heading as its fold button: chevron, label,
// count.
function FoldHeading({
  label,
  count,
  open,
  onToggle,
}: {
  label: string;
  count: number;
  open: boolean;
  onToggle: () => void;
}) {
  return (
    <h2 className="sb-section-h is-fold">
      <button
        type="button"
        className="fold-btn"
        aria-expanded={open}
        onClick={onToggle}
      >
        <Chevron open={open} />
        <span>{label}</span>
        <span className="n">{formatNumber(count)}</span>
      </button>
    </h2>
  );
}

// FoldedHint is what a folded project head hides, the most urgent kind
// only: rows that need the owner, else working ones, else unseen ones.
function FoldedHint({ rows }: { rows: readonly Row[] }) {
  const { t } = useTranslation("sidebar");
  const count = (id: SectionId) =>
    rows.filter((r) => rowSection(r) === id).length;
  const kinds = [
    ["needs", "st-approval", "foldedNeeds"],
    ["working", "st-working", "foldedWorking"],
    ["done", "st-unseen", "foldedUnseen"],
  ] as const;
  for (const [id, cls, key] of kinds) {
    const n = count(id);
    if (n === 0) continue;
    const words = t(key, { count: n, n: formatNumber(n) });
    return (
      <span className={`status ${cls} head-urg`} title={words}>
        <span aria-hidden="true">{formatNumber(n)}</span>
        <span className="sr">{words}</span>
      </span>
    );
  }
  return null;
}

// ProjectHead is a project with sessions in the "By project" grouping: a
// fold button with the badge, name and session count, then (folded) what
// it hides, the sandbox dot and the "+". Without a project it is the head
// of the sessions of unknown projects.
function ProjectHead({
  project,
  rows,
  open,
  onToggle,
  onAdd,
}: {
  project?: Project;
  rows: readonly Row[];
  open: boolean;
  onToggle: () => void;
  onAdd?: (projectId: string) => void;
}) {
  const { t } = useTranslation("sidebar");
  const count = rows.length;
  // The heading holds the fold button only; the dot and the "+" sit beside
  // it, not inside.
  return (
    <div className="sb-proj-head">
      <h2 className="sb-section-h sb-proj-h is-fold">
        <button
          type="button"
          className="fold-btn"
          aria-expanded={open}
          onClick={onToggle}
        >
          <Chevron open={open} />
          {project && (
            <span className="mono-badge" aria-hidden="true">
              {projectBadge(project.name)}
            </span>
          )}
          <span className="nm">{project?.name ?? t("otherProjects")}</span>
          <span
            className="n"
            title={t("sessionCount", { count, n: formatNumber(count) })}
          >
            {formatNumber(count)}
          </span>
        </button>
      </h2>
      {!open && <FoldedHint rows={rows} />}
      {project && <SandboxDotMark project={project} />}
      {project && onAdd && <AddButton project={project} onAdd={onAdd} />}
    </div>
  );
}

// IdleProjects is the projects without sessions, one line each after the
// sections: a project a day old and forty never used stay a short, calm
// list under the work that runs. A click on a line starts a session in it,
// as its "+" does (the "+" is the keyboard's way).
function IdleProjects({
  projects,
  onAdd,
}: {
  projects: Project[];
  onAdd?: (projectId: string) => void;
}) {
  const { t } = useTranslation("sidebar");
  return (
    <section className="sb-section sb-idle" aria-label={t("noSessionsYet")}>
      <h2 className="sb-section-h">
        <span>{t("noSessionsYet")}</span>
        <span className="n">{formatNumber(projects.length)}</span>
      </h2>
      <ul className="sb-plist">
        {projects.map((p) => (
          <li
            key={p.id}
            className={onAdd ? "sb-prow can-add" : "sb-prow"}
            onClick={
              onAdd
                ? (e) => {
                    if (!(e.target as HTMLElement).closest("button"))
                      onAdd(p.id);
                  }
                : undefined
            }
          >
            <span className="mono-badge" aria-hidden="true">
              {projectBadge(p.name)}
            </span>
            <span className="nm">{p.name}</span>
            <SandboxDotMark project={p} />
            {onAdd && <AddButton project={p} onAdd={onAdd} />}
          </li>
        ))}
      </ul>
    </section>
  );
}

// GroupingSwitch is the "By status" / "By project" radio group, two icons
// in the top bar; Left, Right, Up and Down move between the two as in any
// radio group.
function GroupingSwitch({
  grouping,
  onChange,
}: {
  grouping: SidebarGrouping;
  onChange: (g: SidebarGrouping) => void;
}) {
  const { t } = useTranslation("sidebar");
  const options: [SidebarGrouping, string, IconName][] = [
    ["status", t("groupByStatus"), "list"],
    ["project", t("groupByProject"), "folder"],
  ];
  const onKeyDown = (e: ReactKeyboardEvent<HTMLSpanElement>) => {
    if (!["ArrowLeft", "ArrowRight", "ArrowUp", "ArrowDown"].includes(e.key))
      return;
    e.preventDefault();
    const next = grouping === "status" ? "project" : "status";
    onChange(next);
    e.currentTarget
      .querySelector<HTMLElement>(`[data-grouping="${next}"]`)
      ?.focus();
  };
  return (
    <span
      className="seg seg-icons"
      role="radiogroup"
      aria-label={t("groupLabel")}
      onKeyDown={onKeyDown}
    >
      {options.map(([g, label, icon]) => (
        <button
          key={g}
          type="button"
          role="radio"
          data-grouping={g}
          aria-checked={grouping === g}
          aria-label={label}
          title={label}
          tabIndex={grouping === g ? 0 : -1}
          onClick={() => onChange(g)}
        >
          <Icon name={icon} />
        </button>
      ))}
    </span>
  );
}

// RailList is the collapsed sidebar's sessions: the project badge with a dot
// for any row that shows its status word (not showsTime), in the status order.
function RailList({
  sessions,
  projects,
  selectedId,
  onSelect,
}: {
  sessions: SessionSummary[];
  projects: Map<string, Project>;
  selectedId?: string;
  onSelect: (id: string) => void;
}) {
  const { t } = useTranslation("sidebar");
  return (
    <nav className="rail-col rail-list" aria-label={t("railLabel")}>
      {orderSessions(sessions).map((s) => {
        const name = projects.get(s.projectId)?.name ?? "";
        const idle = showsTime(s);
        return (
          <button
            key={s.id}
            type="button"
            className="rail-sess"
            aria-current={s.id === selectedId ? "true" : undefined}
            aria-label={
              idle
                ? t("railSession", { project: name, title: s.title })
                : t("railSessionStatus", {
                    project: name,
                    title: s.title,
                    status: t(statusKey(s.status)),
                  })
            }
            title={s.title}
            onClick={() => onSelect(s.id)}
          >
            <span className="mono-badge" aria-hidden="true">
              {projectBadge(name)}
            </span>
            {!idle && (
              <span
                className={`rail-dot ${statusClass(s.status)}`}
                aria-hidden="true"
              />
            )}
          </button>
        );
      })}
    </nav>
  );
}

// A radio group's unchecked radios (tabindex -1) are reached by arrow keys,
// not Tab: they are not the drawer's first or last stop.
const FOCUSABLE =
  'button:not([disabled]):not([tabindex="-1"]), [href], input:not([disabled]), [tabindex]:not([tabindex="-1"])';

// Sidebar: the wordmark with the search and collapse buttons, New session,
// the grouping and the sessions in their sections; the account at the foot.
// Collapsed (rail) it is a column of icons. On narrow screens it is a drawer
// (drawerOpen), a modal dialog while open. Cmd+K or Ctrl+K opens the search
// from anywhere.
export function Sidebar({
  sessions,
  projects,
  selectedId,
  onSelect,
  onNewSession,
  newSessionOpen = false,
  loaded,
  error,
  grouping = "status",
  onGrouping,
  rail = false,
  onRail,
  narrow = false,
  drawerOpen = false,
  onCloseDrawer,
  onOpenSettings,
  onOpenProjects,
  projectsError = null,
}: {
  sessions: SessionSummary[];
  projects: Project[];
  selectedId?: string;
  onSelect: (id: string) => void;
  // projectId: the project to start in (a project's "+"); without one the
  // new session's own default.
  onNewSession?: (projectId?: string) => void;
  onOpenProjects?: () => void;
  // The project list failed to load: an empty list is not "no projects".
  projectsError?: ErrorCode | null;
  // newSessionOpen marks New session as the view shown.
  newSessionOpen?: boolean;
  loaded: boolean;
  error: ErrorCode | null;
  grouping?: SidebarGrouping;
  onGrouping?: (g: SidebarGrouping) => void;
  // rail: collapsed to the icon column (wide screens only).
  rail?: boolean;
  onRail?: (rail: boolean) => void;
  narrow?: boolean;
  drawerOpen?: boolean;
  onCloseDrawer?: () => void;
  onOpenSettings?: () => void;
}) {
  const { t } = useTranslation("sidebar");
  const [searching, setSearching] = useState(false);
  const folds = useFolds();
  // The cut lists the owner expanded, keyed like the folds; not kept.
  const [more, setMore] = useState<Record<string, boolean>>({});
  const projectOf = new Map(projects.map((p) => [p.id, p]));
  const compact = rail && !narrow;
  const modal = narrow && drawerOpen;
  const aside = useRef<HTMLElement>(null);

  // Capture phase on window: the terminal and the composer must not swallow
  // the shortcut before it gets here.
  useEffect(() => {
    const onKey = (e: KeyboardEvent) => {
      if (!isSearchShortcut(e)) return;
      e.preventDefault();
      e.stopPropagation();
      // A held key repeats keydown: only the first press toggles.
      if (e.repeat) return;
      setSearching((s) => !s);
    };
    window.addEventListener("keydown", onKey, true);
    return () => window.removeEventListener("keydown", onKey, true);
  }, []);

  // The drawer takes focus when it opens.
  useEffect(() => {
    if (!modal) return;
    aside.current?.querySelector<HTMLElement>(FOCUSABLE)?.focus();
  }, [modal]);

  // As a dialog: Escape closes it, Tab stays inside. Keys from the search
  // palette (a portal, outside this element) are not the drawer's.
  const onKeyDown = (e: ReactKeyboardEvent<HTMLElement>) => {
    if (!modal || !aside.current?.contains(e.target as Node)) return;
    if (e.key === "Escape") {
      e.preventDefault();
      onCloseDrawer?.();
      return;
    }
    if (e.key !== "Tab") return;
    const items = [...aside.current.querySelectorAll<HTMLElement>(FOCUSABLE)];
    if (items.length === 0) return;
    const first = items[0];
    const last = items[items.length - 1];
    if (e.shiftKey && document.activeElement === first) {
      e.preventDefault();
      last.focus();
    } else if (!e.shiftKey && document.activeElement === last) {
      e.preventDefault();
      first.focus();
    }
  };

  const select = (id: string) => {
    onSelect(id);
    if (narrow) onCloseDrawer?.();
  };
  const startNew = onNewSession
    ? (projectId?: string) => {
        onNewSession(projectId);
        if (narrow) onCloseDrawer?.();
      }
    : undefined;
  const openProjects = onOpenProjects
    ? () => {
        onOpenProjects();
        if (narrow) onCloseDrawer?.();
      }
    : undefined;
  const settings = onOpenSettings
    ? () => {
        onOpenSettings();
        if (narrow) onCloseDrawer?.();
      }
    : undefined;

  const collapse = (
    <button
      type="button"
      className="icon-btn collapse-btn"
      aria-label={
        narrow ? t("closeSidebar") : compact ? t("expand") : t("collapse")
      }
      aria-pressed={narrow ? undefined : compact}
      aria-controls={narrow ? undefined : SIDEBAR_ID}
      title={narrow ? t("closeSidebar") : compact ? t("expand") : t("collapse")}
      onClick={() => (narrow ? onCloseDrawer?.() : onRail?.(!compact))}
    >
      <Icon name="sidebar" />
    </button>
  );

  // A row: its session, then the sessions it started, indented.
  const rowView = (row: Row, inProject: boolean) => (
    <Fragment key={row.session.id}>
      <SessionRow
        session={row.session}
        project={projectOf.get(row.session.projectId)}
        selected={row.session.id === selectedId}
        onSelect={select}
        inProject={inProject}
        childCount={row.children.length}
      />
      {row.children.map((c) => (
        <SessionRow
          key={c.id}
          session={c}
          selected={c.id === selectedId}
          onSelect={select}
          child
        />
      ))}
    </Fragment>
  );

  // rows is a list cut to its loud rows and the first quiet ones, with
  // "Show N more" below while rows are hidden, "Show less" once expanded.
  const rows = (key: string, list: readonly Row[], inProject = false) => {
    const cut = cutRows(list, selectedId);
    const expanded = more[key] === true;
    const shown = expanded ? list : cut.shown;
    return (
      <>
        {shown.map((r) => rowView(r, inProject))}
        {cut.hidden > 0 && (
          <button
            type="button"
            className="sb-more"
            aria-expanded={expanded}
            onClick={() => setMore((m) => ({ ...m, [key]: !expanded }))}
          >
            {expanded
              ? t("showLess")
              : t("showMore", {
                  count: cut.hidden,
                  n: formatNumber(cut.hidden),
                })}
          </button>
        )}
      </>
    );
  };

  // Pinned rows, above the sections in both groupings, with their project
  // line; the heading does not fold.
  const pinnedSection = (pinned: Row[]) =>
    pinned.length > 0 && (
      <section className="sb-section" aria-label={t("sectionPinned")}>
        <h2 className="sb-section-h">
          <span>{t("sectionPinned")}</span>
          <span className="n">{formatNumber(pinned.length)}</span>
        </h2>
        {rows("pinned", pinned)}
      </section>
    );

  // A foldable section: its heading (the fold button), then while open the
  // region of its rows, named like the section. The heading stays outside
  // the region: the region holds the rows only.
  const foldable = (
    key: string,
    className: string,
    label: string,
    head: ReactNode,
    body: ReactNode,
  ) => (
    <div className={`sb-section ${className}`.trim()} key={key}>
      {head}
      {body !== null && (
        <section className="sb-rows" aria-label={label}>
          {body}
        </section>
      )}
    </div>
  );

  // The settled sessions' shelf at the end, folded until opened.
  const settledSection = (settled: Row[]) => {
    if (settled.length === 0) return null;
    const open = !folds.isFolded("settled", true);
    return foldable(
      "settled",
      "sb-settled",
      t("sectionSettled"),
      <FoldHeading
        label={t("sectionSettled")}
        count={settled.length}
        open={open}
        onToggle={() => folds.toggle("settled", true)}
      />,
      open ? (
        <>
          <p className="sb-empty">{t("settledHint")}</p>
          {rows("settled", settled)}
        </>
      ) : null,
    );
  };

  // Without any project there is nothing to start: say so and point to the
  // projects page (unless the list failed to load; the error shows then).
  const noProjects =
    projects.length === 0 && !projectsError && !error ? (
      <div className="sb-none">
        <p className="sb-empty">{t("noProjects")}</p>
        {openProjects && (
          <button type="button" className="sb-link" onClick={openProjects}>
            {t("addProject")}
          </button>
        )}
      </div>
    ) : null;

  const sectionList = () => {
    if (grouping === "project") {
      const layout = layoutByProject(sessions, projects);
      if (
        layout.projects.length === 0 &&
        layout.pinned.length === 0 &&
        layout.settled.length === 0
      )
        return (
          noProjects ??
          (error ? null : <p className="sb-empty">{t("empty")}</p>)
        );
      const idle = layout.projects.flatMap((g) =>
        g.project && g.sessions.length === 0 ? [g.project] : [],
      );
      return (
        <>
          {pinnedSection(layout.pinned)}
          {layout.projects.map((g) => {
            if (g.sessions.length === 0) return null;
            const key = `project:${g.projectId ?? "other"}`;
            const open = !folds.isFolded(key);
            return foldable(
              key,
              "",
              g.project?.name ?? t("otherProjects"),
              <ProjectHead
                project={g.project}
                rows={g.sessions}
                open={open}
                onToggle={() => folds.toggle(key)}
                onAdd={startNew}
              />,
              open ? rows(key, g.sessions, true) : null,
            );
          })}
          {idle.length > 0 && <IdleProjects projects={idle} onAdd={startNew} />}
          {settledSection(layout.settled)}
        </>
      );
    }
    // By status stays as it was without sessions: New session sits right
    // above, and the centre says "No sessions yet" with its own button.
    const layout = layoutByStatus(sessions);
    return (
      <>
        {pinnedSection(layout.pinned)}
        {SECTION_ORDER.map((id) => {
          const key = `section:${id}`;
          const open = !folds.isFolded(key);
          const list = layout.sections[id];
          return foldable(
            key,
            "",
            t(sectionKeys[id]),
            <FoldHeading
              label={t(sectionKeys[id])}
              count={list.length}
              open={open}
              onToggle={() => folds.toggle(key)}
            />,
            !open ? null : list.length === 0 ? (
              <p className="sb-empty">{t("empty")}</p>
            ) : (
              rows(key, list)
            ),
          );
        })}
        {settledSection(layout.settled)}
      </>
    );
  };

  const searchTitle = t("searchTitle", { shortcut: t(shortcutKey()) });
  return (
    <aside
      ref={aside}
      id={SIDEBAR_ID}
      className="sidebar"
      aria-label={t("label")}
      role={modal ? "dialog" : undefined}
      aria-modal={modal ? true : undefined}
      inert={narrow && !drawerOpen}
      onKeyDown={onKeyDown}
    >
      <div className="sb-top">
        <h1 className={compact ? "sr" : "wordmark"}>
          {t("appName", { ns: "common" })}
        </h1>
        {compact ? (
          collapse
        ) : (
          <span className="sb-top-btns">
            {onGrouping && (
              <GroupingSwitch grouping={grouping} onChange={onGrouping} />
            )}
            <button
              type="button"
              className="icon-btn"
              aria-label={t("search")}
              aria-haspopup="dialog"
              aria-keyshortcuts="Meta+K Control+K"
              title={searchTitle}
              onClick={() => setSearching(true)}
            >
              <Icon name="search" />
            </button>
            {collapse}
          </span>
        )}
      </div>
      {compact ? (
        <>
          <div className="rail-col">
            {startNew && (
              <button
                type="button"
                className="icon-btn"
                aria-label={t("newSession")}
                aria-current={newSessionOpen ? "page" : undefined}
                title={t("newSession")}
                onClick={() => startNew()}
              >
                <Icon name="plus" />
              </button>
            )}
            <button
              type="button"
              className="icon-btn"
              aria-label={t("search")}
              aria-haspopup="dialog"
              aria-keyshortcuts="Meta+K Control+K"
              title={searchTitle}
              onClick={() => setSearching(true)}
            >
              <Icon name="search" />
            </button>
          </div>
          {loaded && (
            <RailList
              sessions={sessions}
              projects={projectOf}
              selectedId={selectedId}
              onSelect={select}
            />
          )}
          <span className="rail-grow" />
          <UserMenu compact onOpenSettings={settings} />
        </>
      ) : (
        <>
          <div className="sb-tools">
            {startNew && (
              <button
                type="button"
                className="nav-row"
                aria-current={newSessionOpen ? "page" : undefined}
                onClick={() => startNew()}
              >
                <span className="plus-disc" aria-hidden="true">
                  <Icon name="plus" />
                </span>
                <span>{t("newSession")}</span>
              </button>
            )}
          </div>
          <nav className="sb-list" aria-label={t("listLabel")}>
            {error && (
              <p className="sb-error" role="alert">
                {t(error, { ns: "errors" })}
              </p>
            )}
            {!loaded && <p className="sb-empty">{t("loading")}</p>}
            {loaded && sectionList()}
          </nav>
          <UserMenu onOpenSettings={settings} />
        </>
      )}
      {searching &&
        createPortal(
          <SearchPalette
            sessions={sessions}
            projects={projects}
            onSelect={select}
            onNewSession={startNew}
            onClose={() => setSearching(false)}
          />,
          document.body,
        )}
    </aside>
  );
}
