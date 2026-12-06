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

const orchestrated = {
  long: "agentOrchestrated",
  short: "agentOrchestratedShort",
  cls: "prov-or",
} as const;

// agentName is the full name of a session's agent.
export function useAgentName(): (provider: Provider) => string {
  const { t } = useTranslation("common");
  return (provider) => t((names[provider] ?? names.claude).long);
}

// AgentPill is the small mark naming a session's agent: CC for Claude Code,
// OC for OpenCode, OR for an orchestrated session whatever its agent. The
// short form is shown, the full name is read out.
export function AgentPill({
  provider,
  role,
}: {
  provider: Provider;
  role?: SessionRole;
}) {
  const { t } = useTranslation("common");
  const n =
    role === "orchestrator" ? orchestrated : (names[provider] ?? names.claude);
  return (
    <span className={`prov ${n.cls}`} title={t(n.long)}>
      <span aria-hidden="true">{t(n.short)}</span>
      <span className="sr">{t(n.long)}</span>
    </span>
  );
}
