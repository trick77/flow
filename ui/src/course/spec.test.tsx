import { fireEvent, render, screen, within } from "@testing-library/react";

import type { Course, CourseStep } from "../api/types.gen";
import type { TextItem, TimelineItem, UserItem } from "../timeline/fold";
import { CourseLine } from "./CourseLine";
import { doneCount, problem, shownCurrent, stationed } from "./model";
import { resultOf } from "./results";
import { Stations } from "./Stations";

const SEP = " · ";

const step = (
  id: CourseStep["id"],
  state: CourseStep["state"],
  more: Partial<CourseStep> = {},
): CourseStep => ({ id, state, round: 1, ...more });

const user = (key: string, seq: number, ts: string): UserItem => ({
  type: "user",
  key,
  text: key,
  ts,
  origin: "user",
  seq,
});

const text = (key: string, seq: number): TextItem => ({
  type: "text",
  key,
  text: key,
  live: false,
  seq,
});

const renderItem = (item: TimelineItem) => (
  <div key={item.key} data-testid={item.key}>
    {item.key}
  </div>
);

// A build started from a spec: the spec step done from the start, no span.
const fromSpec = (spec?: CourseStep["spec"]): Course => ({
  steps: [
    step("spec", "done", { at: "2026-12-12T14:35:00Z", spec }),
    step("units", "pending"),
    step("code_review", "pending"),
    step("merge", "pending"),
  ],
});

const station = (name: string) =>
  screen.getByRole("button", { name: new RegExp(`^${name}: `) });

describe("the spec step", () => {
  const limits = { sessionId: "spec1", title: "Limits", version: 3 };

  it("reads title, version and approved", () => {
    render(
      <Stations course={fromSpec(limits)} items={[]} renderItem={renderItem} />,
    );
    expect(station("Spec")).toHaveAccessibleName(
      `Spec: Limits${SEP}v3${SEP}approved`,
    );
  });

  it("says approved alone while the course names no spec", () => {
    render(<Stations course={fromSpec()} items={[]} renderItem={renderItem} />);
    expect(station("Spec")).toHaveAccessibleName("Spec: approved");
    // Nothing to show without the spec: it does not open.
    expect(station("Spec")).toBeDisabled();
  });

  it("opens to a link to the spec session and is never the current station", () => {
    const course = fromSpec(limits);
    render(
      <Stations
        course={course}
        items={[user("Build it", 1, "2026-12-12T14:36:00Z")]}
        renderItem={renderItem}
        now={{ mode: "work", why: "working", step: shownCurrent(course) }}
        result={(st) => resultOf(st, { sessionId: "b1", course })}
      />,
    );
    const spec = station("Spec");
    expect(spec.closest("li")).not.toHaveAttribute("aria-current");
    // The build's first message is the first station's that runs here.
    const units = station("Units");
    expect(units.closest("li")).toHaveAttribute("aria-current", "step");
    expect(
      within(units.closest("li") as HTMLElement).getByText("Build it"),
    ).toBeInTheDocument();
    fireEvent.click(spec);
    const link = within(spec.closest("li") as HTMLElement).getByRole("link", {
      name: "Open spec session",
    });
    expect(link).toHaveAttribute("href", "/session/spec1");
  });

  it("counts as a done station, never as a problem, and leaves the course stationed", () => {
    const course = fromSpec(limits);
    expect(stationed(course)).toBe(true);
    expect(shownCurrent(course)?.id).toBe("units");
    expect(problem(course)).toBeUndefined();
    expect(doneCount(course)).toBe(1);
    render(<CourseLine course={course} />);
    expect(screen.getByText("1 of 4")).toBeInTheDocument();
  });
});

describe("a trail station", () => {
  const frozen: Course = {
    steps: [step("plan", "done"), step("plan_check", "done")],
    spans: [
      {
        step: "plan",
        seq: 1,
        at: "2026-12-12T14:00:00Z",
        end: "2026-12-12T14:30:00Z",
      },
      {
        step: "plan_check",
        seq: 3,
        at: "2026-12-12T14:20:00Z",
        end: "2026-12-12T14:30:00Z",
      },
    ],
  };
  const items = [
    user("ask", 1, "2026-12-12T14:00:00Z"),
    text("plan text", 2),
    text("check text", 4),
  ];

  it("runs a Build station whose build is another session, open with its body", () => {
    render(
      <Stations
        course={frozen}
        items={items}
        renderItem={renderItem}
        trail={{
          key: "build",
          name: "Build",
          fact: "Building in Rate limits",
          state: "run",
          body: <p>the builds</p>,
        }}
      />,
    );
    const build = station("Build");
    expect(build).toHaveAttribute("aria-expanded", "true");
    expect(build.closest("li")).toHaveClass("running");
    expect(build.closest("li")).not.toHaveClass("st-wait");
    expect(screen.getByText("the builds")).toBeInTheDocument();
    expect(station("Plan check")).toHaveAttribute("aria-expanded", "false");
  });

  it("leaves a done Build station of another session's build closed", () => {
    render(
      <Stations
        course={frozen}
        items={items}
        renderItem={renderItem}
        trail={{
          key: "build",
          name: "Build",
          fact: "Built in Rate limits",
          state: "done",
          body: <p>the builds</p>,
        }}
      />,
    );
    expect(station("Build")).toHaveAttribute("aria-expanded", "false");
    expect(station("Build").closest("li")).toHaveClass("done");
  });

  it("opens a waiting trail station by default with its body", () => {
    render(
      <Stations
        course={frozen}
        items={items}
        renderItem={renderItem}
        trail={{
          key: "build",
          name: "Build",
          fact: "Choose what builds it",
          state: "wait",
          body: <p>three ways</p>,
        }}
      />,
    );
    const build = station("Build");
    expect(build).toHaveAttribute("aria-expanded", "true");
    expect(build.closest("li")).toHaveClass("st-wait");
    expect(screen.getByText("three ways")).toBeInTheDocument();
    expect(station("Plan check")).toHaveAttribute("aria-expanded", "false");
    fireEvent.click(build);
    expect(screen.queryByText("three ways")).toBeNull();
  });
});
