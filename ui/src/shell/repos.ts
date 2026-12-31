import type { Project, SessionSummary } from "../api/types.gen";

// repoName is a repository's name without its owner. Unique within a project:
// the server refuses a second repository with the same directory.
export const repoName = (fullName: string): string =>
  fullName.split("/").pop() || fullName;

// One array for every session without any: a new one each time would render
// the session view again.
const NONE: readonly string[] = [];

// toldRepos is the repositories a session shows it works in: none in a
// project with one, whose name says it already.
export const toldRepos = (
  project: Project | undefined,
  session: SessionSummary,
): readonly string[] =>
  project && project.repos.length > 1 ? session.repos : NONE;
