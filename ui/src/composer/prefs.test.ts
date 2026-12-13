import { loadPrefs, PREFS_KEY, savePrefs } from "./prefs";

describe("start prefs", () => {
  beforeEach(() => window.localStorage.clear());

  it("round-trips through localStorage", () => {
    savePrefs({
      projectId: "p1",
      provider: "opencode",
      model: "m",
    });
    expect(loadPrefs()).toEqual({
      projectId: "p1",
      provider: "opencode",
      model: "m",
    });
  });

  it("ignores the efforts an earlier version stored", () => {
    window.localStorage.setItem(
      PREFS_KEY,
      JSON.stringify({
        projectId: "p1",
        provider: "claude",
        model: "m",
        effort: "high",
        modelEfforts: { "claude:m": "max" },
      }),
    );
    expect(loadPrefs()).toEqual({
      projectId: "p1",
      provider: "claude",
      model: "m",
    });
  });

  it("reads nothing from a broken store, and survives one that throws", () => {
    window.localStorage.setItem(PREFS_KEY, "{not json");
    expect(loadPrefs()).toEqual({});
    const broken = {
      getItem: () => {
        throw new Error("blocked");
      },
      setItem: () => {
        throw new Error("full");
      },
    } as unknown as Storage;
    expect(loadPrefs(broken)).toEqual({});
    expect(() => savePrefs({ model: "m" }, broken)).not.toThrow();
  });
});
