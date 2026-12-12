import { fireEvent, render, screen, within } from "@testing-library/react";

import type { Course, CourseSpan, CourseStep } from "../api/types.gen";
import type {
  ActivityRow,
  FoldItem,
  PermissionItem,
  QuestionItem,
  TextItem,
  TimelineItem,
  UserItem,
} from "../timeline/fold";
import type { Now } from "./model";
import { Stations } from "./Stations";

const step = (
  id: CourseStep["id"],
  state: CourseStep["state"],
  more: Partial<CourseStep> = {},
): CourseStep => ({ id, state, round: 1, ...more });

const span = (
  s: CourseStep["id"],
  seq: number,
  at = "2026-12-12T08:00:00Z",
  end?: string,
): CourseSpan => ({ step: s, seq, at, ...(end && { end }) });

const user = (key: string, seq: number): UserItem => ({
  type: "user",
  key,
  text: key,
  ts: "2026-12-12T08:00:00Z",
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

const question = (key: string, seq: number): QuestionItem => ({
  type: "question",
  key,
  request: {} as QuestionItem["request"],
  open: true,
  seq,
});

const row = (key: string, seq: number): ActivityRow => ({
  type: "thought",
  key,
  text: key,
  seq,
});

// The items as the test renders them: a key and what object it got.
const seen: TimelineItem[] = [];
// What the list was asked to render.
const asked: TimelineItem[] = [];
function Shown({ item }: { item: TimelineItem }) {
  seen.push(item);
  return <div data-testid={item.key}>{item.key}</div>;
}
const renderItem = (item: TimelineItem) => {
  asked.push(item);
  return <Shown key={item.key} item={item} />;
};

const permission = (key: string, seq: number): PermissionItem => ({
  type: "permission",
  key,
  request: {} as PermissionItem["request"],
  seq,
});

function show(
  course: Course,
  items: TimelineItem[],
  now?: Now,
  waiting: ReadonlySet<string> = new Set(),
) {
  return render(
    <Stations
      course={course}
      items={items}
      renderItem={renderItem}
      now={now}
      waiting={waiting}
    />,
  );
}

const station = (name: string) =>
  screen.getByRole("button", { name: new RegExp(`^${name}: `) });
const rowOf = (name: string) => station(name).closest("li") as HTMLElement;

// The mock loop: built twice, the second waits for the owner's look.
const mockLoop: Course = {
  guard: true,
  steps: [
    step("mock", "done", { round: 2 }),
    step("mock_review", "running", { round: 2 }),
    step("plan", "pending"),
    step("plan_check", "pending"),
    step("units", "pending"),
    step("code_review", "pending"),
    step("gate", "pending"),
    step("merge", "pending"),
    step("release", "pending"),
  ],
  spans: [
    span("mock", 10, "2026-12-12T08:00:00Z", "2026-12-12T08:05:00Z"),
    span("mock_review", 20),
    span("mock", 30, "2026-12-12T08:10:00Z", "2026-12-12T08:12:00Z"),
    span("mock_review", 40, "2026-12-12T08:12:00Z"),
  ],
};
const mockItems = [
  user("go", 5),
  text("m1", 11),
  text("r1", 21),
  user("again", 25),
  text("m2", 31),
  text("r2", 41),
];

// Built, reviewed, pushed: the merge waits.
const underWay: Course = {
  guard: true,
  steps: [
    step("plan", "done"),
    step("plan_check", "done"),
    step("units", "done", { count: 2 }),
    step("code_review", "done", { count: 0 }),
    step("gate", "done"),
    step("merge", "pending"),
    step("release", "pending"),
  ],
  spans: [
    span("plan", 10),
    span("plan_check", 20),
    span("units", 30),
    span("code_review", 40),
    span("gate", 50),
  ],
};
const underWayItems = [
  user("go", 5),
  text("p", 11),
  text("c", 21),
  text("u", 31),
  text("r", 41),
  text("g", 51),
];

describe("Stations", () => {
  beforeEach(() => {
    seen.length = 0;
    asked.length = 0;
  });

  it("shows the mock loop in the plan part, its round, and the look it waits for", () => {
    show(mockLoop, mockItems, {
      mode: "you",
      why: "stopped",
      step: mockLoop.steps[1],
    });
    expect(screen.getAllByRole("heading").map((h) => h.textContent)).toEqual([
      "Plan",
      "Build",
      "Ship",
    ]);
    const plan = screen.getByRole("region", { name: "Plan" });
    expect(
      within(plan)
        .getAllByRole("listitem")
        .map((li) => li.querySelector(".st-nm")?.textContent),
    ).toEqual(["Mock", "Mock review", "Plan", "Plan check"]);
    expect(rowOf("Mock")).toHaveTextContent("round 2");
    expect(rowOf("Mock review")).toHaveTextContent("round 2");
    // The two finished mock passes: 5 and 2 minutes.
    expect(rowOf("Mock").querySelector(".st-du")).toHaveTextContent("7m 00s");
    expect(rowOf("Mock review")).toHaveClass("st-wait");
    expect(station("Mock review")).toHaveAccessibleName(
      "Mock review: awaiting your look",
    );
    // The current station is open with both passes; the mock is closed.
    expect(station("Mock review")).toHaveAttribute("aria-expanded", "true");
    expect(screen.getByTestId("r1")).toBeInTheDocument();
    expect(screen.getByTestId("r2")).toBeInTheDocument();
    expect(station("Mock")).toHaveAttribute("aria-expanded", "false");
    expect(screen.queryByTestId("m1")).toBeNull();
  });

  it("leaves pending stations and those without items closed for good", () => {
    show(mockLoop, mockItems);
    const units = station("Units");
    expect(units).toBeDisabled();
    expect(units).not.toHaveAttribute("aria-expanded");
    expect(rowOf("Units")).toHaveClass("pending");
    expect(rowOf("Units").querySelector(".st-chev")).toBeNull();
  });

  it("names the passes of a station that is not the mock's", () => {
    show(
      {
        guard: true,
        steps: [step("units", "done"), step("code_review", "running")],
        spans: [
          span("units", 10),
          span("code_review", 20),
          span("units", 30),
          span("code_review", 40),
        ],
      },
      [user("go", 5), text("a", 11)],
    );
    expect(rowOf("Units")).toHaveTextContent("2 passes");
    expect(rowOf("Code review")).toHaveTextContent("2 passes");
  });

  it("opens the last station with items before an empty current one, the follow marker at its end", () => {
    const { container } = show(underWay, underWayItems, {
      mode: "you",
      why: "stopped",
      step: underWay.steps[5],
    });
    const merge = rowOf("Merge");
    expect(merge).toHaveAttribute("aria-current", "step");
    expect(merge).toHaveClass("st-wait");
    expect(station("Gate")).toHaveAttribute("aria-expanded", "true");
    expect(station("Code review")).toHaveAttribute("aria-expanded", "false");
    expect(container.querySelectorAll("[data-follow-end]")).toHaveLength(1);
    const mark = container.querySelector("[data-follow-end]");
    expect(mark?.closest(".st-b")).toBe(rowOf("Gate").querySelector(".st-b"));
    expect(mark?.previousElementSibling).toContainElement(
      screen.getByTestId("g"),
    );
    // Closed by the owner: the marker stays with the station, after its
    // header.
    fireEvent.click(station("Gate"));
    expect(
      rowOf("Gate").querySelector(":scope > [data-follow-end]"),
    ).not.toBeNull();
  });

  it("puts the follow marker after the current station's header when nothing before it has items", () => {
    const c: Course = {
      guard: true,
      steps: [step("plan", "running"), step("units", "pending")],
      spans: [span("plan", 10)],
    };
    const { container } = show(c, [text("before", 2)]);
    expect(station("Plan")).toBeDisabled();
    expect(container.querySelectorAll("[data-follow-end]")).toHaveLength(1);
    expect(
      rowOf("Plan").querySelector(":scope > [data-follow-end]"),
    ).not.toBeNull();
  });

  it("puts the follow marker after a later station holding a waiting card", () => {
    const c: Course = {
      guard: true,
      steps: [step("plan", "running"), step("units", "pending")],
      spans: [span("plan", 10), span("units", 20)],
    };
    const { container } = show(
      c,
      [user("go", 5), text("p", 11), question("q", 21)],
      undefined,
      new Set(["q"]),
    );
    // The newest item is the card: its station is the open one, the current
    // station's older items stay folded.
    expect(station("Plan")).toHaveAttribute("aria-expanded", "false");
    expect(station("Units")).toHaveAttribute("aria-expanded", "true");
    const mark = container.querySelector("[data-follow-end]");
    expect(mark?.closest(".st-b")).toBe(rowOf("Units").querySelector(".st-b"));
  });

  it("sets a station's later passes apart, each with its number and time", () => {
    show(mockLoop, mockItems, {
      mode: "you",
      why: "stopped",
      step: mockLoop.steps[1],
    });
    const review = rowOf("Mock review");
    const dividers = review.querySelectorAll(".st-div");
    expect(dividers).toHaveLength(1);
    expect(dividers[0].firstElementChild).toHaveTextContent(/^Round 2$/);
    // Its time: today's as hh:mm, another day's with the date.
    expect(dividers[0].querySelector(".st-div-tm")).toHaveTextContent(/09:12$/);
    // Between the first round's items and the second's.
    const thread = [...(review.querySelector(".st-thr")?.children ?? [])];
    expect(thread.map((c) => c.textContent)).toEqual([
      "r1",
      "again",
      expect.stringMatching(/^Round 2/),
      "r2",
    ]);
  });

  it("numbers the later passes of a station that is not the mock's", () => {
    show(
      {
        guard: true,
        steps: [step("units", "done"), step("code_review", "running")],
        spans: [
          span("units", 10),
          span("code_review", 20),
          span("units", 30, "2026-12-12T08:30:00Z"),
          span("code_review", 40),
        ],
      },
      [user("go", 5), text("a", 11), text("b", 31)],
    );
    // The current station has no items: the units are open.
    const div = rowOf("Units").querySelector(".st-div");
    expect(div?.firstElementChild).toHaveTextContent(/^Pass 2$/);
    expect(div?.querySelector(".st-div-tm")).toHaveTextContent(/09:30$/);
  });

  it("opens the last station with items once the course is through", () => {
    const done: Course = {
      ...underWay,
      steps: underWay.steps.map((s) => ({ ...s, state: "done" })),
      spans: [
        ...(underWay.spans ?? []),
        span("merge", 60),
        span("release", 70),
      ],
    };
    const { container } = show(done, [...underWayItems, text("rel", 71)]);
    expect(station("Release")).toHaveAttribute("aria-expanded", "true");
    expect(station("Merge")).toBeDisabled();
    const mark = container.querySelector("[data-follow-end]");
    expect(mark?.closest(".st-b")).toBe(
      rowOf("Release").querySelector(".st-b"),
    );
    expect(mark?.previousElementSibling).toContainElement(
      screen.getByTestId("rel"),
    );
  });

  it("holds the owner's toggles until the course moves on", () => {
    const at = (current: "units" | "code_review"): Course => ({
      guard: true,
      steps: [
        step("plan", "done"),
        step("units", current === "units" ? "running" : "done"),
        step("code_review", current === "code_review" ? "running" : "pending"),
      ],
      spans: [
        span("plan", 10),
        span("units", 20),
        ...(current === "code_review" ? [span("code_review", 30)] : []),
      ],
    });
    const items = [user("go", 5), text("p", 11), text("u", 21), text("r", 31)];
    const { rerender } = show(at("units"), items);
    expect(station("Units")).toHaveAttribute("aria-expanded", "true");
    fireEvent.click(station("Units"));
    fireEvent.click(station("Plan"));
    expect(station("Units")).toHaveAttribute("aria-expanded", "false");
    expect(station("Plan")).toHaveAttribute("aria-expanded", "true");
    expect(screen.getByTestId("p")).toBeInTheDocument();

    rerender(
      <Stations
        course={at("code_review")}
        items={items}
        renderItem={renderItem}
      />,
    );
    expect(station("Code review")).toHaveAttribute("aria-expanded", "true");
    expect(station("Plan")).toHaveAttribute("aria-expanded", "false");
    expect(station("Units")).toHaveAttribute("aria-expanded", "false");
  });

  it("keeps a station with a waiting card open", () => {
    const c: Course = {
      guard: true,
      steps: [step("plan", "running"), step("units", "pending")],
      spans: [span("plan", 10)],
    };
    show(c, [user("go", 5), question("q", 12)], undefined, new Set(["q"]));
    const plan = station("Plan");
    expect(plan).toHaveAttribute("aria-expanded", "true");
    expect(plan).toHaveAttribute("aria-disabled", "true");
    fireEvent.click(plan);
    expect(plan).toHaveAttribute("aria-expanded", "true");
    expect(screen.getByTestId("q")).toBeInTheDocument();
  });

  it("opens a station that is not current for its waiting card", () => {
    const c: Course = {
      guard: true,
      steps: [step("plan", "done"), step("units", "running")],
      spans: [span("plan", 10), span("units", 20)],
    };
    show(
      c,
      [user("go", 5), question("q", 12), text("u", 21)],
      undefined,
      new Set(["q"]),
    );
    expect(station("Plan")).toHaveAttribute("aria-expanded", "true");
    expect(station("Units")).toHaveAttribute("aria-expanded", "true");
  });

  it("holds open only for cards the timeline counts as waiting", () => {
    // An undecided permission of a turn that went on: no wait of the
    // owner's, so no pinned station and no follow marker there.
    const c: Course = {
      guard: true,
      steps: [step("plan", "done"), step("units", "running")],
      spans: [span("plan", 10), span("units", 20)],
    };
    const { container } = show(c, [
      user("go", 5),
      permission("perm", 12),
      text("u", 21),
    ]);
    const plan = station("Plan");
    expect(plan).toHaveAttribute("aria-expanded", "false");
    expect(plan).not.toHaveAttribute("aria-disabled");
    fireEvent.click(plan);
    expect(plan).toHaveAttribute("aria-expanded", "true");
    fireEvent.click(plan);
    expect(plan).toHaveAttribute("aria-expanded", "false");
    const mark = container.querySelector("[data-follow-end]");
    expect(mark?.closest(".st-b")).toBe(rowOf("Units").querySelector(".st-b"));
  });

  it("opens and follows the station holding the newest item, not a later one in course order", () => {
    // Pushed before the review, the review ended: the gate's span began
    // first, the review's items and the owner's next message are the
    // newest; the merge waits, empty.
    const c: Course = {
      guard: true,
      steps: [
        step("plan", "done"),
        step("units", "done"),
        step("code_review", "done"),
        step("gate", "done"),
        step("merge", "pending"),
      ],
      spans: [
        span("plan", 10),
        span("units", 20),
        span("gate", 30, "2026-12-12T08:00:00Z", "2026-12-12T08:04:00Z"),
        span("code_review", 40),
      ],
    };
    const { container } = show(c, [
      user("go", 5),
      text("p", 11),
      text("u", 21),
      text("g", 31),
      text("r", 41),
      user("next", 50),
      text("live", 51),
    ]);
    expect(station("Code review")).toHaveAttribute("aria-expanded", "true");
    expect(station("Gate")).toHaveAttribute("aria-expanded", "false");
    expect(screen.getByTestId("live")).toBeInTheDocument();
    expect(container.querySelectorAll("[data-follow-end]")).toHaveLength(1);
    const mark = container.querySelector("[data-follow-end]");
    expect(mark?.closest(".st-b")).toBe(
      rowOf("Code review").querySelector(".st-b"),
    );
  });

  it("follows a split group's last piece to its station", () => {
    const c: Course = {
      guard: true,
      steps: [
        step("units", "done"),
        step("code_review", "running"),
        step("gate", "running"),
      ],
      spans: [span("units", 10), span("gate", 20), span("code_review", 30)],
    };
    const group: FoldItem = {
      type: "fold",
      key: "g",
      running: true,
      latest: true,
      rows: [row("a", 11), row("b", 21), row("c", 31)],
      seq: 11,
    };
    const { container } = show(c, [user("go", 5), group]);
    const mark = container.querySelector("[data-follow-end]");
    expect(mark?.closest(".st-b")).toBe(
      rowOf("Code review").querySelector(".st-b"),
    );
  });

  it("folds what came before the cycle into an Earlier row", () => {
    show(underWay, [user("old", 1), text("before", 2), ...underWayItems]);
    const earlier = station("Earlier");
    expect(earlier).toHaveAttribute("aria-expanded", "false");
    expect(screen.queryByTestId("before")).toBeNull();
    fireEvent.click(earlier);
    expect(earlier).toHaveAttribute("aria-expanded", "true");
    expect(screen.getByTestId("old")).toBeInTheDocument();
    expect(screen.getByTestId("before")).toBeInTheDocument();
  });

  it("shows no Earlier row when the cycle holds everything", () => {
    show(underWay, underWayItems);
    expect(
      screen.queryByRole("button", { name: /^Earlier: / }),
    ).not.toBeInTheDocument();
  });

  // Just started: no step begun, no span.
  const fresh: Course = {
    guard: true,
    steps: [
      step("plan", "pending"),
      step("plan_check", "pending"),
      step("units", "pending"),
      step("merge", "pending"),
    ],
  };

  it("lists a fresh course's stations, none open, the marker after the first header", () => {
    const { container } = show(fresh, []);
    for (const name of ["Plan", "Plan check", "Units", "Merge"]) {
      expect(station(name)).toBeDisabled();
      expect(station(name)).toHaveAccessibleName(`${name}: Not yet`);
      expect(rowOf(name)).toHaveClass("pending");
    }
    expect(container.querySelectorAll("[data-follow-end]")).toHaveLength(1);
    expect(
      rowOf("Plan").querySelector(":scope > [data-follow-end]"),
    ).not.toBeNull();
    expect(
      screen.queryByRole("button", { name: /^Earlier: / }),
    ).not.toBeInTheDocument();
  });

  it("holds a fresh course's conversation in its first station, open and followed", () => {
    const group: FoldItem = {
      type: "fold",
      key: "g",
      running: true,
      latest: true,
      rows: [row("read", 2), row("think", 3)],
      seq: 2,
    };
    const { container } = show(fresh, [user("go", 1), group], {
      mode: "work",
      why: "working",
      step: fresh.steps[0],
    });
    const plan = station("Plan");
    expect(plan).toBeEnabled();
    expect(plan).toHaveAttribute("aria-expanded", "true");
    expect(plan).toHaveAccessibleName("Plan: Not yet");
    expect(rowOf("Plan")).toHaveClass("pending");
    const body = rowOf("Plan").querySelector(".st-b") as HTMLElement;
    expect(within(body).getByTestId("go")).toBeInTheDocument();
    expect(within(body).getByTestId("g")).toBeInTheDocument();
    expect(asked).toContain(group);
    const mark = container.querySelector("[data-follow-end]");
    expect(mark?.closest(".st-b")).toBe(body);
    expect(station("Units")).toBeDisabled();
  });

  it("shows the working row at the followed station's end, above the marker", () => {
    const { container } = render(
      <Stations
        course={fresh}
        items={[user("go", 1)]}
        renderItem={renderItem}
        working={<div data-testid="working" />}
      />,
    );
    const working = screen.getByTestId("working");
    const body = rowOf("Plan").querySelector(".st-b") as HTMLElement;
    expect(body).toContainElement(working);
    expect(working.nextElementSibling).toHaveAttribute("data-follow-end");
    expect(container.querySelectorAll("[data-testid=working]")).toHaveLength(1);
    // Closed by the owner: after its header, with the marker.
    fireEvent.click(station("Plan"));
    const closed = screen.getByTestId("working");
    expect(closed.parentElement).toBe(rowOf("Plan"));
    expect(closed.previousElementSibling).toBe(station("Plan"));
    expect(closed.nextElementSibling).toHaveAttribute("data-follow-end");
  });

  it("hands a split group's pieces to renderItem as they are", () => {
    const c: Course = {
      guard: true,
      steps: [step("units", "done"), step("code_review", "running")],
      spans: [span("units", 10), span("code_review", 20)],
    };
    const group: FoldItem = {
      type: "fold",
      key: "g",
      running: true,
      latest: true,
      rows: [row("a", 11), row("b", 21)],
      seq: 11,
    };
    show(c, [user("go", 5), group]);
    const last = seen.find((i) => i.key === "g@20") as FoldItem;
    expect(last.rows.map((r) => r.key)).toEqual(["b"]);
    expect(last).not.toBe(group);
    // The piece itself: the timeline knows the live one by its key.
    expect(asked).toContain(last);
    expect(asked).not.toContain(group);
    expect(screen.getByTestId("g@20")).toBeInTheDocument();
  });
});
