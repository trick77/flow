import { fireEvent, render, screen } from "@testing-library/react";

import type {
  Course,
  CourseRisk,
  CourseRiskItem,
  SessionSummary,
} from "../api/types.gen";
import { lineTwo } from "../sidebar/lineTwo";
import { now } from "./model";
import { RiskLine } from "./RiskLine";
import { WaitLine, waitOf } from "./WaitLine";

const risk = (
  level: CourseRisk["level"],
  items: CourseRiskItem[] = [],
): CourseRisk => ({ level, files: 1, added: 1200, removed: 0, items });

const CHECKS = { kind: "checks_changed", where: "ship.yaml" } as const;
const TESTS = { kind: "tests_removed", where: "a_test.go" } as const;
const DEP = { kind: "dependency_added", where: "go.mod" } as const;

describe("RiskLine", () => {
  it.each([
    ["Adds a dependency.", [DEP]],
    ["Removes tests and adds a dependency.", [DEP, TESTS]],
    [
      "Changes how it is checked, removes tests and adds a dependency.",
      [CHECKS, CHECKS, TESTS, DEP],
    ],
  ])("says %s", (said, items) => {
    render(
      <RiskLine
        risk={risk(
          "look",
          items.map((i, n) => ({ ...i, name: `n${n}` })),
        )}
      />,
    );
    expect(screen.getByText(said)).toBeInTheDocument();
  });

  it("shows nothing where nothing was read, and does not call it routine", () => {
    const { container, rerender } = render(<RiskLine />);
    expect(container).toBeEmptyDOMElement();
    rerender(<RiskLine risk={risk("none")} />);
    expect(container).toHaveTextContent(
      /^Nothing delicate in this change\. 1 file, \+1.200 −0$/,
    );
  });

  it("opens one row at a time", () => {
    render(
      <RiskLine
        risk={risk("serious", [
          { kind: "step_removed", where: "ship.yaml", name: "docs" },
          { kind: "patch_skipped", where: "a3f9c1e", name: "server: x" },
        ])}
      />,
    );
    const [step, patch] = screen.getAllByRole("button");
    fireEvent.click(step);
    fireEvent.click(patch);
    expect(step).toHaveAttribute("aria-expanded", "false");
    expect(patch).toHaveAttribute("aria-expanded", "true");
    expect(screen.getByText("server: x")).toBeVisible();
  });
});

// The course asks for o/a's merge; the row names the pull request GitHub lists
// first.
it("the sidebar gives a pull request only its own repository's risk", () => {
  const course: Course = {
    steps: ["o/a", "o/b"].flatMap((repo) => [
      { id: "gate", state: "done", round: 1, repo },
      { id: "merge", state: "pending", round: 1, repo },
    ]),
    pulls: [
      { number: 1, repo: "o/a" },
      { number: 2, repo: "o/b" },
    ],
    work: [
      { repo: "o/b", ahead: 1, pushed: true, risk: risk("none") },
      // o/a's other worktree, read first: it does not hide the serious one.
      { repo: "o/a", ahead: 1, pushed: true, risk: risk("none") },
      {
        repo: "o/a",
        ahead: 1,
        pushed: true,
        risk: risk("serious", [{ kind: "gate_removed", where: "ship.yaml" }]),
      },
    ],
  };
  const a = { repo: "o/a", number: 1 };
  const b = { repo: "o/b", number: 2 };
  const session = {
    id: "s1",
    status: "done",
    repos: ["o/a", "o/b"],
    backgroundTasks: 0,
    lastActivityAt: "2026-12-12T09:00:00Z",
    course,
    openPulls: [a, b],
  } as unknown as SessionSummary;
  expect(lineTwo({ session, children: [] }, false)).toMatchObject({
    pull: 1,
    risk: "serious",
  });
  const other = lineTwo(
    { session: { ...session, openPulls: [b, a] }, children: [] },
    false,
  );
  expect(other).toMatchObject({ status: "pull", pull: 2 });
  expect(other).not.toHaveProperty("risk");
  const wait = waitOf(course, now(session, []), undefined, {
    idle: true,
    sending: false,
  })!;
  render(
    <WaitLine
      {...wait}
      sessionId="s1"
      course={course}
      say={{ say: () => {}, held: false, failed: false }}
    />,
  );
  expect(
    screen.getByText("This build changed its own checks."),
  ).toBeInTheDocument();
});
