import { seriesColors, stackOrder } from "./colors";

describe("seriesColors", () => {
  it("keeps a known model's slot whatever the order", () => {
    const a = seriesColors([
      "opencode/deepseek/deepseek-flash",
      "claude/claude-fable-5-2",
    ]);
    const b = seriesColors([
      "claude/claude-fable-5-2",
      "opencode/deepseek/deepseek-flash",
    ]);
    expect(a.get("claude/claude-fable-5-2")).toBe("var(--color-series-1)");
    expect(a.get("opencode/deepseek/deepseek-flash")).toBe(
      "var(--color-series-5)",
    );
    expect(new Map([...b].sort())).toEqual(new Map([...a].sort()));
  });

  it("gives an unknown model the lowest free slot", () => {
    const colors = seriesColors([
      "claude/claude-opus-5-5",
      "opencode/deepseek/deepseek-flash",
      "openai/mini",
    ]);
    expect(colors.get("claude/claude-opus-5-5")).toBe("var(--color-series-2)");
    expect(colors.get("opencode/deepseek/deepseek-flash")).toBe(
      "var(--color-series-5)",
    );
    expect(colors.get("openai/mini")).toBe("var(--color-series-1)");
  });

  it("fills the free slots in model key order", () => {
    const colors = seriesColors([
      "z/model",
      "a/model",
      "claude/claude-opus-5-5",
    ]);
    expect(colors.get("a/model")).toBe("var(--color-series-1)");
    expect(colors.get("z/model")).toBe("var(--color-series-3)");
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
    expect(colors.get("a/one")).toBe("var(--color-series-6)");
    expect(colors.get("b/two")).toBe("var(--color-series-7)");
    expect(colors.get("c/three")).toBe("var(--color-series-other)");
  });

  it("keeps both providers of a known id in the stack, in different colours", () => {
    const keys = ["other/claude-haiku-5-5", "claude/claude-haiku-5-5"];
    const colors = seriesColors(keys);
    expect(colors.get("claude/claude-haiku-5-5")).toBe("var(--color-series-4)");
    expect(colors.get("other/claude-haiku-5-5")).not.toBe(
      colors.get("claude/claude-haiku-5-5"),
    );
    const stack = stackOrder(keys);
    expect(stack).toHaveLength(2);
    expect(new Set(stack)).toEqual(new Set(keys));
  });

  it("answers the same map for a permuted input", () => {
    const keys = [
      "claude/claude-fable-5-2",
      "claude/claude-opus-5-5",
      "openai/x",
      "openai/a",
    ];
    expect(seriesColors(keys)).toEqual(seriesColors([...keys].reverse()));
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
        "claude/claude-opus-5-5",
      ]),
    ).toEqual([
      "claude/claude-sonnet-5-5",
      "claude/claude-fable-5-2",
      "claude/claude-opus-5-5",
      "openai/a",
      "openai/z",
    ]);
  });
});
