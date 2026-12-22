import type { AgentCatalog } from "../api/types.gen";
import { claudeFamily, modelLabel, ranLabel, releaseLabel } from "./catalog";

const catalog: AgentCatalog = {
  providers: [
    {
      provider: "claude",
      available: true,
      capabilities: {
        taskStop: true,
        taskStopInTurn: true,
        autoAsks: true,
        planApproval: true,
        steer: true,
      },
      models: [{ id: "opus", label: "Opus" }],
    },
  ],
  modes: ["plan", "auto"],
};

describe("Claude model names", () => {
  it("reads the family of an alias and of a release", () => {
    expect(claudeFamily("opus")).toBe("opus");
    expect(claudeFamily("claude-fable-5-2")).toBe("fable");
    expect(claudeFamily("claude-opusx")).toBeUndefined();
    expect(claudeFamily("deepseek/deepseek-flash")).toBeUndefined();
  });

  it("names a release, not an alias", () => {
    expect(releaseLabel("claude-opus-5-5")).toBe("Opus 5.5");
    expect(releaseLabel("claude-sonnet-6")).toBe("Sonnet 6");
    expect(releaseLabel("claude-haiku-4-5-20251001")).toBe("Haiku 4.5");
    expect(releaseLabel("opus")).toBeUndefined();
  });

  it("labels from the catalog, else a release, else the id", () => {
    expect(modelLabel(catalog, "claude", "opus")).toBe("Opus");
    expect(modelLabel(catalog, "claude", "claude-opus-5-5")).toBe("Opus 5.5");
    expect(modelLabel(catalog, "opencode", "qwen")).toBe("qwen");
  });

  it("names an alias by the release of its family that ran", () => {
    expect(ranLabel(catalog, "claude", "opus", undefined)).toBe("Opus");
    expect(ranLabel(catalog, "claude", "opus", ["claude-sonnet-5-5"])).toBe(
      "Opus",
    );
    expect(
      ranLabel(catalog, "claude", "opus", [
        "claude-sonnet-5-5",
        "claude-opus-6",
      ]),
    ).toBe("Opus 6");
  });
});
