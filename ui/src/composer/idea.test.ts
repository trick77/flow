import { describe, expect, it } from "vitest";
import { ideaText, isIdeaDraft } from "./idea";

describe("idea drafts", () => {
  it.each([
    ["/idea admin ui", "admin ui"],
    ["/IDEE Admin UI", "Admin UI"],
    ["/idea\nfirst line\nsecond line", "first line\nsecond line"],
    ["/idea   ", null],
  ])("%j is an idea draft with the idea %j", (text, idea) => {
    expect(isIdeaDraft(text)).toBe(true);
    expect(ideaText(text)).toBe(idea);
  });

  it.each(["idea admin ui", "/ideas", "an /idea in the middle"])(
    "%j is an ordinary message",
    (text) => {
      expect(isIdeaDraft(text)).toBe(false);
      expect(ideaText(text)).toBeNull();
    },
  );
});
