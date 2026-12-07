import { loadPrefs, modelEffortKey, PREFS_KEY, savePrefs } from "./prefs";

describe("start prefs", () => {
  beforeEach(() => window.localStorage.clear());

  it("round-trips through localStorage", () => {
    savePrefs({
      projectId: "p1",
      provider: "opencode",
      model: "m",
      effort: "high",
    });
    expect(loadPrefs()).toEqual({
      projectId: "p1",
      provider: "opencode",
      model: "m",
      effort: "high",
    });
  });

  it("does not read a mode an earlier version stored", () => {
    window.localStorage.setItem(
      PREFS_KEY,
      JSON.stringify({ projectId: "p1", model: "m", mode: "full_access" }),
    );
    expect(loadPrefs()).not.toHaveProperty("mode");
  });

  it("reads nothing from an empty, broken or odd store", () => {
    expect(loadPrefs()).toEqual({});
    window.localStorage.setItem(PREFS_KEY, "{not json");
    expect(loadPrefs()).toEqual({});
    window.localStorage.setItem(PREFS_KEY, "42");
    expect(loadPrefs()).toEqual({});
    window.localStorage.setItem(
      PREFS_KEY,
      JSON.stringify({ projectId: 7, model: "m", mode: null }),
    );
    expect(loadPrefs()).toEqual({
      projectId: undefined,
      model: "m",
    });
  });

  it("keeps a valid map of model efforts and drops a malformed one", () => {
    const modelEfforts = {
      [modelEffortKey("opencode", "deepseek/deepseek-flash")]: "low" as const,
    };
    savePrefs({ effort: "max", modelEfforts });
    expect(loadPrefs()).toEqual({ effort: "max", modelEfforts });
    expect(modelEfforts).toHaveProperty(["opencode:deepseek/deepseek-flash"]);

    const read = (stored: unknown) => {
      window.localStorage.setItem(
        PREFS_KEY,
        JSON.stringify({ effort: "max", modelEfforts: stored }),
      );
      return loadPrefs();
    };
    expect(read({ "opencode:a": "low", "opencode:b": 7 })).toEqual({
      effort: "max",
      modelEfforts: { "opencode:a": "low" },
    });
    for (const bad of [undefined, null, 42, "low", ["low"]]) {
      expect(read(bad)).toEqual({ effort: "max" });
    }
  });

  it("survives a storage that throws", () => {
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
