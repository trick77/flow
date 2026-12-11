import {
  pathForRoute,
  routeFromLocation,
  routeFromPath,
  type Route,
} from "./route";

describe("route", () => {
  it("round-trips every view", () => {
    const routes: Route[] = [
      { view: "session", id: "s1" },
      { view: "new" },
      { view: "projects" },
      { view: "settings" },
      { view: "network" },
      { view: "archived" },
      { view: "logs" },
      { view: "usage" },
      { view: "system" },
    ];
    for (const r of routes) expect(routeFromPath(pathForRoute(r))).toEqual(r);
    expect(pathForRoute({ view: "settings" })).toBe("/settings");
    expect(pathForRoute({ view: "network" })).toBe("/settings/network");
    expect(routeFromPath("/settings/network/")).toEqual({ view: "network" });
    expect(routeFromPath("/network")).toBeNull();
    expect(pathForRoute({ view: "usage" })).toBe("/usage");
    expect(routeFromPath("/usage")).toEqual({ view: "usage" });
    expect(pathForRoute({ view: "system" })).toBe("/system");
    expect(routeFromPath("/system/")).toEqual({ view: "system" });
    expect(pathForRoute({ view: "session", id: "s1" })).toBe("/session/s1");
  });

  it("encodes a session id and reads it back", () => {
    for (const id of ["a/b", "a b", "50%", "a?b#c"]) {
      const path = pathForRoute({ view: "session", id });
      expect(path.slice("/session/".length)).not.toMatch(/[/ ?#]/);
      expect(routeFromPath(path)).toEqual({ view: "session", id });
    }
    expect(pathForRoute({ view: "session", id: "a/b c%" })).toBe(
      "/session/a%2Fb%20c%25",
    );
  });

  it("reads the schedules page and a schedule's own page", () => {
    expect(routeFromPath("/schedules")).toEqual({ view: "schedules" });
    expect(pathForRoute({ view: "schedules" })).toBe("/schedules");
    expect(routeFromPath("/schedules/sc1")).toEqual({
      view: "schedules",
      id: "sc1",
    });
    expect(routeFromPath("/schedules/sc1/")).toEqual({
      view: "schedules",
      id: "sc1",
    });
    expect(pathForRoute({ view: "schedules", id: "sc1" })).toBe(
      "/schedules/sc1",
    );
    for (const id of ["a/b", "a b", "50%", "a?b#c"]) {
      const path = pathForRoute({ view: "schedules", id });
      expect(path.slice("/schedules/".length)).not.toMatch(/[/ ?#]/);
      expect(routeFromPath(path)).toEqual({ view: "schedules", id });
    }
    expect(routeFromPath("/schedules/a/b")).toBeNull();
    expect(routeFromPath("/schedules/%E0%A4%A")).toBeNull();
    // The older query spelling names pages only.
    expect(routeFromLocation("/schedules/sc1", "?session=s2")).toEqual({
      view: "schedules",
      id: "sc1",
    });
  });

  it("takes one trailing slash", () => {
    expect(routeFromPath("/settings/")).toEqual({ view: "settings" });
    expect(routeFromPath("/session/s1/")).toEqual({
      view: "session",
      id: "s1",
    });
    expect(routeFromPath("/settings//")).toBeNull();
  });

  it("reads nothing else from a path", () => {
    expect(routeFromPath("/")).toBeNull();
    expect(routeFromPath("")).toBeNull();
    expect(routeFromPath("/session")).toBeNull();
    expect(routeFromPath("/session/")).toBeNull();
    expect(routeFromPath("/session/a/b")).toBeNull();
    expect(routeFromPath("/session/%E0%A4%A")).toBeNull();
    expect(routeFromPath("/elsewhere")).toBeNull();
    expect(routeFromPath("/Settings")).toBeNull();
    expect(routeFromPath("/session")).toBeNull();
  });

  it("reads the query older links carry, the path first", () => {
    expect(routeFromLocation("/", "?session=s2")).toEqual({
      view: "session",
      id: "s2",
    });
    expect(routeFromLocation("/", "?view=settings")).toEqual({
      view: "settings",
    });
    expect(routeFromLocation("/", "?view=projects")).toEqual({
      view: "projects",
    });
    expect(routeFromLocation("/logs", "?session=s2")).toEqual({
      view: "logs",
    });
    expect(routeFromLocation("/", "?session=")).toBeNull();
    expect(routeFromLocation("/", "?view=logs")).toBeNull();
    expect(routeFromLocation("/", "")).toBeNull();
    expect(routeFromLocation("/", "?other=1")).toBeNull();
  });
});
