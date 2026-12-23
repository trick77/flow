import { useTranslation } from "react-i18next";

import type { SessionSummary } from "../api/types.gen";
import { Icon } from "../shell/Icon";
import { useSpecFacts } from "../shell/specs";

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
        <span className="ideas-badge" aria-hidden="true">
          <Icon name="sheet" />
        </span>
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

// SpecChip is the picked spec at the top of the box, with its remove button:
// the one a build starts from, or (revise) the built one a revision is for.
export function SpecChip({
  spec,
  revise = false,
  disabled,
  onRemove,
}: {
  spec: SessionSummary;
  revise?: boolean;
  disabled: boolean;
  onRemove: () => void;
}) {
  const { t } = useTranslation("composer");
  const facts = useSpecFacts();
  const remove = t(revise ? "reviseRemove" : "fromSpecRemove", {
    title: spec.title,
  });
  return (
    <div className="spec-attach">
      <Icon name="sheet" />
      <span className="spec-attach-t" title={spec.title}>
        {t(revise ? "reviseChip" : "fromSpecChip", { title: spec.title })}
      </span>
      <span className="spec-attach-v">{facts(spec)}</span>
      <button
        type="button"
        className="spec-attach-x"
        aria-label={remove}
        title={remove}
        disabled={disabled}
        onClick={onRemove}
      >
        <Icon name="x" />
      </button>
    </div>
  );
}
