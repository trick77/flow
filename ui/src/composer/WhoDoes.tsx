import { useTranslation } from "react-i18next";

import type { AgentCatalog, Provider } from "../api/types.gen";
import { formatList } from "../i18n/format";
import { SEP } from "../i18n/middot";
import { anyModelLabel, type Choice, modelLabel } from "./catalog";

// What a composition's subagents do in a build from a spec. The others are
// left out: the plan is checked already, exploring is only a help.
const DOES = {
  implementer: "whoBuilds",
  "code-reviewer": "whoReviews",
  "acceptance-reviewer": "whoAccepts",
} as const;

// WhoDoes says which model does what in the session the form would start.
export function WhoDoes({
  catalog,
  choice,
  spec,
}: {
  catalog: AgentCatalog;
  choice: Choice;
  spec: boolean;
}) {
  const { t } = useTranslation("composer");
  const { composition, model } = choice;
  const name = (r: { provider?: Provider; model: string }) =>
    r.provider
      ? modelLabel(catalog, r.provider, r.model)
      : anyModelLabel(catalog, r.model);
  const parts: string[] = [];
  if (composition) {
    parts.push(t("whoOrchestrates", { model: name(composition.orchestrator) }));
    for (const s of composition.subagents) {
      if (s.name in DOES)
        parts.push(t(DOES[s.name as keyof typeof DOES], { model: name(s) }));
    }
  } else if (spec) {
    parts.push(t("whoPlans", { model: model.label }));
    if (model.specReviewers?.length)
      parts.push(
        t("whoChecksPlan", { models: formatList(model.specReviewers) }),
      );
  } else {
    parts.push(t("whoBuilds", { model: model.label }), t("whoOnRequest"));
  }
  return (
    <p className="comp-note who-does">
      {parts.map((p, i) => (
        <span key={p}>
          {i > 0 && SEP}
          <span className="who-part">{p}</span>
        </span>
      ))}
    </p>
  );
}
