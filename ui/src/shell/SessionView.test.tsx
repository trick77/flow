import {
  act,
  fireEvent,
  render,
  renderHook,
  screen,
  waitFor,
  within,
} from "@testing-library/react";

import * as api from "../api";
import type { SessionSummary } from "../api/types.gen";
import type { TypedEvent } from "../contract/events.gen";
import { resources } from "../i18n/resources";
import { FakeEventSource } from "../test/fakeEventSource";
import { mk } from "../test/flowEvents";
import { foldEvents, type Folded } from "../timeline/fold";
import { OpenSession } from "../timeline/SessionLink";
import { emptyStream, reduceStream } from "../timeline/state";
import { Timeline } from "../timeline/Timeline";
import type { SendOutcome } from "../composer/Composer";
import {
  ANSWERED_MS,
  ArchiveConfirm,
  BRIDGE_MS,
  clearSends,
  forgetSends,
  SessionView,
  shownPreview,
  shownTimeline,
  takeFailed,
  trackSend,
  useSends,
  type Echo,
  type Sends,
} from "./SessionView";

vi.mock("../api", { spy: true });

const shellEn = resources.en.shell;
const panelEn = resources.en.panel;
const terminalEn = resources.en.terminal;

function fold(events: TypedEvent[]): Folded {
  return foldEvents(
    events.reduce(
      (s, event) => reduceStream(s, { type: "event", event }),
      emptyStream,
    ),
  );
}

// An older turn: the owner's message, a step, the end.
const older: TypedEvent[] = [
  mk(
    "message.user",
    { messageId: "m1", text: "First", origin: "user" },
    { seq: 1, ts: "2026-12-05T10:00:00Z" },
  ),
  mk("session.status", { status: "working" }, { seq: 2 }),
  mk("turn.started", { messageId: "m1" }, { seq: 3, turn: "t1" }),
  mk(
    "tool.started",
    { toolId: "x1", name: "Read", kind: "read", path: "a.go" },
    { seq: 4, turn: "t1" },
  ),
  mk("tool.finished", { toolId: "x1", status: "ok" }, { seq: 5, turn: "t1" }),
  mk(
    "turn.ended",
    { outcome: "completed", durationMs: 4000 },
    { seq: 6, turn: "t1" },
  ),
  mk("session.status", { status: "done" }, { seq: 7 }),
];

const sentAt = "2026-12-05T10:05:00.000Z";
const turnAt = "2026-12-05T10:05:02Z";
const second: Echo = { messageId: "m2", text: "Second", ts: sentAt };
const third: Echo = {
  messageId: "m3",
  text: "Third",
  ts: "2026-12-05T10:05:01.000Z",
};
const open = (...list: Echo[]): Sends => ({
  list,
  last: list[list.length - 1],
});

const view = (
  events: TypedEvent[],
  sends: Sends,
  opts: { down?: boolean; echo?: Echo } = {},
) =>
  shownTimeline(fold(events), {
    down: opts.down ?? false,
    short: "abc",
    sends,
    echo: opts.echo,
  });

const userKeys = (f: Folded) =>
  f.items.filter((i) => i.type === "user").map((i) => i.key);

const delivered = (seq: number) =>
  mk(
    "message.user",
    { messageId: "m2", text: "Second", origin: "user" },
    { seq, ts: turnAt },
  );

// The second message's turn started, one step under way.
const turnOf = (seq: number): TypedEvent[] => [
  mk("turn.started", { messageId: "m2" }, { seq, turn: "t2", ts: turnAt }),
  mk("session.status", { status: "working" }, { seq: seq + 1 }),
  mk(
    "tool.started",
    { toolId: "x2", name: "Read", kind: "read", path: "b.go" },
    { seq: seq + 2, turn: "t2", ts: turnAt },
  ),
];

describe("shownPreview", () => {
  // A preview page ending in a plan and a question that wait.
  const asking = fold([
    mk("turn.started", {}, { seq: 1, turn: "t" }),
    mk(
      "plan.proposed",
      { requestId: "p", plan: "1. Release" },
      { seq: 2, turn: "t" },
    ),
    mk(
      "question.asked",
      {
        requestId: "q",
        questions: [
          {
            id: "k",
            text: "Which key?",
            header: "Key",
            multiSelect: false,
            options: [
              { id: "a", label: "A", description: "" },
              { id: "b", label: "B", description: "" },
            ],
          },
        ],
      },
      { seq: 3, turn: "t" },
    ),
    mk("session.status", { status: "question" }, { seq: 4, turn: "t" }),
  ]);

  it("keeps the waiting cards while the session waits on the owner", () => {
    expect(asking.pendingQuestion?.request.requestId).toBe("q");
    expect(shownPreview(asking, "question")).toBe(asking);
    expect(shownPreview(asking, "plan")).toBe(asking);
  });

  // Answered here or elsewhere: the page never hears it, the live status does.
  it("drops them, and the composer's question, once the session moved on", () => {
    const shown = shownPreview(asking, "working");
    expect(shown.items.map((i) => i.type)).not.toContain("plan");
    expect(shown.items.map((i) => i.type)).not.toContain("question");
    expect(shown.pendingQuestion).toBeUndefined();
    expect(shown.status).toBe("working");
  });
});

describe("shownTimeline", () => {
  it("shows a send at once at the end, with the working row under it", () => {
    const base = fold(older);
    const { folded, working } = view(older, open(second));
    expect(folded.items[folded.items.length - 1]).toEqual({
      type: "user",
      key: "echo:m2",
      text: "Second",
      ts: sentAt,
      origin: "user",
    });
    expect(working).toBe(true);
    // The row's clock counts from the send.
    expect(folded.turnStartedAt).toBe(sentAt);
    // The read-back decides when the timeline shows, not the echo.
    expect(folded.ended).toBe(base.ended);

    const { container } = render(
      <Timeline sessionId="s1" folded={folded} working={working} />,
    );
    const tl = container.querySelector(".tl") as HTMLElement;
    const msgs = tl.querySelectorAll(".u-msg");
    expect(msgs).toHaveLength(2);
    expect(msgs[1]).toHaveTextContent("Second");
    const row = tl.querySelector(".working") as HTMLElement;
    expect(tl.lastElementChild).toBe(row);
    expect(row.previousElementSibling).toBe(msgs[1]);
    expect(row).toHaveTextContent(/^Working for /);
  });

  it("shows a send behind one not in yet after it, in send order", () => {
    const { folded, working } = view(older, open(second, third));
    expect(userKeys(folded)).toEqual(["msg:m1:1", "echo:m2", "echo:m3"]);
    expect(working).toBe(true);
    expect(folded.turnStartedAt).toBe(sentAt);
  });

  it("shows only a send whose POST is open while the sandbox is down", () => {
    const starting = view([], open(second), { down: true });
    expect(userKeys(starting.folded)).toEqual(["echo:m2"]);
    expect(starting.working).toBe(true);
    // Answered: the stream delivers nothing while down, the echo would stay.
    const answered = view(
      older,
      { list: [{ ...second, answered: true }], last: second },
      { down: true },
    );
    expect(userKeys(answered.folded)).toEqual(["msg:m1:1"]);
    expect(answered.working).toBe(false);
  });

  it("never bridges a delivered message while the sandbox is down", () => {
    const events = [
      ...older,
      delivered(8),
      mk("turn.started", { messageId: "m2" }, { seq: 9, turn: "t2" }),
    ];
    const sends: Sends = { list: [], last: second };
    expect(fold(events).turnOpen).toBe(true);
    expect(view(events, sends, { down: true }).working).toBe(false);
    expect(view(events.slice(0, -1), sends, { down: true }).working).toBe(
      false,
    );
  });

  it("becomes one bubble, the row bridged until its turn takes over", () => {
    const sends: Sends = { list: [], last: second };
    // message.user is the last thing read: no flicker before turn.started.
    const events = [...older, delivered(8)];
    const at = view(events, sends);
    expect(userKeys(at.folded)).toEqual(["msg:m1:1", "msg:m2:8"]);
    expect(at.working).toBe(true);
    // The row keeps the echo's clock while it bridges.
    expect(at.folded.turnStartedAt).toBe(sentAt);
    // turn.started read, session.status not yet: still bridged.
    const started = view([...events, turnOf(9)[0]], sends);
    expect(started.working).toBe(true);
    expect(started.folded.turnStartedAt).toBe(sentAt);
    // The events rule: their clock, their groups, untouched.
    const running = [...events, ...turnOf(9)];
    const base = fold(running);
    const shown = view(running, sends);
    expect(shown.working).toBe(false);
    expect(shown.folded.turnStartedAt).toBe(base.turnStartedAt);
    expect(shown.folded.items).toEqual(base.items);
  });

  it("ends the bridge on the next event after the message.user", () => {
    const events = [
      ...older,
      delivered(8),
      mk("notice", { code: "turn_failed", level: "error" }, { seq: 9 }),
    ];
    expect(view(events, { list: [], last: second }).working).toBe(false);
    // A message.user not sent from here is no bridge.
    expect(view(older.slice(0, 1), { list: [] }).working).toBe(false);
  });

  it("hands a send the server queued to the queue", () => {
    const events = [
      ...older,
      mk(
        "message.queued",
        { messageId: "m2", text: "Second", origin: "user" },
        { seq: 8 },
      ),
    ];
    const { folded, working } = view(events, open(second));
    expect(userKeys(folded)).toEqual(["msg:m1:1"]);
    expect(folded.queue.map((q) => q.messageId)).toEqual(["m2"]);
    expect(working).toBe(false);
  });

  it("puts a session.resumed that came meanwhile above the echo", () => {
    const events = [
      ...older,
      mk("session.resumed", { reason: "message" }, { seq: 8 }),
    ];
    const { folded } = view(events, open(second));
    expect(folded.items.slice(-2).map((i) => i.key)).toEqual([
      "resumed:8",
      "echo:m2",
    ]);
  });

  it("keeps the start's echo above the log until its message.user", () => {
    const start: Echo = { messageId: "m1", text: "First", ts: sentAt };
    const before = view(
      [mk("session.resumed", { reason: "message" }, { seq: 1 })],
      { list: [] },
      { echo: start },
    );
    expect(before.folded.items.map((i) => i.key)).toEqual([
      "echo:m1",
      "resumed:1",
    ]);
    expect(before.folded.ended).toBe(true);
    expect(userKeys(view(older, { list: [] }, { echo: start }).folded)).toEqual(
      ["msg:m1:1"],
    );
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
  const answer = async (p: {
    p: Promise<SendOutcome>;
    end: (o: SendOutcome) => void;
  }) => {
    await act(async () => {
      p.end({ ok: true });
      await p.p;
    });
  };
  const mount = (folded = fold(older), id = "s1") =>
    renderHook(({ f }) => useSends(id, f), { initialProps: { f: folded } });
  const echoKeys = (sends: Sends, events = older, down = false) =>
    userKeys(
      shownTimeline(fold(events), { down, short: "abc", sends }).folded,
    ).filter((k) => k.startsWith("echo:"));

  it("tells whether its echo shows: not while a turn runs", () => {
    expect(trackSend("s1", second, post().p, true)).toBe(false);
    expect(mount().result.current).toEqual({ list: [] });
    expect(trackSend("s1", second, post().p, false)).toBe(true);
  });

  it("keeps a send whose POST is open across an unmount", () => {
    const first = mount();
    act(() => void trackSend("s1", second, post().p, false));
    expect(first.result.current).toEqual(open(second));
    first.unmount();
    const back = mount();
    expect(echoKeys(back.result.current)).toEqual(["echo:m2"]);
  });

  it("keeps an answered send while a view is mounted, until the log has it", async () => {
    vi.useFakeTimers();
    const view = mount();
    const p = post();
    act(() => void trackSend("s1", second, p.p, false));
    await answer(p);
    act(() => vi.advanceTimersByTime(ANSWERED_MS * 3));
    // The stream still reconnects: the echo stays.
    expect(echoKeys(view.result.current)).toEqual(["echo:m2"]);
    // Hidden while down, not dropped.
    expect(echoKeys(view.result.current, older, true)).toEqual([]);
    view.rerender({ f: fold([...older, delivered(8)]) });
    expect(view.result.current.list).toEqual([]);
  });

  it("drops an answered send after the bound once no view is mounted", async () => {
    vi.useFakeTimers();
    const view = mount();
    const p = post();
    act(() => void trackSend("s1", second, p.p, false));
    await answer(p);
    view.unmount();
    act(() => vi.advanceTimersByTime(ANSWERED_MS - 1));
    // Coming back in time cancels the drop.
    const back = mount();
    act(() => vi.advanceTimersByTime(ANSWERED_MS * 2));
    expect(echoKeys(back.result.current)).toEqual(["echo:m2"]);
    back.unmount();
    act(() => vi.advanceTimersByTime(ANSWERED_MS));
    expect(mount().result.current).toEqual({ list: [] });
  });

  it("drops one answered with no view mounted after the bound", async () => {
    vi.useFakeTimers();
    const p = post();
    trackSend("s1", second, p.p, false);
    await answer(p);
    act(() => vi.advanceTimersByTime(ANSWERED_MS));
    expect(mount().result.current).toEqual({ list: [] });
  });

  it("leaves nothing for a failure its own composer took back", async () => {
    const p = post();
    trackSend("s1", second, p.p, false);
    await act(async () => {
      p.end({ ok: false, error: "session_archived", returned: true });
      await p.p;
    });
    expect(mount().result.current).toEqual({ list: [] });
  });

  it("keeps a failure while away for the next composer, with no echo", async () => {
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
    expect(echoKeys(back.result.current)).toEqual([]);
    act(() => takeFailed("s1", "m2"));
    expect(back.result.current).toEqual({ list: [] });
  });

  it("forgets the session's sends and its timer on its archive", async () => {
    vi.useFakeTimers();
    trackSend("s1", second, post().p, false);
    const p = post();
    trackSend("s2", third, p.p, false);
    await answer(p);
    forgetSends("s1");
    forgetSends("s2");
    expect(mount().result.current).toEqual({ list: [] });
    expect(mount(fold(older), "s2").result.current).toEqual({ list: [] });
    expect(vi.getTimerCount()).toBe(0);
  });

  it("keeps the bridge across a remount, and ends it 2 s after the landing", () => {
    vi.useFakeTimers();
    trackSend("s1", second, post().p, false);
    const events = [...older, delivered(8)];
    const first = mount(fold(events));
    expect(first.result.current).toEqual({ list: [], last: second });
    first.unmount();
    const back = mount(fold(events));
    const bridged = shownTimeline(fold(events), {
      down: false,
      short: "abc",
      sends: back.result.current,
    });
    expect(bridged.working).toBe(true);
    expect(bridged.folded.turnStartedAt).toBe(sentAt);
    // No turn followed: an idle session shows no row for long.
    act(() => vi.advanceTimersByTime(BRIDGE_MS));
    expect(back.result.current).toEqual({ list: [] });
  });
});

describe("SessionView header", () => {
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
    vi.mocked(api.listPreviews).mockResolvedValue({
      items: [{ port: 5173, url: "https://p.example", listening: true }],
    });
  });

  afterEach(() => {
    vi.unstubAllGlobals();
    vi.mocked(api.listPreviews).mockReset();
  });

  it("groups its icon buttons apart from the preview chip", async () => {
    const { container } = render(
      <SessionView
        session={session}
        sandbox={{ state: "warm" }}
        EventSource={FakeEventSource}
      />,
    );
    const preview = await waitFor(() => {
      const el = container.querySelector(".hdr .pv-btn");
      expect(el).not.toBeNull();
      return el!;
    });
    const plan = screen.getByRole("button", { name: shellEn.togglePlan });
    const icons = plan.parentElement!;
    expect(icons).toHaveClass("hdr-icons");
    expect(
      screen.getByRole("button", { name: terminalEn.toggle }).parentElement,
    ).toBe(icons);
    expect(
      screen.getByRole("button", { name: shellEn.togglePanel }).parentElement,
    ).toBe(icons);
    expect(container.querySelectorAll(".hdr-icons")).toHaveLength(1);
    expect(icons).not.toContainElement(preview as HTMLElement);
  });

  it("shows a child's log only, and reads nothing but its stream", async () => {
    const open = vi.fn();
    vi.spyOn(document, "hasFocus").mockReturnValue(true);
    const child = {
      ...session,
      id: "kid",
      title: "Kid",
      parentId: "s1",
      status: "question",
      unseen: true,
    } as SessionSummary;
    const view = (state: "warm" | "stopped") => (
      <OpenSession.Provider value={open}>
        <SessionView
          session={child}
          main={session}
          projectName="app"
          sandbox={{ state }}
          EventSource={FakeEventSource}
        />
      </OpenSession.Provider>
    );
    const { container, rerender } = render(view("warm"));
    const es = FakeEventSource.forUrl("/api/sessions/kid/events")[0];
    act(() => {
      es.open();
      es.emit(
        "flow",
        mk("assistant.text", { blockId: "b", text: "Hi" }, { seq: 1 }),
      );
      es.emit(
        "flow",
        mk("turn.started", { messageId: "m" }, { seq: 2, turn: "t" }),
      );
      es.emit(
        "flow",
        mk(
          "question.asked",
          {
            requestId: "q",
            questions: [
              { id: "a", text: "Which?", multiSelect: false, options: [] },
            ],
          },
          { seq: 3, turn: "t" },
        ),
      );
      es.caughtUp();
    });
    expect(await screen.findByText("Hi")).toBeInTheDocument();
    expect(screen.queryByText("Which?")).toBeNull();
    expect(screen.queryByRole("textbox")).toBeNull();
    // The header: the main session's title and the diff panel's toggle.
    expect(container.querySelector(".crumb")).toHaveTextContent(
      "app/Fix flaky test/Kid",
    );
    const buttons = within(
      container.querySelector<HTMLElement>(".hdr")!,
    ).getAllByRole("button");
    expect(
      buttons.map((b) => b.getAttribute("aria-label") ?? b.textContent),
    ).toEqual(["Fix flaky test", shellEn.togglePanel]);
    fireEvent.click(buttons[0]);
    expect(open).toHaveBeenCalledWith("s1");
    // Its own worktrees, for the panel; no previews.
    const reads = () => vi.mocked(fetch).mock.calls.map((c) => String(c[0]));
    expect(reads()).toEqual(["/api/sessions/kid"]);
    expect(api.listPreviews).not.toHaveBeenCalled();
    rerender(view("stopped"));
    expect(container.querySelector(".sandbox-notice")).toBeInTheDocument();
    expect(reads()).toEqual(["/api/sessions/kid"]);
    vi.mocked(document.hasFocus).mockRestore();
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
    vi.stubGlobal(
      "fetch",
      vi.fn((url: string) => {
        if (url === "/api/sessions/s1")
          return Promise.resolve(
            new Response(
              JSON.stringify({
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
              }),
            ),
          );
        if (url === "/api/sessions/s1/repos/r1/diff")
          return Promise.resolve(
            new Response(
              JSON.stringify({
                repo: "dev/scener",
                baseRef: "origin/master",
                baseSha: "a",
                files: [],
              }),
            ),
          );
        return Promise.resolve(
          new Response(JSON.stringify({ code: "not_found" }), { status: 404 }),
        );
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
    const reads = vi.mocked(fetch).mock.calls.map((c) => String(c[0]));
    expect(reads).toContain("/api/sessions/s1/repos/r1/diff");
    expect(reads.some((u) => u.startsWith("/api/sessions/kid-works-in"))).toBe(
      false,
    );
  });

  it("opens a child's diff panel from its files card, as a main session's", async () => {
    const child = {
      ...session,
      // Its own id: a stream already read under "kid" would skip seq 1-3.
      id: "kid-diff",
      title: "Kid",
      parentId: "s1",
      status: "done",
      repos: ["helpers", "scener"],
    } as SessionSummary;
    const worktree = (repoId: string, repo: string) => ({
      repoId,
      repo,
      branch: "b",
      path: `/w/${repo}`,
      baseRef: "origin/master",
    });
    vi.stubGlobal(
      "fetch",
      vi.fn((url: string) => {
        if (url === "/api/sessions/kid-diff")
          return Promise.resolve(
            new Response(
              JSON.stringify({
                summary: child,
                dir: "/w",
                worktrees: [
                  worktree("r2", "dev/helpers"),
                  worktree("r1", "dev/scener"),
                ],
                lastSeq: 0,
              }),
            ),
          );
        const m = /^\/api\/sessions\/kid-diff\/repos\/(r\d)\/diff$/.exec(url);
        if (m)
          return Promise.resolve(
            new Response(
              JSON.stringify({
                repo: m[1] === "r1" ? "dev/scener" : "dev/helpers",
                baseRef: "origin/master",
                baseSha: "a",
                files: [],
              }),
            ),
          );
        return Promise.resolve(
          new Response(JSON.stringify({ code: "not_found" }), { status: 404 }),
        );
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
    const es = FakeEventSource.forUrl("/api/sessions/kid-diff/events")[0];
    act(() => {
      es.open();
      es.emit(
        "flow",
        mk("turn.started", { messageId: "m" }, { seq: 1, turn: "t" }),
      );
      es.emit(
        "flow",
        mk(
          "files.changed",
          {
            repo: "dev/scener",
            files: [{ path: "a.go", change: "modified", added: 2, removed: 1 }],
          },
          { seq: 2, turn: "t" },
        ),
      );
      es.emit(
        "flow",
        mk(
          "turn.ended",
          { outcome: "completed", durationMs: 5000 },
          { seq: 3, turn: "t" },
        ),
      );
      es.caughtUp();
    });
    // The worktrees are read: the repos menu's entries turn active.
    fireEvent.click(
      screen.getByRole("button", { name: "2 repositories in this session" }),
    );
    await waitFor(() =>
      expect(
        screen.getByRole("menuitem", { name: /dev\/scener/ }),
      ).not.toHaveAttribute("aria-disabled"),
    );
    fireEvent.keyDown(screen.getByRole("menu"), { key: "Escape" });
    const card = await screen.findByRole("button", { name: /1 file changed/ });
    const toggle = screen.getByRole("button", { name: shellEn.togglePanel });
    card.focus();
    fireEvent.click(card);
    expect(toggle).toHaveAttribute("aria-pressed", "true");
    await waitFor(() =>
      expect(
        within(
          screen.getByRole("radiogroup", { name: panelEn.repository }),
        ).getByRole("radio", { name: "scener" }),
      ).toHaveAttribute("aria-checked", "true"),
    );
    expect(vi.mocked(fetch).mock.calls.map((c) => String(c[0]))).toContain(
      "/api/sessions/kid-diff/repos/r1/diff",
    );
    fireEvent.click(screen.getByRole("button", { name: panelEn.close }));
    expect(toggle).toHaveAttribute("aria-pressed", "false");
    expect(card).toHaveFocus();
  });

  const started = (over: Partial<SessionSummary>) =>
    ({
      ...session,
      id: "kid",
      title: "Kid",
      parentId: "s1",
      ...over,
    }) as SessionSummary;

  it("lists its running children in the chip, none while the sandbox is down", () => {
    const view = (state: "warm" | "stopped") => (
      <SessionView
        session={session}
        started={[
          started({ status: "working" }),
          started({ id: "kid2", status: "approval" }),
          started({ id: "kid3", status: "done", unseen: true }),
        ]}
        sandbox={{ state }}
        EventSource={FakeEventSource}
      />
    );
    const { rerender } = render(view("warm"));
    expect(
      screen.getByRole("button", { name: "Running tasks: 2 agents" }),
    ).toBeInTheDocument();
    const es = FakeEventSource.forUrl("/api/sessions/kid2/events")[0];
    expect(es.closed).toBe(false);
    // Down, nothing of them runs or waits.
    rerender(view("stopped"));
    expect(screen.queryByRole("button", { name: /^Running tasks/ })).toBeNull();
    expect(es.closed).toBe(true);
  });
});

describe("ArchiveConfirm", () => {
  it.each([
    [true, 1, /^1 file in the session folder$/],
    [true, 2, /^2 files in the session folder$/],
    [false, 1, /^1 other file in the session folder$/],
    [false, 2, /^2 other files in the session folder$/],
  ])(
    "names the session folder's files (no repository: %s, files: %i)",
    (noRepos, strayFiles, line) => {
      render(
        <ArchiveConfirm
          title="One"
          check={{ reachable: true, repos: [], strayFiles }}
          noRepos={noRepos}
          onConfirm={() => {}}
          onCancel={() => {}}
        />,
      );
      expect(screen.getByRole("listitem")).toHaveTextContent(line);
    },
  );
});
