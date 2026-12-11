import { describe, expect, it } from "vitest";
import { slashCompletion, slashSuggestions } from "./slash";

describe("slash commands", () => {
  it.each(["/", "/i", "/IDE", "/idea"])("%j offers /idea", (text) => {
    expect(slashSuggestions(text).map((c) => c.name)).toEqual(["idea"]);
  });

  it.each(["", "idea", "/x", "/idea ", "/i x", " /i", "/i\n", "a/i"])(
    "%j offers nothing",
    (text) => {
      expect(slashSuggestions(text)).toEqual([]);
    },
  );

  it("completes to the command and a space", () => {
    expect(slashCompletion(slashSuggestions("/i")[0])).toBe("/idea ");
  });
});
