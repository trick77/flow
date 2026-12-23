import type { DeployProjectTarget } from "../api/types.gen";

// deployTarget is a service one release behind: 0.3.91 runs, 0.3.92 is out.
export const deployTarget = (
  over: Partial<DeployProjectTarget> = {},
  runs: Partial<DeployProjectTarget["target"]> = {},
): DeployProjectTarget => ({
  projectId: "p1",
  server: {
    id: "s1",
    name: "ark",
    url: "https://ark",
    createdAt: "2026-12-01T10:00:00Z",
  },
  repo: "o/noergler",
  release: "v0.3.92",
  releasedAt: "2026-12-05T10:20:00Z",
  behind: true,
  ...over,
  target: {
    project: "noergler",
    service: "app",
    container: "c",
    replicas: 1,
    image: "ghcr.io/o/noergler:latest",
    version: "0.3.91",
    state: "running",
    health: "healthy",
    startedAt: "2026-12-01T10:00:00Z",
    deployable: true,
    ...runs,
  },
});
