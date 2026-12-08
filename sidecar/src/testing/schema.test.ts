import { describe, expect, it } from "vitest";

import { fixtureText } from "./schema.js";

describe("fixtureText", () => {
  it("joins the pieces", () => {
    expect(
      fixtureText([
        ["ab", 2],
        ["c", 1],
      ]),
    ).toBe("ababc");
    expect(fixtureText([])).toBe("");
  });

  it.each([
    "null",
    '"a"',
    '["a",2]',
    "[null]",
    "[[]]",
    '[["a"]]',
    '[["a",1,2]]',
    "[[1,1]]",
    "[[null,1]]",
    '[["a",null]]',
    '[["a","1"]]',
    '[["a",0]]',
    '[["a",-1]]',
    '[["a",1.5]]',
  ])("refuses %s", (json) => {
    expect(() => fixtureText(JSON.parse(json) as never)).toThrow(/want/);
  });
});
