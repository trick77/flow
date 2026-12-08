import { ApiError, createProject } from "../api";
import type { Project } from "../api/types.gen";

const TRIES = 5;

const numbered = (base: string, n: number) => (n === 1 ? base : `${base} ${n}`);

// scratchNumber is the number in the name scratchName gives.
function scratchNumber(
  projects: readonly { name: string }[],
  base: string,
  from: number,
): number {
  const taken = new Set(projects.map((p) => p.name.toLowerCase()));
  let n = from;
  while (taken.has(numbered(base, n).toLowerCase())) n++;
  return n;
}

// scratchName is the first of base, "base 2", "base 3", … (from the from-th
// on) that no project in the list is named (case ignored).
export function scratchName(
  projects: readonly { name: string }[],
  base: string,
  from = 1,
): string {
  return numbered(base, scratchNumber(projects, base, from));
}

// isScratch tells a scratch project; an absent kind reads as standard.
export const isScratch = (p: Pick<Project, "kind">): boolean =>
  p.kind === "scratch";

// unusedScratch is the first scratch project in the list (oldest first) none
// of the given sessions belongs to; the caller passes the ones that count
// (the open ones). A new scratch project reuses it instead of making one.
export function unusedScratch(
  projects: readonly Project[],
  sessions: readonly { projectId: string }[],
): Project | undefined {
  const used = new Set(sessions.map((s) => s.projectId));
  return projects.find((p) => isScratch(p) && !used.has(p.id));
}

// createScratch makes an empty project under the first free scratch name; a
// name taken meanwhile (conflict on name) moves on to the next number, at
// most five tries, then the error is thrown.
export async function createScratch(
  projects: readonly { name: string }[],
  base: string,
): Promise<Project> {
  let from = 1;
  for (let tries = 1; ; tries++) {
    const n = scratchNumber(projects, base, from);
    try {
      return await createProject({
        name: numbered(base, n),
        repos: [],
        kind: "scratch",
      });
    } catch (err) {
      const taken =
        err instanceof ApiError &&
        err.code === "conflict" &&
        err.field === "name";
      if (!taken || tries === TRIES) throw err;
      from = n + 1;
    }
  }
}
