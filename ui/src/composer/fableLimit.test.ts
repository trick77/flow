import type { UsageLimit } from "../api/types.gen";
import { fableFull } from "./fableLimit";

describe("fableFull", () => {
  const now = Date.parse("2026-12-19T12:00:00Z");
  const full = (over: Partial<UsageLimit>) =>
    fableFull(
      {
        limits: [
          {
            provider: "claude",
            limitType: "seven_day_overage_included",
            status: "rejected",
            changedAt: "2026-12-18T12:00:00Z",
            ...over,
          },
        ],
        history: [],
      },
      now,
    );

  it("drops a report without a reset after a week, the window's length", () => {
    expect(full({})).toBe(true);
    expect(full({ changedAt: "2026-12-12T11:59:00Z" })).toBe(false);
    expect(
      full({
        changedAt: "2026-12-12T11:59:00Z",
        resetsAt: "2026-12-19T13:00:00Z",
      }),
    ).toBe(true);
  });

  it("reads Fable's window alone", () => {
    expect(full({ limitType: "seven_day" })).toBe(false);
  });
});
