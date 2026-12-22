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

  it("gives a new release its family's slot", () => {
    for (const key of ["claude/claude-opus-6", "claude/opus"]) {
      expect(seriesColors([key, "openai/mini"]).get(key)).toBe(
        "var(--color-series-2)",
      );
    }
  });

  it("gives every release and the alias of a family its one slot", () => {
    const colors = seriesColors([
      "claude/claude-opus-5-5",
      "claude/claude-opus-6",
      "claude/opus",
      "claude/claude-sonnet-5-5",
      "openai/mini",
    ]);
    for (const key of [
      "claude/claude-opus-5-5",
      "claude/claude-opus-6",
      "claude/opus",
    ]) {
      expect(colors.get(key)).toBe("var(--color-series-2)");
    }
    expect(colors.get("claude/claude-sonnet-5-5")).toBe(
      "var(--color-series-3)",
    );
    expect(colors.get("openai/mini")).toBe("var(--color-series-1)");
  });

  it("gives MiMo its own slot", () => {
    const colors = seriesColors([
      "opencode/xiaomi-token-plan-sgp/mimo-v2.6-pro",
      "openai/mini",
    ]);
    expect(colors.get("opencode/xiaomi-token-plan-sgp/mimo-v2.6-pro")).toBe(
      "var(--color-series-6)",
    );
    expect(colors.get("openai/mini")).toBe("var(--color-series-1)");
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

  it("stacks MiMo on DeepSeek", () => {
    expect(
      stackOrder([
        "openai/a",
        "opencode/xiaomi-token-plan-sgp/mimo-v2.6-pro",
        "opencode/deepseek/deepseek-flash",
      ]),
    ).toEqual([
      "opencode/deepseek/deepseek-flash",
      "opencode/xiaomi-token-plan-sgp/mimo-v2.6-pro",
      "openai/a",
    ]);
  });
});
