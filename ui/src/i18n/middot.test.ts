import { describe, expect, it } from "vitest";

import { SEP, spaced } from "./middot";
import { resources } from "./resources";

const EN = String.fromCharCode(0x2002);

// NARROW is a middot with a plain space, or one typed straight against a word.
const NARROW = / ·|· |[^\s"'`>{}]·|·[^\s"'`<{}$]/;

// Every source file by its path, tests aside. The sidebar's middots are plain,
// and the locale files' get their en spaces in resources.ts.
const sources = Object.entries(
  import.meta.glob<string>("../**/*.{ts,tsx,css}", {
    query: "?raw",
    import: "default",
    eager: true,
  }),
).filter(
  ([path]) =>
    !/\.test\.|\/sidebar\/|\/locales\/|\/i18n\/|^\.\/middot/.test(path),
);

// seen is a source without its comments (a "//" inside a URL stays), an en
// space written as an entity or a regex's \s as the character.
const seen = (src: string) =>
  src
    .replace(/\/\*[\s\S]*?\*\//g, "")
    .replace(/(^|\s)\/\/.*$/gm, "$1")
    .replace(/&ensp;|\\s/g, EN);

function texts(value: unknown, path: string): [string, string][] {
  if (typeof value === "string") return [[path, value]];
  if (typeof value !== "object" || value === null) return [];
  return Object.entries(value).flatMap(([k, v]) => texts(v, `${path}.${k}`));
}

describe("middot", () => {
  it("gets an en space each side, at a text's start and end too", () => {
    expect(SEP).toBe(`${EN}·${EN}`);
    expect(spaced({ a: "x · y · z", b: { c: "· x" }, d: "x ·" })).toEqual({
      a: `x${SEP}y${SEP}z`,
      b: { c: `·${EN}x` },
      d: `x${EN}·`,
    });
  });

  it("is never narrow in a text, the sidebar's aside", () => {
    const { sidebar, ...rest } = resources.en;
    expect(sidebar.liveSeparator).toBe(" · ");
    const all = texts(rest, "en");
    expect(all.filter(([, s]) => s.includes("·")).length).toBeGreaterThan(20);
    expect(all.filter(([, s]) => NARROW.test(s))).toEqual([]);
  });

  it("is never narrow in the code", () => {
    expect(sources.length).toBeGreaterThan(100);
    const narrow = sources.flatMap(([path, src]) =>
      seen(src)
        .split("\n")
        .filter((line) => NARROW.test(line.trim()))
        .map((line) => `${path}: ${line.trim()}`),
    );
    expect(narrow).toEqual([]);
  });
});
