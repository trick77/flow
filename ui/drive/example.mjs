// How to drive the UI, and the proof that it still can be: a screenshot
// of every page. Fails on a page error and on an API path data.ts lacks.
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
/* global console, process */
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
const done = async (name, view) => {
  console.log(await view.shot(name));
  problems.push(
    ...view.log.errors.map((e) => `${name}: ${e}`),
    ...view.log.missing.map((p) => `${name}: no data for ${p}`),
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
  const rest = "projects settings/network usage system logs schedules signals";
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
