import type { Project } from "../api/types.gen";
import type { ActivityRow } from "../timeline/fold";

// The search line's own fold: which projects a turn's search calls (Read,
// Grep, Glob) looked at, and what each call was for. The activity fold is
// bound to a session; this is the panel's own, built from its rows alone.

// Where a search looked: a project (named from the project list) or the
// archive of one.
export interface SearchPlace {
  kind: "project" | "archive";
  // Set for kind "project".
  project?: Project;
}

// One search step: the call and its pattern or path, short.
export interface SearchStep {
  tool: string;
  target: string;
  place?: SearchPlace;
}

// Only these: any other call (propose_action's, which is a card of its own)
// is no search step.
const SEARCH_TOOL = /^(read|grep|glob)$/i;

// WORK_PREFIX is where the sandbox keeps its projects' checkouts and session
// directories; the next segment is a project's directory (layout.Work).
const WORK_PREFIX = "/srv/flow-work/work/";

// latin spells a few letters Go's layout.Slug does (the ones whose marks do
// not strip): a project's directory is its name in ASCII.
const latin = new Map<string, string>([
  ["æ", "ae"],
  ["ä", "ae"],
  ["œ", "oe"],
  ["ö", "oe"],
  ["ü", "ue"],
  ["ß", "ss"],
  ["þ", "th"],
  ["ð", "d"],
  ["ø", "o"],
  ["đ", "d"],
  ["ł", "l"],
]);

// slug is layout.Slug: lower-case words joined by dashes, diacritics spelled
// in ASCII, at most limit bytes (cut at a dash where there is one), fallback
// when nothing is left.
function slug(text: string, limit: number, fallback: string): string {
  let s = text
    .normalize("NFC")
    .toLowerCase()
    .replace(/[æäœöüßþðøđł]/g, (c) => latin.get(c) ?? c)
    .normalize("NFD")
    .replace(/[\u0300-\u036f]/g, "")
    .replace(/[^a-z0-9]+/g, "-")
    .replace(/^-+|-+$/g, "");
  while (s.length > limit) {
    const i = s.lastIndexOf("-", limit);
    if (i <= 0) {
      s = s.slice(0, limit);
      break;
    }
    s = s.slice(0, i);
  }
  return s === "" ? fallback : s;
}

// idTail is the tail of a project id that ends its directory (layout.ProjectDir).
function idTail(id: string): string {
  const t = id.toLowerCase().replace(/[^a-z0-9]+/g, "");
  return t.length > 6 ? t.slice(t.length - 6) : t;
}

// projectDir is a project's directory under layout.Work, chosen once at its
// creation (layout.ProjectDir): the slug of its name and the id's tail. The
// generated Project type holds no directory of its own; the path's segment
// names a project through this.
export function projectDir(name: string, id: string): string {
  return `${slug(name, 24, "project")}-${idTail(id)}`;
}

// placeForPath reads what a path under the work directory names: the project
// whose directory it is under, or the archive (a path inside .history). A
// path elsewhere names nothing here.
export function placeForPath(
  path: string,
  projects: readonly Project[],
): SearchPlace | undefined {
  if (!path.startsWith(WORK_PREFIX)) return undefined;
  const rest = path.slice(WORK_PREFIX.length);
  const cut = rest.indexOf("/");
  const dir = cut < 0 ? rest : rest.slice(0, cut);
  const inside = cut < 0 ? "" : rest.slice(cut + 1);
  if (dir === "") return undefined;
  if (inside === ".history" || inside.startsWith(".history/")) {
    return { kind: "archive" };
  }
  const tail = idTail(dir);
  const project =
    projects.find((p) => projectDir(p.name, p.id) === dir) ??
    (tail.length === 6
      ? projects.find((p) => idTail(p.id) === tail)
      : undefined);
  return project ? { kind: "project", project } : undefined;
}

// shortTarget is what a step shows: its pattern, or its path without the
// sandbox's work directory in front of it.
function shortTarget(row: { pattern?: string; path?: string }): string {
  const pattern = row.pattern ?? "";
  if (pattern !== "") return pattern;
  const path = row.path ?? "";
  if (path.startsWith(WORK_PREFIX)) {
    const rest = path.slice(WORK_PREFIX.length);
    const cut = rest.indexOf("/");
    if (cut >= 0) return rest.slice(cut + 1);
  }
  return path;
}

// searchSteps takes the turn's Read, Grep and Glob calls, in order.
export function searchSteps(
  rows: readonly ActivityRow[],
  projects: readonly Project[],
): SearchStep[] {
  const steps: SearchStep[] = [];
  for (const row of rows) {
    if (row.type !== "tool") continue;
    const tool = row.name;
    if (!SEARCH_TOOL.test(tool)) continue;
    steps.push({
      tool,
      target: shortTarget(row),
      place: row.path ? placeForPath(row.path, projects) : undefined,
    });
  }
  return steps;
}

// searchPlaces are the places the steps named, in order of their first
// mention, each once.
export function searchPlaces(steps: readonly SearchStep[]): SearchPlace[] {
  const out: SearchPlace[] = [];
  for (const s of steps) {
    const p = s.place;
    if (!p) continue;
    const seen = out.some((o) =>
      o.kind === "archive"
        ? p.kind === "archive"
        : p.kind === "project" && o.project?.id === p.project?.id,
    );
    if (!seen) out.push(p);
  }
  return out;
}
