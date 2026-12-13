import type { SessionStatus } from "../api/types.gen";
import {
  specBuilt,
  specReady,
  specsBuilt,
  statusClass,
  statusKey,
} from "./status";

describe("status", () => {
  it("names each status and picks its dot", () => {
    expect(statusKey("approval")).toBe("statusApproval");
    expect(statusKey("queued")).toBe("statusQueued");
    expect(statusClass("plan")).toBe("st-question");
    expect(statusClass("queued")).toBe("st-working");
    expect(statusClass("failed")).toBe("st-failed");
  });

  it("reads an unknown status as idle", () => {
    const newer = "paused" as SessionStatus;
    expect(statusKey(newer)).toBe("statusIdle");
    expect(statusClass(newer)).toBe("st-idle");
  });
});

describe("a spec being built", () => {
  const spec = {
    id: "spec",
    kind: "spec" as const,
    specApprovedAt: "2026-12-13T10:00:00Z",
  };
  const builds = specsBuilt([{ specId: "spec" }, {}, { specId: "" }]);

  it("is built once continued or with a build started from it", () => {
    expect([...builds]).toEqual(["spec"]);
    expect(specBuilt(spec, new Set())).toBe(false);
    expect(specBuilt(spec, builds)).toBe(true);
    expect(
      specBuilt(
        { ...spec, specContinuedAt: "2026-12-13T11:00:00Z" },
        new Set(),
      ),
    ).toBe(true);
    expect(specBuilt({ ...spec, kind: "build" }, builds)).toBe(false);
  });

  it("is Ready no more", () => {
    expect(specReady(spec)).toBe(true);
    expect(specReady(spec, true)).toBe(false);
  });
});
