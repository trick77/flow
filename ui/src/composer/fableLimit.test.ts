import type { AgentCatalog, ClaudeAuth, UsageLimit } from "../api/types.gen";
import { fixtureLines } from "../test/flowEvents";
import { fableFull, specDefault } from "./fableLimit";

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

describe("specDefault on the shared fixture", () => {
  type Case = {
    case: string;
    now: string;
    auths: ClaudeAuth[];
    limit: null | UsageLimit;
    want: "fable" | "opus" | "stored";
  };
  const cases: Case[] = fixtureLines("spec-model.jsonl").map(
    (line) => JSON.parse(line) as Case,
  );
  const catalog = (auths: ClaudeAuth[]): AgentCatalog => ({
    providers: [
      {
        provider: "claude",
        available: true,
        capabilities: {
          taskStop: true,
          taskStopInTurn: true,
          autoAsks: true,
          planApproval: true,
          steer: true,
        },
        claudeAuths: auths,
        models: [
          { id: "claude-fable-5", label: "Fable 5", spec: true },
          { id: "claude-opus-5-5", label: "Opus 5.5", spec: true },
          { id: "claude-haiku-5-5", label: "Haiku 5.5" },
        ],
      },
    ],
    modes: ["plan", "auto"],
  });

  it("covers each want", () => {
    for (const want of ["fable", "opus", "stored"] as const) {
      expect(cases.some((c) => c.want === want)).toBe(true);
    }
  });

  for (const c of cases) {
    it(c.case, () => {
      const full = fableFull(
        { limits: c.limit ? [c.limit] : [], history: [] },
        Date.parse(c.now),
      );
      const choice = specDefault(catalog(c.auths), full);
      if (c.want === "fable") {
        expect(choice?.model.id).toMatch(/^claude-fable-/);
      } else if (c.want === "opus") {
        expect(choice?.model.id).toMatch(/^claude-opus-/);
      } else {
        expect(choice).toBeUndefined();
      }
    });
  }
});
