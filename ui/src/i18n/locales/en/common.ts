// EN is an en space, as a literal one trips the linter.
const EN = String.fromCharCode(0x2002);

// Strings every area shares.
export const common = {
  appName: "Flow",
  // The browser tab's title: what the centre shows, then the app.
  tabTitle: `{{label}}${EN}·${EN}{{app}}`,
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
  // A composition's short name after "Reviewed" in a recap's meta line.
  wayCompositionClaude: "Claude",
  wayCompositionDeepseek: "DeepSeek",
  wayCompositionMimo: "MiMo",
  // A spec session (kind spec): the sheet's tooltip, the word on its header
  // and before its model in the composer.
  specSession: "Spec session: writes a plan, never builds",
  spec: "Spec",
  revision: "Revision",
  // A spec's plan, in a few words (shell/specs.ts, useSpecFacts).
  specVersion: "v{{n}}",
  specSeparator: " · ",
  // The same in the session header's spec mark, beside the title: en spaces.
  specHeadSeparator: `${EN}·${EN}`,
  specApprovedOn: "approved {{date}}",
  specSuperseded: "superseded",
  specWriting: "being written",
  specApproved: "approved",
  // The same three when they start a line, no version before them (the
  // sidebar's rows).
  specApprovedOnLead: "Approved {{date}}",
  specSupersededLead: "Superseded",
  specWritingLead: "Being written",
  specReadOnly: "read-only",
  // A build's header: the spec it works by now.
  fromSpec: "From spec",
  // A session another one started to build, or a unit it ran as a subagent:
  // the hammer's word and tooltip.
  build: "Build",
  buildSession: "Builds for this session",
  // A review session (a plan check): the lens's word and tooltip.
  review: "Review",
  reviewSession: "Review session: checks, never builds",
};
