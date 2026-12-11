import { useId, useState } from "react";
import { useTranslation } from "react-i18next";

import type { Project } from "../api/types.gen";
import { formatNumber } from "../i18n/format";
import { Icon } from "../shell/Icon";
import { ProjectBadge } from "../shell/ProjectBadge";

// ProjectPicker is the dialog's Projects field: every project as a checkbox
// under a filter over its name and its repositories' owner/name. Select and
// Clear act on the projects the filter leaves. With no filter the selected
// ones come first, in the order they had when the filter was last empty: a
// list that moves under the pointer picks the wrong one. value keeps the
// projects' own order.
export function ProjectPicker({
  projects,
  value,
  onChange,
  error,
  hidden = 0,
}: {
  projects: readonly Project[];
  // How many projects are not offered (scratch ones): an empty list says so.
  hidden?: number;
  value: readonly string[];
  onChange: (ids: string[]) => void;
  // The server refused the selection: said under the list.
  error?: string;
}) {
  const { t } = useTranslation("schedules");
  const labelId = useId();
  const [query, setQuery] = useState("");
  const [first, setFirst] = useState<ReadonlySet<string>>(() => new Set(value));
  const q = query.trim().toLocaleLowerCase("en-CH");
  const has = (text: string) => text.toLocaleLowerCase("en-CH").includes(q);
  const shown = projects.filter(
    (p) => q === "" || has(p.name) || p.repos.some((r) => has(r.fullName)),
  );
  const rows =
    q === ""
      ? [
          ...shown.filter((p) => first.has(p.id)),
          ...shown.filter((p) => !first.has(p.id)),
        ]
      : shown;
  const selected = new Set(value);
  const commit = (ids: ReadonlySet<string>) =>
    onChange(projects.filter((p) => ids.has(p.id)).map((p) => p.id));
  const toggle = (id: string) => {
    const next = new Set(selected);
    if (!next.delete(id)) next.add(id);
    commit(next);
  };
  const setShown = (on: boolean) => {
    const next = new Set(selected);
    for (const p of shown) {
      if (on) next.add(p.id);
      else next.delete(p.id);
    }
    commit(next);
  };
  const names = projects.filter((p) => selected.has(p.id)).map((p) => p.name);
  return (
    <div className="field">
      <div className="sch-label">
        <span className="label" id={labelId}>
          {t("projects")}
        </span>
        <span className="sch-count" aria-live="polite">
          {t("selectedCount", {
            n: formatNumber(names.length),
            total: formatNumber(projects.length),
          })}
        </span>
      </div>
      <div className="sch-picker" role="group" aria-labelledby={labelId}>
        <div className="sch-picker-top">
          <Icon name="search" />
          <input
            type="text"
            value={query}
            onChange={(e) => {
              const next = e.target.value;
              // The filter is cleared: what is selected now comes first.
              if (next.trim() === "" && q !== "") setFirst(new Set(value));
              setQuery(next);
            }}
            placeholder={t("filterPlaceholder")}
            aria-label={t("filterLabel")}
            autoComplete="off"
            spellCheck={false}
          />
          <button
            type="button"
            className="sch-link"
            disabled={shown.length === 0}
            onClick={() => setShown(true)}
          >
            {q === ""
              ? t("selectAll")
              : t("selectShown", { n: formatNumber(shown.length) })}
          </button>
          <button
            type="button"
            className="sch-link"
            disabled={shown.length === 0}
            onClick={() => setShown(false)}
          >
            {t(q === "" ? "clear" : "clearShown")}
          </button>
        </div>
        <div className="sch-picker-list">
          {rows.length === 0 && (
            <p className="sch-picker-empty" role="status">
              {t(
                projects.length > 0
                  ? "noMatch"
                  : hidden > 0
                    ? "onlyScratch"
                    : "noProjectsYet",
              )}
            </p>
          )}
          {rows.map((p) => (
            <label key={p.id} className="check sch-opt">
              <input
                type="checkbox"
                checked={selected.has(p.id)}
                onChange={() => toggle(p.id)}
              />
              <span className="box" aria-hidden="true">
                <Icon name="check" />
              </span>
              <ProjectBadge project={p} />
              <span className="nm">{p.name}</span>
              <span className="repo">
                {p.repos.length === 0
                  ? t("noRepo")
                  : p.repos.map((r) => r.fullName).join(t("listSeparator"))}
              </span>
            </label>
          ))}
        </div>
        <div className="sch-picker-sum">
          {names.length > 0 ? names.join(t("listSeparator")) : t("pickOne")}
        </div>
      </div>
      {error ? (
        <span className="err" role="alert">
          {error}
        </span>
      ) : (
        <span className="hint">{t("projectsHint")}</span>
      )}
    </div>
  );
}
