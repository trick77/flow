// EN is an en space, as a literal one trips eslint.
const EN = String.fromCharCode(0x2002);

// Strings every area shares.
export const common = {
  appName: "Flow",
  // A session's title while the helper model is still naming it.
  newSession: "New session",
  // The agents a session runs.
  agentClaude: "Claude Code",
  agentOpencode: "OpenCode",
  // An orchestrated session by its composition: OpenCode implements on
  // DeepSeek or on MiMo, Claude implements too, one this UI does not know.
  agentOrchestrated: `Orchestrated${EN}·${EN}Mixed (DeepSeek)`,
  agentOrchestratedMimo: `Orchestrated${EN}·${EN}Mixed (MiMo)`,
  agentOrchestratedClaude: `Orchestrated${EN}·${EN}Claude only`,
  agentOrchestratedOther: "Orchestrated {{id}}",
  // A spec session (kind spec): the pill on its header and sidebar row, the
  // pill's tooltip, and the quiet word before its model in the composer.
  specPill: "SPEC",
  specSession: "Spec session: writes a plan, never builds",
  spec: "Spec",
};
