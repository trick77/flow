import { fireEvent, render, screen, within } from "@testing-library/react";

import type { Course, CourseObjection, CourseStep } from "../../api/types.gen";
import { resultData, resultOf } from ".";
import { CheckResult } from "./CheckResult";

describe("CheckResult", () => {
  it("numbers the objections: claim, why, change", () => {
    render(
      <CheckResult
        objections={[
          {
            claim: "Uri publishes its table in January.",
            why: "the 2026 table is not out",
            change: "a draft table",
          },
          { claim: "Rounding moves C1." },
        ]}
      />,
    );
    const items = screen.getAllByRole("listitem");
    expect(items).toHaveLength(2);
    expect(items[0]).toHaveTextContent(
      "1Uri publishes its table in January.why: the 2026 table is not outchange: a draft table",
    );
    expect(items[1]).toHaveTextContent(/^2Rounding moves C1\.$/);
  });

  it("tabs each pass, the newest chosen, with that pass's objections", () => {
    render(
      <CheckResult
        passes={2}
        objections={[
          { claim: "The day boundary is unclear.", pass: 1 },
          { claim: "A race at the cap.", pass: 1 },
          { claim: "Two caps can disagree.", pass: 2 },
        ]}
      />,
    );
    const tabs = screen.getAllByRole("tab");
    expect(tabs.map((t) => t.textContent)).toEqual(["Pass 1", "Pass 2"]);
    expect(tabs[1]).toHaveAttribute("aria-selected", "true");
    expect(screen.getAllByRole("listitem")).toHaveLength(1);
    expect(screen.getByText("Two caps can disagree.")).toBeInTheDocument();
    fireEvent.click(tabs[0]);
    expect(screen.getAllByRole("listitem")).toHaveLength(2);
    expect(
      screen.getByText("The day boundary is unclear."),
    ).toBeInTheDocument();
  });

  it("tells a pass nobody answered from one without objections", () => {
    const at = (
      state: CourseStep["state"],
      count: number,
      answers: Course["answers"],
      objected = 1,
    ) => {
      const step: CourseStep = { id: "plan_check", state, round: 1, count };
      const d = resultData(
        {
          steps: [step],
          objections: [{ claim: "A race at the cap.", pass: objected }],
          answers,
        },
        step,
      );
      const { unmount } = render(<>{resultOf(d!, "s1")}</>);
      const said = screen.getAllByRole("tab").map((tab) => {
        fireEvent.click(tab);
        return screen.getByRole("tabpanel").textContent;
      });
      unmount();
      return said;
    };
    const race = "1A race at the cap.";
    const first = { session: "r1", pass: 1, count: 1 };
    const none = "No objections.";
    const silent = "The review gave no readable answer.";
    const unknown = "No objections recorded.";
    const clean = { ...first, pass: 2, count: 0 };
    expect(at("missing", 2, [first])).toEqual([race, silent]);
    expect(at("done", 2, [first, clean])).toEqual([race, none]);
    // One of two reviewers answered.
    expect(at("missing", 2, [first, clean])).toEqual([
      race,
      "No objections, but not every reviewer answered.",
    ]);
    // Approved while it read, a subagent's answer, one past the host's cap:
    // no answer counted is no proof that none came.
    expect(at("done", 2, [first])).toEqual([race, unknown]);
    expect(at("done", 2, [{ ...first, pass: 2 }], 2)).toEqual([unknown, race]);
    expect(at("done", 2, undefined, 2)).toEqual([unknown, race]);
    // Objections counted but dropped at the host's cap are not none.
    expect(at("done", 2, [first], 2)).toEqual([unknown, race]);
    // One that still reads has said nothing yet.
    expect(at("running", 2, [first])).toEqual([race, ""]);
  });

  it("gives a rated pass its verdicts by reviewer, an unrated one its whys", () => {
    const r1 = { session: "r1", pass: 1 };
    const r2 = { session: "r2", pass: 1 };
    const wordy = { why: "a why", change: "a change" };
    const at = (objections: CourseObjection[]) => {
      const step: CourseStep = {
        id: "plan_check",
        state: "done",
        round: 1,
        count: 1,
      };
      const course: Course = {
        steps: [step],
        objections,
        answers: [
          { ...r1, count: 3, provider: "opencode", model: "mimo" },
          {
            ...r2,
            count: 1,
            provider: "claude",
            model: "claude-opus-5-5",
          },
        ],
      };
      const d = resultData(course, step);
      const { container, unmount } = render(<>{resultOf(d!, "s1")}</>);
      const said = {
        heads: screen.queryAllByRole("heading").map((h) => h.textContent),
        rows: screen
          .getAllByRole("listitem")
          .map((li) => [
            within(li).queryByRole("img")?.getAttribute("aria-label"),
            li.textContent,
          ]),
        failed: container.querySelector('[fill="#d9534f"]'),
      };
      unmount();
      return said;
    };
    const shared: CourseObjection = {
      ...r1,
      ...wordy,
      claim: "Two units share a file.",
      verdict: "taken",
      models: 2,
    };
    expect(
      at([
        shared,
        {
          ...r1,
          ...wordy,
          claim: "No migration.",
          verdict: "rejected",
          reason: "it exists",
        },
        { ...r1, claim: "No golden." },
        { ...shared, ...r2, claim: "One file, two units." },
      ]),
    ).toEqual({
      heads: ["mimo", "Opus 5.5"],
      rows: [
        ["taken", "1Two units share a file.2 models"],
        ["rejected", "2No migration.it exists"],
        [undefined, "3No golden."],
        ["taken", "1One file, two units.2 models"],
      ],
      failed: null,
    });
    // One reviewer needs no name.
    expect(at([shared]).heads).toEqual([]);
    expect(
      at([
        { ...r1, ...wordy, claim: "a" },
        { ...r2, claim: "b" },
      ]),
    ).toMatchObject({
      heads: [],
      rows: [
        [undefined, "1awhy: a whychange: a change"],
        [undefined, "2b"],
      ],
    });
  });

  it("heads a reviewer of unknown model too, apart from the one above", () => {
    render(
      <CheckResult
        objections={[
          { claim: "a", session: "r1", pass: 1, verdict: "taken" },
          { claim: "b", session: "r2", pass: 1, verdict: "taken" },
        ]}
        answers={[
          {
            session: "r1",
            pass: 1,
            count: 1,
            provider: "opencode",
            model: "mimo",
          },
        ]}
      />,
    );
    expect(screen.getAllByRole("heading").map((h) => h.textContent)).toEqual([
      "mimo",
      "Reviewer",
    ]);
  });

  it("keeps one list with a single pass", () => {
    render(
      <CheckResult
        passes={1}
        objections={[{ claim: "A race at the cap.", pass: 1 }]}
      />,
    );
    expect(screen.queryByRole("tablist")).not.toBeInTheDocument();
    expect(screen.getAllByRole("listitem")).toHaveLength(1);
  });
});
