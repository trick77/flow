import { fireEvent, render, screen, waitFor } from "@testing-library/react";

import type { Course, CourseStep } from "../api/types.gen";
import { json, routeFetch } from "../test/routeFetch";
import { CourseLine } from "./CourseLine";
import { CourseStrip } from "./CourseStrip";
import { RefusalCard } from "./RefusalCard";

const HEAD = "4f2a9c1d0e";

const step = (
  id: CourseStep["id"],
  state: CourseStep["state"],
  more: Partial<CourseStep> = {},
): CourseStep => ({ id, state, round: 1, ...more });

const refusedCourse: Course = {
  guard: true,
  head: HEAD,
  steps: [
    step("plan", "done", { at: "2026-12-11T09:00:00Z" }),
    step("units", "done", { count: 3 }),
    step("code_review", "missing"),
    step("gate", "done", { commit: HEAD }),
    step("merge", "refused"),
  ],
};

describe("CourseStrip", () => {
  it("shows a stamp per step and opens what Flow saw", () => {
    render(<CourseStrip course={refusedCourse} />);
    expect(screen.getAllByRole("listitem")).toHaveLength(5);
    // No commit ids in the strip: the gate says when it passed.
    expect(screen.queryByText("4f2a9c1")).toBeNull();
    expect(screen.getByText("passed on HEAD")).toBeInTheDocument();
    expect(screen.getByText("no review after the last unit")).toBeVisible();
    expect(screen.getByText("✓ 3 of 5 stamped")).toBeInTheDocument();

    fireEvent.click(screen.getByRole("button", { name: /Gate/ }));
    const pop = screen.getByRole("region", { name: "Gate" });
    expect(pop).toHaveTextContent("passed on HEAD");
    expect(pop).toHaveTextContent("Commit4f2a9c1");
    expect(pop).toHaveTextContent("pre-push hook installed");

    fireEvent.keyDown(document, { key: "Escape" });
    expect(screen.queryByRole("region", { name: "Gate" })).toBeNull();
  });

  it("marks a project whose guard is off", () => {
    render(<CourseStrip course={{ ...refusedCourse, guard: false }} />);
    expect(screen.getByText("Merge guard off")).toBeInTheDocument();
  });

  it("names the round a step is in after a jump back", () => {
    render(
      <CourseStrip
        course={{
          guard: true,
          steps: [
            step("plan", "running", { round: 2 }),
            step("merge", "pending"),
          ],
        }}
      />,
    );
    expect(screen.getByTitle("round 2")).toHaveTextContent("↺2");
  });
});

describe("CourseLine", () => {
  it("names the first step that wants a look before the merge", () => {
    render(<CourseLine course={refusedCourse} />);
    expect(screen.getByText("Code review: missing")).toBeInTheDocument();
  });

  it("counts the stamps when nothing wants a look", () => {
    render(
      <CourseLine
        course={{
          guard: true,
          steps: [step("plan", "done"), step("units", "running")],
        }}
      />,
    );
    expect(screen.getByText("1 of 2 stamped")).toBeInTheDocument();
  });
});

describe("RefusalCard", () => {
  it("is not there while the merge is not refused", () => {
    const { container } = render(
      <RefusalCard
        sessionId="s1"
        course={{ ...refusedCourse, steps: refusedCourse.steps.slice(0, 4) }}
      />,
    );
    expect(container).toBeEmptyDOMElement();
  });

  it("lists only what the refusal missed", () => {
    render(
      <RefusalCard
        sessionId="s1"
        course={{
          ...refusedCourse,
          steps: [
            step("code_review", "missing"),
            step("gate", "pending"),
            step("merge", "refused"),
          ],
        }}
      />,
    );
    expect(
      screen.getByText("Merge refused: 1 stamp missing for 4f2a9c1"),
    ).toBeInTheDocument();
    expect(screen.queryByText(/Gate: not passed/)).toBeNull();
  });

  it("is not there once nothing is missing", () => {
    const { container } = render(
      <RefusalCard
        sessionId="s1"
        course={{
          ...refusedCourse,
          steps: [
            step("code_review", "done", { commit: HEAD }),
            step("gate", "done", { commit: HEAD }),
            step("merge", "refused"),
          ],
        }}
      />,
    );
    expect(container).toBeEmptyDOMElement();
  });

  it("lists what is missing and asks the orchestrator for it", async () => {
    const calls = routeFetch({
      "POST /api/sessions/s1/messages": json(202, { id: "m1" }),
    });
    render(<RefusalCard sessionId="s1" course={refusedCourse} />);
    expect(
      screen.getByText("Merge refused: 1 stamp missing for 4f2a9c1"),
    ).toBeInTheDocument();
    expect(
      screen.getByText("Code review: none ran after the last unit"),
    ).toBeInTheDocument();
    expect(screen.getByText("Gate passed on 4f2a9c1")).toBeInTheDocument();

    fireEvent.click(
      screen.getByRole("button", { name: "Ask for the code review" }),
    );
    await waitFor(() => expect(calls).toHaveLength(1));
    expect(calls[0].body).toMatchObject({
      text: expect.stringContaining("Run the code review"),
    });
  });

  it("lets the head through once and tells the orchestrator", async () => {
    const calls = routeFetch({
      "POST /api/sessions/s1/course/override": new Response(null, {
        status: 204,
      }),
      "POST /api/sessions/s1/messages": json(202, { id: "m1" }),
    });
    render(<RefusalCard sessionId="s1" course={refusedCourse} />);
    fireEvent.click(
      screen.getByRole("button", { name: "Merge anyway, once for 4f2a9c1" }),
    );
    await waitFor(() => expect(calls).toHaveLength(2));
    expect(calls[0].body).toEqual({ head: HEAD });
    expect(calls[1].body).toMatchObject({
      text: "I let 4f2a9c1 through Flow's merge guard. Run the merge again.",
    });
  });

  it("says so when the pass does not reach the session", async () => {
    routeFetch({
      "POST /api/sessions/s1/course/override": json(409, {
        code: "conflict",
        message: "not running",
      }),
    });
    render(<RefusalCard sessionId="s1" course={refusedCourse} />);
    fireEvent.click(
      screen.getByRole("button", { name: "Merge anyway, once for 4f2a9c1" }),
    );
    expect(await screen.findByRole("alert")).toHaveTextContent(
      "The pass did not reach the session.",
    );
  });

  it("does not call a pass failed when only the message failed", async () => {
    routeFetch({
      "POST /api/sessions/s1/course/override": new Response(null, {
        status: 204,
      }),
      "POST /api/sessions/s1/messages": json(503, {
        code: "sandbox_unavailable",
      }),
    });
    render(<RefusalCard sessionId="s1" course={refusedCourse} />);
    fireEvent.click(
      screen.getByRole("button", { name: "Merge anyway, once for 4f2a9c1" }),
    );
    expect(await screen.findByRole("alert")).toHaveTextContent(
      "The message to the orchestrator did not go out.",
    );
  });
});

describe("summary", () => {
  it("tells a clean review from a cut one", () => {
    const strip = (more: Partial<CourseStep>) => (
      <CourseStrip
        course={{
          guard: true,
          steps: [
            step("code_review", "done", {
              commit: HEAD,
              at: new Date().toISOString(),
              ...more,
            }),
          ],
        }}
      />
    );
    const { rerender } = render(strip({}));
    expect(screen.getByText(/^0 findings · \d\d:\d\d$/)).toBeInTheDocument();
    rerender(strip({ cut: true }));
    expect(screen.getByText(/^ran \d\d:\d\d$/)).toBeInTheDocument();
  });

  it("shows the release after the merge", () => {
    render(
      <CourseStrip
        course={{
          guard: true,
          steps: [
            step("merge", "done", { pr: 12 }),
            step("release", "done", { at: new Date().toISOString() }),
          ],
        }}
      />,
    );
    expect(screen.getByText("Release")).toBeInTheDocument();
    expect(screen.getByText(/^started \d\d:\d\d$/)).toBeInTheDocument();
  });

  it("keeps the merge in the narrow strip while the release is to come", () => {
    render(
      <CourseStrip
        course={{
          guard: true,
          steps: [
            step("merge", "done", { pr: 12 }),
            step("release", "pending"),
          ],
        }}
      />,
    );
    const items = screen.getAllByRole("listitem");
    expect(items[0]).toHaveClass("keep");
    expect(items[1]).not.toHaveClass("keep");
  });

  it("says when the gate passed, or that it runs", () => {
    const strip = (more: Partial<CourseStep>) => (
      <CourseStrip
        course={{
          guard: true,
          steps: [step("gate", "done", { commit: HEAD, ...more })],
        }}
      />
    );
    const now = new Date().toISOString();
    const { rerender } = render(strip({ at: now }));
    expect(screen.getByText(/^passed \d\d:\d\d$/)).toBeInTheDocument();
    rerender(strip({ state: "running", at: now }));
    expect(screen.getByText(/^running since \d\d:\d\d$/)).toBeInTheDocument();
    // Not today: with the date.
    rerender(strip({ at: "2026-01-05T14:05:28Z" }));
    expect(
      screen.getByText(/^passed 05\.01\.2026, \d\d:\d\d$/),
    ).toBeInTheDocument();
  });
});
