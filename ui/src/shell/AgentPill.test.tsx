import { render } from "@testing-library/react";

import type { Provider, SessionRole } from "../api/types.gen";
import { AgentPill } from "./AgentPill";

type Row = [
  Provider,
  SessionRole | undefined,
  string | undefined,
  string,
  string,
];

describe("AgentPill", () => {
  it.each<Row>([
    ["claude", undefined, undefined, "CC", "prov-cc"],
    ["opencode", "standard", undefined, "OC", "prov-oc"],
    ["claude", "orchestrator", "orchestrated-opencode", "OR", "prov-or"],
  ])(
    "%s, role %s, composition %s: %s",
    (provider, role, composition, short, cls) => {
      const { container } = render(
        <AgentPill provider={provider} role={role} composition={composition} />,
      );
      const pill = container.querySelector(".prov") as HTMLElement;
      expect(pill).toHaveClass(cls);
      expect(pill.querySelector("[aria-hidden]")?.textContent).toBe(short);
    },
  );
});
