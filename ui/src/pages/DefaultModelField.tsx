import { Fragment } from "react";
import { useTranslation } from "react-i18next";

import type { AgentCatalog, CompositionRole } from "../api/types.gen";
import {
  anyModelLabel,
  compositionOf,
  effortKeys,
  modelLabel,
  useAgentName,
  useKnownCatalog,
} from "../composer";
import { useCompositionName } from "../shell/agents";

// useModelNames names each model of the catalog once, as the pickers do: the
// model, then the agent of the first provider listing it; "(not available)"
// when no available provider offers it (a start preselects a stored id from
// the first available provider that offers it). In the catalog's order.
function useModelNames(catalog: AgentCatalog | undefined): Map<string, string> {
  const { t } = useTranslation("settings");
  const agentName = useAgentName();
  const providers = catalog?.providers ?? [];
  const offered = new Set(
    providers
      .filter((p) => p.available)
      .flatMap((p) => p.models.map((m) => m.id)),
  );
  const names = new Map<string, string>();
  for (const p of providers) {
    for (const m of p.models) {
      if (names.has(m.id)) continue;
      const name = t("defaultModelOf", {
        model: m.label,
        agent: agentName(p.provider),
      });
      names.set(
        m.id,
        offered.has(m.id)
          ? name
          : t("defaultModelUnavailable", { model: name }),
      );
    }
  }
  return names;
}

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
  const compositionName = useCompositionName();
  const modelNames = useModelNames(catalog);

  const providers = catalog?.providers ?? [];
  const listed = new Set(modelNames.keys());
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
      {[...modelNames].map(([id, name]) => (
        <option key={id} value={id}>
          {name}
        </option>
      ))}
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
// option for it does: noneLabel for none, "(not in the catalog)" for one it
// does not know.
export function useDefaultModelLabel(): (
  value: string,
  noneLabel: string,
) => string {
  const { t } = useTranslation("settings");
  const catalog = useKnownCatalog();
  const compositionName = useCompositionName();
  const modelNames = useModelNames(catalog);
  return (value, noneLabel) => {
    if (value === "") return noneLabel;
    const model = modelNames.get(value);
    if (model !== undefined) return model;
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
        <Fragment key={`${s.name}/${s.provider ?? ""}/${s.model}`}>
          <dt>{s.name}</dt>
          <dd>{role(s)}</dd>
        </Fragment>
      ))}
    </dl>
  );
}
