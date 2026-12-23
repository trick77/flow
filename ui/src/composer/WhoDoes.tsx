import { useTranslation } from "react-i18next";

import type { AgentCatalog, Provider } from "../api/types.gen";
import { SEP } from "../i18n/middot";
import { anyModelLabel, type Choice, modelLabel } from "./catalog";

// What a composition's subagents do in a build from a spec. The others are
// left out: the plan is checked already, exploring is only a help.
const DOES = {
  implementer: "whoBuilds",
  "code-reviewer": "whoReviews",
  "acceptance-reviewer": "whoAccepts",
} as const;

// WhoDoes says which model does what in the orchestrated build the form
// would start; a session on one model gets no line.
export function WhoDoes({
  catalog,
  choice,
}: {
  catalog: AgentCatalog;
  choice: Choice;
}) {
  const { t } = useTranslation("composer");
  const { composition } = choice;
  if (!composition) return null;
  const name = (r: { provider?: Provider; model: string }) =>
    r.provider
      ? modelLabel(catalog, r.provider, r.model)
      : anyModelLabel(catalog, r.model);
  const parts: string[] = [
    t("whoOrchestrates", { model: name(composition.orchestrator) }),
  ];
  for (const s of composition.subagents) {
    if (s.name in DOES)
      parts.push(t(DOES[s.name as keyof typeof DOES], { model: name(s) }));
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
