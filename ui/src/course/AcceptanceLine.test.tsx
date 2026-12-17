import { fireEvent, render, screen } from "@testing-library/react";

import type { Course, CourseStep, SessionSummary } from "../api/types.gen";
import { now, shownCurrent } from "./model";
import { orderOf, slipOf } from "./order";
import { resultData, resultPrint } from "./results/data";
import { WaitLine, waitOf } from "./WaitLine";

const step = (
  id: CourseStep["id"],
  state: CourseStep["state"],
  more: Partial<CourseStep> = {},
): CourseStep => ({ id, state, round: 1, ...more });

const acceptance: Course["acceptance"] = {
  criteria: [
    { id: "AC-1", text: "Kept", result: "met", evidence: "theme.ts:12" },
    { id: "AC-2", text: "Follows", result: "changed", note: "Once" },
    { id: "AC-3", text: "Shown", result: "not_checked" },
  ],
  extras: [{ what: "A reset button", where: "theme.ts:40" }],
};

// A build from a spec whose merge waits, its acceptance in this state.
const build = (
  state: CourseStep["state"],
  a: Course["acceptance"] = acceptance,
): Course => ({
  steps: [
    step("spec", "done"),
    step("units", "done"),
    step("code_review", "done"),
    step("acceptance", state),
    step("gate", "done"),
    step("merge", "pending"),
    step("release", "pending"),
  ],
  pull: { number: 20 },
  ...(a && { acceptance: a }),
});

const session = (c: Course) =>
  ({
    id: "s1",
    status: "idle",
    lastActivityAt: "2026-12-17T10:00:00Z",
    course: c,
  }) as unknown as SessionSummary;

const line = (c: Course) => {
  const say = vi.fn();
  render(
    <WaitLine
      kind="merge"
      sessionId="s1"
      course={c}
      say={{ say, held: false, failed: false }}
    />,
  );
  return say;
};

describe("acceptance", () => {
  it("never keeps a merge from the owner, whatever it says", () => {
    for (const state of ["done", "stale", "missing"] as const) {
      const c = build(state);
      expect(shownCurrent(c)?.id).toBe("merge");
      expect(
        waitOf(c, now(session(c), []), undefined, {
          idle: true,
          sending: false,
        }),
      ).toEqual({ kind: "merge", repo: undefined });
    }
  });

  it("stands in Inspection between the code review and the gate", () => {
    const s = session(build("done"));
    const slip = slipOf(orderOf(s, [s])!, { started: [] });
    expect(
      slip.stations
        .find((x) => x.station === "inspection")
        ?.rows.map((r) => r.id),
    ).toEqual(["code_review", "acceptance", "gate"]);
  });

  it("stamps a check nobody ran open, no alarm for its station", () => {
    const s = session(build("missing"));
    const slip = slipOf(orderOf(s, [s])!, { started: [] });
    const at = slip.stations.find((x) => x.station === "inspection");
    expect(at?.rows.find((r) => r.id === "acceptance")?.stamp).toBe("open");
    expect(at?.stamp).toBe("open");
  });

  it("has a result once answered, a further answer is a new one", () => {
    const c = build("done");
    expect(resultData(build("running"), step("acceptance", "running"))).toBe(
      undefined,
    );
    const print = (state: CourseStep["state"], round: number, at: string) =>
      resultPrint(c, step("acceptance", state, { round, at }));
    const [one, two] = ["2026-12-17T10:00:00Z", "2026-12-17T11:00:00Z"];
    const first = print("done", 1, one);
    // Stale, or put back by a further check that failed: the same answer.
    expect(print("stale", 1, one)).toBe(first);
    expect(print("done", 2, one)).toBe(first);
    expect(print("done", 2, two)).not.toBe(first);
  });
});

describe("AcceptanceLine", () => {
  it("opens only what is not met, the rest on a click", () => {
    const say = line(build("done"));
    const box = screen.getByRole("region", { name: "Acceptance" });
    expect(box).toHaveTextContent(/1 of 3 met.*AC-2 changed.*AC-3 not checked/);
    expect(box).toHaveTextContent("1 not in the spec");
    expect(box).not.toHaveTextContent("AC-1");
    expect(box).not.toHaveTextContent("A reset button");
    fireEvent.click(screen.getByRole("button", { name: "Show all" }));
    expect(box).toHaveTextContent("AC-1 Kept");
    expect(box).toHaveTextContent("A reset button");
    // A criterion nobody could check is nothing to fix.
    fireEvent.click(screen.getByRole("button", { name: "Ask for a fix" }));
    expect(say).toHaveBeenCalledExactlyOnceWith(
      expect.stringMatching(/^Bring AC-2 in line/),
    );
  });

  it("is one line when all is met", () => {
    line(
      build("done", {
        criteria: [{ id: "AC-1", text: "Kept", result: "met" }],
      }),
    );
    const box = screen.getByRole("region", { name: "Acceptance" });
    expect(box).toHaveTextContent("1 criterion met");
    expect(box.querySelector("li")).toBeNull();
    expect(screen.queryByRole("button", { name: "Ask for a fix" })).toBeNull();
  });

  it("offers the check when it is stale or missing", () => {
    const say = line(build("stale"));
    expect(screen.getByRole("region")).toHaveTextContent(
      "from before the last changes",
    );
    expect(screen.queryByRole("button", { name: "Ask for a fix" })).toBeNull();
    fireEvent.click(screen.getByRole("button", { name: "Check again" }));
    expect(say).toHaveBeenCalledTimes(1);
  });

  it("says when nobody checked, and nothing without the step", () => {
    const c = build("missing");
    delete c.acceptance;
    line(c);
    expect(screen.getByRole("region")).toHaveTextContent(
      "not checked against the spec",
    );
    expect(screen.getByRole("button", { name: "Check it" })).toBeEnabled();
  });

  it("shows nothing in a course without the step", () => {
    const c = build("done");
    c.steps = c.steps.filter((s) => s.id !== "acceptance");
    line(c);
    expect(screen.queryByRole("region")).toBeNull();
  });
});
