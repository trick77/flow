// Records the README's animations (docs/images/*.webp): the real UI in a
// headless Chromium over a stubbed API, one still per scene (scenes.ts), put
// together by img2webp (brew install webp). From ui/:
//
//   npm install --no-save playwright && npx playwright install chromium
//   node readme/record.mjs [dir for the stills]
//
// Playwright stays out of package.json: nothing else in ui/ needs it.
/* global console, document, Event, EventTarget, localStorage, MessageEvent, process, queueMicrotask, URL, window */
import { execFileSync } from "node:child_process";
import { mkdirSync, mkdtempSync, statSync } from "node:fs";
import { tmpdir } from "node:os";
import { join, resolve } from "node:path";
import { chromium } from "playwright";
import { createServer } from "vite";

import { recordings } from "./scenes.ts";

const root = resolve(import.meta.dirname, "..");
const images = resolve(root, "../docs/images");
const stills = process.argv[2]
  ? resolve(process.argv[2])
  : mkdtempSync(join(tmpdir(), "flow-readme-"));
mkdirSync(stills, { recursive: true });

// The page column alone: the rail is left of the clip, the composer hidden.
const RAIL = 60;
const WIDTH = 1040;
// Pages open at the same time.
const WORKERS = 4;

const server = await createServer({
  root,
  logLevel: "error",
  server: { host: "127.0.0.1", port: 5199, proxy: {} },
});
await server.listen();
const base = server.resolvedUrls.local[0].replace(/\/$/, "");
const host = new URL(base).host;

const browser = await chromium.launch();
const options = {
  deviceScaleFactor: 1.6,
  colorScheme: "dark",
  reducedMotion: "reduce",
  locale: "en-CH",
  timezoneId: "Europe/Zurich",
};

async function still({ scene, height, file }) {
  // A context each: the clock is the context's, not the page's.
  const context = await browser.newContext({
    ...options,
    viewport: { width: WIDTH + RAIL, height },
  });
  const page = await context.newPage();
  const errors = [];
  page.on("pageerror", (e) => errors.push(e.message));
  await page.clock.setFixedTime(scene.now);
  await page.route(
    (url) => url.host === host && url.pathname.startsWith("/api/"),
    (route) => {
      const body = scene.api[new URL(route.request().url()).pathname];
      return body === undefined
        ? route.fulfill({ status: 404, json: { code: "not_found" } })
        : route.fulfill({ json: body });
    },
  );
  await page.addInitScript(
    ({ session, events }) => {
      localStorage.setItem("flow.sidebar.rail", "1");
      // The log, read back at once; every other stream opens and stays quiet.
      window.EventSource = class extends EventTarget {
        readyState = 1;
        constructor(url) {
          super();
          queueMicrotask(() => {
            this.dispatchEvent(new Event("open"));
            if (!String(url).includes(`/api/sessions/${session}/events`))
              return;
            const frames = [
              ...events,
              { v: 1, ts: "", session, kind: "stream.caught_up", data: {} },
            ];
            for (const e of frames)
              this.dispatchEvent(
                new MessageEvent("flow", { data: JSON.stringify(e) }),
              );
          });
        }
        close() {}
      };
    },
    { session: scene.session, events: scene.events },
  );
  await page.goto(`${base}/session/${scene.session}`);
  await page.locator(".page-title").waitFor();
  await page.addStyleTag({
    content: ".factory-dock { display: none !important }",
  });
  await page.evaluate(() => document.fonts.ready);
  await page.waitForLoadState("networkidle");
  // The page brings the latest word into view; the stills all start at its top.
  await page.evaluate(() => {
    for (const el of document.querySelectorAll(".page")) el.scrollTop = 0;
  });
  const target = scene.point
    ? page.getByRole("button", { name: scene.point, exact: true }).first()
    : scene.click && page.getByText(scene.click).first();
  if (target) {
    const box = await target.boundingBox();
    const at = {
      x: box.x + box.width * 0.62,
      y: box.y + box.height * 0.5,
    };
    await page.mouse.move(at.x, at.y);
    if (scene.click) await page.mouse.click(at.x, at.y);
    await page.evaluate(({ x, y }) => {
      const el = document.createElement("div");
      el.style.cssText = `position:fixed;left:${x}px;top:${y}px;z-index:9999;pointer-events:none`;
      el.innerHTML =
        '<svg width="22" height="30" viewBox="0 0 11 15"><path d="M0 0v12l3-2.6L5 14l2-.9-2-4.4h4z" fill="#fff" stroke="#000" stroke-width=".8"/></svg>';
      document.body.append(el);
    }, at);
  }
  await page.screenshot({
    path: file,
    clip: { x: RAIL, y: 0, width: WIDTH, height },
    animations: "disabled",
  });
  await context.close();
  if (errors.length > 0) throw new Error(`${scene.name}: ${errors.join("; ")}`);
}

const stillsOf = recordings.map(({ name, height, scenes }) => ({
  name,
  list: scenes.map((scene, i) => ({
    scene,
    height,
    file: join(
      stills,
      `${name}-${String(i + 1).padStart(2, "0")}-${scene.name}.png`,
    ),
  })),
}));
try {
  const queue = stillsOf.flatMap((r) => r.list);
  const work = async () => {
    for (let next = queue.shift(); next; next = queue.shift())
      await still(next);
  };
  await Promise.all(Array.from({ length: WORKERS }, work));
} finally {
  await browser.close();
  await server.close();
}

for (const { name, list } of stillsOf) {
  const out = join(images, `${name}.webp`);
  const frames = list.flatMap(({ scene, file }) => [
    ...["-d", String(scene.hold), "-lossy", "-q", "80", "-m", "4"],
    file,
  ]);
  execFileSync("img2webp", ["-loop", "0", "-sharp_yuv", ...frames, "-o", out]);
  console.log(
    `${out}: ${list.length} stills, ${Math.round(statSync(out).size / 1024)} KiB`,
  );
}
console.log(`stills in ${stills}`);
