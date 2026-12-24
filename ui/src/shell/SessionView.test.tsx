import { readFileSync } from "node:fs";
import { join } from "node:path";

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
import type {
  AgentCatalog,
  Course,
  DeployTargets,
  CourseStep,
  SessionSummary,
  SessionUsage,
} from "../api/types.gen";
import type { TypedEvent } from "../contract/events.gen";
import { resources } from "../i18n/resources";
import { Notifications, resetNotices } from "../notify";
import { deployTarget } from "../test/deploys";
import { FakeEventSource } from "../test/fakeEventSource";
import { mk } from "../test/flowEvents";
import { foldEvents, type Folded } from "../timeline/fold";
import { OpenSession } from "../timeline/SessionLink";
import { warmSession } from "../timeline/sessionStreams";
import { clearSessionStreamCache } from "../timeline/useSessionStream";
import { warmDetail } from "./diffPanel";
import { clearReads } from "./lastRead";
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
const factoryEn = resources.en.factory;

const usageOf = (more: Partial<SessionUsage> = {}): SessionUsage => ({
  sessionId: "s1",
  provider: "claude",
  totals: {
    turns: 0,
    unreportedTurns: 0,
    durationMs: 0,
    usage: {
      inputTokens: 0,
      outputTokens: 0,
      cacheReadTokens: 0,
      cacheWriteTokens: 0,
    },
  },
  models: [],
  helpers: { calls: 0, inputTokens: 0, outputTokens: 0 },
  started: [],
  linked: [],
  turns: [],
  ...more,
});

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
    vi.mocked(api.getSessionUsage).mockResolvedValue(usageOf());
  });

  afterEach(() => {
    vi.unstubAllGlobals();
    vi.mocked(api.listPreviews).mockReset();
    vi.mocked(api.getSessionUsage).mockReset();
    vi.mocked(api.sendMessage).mockReset();
    vi.mocked(api.replyPlan).mockReset();
    vi.mocked(api.overrideCourse).mockReset();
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

  it("opens a lone preview from the phone's More menu, several as a list", async () => {
    vi.stubGlobal("matchMedia", (q: string) => ({
      matches: q === "(max-width: 420px)",
      addEventListener() {},
      removeEventListener() {},
    }));
    const port = (n: number) => ({
      port: n,
      url: `https://preview-s1-${n}.example.com/`,
      listening: true,
      process: "node",
    });
    const tab = { opener: {}, location: { href: "" }, close: vi.fn() };
    const openTab = vi
      .spyOn(window, "open")
      .mockReturnValue(tab as unknown as Window);
    const ticket = vi.mocked(api.createPreviewTicket).mockResolvedValue({
      url: "https://t.example/5173",
      expiresAt: "2026-12-05T10:00:00Z",
    });
    const choosePreview = async (id: string) => {
      const { unmount } = render(
        <SessionView
          session={{ ...session, id }}
          sandbox={{ state: "warm" }}
          EventSource={FakeEventSource}
        />,
      );
      fireEvent.click(screen.getByRole("button", { name: shellEn.more }));
      fireEvent.click(await screen.findByRole("menuitem", { name: "Preview" }));
      return unmount;
    };
    vi.mocked(api.listPreviews).mockResolvedValue({ items: [port(5173)] });
    const unmount = await choosePreview("lone");
    expect(screen.queryByRole("menu")).toBeNull();
    expect(screen.getByRole("button", { name: shellEn.more })).toHaveFocus();
    await waitFor(() =>
      expect(tab.location.href).toBe("https://t.example/5173"),
    );
    expect(ticket).toHaveBeenCalledWith("lone", 5173, undefined);
    unmount();
    vi.mocked(api.listPreviews).mockResolvedValue({
      items: [port(5173), port(8081)],
    });
    await choosePreview("several");
    expect(screen.getAllByRole("menuitem")).toHaveLength(2);
    expect(openTab).toHaveBeenCalledTimes(1);
    openTab.mockRestore();
    ticket.mockReset();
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
    // Its main session steers no course: the chip and the bar.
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
    const at = "2026-12-12T08:00:00Z";
    const lead = (
      course: Course | undefined,
      id = "lead",
      more: Partial<SessionSummary> = {},
    ) =>
      ({
        ...session,
        id,
        role: "orchestrator",
        status: "working",
        ...(course !== undefined ? { course } : {}),
        ...more,
      }) as SessionSummary;
    const feed = (es: FakeEventSource, ...events: TypedEvent[]) =>
      act(() => {
        es.open();
        for (const e of events) es.emit("flow", e);
        es.caughtUp();
      });
    const usageWith = (turns: number, costUsd: number): SessionUsage =>
      usageOf({
        totals: {
          turns,
          unreportedTurns: 0,
          durationMs: 0,
          usage: {
            inputTokens: 0,
            outputTokens: 0,
            cacheReadTokens: 0,
            cacheWriteTokens: 0,
          },
          costUsd,
        },
      });
    const nextCard = () =>
      screen.getByText("Next").closest(".box-card") as HTMLElement;
    // Said twice and no more: the pill, and the row of the decision asked for.
    const waitsOnOwner = (decision: string) => {
      const row = screen.getByText(decision).closest("li") as HTMLElement;
      expect(within(row).getByText("Waiting on you")).toBeInTheDocument();
      expect(
        screen.getByText(/waiting on/i, { selector: ".label-pill" }),
      ).toBeInTheDocument();
      expect(screen.getAllByText(/waiting on/i)).toHaveLength(2);
    };
    const viewTab = (name: "Factory" | "Conversation") =>
      screen.getByRole("radio", { name });
    const word = () =>
      screen.getByRole("region", { name: "Latest from the orchestrator" });

    function open(
      s: SessionSummary,
      more: {
        sessions?: readonly SessionSummary[];
        started?: readonly SessionSummary[];
        catalog?: AgentCatalog;
      } = {},
    ) {
      const openSession = vi.fn();
      const { container } = render(
        <OpenSession.Provider value={openSession}>
          <SessionView
            session={s}
            sessions={more.sessions ?? [s]}
            started={more.started}
            projectName="flow"
            catalog={more.catalog}
            sandbox={{ state: "warm" }}
            EventSource={FakeEventSource}
          />
        </OpenSession.Provider>,
      );
      const es = FakeEventSource.forUrl(`/api/sessions/${s.id}/events`)[0];
      return { container, openSession, es };
    }

    it("opens an orchestrator as the factory view", async () => {
      open(lead({ steps }, "factory-open"));
      await screen.findByText("Run");
      expect(screen.getByText("Summary")).toBeInTheDocument();
      expect(screen.getByText("Next")).toBeInTheDocument();
      expect(viewTab("Factory")).toBeChecked();
      fireEvent.click(viewTab("Conversation"));
      expect(screen.getByRole("log")).toBeVisible();
      expect(screen.getByText("Run")).not.toBeVisible();
    });

    it("puts the focus in the composer when it shows and on the way to the conversation", async () => {
      const s = lead({ steps }, "factory-focus");
      const tree = (hidden: boolean) => (
        <SessionView
          session={s}
          sessions={[s]}
          projectName="flow"
          sandbox={{ state: "warm" }}
          EventSource={FakeEventSource}
          hidden={hidden}
        />
      );
      const { rerender } = render(tree(false));
      await screen.findByText("Run");
      const box = screen.getByLabelText(
        resources.en.composer.orchestratorPlaceholder,
      );
      feed(FakeEventSource.forUrl("/api/sessions/factory-focus/events")[0]);
      await waitFor(() => expect(box).toHaveFocus());
      // To the conversation: the composer. Back: the switch keeps it.
      viewTab("Conversation").focus();
      fireEvent.click(viewTab("Conversation"));
      expect(box).toHaveFocus();
      viewTab("Factory").focus();
      fireEvent.click(viewTab("Factory"));
      expect(viewTab("Factory")).toHaveFocus();
      // Under a page and back.
      rerender(tree(true));
      rerender(tree(false));
      expect(box).toHaveFocus();
    });

    it("asks for an answer once all is through and the last reply asks, not while its tasks run", async () => {
      const through = [{ id: "merge", state: "done", round: 1 } as const];
      const asks = (backgroundTasks: number) =>
        lead({ steps: through }, `asks-${backgroundTasks}`, {
          status: "done",
          asksOwner: true,
          backgroundTasks,
        });
      const { unmount } = render(
        <SessionView
          session={asks(1)}
          sessions={[asks(1)]}
          projectName="flow"
          sandbox={{ state: "warm" }}
          EventSource={FakeEventSource}
        />,
      );
      await screen.findByText("Run");
      expect(screen.queryByText("Answer the orchestrator")).toBeNull();
      unmount();
      open(asks(0));
      expect(await screen.findByText("Answer the orchestrator")).toBeVisible();
    });

    it("leaves the spec and the branch out of its header, a plain build keeps both", async () => {
      const more = {
        links: { superseded: false, currentId: "the-spec" },
      };
      const show = (s: SessionSummary) =>
        render(
          <SessionView
            session={s}
            {...more}
            sandbox={{ state: "warm" }}
            EventSource={FakeEventSource}
          />,
        );
      const branch = { branch: "flow/some-branch" };
      const factory = show(lead({ steps }, "factory-header", branch));
      await screen.findByText("Run");
      expect(factory.container.querySelector(".hdr .spec-mark")).toBeNull();
      expect(factory.container.querySelector(".hdr .branch-chip")).toBeNull();
      expect(factory.container.querySelector(".page-lead")).toHaveTextContent(
        "flow/some-branch",
      );
      factory.unmount();

      const build = show(
        lead(undefined, "plain-header", { ...branch, role: "standard" }),
      );
      expect(build.container.querySelector(".hdr .spec-mark")).not.toBeNull();
      expect(build.container.querySelector(".hdr .branch-chip")).not.toBeNull();
    });

    it("shows the orchestrator's work alone without a course yet", async () => {
      const { container } = open(lead(undefined, "factory-empty"));
      await screen.findByText("Run");
      const rows = container.querySelectorAll(".tline .tl-row");
      expect(rows).toHaveLength(1);
      expect(rows[0]).toHaveTextContent(/Orchestrating$/);
      expect(screen.getByText("Summary")).toBeInTheDocument();
      expect(screen.getByText("Next")).toBeInTheDocument();
    });

    it("keeps the composer's draft over a switch of the view", async () => {
      open(lead({ steps }, "factory-draft", { status: "idle" }));
      await screen.findByText("Run");
      const box = () =>
        screen.getByPlaceholderText(
          resources.en.composer.orchestratorPlaceholder,
        );
      fireEvent.change(box(), { target: { value: "half a thought" } });
      fireEvent.click(viewTab("Conversation"));
      expect(box()).toHaveValue("half a thought");
      fireEvent.click(viewTab("Factory"));
      expect(box()).toHaveValue("half a thought");
    });

    it("sends from the composer into the conversation, and shows the answer at the station", async () => {
      vi.mocked(api.sendMessage).mockResolvedValue({
        messageId: "m1",
        queued: false,
      });
      const { es } = open(lead({ steps }, "factory-send", { status: "idle" }));
      await screen.findByText("Run");
      const box = screen.getByPlaceholderText(
        resources.en.composer.orchestratorPlaceholder,
      );
      fireEvent.change(box, {
        target: { value: "keep the composer on the page" },
      });
      await act(async () => {
        fireEvent.submit(box.closest("form") as HTMLFormElement);
      });
      expect(api.sendMessage).toHaveBeenCalledWith(
        "factory-send",
        expect.objectContaining({ text: "keep the composer on the page" }),
      );
      expect(viewTab("Conversation")).toBeChecked();
      expect(
        within(screen.getByRole("log")).getByText(
          "keep the composer on the page",
        ),
      ).toBeVisible();
      fireEvent.click(viewTab("Factory"));
      await waitFor(() =>
        expect(
          within(word()).getByText(/keep the composer on the page/),
        ).toBeInTheDocument(),
      );
      const sent = vi.mocked(api.sendMessage).mock.calls[0][1]?.clientId ?? "";
      act(() => {
        es.emit(
          "flow",
          mk(
            "message.user",
            {
              messageId: sent,
              text: "keep the composer on the page",
              origin: "user",
            },
            { seq: 1, ts: at },
          ),
        );
        es.emit(
          "flow",
          mk(
            "assistant.text",
            { blockId: "b", text: "Noted: the composer stays docked." },
            { seq: 2, ts: at },
          ),
        );
      });
      await waitFor(() =>
        expect(
          within(word()).getByText("Noted: the composer stays docked."),
        ).toBeInTheDocument(),
      );
      // An answer takes the owner nowhere.
      expect(viewTab("Factory")).toBeChecked();
    });

    it("says where it stopped, not that it waits on the owner", async () => {
      const stopped: Course = {
        steps: [{ id: "gate", state: "running", round: 1, at }],
      };
      open(lead(stopped, "wait-once", { status: "idle" }));
      await screen.findByText(/Stopped at Gate/);
      expect(nextCard()).toHaveTextContent(/Stopped at Gate/);
      expect(screen.queryByText(/waiting on you/i)).toBeNull();
    });

    it("does not wait on the owner while a background push runs after the turn", async () => {
      const course: Course = {
        steps: [
          { id: "units", state: "done", round: 1, at },
          { id: "code_review", state: "pending", round: 1 },
          { id: "gate", state: "stale", round: 1 },
        ],
      };
      const more = { status: "done", backgroundTasks: 1 } as const;
      open(lead(course, "background-push", more));
      await screen.findByText("Run");
      expect(nextCard()).toHaveTextContent("Nothing for you to do");
      expect(screen.queryByText(/reply to go on/)).toBeNull();
      expect(screen.queryByText(/waiting on you/i)).toBeNull();
    });

    it("folds the roles out of the Cost card, not with the recap", async () => {
      open(lead({ steps }, "way-run", { recap: "Units merged.", recapAt: at }));
      await screen.findByText("Run");
      expect(screen.queryByRole("button", { name: /^Reviewed/ })).toBeNull();
      // The composer's composition is a name, nothing to click.
      expect(screen.queryByRole("button", { name: /^Model: / })).toBeNull();
      const roles = screen.getByText("Who does what").closest("details")!;
      expect(roles.open).toBe(false);
      expect(within(roles).getByText("Orchestrator")).not.toBeVisible();
      fireEvent.click(screen.getByText("Who does what"));
      expect(within(roles).getByText("Orchestrator")).toBeVisible();
    });

    it("shows the mock review wait in the Next card", async () => {
      const course: Course = {
        steps: [
          { id: "mock", state: "done", round: 1, at },
          { id: "mock_review", state: "running", round: 1, at },
        ],
      };
      const s = lead(course, "wait-mock", { status: "idle" });
      open(s);
      const button = await screen.findByRole("button", {
        name: resources.en.course.act.lookGood,
      });
      expect(nextCard()).toContainElement(button);
    });

    it("shows the plan wait with Show plan and one Approve, conversation closed", async () => {
      vi.mocked(api.replyPlan).mockResolvedValue(undefined);
      const course: Course = {
        steps: [
          { id: "plan", state: "running", round: 1, version: 1 },
          pending("plan_check"),
        ],
      };
      const s = lead(course, "wait-plan", { status: "plan" });
      const { es } = open(s);
      const plan = {
        requestId: "p1",
        plan: "# A careful plan\n\nDo the thing.",
      };
      feed(es, mk("plan.proposed", plan, { seq: 1, ts: at }));
      const card = nextCard();
      await within(card).findByText("Approve the plan");
      waitsOnOwner("Your approval");
      const show = within(card).getByText(factoryEn.showPlan);
      expect(show.closest("details")).not.toHaveAttribute("open");
      fireEvent.click(show);
      expect(show.closest("details")).toHaveAttribute("open");
      expect(
        within(
          card.querySelector("details.factory-plan") as HTMLElement,
        ).getByRole("heading", { name: "A careful plan" }),
      ).toBeInTheDocument();
      expect(
        screen.getAllByRole("button", {
          name: resources.en.course.act.approve,
        }),
      ).toHaveLength(1);
      expect(
        screen.getAllByRole("button", {
          name: resources.en.course.act.askChanges,
        }),
      ).toHaveLength(1);
      expect(viewTab("Factory")).toBeChecked();
      fireEvent.click(
        screen.getByRole("button", { name: resources.en.course.act.approve }),
      );
      await waitFor(() =>
        expect(api.replyPlan).toHaveBeenCalledWith(
          "wait-plan",
          "p1",
          expect.objectContaining({ decision: "approved" }),
        ),
      );
    });

    it("shows the spec it builds behind the plan button, a revision once sent", async () => {
      const { es } = open(lead({ steps }, "spec-plan", { status: "idle" }));
      const button = screen.getByRole("button", { name: "Toggle plan" });
      expect(button).toBeDisabled();
      const msg = (seq: number, plan: string, revision?: "approved") =>
        mk(
          "message.user",
          {
            messageId: `m${seq}`,
            text: "",
            origin: "user",
            spec: {
              sessionId: "the-spec",
              title: "Target",
              version: 1,
              plan,
              ...(revision && { revision }),
            },
          },
          { seq, ts: at },
        );
      feed(es, msg(1, "# First target"));
      await waitFor(() => expect(button).toBeEnabled());
      fireEvent.click(button);
      const panel = screen.getByRole("complementary", { name: "Plan" });
      expect(
        within(panel).getByRole("heading", { name: "First target" }),
      ).toBeInTheDocument();
      feed(es, msg(2, "# Second target", "approved"));
      expect(
        await within(panel).findByRole("heading", { name: "Second target" }),
      ).toBeInTheDocument();
    });

    it("shows the merge wait with How far and Go in the Next card", async () => {
      vi.mocked(api.sendMessage).mockResolvedValue({
        messageId: "m1",
        queued: false,
      });
      const course: Course = {
        steps: [
          { id: "units", state: "done", round: 1, at },
          { id: "gate", state: "done", round: 1, at },
          pending("merge"),
          pending("release"),
        ],
        deployable: true,
        pull: { number: 20 },
      };
      const s = lead(course, "wait-merge", {
        status: "done",
        openPulls: [{ repo: "o/loom", number: 20 }],
      });
      open(s);
      const card = await screen.findByText("Next").then(nextCard);
      expect(await within(card).findByText("Merge next")).toBeInTheDocument();
      waitsOnOwner("Your go");
      expect(
        await within(card).findByRole("radiogroup", {
          name: resources.en.course.go.how,
        }),
      ).toBeInTheDocument();
      const go = within(card).getByRole("button", {
        name: resources.en.course.go.go,
      });
      await act(async () => fireEvent.click(go));
      await waitFor(() =>
        expect(api.sendMessage).toHaveBeenCalledWith(
          "wait-merge",
          expect.objectContaining({
            go: expect.objectContaining({ through: "deploy" }),
          }),
        ),
      );
      // A button is no message written: the run stays in view.
      expect(viewTab("Factory")).toBeChecked();
    });

    it("deploys the session's release itself, in place of asking the agent", async () => {
      const course: Course = {
        steps: [
          { id: "units", state: "done", round: 1, at },
          { id: "merge", state: "done", round: 1, at },
          { id: "release", state: "done", round: 1, at },
        ],
        release: { at },
        deployable: true,
      };
      const list = vi.mocked(api.listDeployTargets);
      const own = { repo: "o/loom", releasedAt: at };
      list.mockResolvedValue({ targets: [deployTarget(own)], failed: [] });
      vi.mocked(api.startDeploy).mockResolvedValue({
        id: "r1",
        state: "queued",
        ended: false,
      });
      const s = lead(course, "deploy-own", { status: "idle" });
      open(s);
      const asks = { name: resources.en.course.act.deploy };
      const card = await screen.findByText("Next").then(nextCard);
      const go = await within(card).findByRole("button", {
        name: "Deploy 0.3.92",
      });
      expect(within(card).queryByRole("button", asks)).toBeNull();
      await act(async () => fireEvent.click(go));
      expect(api.startDeploy).toHaveBeenCalledWith(
        s.projectId,
        expect.objectContaining({ version: "v0.3.92" }),
      );
      expect(api.sendMessage).not.toHaveBeenCalled();
      expect(within(card).getByText("Deploying 0.3.92")).toBeInTheDocument();

      // Nothing is left to deploy: no offer either.
      cleanup();
      clearReads();
      list.mockClear();
      let answer = (_: DeployTargets) => {};
      list.mockReturnValue(new Promise((r) => (answer = r)));
      // Its deploy step still waits in the course: that hears nothing of the
      // owner's deploy.
      const listed: Course = {
        ...course,
        steps: [...course.steps, pending("deploy")],
      };
      open(lead(listed, "deploy-done", { status: "idle" }));
      expect(await screen.findByRole("button", asks)).toBeInTheDocument();
      await act(async () =>
        answer({
          targets: [
            deployTarget({ ...own, behind: false }, { version: "0.3.92" }),
          ],
          failed: [],
        }),
      );
      await waitFor(() =>
        expect(screen.queryByRole("button", asks)).toBeNull(),
      );
      expect(screen.queryByText(/waiting on you/i)).toBeNull();
      list.mockReset();
      vi.mocked(api.startDeploy).mockReset();
    });

    it("moves the course's ask from Next to the thread's end in the conversation", async () => {
      const course: Course = {
        steps: [
          { id: "mock", state: "done", round: 1, at },
          { id: "mock_review", state: "running", round: 1, at },
        ],
      };
      open(lead(course, "wait-talk", { status: "idle" }));
      const name = resources.en.course.act.lookGood;
      await screen.findByRole("button", { name });
      fireEvent.click(viewTab("Conversation"));
      expect(screen.getByRole("log")).toContainElement(
        screen.getByRole("button", { name }),
      );
    });

    it.each([
      [
        "release",
        [
          { id: "units", state: "done", round: 1, at },
          { id: "gate", state: "done", round: 1, at },
          { id: "merge", state: "done", round: 1, at },
          pending("release"),
        ] as CourseStep[],
        resources.en.course.go.go,
      ],
      [
        "deploy",
        [
          { id: "units", state: "done", round: 1, at },
          { id: "gate", state: "done", round: 1, at },
          { id: "merge", state: "done", round: 1, at },
          { id: "release", state: "done", round: 1, at },
          pending("deploy"),
        ] as CourseStep[],
        resources.en.course.act.deploy,
      ],
    ])(
      "shows the %s wait in the Next card",
      async (kind, courseSteps, action) => {
        const s = lead(
          { steps: courseSteps, deployable: true },
          `wait-${kind}`,
          { status: "idle" },
        );
        open(s);
        const button = await screen.findByRole("button", { name: action });
        expect(nextCard()).toContainElement(button);
      },
    );

    it("shows a refused merge in the Next card", async () => {
      const head = "4f2a9c1bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb";
      const course: Course = {
        head,
        steps: [
          { id: "units", state: "done", round: 1, count: 3 },
          { id: "code_review", state: "missing", round: 1 },
          { id: "gate", state: "done", round: 1, commit: head },
          { id: "merge", state: "refused", round: 1 },
        ],
      };
      const s = lead(course, "wait-refused", { status: "idle" });
      open(s);
      const card = await screen.findByText(/Merge refused: 1 check missing/);
      expect(nextCard()).toContainElement(card);
      expect(
        within(nextCard()).getByRole("button", {
          name: resources.en.course.askReview,
        }),
      ).toBeInTheDocument();
    });

    it("shows a child session's request in the Next card", async () => {
      const s = lead({ steps }, "wait-child");
      const kid = {
        ...session,
        id: "kid-request",
        title: "Kid",
        parentId: "wait-child",
        status: "approval",
      } as SessionSummary;
      open(s, { started: [kid] });
      const childStream = FakeEventSource.forUrl(
        "/api/sessions/kid-request/events",
      )[0];
      feed(
        childStream,
        mk("turn.started", { messageId: "m" }, { seq: 1, turn: "t" }),
        mk(
          "permission.requested",
          {
            requestId: "perm",
            tool: "Bash",
            kind: "command",
            command: "make check",
            mode: "auto",
            canAlwaysAllow: true,
          },
          { seq: 2, turn: "t" },
        ),
      );
      const group = await screen.findByRole("group", {
        name: "Kid waits for you",
      });
      expect(nextCard()).toContainElement(group);
      expect(
        within(group).getByRole("button", {
          name: resources.en.timeline.allowOnce,
        }),
      ).toBeInTheDocument();
    });

    it("asks for a permission at the station, the run in view", async () => {
      const { es } = open(
        lead({ steps }, "factory-approval", { status: "approval" }),
      );
      feed(
        es,
        mk("turn.started", { messageId: "m" }, { seq: 1, turn: "t", ts: at }),
        mk(
          "permission.requested",
          {
            requestId: "perm",
            tool: "Bash",
            kind: "command",
            command: "make check",
            mode: "auto",
            canAlwaysAllow: true,
          },
          { seq: 2, turn: "t", ts: at },
        ),
        mk("session.status", { status: "approval" }, { seq: 3, ts: at }),
      );
      const name = resources.en.timeline.allowOnce;
      const allow = await screen.findByRole("button", { name });
      expect(allow).toBeVisible();
      expect(word()).toContainElement(allow);
      expect(within(nextCard()).getByText(factoryEn.asks)).toBeInTheDocument();
      expect(viewTab("Factory")).toBeChecked();
      // One card, wherever it shows: no second one could answer again.
      fireEvent.click(viewTab("Conversation"));
      expect(screen.getByRole("log")).toContainElement(allow);
      expect(allow).toBeVisible();
    });

    it("keeps an answer half given over a switch of the view", async () => {
      const { es } = open(
        lead({ steps }, "factory-question", { status: "question" }),
      );
      feed(
        es,
        mk("turn.started", { messageId: "m" }, { seq: 1, turn: "t", ts: at }),
        mk(
          "question.asked",
          {
            requestId: "q1",
            questions: [
              {
                id: "x",
                text: "Which one?",
                multiSelect: false,
                options: [
                  { id: "1", label: "Alpha" },
                  { id: "2", label: "Beta" },
                ],
              },
            ],
          },
          { seq: 2, turn: "t", ts: at },
        ),
        mk("session.status", { status: "question" }, { seq: 3, ts: at }),
      );
      const beta = await screen.findByRole("radio", { name: /Beta/ });
      expect(word()).toContainElement(beta);
      fireEvent.click(beta);
      fireEvent.click(viewTab("Conversation"));
      expect(screen.getByRole("log")).toContainElement(beta);
      expect(screen.getByRole("radio", { name: /Beta/ })).toBeChecked();
      fireEvent.click(viewTab("Factory"));
      expect(word()).toContainElement(beta);
      expect(beta).toBeChecked();
    });

    it("offers the conversation when a request has no card at the station", async () => {
      open(lead({ steps }, "factory-no-card", { status: "question" }));
      await screen.findByText("Run");
      fireEvent.click(
        within(nextCard()).getByRole("button", {
          name: factoryEn.openConversation,
        }),
      );
      expect(viewTab("Conversation")).toBeChecked();
    });

    it("shows a plan no wait line decides at the station", async () => {
      const { es } = open(
        lead(undefined, "factory-plan-status", { status: "plan" }),
      );
      feed(
        es,
        mk(
          "plan.proposed",
          { requestId: "p1", plan: "# A careful plan" },
          { seq: 1, ts: at },
        ),
        mk("session.status", { status: "plan" }, { seq: 2, ts: at }),
      );
      const heading = await screen.findByRole("heading", {
        name: "A careful plan",
      });
      expect(word()).toContainElement(heading);
      expect(within(nextCard()).getByText(factoryEn.asks)).toBeInTheDocument();
    });

    it("re-reads usage after a turn end and shows the new total", async () => {
      vi.mocked(api.getSessionUsage)
        .mockReset()
        .mockResolvedValueOnce(usageWith(1, 1))
        .mockResolvedValue(usageWith(2, 2.5));
      const { es } = open(lead({ steps }, "factory-usage"));
      // The total alone: the card's other rows carry costs too.
      const total = () => document.querySelector(".cost-total");
      await waitFor(() => expect(total()).toHaveTextContent("$1.00"));
      expect(api.getSessionUsage).toHaveBeenCalledWith("factory-usage", {
        turns: true,
      });
      feed(
        es,
        mk(
          "message.user",
          { messageId: "m1", text: "Go", origin: "user" },
          { seq: 1, ts: at },
        ),
        mk("turn.started", { messageId: "m1" }, { seq: 2, turn: "t1", ts: at }),
      );
      act(() => {
        es.emit(
          "flow",
          mk(
            "turn.ended",
            { outcome: "completed", durationMs: 1000 },
            { seq: 3, turn: "t1", ts: "2026-12-12T09:30:00Z" },
          ),
        );
      });
      await waitFor(() => expect(total()).toHaveTextContent("$2.50"));
      expect(
        vi.mocked(api.getSessionUsage).mock.calls.length,
      ).toBeGreaterThanOrEqual(2);
    });

    it("takes the page's slow first read after the popover's own failed", async () => {
      let answer!: (u: SessionUsage) => void;
      vi.mocked(api.getSessionUsage)
        .mockReset()
        .mockReturnValueOnce(new Promise((resolve) => (answer = resolve)))
        .mockRejectedValueOnce(new Error("down"));
      open(lead({ steps }, "factory-slow-cost"));
      await waitFor(() => expect(api.getSessionUsage).toHaveBeenCalledTimes(1));
      fireEvent.click(screen.getByRole("button", { name: "Session cost" }));
      const popover = screen.getByRole("dialog", { name: "Session cost" });
      await within(popover).findByRole("alert");
      expect(api.getSessionUsage).toHaveBeenCalledTimes(2);
      await act(async () => answer(usageWith(1, 1)));
      expect(popover.querySelector(".usage-hero-n")).toHaveTextContent("$1.00");
    });

    it("shows one cost in the Cost card and the popover over it", async () => {
      vi.mocked(api.getSessionUsage)
        .mockReset()
        .mockResolvedValueOnce(usageWith(1, 1));
      open(lead({ steps }, "factory-one-cost"));
      const cardCost = () => document.querySelector(".cost-total");
      await waitFor(() => expect(cardCost()).toHaveTextContent("$1.00"));

      // Opening reads anew; until the answer both show the figure so far.
      let answer!: (u: SessionUsage) => void;
      vi.mocked(api.getSessionUsage).mockReturnValueOnce(
        new Promise((resolve) => (answer = resolve)),
      );
      const button = screen.getByRole("button", { name: "Session cost" });
      fireEvent.click(button);
      const hero = () =>
        screen
          .getByRole("dialog", { name: "Session cost" })
          .querySelector(".usage-hero-n")!;
      expect(hero()).toHaveTextContent("$1.00");
      expect(api.getSessionUsage).toHaveBeenCalledTimes(2);
      await act(async () => answer(usageWith(2, 2.5)));
      expect(hero()).toHaveTextContent("$2.50");
      expect(cardCost()).toHaveTextContent("$2.50");

      // A failed read leaves both at the same figure, both saying so.
      fireEvent.click(button);
      vi.mocked(api.getSessionUsage).mockRejectedValueOnce(new Error("down"));
      fireEvent.click(button);
      await waitFor(() =>
        expect(cardCost()?.closest(".cost-card")).toHaveTextContent(
          "Could not refresh",
        ),
      );
      expect(cardCost()).toHaveTextContent("$2.50");
      expect(hero()).toHaveTextContent("$2.50");
      expect(api.getSessionUsage).toHaveBeenCalledTimes(3);
    });
  });

  describe("a task's sessions around each other", () => {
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
    it("shows an orchestrator's child its stream and recap", async () => {
      const openSession = vi.fn();
      child(unitKid, build, sessions, openSession);
      await screen.findByText("On it");
      expect(screen.getByText("read-only")).toHaveClass("spec-mark");
      expect(
        screen.getAllByText("The step reads the target now.").length,
      ).toBeGreaterThan(0);
      expect(screen.queryByRole("textbox")).toBeNull();
      expect(
        screen.getByText("Started by the build. Talk to the build session."),
      ).toBeInTheDocument();
      fireEvent.click(screen.getByRole("button", { name: "Open the factory" }));
      expect(openSession).toHaveBeenLastCalledWith("wo-build");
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
      child(check, own, [own, check], openSession);
      await screen.findByText("On it");
      expect(
        screen.getByText("Started by the spec. Talk to the spec session."),
      ).toBeInTheDocument();
      // No recap of its own: no recap anywhere on the page.
      expect(screen.queryByText("Recap")).toBeNull();
      fireEvent.click(screen.getByRole("button", { name: "Open the spec" }));
      expect(openSession).toHaveBeenCalledWith("wo-spec2");
    });

    it("words a helper of an orchestrator as any started session", async () => {
      const stray = {
        ...session,
        id: "wo-stray",
        title: "Helper",
        parentId: "wo-build",
      } as SessionSummary;
      const container = child(stray, build, [...sessions, stray]);
      await screen.findByText("On it");
      expect(container.querySelector(".factory")).toBeNull();
      expect(
        screen.getByText("Started by the build. Talk to the build session."),
      ).toBeInTheDocument();
    });

    it("leads a built spec to the factory that builds it", async () => {
      const openSession = vi.fn();
      render(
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
      expect(screen.getByText(shellEn.frozenBuilt)).toBeInTheDocument();
      fireEvent.click(screen.getByRole("button", { name: "Open the factory" }));
      expect(openSession).toHaveBeenCalledWith("wo-build");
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
          cleanup();
          FakeEventSource.reset();
        }
      });

      it("tells the talk alone, a spec keeps its step markers", async () => {
        const shipped: Course = {
          ship: true,
          steps: [step("merge", "done", { at, pr: 7 })],
          spans: [{ step: "merge", seq: 2, at, end: at }],
        };
        const markers = async (s: SessionSummary, course: Course) => {
          const { container } = render(
            <SessionView
              session={{ ...s, course }}
              sessions={[s]}
              sandbox={{ state: "warm" }}
              EventSource={FakeEventSource}
            />,
          );
          const es = FakeEventSource.forUrl(`/api/sessions/${s.id}/events`)[0];
          act(() => {
            es.open();
            for (const e of [
              mk(
                "message.user",
                { messageId: "m1", text: "Merge it", origin: "user" },
                { seq: 1 },
              ),
              mk(
                "assistant.text",
                { blockId: "b1", text: "All in." },
                { seq: 3 },
              ),
              mk("course.updated", course as never, { seq: 4 }),
            ])
              es.emit("flow", e);
            es.caughtUp(4);
          });
          await screen.findByText("All in.");
          const n = container.querySelectorAll(".mk, .res").length;
          cleanup();
          FakeEventSource.reset();
          return n;
        };
        expect(await markers(simple, shipped)).toBe(0);
        expect(await markers(spec, specCourse)).toBeGreaterThan(0);
      });

      it("leads its plan check to the build to talk to", async () => {
        const check = {
          ...session,
          id: "wo-scheck",
          title: "Plan check",
          parentId: "wo-sspec",
          reviewRole: "plan-reviewer",
        } as SessionSummary;
        const openSession = vi.fn();
        child(check, own, [own, simple, check], openSession);
        await screen.findByText("On it");
        expect(screen.getByText(shellEn.childSpecBuilt)).toBeInTheDocument();
        fireEvent.click(screen.getByRole("button", { name: "Open the build" }));
        expect(openSession).toHaveBeenLastCalledWith("wo-simple");
      });
    });

    describe("an orchestrator lead's course", () => {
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

      it("shows the approved plan in the Run card in place of the spec step", async () => {
        const lead = {
          ...build,
          id: "wo-factory-spec",
          course,
        } as SessionSummary;
        const openSession = vi.fn();
        const { container } = render(
          <OpenSession.Provider value={openSession}>
            <SessionView
              session={lead}
              sessions={[lead]}
              sandbox={{ state: "warm" }}
              EventSource={FakeEventSource}
            />
          </OpenSession.Provider>,
        );
        await screen.findByText("Run");
        expect(container.querySelector(".factory")).not.toBeNull();
        expect(
          screen.getByText("You approved Plan v3", { selector: ".tl-step *" }),
        ).toBeInTheDocument();
        expect(openSession).not.toHaveBeenCalled();
      });
    });

    it("shows the build's units in the factory view", async () => {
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
      await screen.findByText("Run");
      expect(container.querySelector(".factory")).not.toBeNull();
      expect(
        screen.getByText("Build", { selector: ".tl-step" }),
      ).toBeInTheDocument();
      expect(
        screen.getByText("Deploy step reads the target"),
      ).toBeInTheDocument();
    });
  });

  describe("until it is complete", () => {
    beforeEach(() => vi.spyOn(document, "hasFocus").mockReturnValue(true));
    afterEach(() => {
      vi.useRealTimers();
      vi.mocked(api.getSession).mockReset();
      vi.mocked(api.markSessionSeen).mockReset();
      vi.mocked(api.listDeployTargets).mockReset();
    });
    // hold keeps a read open until the test answers it.
    const hold = <T,>() => {
      let answer: (v: T) => void = () => {};
      const p = new Promise<T>((res) => (answer = res));
      return { p, answer: (v: T) => act(async () => answer(v)) };
    };
    const detail = {
      summary: session,
      dir: "/w",
      worktrees: [],
      lastSeq: 1,
    };
    const tree = (
      s: SessionSummary,
      more: Partial<Parameters<typeof SessionView>[0]> = {},
    ) => (
      <SessionView
        session={s}
        sandbox={{ state: "warm" }}
        EventSource={FakeEventSource}
        {...more}
      />
    );
    const readBack = (id: string) =>
      act(() => {
        const es = FakeEventSource.forUrl(`/api/sessions/${id}/events`)[0];
        es.open();
        es.emit("flow", older[0]);
        es.caughtUp(1);
      });
    const filling = () => document.querySelector(".session-view.filling");

    it("fills in one step with its last source, then says so", async () => {
      const reads = hold<Awaited<ReturnType<typeof api.getSession>>>();
      vi.mocked(api.getSession).mockReturnValue(reads.p);
      const onReady = vi.fn(() =>
        // Told in the commit that fills it.
        expect(filling()).toBeNull(),
      );
      render(tree({ ...session, id: "fill" }, { onReady }));
      expect(filling()).not.toBeNull();
      readBack("fill");
      await act(async () => {});
      expect(filling()).not.toBeNull();
      expect(onReady).not.toHaveBeenCalled();
      await reads.answer(detail);
      expect(filling()).toBeNull();
      expect(onReady).toHaveBeenCalledTimes(1);
    });

    it("is complete at once with the sandbox stopped, or as just started", () => {
      const onReady = vi.fn();
      const { unmount } = render(
        tree(
          { ...session, id: "stopped" },
          { onReady, sandbox: { state: "stopped" } },
        ),
      );
      expect(filling()).toBeNull();
      expect(onReady).toHaveBeenCalledTimes(1);
      unmount();
      render(tree({ ...session, id: "started" }, { onReady, echo: second }));
      expect(filling()).toBeNull();
      expect(onReady).toHaveBeenCalledTimes(2);
    });

    it("waits for an orchestrator's usage and its release's deploy targets", async () => {
      const usage = hold<SessionUsage>();
      const targets = hold<DeployTargets>();
      vi.mocked(api.getSessionUsage).mockReturnValue(usage.p);
      vi.mocked(api.listDeployTargets).mockReturnValue(targets.p);
      vi.mocked(api.getSession).mockResolvedValue(detail);
      const lead = {
        ...session,
        id: "fill-lead",
        role: "orchestrator",
        course: {
          steps: [],
          release: { repo: "o/noergler", tag: "v0.3.92" },
        },
      } as unknown as SessionSummary;
      const { unmount } = render(tree(lead));
      readBack("fill-lead");
      await usage.answer(usageOf());
      expect(filling()).not.toBeNull();
      await targets.answer({ targets: [], failed: [] });
      expect(filling()).toBeNull();
      unmount();

      // With all of it held, it is complete as it mounts: no answer needed.
      const never = new Promise<never>(() => {});
      vi.mocked(api.getSessionUsage).mockReturnValue(never);
      vi.mocked(api.listDeployTargets).mockReturnValue(never);
      vi.mocked(api.getSession).mockReturnValue(never);
      vi.mocked(api.listPreviews).mockReturnValue(never);
      const onReady = vi.fn();
      render(tree(lead, { onReady }));
      expect(filling()).toBeNull();
      expect(onReady).toHaveBeenCalledTimes(1);
    });

    it("gives a slow source two seconds, the log five", async () => {
      vi.mocked(api.getSession).mockReturnValue(new Promise(() => {}));
      vi.useFakeTimers();
      const wait = (ms: number) =>
        act(async () => {
          await vi.advanceTimersByTimeAsync(ms);
        });
      const { unmount } = render(tree({ ...session, id: "late" }));
      readBack("late");
      await wait(1999);
      expect(filling()).not.toBeNull();
      await wait(1);
      expect(filling()).toBeNull();
      unmount();
      // A log that still comes in, with no end in sight.
      render(tree({ ...session, id: "capped" }));
      const es = FakeEventSource.forUrl("/api/sessions/capped/events")[0];
      act(() => es.open());
      for (let seq = 1; seq <= 10; seq++) {
        await wait(499);
        expect(filling()).not.toBeNull();
        act(() =>
          es.emit("flow", mk("session.status", { status: "done" }, { seq })),
        );
      }
      await wait(9);
      expect(filling()).not.toBeNull();
      await wait(1);
      expect(filling()).toBeNull();
    });

    describe("without the stream saying that its log is read", () => {
      const wait = (ms: number) =>
        act(async () => {
          await vi.advanceTimersByTimeAsync(ms);
        });
      const plan = mk(
        "plan.proposed",
        { requestId: "p1", plan: "# A careful plan" },
        { seq: 4 },
      );
      const kinds: [string, Partial<SessionSummary>, boolean][] = [
        ["a standard session", {}, false],
        [
          "an orchestrator",
          {
            role: "orchestrator",
            course: { steps: [] } as unknown as Course,
          },
          false,
        ],
        ["a spec", { kind: "spec" }, false],
        ["a child", { parentId: "s1" }, true],
      ];
      beforeEach(() => {
        clearSessionStreamCache();
        vi.mocked(api.getSession).mockResolvedValue(detail);
        vi.useFakeTimers();
      });

      it.each(kinds)(
        "is complete once the timeline of %s shows",
        async (name, over, child) => {
          const id = `unsaid ${name}`;
          const s = { ...session, id, lastSeq: 4, ...over } as SessionSummary;
          const { container } = render(
            tree(s, child ? { main: session } : undefined),
          );
          const es = FakeEventSource.last();
          act(() => {
            es.open();
            for (const e of [...older.slice(0, 3), plan]) es.emit("flow", e);
          });
          // The hold's pause, then the quiet gap.
          await wait(600 + 149);
          expect(filling()).not.toBeNull();
          await wait(1);
          expect(filling()).toBeNull();
          expect(container.querySelector(".tl-pending")).toBeNull();
          // A spec with a plan opens on it.
          if (over.kind === "spec")
            expect(screen.getByRole("radio", { name: "Spec" })).toBeChecked();
        },
      );

      it("is complete soon after a read ahead that held all of it", async () => {
        const s = { ...session, id: "unsaid-warm", lastSeq: 4 };
        warmSession(s.id, { sinceSeq: 4, EventSource: FakeEventSource });
        const ahead = FakeEventSource.last();
        act(() => {
          ahead.open();
          for (const e of older) ahead.emit("flow", e);
        });
        await wait(600);
        expect(ahead.closed).toBe(true);
        render(tree(s));
        await wait(149);
        expect(filling()).not.toBeNull();
        await wait(1);
        expect(filling()).toBeNull();
      });

      it.each(kinds)(
        "opens %s with what there is when no frame comes",
        async (name, over, child) => {
          for (const lastSeq of [undefined, 4]) {
            const s = {
              ...session,
              id: `silent ${name} ${lastSeq}`,
              lastSeq,
              ...over,
            } as SessionSummary;
            const { unmount } = render(
              tree(s, child ? { main: session } : undefined),
            );
            await wait(1499);
            expect(filling()).not.toBeNull();
            await wait(1);
            expect(filling()).toBeNull();
            unmount();
          }
        },
      );
    });

    it("waits for its own read, not for one that failed before", async () => {
      vi.mocked(api.getSession).mockRejectedValueOnce(new Error("down"));
      warmDetail("failed-ahead");
      await act(async () => {});
      const reads = hold<Awaited<ReturnType<typeof api.getSession>>>();
      vi.mocked(api.getSession).mockReturnValue(reads.p);
      render(tree({ ...session, id: "failed-ahead" }));
      readBack("failed-ahead");
      await act(async () => {});
      expect(filling()).not.toBeNull();
      await reads.answer(detail);
      expect(filling()).toBeNull();
    });

    it("is seen only once it shows its content", async () => {
      vi.mocked(api.getSession).mockResolvedValue(detail);
      vi.mocked(api.markSessionSeen).mockResolvedValue(undefined);
      const usage = hold<SessionUsage>();
      vi.mocked(api.getSessionUsage).mockReturnValue(usage.p);
      vi.useFakeTimers();
      const s = {
        ...session,
        id: "seen-late",
        unseen: true,
        role: "orchestrator",
        course: { steps: [] },
      } as unknown as SessionSummary;
      render(tree(s));
      readBack("seen-late");
      // Longer than a mark waits.
      await act(async () => {
        await vi.advanceTimersByTimeAsync(1500);
      });
      expect(filling()).not.toBeNull();
      expect(api.markSessionSeen).not.toHaveBeenCalled();
      await usage.answer(usageOf());
      expect(filling()).toBeNull();
      await act(async () => {
        await vi.advanceTimersByTimeAsync(1000);
      });
      expect(api.markSessionSeen).toHaveBeenCalledWith("seen-late", 1);
    });

    it("takes the focus late only from the row that opened it, or from nothing", async () => {
      const open = async (id: string, meanwhile: () => void) => {
        const reads = hold<Awaited<ReturnType<typeof api.getSession>>>();
        vi.mocked(api.getSession).mockReturnValue(reads.p);
        const page = (shown: boolean) => (
          <>
            <button type="button">Row</button>
            <button type="button">Other</button>
            {shown && tree({ ...session, id })}
          </>
        );
        const { rerender, unmount } = render(page(false));
        screen.getByRole("button", { name: "Row" }).focus();
        rerender(page(true));
        readBack(id);
        meanwhile();
        await reads.answer(detail);
        expect(filling()).toBeNull();
        const at = document.activeElement;
        const taken = at === screen.getByRole("textbox");
        unmount();
        return taken;
      };
      expect(await open("late-row", () => {})).toBe(true);
      expect(
        await open("late-body", () =>
          (document.activeElement as HTMLElement).blur(),
        ),
      ).toBe(true);
      expect(
        await open("late-other", () =>
          screen.getByRole("button", { name: "Other" }).focus(),
        ),
      ).toBe(false);
    });

    it("hides what may still change, not the chat open over it", ({
      onTestFinished,
    }) => {
      const style = document.createElement("style");
      style.textContent = readFileSync(join(__dirname, "shell.css"), "utf8");
      document.head.append(style);
      onTestFinished(() => style.remove());
      const { container } = render(
        <section className="view session-view filling">
          <div className="hdr">
            <div className="hdr-icons">
              <button type="button" className="icon-btn" />
              <div className="fc-wrap">
                <div className="fc-pop">
                  <span className="box">
                    <svg className="i" />
                  </span>
                </div>
              </div>
            </div>
          </div>
        </section>,
      );
      const seen = (selector: string) =>
        getComputedStyle(container.querySelector(selector)!).visibility;
      expect(seen(".hdr-icons .icon-btn")).toBe("hidden");
      expect(seen(".fc-pop")).toBe("visible");
      expect(seen(".fc-pop svg")).toBe("visible");
      container.querySelector(".view")!.classList.add("staged");
      expect(seen(".fc-pop")).toBe("hidden");
    });

    it("on the stage reads all, but is not seen and takes no focus", async () => {
      vi.mocked(api.getSession).mockResolvedValue(detail);
      vi.mocked(api.markSessionSeen).mockResolvedValue(undefined);
      vi.useFakeTimers();
      const flush = (ms = 0) =>
        act(async () => {
          await vi.advanceTimersByTimeAsync(ms);
        });
      const s = { ...session, id: "staged", unseen: true } as SessionSummary;
      const { container, rerender } = render(tree(s, { staged: true }));
      expect(container.querySelector(".session-view")).toHaveClass("staged");
      expect(api.getSession).toHaveBeenCalledWith("staged");
      expect(api.listPreviews).toHaveBeenCalledWith("staged");
      readBack("staged");
      await flush(3000);
      expect(filling()).toBeNull();
      expect(api.markSessionSeen).not.toHaveBeenCalled();
      expect(document.activeElement).toBe(document.body);
      // Shown, it does both.
      rerender(tree(s));
      expect(screen.getByRole("textbox")).toHaveFocus();
      await flush(3000);
      expect(api.markSessionSeen).toHaveBeenCalledWith("staged", 1);
    });
  });

  describe("left and opened again", () => {
    const factory = (id: string) =>
      ({
        ...session,
        id,
        role: "orchestrator",
        course: { steps: [] },
      }) as unknown as SessionSummary;
    const specOf = (id: string) =>
      ({ ...session, id, kind: "spec" }) as SessionSummary;
    const plan = mk(
      "plan.proposed",
      { requestId: "p1", plan: "# A careful plan" },
      { seq: 5 },
    );
    const option = (name: "Factory" | "Spec" | "Conversation") =>
      screen.getByRole("radio", { name });
    // visit opens the session's view with its log not read yet: feed brings
    // events, read says that was all.
    const visit = (s: SessionSummary, onReady?: () => void) => {
      clearSessionStreamCache();
      FakeEventSource.reset();
      const { unmount } = render(
        <SessionView
          session={s}
          sandbox={{ state: "warm" }}
          EventSource={FakeEventSource}
          onReady={onReady}
        />,
      );
      const es = FakeEventSource.forUrl(`/api/sessions/${s.id}/events`)[0];
      act(() => es.open());
      const feed = (...events: TypedEvent[]) =>
        act(() => {
          for (const e of events) es.emit("flow", e);
        });
      const read = (seq: number) => act(() => es.caughtUp(seq));
      return { unmount, feed, read };
    };
    // visitRead opens it with its log read.
    const visitRead = (s: SessionSummary, ...events: TypedEvent[]) => {
      const v = visit(s);
      v.feed(...events);
      v.read(events.length);
      return v;
    };
    const wait = (ms: number) =>
      act(async () => {
        await vi.advanceTimersByTimeAsync(ms);
      });
    afterEach(() => vi.useRealTimers());

    it("shows an orchestrator's conversation again, then its factory", async () => {
      const s = factory("again-factory");
      const first = visitRead(s, ...older);
      await screen.findByText("Run");
      fireEvent.click(option("Conversation"));
      first.unmount();

      const second = visitRead(s, ...older);
      expect(option("Conversation")).toBeChecked();
      expect(screen.getByRole("log")).toBeVisible();
      fireEvent.click(option("Factory"));
      second.unmount();

      visitRead(s, ...older);
      expect(option("Factory")).toBeChecked();
      expect(await screen.findByText("Run")).toBeVisible();
    });

    it("shows a spec's conversation again, its plan at no time before, then its plan", async () => {
      const s = specOf("again-spec");
      const first = visitRead(s, ...older, plan);
      await waitFor(() => expect(option("Spec")).toBeChecked());
      fireEvent.click(option("Conversation"));
      first.unmount();

      const second = visit(s);
      expect(screen.queryByRole("radio", { name: "Spec" })).toBeNull();
      expect(screen.getByRole("log")).toBeVisible();
      second.feed(...older, plan);
      await screen.findByRole("radio", { name: "Spec" });
      expect(option("Conversation")).toBeChecked();
      second.read(5);
      expect(option("Conversation")).toBeChecked();
      expect(screen.getByRole("log")).toBeVisible();
      fireEvent.click(option("Spec"));
      second.unmount();

      visitRead(s, ...older, plan);
      await waitFor(() => expect(option("Spec")).toBeChecked());
    });

    it("keeps a spec's conversation over a view left before its plan is read", async () => {
      const s = specOf("again-early");
      const first = visitRead(s, ...older, plan);
      await waitFor(() => expect(option("Spec")).toBeChecked());
      fireEvent.click(option("Conversation"));
      first.unmount();
      visit(s).unmount();

      visitRead(s, ...older, plan);
      await screen.findByRole("radio", { name: "Spec" });
      expect(option("Conversation")).toBeChecked();
    });

    it("opens a spec on the plan that came after a message", async () => {
      vi.mocked(api.sendMessage).mockResolvedValue({
        messageId: "m1",
        queued: false,
      });
      const s = specOf("again-sent");
      const first = visitRead(s, ...older);
      const box = screen.getByRole("textbox");
      fireEvent.change(box, { target: { value: "Plan it" } });
      await act(async () => {
        fireEvent.submit(box.closest("form") as HTMLFormElement);
      });
      expect(api.sendMessage).toHaveBeenCalled();
      expect(screen.queryByRole("radio", { name: "Spec" })).toBeNull();
      first.unmount();

      visitRead(s, ...older, plan);
      await waitFor(() => expect(option("Spec")).toBeChecked());
    });

    it("opens a spec on its plan after a view left while its log was read", async () => {
      vi.useFakeTimers();
      const s = specOf("again-reading");
      const first = visit(s);
      first.feed(...older, plan);
      // The hold's pause is over, the quiet gap is not: nothing is decided
      // yet, the conversation stands in.
      await wait(600);
      expect(option("Conversation")).toBeChecked();
      first.unmount();

      visitRead(s, ...older, plan);
      await wait(0);
      expect(option("Spec")).toBeChecked();
    });

    it("opens a spec on the conversation its plan came in on", async () => {
      const s = specOf("again-live");
      const first = visitRead(s, ...older);
      expect(screen.queryByRole("radio", { name: "Spec" })).toBeNull();
      first.feed(plan);
      expect(
        await screen.findByRole("radio", { name: "Conversation" }),
      ).toBeChecked();
      first.unmount();

      visitRead(s, ...older, plan);
      await screen.findByRole("radio", { name: "Spec" });
      expect(option("Conversation")).toBeChecked();
      expect(screen.getByRole("log")).toBeVisible();
    });

    it("shows a spec left on its conversation once its plan is known", async () => {
      vi.useFakeTimers();
      const s = specOf("again-long");
      const first = visitRead(s, ...older, plan);
      await wait(0);
      fireEvent.click(option("Conversation"));
      first.unmount();

      // The long log's end holds no plan.
      const end = older.map((e, i) => ({ ...e, seq: 1997 + i }) as TypedEvent);
      vi.mocked(api.readSessionLogBefore).mockResolvedValueOnce({
        events: end,
      } as unknown as Awaited<ReturnType<typeof api.readSessionLogBefore>>);
      const onReady = vi.fn();
      const second = visit({ ...s, lastSeq: 2000 }, onReady);
      await wait(100);
      expect(screen.getByText("First")).toBeInTheDocument();
      expect(screen.queryByRole("radio", { name: "Spec" })).toBeNull();
      expect(onReady).not.toHaveBeenCalled();

      second.feed(...older, plan, ...end);
      second.read(2000);
      await wait(0);
      expect(onReady).toHaveBeenCalledTimes(1);
      expect(option("Spec")).toBeInTheDocument();
      expect(option("Conversation")).toBeChecked();
    });

    it("leaves another session on its own page", async () => {
      const first = visitRead(factory("again-a"), ...older);
      await screen.findByText("Run");
      fireEvent.click(option("Conversation"));
      first.unmount();

      const other = visitRead(factory("again-b"), ...older);
      expect(option("Factory")).toBeChecked();
      other.unmount();
      visitRead(specOf("again-c"), ...older, plan);
      await waitFor(() => expect(option("Spec")).toBeChecked());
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
});
