// How to drive the UI, and the proof that it still can be: a screenshot
// of every page. Fails on a page error and on an API path data.ts lacks.
// Measures the controls too: an odd height, or a row of unequal ones, fails.
//
//   cd ui && npm ci && node drive/example.mjs [dir for the screenshots]
//
// A check of its own is a script like this one, kept outside the repository
// (import this harness by its absolute path). What to know:
// - Actions that show on hover need row.hover() before their click.
// - data.ts is invented: before a finding, rule out that the data caused it.
// - Look at log.missing: a path or a write without an answer here shows an error
//   the real app does not have. Pass its answer as api, or add it (write()).
// - A field the real server leaves empty looks fine here. Try it empty too.
/* global console, document, innerWidth, process */
import { mkdtempSync } from "node:fs";
import { tmpdir } from "node:os";
import { join, resolve } from "node:path";

import { ideas, stopped } from "./data.ts";
import { start } from "./harness.mjs";

const shots = process.argv[2]
  ? resolve(process.argv[2])
  : mkdtempSync(join(tmpdir(), "flow-drive-"));
const ui = await start({ shots });
const problems = [];

// The shared controls and the chips (src/controls.test.ts has the same list).
const controls = (
  "btn icon-btn input seg chip chip-btn picker bg-chip rchip pop-act pv-act " +
  "tdr-toggle usage-btn comp-actions send code-copy kids-btn row-menu-btn " +
  "sb-add sig-opt fc-prop-open u-att-chip go-seg ctx-ring q-other " +
  "spec-mark-link"
).split(" ");

// measure runs in the page: controls of no tier's height, and those that
// share a row but not a height.
function measure(classes) {
  const allowed = (h) =>
    innerWidth >= 601 ? [28, 32, 40].includes(h) : h >= 36;
  const found = [];
  for (const el of document.querySelectorAll(
    classes.map((c) => `.${c}`).join(),
  )) {
    if (el.matches("textarea") || el.parentElement.closest(".seg")) continue;
    const r = el.getBoundingClientRect();
    if (r.width < 2 || r.height < 2) continue;
    if (
      !el.checkVisibility({ opacityProperty: true, visibilityProperty: true })
    )
      continue;
    const said = el.innerText || el.value || el.placeholder || el.ariaLabel;
    found.push({
      cls: classes.find((c) => el.classList.contains(c)),
      text: (said || "").trim().replace(/\s+/g, " ").slice(0, 28),
      h: Math.round(r.height),
      mid: r.top + r.height / 2,
      parent: el.parentElement,
    });
  }
  const rows = found.map((a) => {
    const row = found.filter(
      (b) => b.parent === a.parent && Math.abs(b.mid - a.mid) <= 4,
    );
    // One of each height is enough to name the row.
    const heights = new Map(row.map((b) => [b.h, b]).reverse());
    if (heights.size < 2) return undefined;
    const each = [...heights.values()].sort((x, y) => y.h - x.h);
    return `row of unequal heights: ${each.map((b) => `${b.h}px "${b.text}"`).join(" / ")}`;
  });
  return [
    ...found
      .filter((c) => !allowed(c.h))
      .map((c) => `${c.cls} "${c.text}" is ${c.h}px`),
    ...new Set(rows.filter(Boolean)),
  ];
}

const done = async (name, view) => {
  console.log(await view.shot(name));
  const sizes = await view.page.evaluate(measure, controls);
  problems.push(
    ...view.log.errors.map((e) => `${name}: ${e}`),
    ...view.log.missing.map((p) => `${name}: no data for ${p}`),
    ...sizes.map((s) => `${name}: ${s}`),
  );
  await view.close();
};
try {
  // The first session, a folded group of the sidebar opened.
  const home = await ui.open("/");
  await home.page.getByRole("button", { name: /^Working/ }).click();
  await done("session", home);

  // The new session's form on a phone, an idea pointed at.
  const form = await ui.open("/new", { width: 390, height: 844 });
  await form.page.getByText(ideas[0].text).hover();
  await done("new", form);

  // Other data for one path: the sandbox is stopped.
  const settings = await ui.open("/settings", {
    api: { "/api/sandbox": stopped },
  });
  await settings.page.getByRole("tab", { name: "Sandbox" }).click();
  await done("settings", settings);

  // The rest, as they come.
  const rest = "projects network usage system logs schedules signals";
  await Promise.all(
    [...rest.split(" "), "archived"].map(async (path) =>
      done(path.replace("/", "-"), await ui.open(`/${path}`)),
    ),
  );
} finally {
  await ui.stop();
}
if (problems.length > 0) {
  console.error(problems.join("\n"));
  process.exitCode = 1;
}
