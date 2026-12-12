import { seriesColors, stackOrder } from "./colors";

describe("seriesColors", () => {
  it("keeps a known model's slot, an unknown one takes the lowest free slot", () => {
    const keys = [
      "claude/claude-opus-5-5",
      "opencode/deepseek/deepseek-flash",
      "openai/mini",
    ];
    const colors = seriesColors(keys);
    expect(colors.get("claude/claude-opus-5-5")).toBe("var(--color-series-2)");
    expect(colors.get("openai/mini")).toBe("var(--color-series-1)");
    expect(seriesColors([...keys].reverse())).toEqual(colors);
  });

  it("shares the other colour past the seventh model", () => {
    const colors = seriesColors([
      "claude/claude-fable-5-2",
      "claude/claude-opus-5-5",
      "claude/claude-sonnet-5-5",
      "claude/claude-haiku-5-5",
      "opencode/deepseek/deepseek-flash",
      "a/one",
      "b/two",
      "c/three",
    ]);
    expect(colors.get("c/three")).toBe("var(--color-series-other)");
  });
});

describe("stackOrder", () => {
  it("keeps the fixed stack and adds others by key", () => {
    expect(
      stackOrder([
        "openai/z",
        "claude/claude-fable-5-2",
        "claude/claude-sonnet-5-5",
        "openai/a",
      ]),
    ).toEqual([
      "claude/claude-sonnet-5-5",
      "claude/claude-fable-5-2",
      "openai/a",
      "openai/z",
    ]);
  });
});
