import { Fragment } from "react";
import { useTranslation } from "react-i18next";

import type { CompositionRole } from "../api/types.gen";
import {
  anyModelLabel,
  compositionOf,
  effortKeys,
  modelLabel,
  useAgentName,
  useKnownCatalog,
} from "../composer";
import { useCompositionName } from "../shell/AgentPill";

// DefaultModelSelect picks a stored default model: a model of the catalog
// (stored as its bare id, no provider), a composition, or none. A stored value
// the catalog does not know stays an option, so a save keeps it; before a
// catalog has loaded it shows as its bare id.
export function DefaultModelSelect({
  id,
  className = "input select",
  noneLabel,
  value,
  disabled,
  "aria-label": ariaLabel,
  "aria-describedby": describedBy,
  onChange,
}: {
  id?: string;
  className?: string;
  noneLabel: string;
  value: string;
  disabled?: boolean;
  "aria-label"?: string;
  "aria-describedby"?: string;
  onChange: (value: string) => void;
}) {
  const { t } = useTranslation("settings");
  const catalog = useKnownCatalog();
  const agentName = useAgentName();
  const compositionName = useCompositionName();

  const providers = catalog?.providers ?? [];
  // A start preselects a stored id from the first available provider that
  // offers it: it is unavailable only when none does.
  const offered = new Set(
    providers
      .filter((p) => p.available)
      .flatMap((p) => p.models.map((m) => m.id)),
  );
  const listed = new Set<string>();
  const groups = providers.flatMap((p) => {
    const models = p.models.filter((m) => {
      if (listed.has(m.id)) return false;
      listed.add(m.id);
      return true;
    });
    if (models.length === 0) return [];
    return [
      <optgroup key={p.provider} label={agentName(p.provider)}>
        {models.map((m) => (
          <option key={m.id} value={m.id}>
            {offered.has(m.id)
              ? m.label
              : t("defaultModelUnavailable", { model: m.label })}
          </option>
        ))}
      </optgroup>,
    ];
  });
  const compositions = providers.flatMap((p) =>
    (p.compositions ?? []).filter((c) => {
      if (listed.has(c.id)) return false;
      listed.add(c.id);
      return true;
    }),
  );
  const unlisted = value !== "" && !listed.has(value);

  return (
    <select
      id={id}
      className={className}
      value={value}
      disabled={disabled}
      aria-label={ariaLabel}
      aria-describedby={describedBy}
      onChange={(e) => onChange(e.target.value)}
    >
      <option value="">{noneLabel}</option>
      {groups}
      {compositions.map((c) => {
        const name = compositionName(c.id);
        return (
          <option key={c.id} value={c.id}>
            {c.available ? name : t("defaultModelUnavailable", { model: name })}
          </option>
        );
      })}
      {unlisted && (
        <option value={value}>
          {catalog ? t("defaultModelUnknown", { model: value }) : value}
        </option>
      )}
    </select>
  );
}

// useDefaultModelLabel names a stored default model as DefaultModelSelect's
// option for it does: noneLabel for none, "(not available)" for one no
// available provider offers, "(not in the catalog)" for one it does not know.
export function useDefaultModelLabel(): (
  value: string,
  noneLabel: string,
) => string {
  const { t } = useTranslation("settings");
  const catalog = useKnownCatalog();
  const compositionName = useCompositionName();
  return (value, noneLabel) => {
    if (value === "") return noneLabel;
    const providers = catalog?.providers ?? [];
    for (const p of providers) {
      const m = p.models.find((x) => x.id === value);
      if (!m) continue;
      const offered = providers.some(
        (q) => q.available && q.models.some((x) => x.id === value),
      );
      return offered
        ? m.label
        : t("defaultModelUnavailable", { model: m.label });
    }
    const c = compositionOf(catalog, value);
    if (c) {
      const name = compositionName(c.id);
      return c.available ? name : t("defaultModelUnavailable", { model: name });
    }
    return catalog ? t("defaultModelUnknown", { model: value }) : value;
  };
}

// CompositionList is a chosen composition's make-up, read-only; nothing for
// a value that is no composition.
export function CompositionList({ value }: { value: string }) {
  const { t } = useTranslation("settings");
  const catalog = useKnownCatalog();
  const composition = compositionOf(catalog, value);
  if (!composition) return null;

  const role = (r: CompositionRole) => {
    const model = r.provider
      ? modelLabel(catalog, r.provider, r.model)
      : anyModelLabel(catalog, r.model);
    return r.effort
      ? t("compositionEffort", {
          model,
          effort: t(effortKeys[r.effort], { ns: "composer" }),
        })
      : model;
  };

  return (
    <dl className="composition" aria-label={t("compositionLabel")}>
      <dt>{t("roleOrchestrator")}</dt>
      <dd>{role(composition.orchestrator)}</dd>
      {composition.subagents.map((s) => (
        <Fragment key={s.name}>
          <dt>{s.name}</dt>
          <dd>{role(s)}</dd>
        </Fragment>
      ))}
    </dl>
  );
}

// DefaultModelField is DefaultModelSelect with its label and hint; a chosen
// composition shows its make-up read-only.
export function DefaultModelField({
  id,
  label,
  hint,
  noneLabel,
  value,
  disabled,
  onChange,
}: {
  id: string;
  label: string;
  hint: string;
  noneLabel: string;
  value: string;
  disabled?: boolean;
  onChange: (value: string) => void;
}) {
  const hintId = `${id}-hint`;
  return (
    <div className="field">
      <label htmlFor={id}>{label}</label>
      <DefaultModelSelect
        id={id}
        noneLabel={noneLabel}
        value={value}
        disabled={disabled}
        aria-describedby={hintId}
        onChange={onChange}
      />
      <span className="hint" id={hintId}>
        {hint}
      </span>
      <CompositionList value={value} />
    </div>
  );
}
