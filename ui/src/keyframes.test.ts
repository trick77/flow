import { readdirSync, readFileSync } from "node:fs";
import { join } from "node:path";

// Tailwind's own @keyframes come with it into the build and replace Flow's
// of the same name (the status dot breathed with Tailwind's pulse, the live
// line's dots with its bounce). spin is left out: its frames are Tailwind's.
const TAILWIND = ["pulse", "bounce", "ping"];

it("names no keyframes like Tailwind's", () => {
  const css = (f: string) =>
    readFileSync(join(__dirname, f), "utf8").replace(/\/\*[\s\S]*?\*\//g, "");
  const names = readdirSync(__dirname, { recursive: true })
    .map(String)
    .filter((f) => f.endsWith(".css"))
    .flatMap((f) =>
      [...css(f).matchAll(/@keyframes\s+([\w-]+)/g)].map((m) => [f, m[1]]),
    );
  expect(names.length).toBeGreaterThan(0);
  expect(names.filter(([, n]) => TAILWIND.includes(n))).toEqual([]);
});
