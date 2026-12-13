import { useTranslation } from "react-i18next";

import type { Provider } from "../api/types.gen";

const names = {
  claude: "agentClaude",
  opencode: "agentOpencode",
} as const satisfies Record<Provider, unknown>;

// The compositions' ids in the agent catalog.
export const ORCHESTRATED = "orchestrated";
export const ORCHESTRATED_OPENCODE = "orchestrated-opencode";
export const ORCHESTRATED_MIMO = "orchestrated-mimo";

// agentName is the full name of a session's agent.
export function useAgentName(): (provider: Provider) => string {
  const { t } = useTranslation("common");
  return (provider) => t(names[provider] ?? names.claude);
}

// useCompositionName gives a composition's name by its id; an orchestrator
// without one is from before there were two.
export function useCompositionName(): (id: string | undefined) => string {
  const { t } = useTranslation("common");
  return (id) => {
    switch (id || ORCHESTRATED) {
      case ORCHESTRATED:
        return t("agentOrchestratedClaude");
      case ORCHESTRATED_OPENCODE:
        return t("agentOrchestrated");
      case ORCHESTRATED_MIMO:
        return t("agentOrchestratedMimo");
      default:
        return t("agentOrchestratedOther", { id });
    }
  };
}
