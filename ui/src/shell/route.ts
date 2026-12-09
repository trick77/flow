// View is what the centre column shows: a session, the start of a new one,
// or one of the pages.
export type View =
  "session" | "new" | "projects" | "settings" | "archived" | "logs" | "usage";

// Route is what the address names: a session, or a page.
export type Route =
  { view: "session"; id: string } | { view: Exclude<View, "session"> };

const pages: readonly Exclude<View, "session">[] = [
  "new",
  "projects",
  "settings",
  "archived",
  "logs",
  "usage",
];

// routeFromPath reads a canonical path ("/session/<id>", "/new",
// "/projects", "/settings", "/archived", "/logs", "/usage"), one trailing slash
// tolerated; anything else is null.
export function routeFromPath(pathname: string): Route | null {
  const path =
    pathname.length > 1 && pathname.endsWith("/")
      ? pathname.slice(0, -1)
      : pathname;
  const session = /^\/session\/([^/]+)$/.exec(path);
  if (session) {
    let id: string;
    try {
      id = decodeURIComponent(session[1]);
    } catch {
      return null;
    }
    return id === "" ? null : { view: "session", id };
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

// pathForRoute is the canonical path of a route.
export function pathForRoute(route: Route): string {
  return route.view === "session"
    ? `/session/${encodeURIComponent(route.id)}`
    : `/${route.view}`;
}
