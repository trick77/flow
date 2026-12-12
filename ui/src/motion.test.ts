import { readdirSync, readFileSync } from "node:fs";
import { join } from "node:path";

import { ENTER_ANIMATIONS, settleEnterAnimations } from "./motion";

const animationEnd = (target: Element, name: string) => {
  const e = new Event("animationend", { bubbles: true });
  Object.defineProperty(e, "animationName", { value: name });
  target.dispatchEvent(e);
};

afterEach(() => {
  document.body.replaceChildren();
});

it("settles an element whose enter animation ended, and only that", () => {
  const off = settleEnterAnimations();
  const el = document.createElement("span");
  const other = document.createElement("span");
  document.body.append(el, other);
  animationEnd(el, "reveal-in");
  animationEnd(other, "sb-toast-in");
  expect(el.style.animation).toBe("none");
  expect(other.style.animation).toBe("");
  off();
});

it("names exactly the stylesheets' enter keyframes", () => {
  const css = (f: string) =>
    readFileSync(join(__dirname, f), "utf8").replace(/\/\*[\s\S]*?\*\//g, "");
  const names = readdirSync(__dirname, { recursive: true })
    .map(String)
    .filter((f) => f.endsWith(".css"))
    .flatMap((f) =>
      [...css(f).matchAll(/@keyframes\s+([\w-]+)/g)].map((m) => m[1]),
    );
  // sb-toast-in is the toast's own entrance, not a one-shot settle.
  const enter = names.filter((n) => n.endsWith("-in") && n !== "sb-toast-in");
  expect([...new Set(enter)].sort()).toEqual([...ENTER_ANIMATIONS].sort());
});
