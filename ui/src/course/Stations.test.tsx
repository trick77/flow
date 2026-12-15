import { fireEvent, render, screen, within } from "@testing-library/react";
import type { ReactNode } from "react";

import type { Course, CourseSpan, CourseStep } from "../api/types.gen";
import { ActivityFold } from "../timeline/Activity";
import type {
  ActivityRow,
  FoldItem,
  PlanItem,
  QuestionItem,
  TextItem,
  TimelineItem,
  ToolRow,
  UserItem,
} from "../timeline/fold";
import type { Station } from "./assign";
import type { Now } from "./model";
import { inResult as realInResult } from "./results";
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

const notice = (key: string, seq: number) =>
  ({ type: "notice", key, seq }) as unknown as TimelineItem;

const thought = (key: string, seq: number): ActivityRow => ({
  type: "thought",
  key,
  text: key,
  seq,
});

const tool = (key: string, seq: number, path = `${key}.go`): ToolRow => ({
  type: "tool",
  key,
  toolId: key,
  name: "Read",
  kind: "read",
  path,
  nested: false,
  seq,
});

const fold = (
  key: string,
  rows: ActivityRow[],
  more: Partial<FoldItem> = {},
): FoldItem => ({
  type: "fold",
  key,
  running: false,
  latest: false,
  rows,
  seq: rows[0]?.seq,
  ...more,
});

// What the list was asked to render.
const asked: TimelineItem[] = [];
// Each item as a plain element with its key; a group as the timeline shows
// it, so the work line's rows are real.
const renderItem = (item: TimelineItem) => {
  asked.push(item);
  return item.type === "fold" ? (
    <ActivityFold key={item.key} fold={item} sessionId="s1" />
  ) : (
    <div key={item.key} data-testid={item.key}>
      {item.key}
    </div>
  );
};

function show(
  course: Course,
  items: TimelineItem[],
  more: {
    now?: Now;
    waiting?: ReadonlySet<string>;
    working?: ReactNode;
    result?: (st: Station) => ReactNode;
    wait?: (st: Station) => ReactNode;
    inResult?: (st: Station, item: TimelineItem) => boolean;
  } = {},
) {
  return render(
    <Stations
      course={course}
      items={items}
      renderItem={renderItem}
      {...more}
    />,
  );
}

const station = (name: string) =>
  screen.getByRole("button", { name: new RegExp(`^${name}: `) });
const rowOf = (name: string) => station(name).closest("li") as HTMLElement;
const bodyOf = (name: string) =>
  rowOf(name).querySelector(":scope > .st-b") as HTMLElement | null;
const workLine = (name: string) =>
  within(rowOf(name)).getByRole("button", { name: /^Work/ });

// The mock loop: built twice, the second waits for the owner's look.
const mockLoop: Course = {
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

// Planned and building: the units run.
const building: Course = {
  steps: [
    step("plan", "done"),
    step("plan_check", "done"),
    step("units", "running", { count: 2 }),
    step("code_review", "pending"),
    step("merge", "pending"),
  ],
  spans: [span("plan", 10), span("plan_check", 20), span("units", 30)],
};
const buildingItems = [
  user("go", 5),
  text("p", 11),
  fold("fp", [tool("a", 12), tool("b", 13), thought("t", 14)]),
  text("c", 21),
  text("u", 31),
  notice("n", 32),
  fold("fu", [tool("c", 33)]),
];

// Through: merged and released.
const through: Course = {
  steps: [
    step("plan", "done"),
    step("units", "done"),
    step("merge", "done", { pr: 20 }),
    step("release", "done"),
  ],
  spans: [
    span("plan", 10),
    span("units", 20),
    span("merge", 30),
    span("release", 40),
  ],
};
const throughItems = [
  user("go", 5),
  text("p", 11),
  text("u", 21),
  text("m", 31),
  text("rel", 41),
];

describe("Stations", () => {
  beforeEach(() => {
    asked.length = 0;
  });

  it("lists the stations as one block in course order, the check before the plan, no phase headings", () => {
    const { container } = show(mockLoop, mockItems);
    expect(screen.queryAllByRole("heading")).toHaveLength(0);
    expect(container.querySelectorAll(".st-acc")).toHaveLength(1);
    expect(
      [...container.querySelectorAll(".st-row .st-nm")].map(
        (n) => n.textContent,
      ),
    ).toEqual([
      "Mock",
      "Mock review",
      "Plan check",
      "Plan",
      "Units",
      "Code review",
      "Gate",
      "Merge",
      "Release",
    ]);
    // The rounds as a note, the finished passes' time.
    expect(rowOf("Mock").querySelector(".st-note")).toHaveTextContent(
      "round 2",
    );
    expect(rowOf("Mock").querySelector(".st-du")).toHaveTextContent("7m 00s");
  });

  it("opens only the station the course stands at", () => {
    show(mockLoop, mockItems, {
      now: { mode: "you", why: "stopped", step: mockLoop.steps[1] },
    });
    expect(station("Mock review")).toHaveAttribute("aria-expanded", "true");
    expect(rowOf("Mock review")).toHaveAttribute("aria-current", "step");
    expect(rowOf("Mock review")).toHaveClass("st-wait");
    expect(station("Mock review")).toHaveAccessibleName(
      /^Mock review: waiting on you\s·\slook at the mock$/,
    );
    expect(screen.getByTestId("r1")).toBeInTheDocument();
    expect(screen.getByTestId("r2")).toBeInTheDocument();
    expect(station("Mock")).toHaveAttribute("aria-expanded", "false");
    expect(screen.queryByTestId("m1")).toBeNull();
  });

  it("opens the last station with items once the course is through", () => {
    const { container } = show(through, throughItems);
    expect(station("Release")).toHaveAttribute("aria-expanded", "true");
    for (const name of ["Plan", "Units", "Merge"])
      expect(station(name)).toHaveAttribute("aria-expanded", "false");
    const mark = container.querySelector("[data-follow-end]");
    expect(mark?.parentElement).toBe(bodyOf("Release"));
  });

  it("keeps a station with a waiting card open, closing it does nothing", () => {
    const c: Course = {
      steps: [step("plan", "done"), step("units", "running")],
      spans: [span("plan", 10), span("units", 20)],
    };
    show(c, [user("go", 5), question("q", 12), text("u", 21)], {
      waiting: new Set(["q"]),
    });
    const plan = station("Plan");
    expect(plan).toHaveAttribute("aria-expanded", "true");
    expect(plan).toHaveAttribute("aria-disabled", "true");
    fireEvent.click(plan);
    expect(plan).toHaveAttribute("aria-expanded", "true");
    expect(screen.getByTestId("q")).toBeInTheDocument();
    // The current one is open too.
    expect(station("Units")).toHaveAttribute("aria-expanded", "true");
  });

  it("opens a finished station on click until the course moves on", () => {
    const at = (here: "units" | "code_review"): Course => ({
      steps: [
        step("plan", "done"),
        step("units", here === "units" ? "running" : "done"),
        step("code_review", here === "code_review" ? "running" : "pending"),
      ],
      spans: [
        span("plan", 10),
        span("units", 20),
        ...(here === "code_review" ? [span("code_review", 30)] : []),
      ],
    });
    const items = [user("go", 5), text("p", 11), text("u", 21), text("r", 31)];
    const { rerender } = show(at("units"), items);
    expect(station("Plan")).toHaveAttribute("aria-expanded", "false");
    fireEvent.click(station("Plan"));
    fireEvent.click(station("Units"));
    expect(station("Plan")).toHaveAttribute("aria-expanded", "true");
    expect(station("Units")).toHaveAttribute("aria-expanded", "false");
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

  it("dims pending stations without items and keeps them shut", () => {
    show(mockLoop, mockItems);
    const units = station("Units");
    expect(units).toBeDisabled();
    expect(units).not.toHaveAttribute("aria-expanded");
    expect(rowOf("Units")).toHaveClass("pending");
    expect(rowOf("Units").querySelector(".st-chev")).toBeNull();
    expect(rowOf("Units").querySelector(".st-nochev")).not.toBeNull();
  });

  it("shows a step without a plan this round as a dim row", () => {
    const c: Course = {
      steps: [
        step("plan", "none"),
        step("plan_check", "none"),
        step("units", "running"),
      ],
      spans: [span("units", 10)],
    };
    show(c, [user("fix", 5), text("u", 11)]);
    expect(station("Plan")).toHaveAccessibleName("Plan: no plan this round");
    expect(station("Plan")).toBeDisabled();
    expect(rowOf("Plan")).toHaveClass("none");
    expect(station("Units")).toHaveAttribute("aria-expanded", "true");
  });

  const names = (container: HTMLElement) =>
    [...container.querySelectorAll(".st-row .st-nm")].map((n) => n.textContent);

  it("shows the mock rows only when a mock ran in this cycle, the fixes only once one ran", () => {
    const steps = [
      step("mock", "pending", { round: 2 }),
      step("mock_review", "pending", { round: 2 }),
      step("plan", "none"),
      step("units", "running"),
      step("code_review", "pending"),
      step("fixes", "pending"),
      step("merge", "pending"),
    ];
    const items = [user("fix", 5), text("u", 11)];
    const { container, unmount } = show(
      { steps, spans: [span("units", 10)] },
      items,
    );
    expect(names(container)).toEqual(["Plan", "Units", "Code review", "Merge"]);
    unmount();
    const ran = show(
      {
        steps: steps.map((s) =>
          s.id === "mock" || s.id === "fixes" ? { ...s, state: "done" } : s,
        ),
        spans: [span("units", 10)],
      },
      items,
    );
    expect(names(ran.container)).toEqual([
      "Mock",
      "Mock review",
      "Plan",
      "Units",
      "Code review",
      "Fixes",
      "Merge",
    ]);
  });

  describe("time", () => {
    beforeEach(() => {
      vi.useFakeTimers({ toFake: ["Date"] });
      vi.setSystemTime(new Date("2026-12-12T09:31:00Z"));
    });
    afterEach(() => vi.useRealTimers());

    it("gives a running station its time so far and no time of day, a done one its total and end", () => {
      const c: Course = {
        steps: [step("plan", "done"), step("units", "running")],
        spans: [
          span("plan", 10, "2026-12-12T07:00:00Z", "2026-12-12T07:08:04Z"),
          span("units", 20, "2026-12-12T08:00:00Z"),
        ],
      };
      show(c, [user("go", 5), text("p", 11), text("u", 21)]);
      expect(rowOf("Units").querySelector(".st-du")).toHaveTextContent(
        "1h 31m",
      );
      expect(rowOf("Units").querySelector(".st-tm")).toBeEmptyDOMElement();
      expect(rowOf("Plan").querySelector(".st-du")).toHaveTextContent("8m 04s");
      expect(rowOf("Plan").querySelector(".st-tm")).toHaveTextContent(
        /\d\d:\d\d/,
      );
    });

    it("stands a fresh course's first station for the agent at work", () => {
      const c: Course = {
        steps: [
          step("mock", "pending"),
          step("plan", "pending"),
          step("units", "pending"),
        ],
      };
      show(c, [user("go", 5), text("t", 6)], {
        now: { mode: "work", why: "working", since: "2026-12-12T09:27:48Z" },
      });
      // No mock ran: the plan is the first station.
      expect(station("Plan")).toHaveAccessibleName("Plan: working");
      expect(rowOf("Plan")).toHaveClass("running");
      expect(rowOf("Plan").querySelector(".st-run")).not.toBeNull();
      expect(rowOf("Plan").querySelector(".st-du")).toHaveTextContent("3m 12s");
      expect(station("Plan")).toHaveAttribute("aria-expanded", "true");
      expect(station("Units")).toHaveAccessibleName("Units: not yet");
    });
  });

  it("names on whom a waiting station waits, a merge still to come too", () => {
    const c: Course = {
      steps: [step("units", "done"), step("merge", "pending")],
      spans: [
        span("units", 10, "2026-12-12T08:00:00Z", "2026-12-12T08:30:00Z"),
      ],
      pull: { number: 20 },
    };
    show(c, [user("go", 5), text("u", 11)], {
      now: { mode: "you", why: "stopped", step: c.steps[1] },
    });
    expect(station("Merge")).toHaveAccessibleName(
      /^Merge: waiting on you\s·\s#20 ready$/,
    );
    expect(rowOf("Merge")).toHaveClass("pending", "st-wait");
  });

  it("leaves out of the conversation what the result shows", () => {
    show(building, buildingItems, {
      result: (st) =>
        st.step.id === "units" ? <div data-testid="result" /> : null,
      inResult: (st, it) => st.step.id === "units" && it.key === "u",
    });
    const body = bodyOf("Units") as HTMLElement;
    expect(within(body).getByTestId("result")).toBeInTheDocument();
    expect(within(body).queryByTestId("u")).toBeNull();
    // With nothing else to say, no conversation.
    expect(body.querySelector(".st-thr")).toBeNull();
  });

  it("orders a body in time: conversation, work, result, wait", () => {
    const { container } = show(building, buildingItems, {
      result: (st) =>
        st.step.id === "plan" ? <div data-testid="result" /> : null,
      wait: (st) =>
        st.step.id === "plan" ? <div data-testid="wait" /> : undefined,
    });
    const parts = (el: Element) =>
      [...el.children].map((c) =>
        c.querySelector("[data-testid=result]")
          ? "result"
          : c.querySelector("[data-testid=wait]")
            ? "wait"
            : c.className,
      );
    fireEvent.click(station("Plan"));
    expect(parts(bodyOf("Plan") as HTMLElement)).toEqual([
      "st-thr",
      "st-work",
      "result",
      "wait",
    ]);
    // Nothing given: no slot.
    expect(parts(bodyOf("Units") as HTMLElement)).toEqual([
      "st-thr",
      "st-work",
      "st-end",
    ]);
    expect(container.querySelectorAll(".st-part")).toHaveLength(1);
    expect(container.querySelectorAll(".st-line")).toHaveLength(1);
  });

  it("keeps a running station's live work at its end, the result before it", () => {
    show(building, buildingItems, {
      result: (st) =>
        st.step.id === "units" ? <div data-testid="result" /> : null,
      working: <div data-testid="working" />,
    });
    const body = bodyOf("Units") as HTMLElement;
    expect(
      [...body.children].map((c) =>
        c.querySelector("[data-testid=result]")
          ? "result"
          : c.getAttribute("data-testid") === "working"
            ? "working"
            : c.className,
      ),
    ).toEqual(["st-thr", "result", "st-work", "working", "st-end"]);
  });

  it("answers a decided plan with the owner's bubble after it", () => {
    const decided = (
      resolved: PlanItem["resolved"],
      key = "plan:p",
    ): PlanItem => ({
      type: "plan",
      key,
      request: { requestId: key, plan: "# P" },
      open: false,
      resolved,
      seq: 12,
    });
    const c: Course = {
      steps: [
        step("plan", "done", { at: "2026-12-12T08:07:00Z" }),
        step("units", "running"),
      ],
      spans: [span("plan", 10), span("units", 20)],
    };
    const approved = decided({ requestId: "p", decision: "approved" });
    const rejected = decided(
      { requestId: "q", decision: "rejected", feedback: "Split Uri out." },
      "plan:q",
    );
    show(c, [user("go", 5), rejected, approved, text("u", 21)], {
      // The newest plan shows as the document.
      inResult: (_st, it) => it === approved,
    });
    fireEvent.click(station("Plan"));
    const talk = bodyOf("Plan")?.querySelector(".st-thr") as HTMLElement;
    expect([...talk.children].map((c) => c.textContent)).toEqual([
      "Conversation",
      "go",
      "plan:q",
      "Split Uri out.",
      "plan:p:decision",
    ]);
    // The older decision's time is not known: a bubble without one, not the
    // plan step's stamp.
    expect(asked.find((i) => i.key === "plan:q:decision")).toBeUndefined();
    expect(talk.children[3].querySelector(".u-meta")).toBeNull();
    const bubble = asked.find((i) => i.key === "plan:p:decision");
    expect(bubble).toMatchObject({
      type: "user",
      text: "Approve",
      ts: "2026-12-12T08:07:00Z",
      origin: "user",
    });
  });

  it("opens an empty station a render prop gives something to", () => {
    show(building, buildingItems, {
      wait: (st) =>
        st.step.id === "code_review" ? <div data-testid="wait" /> : null,
    });
    expect(station("Code review")).toBeEnabled();
    fireEvent.click(station("Code review"));
    expect(screen.getByTestId("wait")).toBeInTheDocument();
  });

  it("puts the owner's messages, the texts and the cards in the conversation, the rest in the work line", () => {
    show(building, buildingItems);
    const body = bodyOf("Units") as HTMLElement;
    const talk = body.querySelector(".st-thr") as HTMLElement;
    expect(talk.firstElementChild).toHaveTextContent(/^Conversation$/);
    expect(within(talk).getByTestId("u")).toBeInTheDocument();
    // The work is folded behind its line.
    expect(screen.queryByTestId("n")).toBeNull();
    expect(screen.queryByTestId("fu")).toBeNull();
  });

  it("counts the work's steps and opens it to the rows without the group's line", () => {
    show(building, buildingItems);
    fireEvent.click(station("Plan"));
    // Two tool calls; a thought is no step.
    const line = workLine("Plan");
    expect(line).toHaveTextContent(/^Work\s·\s2 steps$/);
    expect(line).toHaveAttribute("aria-expanded", "false");
    // Units: a notice and one call.
    expect(workLine("Units")).toHaveTextContent(/^Work\s·\s2 steps$/);
    fireEvent.click(line);
    expect(line).toHaveAttribute("aria-expanded", "true");
    const group = screen.getByTestId("fp");
    expect(group.querySelector(".fold-head")).toBeNull();
    expect(within(group).getByText("a.go")).toBeInTheDocument();
    expect(within(group).getByText("b.go")).toBeInTheDocument();
  });

  it("says one step in the singular", () => {
    const c: Course = {
      steps: [step("plan", "running")],
      spans: [span("plan", 10)],
    };
    show(c, [user("go", 5), notice("n", 11)]);
    expect(workLine("Plan")).toHaveTextContent(/^Work\s·\s1 step$/);
  });

  it("shows the running group's live line under the folded work line", () => {
    const live = fold("live", [tool("x", 33, "x/y.go")], {
      running: true,
      latest: true,
    });
    show(building, [...buildingItems.slice(0, -1), live]);
    const body = bodyOf("Units") as HTMLElement;
    const work = body.querySelector(".st-work") as HTMLElement;
    expect(within(work).getByTestId("live")).toBeInTheDocument();
    expect(
      within(work).getByTestId("live").querySelector(".fold-head"),
    ).not.toBeNull();
    // Opened, the rows stand in its place.
    fireEvent.click(workLine("Units"));
    expect(
      within(work).getByTestId("live").querySelector(".fold-head"),
    ).toBeNull();
  });

  it("sets a station's later passes apart, each with its number and time", () => {
    show(mockLoop, mockItems);
    const talk = bodyOf("Mock review")?.querySelector(".st-thr");
    const dividers = talk?.querySelectorAll(".st-div") ?? [];
    expect(dividers).toHaveLength(1);
    expect(dividers[0]).toHaveTextContent(/^Round 2\s·\s(.* )?09:12$/);
    expect([...(talk?.children ?? [])].map((c) => c.textContent)).toEqual([
      "Conversation",
      "r1",
      "again",
      expect.stringMatching(/^Round 2/),
      "r2",
    ]);
  });

  it("numbers the later passes of a station that is not the mock's", () => {
    show(
      {
        steps: [step("units", "running"), step("code_review", "pending")],
        spans: [
          span("units", 10),
          span("code_review", 20),
          span("units", 30, "2026-12-12T08:30:00Z"),
        ],
      },
      [user("go", 5), text("a", 11), notice("b", 31)],
    );
    expect(rowOf("Units").querySelector(".st-note")).toHaveTextContent(
      "2 passes",
    );
    // A later pass with work only still gets its divider.
    const div = rowOf("Units").querySelector(".st-div");
    expect(div).toHaveTextContent(/^Pass 2\s·\s(.* )?09:30$/);
  });

  it("ends the followed station in the working row and the marker, after the work line", () => {
    const { container } = show(building, buildingItems, {
      working: <div data-testid="working" />,
    });
    const body = bodyOf("Units") as HTMLElement;
    const working = screen.getByTestId("working");
    expect(working.parentElement).toBe(body);
    expect(working.previousElementSibling).toHaveClass("st-work");
    expect(workLine("Units")).toHaveAttribute("aria-expanded", "false");
    expect(working.nextElementSibling).toHaveAttribute("data-follow-end");
    expect(container.querySelectorAll("[data-follow-end]")).toHaveLength(1);
    // Closed by the owner: right after its header.
    fireEvent.click(station("Units"));
    const closed = screen.getByTestId("working");
    expect(closed.parentElement).toBe(rowOf("Units"));
    expect(closed.previousElementSibling).toBe(station("Units"));
    expect(closed.nextElementSibling).toHaveAttribute("data-follow-end");
  });

  it("follows the station holding the newest item when the current one is empty", () => {
    const c: Course = {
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
    expect(station("Merge")).toBeDisabled();
    expect(station("Code review")).toHaveAttribute("aria-expanded", "true");
    expect(station("Gate")).toHaveAttribute("aria-expanded", "false");
    const mark = container.querySelector("[data-follow-end]");
    expect(mark?.parentElement).toBe(bodyOf("Code review"));
  });

  it("holds a fresh course's conversation in its first station, the marker after the header when empty", () => {
    const fresh: Course = {
      steps: [step("plan", "pending"), step("units", "pending")],
    };
    const empty = show(fresh, []);
    expect(station("Plan")).toBeDisabled();
    expect(
      rowOf("Plan").querySelector(":scope > [data-follow-end]"),
    ).not.toBeNull();
    empty.unmount();

    show(fresh, [user("go", 1), fold("g", [tool("r", 2)], { running: true })]);
    expect(station("Plan")).toHaveAttribute("aria-expanded", "true");
    expect(
      within(bodyOf("Plan") as HTMLElement).getByTestId("go"),
    ).toBeInTheDocument();
    expect(station("Units")).toBeDisabled();
  });

  it("hands a split group's pieces to renderItem as they are", () => {
    const c: Course = {
      steps: [step("units", "done"), step("code_review", "running")],
      spans: [span("units", 10), span("code_review", 20)],
    };
    const group = fold("g", [thought("a", 11), tool("b", 21)], {
      running: true,
      latest: true,
    });
    show(c, [user("go", 5), group]);
    fireEvent.click(workLine("Code review"));
    const last = asked.find((i) => i.key === "g@20") as FoldItem;
    expect(last.rows.map((r) => r.key)).toEqual(["b"]);
    expect(asked).not.toContain(group);
    expect(screen.getByTestId("g@20")).toBeInTheDocument();
  });

  describe("earlier", () => {
    const next: Course = {
      steps: [
        step("plan", "none"),
        step("units", "running"),
        step("merge", "pending"),
      ],
      spans: [span("units", 60)],
      earlier: [
        { seq: 30, pr: 19 },
        {
          seq: 50,
          pr: 20,
          version: "0.0.9",
          mergedAt: "2026-12-12T09:10:00Z",
          releasedAt: "2026-12-12T09:12:00Z",
          steps: [
            step("plan", "done"),
            step("units", "done"),
            step("merge", "done"),
          ],
          spans: [span("plan", 32), span("units", 40), span("merge", 45)],
        },
      ],
    };
    const items = [
      user("old", 1),
      text("o", 2),
      user("go", 31),
      text("p", 33),
      text("u", 41),
      text("m", 46),
      user("fix", 55),
      text("now", 61),
    ];

    it("folds the earlier cycles into one block above, its stations inside", () => {
      const { container } = show(next, items);
      const blocks = container.querySelectorAll(".st-acc");
      expect(blocks).toHaveLength(2);
      const earlier = station("Earlier");
      expect(blocks[0]).toContainElement(earlier);
      expect(earlier).toHaveAccessibleName(
        "Earlier: merged #20 · released 0.0.9",
      );
      expect(earlier).toHaveAttribute("aria-expanded", "false");
      expect(rowOf("Earlier").querySelector(".st-tm")).toHaveTextContent(
        /10:12$/,
      );
      // The current cycle holds only its own.
      expect(station("Units")).toHaveAttribute("aria-expanded", "true");
      expect(screen.getByTestId("fix")).toBeInTheDocument();
      expect(screen.queryByTestId("u")).toBeNull();

      fireEvent.click(earlier);
      expect(earlier).toHaveAttribute("aria-expanded", "true");
      const rows = within(blocks[0] as HTMLElement).getAllByRole("listitem");
      expect(rows.map((r) => r.querySelector(".st-nm")?.textContent)).toEqual([
        "Earlier",
        "Plan",
        "Units",
        "Merge",
      ]);
      // Before its spans: in the Earlier row's own body.
      expect(
        within(bodyOf("Earlier") as HTMLElement).getByTestId("old"),
      ).toBeInTheDocument();
      // Its stations closed, opened by click.
      const units = within(rows[2]).getByRole("button", { name: /^Units: / });
      expect(units).toHaveAttribute("aria-expanded", "false");
      fireEvent.click(units);
      expect(units).toHaveAttribute("aria-expanded", "true");
      expect(screen.getByTestId("u")).toBeInTheDocument();
    });

    it("shows an earlier cycle's plan in its conversation, the decision after it", () => {
      const plan: PlanItem = {
        type: "plan",
        key: "plan:old",
        request: { requestId: "old", plan: "# P" },
        open: false,
        resolved: { requestId: "old", decision: "approved" },
        seq: 34,
      };
      const withPlan = [...items.slice(0, 4), plan, ...items.slice(4)];
      const c: Course = {
        ...next,
        earlier: [
          next.earlier![0],
          {
            ...next.earlier![1],
            steps: [
              step("plan", "done", { at: "2026-12-12T09:00:00Z" }),
              step("units", "done"),
              step("merge", "done"),
            ],
          },
        ],
      };
      const { container } = show(c, withPlan, { inResult: realInResult });
      fireEvent.click(station("Earlier"));
      const block = container.querySelectorAll(".st-acc")[0] as HTMLElement;
      fireEvent.click(within(block).getByRole("button", { name: /^Plan: / }));
      const body = within(block)
        .getByRole("button", { name: /^Plan: / })
        .closest("li")
        ?.querySelector(".st-thr") as HTMLElement;
      expect([...body.children].map((n) => n.textContent)).toEqual([
        "Conversation",
        "go",
        "p",
        "plan:old",
        "plan:old:decision",
      ]);
    });

    it("shows all of it as one thread when the newest entry kept no steps", () => {
      const bare: Course = {
        ...next,
        earlier: [{ seq: 50, pr: 20 }],
      };
      show(bare, items);
      const earlier = station("Earlier");
      expect(earlier).toHaveAccessibleName("Earlier: merged #20");
      fireEvent.click(earlier);
      const body = bodyOf("Earlier") as HTMLElement;
      for (const k of ["old", "o", "go", "p", "u", "m"])
        expect(within(body).getByTestId(k)).toBeInTheDocument();
      expect(rowOf("Earlier").parentElement?.children).toHaveLength(1);
    });

    it("says before this cycle without a merge or a release, and falls back to the last owner message without entries", () => {
      const { unmount } = show({ ...next, earlier: [{ seq: 50 }] }, items);
      expect(station("Earlier")).toHaveAccessibleName(
        "Earlier: Before this cycle",
      );
      unmount();
      // A cycle closed without a merge left only its way back to plan.
      const plain: Course = {
        steps: [step("plan", "done"), step("units", "running")],
        spans: [span("plan", 10), span("units", 20)],
        backs: [{ from: "units", to: "plan", count: 1 }],
      };
      show(plain, [
        user("old", 1),
        text("before", 2),
        user("go", 5),
        text("p", 11),
      ]);
      fireEvent.click(station("Earlier"));
      expect(screen.getByTestId("before")).toBeInTheDocument();
      expect(within(rowOf("Plan")).queryByTestId("before")).toBeNull();
    });

    it("shows no Earlier row in the first cycle, what led to the plan in its station before the plan", () => {
      // The plan is checked before it is proposed; a check sent it back once.
      const first: Course = {
        steps: [step("plan", "running"), step("plan_check", "done")],
        spans: [span("plan_check", 10), span("plan", 20)],
        backs: [{ from: "plan_check", to: "plan", count: 1 }],
      };
      show(first, [
        user("ask", 1),
        text("finding", 2),
        user("steer", 5),
        text("checking", 11),
        text("proposed", 21),
      ]);
      expect(
        screen.queryByRole("button", { name: /^Earlier: / }),
      ).not.toBeInTheDocument();
      const plan = bodyOf("Plan") as HTMLElement;
      const order = ["ask", "finding", "steer", "proposed"].map((k) =>
        within(plan).getByTestId(k),
      );
      order.reduce((a, b) => {
        expect(a.compareDocumentPosition(b)).toBe(
          Node.DOCUMENT_POSITION_FOLLOWING,
        );
        return b;
      });
      expect(within(plan).queryByTestId("checking")).toBeNull();
    });

    it("shows no Earlier row when the cycle holds everything", () => {
      show(through, throughItems);
      expect(
        screen.queryByRole("button", { name: /^Earlier: / }),
      ).not.toBeInTheDocument();
    });
  });
});

// A spec session's course: plan and plan check only (mock and mock review
// once a mock round ran), nothing after them.
describe("Stations of a spec session", () => {
  beforeEach(() => {
    asked.length = 0;
  });

  const names = (container: HTMLElement) =>
    [...container.querySelectorAll(".st-row .st-nm")].map((n) => n.textContent);

  it("lists plan check and plan from the first moment, the ask in the plan", () => {
    const fresh: Course = {
      steps: [step("plan", "pending"), step("plan_check", "pending")],
    };
    const { container } = show(fresh, [user("go", 5), text("a", 6)], {
      now: { mode: "work", why: "working", step: fresh.steps[0] },
    });
    expect(names(container)).toEqual(["Plan check", "Plan"]);
    expect(station("Plan")).toHaveAttribute("aria-expanded", "true");
    expect(within(bodyOf("Plan") as HTMLElement).getByTestId("go"));
  });

  it("notes the plan's version and the version its check read", () => {
    const c: Course = {
      steps: [
        step("plan", "running", { version: 3 }),
        step("plan_check", "done", { read: 3, count: 2 }),
      ],
      spans: [span("plan", 10), span("plan_check", 20)],
      objections: [
        { claim: "a", pass: 1 },
        { claim: "b", pass: 1 },
        { claim: "c", pass: 2 },
      ],
    };
    show(c, [user("go", 5), text("p", 11), text("c", 21)]);
    expect(rowOf("Plan").querySelector(".st-note")).toHaveTextContent(/^v3$/);
    // The last pass's objections, not all of the cycle's.
    expect(station("Plan check")).toHaveAccessibleName(
      /^Plan check: read v3\s·\s1 objection$/,
    );
  });

  it("says that a failed review gave no answer", () => {
    const c: Course = {
      steps: [
        step("plan", "running", { version: 1 }),
        step("plan_check", "missing", { count: 1 }),
      ],
      spans: [span("plan_check", 10), span("plan", 20)],
    };
    show(c, [user("go", 5), text("c", 11), text("p", 21)]);
    expect(station("Plan check")).toHaveAccessibleName(
      "Plan check: the review gave no answer",
    );
  });

  it("asks for a further pass at the waiting plan when the check read an older one", () => {
    const c: Course = {
      steps: [
        step("plan", "running", { version: 3 }),
        step("plan_check", "stale", { read: 2, count: 1 }),
      ],
      spans: [span("plan", 10), span("plan_check", 20), span("plan", 30)],
    };
    show(c, [user("go", 5), text("p", 11), text("c", 21), text("p2", 31)], {
      now: { mode: "you", why: "plan", step: c.steps[0] },
      wait: (st) =>
        st.step.id === "plan" ? <div data-testid="recheck" /> : null,
    });
    // The check keeps its stamp; the ask is the plan's, at its end.
    expect(rowOf("Plan check")).toHaveClass("stale");
    expect(rowOf("Plan check")).not.toHaveClass("st-wait");
    expect(station("Plan check")).toHaveAccessibleName(
      /^Plan check: read v2\s·\sthe plan is v3$/,
    );
    expect(rowOf("Plan")).toHaveClass("st-wait");
    expect(station("Plan")).toHaveAttribute("aria-expanded", "true");
    const body = bodyOf("Plan") as HTMLElement;
    expect(within(body).getByTestId("recheck")).toBeInTheDocument();
    expect(body.lastElementChild?.previousElementSibling).toHaveClass(
      "st-line",
    );
  });

  it("follows the station whose line waits on the owner, not the one with the newest item", () => {
    const c: Course = {
      steps: [
        step("plan", "running", { version: 1 }),
        step("plan_check", "done", { read: 1, count: 1 }),
      ],
      spans: [span("plan", 10), span("plan_check", 20)],
    };
    const { container } = show(
      c,
      [user("go", 5), text("p", 11), text("c", 21)],
      {
        now: { mode: "you", why: "plan", step: c.steps[0] },
        wait: (st) =>
          st.step.id === "plan" ? <div data-testid="approve" /> : null,
      },
    );
    expect(names(container)).toEqual(["Plan check", "Plan"]);
    const ends = container.querySelectorAll("[data-follow-end]");
    expect(ends).toHaveLength(1);
    expect(rowOf("Plan")).toContainElement(ends[0] as HTMLElement);
    expect(screen.getByTestId("approve").compareDocumentPosition(ends[0])).toBe(
      Node.DOCUMENT_POSITION_FOLLOWING,
    );
  });

  it("marks no wait at the plan while the agent revises it against a stale check", () => {
    const c: Course = {
      steps: [
        step("plan", "running", { version: 3 }),
        step("plan_check", "stale", { read: 2, count: 1 }),
      ],
      spans: [span("plan", 10), span("plan_check", 20), span("plan", 30)],
    };
    show(c, [user("go", 5), text("p", 11), text("c", 21), text("p2", 31)], {
      now: { mode: "work", why: "working", step: c.steps[0] },
    });
    expect(rowOf("Plan")).not.toHaveClass("st-wait");
    expect(rowOf("Plan check")).not.toHaveClass("st-wait");
  });

  it("waits for nobody on a stale check once the plan is approved", () => {
    const c: Course = {
      steps: [
        step("plan", "done", { version: 3 }),
        step("plan_check", "stale", { read: 2 }),
      ],
      spans: [span("plan", 10), span("plan_check", 20), span("plan", 30)],
    };
    show(c, [user("go", 5), text("p", 11), text("c", 21), text("p2", 31)]);
    expect(rowOf("Plan check")).not.toHaveClass("st-wait");
    expect(rowOf("Plan")).not.toHaveClass("st-wait");
  });
});
