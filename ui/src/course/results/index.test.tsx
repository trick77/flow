import { render } from "@testing-library/react";

import type { Course, CourseStep } from "../../api/types.gen";
import type { PlanItem, TimelineItem } from "../../timeline/fold";
import type { Station } from "../assign";
import { inResult, resultOf } from "./index";

const step = (
  id: CourseStep["id"],
  state: CourseStep["state"],
  more: Partial<CourseStep> = {},
): CourseStep => ({ id, state, round: 1, ...more });

const station = (s: CourseStep, items: TimelineItem[] = []): Station => ({
  step: s,
  spans: [],
  items,
  talk: items,
  work: [],
  passes: [],
});

const plan = (open: boolean): PlanItem => ({
  type: "plan",
  key: `plan:${String(open)}`,
  request: { requestId: "r", plan: "# Stage C3\n\n- a" },
  open,
  ...(open ? {} : { resolved: { requestId: "r", decision: "approved" } }),
});

// An older host: steps and spans, none of the results.
const older: Course = {
  guard: true,
  steps: [
    step("mock", "done"),
    step("mock_review", "running"),
    step("plan_check", "done"),
    step("units", "done"),
    step("code_review", "done"),
    step("fixes", "done"),
    step("gate", "done"),
    step("merge", "done", { pr: 20 }),
    step("release", "done"),
  ],
};

const shows = (st: Station, course: Course) =>
  render(<>{resultOf(st, { sessionId: "s1", course })}</>).container;

describe("resultOf", () => {
  it("gives no block for a station the course carries no results for", () => {
    for (const s of older.steps)
      expect(shows(station(s), older)).toBeEmptyDOMElement();
    expect(
      shows(station(step("mock_review", "running")), {
        ...older,
        mocks: [{ round: 1, file: "m.html" }],
      }),
    ).toBeEmptyDOMElement();
  });

  it("gives each station its block from the course's results", () => {
    const course: Course = {
      ...older,
      mocks: [{ round: 1, file: "m.html", added: 1 }],
      objections: [{ claim: "c" }],
      units: [
        { id: "u", step: "units", state: "done", at: "2026-12-12T08:00:00Z" },
        { id: "f", step: "fixes", state: "done", at: "2026-12-12T09:00:00Z" },
      ],
      passes: [{ at: "2026-12-12T08:00:00Z", end: "2026-12-12T08:01:00Z" }],
      pull: { number: 20 },
      release: { at: "2026-12-12T10:00:00Z" },
    };
    const of = (id: CourseStep["id"], more: Partial<CourseStep> = {}) =>
      shows(
        station({ ...course.steps.find((s) => s.id === id)!, ...more }),
        course,
      );
    expect(of("mock").querySelector(".rs-mockl")).not.toBeNull();
    expect(of("mock_review", { state: "done" })).toHaveTextContent(
      "Accepted with the plan",
    );
    expect(of("plan_check").querySelector(".rs-objections")).not.toBeNull();
    expect(of("units").querySelector(".rs-units")).not.toBeNull();
    expect(of("code_review")).toHaveTextContent("No findings.");
    expect(of("fixes")).toHaveTextContent("Run 1");
    expect(of("gate", { commit: "9c41e7a5b2d8" })).toHaveTextContent(
      "Gate passed on HEAD 9c41e7a",
    );
    expect(of("merge")).toHaveTextContent("#20");
    expect(of("release")).toHaveTextContent("release command ok");
  });

  it("shows the plan as the document, open or decided, out of the conversation", () => {
    const decided = station(step("plan", "done"), [plan(false)]);
    expect(shows(decided, older).querySelector("h4")).toHaveTextContent(
      "Stage C3",
    );
    expect(inResult(decided, decided.items[0])).toBe(true);

    // Open: decided in the wait line under it.
    const open = station(step("plan", "running"), [plan(true)]);
    expect(shows(open, older)).toHaveTextContent("Awaiting your approval");
    expect(inResult(open, open.items[0])).toBe(true);
  });

  it("notes a merge guard that is off, with or without a pull request", () => {
    const merge = station(step("merge", "pending"));
    const note = (c: Course) => shows(merge, c).querySelector(".rs-guard");
    expect(note({ ...older, guard: false })).toHaveTextContent(
      "The merge guard is off for this project",
    );
    expect(
      note({ ...older, guard: false, pull: { number: 20 } }),
    ).toBeInTheDocument();
    expect(note(older)).toBeNull();
  });

  it("keeps an older plan of the station, and a plan in another station, in the conversation", () => {
    const old = plan(false);
    const newer = { ...plan(false), key: "plan:newer" };
    const st = station(step("plan", "done"), [old, newer]);
    expect(inResult(st, old)).toBe(false);
    expect(inResult(st, newer)).toBe(true);
    const elsewhere = station(step("plan_check", "done"), [old]);
    expect(inResult(elsewhere, old)).toBe(false);
  });
});
