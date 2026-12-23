import type { LazyNamespace } from "./lazy/add";
import { resources } from "./resources";
import { startResources } from "./start";

// Each lazily registered namespace with the pages that render it and one of
// its keys.
const pages: [LazyNamespace, string, string, () => Promise<unknown>][] = [
  ["logs", "LogPage", "title", () => import("../logs/LogPage")],
  ["mcp", "ProjectsPage", "section", () => import("../pages/ProjectsPage")],
  ["mcp", "SettingsPage", "section", () => import("../pages/SettingsPage")],
  [
    "notifications",
    "SettingsPage",
    "title",
    () => import("../pages/SettingsPage"),
  ],
  ["projects", "ArchivedPage", "title", () => import("../pages/ArchivedPage")],
  ["projects", "ProjectsPage", "title", () => import("../pages/ProjectsPage")],
  ["projects", "SettingsPage", "title", () => import("../pages/SettingsPage")],
  ["settings", "ProjectsPage", "title", () => import("../pages/ProjectsPage")],
  ["settings", "SettingsPage", "title", () => import("../pages/SettingsPage")],
  ["system", "SystemPage", "title", () => import("../system/SystemPage")],
  ["system", "UsagePage", "title", () => import("../usage/UsagePage")],
];

const lazyNamespaces = Object.keys(resources.en).filter(
  (ns) => !(ns in startResources.en),
) as LazyNamespace[];

// Every source file by its path under src, tests aside.
const sources = new Map(
  Object.entries(
    import.meta.glob<string>("../**/*.{ts,tsx}", {
      query: "?raw",
      import: "default",
      eager: true,
    }),
  )
    .filter(([path]) => !/\.test\.|\.d\.ts$|\/test\//.test(path))
    .map(([path, src]) => [
      new URL(path, "file:///i18n/").pathname.slice(1),
      src,
    ]),
);

// reach is the module at path and all it imports statically: what a chunk
// that starts with it loads. Types are no imports.
function reach(path: string, seen = new Set<string>()): Set<string> {
  const src = sources.get(path);
  if (src === undefined || seen.has(path)) return seen;
  seen.add(path);
  const specs = src.matchAll(
    /^(?:import|export)\s+(?!type\b)(?:[^"';]*?\sfrom\s+)?"(\.[^"]*)"/gm,
  );
  for (const [, spec] of specs) {
    const at = new URL(spec, `file:///${path}`).pathname
      .slice(1)
      .replace(/\/$/, "");
    const file = [".ts", ".tsx", "/index.ts", "/index.tsx"]
      .map((end) => (at === "" ? end.slice(1) : at + end))
      .find((p) => sources.has(p));
    if (file !== undefined) reach(file, seen);
  }
  return seen;
}

// users are the modules that ask for texts of the namespace by its name.
const users = (modules: Set<string>, ns: string) =>
  [...modules].filter((path) =>
    new RegExp(`(?:useTranslation\\(\\s*|\\bns:\\s*)"${ns}"`).test(
      sources.get(path) ?? "",
    ),
  );

describe("lazily registered namespaces", () => {
  it("are not among the texts the app starts with", () => {
    expect([...lazyNamespaces].sort()).toEqual([
      "logs",
      "mcp",
      "notifications",
      "projects",
      "settings",
      "system",
    ]);
    const start = reach("main.tsx");
    expect(start.size).toBeGreaterThan(100);
    expect(start).toContain("i18n/start.ts");
    // It holds all namespaces.
    expect(start).not.toContain("i18n/resources.ts");
    for (const ns of lazyNamespaces) {
      expect(start).not.toContain(`i18n/lazy/${ns}.ts`);
      expect(start).not.toContain(`i18n/locales/en/${ns}.ts`);
      expect(users(new Set(sources.keys()), ns)).not.toEqual([]);
      // Before a lazy page came, these would show raw keys.
      expect(users(start, ns)).toEqual([]);
    }
  });

  it("come with every lazy part that uses them", () => {
    const parts = [...sources].flatMap(([path, src]) =>
      [...src.matchAll(/\bimport\("(\.[^"]*)"\)/g)].map(
        ([, spec]) =>
          `${new URL(spec, `file:///${path}`).pathname.slice(1)}.tsx`,
      ),
    );
    expect(parts).toContain("usage/UsagePage.tsx");
    const missing = parts.flatMap((part) => {
      const modules = reach(part);
      expect(modules.size, part).toBeGreaterThan(1);
      return lazyNamespaces
        .filter(
          (ns) =>
            users(modules, ns).length > 0 && !modules.has(`i18n/lazy/${ns}.ts`),
        )
        .map((ns) => `${part}: ${ns}`);
    });
    expect(missing).toEqual([]);
  });

  it.each(pages)("%s is registered by %s", async (ns, _page, key, load) => {
    // Modules as at the app's start: the setup file registered them all.
    vi.resetModules();
    const { default: i18n } = await import(".");
    for (const lazy of lazyNamespaces) i18n.removeResourceBundle("en", lazy);
    expect(i18n.exists(key, { ns })).toBe(false);

    await load();

    const texts: Record<string, unknown> = resources.en[ns];
    expect(texts[key]).toEqual(expect.any(String));
    expect(i18n.t(key as never, { ns })).toBe(texts[key]);
  });
});
