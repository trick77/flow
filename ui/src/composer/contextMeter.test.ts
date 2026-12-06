import { contextMeter } from "./contextMeter";

describe("contextMeter", () => {
  it("has none without a usable limit or tokens", () => {
    expect(contextMeter(undefined)).toBeUndefined();
    expect(contextMeter({ tokens: 100 })).toBeUndefined();
    expect(contextMeter({ tokens: 100, limit: 0 })).toBeUndefined();
    expect(contextMeter({ tokens: 100, limit: -5 })).toBeUndefined();
    expect(contextMeter({ tokens: 0, limit: 1000 })).toBeUndefined();
    expect(contextMeter({ tokens: -1, limit: 1000 })).toBeUndefined();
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
  it("gives the whole percent rounded down, at least 1", () => {
    expect(contextMeter({ tokens: 8996, limit: 10000 })).toMatchObject({
      whole: 89,
      tone: "warn",
    });
    expect(contextMeter({ tokens: 7450, limit: 10000 })).toMatchObject({
      whole: 74,
      tone: "calm",
    });
    expect(contextMeter({ tokens: 199100, limit: 200000 })?.whole).toBe(99);
    expect(contextMeter({ tokens: 57000, limit: 200000 })?.whole).toBe(28);
    expect(contextMeter({ tokens: 200000, limit: 200000 })?.whole).toBe(100);
    expect(contextMeter({ tokens: 1, limit: 200000 })?.whole).toBe(1);
    expect(contextMeter({ tokens: 500, limit: 400 })?.whole).toBe(100);
  });

  it("clamps the fill at 100", () => {
    expect(contextMeter({ tokens: 500, limit: 400 })).toMatchObject({
      tokens: 500,
      limit: 400,
      percent: 100,
      tone: "full",
    });
  });

  it("turns warn at 75% and full at 90%", () => {
    expect(contextMeter({ tokens: 7499, limit: 10000 })?.tone).toBe("calm");
    expect(contextMeter({ tokens: 7500, limit: 10000 })?.tone).toBe("warn");
    expect(contextMeter({ tokens: 8999, limit: 10000 })?.tone).toBe("warn");
    expect(contextMeter({ tokens: 9000, limit: 10000 })?.tone).toBe("full");
  });
});
