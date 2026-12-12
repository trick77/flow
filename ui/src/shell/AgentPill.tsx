import { useTranslation } from "react-i18next";

import type { Provider, SessionRole } from "../api/types.gen";

const names = {
  claude: { long: "agentClaude", short: "agentClaudeShort", cls: "prov-cc" },
  opencode: {
    long: "agentOpencode",
    short: "agentOpencodeShort",
    cls: "prov-oc",
  },
} as const satisfies Record<Provider, unknown>;

// The compositions' ids in the agent catalog.
export const ORCHESTRATED = "orchestrated";
export const ORCHESTRATED_OPENCODE = "orchestrated-opencode";
export const ORCHESTRATED_MIMO = "orchestrated-mimo";

// agentName is the full name of a session's agent.
export function useAgentName(): (provider: Provider) => string {
  const { t } = useTranslation("common");
  return (provider) => t((names[provider] ?? names.claude).long);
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

// AgentPill is the small mark naming a session's agent: CC for Claude Code,
// OC for OpenCode; in the accent's frame an orchestrated session, CC when
// Claude implements too, else OR. The short form is shown, the full name is
// read out.
export function AgentPill({
  provider,
  role,
  composition,
}: {
  provider: Provider;
  role?: SessionRole;
  // The session's composition id; read for an orchestrator only.
  composition?: string;
}) {
  const { t } = useTranslation("common");
  const compositionName = useCompositionName();
  const orchestrated = role === "orchestrator";
  const agent = names[provider] ?? names.claude;
  const claudeOnly = (composition || ORCHESTRATED) === ORCHESTRATED;
  const short = !orchestrated
    ? agent.short
    : claudeOnly
      ? "agentClaudeShort"
      : "agentOrchestratedShort";
  const long = orchestrated ? compositionName(composition) : t(agent.long);
  return (
    <span
      className={`prov ${orchestrated ? "prov-or" : agent.cls}`}
      title={long}
    >
      <span aria-hidden="true">{t(short)}</span>
      <span className="sr">{long}</span>
    </span>
  );
}
