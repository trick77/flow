// Drives the real UI without a backend: this tree on a Vite dev server, the
// API stubbed (data.ts), one headless browser. For the acceptance check, a
// look at a change, and the README's recordings (readme/record.mjs).
// drive/example.mjs shows the use.
//
// Playwright is not in package.json: Flow's sandbox has it globally; elsewhere
// npm install --no-save playwright && npx playwright install chromium
/* global document, Event, EventTarget, localStorage, location, MessageEvent, process, queueMicrotask, sessionStorage, structuredClone, URL, window */
import { mkdirSync, readFileSync, rmSync } from "node:fs";
import { resolve } from "node:path";
import { chromium, webkit } from "playwright";
import { createServer } from "vite";

import { base, NOW, session } from "./data.ts";

const root = resolve(import.meta.dirname, "..");

// start brings up the server and the browser; shots is the directory shot()
// writes to; engine "webkit" shows Safari's layout (not iOS's touch scrolling).
// Always stop(), also after a failure.
export async function start({ shots, engine = "chromium" } = {}) {
  if (shots) mkdirSync(shots, { recursive: true });
  // A port and a cache of its own: several runs share the machine, and two of
  // one tree would rewrite each other's prebuilt modules.
  const cacheDir = resolve(root, `node_modules/.vite-drive-${process.pid}`);
  const server = await createServer({
    root,
    cacheDir,
    logLevel: "error",
    server: { host: "127.0.0.1", port: 0, proxy: {} },
  });
  let browser;
  const stop = async () => {
    await browser?.close();
    await server.close();
    rmSync(cacheDir, { recursive: true, force: true });
  };
  try {
    await server.listen();
    browser = await { chromium, webkit }[engine].launch();
  } catch (err) {
    await stop();
    throw err;
  }
  const url = `http://127.0.0.1:${server.httpServer.address().port}`;
  return {
    url,
    stop,
    open: (path, options) => open({ browser, url, shots }, path, options),
  };
}

// open shows path on a page of its own.
//   api      answers by path (or path?query), over base()'s; bare: these alone
//   hold     paths left unanswered until release(path): a loading state
//   stored   localStorage of the first visit, a reload keeps what the app wrote
//   events   a session's log by its id
//   scale    2: at 1 small letters look squeezed in a screenshot
//   motion   the page's prefers-reduced-motion: "reduce" or "no-preference"
//   video    a directory: the page is recorded into it, the file is whole after
//            close() (page.video().path())
//   fixed    false: the real clock, now is unused. The fixed one also swaps
//            requestAnimationFrame for a timer, so no frame could be measured
async function open(
  { browser, url, shots },
  path,
  {
    api = {},
    bare = false,
    hold = [],
    stored = {},
    events = {},
    now = NOW,
    width = 1440,
    height = 900,
    scale = 2,
    touch = false,
    motion = "reduce",
    video,
    fixed = true,
  } = {},
) {
  const host = new URL(url).host;
  // A context each: the clock is the context's, not the page's.
  const context = await browser.newContext({
    viewport: { width, height },
    deviceScaleFactor: scale,
    colorScheme: "dark",
    reducedMotion: motion,
    locale: "en-CH",
    timezoneId: "Europe/Zurich",
    hasTouch: touch,
    isMobile: touch,
    ...(video && { recordVideo: { dir: video, size: { width, height } } }),
  });
  const page = await context.newPage();
  page.setDefaultTimeout(30_000);
  const state = structuredClone(bare ? api : { ...base(), ...api });
  // errors: what the page threw; missing: API paths and writes nothing here
  // answers, so what the page then shows is no finding; writes: what the UI
  // sent.
  const log = { errors: [], missing: [], writes: [] };
  const gates = new Map(hold.map((p) => [p, Promise.withResolvers()]));
  page.on("pageerror", (e) => log.errors.push(e.message));
  if (fixed) await page.clock.setFixedTime(now);
  // A predicate, not a glob: **/api/** also catches Vite's /src/api modules.
  await page.route(
    (u) => u.host === host && u.pathname.startsWith("/api/"),
    async (route) => {
      const { pathname: p, search } = new URL(route.request().url());
      const method = route.request().method();
      const unknown = (what) => {
        if (!log.missing.includes(what)) log.missing.push(what);
        return route.fulfill({ status: 404, json: { code: "not_found" } });
      };
      if (method !== "GET") {
        const json = route.request().headers()["content-type"];
        const body = json?.startsWith("application/json")
          ? route.request().postDataJSON()
          : undefined;
        if (p !== "/api/presence" && !p.endsWith("/seen"))
          log.writes.push({ method, path: p + search, body });
        const answer = write(state, method, p, body, route.request());
        return answer ? route.fulfill(answer) : unknown(`${method} ${p}`);
      }
      await gates.get(p)?.promise;
      const body =
        state[p + search] ?? state[p] ?? (bare ? undefined : derived(state, p));
      if (body !== undefined) return route.fulfill({ json: body });
      return unknown(p);
    },
  );
  await page.addInitScript(streams, { stored, events });
  await page.goto(url + path);
  await page.evaluate(() => document.fonts.ready);
  if (hold.length === 0) await page.waitForLoadState("networkidle");
  return {
    page,
    state,
    log,
    release: (p) => gates.get(p).resolve(),
    // app sends an event of the app stream (AppEvent): a session, the sandbox
    // or another list changed.
    app: (event) =>
      page.evaluate((e) => {
        for (const es of window.driveStreams)
          if (new URL(es.url, location.href).pathname === "/api/events")
            es.dispatchEvent(
              new MessageEvent("app", { data: JSON.stringify(e) }),
            );
      }, event),
    // live sends events of a session's stream after its log: deltas, or
    // durable ones with the next seq. In the page: window.driveLive.
    live: (sessionId, list) =>
      page.evaluate(([id, l]) => window.driveLive(id, l), [sessionId, list]),
    // shot writes <shots>/<name>.png, of the page or one element (of).
    shot: async (name, { of, ...options } = {}) => {
      const file = resolve(shots, `${name}.png`);
      await (of ?? page).screenshot({
        path: file,
        animations: "disabled",
        ...options,
      });
      return file;
    },
    close: () => context.close(),
  };
}

// streams runs in the page: every stream opens at once; a session's reads its
// log back and is caught up, the app's waits for app().
function streams({ stored, events }) {
  if (!sessionStorage.getItem("drive")) {
    sessionStorage.setItem("drive", "1");
    for (const [k, v] of Object.entries(stored)) localStorage.setItem(k, v);
  }
  const all = (window.driveStreams = []);
  window.driveLive = (id, list) => {
    const path = `/api/sessions/${id}/events`;
    for (const e of list)
      for (const es of [...all])
        if (new URL(es.url, location.href).pathname === path)
          es.dispatchEvent(
            new MessageEvent("flow", { data: JSON.stringify(e) }),
          );
  };
  window.EventSource = class extends EventTarget {
    readyState = 1;
    constructor(url) {
      super();
      this.url = String(url);
      all.push(this);
      queueMicrotask(() => {
        this.dispatchEvent(new Event("open"));
        const id = /\/api\/sessions\/([^/]+)\/events/.exec(this.url)?.[1];
        if (id === undefined) return;
        const frames = [
          ...(events[id] ?? []),
          { v: 1, ts: "", session: id, kind: "stream.caught_up", data: {} },
        ];
        for (const e of frames)
          this.dispatchEvent(
            new MessageEvent("flow", { data: JSON.stringify(e) }),
          );
      });
    }
    close() {
      const at = all.indexOf(this);
      if (at >= 0) all.splice(at, 1);
    }
  };
}

const made = (summary) => ({
  summary,
  dir: "/work/session",
  worktrees: [],
  lastSeq: summary.lastSeq ?? 0,
});

// derived answers a listed session's own paths from the list.
function derived(state, p) {
  const m = /^\/api\/sessions\/([^/]+)(\/previews)?$/.exec(p);
  const own = m && state["/api/sessions"]?.items.find((x) => x.id === m[1]);
  if (!own) return undefined;
  return m[2] ? { items: [] } : made(own);
}

// The API's own word on what a write answers with.
const paths = Object.entries(
  JSON.parse(readFileSync(resolve(root, "../backend/api/openapi.json"), "utf8"))
    .paths,
).map(([p, methods]) => ({
  of: new RegExp(`^${p.replace(/\{[^}]+\}/g, "[^/]+")}$`),
  methods,
}));

// bodyless is the status of a write whose answer has no body; undefined where
// the UI waits for one.
function bodyless(method, p) {
  const answers = paths.find((x) => x.of.test(p) && x.methods[method])?.methods[
    method
  ].responses;
  const ok = Object.keys(answers ?? {}).find((code) => code.startsWith("2"));
  if (ok === undefined || answers[ok].$ref || answers[ok].content)
    return undefined;
  return Number(ok);
}

// write answers a write and keeps it, so the next read shows it; undefined for
// one it does not know and the UI wants an answer to.
function write(state, method, p, body, request) {
  const [, area, id, sub, subId] = p.split("/").slice(1);
  const kept = (o) => ({ json: Object.assign(o, body) });
  const byId = (list) => state[`/api/${list}`]?.items.find((x) => x.id === id);
  switch (`${method} ${area}${id ? "/*" : ""}${sub ? `/${sub}` : ""}`) {
    case "PATCH profile":
      return state[p] && kept(state[p]);
    case "PATCH projects/*": {
      const project = byId("projects");
      return project && kept(project);
    }
    case "PATCH sessions/*": {
      const own = byId("sessions");
      if (!own) return undefined;
      return { json: made(Object.assign(own, body)) };
    }
    case "POST sessions": {
      const summary = session({
        id: "made",
        title: "A session just started",
        projectId: body.projectId,
        provider: body.provider,
        model: body.model,
        mode: body.mode,
        kind: body.kind,
        status: "working",
      });
      state[p]?.items.push(summary);
      return { status: 201, json: made(summary) };
    }
    case "POST sessions/*/messages":
      return { status: 202, json: { messageId: body.clientId, queued: false } };
    case "PUT sessions/*/attachments":
      return {
        json: {
          id: subId,
          name: new URL(request.url()).searchParams.get("name") ?? subId,
          mediaType: "image/png",
          size: request.postDataBuffer()?.length ?? 0,
        },
      };
    // The preview's tab opens and stays empty; its file is in log.writes.
    case "POST sessions/*/previews":
      return {
        json: {
          url: "about:blank",
          expiresAt: new Date(NOW + 60_000).toISOString(),
        },
      };
    case "POST projects/*/ideas": {
      const idea = {
        id: `made-${(state[p] ??= []).length}`,
        projectId: id,
        text: body.text,
        createdAt: new Date(NOW).toISOString(),
      };
      state[p].unshift(idea);
      return { status: 201, json: idea };
    }
    case "PATCH ideas/*":
    case "DELETE ideas/*": {
      const list = Object.entries(state).find(
        ([path, l]) =>
          /^\/api\/projects\/[^/]+\/ideas$/.test(path) &&
          l.some((i) => i.id === id),
      )?.[1];
      if (!list) return undefined;
      const idea = list.find((i) => i.id === id);
      if (method === "DELETE") {
        list.splice(list.indexOf(idea), 1);
        return { status: 204 };
      }
      if (body.text !== undefined) idea.text = body.text;
      if (body.done === true) idea.doneAt = new Date(NOW).toISOString();
      if (body.done === false) delete idea.doneAt;
      return { json: idea };
    }
  }
  const status = bodyless(method.toLowerCase(), p);
  return status && { status };
}
