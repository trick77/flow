import {
  Fragment,
  useEffect,
  useId,
  useMemo,
  useRef,
  useState,
  type KeyboardEvent,
  type ReactNode,
} from "react";
import { useTranslation } from "react-i18next";

import type { Project, ProjectRepo, SessionSummary } from "../api/types.gen";
import { matches } from "../composer/Picker";
import { CHIP_MAX } from "../composer/RepoChoice";
import { formatNumber } from "../i18n/format";
import { Icon } from "../shell/Icon";
import { ProjectBadge } from "../shell/ProjectBadge";
import { listboxKey } from "../shell/listbox";
import { repoName } from "../shell/repos";
import { byLastUse, nest, shelved } from "./group";
import { isScratch } from "./scratch";

// How many projects the empty query's Recent group lists; with no more
// projects than that, All lists them alone.
const RECENT = 5;

interface Group {
  // Part of each option's key: the same project in Recent and All is two
  // options.
  key: string;
  heading?: string;
  projects: Project[];
}

// An option without a project is the scratch entry. repos: the repositories
// the session gets, on a line below their project's.
interface Option {
  key: string;
  project?: Project;
  repos?: readonly ProjectRepo[];
}

const named = (value: string, query: string) =>
  matches({ value, label: value }, query);
const findsRepo = (r: ProjectRepo, query: string) =>
  named(repoName(r.fullName), query);

// repoOptions is the lines below a project: with a query that names not the
// project but some of its repositories, those alone.
function repoOptions(p: Project, key: string, query: string): Option[] {
  if (p.repos.length < 2) return [];
  const one = (r: ProjectRepo) => ({
    key: `${key}:${r.id}`,
    project: p,
    repos: [r],
  });
  const few = p.repos.length <= CHIP_MAX;
  if (query !== "" && !(few && named(p.name, query))) {
    return p.repos.filter((r) => findsRepo(r, query)).map(one);
  }
  if (!few) return [];
  return [
    ...p.repos.map(one),
    { key: `${key}:all`, project: p, repos: p.repos },
  ];
}

const SCRATCH = "scratch";

// ProjectLauncher is New session's popup: a search field and the projects
// to start the session in, Recent first (projects with sessions, last used
// first), then all of them by name (the recent ones again: the A to Z list
// stays complete). A query leaves one flat list in order of last use. Up
// and Down move the active option, Enter or a click picks it (onPick),
// Escape or Tab closes (onClose). With onScratch the last option, whatever
// the query, starts in a new empty project. A project with several
// repositories has them below it, once in the list, and all of them as one
// option: picked there, the form asks no more. More than CHIP_MAX show only
// where a query finds them.
export function ProjectLauncher({
  projects,
  used,
  initialProjectId,
  sessions,
  onPick,
  onScratch,
  onClose,
  className,
}: {
  projects: readonly Project[];
  used: ReadonlyMap<string, number>;
  // The project whose option is active on open (the selected session's).
  initialProjectId?: string;
  sessions: readonly SessionSummary[];
  onPick: (projectId: string, repoIds?: string[]) => void;
  onScratch?: () => void;
  onClose: () => void;
  className?: string;
}) {
  const { t } = useTranslation("sidebar");
  const id = useId();
  const listId = `${id}-list`;
  const optionId = (i: number) => `${id}-opt-${i}`;
  const headingId = (key: string) => `${id}-h-${key}`;
  const input = useRef<HTMLInputElement>(null);
  const [query, setQuery] = useState("");

  // Open main rows per project: neither shelved nor archived, as the
  // grouping by project counts them (a spec under its build is no row).
  const open = useMemo(() => {
    const onShelf = shelved(sessions);
    const out = new Map<string, number>();
    for (const { session: s } of nest(sessions)) {
      if (onShelf(s) || s.archivedAt) continue;
      out.set(s.projectId, (out.get(s.projectId) ?? 0) + 1);
    }
    return out;
  }, [sessions]);

  const groups = useMemo<Group[]>(() => {
    const byUse = byLastUse(projects, used);
    if (query.trim() === "") {
      const all: Group = {
        key: "all",
        heading: t("launcherAll"),
        projects: [...projects].sort((a, b) => a.name.localeCompare(b.name)),
      };
      // Recent and its threshold leave scratch projects out; All keeps them.
      const standard = byUse.filter((p) => !isScratch(p));
      const recent =
        standard.length > RECENT
          ? standard.filter((p) => used.has(p.id)).slice(0, RECENT)
          : [];
      return recent.length > 0
        ? [
            { key: "recent", heading: t("launcherRecent"), projects: recent },
            all,
          ]
        : [all];
    }
    return [
      {
        key: "match",
        // Projects the query names come before those it only finds a
        // repository of.
        projects: [
          ...byUse.filter((p) => named(p.name, query)),
          ...byUse.filter(
            (p) =>
              !named(p.name, query) &&
              p.repos.length > 1 &&
              p.repos.some((r) => findsRepo(r, query)),
          ),
        ],
      },
    ];
  }, [projects, used, query, t]);

  // The options as rendered, flat. The active one is kept by its key, not
  // its index: a live update that reorders Recent must not move the
  // highlight to another project. A key gone falls back to the first.
  const asked = query.trim();
  const listed = new Set<string>();
  const byGroup: Option[][] = groups.map((g) =>
    g.projects.flatMap((p) => {
      const key = `${g.key}:${p.id}`;
      const again = listed.has(p.id);
      listed.add(p.id);
      return [
        { key, project: p },
        ...(again ? [] : repoOptions(p, key, asked)),
      ];
    }),
  );
  const found = byGroup.flat();
  const options = onScratch ? [...found, { key: SCRATCH }] : found;
  const [activeKey, setActiveKey] = useState<string | null>(
    () => found.find((o) => o.project?.id === initialProjectId)?.key ?? null,
  );
  // None is active (-1) while no project matches, until an arrow key or the
  // pointer moves to the scratch entry: Enter after a mistyped name must not
  // make a project.
  // A query that names only a repository starts on it, not on its project.
  const first =
    asked !== "" && found[0]?.project && !named(found[0].project.name, asked)
      ? 1
      : 0;
  const picked = options.findIndex((o) => o.key === activeKey);
  const current = picked >= 0 ? picked : found.length > 0 ? first : -1;
  const activeId = current >= 0 ? optionId(current) : undefined;

  useEffect(() => {
    input.current?.focus({ preventScroll: true });
  }, []);
  // The active option stays in view.
  useEffect(() => {
    if (activeId) {
      document.getElementById(activeId)?.scrollIntoView?.({ block: "nearest" });
    }
  }, [activeId]);

  const pick = (p: Project, repos?: readonly ProjectRepo[]) =>
    onPick(
      p.id,
      repos?.map((r) => r.id),
    );
  const onKeyDown = (e: KeyboardEvent<HTMLInputElement>) => {
    const took = listboxKey(e, {
      count: options.length,
      current,
      onActive: (i) => setActiveKey(options[i].key),
      onPick: (i) => {
        const o = options[i];
        if (o.project) pick(o.project, o.repos);
        else onScratch?.();
      },
      onClose,
    });
    if (!took && e.key === "Tab") onClose();
  };

  // Each group's first index in options.
  const starts = groups.map((_, gi) =>
    byGroup.slice(0, gi).reduce((n, g) => n + g.length, 0),
  );
  const optionsOf = (gi: number): ReactNode =>
    byGroup[gi].map(({ key, project: p, repos }, oi) => {
      if (!p) return null;
      const i = starts[gi] + oi;
      if (repos) {
        const one = repos.length === 1;
        const label = one
          ? repoName(repos[0].fullName)
          : repos.length === 2
            ? t("launcherBothRepos")
            : t("launcherAllRepos", { n: formatNumber(repos.length) });
        return (
          <li
            key={key}
            id={optionId(i)}
            role="option"
            aria-selected={i === current}
            // Its project stands above it, for the eye alone.
            aria-label={`${p.name}: ${label}`}
            title={one ? repos[0].fullName : undefined}
            className={i === current ? "opt repo active" : "opt repo"}
            onMouseMove={() => i !== current && setActiveKey(key)}
            onClick={() => pick(p, repos)}
          >
            <span className="grow">
              <span className={one ? "t mono" : "t"}>{label}</span>
            </span>
          </li>
        );
      }
      const n = open.get(p.id) ?? 0;
      return (
        <li
          key={key}
          id={optionId(i)}
          role="option"
          aria-selected={i === current}
          title={p.name}
          className={i === current ? "opt active" : "opt"}
          onMouseMove={() => i !== current && setActiveKey(key)}
          onClick={() => pick(p)}
        >
          <ProjectBadge project={p} />
          <span className="grow">
            <span className="t">{p.name}</span>
            {n > 0 && (
              <span className="d">
                {t("launcherOpen", { count: n, n: formatNumber(n) })}
              </span>
            )}
          </span>
        </li>
      );
    });

  return (
    <div
      className={["pop", "pop-find", "launcher", className]
        .filter(Boolean)
        .join(" ")}
      role="dialog"
      aria-label={t("launcherLabel")}
      // Focus stays in the search field on a click anywhere in the popup (a
      // heading, the padding); an option's click still picks.
      onMouseDown={(e) => {
        if (!(e.target instanceof HTMLInputElement)) e.preventDefault();
      }}
    >
      <div className="pop-search">
        <Icon name="search" />
        <input
          ref={input}
          type="text"
          role="combobox"
          aria-label={t("launcherLabel")}
          aria-expanded={options.length > 0}
          aria-controls={listId}
          aria-autocomplete="list"
          aria-activedescendant={activeId}
          placeholder={t("launcherPlaceholder")}
          autoComplete="off"
          spellCheck={false}
          value={query}
          onChange={(e) => {
            setQuery(e.target.value);
            setActiveKey(null);
          }}
          onKeyDown={onKeyDown}
        />
      </div>
      {found.length === 0 && (
        <p className="pop-empty" role="status">
          {t("launcherNone")}
        </p>
      )}
      <div
        className="launcher-list"
        role="listbox"
        id={listId}
        aria-label={t("launcherLabel")}
      >
        <ul className="pop-list" role="presentation">
          {groups.map((g, gi) =>
            g.heading ? (
              g.projects.length > 0 && (
                <li key={g.key} role="presentation">
                  <div className="pop-h" id={headingId(g.key)}>
                    {g.heading}
                  </div>
                  <ul role="group" aria-labelledby={headingId(g.key)}>
                    {optionsOf(gi)}
                  </ul>
                </li>
              )
            ) : (
              <Fragment key={g.key}>{optionsOf(gi)}</Fragment>
            ),
          )}
        </ul>
        {onScratch && (
          <ul className="pop-list launcher-foot" role="presentation">
            <li
              id={optionId(found.length)}
              role="option"
              aria-selected={current === found.length}
              className={current === found.length ? "opt active" : "opt"}
              onMouseMove={() =>
                current !== found.length && setActiveKey(SCRATCH)
              }
              onClick={onScratch}
            >
              <Icon name="plus" />
              <span className="grow">
                <span className="t">{t("launcherScratch")}</span>
                <span className="d">{t("launcherScratchHint")}</span>
              </span>
            </li>
          </ul>
        )}
      </div>
    </div>
  );
}
