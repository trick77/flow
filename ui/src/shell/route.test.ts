import {
  pathForRoute,
  routeFromLocation,
  routeFromPath,
  specFromSearch,
  type Route,
} from "./route";

describe("route", () => {
  it("round-trips every view", () => {
    const routes: Route[] = [
      { view: "session", id: "s1" },
      { view: "new" },
      { view: "projects" },
      { view: "settings" },
      { view: "settings", tab: "agent" },
      { view: "settings", tab: "connections" },
      { view: "settings", tab: "sandbox" },
      { view: "network" },
      { view: "archived" },
      { view: "logs" },
      { view: "usage" },
      { view: "system" },
      { view: "schedules" },
      { view: "schedules", id: "sc1" },
      { view: "signals" },
      { view: "signals", id: "sg1" },
    ];
    for (const r of routes) expect(routeFromPath(pathForRoute(r))).toEqual(r);
  });

  it("reads /settings/general as General", () => {
    expect(routeFromPath("/settings/general")).toEqual({ view: "settings" });
    expect(pathForRoute({ view: "settings", tab: "general" })).toBe(
      "/settings",
    );
  });

  it("reads the network page's own address as its view", () => {
    expect(routeFromPath("/settings/network")).toEqual({ view: "network" });
  });

  it("reads nothing under settings but the tabs", () => {
    expect(routeFromPath("/settings/nope")).toBeNull();
    expect(routeFromPath("/settings/general/extra")).toBeNull();
    expect(routeFromPath("/settings/a%20b")).toBeNull();
  });

  it("encodes a session id and reads it back", () => {
    for (const id of ["a/b", "a b", "50%", "a?b#c"]) {
      const path = pathForRoute({ view: "session", id });
      expect(path.slice("/session/".length)).not.toMatch(/[/ ?#]/);
      expect(routeFromPath(path)).toEqual({ view: "session", id });
    }
  });

  it("reads nothing else from a path", () => {
    for (const p of ["/", "/session/", "/session/a/b", "/session/%E0%A4%A"])
      expect(routeFromPath(p)).toBeNull();
  });

  it("reads the query older links carry, the path first", () => {
    expect(routeFromLocation("/", "?session=s2")).toEqual({
      view: "session",
      id: "s2",
    });
    expect(routeFromLocation("/logs", "?session=s2")).toEqual({
      view: "logs",
    });
  });

  it("reads the spec a New session link builds from", () => {
    expect(routeFromLocation("/new", "?spec=sp1")).toEqual({ view: "new" });
    expect(specFromSearch("?project=p1&spec=sp1")).toBe("sp1");
    expect(specFromSearch("?spec=")).toBeUndefined();
    expect(specFromSearch("")).toBeUndefined();
  });
});
