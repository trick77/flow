import type { startResources } from "../i18n/start";

// View is what the centre column shows: a session, the start of a new one,
// or one of the pages.
export type View =
  | "session"
  | "new"
  | "projects"
  | "settings"
  | "network"
  | "archived"
  | "schedules"
  | "signals"
  | "logs"
  | "usage"
  | "system";

type StartTexts = (typeof startResources)["en"];
type PageTitle = {
  [N in keyof StartTexts]: { ns: N; key: keyof StartTexts[N] };
}[keyof StartTexts];

// PAGE_TITLES is each page's name in the tab title; a new View without one
// does not compile. Only namespaces the app starts with: the title stands
// before a lazy page's chunk, and its texts, are there.
export const PAGE_TITLES = {
  new: { ns: "common", key: "newSession" },
  projects: { ns: "shell", key: "projects" },
  settings: { ns: "shell", key: "settings" },
  network: { ns: "egress", key: "title" },
  archived: { ns: "sidebar", key: "archived" },
  schedules: { ns: "schedules", key: "title" },
  signals: { ns: "signals", key: "title" },
  logs: { ns: "shell", key: "log" },
  usage: { ns: "usage", key: "title" },
  system: { ns: "shell", key: "system" },
} as const satisfies Record<Exclude<View, "session">, PageTitle>;

// NETWORK_PATH is the network page's address; OLD_NETWORK_PATH the one
// notifications sent before it still carry.
const NETWORK_PATH = "/network";
const OLD_NETWORK_PATH = "/settings/network";

// SettingsTab is one of the Settings page's tabs. "general", the first, is
// the plain "/settings" address.
export type SettingsTab = "general" | "agent" | "connections" | "sandbox";

// Route is what the address names: a session, or a page. The schedules page
// with an id is that schedule's own page; so is a signal's own page; the
// settings page with a tab is that tab's address (no tab: General).
export type Route =
  | { view: "session"; id: string }
  | { view: "schedules"; id?: string }
  | { view: "signals"; id?: string }
  | { view: "settings"; tab?: SettingsTab }
  | { view: Exclude<View, "session" | "schedules" | "signals" | "settings"> };

const pages: readonly Exclude<View, "session" | "network">[] = [
  "new",
  "projects",
  "settings",
  "archived",
  "schedules",
  "signals",
  "logs",
  "usage",
  "system",
];

// decoded is a path segment as written; null for one that does not decode
// or is empty.
function decoded(segment: string): string | null {
  try {
    return decodeURIComponent(segment) || null;
  } catch {
    return null;
  }
}

// routeFromPath reads a canonical path ("/session/<id>", "/new",
// "/projects", "/settings", "/settings/<tab>", "/network" (and its old
// address "/settings/network"), "/archived", "/schedules", "/schedules/<id>", "/signals", "/signals/<id>",
// "/logs", "/usage", "/system"), one trailing slash tolerated; anything else
// is null.
export function routeFromPath(pathname: string): Route | null {
  const path =
    pathname.length > 1 && pathname.endsWith("/")
      ? pathname.slice(0, -1)
      : pathname;
  if (path === NETWORK_PATH || path === OLD_NETWORK_PATH)
    return { view: "network" };
  const session = /^\/session\/([^/]+)$/.exec(path);
  if (session) {
    const id = decoded(session[1]);
    return id === null ? null : { view: "session", id };
  }
  const schedule = /^\/schedules\/([^/]+)$/.exec(path);
  if (schedule) {
    const id = decoded(schedule[1]);
    return id === null ? null : { view: "schedules", id };
  }
  const settings = /^\/settings(?:\/([^/]+))?$/.exec(path);
  if (settings) {
    const tab = settings[1];
    // "/settings/general" is General, spelled out.
    if (tab === undefined || tab === "general") return { view: "settings" };
    return tab === "agent" || tab === "connections" || tab === "sandbox"
      ? { view: "settings", tab }
      : null;
  }
  const signal = /^\/signals\/([^/]+)$/.exec(path);
  if (signal) {
    const id = decoded(signal[1]);
    return id === null ? null : { view: "signals", id };
  }
  const page = pages.find((p) => path === `/${p}`);
  return page ? { view: page } : null;
}

// routeFromLocation reads the path, else the query older links and
// notifications carry (?session=<id>, ?view=settings|projects).
export function routeFromLocation(
  pathname: string,
  search: string,
): Route | null {
  const route = routeFromPath(pathname);
  if (route) return route;
  const q = new URLSearchParams(search);
  const session = q.get("session");
  if (session !== null) {
    return session === "" ? null : { view: "session", id: session };
  }
  const view = q.get("view");
  if (view === "settings") return { view };
  if (view === "projects") return { view };
  return null;
}

// specFromSearch is the spec session a New session address asks to build
// from (/new?spec=<id>); undefined: none.
export function specFromSearch(search: string): string | undefined {
  return new URLSearchParams(search).get("spec") || undefined;
}

// pathForRoute is the canonical path of a route.
export function pathForRoute(route: Route): string {
  if (route.view === "session") {
    return `/session/${encodeURIComponent(route.id)}`;
  }
  if (route.view === "schedules" && route.id !== undefined) {
    return `/schedules/${encodeURIComponent(route.id)}`;
  }
  if (route.view === "signals" && route.id !== undefined) {
    return `/signals/${encodeURIComponent(route.id)}`;
  }
  if (route.view === "network") return NETWORK_PATH;
  if (
    route.view === "settings" &&
    route.tab !== undefined &&
    route.tab !== "general"
  ) {
    return `/settings/${route.tab}`;
  }
  return `/${route.view}`;
}
