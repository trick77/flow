import type { SessionStatus } from "../api/types.gen";
import { showsTime, statusClass, statusKey } from "./status";

describe("status", () => {
  it("names each status and picks its dot", () => {
    expect(statusKey("approval")).toBe("statusApproval");
    expect(statusKey("queued")).toBe("statusQueued");
    // Yellow is "your turn": whatever waits on the owner shares one dot.
    for (const s of ["approval", "question", "plan", "waits"] as const) {
      expect(statusClass(s)).toBe("st-approval");
    }
    expect(statusClass("queued")).toBe("st-working");
    expect(statusClass("failed")).toBe("st-failed");
    expect(statusKey("waits")).toBe("statusWaits");
    expect(statusClass("waits")).toBe("st-approval");
    expect(showsTime({ status: "waits", unseen: false })).toBe(false);
  });

  it("reads an unknown status as idle", () => {
    const newer = "paused" as SessionStatus;
    expect(statusKey(newer)).toBe("statusIdle");
    expect(statusClass(newer)).toBe("st-idle");
  });
});
