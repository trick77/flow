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

import type { Project, SessionSummary } from "../api/types.gen";
import { matches } from "../composer/Picker";
import { formatNumber } from "../i18n/format";
import { Icon } from "../shell/Icon";
import { ProjectBadge } from "../shell/ProjectBadge";
import { byLastUse, isSettled } from "./group";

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

interface Option {
  key: string;
  project: Project;
}

// ProjectLauncher is New session's popup: a search field and the projects
// to start the session in, Recent first (projects with sessions, last used
// first), then all of them by name (the recent ones again: the A to Z list
// stays complete). A query leaves one flat list in order of last use. Up
// and Down move the active option, Enter or a click picks it (onPick),
// Escape or Tab closes (onClose).
export function ProjectLauncher({
  projects,
  used,
  initialProjectId,
  sessions,
  onPick,
  onClose,
  className,
}: {
  projects: readonly Project[];
  used: ReadonlyMap<string, number>;
  // The project whose option is active on open (the selected session's).
  initialProjectId?: string;
  sessions: readonly SessionSummary[];
  onPick: (projectId: string) => void;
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

  // Open sessions per project: neither settled nor archived, as the
  // grouping by project counts them.
  const open = useMemo(() => {
    const out = new Map<string, number>();
    for (const s of sessions) {
      if (isSettled(s) || s.archivedAt) continue;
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
      const recent =
        projects.length > RECENT
          ? byUse.filter((p) => used.has(p.id)).slice(0, RECENT)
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
        projects: byUse.filter((p) =>
          matches({ value: p.id, label: p.name }, query),
        ),
      },
    ];
  }, [projects, used, query, t]);

  // The options as rendered, flat. The active one is kept by its key, not
  // its index: a live update that reorders Recent must not move the
  // highlight to another project. A key gone falls back to the first.
  const options: Option[] = groups.flatMap((g) =>
    g.projects.map((p) => ({ key: `${g.key}:${p.id}`, project: p })),
  );
  const [activeKey, setActiveKey] = useState<string | null>(
    () => options.find((o) => o.project.id === initialProjectId)?.key ?? null,
  );
  const current = Math.max(
    options.findIndex((o) => o.key === activeKey),
    0,
  );
  const activeId = options.length > 0 ? optionId(current) : undefined;

  useEffect(() => {
    input.current?.focus({ preventScroll: true });
  }, []);
  // The active option stays in view.
  useEffect(() => {
    if (activeId) {
      document.getElementById(activeId)?.scrollIntoView?.({ block: "nearest" });
    }
  }, [activeId]);

  const onKeyDown = (e: KeyboardEvent<HTMLInputElement>) => {
    switch (e.key) {
      case "ArrowDown":
      case "ArrowUp": {
        e.preventDefault();
        if (options.length === 0) return;
        const step = e.key === "ArrowDown" ? 1 : -1;
        setActiveKey(
          options[(current + step + options.length) % options.length].key,
        );
        return;
      }
      case "Enter": {
        if (e.nativeEvent.isComposing) return;
        e.preventDefault();
        const o = options[current];
        if (o) onPick(o.project.id);
        return;
      }
      case "Escape":
        e.preventDefault();
        e.stopPropagation();
        onClose();
        return;
      case "Tab":
        onClose();
        return;
    }
  };

  // Each group's first index in options.
  const starts = groups.map((_, gi) =>
    groups.slice(0, gi).reduce((n, g) => n + g.projects.length, 0),
  );
  const optionsOf = (g: Group, gi: number): ReactNode =>
    g.projects.map((p, pi) => {
      const i = starts[gi] + pi;
      const key = `${g.key}:${p.id}`;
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
          onClick={() => onPick(p.id)}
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
      {options.length === 0 && (
        <p className="pop-empty" role="status">
          {t("launcherNone")}
        </p>
      )}
      <ul
        className="pop-list"
        role="listbox"
        id={listId}
        aria-label={t("launcherLabel")}
      >
        {groups.map((g, gi) =>
          g.heading ? (
            g.projects.length > 0 && (
              <li key={g.key} role="presentation">
                <div className="pop-h" id={headingId(g.key)}>
                  {g.heading}
                </div>
                <ul role="group" aria-labelledby={headingId(g.key)}>
                  {optionsOf(g, gi)}
                </ul>
              </li>
            )
          ) : (
            <Fragment key={g.key}>{optionsOf(g, gi)}</Fragment>
          ),
        )}
      </ul>
    </div>
  );
}
