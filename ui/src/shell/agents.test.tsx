import { renderHook } from "@testing-library/react";

import { resources } from "../i18n/resources";
import { useAgentName, useCompositionName } from "./agents";

const common = resources.en.common;

describe("agent names", () => {
  it("names an agent in full", () => {
    const { result } = renderHook(() => useAgentName());
    expect(result.current("claude")).toBe(common.agentClaude);
    expect(result.current("opencode")).toBe(common.agentOpencode);
  });

  it("names a composition by its id, the first one when none is given", () => {
    const { result } = renderHook(() => useCompositionName());
    expect(result.current(undefined)).toBe(common.agentOrchestratedClaude);
    expect(result.current("orchestrated-opencode")).toBe(
      common.agentOrchestrated,
    );
    expect(result.current("orchestrated-mimo")).toBe(
      common.agentOrchestratedMimo,
    );
  });

  it("names the MiMo composition by its implementer's model", () => {
    expect(common.agentOrchestratedMimo).toBe(
      `Orchestrated${String.fromCharCode(0x2002)}·${String.fromCharCode(0x2002)}Mixed (MiMo)`,
    );
  });
});
