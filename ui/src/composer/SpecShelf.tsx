import { useTranslation } from "react-i18next";

import type { SessionSummary } from "../api/types.gen";
import { formatDate } from "../i18n/format";
import { Icon } from "../shell/Icon";

// readySpecs are the project's spec sessions a build can start from: the
// owner approved their plan, and they are not archived (the server would
// take an archived one, but the owner put it away). Newest approval first.
export function readySpecs(
  sessions: readonly SessionSummary[],
  projectId: string | undefined,
): SessionSummary[] {
  return sessions
    .filter(
      (s) =>
        s.projectId === projectId &&
        s.kind === "spec" &&
        !!s.specApprovedAt &&
        !s.archivedAt,
    )
    .sort(
      (a, b) =>
        Date.parse(b.specApprovedAt ?? "") -
          Date.parse(a.specApprovedAt ?? "") || a.id.localeCompare(b.id),
    );
}

// specVersion is the plan's version as the spec session's course counts it;
// undefined while the course has not said.
export function specVersion(s: SessionSummary): number | undefined {
  const v = s.course?.steps.find((st) => st.id === "plan")?.version;
  return v !== undefined && v > 0 ? v : undefined;
}

// specFacts is a ready spec's line under its title: "v3 · approved
// 12.12.2026", the version left out while unknown.
export function useSpecFacts(): (s: SessionSummary) => string {
  const { t } = useTranslation("composer");
  return (s) => {
    const v = specVersion(s);
    const approved = t("specApprovedOn", {
      date: s.specApprovedAt ? formatDate(new Date(s.specApprovedAt)) : "",
    });
    return v === undefined
      ? approved
      : `${t("specVersion", { n: v })}${t("specSeparator")}${approved}`;
  };
}

// SpecShelf lists the project's ready specs under the new session's box,
// above its ideas: "Build from this" puts one into the box as the session's
// spec, again takes it out. None: no shelf.
export function SpecShelf({
  specs,
  picked,
  disabled,
  onPick,
}: {
  specs: readonly SessionSummary[];
  // The spec in the box.
  picked: string | undefined;
  disabled: boolean;
  onPick: (id: string | undefined) => void;
}) {
  const { t } = useTranslation("composer");
  const facts = useSpecFacts();
  if (specs.length === 0) return null;
  return (
    <section className="ideas spec-shelf" aria-label={t("readySpecs")}>
      <h3 className="ideas-h">
        <span>{t("readySpecs")}</span>
        <span className="ideas-hint">{t("readySpecsHint")}</span>
      </h3>
      <ul className="idea-list">
        {specs.map((s) => {
          const on = s.id === picked;
          return (
            <li
              key={s.id}
              className={on ? "idea-row spec-row on" : "idea-row spec-row"}
            >
              <Icon name="map" className="spec-row-ic" />
              <span className="spec-row-tx">
                <span className="spec-row-t">{s.title}</span>
                <span className="spec-row-d">{facts(s)}</span>
              </span>
              <button
                type="button"
                className="btn sm idea-take"
                aria-pressed={on}
                aria-description={s.title}
                disabled={disabled}
                onClick={() => onPick(on ? undefined : s.id)}
              >
                {t(on ? "specInBox" : "specBuild")}
              </button>
            </li>
          );
        })}
      </ul>
    </section>
  );
}

// SpecChip is the picked spec at the top of the box, with its remove button.
export function SpecChip({
  spec,
  disabled,
  onRemove,
}: {
  spec: SessionSummary;
  disabled: boolean;
  onRemove: () => void;
}) {
  const { t } = useTranslation("composer");
  const facts = useSpecFacts();
  return (
    <div className="spec-attach">
      <Icon name="map" />
      <span className="spec-attach-t" title={spec.title}>
        {t("fromSpecChip", { title: spec.title })}
      </span>
      <span className="spec-attach-v">{facts(spec)}</span>
      <button
        type="button"
        className="spec-attach-x"
        aria-label={t("fromSpecRemove", { title: spec.title })}
        title={t("fromSpecRemove", { title: spec.title })}
        disabled={disabled}
        onClick={onRemove}
      >
        <Icon name="x" />
      </button>
    </div>
  );
}
