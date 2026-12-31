import { readdirSync, readFileSync } from "node:fs";
import { join } from "node:path";

// controls.css alone sizes the controls. An area's stylesheet that sets one
// size of its own is how rows ended up with buttons of five heights.
const SHARED = ["btn", "icon-btn", "input", "seg", "pill"];
const SIZES = /^(height|min-height|padding(-[\w-]+)?|font-size|border-radius)$/;

// Controls with a look of their own, styled in their areas: their size still
// comes from the tokens.
const CHIPS = [
  "chip",
  "chip-btn",
  "picker",
  "bg-chip",
  "rchip",
  "pop-act",
  "pv-act",
  "tdr-toggle",
  "usage-btn",
  "comp-actions",
  "send",
  "code-copy",
  "kids-btn",
  "row-menu-btn",
  "sb-add",
  "sig-opt",
  "fc-prop-open",
  "u-att-chip",
  "go-seg",
  "ctx-ring",
  "q-other",
  "spec-mark-link",
];
const CHIP_SIZES = /^(height|min-height|font-size|border-radius)$/;

const OLD =
  /(?<![\w-])(log-seg|tabs|rs-tabs|ktabs?|kind-tab|sch-pill|sig-pill|label-pill|pill-(new|ok|mute|err|sun|cold|run|del))(?![\w-])/g;

type Decl = {
  file: string;
  selector: string;
  at: string[];
  prop: string;
  value: string;
};

const read = (f: string) => readFileSync(join(__dirname, f), "utf8");
const files = readdirSync(__dirname, { recursive: true }).map(String).sort();

// split cuts at the top level only: not in brackets, not in strings.
function split(text: string, at: RegExp): string[] {
  const out = [""];
  let depth = 0;
  for (const [part] of text.matchAll(/"[^"]*"|'[^']*'|[^]/g)) {
    if (part === "(" || part === "[") depth++;
    if (part === ")" || part === "]") depth--;
    if (depth === 0 && at.test(part)) out.push("");
    else out[out.length - 1] += part;
  }
  return out.map((s) => s.trim()).filter(Boolean);
}

// declarations walks a stylesheet's braces; a nested rule gets its parent's
// selector, an at-rule goes into at.
function declarations(file: string): Decl[] {
  const css = read(file).replace(/\/\*[\s\S]*?\*\//g, "");
  const out: Decl[] = [];
  const open: string[] = [];
  let text = "";
  const declare = () => {
    const [, prop, value] = /^\s*([\w-]+)\s*:([^]*)$/.exec(text) ?? [];
    text = "";
    if (prop === undefined) return;
    const selector = open
      .filter((p) => !p.startsWith("@"))
      .reduce(
        (outer, p) =>
          outer === ""
            ? p
            : p.includes("&")
              ? p.replace(/&/g, () => `:is(${outer})`)
              : `:is(${outer}) :is(${p})`,
        "",
      );
    const at = open.filter((p) => p.startsWith("@"));
    out.push({ file, selector, at, prop, value: value.trim() });
  };
  for (const [part] of css.matchAll(/"[^"]*"|'[^']*'|[^]/g)) {
    if (part === "{") {
      open.push(text.trim().replace(/\s+/g, " "));
      text = "";
    } else if (part === "}") {
      declare();
      open.pop();
    } else if (part === ";") declare();
    else text += part;
  }
  return out;
}

// subjects are the classes a selector styles: those of each last compound,
// through :is() and :where(). What :not() and :has() name is not styled, a
// pseudo-element is a part and not the control. A button in a .seg counts as
// the .seg.
function subjects(selector: string): string[] {
  return split(selector, /,/).flatMap((one) => {
    const [last = "", before = ""] = split(one, /[\s>+~]/).reverse();
    if (last.includes("::")) return [];
    const inner = [...last.matchAll(/:(?:is|where)(?=\()/g)].flatMap((m) => {
      const from = m.index + m[0].length;
      let to = from;
      let depth = 0;
      do {
        if (last[to] === "(") depth++;
        if (last[to] === ")") depth--;
        to++;
      } while (depth > 0 && to < last.length);
      return subjects(last.slice(from + 1, to - 1));
    });
    let flat = last;
    while (/\([^()]*\)/.test(flat)) flat = flat.replace(/\([^()]*\)/g, "");
    const own = [...flat.matchAll(/\.([\w-]+)/g)].map((m) => m[1]);
    const inSeg =
      /^button(?![\w-])/.test(flat) && subjects(before).includes("seg");
    return [...own, ...inner, ...(inSeg ? ["seg"] : [])];
  });
}

// A finger's height in a narrow view is no size of the area's own.
const forFingers = (d: Decl) =>
  d.prop === "min-height" &&
  /^\d+px$/.test(d.value) &&
  parseInt(d.value) >= 36 &&
  d.at.some((a) => /^@(media|container)\b/.test(a));

const fromTokens = (value: string) =>
  value.includes("var(--ctl-") &&
  /^[\s()+*/\d.-]*$/.test(
    value.replace(/var\(--ctl-[\w-]+\)/g, "").replace(/\bcalc\b/g, ""),
  );

const styles = (d: Decl, classes: string[]) =>
  subjects(d.selector).some((c) => classes.includes(c));
const show = (d: Decl) => `${d.file}: ${d.selector} { ${d.prop}: ${d.value} }`;

const sheets = files.filter((f) => f.endsWith(".css"));
const all = sheets.flatMap(declarations);

it("sizes the shared controls in controls.css alone", () => {
  const sized = all.filter((d) => SIZES.test(d.prop) && styles(d, SHARED));
  // The walker still finds them where they belong.
  expect(sized.some((d) => d.file === "controls.css")).toBe(true);
  expect(
    sized.filter((d) => d.file !== "controls.css" && !forFingers(d)).map(show),
  ).toEqual([]);
});

it("sizes chips from the --ctl-* tokens", () => {
  const sized = all.filter((d) => CHIP_SIZES.test(d.prop) && styles(d, CHIPS));
  expect(sized.some((d) => fromTokens(d.value))).toBe(true);
  expect(
    sized.filter((d) => !fromTokens(d.value) && !forFingers(d)).map(show),
  ).toEqual([]);
});

it("uses no old name of a switch or a pill", () => {
  const css = all.flatMap((d) =>
    [...d.selector.matchAll(/\.([\w-]+)/g)]
      .filter((m) => m[1].match(OLD)?.[0] === m[1])
      .map((m) => `${d.file}: .${m[1]}`),
  );
  // A class can come from a table above the markup, so every string of a
  // component counts; "tabs" alone is also a word and a key of the texts.
  const tsx = files
    .filter((f) => f.endsWith(".tsx") && !f.endsWith(".test.tsx"))
    .flatMap((f) => {
      const src = read(f);
      const strings = src.match(/"[^"\n]*"|`[^`]*`/g) ?? [];
      const names = src.match(/className=("[^"]*"|\{[^}]*\})/g) ?? [];
      return [
        ...strings
          .flatMap((s) => s.match(OLD) ?? [])
          .filter((name) => name !== "tabs"),
        ...names
          .flatMap((s) => s.match(/["'`][^"'`]*["'`]/g) ?? [])
          .flatMap((s) => s.match(OLD) ?? [])
          .filter((name) => name === "tabs"),
      ].map((name) => `${f}: ${name}`);
    });
  expect([...new Set([...css, ...tsx])]).toEqual([]);
});
