import {
  act,
  fireEvent,
  render,
  screen,
  waitFor,
  within,
} from "@testing-library/react";

import type { Course, CourseStep, SessionSummary } from "../api/types.gen";
import { formatTime } from "../i18n/format";
import { orderOf, slipOf, type Order, type Slip } from "./order";
import { WorkOrder } from "./WorkOrder";

const step = (
  id: CourseStep["id"],
  state: CourseStep["state"],
  more: Partial<CourseStep> = {},
): CourseStep => ({ id, state, round: 1, ...more });

const ses = (
  over: Partial<SessionSummary> & { id: string },
): SessionSummary => ({
  projectId: "p",
  title: over.id,
  titlePending: false,
  provider: "claude",
  model: "m",
  mode: "auto",
  status: "idle",
  unseen: false,
  repos: ["flow"],
  branch: "b",
  backgroundTasks: 0,
  lastActivityAt: "2026-12-15T08:00:00Z",
  createdAt: "2026-12-15T06:00:00Z",
  ...over,
});

const IDLE = { started: [] };

// of is a session's order and slip, as the session view reads them.
function of(
  s: SessionSummary,
  sessions: readonly SessionSummary[] = [s],
  shownUnit?: string,
): { order: Order; slip: Slip } {
  const order = orderOf(s, sessions, shownUnit);
  if (!order) throw new Error("no order");
  return { order, slip: slipOf(order, IDLE) };
}

// The slip in the column (the sheet's opens only on a click).
const margin = (c: HTMLElement) =>
  c.querySelector(".wo-col-in > nav") as HTMLElement;
const station = (nav: HTMLElement, name: string) =>
  within(nav).getByRole("region", { name });
const rowOf = (nav: HTMLElement, name: RegExp) =>
  [...nav.querySelectorAll<HTMLElement>(".wo-row")].find((r) =>
    name.test(r.textContent ?? ""),
  ) as HTMLElement;

// The column's height and the slip's content height, as the room for the
// recap's six lines is measured: .wo-col's clientHeight, the scroller's
// scrollHeight. jsdom has no layout.
const size = (c: HTMLElement, colH: number, slipH: number) => {
  const col = c.querySelector(".wo-col") as HTMLElement;
  Object.defineProperty(col, "clientHeight", {
    value: colH,
    configurable: true,
  });
  const scroller = c.querySelector(".wo-slip-in") as HTMLElement;
  Object.defineProperty(scroller, "scrollHeight", {
    value: slipH,
    configurable: true,
  });
};

const now = new Date();
const today = new Date(
  now.getFullYear(),
  now.getMonth(),
  now.getDate(),
  7,
  31,
).toISOString();

// The merge waits on the owner: two review passes, an earlier cycle.
const mergeCourse = (): Course => ({
  steps: [
    step("units", "done", { at: today }),
    step("code_review", "done", { at: today }),
    step("gate", "done", { at: today }),
    step("merge", "pending"),
    step("release", "pending"),
  ],
  spans: [
    { step: "units", seq: 1, at: today, end: today },
    { step: "code_review", seq: 2, at: today, end: today },
    { step: "code_review", seq: 3, at: today, end: today },
  ],
  pull: { number: 372 },
  earlier: [{ seq: 1, version: "0.1.232" }],
});

describe("WorkOrder", () => {
  it("prints each stamp, a done one by its time or a check mark", () => {
    const course: Course = {
      steps: [
        step("plan", "done"),
        step("plan_check", "done", { at: today }),
        step("units", "done"),
        step("code_review", "missing"),
        step("fixes", "done"),
        step("gate", "stale"),
        step("merge", "refused"),
        step("release", "running"),
        step("deploy", "pending"),
      ],
      units: [{ id: "f1", step: "fixes", state: "done", at: today }],
    };
    const lead = ses({ id: "b", course, status: "working" });
    const { container } = render(<WorkOrder {...of(lead)} recap={{}} />);
    const nav = margin(container);
    const stamp = (name: RegExp) =>
      rowOf(nav, name).querySelector(".wo-stamp") as HTMLElement;
    expect(stamp(/^Plan(?! check)/)).toHaveAttribute("role", "img");
    expect(stamp(/^Plan(?! check)/)).toHaveAccessibleName("done");
    expect(stamp(/^Plan check/)).toHaveTextContent(formatTime(new Date(today)));
    expect(stamp(/^Code review/)).toHaveTextContent("missing");
    expect(stamp(/^Gate/)).toHaveTextContent("stale");
    expect(stamp(/^Merge/)).toHaveTextContent("refused");
    expect(stamp(/^Release/)).toHaveTextContent("running");
    // Not reached: an empty box, the word for a screen reader.
    expect(stamp(/^Deploy/)).toHaveClass("s-pending");
    expect(within(stamp(/^Deploy/)).getByText("not yet")).toHaveClass("sr");
    // The most urgent stamp lights its station.
    expect(station(nav, "Shipping")).toHaveClass("s-refused");
  });

  it("says you where the course waits on the owner, and your pass", () => {
    const waits = ses({
      id: "b",
      status: "done",
      course: { steps: [step("units", "done"), step("merge", "pending")] },
    });
    const first = render(<WorkOrder {...of(waits)} recap={{}} />);
    expect(rowOf(margin(first.container), /^Merge/)).toHaveTextContent(
      /^Mergeyouwaiting on you/,
    );
    first.unmount();
    const passed = ses({
      id: "b",
      course: { steps: [step("code_review", "overridden")] },
    });
    const second = render(<WorkOrder {...of(passed)} recap={{}} />);
    expect(rowOf(margin(second.container), /^Code review/)).toHaveTextContent(
      "your pass",
    );
  });

  it("stamps next what the owner's word covers, the current row saying how far", () => {
    const course: Course = {
      ...mergeCourse(),
      deployable: true,
      go: { through: "deploy" },
    };
    const lead = ses({ id: "b", course, status: "working" });
    const { container } = render(<WorkOrder {...of(lead)} recap={{}} />);
    const nav = margin(container);
    for (const name of [/^Merge/, /^Release/, /^Deploy/]) {
      const stamp = rowOf(nav, name).querySelector(".wo-stamp");
      expect(stamp).toHaveClass("s-next");
      expect(stamp).toHaveTextContent("next");
    }
    // The Deploy row stands for no step yet: nothing to open.
    expect(rowOf(nav, /^Deploy/).tagName).toBe("DIV");
    expect(rowOf(nav, /^Merge/).querySelector(".wo-f")).toHaveTextContent(
      "on your word, through Deploy",
    );
    expect(station(nav, "Shipping")).toHaveClass("s-next");
  });

  it("puts the current step's fact under its row, counts passes, names the earlier cycles", () => {
    const lead = ses({ id: "b", course: mergeCourse(), status: "done" });
    const { container } = render(<WorkOrder {...of(lead)} recap={{}} />);
    const nav = margin(container);
    expect(station(nav, "Shipping")).toHaveClass("current");
    const merge = rowOf(nav, /^Merge/);
    expect(merge.querySelector(".wo-f")).toHaveTextContent(
      /^waiting on you\s·\s#372 ready$/,
    );
    expect(rowOf(nav, /^Code review/)).toHaveTextContent(/^Code review×2/);
    expect(nav.querySelectorAll(".wo-f")).toHaveLength(1);
    expect(nav.querySelector(".wo-foot")).toHaveTextContent(
      "Earlier: 1 cycle, released 0.1.232",
    );
  });

  it("marks the unit shown in the lead's stream, and a unit's own session", () => {
    const course: Course = {
      steps: [step("units", "running"), step("merge", "pending")],
      units: [
        { id: "u1", step: "units", state: "done", at: today },
        { id: "u2", step: "units", state: "running", session: true, at: today },
      ],
    };
    const lead = ses({ id: "b", course });
    const shown = render(<WorkOrder {...of(lead, [lead], "u1")} recap={{}} />);
    const units = rowOf(margin(shown.container), /^Units/);
    expect(units).toHaveClass("here");
    expect(units.querySelector(".wo-f.me")).toHaveTextContent("shown: U1");
    // The lead's own stations row carries no mark.
    expect(
      shown.container.querySelector(".wo-stc.here, .wo-stc .wo-hm"),
    ).toBeNull();
    shown.unmount();

    const child = ses({ id: "u2", parentId: "b" });
    const own = render(<WorkOrder {...of(child, [lead, child])} recap={{}} />);
    expect(
      rowOf(margin(own.container), /^Units/).querySelector(".wo-f.me"),
    ).toHaveTextContent("this session: U2");
  });

  it("marks the station of a built spec", () => {
    const spec = ses({
      id: "spec",
      kind: "spec",
      builtBy: "b",
      course: { steps: [step("plan", "done", { version: 3 })] },
    });
    const lead = ses({
      id: "b",
      course: {
        steps: [
          step("spec", "done", {
            spec: { sessionId: "spec", title: "Target", version: 3 },
          }),
          step("units", "running"),
        ],
      },
    });
    const { container } = render(
      <WorkOrder {...of(spec, [spec, lead])} recap={{}} />,
    );
    const nav = margin(container);
    expect(
      within(station(nav, "Planning")).getByText("this session"),
    ).toBeInTheDocument();
    expect(rowOf(nav, /^Plan/)).toHaveTextContent(/^Planv3/);
  });

  it("sends a row's click where its step happened; a row with nothing to show is no button", () => {
    const lead = ses({ id: "b", course: mergeCourse(), status: "done" });
    const onStep = vi.fn();
    const { container } = render(
      <WorkOrder
        {...of(lead)}
        recap={{}}
        onStep={onStep}
        canStep={(r) => r.stamp !== "pending"}
      />,
    );
    const nav = margin(container);
    fireEvent.click(within(nav).getByRole("button", { name: /^Gate/ }));
    expect(onStep).toHaveBeenCalledWith(
      expect.objectContaining({ id: "gate", stamp: "done" }),
    );
    expect(within(nav).queryByRole("button", { name: /^Release/ })).toBeNull();
    expect(rowOf(nav, /^Release/).tagName).toBe("DIV");
  });

  it("names Inspection where a stale gate holds the course back from the merge", () => {
    const course = mergeCourse();
    course.steps = course.steps.map((s) =>
      s.id === "gate" ? { ...s, state: "stale" } : s,
    );
    const lead = ses({ id: "b", course, status: "done" });
    const { container } = render(<WorkOrder {...of(lead)} recap={{}} />);
    const row = screen.getByRole("button", {
      name: "Work order: Inspection, Gate",
    });
    expect(
      [...row.querySelectorAll(".wo-stc")].map((s) => s.textContent),
    ).toEqual(["Workshop", "InspectionGatestale", "Shipping"]);
    const nav = margin(container);
    expect(station(nav, "Inspection")).toHaveClass("s-stale", "current");
    expect(station(nav, "Shipping")).not.toHaveClass("current");
    expect(rowOf(nav, /^Merge/).querySelector(".wo-stamp")).toHaveClass(
      "s-pending",
    );
  });

  it("rows the stations on a narrow pane and opens the slip from there", () => {
    const lead = ses({ id: "b", course: mergeCourse(), status: "done" });
    const onStep = vi.fn();
    const { container } = render(
      <WorkOrder
        {...of(lead)}
        recap={{}}
        onStep={onStep}
        canStep={() => true}
      />,
    );
    const row = screen.getByRole("button", {
      name: "Work order: Shipping, Merge",
    });
    expect(
      [...row.querySelectorAll(".wo-stc")].map((s) => s.textContent),
    ).toEqual(["Workshop", "Inspection", "ShippingMergeyou"]);
    expect(row.querySelector(".wo-stc.current")).toHaveClass("s-you");

    fireEvent.click(row);
    expect(row).toHaveAttribute("aria-expanded", "true");
    const sheet = container.querySelector(".wo-sheet") as HTMLElement;
    const nav = within(sheet).getByRole("navigation", { name: "Work order" });
    fireEvent.keyDown(nav, { key: "Escape" });
    expect(container.querySelector(".wo-sheet")).toBeNull();
    expect(row).toHaveFocus();

    // A click outside closes it; a row's click goes on and closes it.
    fireEvent.click(row);
    fireEvent.mouseDown(document.body);
    expect(container.querySelector(".wo-sheet")).toBeNull();
    fireEvent.click(row);
    const inSheet = container.querySelector(".wo-sheet") as HTMLElement;
    fireEvent.click(within(inSheet).getByRole("button", { name: /^Gate/ }));
    expect(onStep).toHaveBeenCalledTimes(1);
    expect(container.querySelector(".wo-sheet")).toBeNull();
  });

  it("counts a units row's runs on the slip and on the stations row", () => {
    const course: Course = {
      steps: [step("units", "running"), step("merge", "pending")],
      units: [
        { id: "u1", step: "units", state: "done", at: today },
        { id: "u2", step: "units", state: "running", at: today },
      ],
    };
    const lead = ses({ id: "b", course, status: "working" });
    const { container } = render(<WorkOrder {...of(lead)} recap={{}} />);
    expect(rowOf(margin(container), /^Units/)).toHaveTextContent(/^Units1\/2/);
    expect(
      container.querySelector(".wo-stc.current .wo-cs-nm"),
    ).toHaveTextContent("Units1/2");
  });

  it("keeps on a phone the current station's name, the mark alone of another marked here", () => {
    const units: Course = {
      steps: [
        step("spec", "done", {
          spec: { sessionId: "spec", title: "Target", version: 3 },
        }),
        step("units", "running"),
        step("merge", "pending"),
      ],
      units: [
        { id: "u1", step: "units", state: "done", at: today },
        { id: "u2", step: "units", state: "running", session: true, at: today },
      ],
    };
    const lead = ses({ id: "b", course: units, status: "working" });
    const spec = ses({
      id: "spec",
      kind: "spec",
      builtBy: "b",
      course: { steps: [step("plan", "done", { version: 3 })] },
    });
    const unit = ses({ id: "u2", parentId: "b" });
    // The names the phone keeps (.wo-sn-x hides the rest), and where the
    // mark stands.
    const phone = (c: HTMLElement) => ({
      named: [...c.querySelectorAll(".wo-sn:not(.wo-sn-x)")].map(
        (n) => n.textContent,
      ),
      marked: [...c.querySelectorAll(".wo-stc.here .wo-sn")].map(
        (n) => n.textContent,
      ),
      step: c.querySelector(".wo-stc.current .wo-cs-t")?.textContent,
    });

    // The built spec: here in Planning, the build at its units.
    const built = render(<WorkOrder {...of(spec, [spec, lead])} recap={{}} />);
    expect(phone(built.container)).toEqual({
      named: ["Workshop"],
      marked: ["Planning"],
      step: "Units",
    });
    // The count stands beside the name, not in it: it gives way first.
    expect(
      built.container.querySelector(".wo-stc.current .wo-cs-nm > .wo-n"),
    ).toHaveTextContent("1/2");
    built.unmount();

    // A unit's session: here and current are one station.
    const own = render(<WorkOrder {...of(unit, [lead, unit])} recap={{}} />);
    expect(phone(own.container)).toEqual({
      named: ["Workshop"],
      marked: ["Workshop"],
      step: "Units",
    });
    own.unmount();

    // None current: every station keeps its name.
    const through = ses({
      id: "t",
      course: { steps: [step("units", "done"), step("merge", "done")] },
    });
    const done = render(<WorkOrder {...of(through)} recap={{}} />);
    expect(phone(done.container).named).toEqual(["Workshop", "Shipping"]);
  });

  it("puts this page's foot under the slip, in the sheet too", () => {
    const lead = ses({ id: "b", course: mergeCourse(), status: "done" });
    const { container } = render(
      <WorkOrder {...of(lead)} recap={{}} foot="Sent to the build session" />,
    );
    expect(
      [...margin(container).querySelectorAll(".wo-foot")].map(
        (f) => f.textContent,
      ),
    ).toEqual([
      "Earlier: 1 cycle, released 0.1.232",
      "Sent to the build session",
    ]);
    fireEvent.click(screen.getByRole("button", { name: /^Work order/ }));
    const sheet = container.querySelector(".wo-sheet") as HTMLElement;
    expect(within(sheet).getByText("Sent to the build session")).toHaveClass(
      "wo-foot",
    );
  });

  it("shows a ship course by its Inspection and Shipping stations alone", () => {
    const course: Course = {
      ship: true,
      steps: [
        step("gate", "done", { at: today }),
        step("merge", "done", { at: today, pr: 371 }),
        step("release", "ci"),
      ],
    };
    const lead = ses({ id: "s", course });
    const { container } = render(<WorkOrder {...of(lead)} recap={{}} />);
    const nav = margin(container);
    expect(
      [...nav.querySelectorAll(".wo-stat")].map((s) =>
        s.getAttribute("aria-label"),
      ),
    ).toEqual(["Inspection", "Shipping"]);
    expect(
      within(nav.querySelector('[aria-label="Inspection"]') as HTMLElement)
        .getAllByRole("listitem")
        .map((li) => li.textContent),
    ).toEqual([expect.stringMatching(/^Gate/)]);
    expect(rowOf(nav, /^Release/)).toHaveTextContent("in CI");
  });

  it("puts the recap on top of the column, the slip under it, and in a line above the stream", () => {
    const at = "2026-12-15T07:31:00Z";
    const lead = ses({ id: "b", course: mergeCourse() });
    const { container } = render(
      <WorkOrder
        {...of(lead)}
        recap={{ text: "Moved the effort setting.", at }}
      />,
    );
    const note = screen.getByRole("complementary", { name: "Recap" });
    expect(note).toHaveTextContent("Moved the effort setting.");
    expect(note).toHaveTextContent(/^RecapMoved the effort setting\.Updated /);
    const col = container.querySelector(".wo-col") as HTMLElement;
    const inner = col.querySelector(":scope > .wo-col-in") as HTMLElement;
    expect([...inner.children]).toEqual([note, margin(container)]);
    const stage = container.querySelector(".wo-stage") as HTMLElement;
    expect(stage).toHaveClass("columned");
    // The column stands right of the stream: it follows it in reading order.
    expect(stage.nextElementSibling).toBe(col);
    // The recap stands in the column alone, not in a margin of the stream.
    expect(container.querySelectorAll(".recap-note")).toHaveLength(1);
    const line = screen.getByRole("button", { name: /^Recap/ });
    fireEvent.click(line);
    const panel = screen.getByRole("region", { name: "Recap" });
    expect(panel).toHaveTextContent("Moved the effort setting.");
    fireEvent.keyDown(panel, { key: "Escape" });
    expect(screen.queryByRole("region", { name: "Recap" })).toBeNull();
    expect(line).toHaveFocus();
  });

  it("pins the recap's panel open while the sandbox is down", () => {
    render(<WorkOrder recap={{ text: "Gate green.", pinned: true }} />);
    const panel = screen.getByRole("region", { name: "Recap" });
    expect(panel).toHaveClass("inline");
    fireEvent.keyDown(panel, { key: "Escape" });
    fireEvent.mouseDown(document.body);
    expect(screen.getByRole("region", { name: "Recap" })).toBeInTheDocument();
  });

  it("holds the recap alone in the column without a course, the slip alone without a recap, no column without either", () => {
    const lead = ses({ id: "b", course: mergeCourse() });
    const { container, rerender } = render(
      <WorkOrder recap={{ text: "Gate green." }}>
        <p>stream</p>
      </WorkOrder>,
    );
    const col = () => container.querySelector(".wo-col > .wo-col-in");
    const stage = () => container.querySelector(".wo-stage");
    expect(screen.queryByRole("navigation")).toBeNull();
    const note = screen.getByRole("complementary", { name: "Recap" });
    expect([...(col()?.children ?? [])]).toEqual([note]);
    expect(stage()).toHaveClass("columned");
    expect(container.querySelector(".wo-top")).toHaveClass("bare");
    rerender(
      <WorkOrder {...of(lead)} recap={{}}>
        <p>stream</p>
      </WorkOrder>,
    );
    expect(screen.queryByRole("complementary")).toBeNull();
    expect([...(col()?.children ?? [])]).toEqual([margin(container)]);
    expect(stage()).toHaveClass("columned");
    rerender(
      <WorkOrder recap={{}}>
        <p>stream</p>
      </WorkOrder>,
    );
    expect(col()).toBeNull();
    expect(container.querySelector(".wo-top")).toBeNull();
    expect(stage()).not.toHaveClass("columned");
    expect(screen.queryByRole("complementary")).toBeNull();
    expect(screen.getByText("stream")).toBeInTheDocument();
  });

  // The recap's six lines where the column grants them. jsdom has no layout:
  // the two heights are set by hand (size), and the ResizeObserver is
  // stubbed and fired by hand, as Recap.test.tsx does.
  describe("the recap's six lines in the column", () => {
    let live: Set<() => void>;
    beforeEach(() => {
      live = new Set();
      vi.stubGlobal(
        "ResizeObserver",
        class {
          private readonly fire: () => void;
          constructor(cb: () => void) {
            this.fire = () => cb();
          }
          observe() {
            live.add(this.fire);
          }
          disconnect() {
            live.delete(this.fire);
          }
        },
      );
    });
    afterEach(() => {
      vi.unstubAllGlobals();
    });
    const resize = () =>
      act(() => {
        for (const fire of live) fire();
      });

    it("grants the six lines where the column has room for the slip's own height", () => {
      const lead = ses({ id: "b", course: mergeCourse(), status: "done" });
      const { container } = render(
        <WorkOrder {...of(lead)} recap={{ text: "Gate green." }} />,
      );
      const col = container.querySelector(".wo-col") as HTMLElement;
      // 192.5px of six lines, the 16px gap and the slip's own 200px: room
      // from 408.5px, so 409px grants them.
      size(container, 409, 200);
      resize();
      expect(col).toHaveClass("roomy");
      // One pixel less.
      size(container, 408, 200);
      resize();
      expect(col).not.toHaveClass("roomy");
    });

    it("counts the way's line in the six lines' foot", () => {
      const lead = ses({ id: "b", course: mergeCourse(), status: "done" });
      const way = {
        way: "adhoc" as const,
        line: "Ad hoc",
        text: "",
        ladder: { plan: false, check: false, review: false },
        roles: [],
      };
      const { container } = render(
        <WorkOrder {...of(lead)} recap={{ text: "Gate green.", way }} />,
      );
      const col = container.querySelector(".wo-col") as HTMLElement;
      // 192.5px and the way's 16px, the gap and the slip's 200px: 424.5px.
      size(container, 424, 200);
      resize();
      expect(col).not.toHaveClass("roomy");
      size(container, 425, 200);
      resize();
      expect(col).toHaveClass("roomy");
    });

    it("holds the six lines off a column shorter than the note's slip share", () => {
      const lead = ses({ id: "b", course: mergeCourse(), status: "done" });
      const { container } = render(
        <WorkOrder {...of(lead)} recap={{ text: "Gate green." }} />,
      );
      const col = container.querySelector(".wo-col") as HTMLElement;
      // A slip of 100px: the note's max-height still leaves the slip 160px
      // (workorder.css), so the six lines (192.5px) take the column's
      // 368.5px, not the 308.5px the slip's own content would ask for. 330px
      // stands between the two: the note would get its six lines and be
      // clipped below 192.5px.
      size(container, 330, 100);
      resize();
      expect(col).not.toHaveClass("roomy");
      // From 368.5px the lines stand beside the reserved share.
      size(container, 369, 100);
      resize();
      expect(col).toHaveClass("roomy");
    });

    it("takes the six lines back when the column shrinks or the slip grows, and grants them again", () => {
      const lead = ses({ id: "b", course: mergeCourse(), status: "done" });
      const { container } = render(
        <WorkOrder {...of(lead)} recap={{ text: "Gate green." }} />,
      );
      const col = container.querySelector(".wo-col") as HTMLElement;
      size(container, 409, 200);
      resize();
      expect(col).toHaveClass("roomy");
      // The column shrinks.
      size(container, 400, 200);
      resize();
      expect(col).not.toHaveClass("roomy");
      size(container, 409, 200);
      resize();
      expect(col).toHaveClass("roomy");
      // The slip's content grows past the room.
      size(container, 409, 226);
      resize();
      expect(col).not.toHaveClass("roomy");
      size(container, 409, 200);
      resize();
      expect(col).toHaveClass("roomy");
    });

    it("grants nothing while the column is hidden", () => {
      const lead = ses({ id: "b", course: mergeCourse(), status: "done" });
      const { container } = render(
        <WorkOrder {...of(lead)} recap={{ text: "Gate green." }} />,
      );
      const col = container.querySelector(".wo-col") as HTMLElement;
      size(container, 0, 0);
      resize();
      expect(col).not.toHaveClass("roomy");
    });

    it("holds the recap alone in the column with no slip to measure", () => {
      let view: ReturnType<typeof render> | undefined;
      expect(() => {
        view = render(<WorkOrder recap={{ text: "Gate green." }} />);
      }).not.toThrow();
      // CSS gives the alone note its six lines (:only-child): no slip, and
      // nothing to measure.
      expect(view?.container.querySelector(".wo-slip")).toBeNull();
      expect(view?.container.querySelector(".wo-col")).not.toHaveClass("roomy");
    });
  });

  it("renders as today without a ResizeObserver: no room is measured", () => {
    const lead = ses({ id: "b", course: mergeCourse(), status: "done" });
    const { container, rerender } = render(
      <WorkOrder {...of(lead)} recap={{ text: "Gate green." }} />,
    );
    // Room for six, but nothing measures it without the observer.
    size(container, 409, 200);
    rerender(<WorkOrder {...of(lead)} recap={{ text: "Gate green." }} />);
    expect(container.querySelector(".wo-col")).not.toHaveClass("roomy");
  });

  it("marks the step in view in the column's slip, not in the sheet's", async () => {
    const lead = ses({ id: "b", course: mergeCourse(), status: "done" });
    // jsdom has no layout: the scroller stands at its end, the last
    // marker's step is the one in view.
    const { container } = render(
      <WorkOrder {...of(lead)} recap={{}}>
        <div className="timeline">
          <div className="tl">
            <button type="button" className="mk" data-step="units" />
            <button type="button" className="mk" data-step="code_review" />
          </div>
        </div>
      </WorkOrder>,
    );
    const nav = margin(container);
    await waitFor(() => expect(rowOf(nav, /^Code review/)).toHaveClass("spy"));
    expect(nav.querySelectorAll(".spy")).toHaveLength(1);

    fireEvent.click(
      screen.getByRole("button", { name: "Work order: Shipping, Merge" }),
    );
    const sheet = container.querySelector(".wo-sheet") as HTMLElement;
    expect(rowOf(sheet, /^Code review/)).toBeInTheDocument();
    expect(sheet.querySelector(".spy")).toBeNull();
  });

  it("marks of a step listed twice only the row of this page's stream", async () => {
    // A build that plans itself beside its spec's planning: two plan
    // check rows, the spec's first.
    const lead = ses({
      id: "b",
      status: "done",
      course: {
        steps: [
          step("spec", "done", {
            spec: { sessionId: "spec", title: "Target", version: 3 },
          }),
          step("plan_check", "done", { at: today }),
          step("units", "running"),
        ],
      },
    });
    const spec = ses({
      id: "spec",
      kind: "spec",
      builtBy: "b",
      course: {
        steps: [
          step("plan", "done", { version: 3 }),
          step("plan_check", "done", { at: today }),
        ],
      },
    });
    const { order, slip } = of(lead, [lead, spec]);
    const checks = () =>
      [...margin(document.body).querySelectorAll(".wo-row")].filter((r) =>
        /^Plan check/.test(r.textContent ?? ""),
      );
    for (const page of ["b", "spec"]) {
      const view = render(
        <WorkOrder
          order={order}
          slip={slip}
          recap={{}}
          inStream={(r) => (r.from ?? "b") === page}
        >
          <div className="timeline">
            <div className="tl">
              <button type="button" className="mk" data-step="plan_check" />
            </div>
          </div>
        </WorkOrder>,
      );
      expect(checks()).toHaveLength(2);
      const own = page === "spec" ? 0 : 1;
      await waitFor(() => expect(checks()[own]).toHaveClass("spy"));
      expect(checks()[1 - own]).not.toHaveClass("spy");
      view.unmount();
    }
  });
});
