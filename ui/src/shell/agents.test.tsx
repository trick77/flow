import { renderHook } from "@testing-library/react";

import { resources } from "../i18n/resources";
import { useCompositionName } from "./agents";

const common = resources.en.common;

describe("agent names", () => {
  it("names the first composition when none is given", () => {
    const { result } = renderHook(() => useCompositionName());
    expect(result.current(undefined)).toBe(common.agentOrchestratedClaude);
  });
});
