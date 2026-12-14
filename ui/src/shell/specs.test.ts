import { describe, expect, it } from "vitest";

import type { SessionSummary } from "../api/types.gen";
import { archiveGroup, currentSpecId, readySpecs, specLinks } from "./specs";

const at = (d: number) => `2026-12-${String(d).padStart(2, "0")}T10:00:00Z`;

function session(id: string, over: Partial<SessionSummary> = {}) {
  return {
    id,
    projectId: "p",
    title: id,
    status: "idle",
    createdAt: at(1),
    ...over,
  } as SessionSummary;
}

// A build "b" from spec "s1", revision "s2" sent, revision "s3" open.
const cast = [
  session("s1", { kind: "spec", builtBy: "b", specApprovedAt: at(1) }),
  session("b", { specId: "s1", role: "orchestrator", createdAt: at(2) }),
  session("s2", {
    kind: "spec",
    revisionOf: "b",
    revisionSentAt: at(4),
    createdAt: at(3),
  }),
  session("s3", { kind: "spec", revisionOf: "b", createdAt: at(5) }),
  session("ready", { kind: "spec", specApprovedAt: at(6) }),
  session("plain"),
];

describe("specs", () => {
  it("a build works by the revision sent last", () => {
    expect(currentSpecId(cast[1], cast)).toBe("s2");
    expect(currentSpecId(cast[1], cast.slice(0, 2))).toBe("s1");
  });

  it("links a spec to its build, its open revision and whether it holds", () => {
    const old = specLinks(cast[0], cast);
    expect(old).toMatchObject({
      buildId: "b",
      superseded: true,
      openRevision: { id: "s3" },
    });
    expect(specLinks(cast[2], cast).superseded).toBe(false);
    expect(specLinks(cast[1], cast).currentId).toBe("s2");
  });

  it("archives a build's whole group, an open revision alone", () => {
    expect(archiveGroup("s1", cast).sort()).toEqual(["b", "s1", "s2", "s3"]);
    expect(archiveGroup("s3", cast)).toEqual(["s3"]);
    expect(archiveGroup("ready", cast)).toEqual(["ready"]);
    expect(archiveGroup("plain", cast)).toEqual(["plain"]);
  });

  it("offers only approved specs no build holds", () => {
    expect(readySpecs(cast, "p").map((s) => s.id)).toEqual(["ready"]);
  });
});
