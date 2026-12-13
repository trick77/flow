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
  | "logs"
  | "usage"
  | "system";

// NETWORK_PATH is the network page's address, a page under Settings.
const NETWORK_PATH = "/settings/network";

// Route is what the address names: a session, or a page. The schedules page
// with an id is that schedule's own page.
export type Route =
  | { view: "session"; id: string }
  | { view: "schedules"; id?: string }
  | { view: Exclude<View, "session" | "schedules"> };

const pages: readonly Exclude<View, "session" | "network">[] = [
  "new",
  "projects",
  "settings",
  "archived",
  "schedules",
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
// "/projects", "/settings", "/settings/network", "/archived", "/schedules",
// "/schedules/<id>", "/logs", "/usage", "/system"), one trailing slash
// tolerated; anything else is null.
export function routeFromPath(pathname: string): Route | null {
  const path =
    pathname.length > 1 && pathname.endsWith("/")
      ? pathname.slice(0, -1)
      : pathname;
  if (path === NETWORK_PATH) return { view: "network" };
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
  if (view === "settings" || view === "projects") return { view };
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
  if (route.view === "network") return NETWORK_PATH;
  return `/${route.view}`;
}
