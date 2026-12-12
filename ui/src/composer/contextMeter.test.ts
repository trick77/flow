import { contextMeter } from "./contextMeter";

describe("contextMeter", () => {
  it("has none without a usable limit or tokens", () => {
    expect(contextMeter(undefined)).toBeUndefined();
    expect(contextMeter({ tokens: 100 })).toBeUndefined();
    expect(contextMeter({ tokens: 0, limit: 1000 })).toBeUndefined();
  });

  it("gives the share to one decimal", () => {
    expect(contextMeter({ tokens: 152300, limit: 367000 })).toEqual({
      tokens: 152300,
      limit: 367000,
      percent: 41.5,
      whole: 41,
      tone: "calm",
    });
  });

  // Rounded down, never below 1: the number never runs ahead of the tone.
  it.each([
    [7499, 10000, 74, "calm"],
    [7500, 10000, 75, "warn"],
    [9000, 10000, 90, "full"],
    [1, 200000, 1, "calm"],
    [500, 400, 100, "full"],
  ])("%i of %i is %i%%, %s", (tokens, limit, whole, tone) => {
    expect(contextMeter({ tokens, limit })).toMatchObject({ whole, tone });
  });
});
