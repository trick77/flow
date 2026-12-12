import { render } from "@testing-library/react";

import type { Provider, SessionRole } from "../api/types.gen";
import { resources } from "../i18n/resources";
import { AgentPill } from "./AgentPill";

const common = resources.en.common;

type Row = [
  Provider,
  SessionRole | undefined,
  string | undefined,
  string,
  string,
  string,
];

describe("AgentPill", () => {
  it.each<Row>([
    ["claude", undefined, undefined, "CC", "prov-cc", common.agentClaude],
    ["opencode", "standard", undefined, "OC", "prov-oc", common.agentOpencode],
    [
      "claude",
      "orchestrator",
      "orchestrated-opencode",
      "OR",
      "prov-or",
      common.agentOrchestrated,
    ],
    [
      "claude",
      "orchestrator",
      "orchestrated-mimo",
      "OR",
      "prov-or",
      common.agentOrchestratedMimo,
    ],
  ])(
    "%s, role %s, composition %s: %s",
    (provider, role, composition, short, cls, long) => {
      const { container } = render(
        <AgentPill provider={provider} role={role} composition={composition} />,
      );
      const pill = container.querySelector(".prov") as HTMLElement;
      expect(pill).toHaveClass(cls);
      expect(pill.querySelector("[aria-hidden]")?.textContent).toBe(short);
      expect(pill).toHaveAttribute("title", long);
    },
  );

  it("names the MiMo composition by its implementer's model", () => {
    expect(common.agentOrchestratedMimo).toBe(
      `Orchestrated${String.fromCharCode(0x2002)}·${String.fromCharCode(0x2002)}Mixed (MiMo)`,
    );
  });
});
