import { render } from "@testing-library/react";

import type { Provider, SessionRole } from "../api/types.gen";
import { resources } from "../i18n/resources";
import { AgentPill } from "./AgentPill";

const en = resources.en.common;
const EN = String.fromCharCode(0x2002);

type Row = [
  Provider,
  SessionRole | undefined,
  string | undefined,
  string,
  string,
  string,
];

const matrix: Row[] = [
  ["claude", undefined, undefined, "CC", "prov-cc", en.agentClaude],
  ["claude", "standard", undefined, "CC", "prov-cc", en.agentClaude],
  ["opencode", "standard", undefined, "OC", "prov-oc", en.agentOpencode],
  [
    "claude",
    "orchestrator",
    "orchestrated-opencode",
    "OR",
    "prov-or",
    `Orchestrated${EN}·${EN}Mixed`,
  ],
  [
    "claude",
    "orchestrator",
    "orchestrated",
    "CC",
    "prov-or",
    `Orchestrated${EN}·${EN}Claude only`,
  ],
  [
    "claude",
    "orchestrator",
    undefined,
    "CC",
    "prov-or",
    `Orchestrated${EN}·${EN}Claude only`,
  ],
  ["claude", "orchestrator", "later", "OR", "prov-or", "Orchestrated later"],
];

describe("AgentPill", () => {
  it.each(matrix)(
    "%s, role %s, composition %s: %s",
    (provider, role, composition, short, cls, long) => {
      const { container } = render(
        <AgentPill provider={provider} role={role} composition={composition} />,
      );
      const pill = container.querySelector(".prov") as HTMLElement;
      expect(pill.className).toBe(`prov ${cls}`);
      expect(pill.title).toBe(long);
      expect(pill.querySelector("[aria-hidden]")?.textContent).toBe(short);
      expect(pill.querySelector(".sr")?.textContent).toBe(long);
    },
  );
});
