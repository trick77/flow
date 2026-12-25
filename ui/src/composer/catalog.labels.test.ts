import { releaseLabel } from "./catalog";

describe("Claude model names", () => {
  it("names a release, not an alias", () => {
    expect(releaseLabel("claude-opus-5-5")).toBe("Opus 5.5");
    expect(releaseLabel("claude-sonnet-6")).toBe("Sonnet 6");
    expect(releaseLabel("claude-haiku-4-5-20251001")).toBe("Haiku 4.5");
    expect(releaseLabel("opus")).toBeUndefined();
  });
});
