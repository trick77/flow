import {
  act,
  fireEvent,
  render,
  screen,
  waitFor,
  within,
} from "@testing-library/react";

import * as api from "../api";
import type {
  AgentCatalog,
  Course,
  CourseStep,
  SessionSummary,
} from "../api/types.gen";
import type { TypedEvent } from "../contract/events.gen";
import { SessionView } from "../shell/SessionView";
import { FakeEventSource } from "../test/fakeEventSource";
import { mk } from "../test/flowEvents";
import { json, routeFetch } from "../test/routeFetch";
import { checkView, planCounts } from "./model";

vi.mock("../api", { spy: true });

const AT = "2026-12-12T14:00:00Z";
const step = (
  id: CourseStep["id"],
  state: CourseStep["state"],
  more: Partial<CourseStep> = {},
): CourseStep => ({ id, state, round: 1, ...more });

const waiting = (version: number): Course => ({
  steps: [
    step("plan", "running", { version }),
    step("plan_check", "done", { at: AT, read: version, count: 1 }),
  ],
  spans: [{ step: "plan", seq: 2, at: AT }],
});

const catalog = {
  providers: [
    {
      provider: "claude",
      available: true,
      models: [
        { id: "claude-opus", label: "Opus 5.5", spec: true },
        { id: "ds", label: "DeepSeek" },
        { id: "mimo", label: "MiMo" },
      ],
    },
  ],
  modes: ["plan", "auto"],
} as unknown as AgentCatalog;

// Its own id per test: the stream's state outlives a test's mount.
let n = 0;
const spec = (more: Partial<SessionSummary> = {}): SessionSummary =>
  ({
    id: `spec-view${++n}`,
    projectId: "p1",
    title: "Usage limits",
    provider: "claude",
    model: "claude-opus",
    mode: "plan",
    modeCap: "plan",
    kind: "spec",
    status: "plan",
    unseen: false,
    repos: ["loom"],
    branch: "flow/limits",
    backgroundTasks: 0,
    lastActivityAt: AT,
    createdAt: AT,
    course: waiting(1),
    ...more,
  }) as SessionSummary;

const PLAN =
  "# Limits\n\n## Unit 1: store\n\nKeep a count.\n\n## Unit 2: page\n\nShow it.\n\n## Acceptance criteria\n\n- AC-1: Counts.\n- AC-2: Shows.";

const opened: TypedEvent[] = [
  mk(
    "message.user",
    { messageId: "m1", text: "Plan the limits", origin: "user" },
    { seq: 1, ts: AT },
  ),
  mk("turn.started", { messageId: "m1" }, { seq: 2, turn: "t1", ts: AT }),
];
const proposed = (seq: number, id: string, plan: string) =>
  mk("plan.proposed", { requestId: id, plan }, { seq, turn: "t1", ts: AT });
const answered = (seq: number, id: string, feedback: string) =>
  mk(
    "plan.resolved",
    { requestId: id, decision: "rejected", feedback },
    { seq, turn: "t1", ts: AT },
  );

type Props = Partial<Parameters<typeof SessionView>[0]>;

function mount(
  s: SessionSummary,
  log: readonly TypedEvent[],
  more: Props = {},
) {
  const page = (now: SessionSummary, props: Props) => (
    <SessionView
      session={now}
      sandbox={{ state: "warm" }}
      EventSource={FakeEventSource}
      catalog={catalog}
      {...props}
    />
  );
  const view = render(page(s, more));
  const es = FakeEventSource.forUrl(`/api/sessions/${s.id}/events`)[0];
  const feed = (...events: TypedEvent[]) =>
    act(() => events.forEach((e) => es.emit("flow", e)));
  act(() => {
    es.open();
    log.forEach((e) => es.emit("flow", e));
    es.caughtUp();
  });
  return {
    ...view,
    feed,
    now: (next: Partial<SessionSummary>, props: Props = more) =>
      view.rerender(page({ ...s, ...next }, props)),
  };
}

const side = (name: RegExp | string) => screen.queryByRole("radio", { name });
const doc = () =>
  document.querySelector<HTMLElement>(".spec-doc") ?? document.body;

describe("the spec view", () => {
  beforeEach(() => {
    FakeEventSource.reset();
    vi.stubGlobal(
      "fetch",
      vi.fn(() =>
        Promise.resolve(
          new Response(JSON.stringify({ code: "not_found" }), { status: 404 }),
        ),
      ),
    );
    vi.mocked(api.listPreviews).mockResolvedValue({ items: [] });
  });
  afterEach(() => {
    vi.unstubAllGlobals();
    vi.mocked(api.listPreviews).mockReset();
    vi.mocked(api.sendMessage).mockReset();
    vi.mocked(api.replyPlan).mockReset();
  });

  it("is the conversation alone before the first plan", async () => {
    mount(spec({ status: "working", course: undefined }), opened);
    expect(await screen.findByText("Plan the limits")).toBeVisible();
    expect(side("Conversation")).toBeNull();
    expect(document.querySelector(".hdr .spec-mark")).not.toBeNull();
  });

  it("opens on the plan that waits, with its answer beside it", async () => {
    vi.mocked(api.replyPlan).mockResolvedValue(undefined);
    const s = spec();
    mount(s, [...opened, proposed(3, "p1", PLAN)]);
    await waitFor(() => expect(side("Spec")).toBeChecked());
    expect(
      within(doc()).getByRole("heading", { name: "Limits" }),
    ).toBeVisible();
    expect(screen.getByText(/^Version 1, /)).toHaveTextContent("Opus 5.5");
    expect(screen.getByText("flow/limits")).toBeVisible();
    expect(document.querySelector(".hdr .spec-mark")).toBeNull();
    expect(screen.getByText("Plan the limits")).not.toBeVisible();
    fireEvent.click(screen.getByRole("button", { name: "Approve" }));
    expect(api.replyPlan).toHaveBeenCalledWith(s.id, "p1", {
      decision: "approved",
    });
    expect(side("Spec")).toBeChecked();
  });

  it("is answered above the composer where the page is one column, the objections with it", async () => {
    vi.stubGlobal("matchMedia", (query: string) => ({
      matches: query === "(max-width: 1079px)",
      addEventListener: () => {},
      removeEventListener: () => {},
    }));
    vi.mocked(api.replyPlan).mockResolvedValue(undefined);
    const course: Course = {
      ...waiting(1),
      objections: [{ claim: "No limit is named" }],
    };
    const s = spec({ course });
    mount(s, [...opened, proposed(3, "p1", PLAN)]);
    await waitFor(() => expect(side("Spec")).toBeChecked());
    const bar = await screen.findByRole("region", { name: "Next" });
    expect(document.querySelector(".factory-dock")).toContainElement(bar);
    expect(document.querySelectorAll(".factory-next-slot")).toHaveLength(1);
    const claim = within(bar).getByText("No limit is named");
    expect(claim).not.toBeVisible();
    fireEvent.click(within(bar).getByRole("button", { name: "1 objection" }));
    expect(claim).toBeVisible();
    fireEvent.click(
      await within(bar).findByRole("button", { name: "Approve" }),
    );
    expect(api.replyPlan).toHaveBeenCalledWith(s.id, "p1", {
      decision: "approved",
    });
    // In the conversation the ask stands in the thread.
    fireEvent.click(side("Conversation")!);
    expect(screen.queryByRole("region", { name: "Next" })).toBeNull();
  });

  it("stays in the conversation when a plan comes, and says on the switch that it waits", async () => {
    const s = spec({ status: "working", course: undefined });
    const { feed, now } = mount(s, opened);
    await screen.findByText("Plan the limits");
    feed(proposed(3, "p1", PLAN));
    now({ status: "plan", course: waiting(1) });
    await waitFor(() => expect(side("Spec waiting on you")).not.toBeNull());
    expect(side("Conversation")).toBeChecked();
    const card = within(screen.getByTestId("plan:p1"));
    expect(card.getByText("Plan v1")).toBeVisible();
    expect(card.getByText("2 units and 2 acceptance criteria")).toBeVisible();
    fireEvent.click(card.getByRole("button", { name: "Open spec" }));
    expect(side("Spec")).toBeChecked();
  });

  it("goes to the conversation on a message from the composer", async () => {
    vi.mocked(api.sendMessage).mockResolvedValue({
      messageId: "m2",
      queued: false,
    });
    mount(
      spec({
        status: "idle",
        specApprovedAt: AT,
        course: {
          steps: [step("plan", "done", { at: AT, version: 1 })],
        },
      }),
      [
        ...opened,
        proposed(3, "p1", PLAN),
        mk(
          "plan.resolved",
          { requestId: "p1", decision: "approved" },
          { seq: 4, turn: "t1", ts: AT },
        ),
        mk(
          "turn.ended",
          { outcome: "completed", durationMs: 1 },
          { seq: 5, turn: "t1", ts: AT },
        ),
      ],
    );
    await waitFor(() => expect(side("Spec")).toBeChecked());
    expect(screen.getByRole("button", { name: "Start build" })).toBeVisible();
    const box = screen.getByRole("textbox");
    fireEvent.change(box, { target: { value: "One more thing" } });
    fireEvent.submit(box.closest("form")!);
    await waitFor(() => expect(side("Conversation")).toBeChecked());
    expect(screen.getByText("One more thing")).toBeVisible();
  });

  it("marks what the newest version changed, the older one a short card", async () => {
    mount(spec({ course: waiting(2) }), [
      ...opened,
      proposed(3, "p1", PLAN),
      answered(4, "p1", "Name the store."),
      proposed(5, "p2", PLAN.replace("Keep a count.", "Keep it in sqlite.")),
    ]);
    expect(await screen.findByText("Changed since version 1")).toBeVisible();
    const marks = [...doc().querySelectorAll(".chg")];
    expect(marks.map((m) => m.textContent)).toEqual(["Keep it in sqlite."]);
    fireEvent.click(side("Conversation")!);
    const old = within(screen.getByTestId("plan:p1"));
    expect(old.getByText("Plan v1")).toBeVisible();
    expect(old.getByText("Changes asked")).toBeVisible();
    expect(old.getByText("Name the store.")).toBeVisible();
    expect(old.queryByRole("button", { name: "Open spec" })).toBeNull();
    expect(screen.getByText("Plan v2")).toBeVisible();
  });

  it("compares a revision's first plan with the approved one it starts from", async () => {
    mount(
      spec({ revisionOf: "b1", course: waiting(4) }),
      [
        mk(
          "message.user",
          {
            messageId: "m1",
            text: "Change the store",
            origin: "user",
            spec: {
              sessionId: "old",
              title: "Usage limits",
              version: 3,
              plan: PLAN,
              revision: "base",
            },
          },
          { seq: 1, ts: AT },
        ),
        proposed(3, "p1", PLAN.replace("Show it.", "Show it twice.")),
      ],
      { links: { buildId: "b1", superseded: false } },
    );
    expect(await screen.findByText("Changed since version 3")).toBeVisible();
    expect(screen.getByText("Goes to the build once approved")).toBeVisible();
  });

  it("leads to the conversation for a question it has no card for", async () => {
    const { feed, now } = mount(
      spec({
        status: "idle",
        specApprovedAt: AT,
        course: { steps: [step("plan", "done", { at: AT, version: 1 })] },
      }),
      [...opened, proposed(3, "p1", PLAN)],
    );
    await waitFor(() => expect(side("Spec")).toBeChecked());
    feed(
      mk(
        "question.asked",
        {
          requestId: "q1",
          questions: [
            { id: "a", text: "Which store?", multiSelect: false, options: [] },
          ],
        },
        { seq: 6, turn: "t1", ts: AT },
      ),
    );
    now({ status: "question" });
    await waitFor(() =>
      expect(side("Conversation waiting on you")).not.toBeNull(),
    );
    fireEvent.click(
      screen.getByRole("button", { name: "Open the conversation" }),
    );
    expect(side("Conversation")).toBeChecked();
  });
});

describe("a long spec session", () => {
  it("opens on the plan its log's end does not hold", async () => {
    FakeEventSource.reset();
    vi.mocked(api.listPreviews).mockResolvedValue({ items: [] });
    const s = spec({ status: "idle", lastSeq: 5001 });
    routeFetch({
      [`GET /api/sessions/${s.id}/log`]: json(200, {
        events: [
          mk("turn.started", {}, { seq: 5000, turn: "t9", ts: AT }),
          mk(
            "assistant.text",
            { blockId: "b1", text: "The last answer" },
            { seq: 5001, turn: "t9", ts: AT },
          ),
        ],
        lastSeq: 5001,
      }),
    });
    render(
      <SessionView
        session={s}
        sandbox={{ state: "warm" }}
        EventSource={FakeEventSource}
        catalog={catalog}
      />,
    );
    expect(await screen.findByText("The last answer")).toBeVisible();
    expect(side("Spec")).toBeNull();
    const es = FakeEventSource.forUrl(`/api/sessions/${s.id}/events`)[0];
    act(() => {
      es.open();
      [...opened, proposed(3, "p1", PLAN)].forEach((e) => es.emit("flow", e));
      es.caughtUp();
    });
    await waitFor(() => expect(side("Spec")).toBeChecked());
    vi.unstubAllGlobals();
    vi.mocked(api.listPreviews).mockReset();
  });
});

describe("the Next card", () => {
  const log = [...opened, proposed(3, "p1", PLAN)];
  beforeEach(() => {
    FakeEventSource.reset();
    vi.stubGlobal(
      "fetch",
      vi.fn(() => Promise.resolve(new Response("{}", { status: 404 }))),
    );
    vi.mocked(api.listPreviews).mockResolvedValue({ items: [] });
  });
  afterEach(() => {
    vi.unstubAllGlobals();
    vi.mocked(api.listPreviews).mockReset();
  });

  it("says a stopped or failed session goes on with a reply", async () => {
    const stopped = [
      ...log,
      answered(4, "p1", "Name the store."),
      mk(
        "turn.ended",
        { outcome: "interrupted", durationMs: 1 },
        { seq: 5, turn: "t1", ts: AT },
      ),
    ];
    const { now } = mount(spec({ status: "idle" }), stopped);
    expect(await screen.findByText(/reply to go on/)).toBeVisible();
    expect(screen.queryByText("Nothing for you to do")).toBeNull();
    now({ status: "failed" });
    expect(screen.getByText(/reply to go on/)).toBeVisible();
  });

  it("is framed only while there is something to do, Approve its first button", async () => {
    vi.stubGlobal("matchMedia", () => ({
      matches: false,
      addEventListener: () => {},
      removeEventListener: () => {},
    }));
    const { now } = mount(spec(), log);
    await screen.findByRole("button", { name: "Approve" });
    const card = document.querySelector<HTMLElement>(".card-do.card-you")!;
    expect(within(card).getAllByRole("button")[0]).toHaveTextContent("Approve");
    now({ status: "working", course: { steps: [step("plan", "running")] } });
    act(() =>
      FakeEventSource.instances[0].emit(
        "flow",
        answered(4, "p1", "Name the store."),
      ),
    );
    expect(await screen.findByText("Nothing for you to do")).toBeVisible();
    expect(document.querySelector(".card-do")).toBeNull();
  });

  it("names a question beside the check that can run again", async () => {
    const stale = waiting(2);
    stale.steps[1] = step("plan_check", "stale", { at: AT, read: 1, count: 1 });
    mount(spec({ status: "question", course: stale }), log);
    await waitFor(() => expect(side("Spec")).not.toBeNull());
    fireEvent.click(side(/^Spec/)!);
    expect(
      await screen.findByRole("button", { name: "Check again" }),
    ).toBeVisible();
    expect(
      screen.getByRole("button", { name: "Open the conversation" }),
    ).toBeVisible();
  });
});

describe("planCounts", () => {
  it("counts unit headings and each criterion once", () => {
    expect(planCounts(PLAN)).toEqual({ units: 2, criteria: 2 });
    expect(planCounts("- **AC-1** a\n- AC-1 again\n\nSee AC-2")).toEqual({
      units: 0,
      criteria: 1,
    });
  });
});

describe("checkView", () => {
  const reviewer = (id: string, more: Partial<SessionSummary> = {}) =>
    ({
      id,
      parentId: "s",
      reviewRole: "plan-reviewer",
      provider: "claude",
      model: id,
      status: "done",
      createdAt: AT,
      ...more,
    }) as SessionSummary;
  const checked = (
    state: CourseStep["state"],
    more: Partial<Course>,
    count = 1,
  ): Course => ({
    steps: [step("plan_check", state, { count, read: 1 })],
    ...more,
  });
  const claims = (c: Course, sessions: SessionSummary[]) =>
    checkView(c, "s", sessions)?.readers.map((r) => [
      r.id,
      r.reading ? "reading" : r.answer?.count,
      r.answer?.objections.map((o) => o.claim),
    ]);

  it("gives each reviewer its own objections of its newest pass", () => {
    const c = checked(
      "done",
      {
        answers: [
          { session: "ds", pass: 1, count: 1 },
          { session: "mimo", pass: 1, count: 2 },
          { session: "ds", pass: 2, count: 0 },
        ],
        objections: [
          { claim: "a", pass: 1 },
          { claim: "b", pass: 1 },
          { claim: "c", pass: 1 },
        ],
      },
      2,
    );
    expect(claims(c, [reviewer("ds"), reviewer("mimo")])).toEqual([
      ["ds", 0, []],
      ["mimo", 2, ["b", "c"]],
    ]);
  });

  it("gives nobody objections whose counts do not add up", () => {
    const c = checked("done", {
      answers: [{ session: "ds", pass: 1, count: 3 }],
      objections: [{ claim: "a", pass: 1 }],
    });
    expect(claims(c, [reviewer("ds")])).toEqual([["ds", 3, []]]);
    expect(checkView(c, "s", [reviewer("ds")])?.unnamed).toEqual([
      { claim: "a", pass: 1 },
    ]);
  });

  it("says who still reads, and who gave no answer", () => {
    const list = [reviewer("ds", { status: "working" }), reviewer("mimo")];
    expect(claims(checked("running", {}), list)).toEqual([
      ["ds", "reading", undefined],
      ["mimo", undefined, undefined],
    ]);
    expect(checkView(checked("pending", {}), "s", list)).toBeUndefined();
  });

  it("keeps the objections of a reviewer that is no session, and a stale check's version", () => {
    const c = checked("stale", { objections: [{ claim: "a", pass: 1 }] });
    expect(checkView(c, "s", [])).toEqual({
      readers: [],
      unnamed: [{ claim: "a", pass: 1 }],
      read: 1,
      stale: true,
      unread: false,
    });
  });
});
