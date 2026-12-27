import { fireEvent, render, screen } from "@testing-library/react";

import type { Course, CourseStep, SessionSummary } from "../api/types.gen";
import { PreviewProvider } from "../preview";
import { now, shownCurrent } from "./model";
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

const line = (c: Course, previews = false) => {
  const say = vi.fn();
  render(
    <PreviewProvider sessionId="s1" enabled={previews}>
      <WaitLine
        kind="merge"
        sessionId="s1"
        course={c}
        say={{ say, held: false, failed: false }}
      />
    </PreviewProvider>,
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
      ).toEqual({ kind: "merge", repo: undefined, offer: true });
    }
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
    expect(box).toHaveTextContent(
      /1 of 2 met.*AC-2 changed.*AC-3 not checked yet/,
    );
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

  it("shows the defects it saw at once, each with its screenshot, and asks no fix for them", async () => {
    vi.stubGlobal("fetch", () => Promise.resolve(Response.json({ items: [] })));
    const opened = vi.fn(() => null);
    vi.stubGlobal("open", opened);
    line(
      build("done", {
        criteria: [
          {
            id: "AC-1",
            text: "Kept",
            result: "met",
            evidence: "/w/.scratch/acceptance/kept.png",
            to: "/w/.scratch/acceptance/kept.png",
          },
        ],
        defects: [
          {
            what: "The badge is cut off",
            where: "/w/.scratch/acceptance/badge.png",
            to: "/w/.scratch/acceptance/badge.png",
          },
          { what: "An empty row", where: "/tmp/row.png" },
        ],
      }),
      true,
    );
    const box = screen.getByRole("region", { name: "Acceptance" });
    expect(box).toHaveTextContent("1 criterion met · 2 defects seen");
    expect(box).toHaveTextContent("The badge is cut off");
    // The second lies outside the session: named, nothing to open.
    expect(box).toHaveTextContent("/tmp/row.png");
    expect(screen.queryByRole("button", { name: "Ask for a fix" })).toBeNull();
    // Nothing opens until the previews are known to be on: the path stands.
    expect(box).toHaveTextContent("/w/.scratch/acceptance/badge.png");
    fireEvent.click(await screen.findByRole("button", { name: "Screenshot" }));
    expect(opened).toHaveBeenCalledTimes(1);
    fireEvent.click(screen.getByRole("button", { name: "Show all" }));
    expect(screen.getAllByRole("button", { name: "Screenshot" })).toHaveLength(
      2,
    );
    vi.unstubAllGlobals();
  });

  // What nobody could check yet is no failure: it never counts in "x of y".
  it.each([
    [7, 0, 1, "7 met · AC-8 not checked yet"],
    [5, 0, 3, "5 met · 3 not checked yet"],
    [0, 0, 2, "AC-1 not checked yet · AC-2 not checked yet"],
    [6, 1, 1, "6 of 7 met · AC-7 not met · AC-8 not checked yet"],
    [1, 3, 1, "1 of 4 met · 3 to look at · AC-5 not checked yet"],
    [8, 0, 0, "all 8 criteria met"],
  ])("%i met, %i not met, %i not checked", (met, failed, unchecked, fact) => {
    const results = [
      ...Array<"met">(met).fill("met"),
      ...Array<"not_met">(failed).fill("not_met"),
      ...Array<"not_checked">(unchecked).fill("not_checked"),
    ];
    line(
      build("done", {
        criteria: results.map((result, i) => ({
          id: `AC-${i + 1}`,
          text: "Kept",
          result,
        })),
      }),
    );
    const head = screen
      .getByRole("region", { name: "Acceptance" })
      .querySelector(".wl-acc-t");
    expect(head?.textContent?.replace(/\s+/g, " ")).toBe(`Acceptance: ${fact}`);
    expect(
      screen.queryAllByRole("button", { name: "Ask for a fix" }),
    ).toHaveLength(failed > 0 ? 1 : 0);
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
});
