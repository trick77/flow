// EN is an en space, as a literal one trips eslint.
const EN = String.fromCharCode(0x2002);

// Strings every area shares.
export const common = {
  appName: "Flow",
  // A session's title while the helper model is still naming it.
  newSession: "New session",
  // The agents a session runs: full name and the short form of its pill.
  agentClaude: "Claude Code",
  agentClaudeShort: "CC",
  agentOpencode: "OpenCode",
  agentOpencodeShort: "OC",
  // An orchestrated session by its composition: OpenCode implements on
  // DeepSeek or on MiMo, Claude implements too, one this UI does not know.
  agentOrchestrated: `Orchestrated${EN}·${EN}Mixed (DeepSeek)`,
  agentOrchestratedMimo: `Orchestrated${EN}·${EN}Mixed (MiMo)`,
  agentOrchestratedClaude: `Orchestrated${EN}·${EN}Claude only`,
  agentOrchestratedOther: "Orchestrated {{id}}",
  agentOrchestratedShort: "OR",
};
