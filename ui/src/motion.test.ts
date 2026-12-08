import { readdirSync, readFileSync } from "node:fs";
import { join } from "node:path";

import { ENTER_ANIMATIONS, settleEnterAnimations } from "./motion";

const animationEnd = (target: Element, name: string) => {
  const e = new Event("animationend", { bubbles: true });
  Object.defineProperty(e, "animationName", { value: name });
  target.dispatchEvent(e);
};

const nested = () => {
  const outer = document.createElement("div");
  const inner = document.createElement("span");
  outer.append(inner);
  document.body.append(outer);
  return inner;
};

afterEach(() => {
  document.body.replaceChildren();
});

it("settles an element whose enter animation ended", () => {
  const off = settleEnterAnimations();
  const el = nested();
  animationEnd(el, "reveal-in");
  expect(el.style.animation).toBe("none");
  off();
});

it("leaves other animations alone", () => {
  const off = settleEnterAnimations();
  const el = nested();
  animationEnd(el, "sb-toast-in");
  expect(el.style.animation).toBe("");
  off();
});

it("stops settling once cleaned up", () => {
  const off = settleEnterAnimations();
  off();
  const el = nested();
  animationEnd(el, "pop-in");
  expect(el.style.animation).toBe("");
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
