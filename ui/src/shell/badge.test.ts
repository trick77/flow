import { BADGE_COLORS, badgeColor, projectBadge } from "./badge";

describe("projectBadge", () => {
  it.each([
    ["riptide", "RI"],
    ["my-app", "MY"],
    ["  ship  ", "SH"],
    ["", ""],
  ])("%j → %j", (name, badge) => {
    expect(projectBadge(name)).toBe(badge);
  });
});

describe("badgeColor", () => {
  it("takes the picked colour, else one derived from the id", () => {
    expect(badgeColor({ id: "p1", color: BADGE_COLORS[2] })).toBe(
      BADGE_COLORS[2],
    );
    const auto = badgeColor({ id: "p1", color: "auto" });
    expect(BADGE_COLORS).toContain(auto);
    expect(badgeColor({ id: "p1" })).toBe(auto);
  });
});
