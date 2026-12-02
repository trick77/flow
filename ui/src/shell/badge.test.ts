import { BADGE_COLORS, badgeColor, projectBadge } from "./badge";

describe("projectBadge", () => {
  it.each([
    ["riptide", "RI"],
    ["Harbor", "HA"],
    ["a", "A"],
    ["my-app", "MY"],
    ["x-ray", "XR"],
    ["_internal", "IN"],
    ["3d-viewer", "3D"],
    ["  ship  ", "SH"],
    ["ägypten", "ÄG"],
    ["--", "--"],
    ["", ""],
  ])("%j → %j", (name, badge) => {
    expect(projectBadge(name)).toBe(badge);
  });

  it("keeps a character outside the basic plane whole", () => {
    expect(projectBadge("🚀🛰")).toBe("🚀🛰");
  });
});

describe("badgeColor", () => {
  it("takes the picked colour", () => {
    for (const c of BADGE_COLORS) {
      expect(badgeColor({ id: "p1", color: c })).toBe(c);
    }
  });

  it("derives one from the id on auto or none, stable and rename-proof", () => {
    const auto = badgeColor({ id: "p1", color: "auto" });
    expect(BADGE_COLORS).toContain(auto);
    expect(badgeColor({ id: "p1" })).toBe(auto);
    expect(badgeColor({ id: "p1", color: "auto" })).toBe(auto);
    // The name plays no part: a renamed project keeps its colour.
    const named = { id: "p1", color: "auto" as const, name: "renamed" };
    expect(badgeColor(named)).toBe(auto);
    // Different ids spread over the colours.
    const spread = new Set(
      Array.from({ length: 40 }, (_, i) => badgeColor({ id: `proj-${i}` })),
    );
    expect(spread.size).toBeGreaterThan(4);
  });

  it("gives no colour without a project", () => {
    expect(badgeColor(undefined)).toBeUndefined();
  });
});
