import { useTranslation } from "react-i18next";

import type { Provider } from "../contract/events.gen";
import { useAgentName as useShellAgentName } from "../shell/AgentPill";

// useAgentName is the session's agent as the cards name it: the shell's name,
// or a generic one while the provider is not known.
export function useAgentName(provider?: Provider): string {
  const { t } = useTranslation("timeline");
  const agentName = useShellAgentName();
  if (provider === "claude" || provider === "opencode") {
    return agentName(provider);
  }
  return t("agentUnknown");
}
