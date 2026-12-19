import {
  act,
  cleanup,
  fireEvent,
  render,
  renderHook,
  screen,
  waitFor,
  within,
} from "@testing-library/react";

import * as api from "../api";
import type { Course, CourseStep, SessionSummary } from "../api/types.gen";
import type { TypedEvent } from "../contract/events.gen";
import { resources } from "../i18n/resources";
import { Notifications, resetNotices } from "../notify";
import { PreviewProvider } from "../preview";
import { FakeEventSource } from "../test/fakeEventSource";
import { mk } from "../test/flowEvents";
import { foldEvents, type Folded } from "../timeline/fold";
import { RevealContext } from "../timeline/reveal";
import { OpenSession } from "../timeline/SessionLink";
import { specLinks } from "./specs";
import { emptyStream, reduceStream } from "../timeline/state";
import type { SendOutcome } from "../composer/Composer";
import {
  clearSends,
  forgetSends,
  keepFailed,
  SessionView,
  shownTimeline,
  takeFailed,
  trackSend,
  useSends,
  type Echo,
  type Sends,
} from "./SessionView";

vi.mock("../api", { spy: true });

const shellEn = resources.en.shell;

function fold(events: TypedEvent[]): Folded {
  return foldEvents(
    events.reduce(
      (s, event) => reduceStream(s, { type: "event", event }),
      emptyStream,
    ),
  );
}

// An older turn: the owner's message, the end.
const older: TypedEvent[] = [
  mk(
    "message.user",
    { messageId: "m1", text: "First", origin: "user" },
    { seq: 1, ts: "2026-12-05T10:00:00Z" },
  ),
  mk("turn.started", { messageId: "m1" }, { seq: 2, turn: "t1" }),
  mk(
    "turn.ended",
    { outcome: "completed", durationMs: 4000 },
    { seq: 3, turn: "t1" },
  ),
  mk("session.status", { status: "done" }, { seq: 4 }),
];

const sentAt = "2026-12-05T10:05:00.000Z";
const turnAt = "2026-12-05T10:05:02Z";
const second: Echo = { messageId: "m2", text: "Second", ts: sentAt };
const open = (...list: Echo[]): Sends => ({
  list,
  last: list[list.length - 1],
});

const view = (events: TypedEvent[], sends: Sends) =>
  shownTimeline(fold(events), { down: false, short: "abc", sends });

const userKeys = (f: Folded) =>
  f.items.filter((i) => i.type === "user").map((i) => i.key);

const delivered = (seq: number) =>
  mk(
    "message.user",
    { messageId: "m2", text: "Second", origin: "user" },
    { seq, ts: turnAt },
  );

describe("shownTimeline", () => {
  it("shows a send at once at the end, working", () => {
    const { folded, working } = view(older, open(second));
    expect(userKeys(folded)).toEqual(["msg:m1:1", "echo:m2"]);
    expect(working).toBe(true);
    expect(folded.turnStartedAt).toBe(sentAt);
  });

  it("becomes one bubble, the row bridged until its turn takes over", () => {
    const sends: Sends = { list: [], last: second };
    const events = [...older, delivered(8)];
    const at = view(events, sends);
    expect(userKeys(at.folded)).toEqual(["msg:m1:1", "msg:m2:8"]);
    expect(at.working).toBe(true);
    const running = [
      ...events,
      mk("turn.started", { messageId: "m2" }, { seq: 9, turn: "t2" }),
      mk("session.status", { status: "working" }, { seq: 10 }),
      mk(
        "tool.started",
        { toolId: "x2", name: "Read", kind: "read", path: "b.go" },
        { seq: 11, turn: "t2", ts: turnAt },
      ),
    ];
    const shown = view(running, sends);
    expect(shown.working).toBe(false);
    expect(shown.folded.items).toEqual(fold(running).items);
  });
});

describe("sends across views", () => {
  afterEach(() => {
    clearSends();
    vi.useRealTimers();
  });

  // A POST the test ends.
  function post() {
    let end: (o: SendOutcome) => void = () => {};
    const p = new Promise<SendOutcome>((res) => (end = res));
    return { p, end };
  }
  const mount = (id = "s1") => renderHook(() => useSends(id, fold(older)));

  it("keeps a send whose POST is open across an unmount", () => {
    const first = mount();
    act(() => void trackSend("s1", second, post().p, false));
    expect(first.result.current).toEqual(open(second));
    first.unmount();
    expect(mount().result.current).toEqual(open(second));
  });

  it("keeps a failure while away for the next composer", async () => {
    const p = post();
    trackSend("s1", second, p.p, false);
    await act(async () => {
      p.end({ ok: false, error: "session_archived", returned: false });
      await p.p;
    });
    const back = mount();
    expect(back.result.current).toEqual({
      list: [{ ...second, failed: "session_archived" }],
    });
    act(() => takeFailed("s1", "m2"));
    expect(back.result.current).toEqual({ list: [] });
  });

  it("keeps a lost command with all it was, until a composer takes it", () => {
    keepFailed("s1", {
      messageId: "m3",
      text: "ls -la",
      error: "session_archived",
      shell: true,
    });
    const back = mount();
    expect(back.result.current.list).toEqual([
      {
        messageId: "m3",
        text: "ls -la",
        ts: expect.any(String),
        failed: "session_archived",
        shell: true,
      },
    ]);
    act(() => takeFailed("s1", "m3"));
    expect(back.result.current).toEqual({ list: [] });
  });

  it("forgets the session's sends and its timer on its archive", async () => {
    vi.useFakeTimers();
    const p = post();
    trackSend("s1", second, p.p, false);
    await act(async () => {
      p.end({ ok: true });
      await p.p;
    });
    forgetSends("s1");
    expect(mount().result.current).toEqual({ list: [] });
    expect(vi.getTimerCount()).toBe(0);
  });
});

describe("SessionView", () => {
  const session = {
    id: "s1",
    projectId: "p1",
    title: "Fix flaky test",
    provider: "claude",
    model: "claude-opus",
    mode: "auto",
    status: "idle",
    unseen: false,
    repos: ["loom"],
    branch: "flow/fix",
    lastActivityAt: "2026-11-27T08:00:00Z",
    createdAt: "2026-11-27T08:00:00Z",
  } as SessionSummary;
  const notFound = () =>
    Promise.resolve(
      new Response(JSON.stringify({ code: "not_found" }), { status: 404 }),
    );
  const reads = () => vi.mocked(fetch).mock.calls.map((c) => String(c[0]));

  beforeEach(() => {
    FakeEventSource.reset();
    vi.stubGlobal("fetch", vi.fn(notFound));
    vi.mocked(api.listPreviews).mockResolvedValue({ items: [] });
  });

  afterEach(() => {
    vi.unstubAllGlobals();
    vi.mocked(api.listPreviews).mockReset();
  });

  it("says a refused rename only while the view still stands", async () => {
    const tryRename = async () => {
      let refuse: (e: Error) => void = () => undefined;
      vi.mocked(api.updateSession).mockReturnValueOnce(
        new Promise((_, reject) => (refuse = reject)),
      );
      fireEvent.click(screen.getByRole("button", { name: session.title }));
      const field = screen.getByLabelText(shellEn.renameLabel);
      fireEvent.change(field, { target: { value: "New title" } });
      fireEvent.keyDown(field, { key: "Enter" });
      return (e: Error) => act(async () => refuse(e));
    };
    render(<Notifications />);
    const first = render(
      <SessionView
        session={session}
        sandbox={{ state: "warm" }}
        EventSource={FakeEventSource}
      />,
    );
    const refuseFirst = await tryRename();
    await refuseFirst(new Error("x"));
    expect(
      await screen.findByText(/^The session was not renamed/),
    ).toBeVisible();
    act(() => resetNotices());
    const refuseGone = await tryRename();
    first.unmount();
    await refuseGone(new Error("x"));
    expect(screen.queryByText(/^The session was not renamed/)).toBeNull();
  });

  it("says in the bar that a child has ended", () => {
    const child = {
      ...session,
      id: "kid",
      title: "Kid",
      parentId: "s1",
      endedAt: "2026-11-26T09:00:00Z",
    } as SessionSummary;
    render(
      <SessionView
        session={child}
        main={session}
        projectName="app"
        sandbox={{ state: "warm" }}
        EventSource={FakeEventSource}
      />,
    );
    expect(
      screen.getByText(
        "This session has ended. Started by another session. Talk to that session.",
      ),
    ).toBeInTheDocument();
  });

  it.each([
    ["question", true],
    ["done", false],
  ] as const)(
    "a question whose turn ended is answered while the status is %s",
    async (status, answers) => {
      render(
        <SessionView
          session={{ ...session, status } as SessionSummary}
          sandbox={{ state: "warm" }}
          EventSource={FakeEventSource}
        />,
      );
      const es = FakeEventSource.forUrl("/api/sessions/s1/events")[0];
      act(() => {
        es.open();
        for (const e of [
          mk(
            "message.user",
            { messageId: "m1", text: "Build it", origin: "user" },
            { seq: 1, turn: "t1" },
          ),
          mk("turn.started", { messageId: "m1" }, { seq: 2, turn: "t1" }),
          mk(
            "question.asked",
            {
              requestId: "q1",
              questions: [
                {
                  id: "q0",
                  text: "Which one?",
                  multiSelect: false,
                  options: [{ id: "o1", label: "One" }],
                },
              ],
            },
            { seq: 3, turn: "t1" },
          ),
          mk(
            "turn.ended",
            { outcome: "completed", durationMs: 1000 },
            { seq: 4, turn: "t1" },
          ),
        ])
          es.emit("flow", e);
      });
      // The question outlives its turn: the composer answers it while the
      // status waits on the owner, and sends a message once it does not (a log
      // whose expiry was never written).
      await screen.findAllByRole("radio");
      const box = screen.queryByPlaceholderText(
        resources.en.composer.answerPlaceholder,
      );
      const decline = screen.queryByRole("button", {
        name: resources.en.timeline.declineQuestion,
      });
      if (answers) {
        expect(box).toBeInTheDocument();
        expect(decline).toBeInTheDocument();
      } else {
        expect(box).toBeNull();
        expect(decline).toBeNull();
      }
    },
  );

  it.each([
    ["live", undefined, true],
    ["ended", "2026-11-26T09:00:00Z", false],
  ])(
    "a %s child whose log leaves its turn open",
    async (id, endedAt, working) => {
      const onStatus = vi.fn();
      const child = {
        ...session,
        id,
        title: "Kid",
        parentId: "s1",
        status: "done",
        endedAt,
      } as SessionSummary;
      const { container } = render(
        <SessionView
          session={child}
          main={session}
          projectName="app"
          sandbox={{ state: "warm" }}
          EventSource={FakeEventSource}
          onStatus={onStatus}
        />,
      );
      const es = FakeEventSource.forUrl(`/api/sessions/${id}/events`)[0];
      act(() => {
        es.open();
        es.emit(
          "flow",
          mk(
            "message.user",
            { messageId: "m1", text: "Build it", origin: "user" },
            { seq: 1 },
          ),
        );
        es.emit(
          "flow",
          mk("turn.started", { messageId: "m1" }, { seq: 2, turn: "t1" }),
        );
        es.emit(
          "flow",
          mk("session.status", { status: "working" }, { seq: 3 }),
        );
        es.caughtUp();
      });
      await screen.findByText("Build it");
      expect(container.querySelector(".working") !== null).toBe(working);
      expect(onStatus.mock.calls.length > 0).toBe(working);
    },
  );

  it("shows a child's log only, and reads nothing but its stream", async () => {
    const openSession = vi.fn();
    const child = {
      ...session,
      id: "kid",
      title: "Kid",
      parentId: "s1",
    } as SessionSummary;
    render(
      <OpenSession.Provider value={openSession}>
        <SessionView
          session={child}
          main={session}
          projectName="app"
          sandbox={{ state: "warm" }}
          EventSource={FakeEventSource}
        />
      </OpenSession.Provider>,
    );
    const es = FakeEventSource.forUrl("/api/sessions/kid/events")[0];
    act(() => {
      es.open();
      es.emit(
        "flow",
        mk("assistant.text", { blockId: "b", text: "Hi" }, { seq: 1 }),
      );
      es.caughtUp();
    });
    expect(await screen.findByText("Hi")).toBeInTheDocument();
    expect(screen.queryByRole("textbox")).toBeNull();
    fireEvent.click(screen.getByRole("button", { name: "Fix flaky test" }));
    expect(openSession).toHaveBeenCalledWith("s1");
    // Its main session steers no course: no slip, the chip and the bar.
    expect(screen.queryByRole("navigation", { name: "Work order" })).toBeNull();
    expect(screen.getByText("read-only")).toBeInTheDocument();
    expect(
      screen.getByText("Started by another session. Talk to that session."),
    ).toBeInTheDocument();
    fireEvent.click(
      screen.getByRole("button", { name: "Open Fix flaky test" }),
    );
    expect(openSession).toHaveBeenCalledTimes(2);
    expect(reads()).toEqual(["/api/sessions/kid"]);
    expect(api.listPreviews).not.toHaveBeenCalled();
  });

  describe("an orchestrator's course", () => {
    const pending = (id: CourseStep["id"]): CourseStep => ({
      id,
      state: "pending",
      round: 1,
    });
    const steps = [pending("plan"), pending("units"), pending("merge")];
    // Its own id per test: the stream's state outlives a test's mount.
    const lead = (course: Course, id = "lead") =>
      ({
        ...session,
        id,
        role: "orchestrator",
        status: "working",
        course,
      }) as SessionSummary;
    const run = (s: SessionSummary, tool = true, more: TypedEvent[] = []) => {
      const { container } = render(
        <SessionView
          session={s}
          sandbox={{ state: "warm" }}
          EventSource={FakeEventSource}
        />,
      );
      const es = FakeEventSource.forUrl(`/api/sessions/${s.id}/events`)[0];
      act(() => {
        es.open();
        es.emit(
          "flow",
          mk(
            "message.user",
            { messageId: "m1", text: "Build it", origin: "user" },
            { seq: 1, ts: "2026-12-12T08:00:00Z" },
          ),
        );
        es.emit(
          "flow",
          mk("turn.started", { messageId: "m1" }, { seq: 2, turn: "t1" }),
        );
        if (tool)
          es.emit(
            "flow",
            mk(
              "tool.started",
              { toolId: "x1", name: "Read", kind: "read", path: "a/b.go" },
              { seq: 3, turn: "t1" },
            ),
          );
        for (const e of more) es.emit("flow", e);
        es.caughtUp();
      });
      return container;
    };

    it("lays the course out in the stream: its marker, the result after the talk, the strip", async () => {
      const units: Course = {
        steps: [
          { id: "plan", state: "done", round: 1 },
          { id: "units", state: "running", round: 1 },
          pending("merge"),
        ],
        spans: [{ step: "units", seq: 1, at: "2026-12-12T08:00:00Z" }],
        units: [
          {
            id: "u1",
            step: "units",
            title: "ZH: Zurich",
            state: "running",
            at: "2026-12-12T08:00:00Z",
          },
        ],
      };
      const container = run(lead(units, "result"), true, [
        mk("course.updated", units as never, { seq: 4 }),
      ]);
      const table = await screen.findByRole("table");
      expect(within(table).getByText("Zurich")).toBeInTheDocument();
      const marker = container.querySelector(".tl .mk") as HTMLElement;
      const ask = screen.getByText("Build it");
      expect(marker.compareDocumentPosition(ask)).toBe(
        Node.DOCUMENT_POSITION_FOLLOWING,
      );
      expect(ask.compareDocumentPosition(table)).toBe(
        Node.DOCUMENT_POSITION_FOLLOWING,
      );
      // The slip in the column: a row with a pass opens its marker, one
      // still to come is no button.
      const slip = container.querySelector(".wo-col-in > nav") as HTMLElement;
      expect(slip).toHaveAccessibleName("Work order");
      expect(
        [...slip.querySelectorAll(".wo-row .wo-nm")].map((e) => e.textContent),
      ).toEqual(["Plan", "Units0/1", "Merge"]);
      expect(within(slip).queryByRole("button", { name: /^Merge/ })).toBeNull();
      fireEvent.click(within(slip).getByRole("button", { name: /^Units/ }));
      expect(marker).toHaveAttribute("aria-expanded", "true");
    });

    it("says in the composer's bar that the agents work, with no status box", async () => {
      const container = run(lead({ steps }, "bar-working"));
      await screen.findByText("Build it");
      const bar = container.querySelector(".comp-bar") as HTMLElement;
      expect(within(bar).getByText("working")).toHaveClass("who", "who-work");
      expect(
        screen.queryByRole("region", { name: "Course status" }),
      ).not.toBeInTheDocument();
      expect(container.querySelector(".sb")).toBeNull();
    });

    it("puts the merge's wait line last and says the course waits on the owner", async () => {
      const gated: Course = {
        steps: [
          { id: "units", state: "done", round: 1 },
          { id: "gate", state: "done", round: 1 },
          pending("merge"),
        ],
        spans: [
          {
            step: "units",
            seq: 1,
            at: "2026-12-12T08:00:00Z",
            end: "2026-12-12T08:30:00Z",
          },
        ],
        pull: { number: 20 },
      };
      const s = { ...lead(gated, "bar-you"), status: "idle" } as SessionSummary;
      const { container } = render(
        <SessionView
          session={s}
          sandbox={{ state: "warm" }}
          EventSource={FakeEventSource}
        />,
      );
      const es = FakeEventSource.forUrl("/api/sessions/bar-you/events")[0];
      act(() => {
        es.open();
        es.emit(
          "flow",
          mk(
            "message.user",
            { messageId: "m1", text: "Build it", origin: "user" },
            { seq: 1, ts: "2026-12-12T08:00:00Z" },
          ),
        );
        es.emit(
          "flow",
          mk("turn.started", { messageId: "m1" }, { seq: 2, turn: "t1" }),
        );
        es.emit(
          "flow",
          mk(
            "turn.ended",
            { outcome: "completed", durationMs: 1000 },
            { seq: 3, turn: "t1" },
          ),
        );
        es.emit("flow", mk("session.status", { status: "idle" }, { seq: 4 }));
        es.caughtUp();
      });
      const merge = await screen.findByRole("button", { name: "Merge #20" });
      expect(screen.getByText("Build it").compareDocumentPosition(merge)).toBe(
        Node.DOCUMENT_POSITION_FOLLOWING,
      );
      const bar = container.querySelector(".comp-bar") as HTMLElement;
      expect(within(bar).getByText("waiting on: you")).toHaveClass(
        "who",
        "who-you",
      );
    });
  });

  describe("the work order on every page of it", () => {
    const at = "2026-12-15T07:31:00Z";
    const step = (
      id: CourseStep["id"],
      state: CourseStep["state"],
      more: Partial<CourseStep> = {},
    ): CourseStep => ({ id, state, round: 1, ...more });
    const specCourse: Course = {
      steps: [
        step("plan", "done", { at, version: 3 }),
        step("plan_check", "done", { at }),
      ],
      spans: [
        { step: "plan", seq: 1, at },
        { step: "plan_check", seq: 2, at },
      ],
    };
    const buildCourse: Course = {
      steps: [
        step("spec", "done", {
          at,
          spec: { sessionId: "wo-spec", title: "Target", version: 3 },
        }),
        step("units", "running", { at }),
        step("merge", "pending"),
      ],
      spans: [{ step: "units", seq: 1, at }],
      units: [
        {
          id: "wo-u1",
          step: "units",
          state: "done",
          title: "U1: Field",
          at,
        },
        {
          id: "wo-u2",
          step: "units",
          state: "running",
          session: true,
          title: "U2: Deploy step reads the target",
          at,
        },
      ],
    };
    const spec = {
      ...session,
      id: "wo-spec",
      title: "Target spec",
      kind: "spec",
      specApprovedAt: at,
      builtBy: "wo-build",
      course: specCourse,
    } as SessionSummary;
    const build = {
      ...session,
      id: "wo-build",
      title: "Target",
      kind: "build",
      role: "orchestrator",
      specId: "wo-spec",
      status: "working",
      course: buildCourse,
    } as SessionSummary;
    const unitKid = {
      ...session,
      id: "wo-u2",
      title: "Deploy step reads the target",
      parentId: "wo-build",
      status: "working",
      recap: "The step reads the target now.",
      recapAt: at,
    } as SessionSummary;
    const sessions = [spec, build, unitKid];

    const live = (id: string) => {
      const es = FakeEventSource.forUrl(`/api/sessions/${id}/events`)[0];
      act(() => {
        es.open();
        es.emit(
          "flow",
          mk("assistant.text", { blockId: "b", text: "On it" }, { seq: 1 }),
        );
        es.caughtUp();
      });
    };
    const child = (
      kid: SessionSummary,
      main: SessionSummary,
      list: readonly SessionSummary[],
      openSession = vi.fn(),
    ) => {
      const { container } = render(
        <OpenSession.Provider value={openSession}>
          <SessionView
            session={kid}
            main={main}
            sessions={list}
            sandbox={{ state: "warm" }}
            EventSource={FakeEventSource}
          />
        </OpenSession.Provider>,
      );
      live(kid.id);
      return container;
    };
    const slipOfPage = (c: HTMLElement) =>
      c.querySelector(".wo-col-in > nav") as HTMLElement;
    const rowNames = (slip: HTMLElement) =>
      [...slip.querySelectorAll(".wo-row .wo-nm")].map((e) => e.textContent);
    // The order's rows by name, a count beside: the spec's planning, the
    // build's own steps.
    const ROWS = ["Planv3", "Plan check", "Units1/2", "Merge"];

    it("shows a unit session the build's slip marked at its unit, its own recap and the bar to the build", async () => {
      const openSession = vi.fn();
      const container = child(unitKid, build, sessions, openSession);
      await screen.findByText("On it");
      const slip = slipOfPage(container);
      expect(rowNames(slip)).toEqual(ROWS);
      expect(within(slip).getByText("this session: U2")).toBeInTheDocument();
      expect(screen.getByText("read-only")).toHaveClass("spec-mark");
      expect(
        screen.getAllByText("The step reads the target now.").length,
      ).toBeGreaterThan(0);
      expect(screen.queryByRole("textbox")).toBeNull();
      expect(
        screen.getByText("Started by the build. Talk to the build session."),
      ).toBeInTheDocument();
      fireEvent.click(screen.getByRole("button", { name: "Open the build" }));
      expect(openSession).toHaveBeenLastCalledWith("wo-build");
      // A row goes where its step happened: the plan to the spec, Merge
      // (still to come) nowhere, the child's own row nowhere else.
      fireEvent.click(within(slip).getByRole("button", { name: /^Plan ?v3/ }));
      expect(openSession).toHaveBeenLastCalledWith("wo-spec");
      expect(within(slip).queryByRole("button", { name: /^Units/ })).toBeNull();
      expect(within(slip).queryByRole("button", { name: /^Merge/ })).toBeNull();
    });

    it("draws the slip on a child as on its lead's page, but for the mark", async () => {
      const kid = child(unitKid, build, sessions);
      await screen.findByText("On it");
      const onChild = slipOfPage(kid).cloneNode(true) as HTMLElement;
      cleanup();
      const { container } = render(
        <SessionView
          session={build}
          sessions={sessions}
          started={[unitKid]}
          sandbox={{ state: "warm" }}
          EventSource={FakeEventSource}
        />,
      );
      live("wo-build");
      await screen.findByText("On it");
      const onLead = slipOfPage(container);
      for (const e of onChild.querySelectorAll(".wo-f.me")) e.remove();
      for (const e of onChild.querySelectorAll(".here"))
        e.classList.remove("here");
      const stamps = (n: HTMLElement) =>
        [...n.querySelectorAll(".wo-row")].map(
          (r) => `${r.className}|${r.textContent}`,
        );
      expect(stamps(onChild)).toEqual(stamps(onLead));
    });

    it("leads a plan check of an unbuilt spec to the spec", async () => {
      const own = {
        ...spec,
        id: "wo-spec2",
        builtBy: undefined,
      } as SessionSummary;
      const check = {
        ...session,
        id: "wo-check",
        title: "Plan check",
        parentId: "wo-spec2",
        reviewRole: "plan-reviewer",
      } as SessionSummary;
      const openSession = vi.fn();
      const container = child(check, own, [own, check], openSession);
      await screen.findByText("On it");
      expect(
        within(slipOfPage(container)).getByText("this session"),
      ).toBeInTheDocument();
      expect(
        screen.getByText("Started by the spec. Talk to the spec session."),
      ).toBeInTheDocument();
      // No recap of its own: no recap anywhere on the page.
      expect(screen.queryByText("Recap")).toBeNull();
      fireEvent.click(screen.getByRole("button", { name: "Open the spec" }));
      expect(openSession).toHaveBeenCalledWith("wo-spec2");
    });

    it("shows a child the course does not place the slip, unmarked", async () => {
      const stray = {
        ...session,
        id: "wo-stray",
        title: "Helper",
        parentId: "wo-build",
      } as SessionSummary;
      const container = child(stray, build, [...sessions, stray]);
      await screen.findByText("On it");
      const slip = slipOfPage(container);
      expect(rowNames(slip)).toContain("Units1/2");
      expect(slip.querySelector(".wo-f.me, .wo-hm")).toBeNull();
      expect(
        screen.getByText("Started by the build. Talk to the build session."),
      ).toBeInTheDocument();
    });

    it("shows a built spec the build's slip, Planning marked, and where its plan went", async () => {
      const openSession = vi.fn();
      const { container } = render(
        <OpenSession.Provider value={openSession}>
          <SessionView
            session={spec}
            sessions={sessions}
            links={specLinks(spec, sessions)}
            sandbox={{ state: "warm" }}
            EventSource={FakeEventSource}
          />
        </OpenSession.Provider>,
      );
      live("wo-spec");
      await screen.findByText("On it");
      const slip = slipOfPage(container);
      expect(rowNames(slip)).toEqual(ROWS);
      const planning = within(slip).getByRole("region", { name: "Planning" });
      expect(within(planning).getByText("this session")).toBeInTheDocument();
      expect(
        within(slip).getByText("Built in Target · claude-opus"),
      ).toHaveClass("wo-foot");
      fireEvent.click(within(slip).getByRole("button", { name: /^Units/ }));
      expect(openSession).toHaveBeenCalledWith("wo-build");
      expect(screen.getByText(shellEn.frozenBuilt)).toBeInTheDocument();
    });

    describe("a spec built simply: the build only ships", () => {
      const simple = {
        ...session,
        id: "wo-simple",
        title: "Simple",
        kind: "build",
        specId: "wo-sspec",
        course: {
          ship: true,
          steps: [
            step("gate", "done", { at }),
            step("merge", "pending"),
            step("release", "pending"),
          ],
        },
      } as SessionSummary;
      const own = {
        ...spec,
        id: "wo-sspec",
        builtBy: "wo-simple",
      } as SessionSummary;

      it("keeps its own slip, says where its plan went, and stays frozen", async () => {
        const list = [own, simple];
        const { container } = render(
          <SessionView
            session={own}
            sessions={list}
            links={specLinks(own, list)}
            sandbox={{ state: "warm" }}
            EventSource={FakeEventSource}
          />,
        );
        live("wo-sspec");
        await screen.findByText("On it");
        const slip = slipOfPage(container);
        expect(rowNames(slip)).toEqual(["Planv3", "Plan check"]);
        expect(
          within(slip).getByText("Built in Simple · claude-opus"),
        ).toHaveClass("wo-foot");
        expect(screen.getByText(shellEn.frozenBuilt)).toBeInTheDocument();
      });

      it("waits on nobody where its course last stood: no wait line, no you, nothing runs", async () => {
        const stood: Course[] = [
          // The owner's look at the mock, never given.
          {
            steps: [
              step("mock", "done", { at }),
              step("mock_review", "running", { at }),
              step("plan", "done", { at, version: 1 }),
              step("plan_check", "pending"),
            ],
          },
          // A plan check that read an older plan (its further pass).
          {
            steps: [
              step("plan", "running", { version: 2 }),
              step("plan_check", "stale", { at, read: 1 }),
            ],
          },
        ];
        for (const course of stood) {
          const frozen = { ...own, course } as SessionSummary;
          const list = [frozen, simple];
          const { container } = render(
            <SessionView
              session={frozen}
              sessions={list}
              links={specLinks(frozen, list)}
              sandbox={{ state: "warm" }}
              EventSource={FakeEventSource}
            />,
          );
          live("wo-sspec");
          await screen.findByText("On it");
          expect(screen.getByText(shellEn.frozenBuilt)).toBeInTheDocument();
          expect(container.querySelector(".wl")).toBeNull();
          const slip = slipOfPage(container);
          expect(slip.querySelector(".s-you, .s-running")).toBeNull();
          expect(slip.querySelector(".current, .at")).toBeNull();
          cleanup();
          FakeEventSource.reset();
        }
      });

      it("leads its plan check to the build to talk to, on the spec's slip", async () => {
        const check = {
          ...session,
          id: "wo-scheck",
          title: "Plan check",
          parentId: "wo-sspec",
          reviewRole: "plan-reviewer",
        } as SessionSummary;
        const openSession = vi.fn();
        const container = child(check, own, [own, simple, check], openSession);
        await screen.findByText("On it");
        const slip = slipOfPage(container);
        expect(rowNames(slip)).toEqual(["Planv3", "Plan check"]);
        expect(within(slip).getByText("this session")).toBeInTheDocument();
        expect(screen.getByText(shellEn.childSpecBuilt)).toBeInTheDocument();
        fireEvent.click(screen.getByRole("button", { name: "Open the build" }));
        expect(openSession).toHaveBeenLastCalledWith("wo-simple");
      });
    });

    describe("a Spec row naming a session", () => {
      const course: Course = {
        steps: [
          step("spec", "done", {
            at,
            spec: { sessionId: "wo-named", title: "Target", version: 3 },
          }),
          step("units", "pending"),
        ],
        spans: [{ step: "spec", seq: 1, at }],
      };
      // Its own id per test: the stream's state outlives a test's mount.
      const leadPage = (id: string, more: readonly SessionSummary[]) => {
        const lead = { ...build, id, course } as SessionSummary;
        const openSession = vi.fn();
        const { container } = render(
          <OpenSession.Provider value={openSession}>
            <SessionView
              session={lead}
              sessions={[lead, ...more]}
              sandbox={{ state: "warm" }}
              EventSource={FakeEventSource}
            />
          </OpenSession.Provider>,
        );
        const es = FakeEventSource.forUrl(`/api/sessions/${id}/events`)[0];
        act(() => {
          es.open();
          es.emit("flow", mk("course.updated", course as never, { seq: 1 }));
          es.caughtUp();
        });
        return { container, openSession, lead };
      };

      it("opens its marker here when that session is not listed", async () => {
        const { container, openSession } = leadPage("wo-unlisted", []);
        const marker = await waitFor(() => {
          const m = container.querySelector(".tl .mk");
          expect(m).not.toBeNull();
          return m as HTMLElement;
        });
        fireEvent.click(
          within(slipOfPage(container)).getByRole("button", { name: /^Spec/ }),
        );
        expect(marker).toHaveAttribute("aria-expanded", "true");
        expect(openSession).not.toHaveBeenCalled();
      });

      it("opens that session when listed", async () => {
        // Listed without a course: no planning replaces the Spec row.
        const named = {
          ...session,
          id: "wo-named",
          title: "Named spec",
          kind: "spec",
        } as SessionSummary;
        const { container, openSession } = leadPage("wo-listed", [named]);
        const slip = slipOfPage(container);
        fireEvent.click(
          await within(slip).findByRole("button", { name: /^Spec/ }),
        );
        expect(openSession).toHaveBeenCalledWith("wo-named");
      });

      it("is no button on a child's page when that session is not listed", async () => {
        const lead = { ...build, id: "wo-unlisted-lead", course };
        const kid = {
          ...session,
          id: "wo-unlisted-kid",
          title: "Helper",
          parentId: "wo-unlisted-lead",
        } as SessionSummary;
        const container = child(kid, lead, [lead, kid]);
        await screen.findByText("On it");
        const slip = slipOfPage(container);
        expect(rowNames(slip)).toContain("Specv3");
        expect(
          within(slip).queryByRole("button", { name: /^Spec/ }),
        ).toBeNull();
      });

      it("keeps a step next on the owner's word no button on a child's page", async () => {
        const lead = {
          ...build,
          id: "wo-go-lead",
          status: "working",
          course: {
            steps: [
              step("units", "done", { at }),
              step("gate", "done", { at }),
              step("merge", "pending"),
            ],
            deployable: true,
            go: { through: "deploy" },
          },
        } as SessionSummary;
        const kid = {
          ...session,
          id: "wo-go-kid",
          title: "Helper",
          parentId: "wo-go-lead",
        } as SessionSummary;
        const container = child(kid, lead, [lead, kid], vi.fn());
        await screen.findByText("On it");
        const slip = slipOfPage(container);
        expect(rowNames(slip)).toEqual(["Units", "Gate", "Merge", "Deploy"]);
        expect(within(slip).getAllByText("next")).toHaveLength(2);
        expect(
          within(slip).queryByRole("button", { name: /^(Merge|Deploy)/ }),
        ).toBeNull();
        expect(
          within(slip).getByRole("button", { name: /^Units/ }),
        ).toBeEnabled();
      });
    });

    it("says under an open revision's slip where its plan goes", async () => {
      const revision = {
        ...session,
        id: "wo-rev",
        title: "Target v4",
        kind: "spec",
        revisionOf: "wo-build",
        status: "plan",
        course: specCourse,
      } as SessionSummary;
      const list = [...sessions, revision];
      const { container } = render(
        <SessionView
          session={revision}
          sessions={list}
          links={specLinks(revision, list)}
          sandbox={{ state: "warm" }}
          EventSource={FakeEventSource}
        />,
      );
      live("wo-rev");
      await screen.findByText("On it");
      expect(
        within(slipOfPage(container)).getByText(
          "Will be sent to the build session when approved",
        ),
      ).toHaveClass("wo-foot");
    });

    it("marks the unit the sidebar shows in the build, until the ask ends", async () => {
      const shown = (ask?: { toolId: string; n: number }) => (
        <RevealContext.Provider value={ask}>
          <SessionView
            session={build}
            sessions={sessions}
            started={[unitKid]}
            sandbox={{ state: "warm" }}
            EventSource={FakeEventSource}
          />
        </RevealContext.Provider>
      );
      const { container, rerender } = render(shown({ toolId: "wo-u1", n: 1 }));
      live("wo-build");
      await screen.findByText("On it");
      const slip = slipOfPage(container);
      expect(within(slip).getByText("shown: U1 · Field")).toBeInTheDocument();
      rerender(shown(undefined));
      expect(within(slipOfPage(container)).queryByText(/^shown/)).toBeNull();
    });
  });

  it("reads the diff of a build forked from its spec in the spec session's worktrees", async () => {
    const build = {
      ...session,
      id: "build-works-in",
      worksIn: "s-spec",
    } as SessionSummary;
    const body = (v: unknown) =>
      Promise.resolve(new Response(JSON.stringify(v)));
    vi.stubGlobal(
      "fetch",
      vi.fn((url: string) => {
        if (url === "/api/sessions/s-spec")
          return body({
            summary: session,
            dir: "/w",
            worktrees: [
              {
                repoId: "r1",
                repo: "dev/scener",
                branch: "b",
                path: "/w/scener",
                baseRef: "origin/master",
              },
            ],
            lastSeq: 0,
          });
        if (url === "/api/sessions/s-spec/repos/r1/diff")
          return body({
            repo: "dev/scener",
            baseRef: "origin/master",
            baseSha: "a",
            files: [],
          });
        return notFound();
      }),
    );
    render(
      <SessionView
        session={build}
        sandbox={{ state: "warm" }}
        EventSource={FakeEventSource}
      />,
    );
    fireEvent.click(screen.getByRole("button", { name: shellEn.togglePanel }));
    expect(
      await screen.findByText("No changes against origin/master yet."),
    ).toBeInTheDocument();
    expect(reads()).not.toContain("/api/sessions/build-works-in/repos/r1/diff");
  });

  it("shows the lead's worktrees in a child working in them", async () => {
    const child = {
      ...session,
      id: "kid-works-in",
      title: "Kid",
      parentId: "s1",
      worksIn: "s1",
      status: "done",
    } as SessionSummary;
    const body = (v: unknown) =>
      Promise.resolve(new Response(JSON.stringify(v)));
    vi.stubGlobal(
      "fetch",
      vi.fn((url: string) => {
        if (url === "/api/sessions/s1")
          return body({
            summary: session,
            dir: "/w",
            worktrees: [
              {
                repoId: "r1",
                repo: "dev/scener",
                branch: "b",
                path: "/w/scener",
                baseRef: "origin/master",
              },
            ],
            lastSeq: 0,
          });
        if (url === "/api/sessions/s1/repos/r1/diff")
          return body({
            repo: "dev/scener",
            baseRef: "origin/master",
            baseSha: "a",
            files: [],
          });
        return notFound();
      }),
    );
    render(
      <SessionView
        session={child}
        main={session}
        sandbox={{ state: "warm" }}
        EventSource={FakeEventSource}
      />,
    );
    fireEvent.click(screen.getByRole("button", { name: shellEn.togglePanel }));
    expect(
      await screen.findByText("No changes against origin/master yet."),
    ).toBeInTheDocument();
    expect(reads()).toContain("/api/sessions/s1/repos/r1/diff");
    expect(
      reads().some((u) => u.startsWith("/api/sessions/kid-works-in")),
    ).toBe(false);
  });

  it("opens a changed page in a child working in its lead's worktrees by the child's ports", async () => {
    const child = {
      ...session,
      id: "kid-works-in",
      title: "Kid",
      parentId: "s1",
      worksIn: "s1",
      status: "done",
    } as SessionSummary;
    const body = (v: unknown) =>
      Promise.resolve(new Response(JSON.stringify(v)));
    vi.stubGlobal(
      "fetch",
      vi.fn((url: string) => {
        if (url === "/api/sessions/s1")
          return body({
            summary: session,
            dir: "/w",
            worktrees: [
              {
                repoId: "r1",
                repo: "dev/scener",
                branch: "b",
                path: "/w/.sessions/s/scener",
                baseRef: "origin/master",
              },
            ],
            lastSeq: 0,
          });
        if (url === "/api/sessions/s1/repos/r1/diff")
          return body({
            repo: "dev/scener",
            baseRef: "origin/master",
            baseSha: "a",
            files: [
              {
                path: "web/index.html",
                change: "added",
                added: 3,
                removed: 0,
                hunks: [],
              },
            ],
          });
        if (url.startsWith("/api/sessions/kid-works-in/previews"))
          return body({ items: [] });
        return notFound();
      }),
    );
    render(
      <PreviewProvider sessionId="kid-works-in" enabled>
        <SessionView
          session={child}
          main={session}
          sandbox={{ state: "warm" }}
          EventSource={FakeEventSource}
        />
      </PreviewProvider>,
    );
    fireEvent.click(screen.getByRole("button", { name: shellEn.togglePanel }));
    expect(
      await screen.findByRole("button", {
        name: resources.en.panel.openPage,
      }),
    ).toBeInTheDocument();
  });
});
