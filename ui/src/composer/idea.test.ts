import { describe, expect, it } from "vitest";
import { ideaText, isIdeaDraft } from "./idea";

describe("idea drafts", () => {
  it.each([
    ["/idea admin ui", "admin ui"],
    ["/idee admin ui", "admin ui"],
    ["/IDEA Admin UI", "Admin UI"],
    ["  /idea   spaced out  ", "spaced out"],
    ["/idea\nfirst line\nsecond line", "first line\nsecond line"],
    ["/idea /idea twice", "/idea twice"],
  ])("%j is the idea %j", (text, idea) => {
    expect(isIdeaDraft(text)).toBe(true);
    expect(ideaText(text)).toBe(idea);
  });

  it.each(["/idea", "/idee", "/idea   ", "/idea\n"])(
    "%j is an idea draft without an idea yet",
    (text) => {
      expect(isIdeaDraft(text)).toBe(true);
      expect(ideaText(text)).toBeNull();
    },
  );

  it.each([
    "",
    "idea admin ui",
    "/ideas",
    "/ideal world",
    "/ideex",
    "/ide a",
    "an /idea in the middle",
    "!/idea x",
  ])("%j is an ordinary message", (text) => {
    expect(isIdeaDraft(text)).toBe(false);
    expect(ideaText(text)).toBeNull();
  });
});
