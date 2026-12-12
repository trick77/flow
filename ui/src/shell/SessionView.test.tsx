import {
  act,
  fireEvent,
  render,
  renderHook,
  screen,
  within,
} from "@testing-library/react";

import * as api from "../api";
import type { Course, CourseStep, SessionSummary } from "../api/types.gen";
import type { TypedEvent } from "../contract/events.gen";
import { resources } from "../i18n/resources";
import { FakeEventSource } from "../test/fakeEventSource";
import { mk } from "../test/flowEvents";
import { foldEvents, type Folded } from "../timeline/fold";
import { OpenSession } from "../timeline/SessionLink";
import { emptyStream, reduceStream } from "../timeline/state";
import type { SendOutcome } from "../composer/Composer";
import {
  clearSends,
  forgetSends,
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
    const run = (s: SessionSummary, tool = true) => {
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
        es.caughtUp();
      });
      return container;
    };

    it("files a fresh course's conversation in its first station", async () => {
      const container = run(lead({ guard: true, steps }));
      // Nothing stamped while the agent works: the first station stands for
      // it, running.
      const plan = await screen.findByRole("button", {
        name: "Plan: working",
      });
      expect(plan).toHaveAttribute("aria-expanded", "true");
      expect(plan.closest("li")).toHaveClass("running");
      expect(
        screen.getByRole("button", { name: "Units: not yet" }),
      ).toBeDisabled();
      const body = plan.closest("li")?.querySelector(".st-b") as HTMLElement;
      expect(within(body).getByText("Build it")).toBeInTheDocument();
      // The running group's live line, inside the station.
      expect(within(body).getByText(/b\.go/)).toBeInTheDocument();
      expect(container.querySelector(".st")).not.toBeNull();
    });

    it("shows the working row inside the first station, not after the last", async () => {
      const container = run(lead({ guard: true, steps }, "thinking"), false);
      const plan = await screen.findByRole("button", {
        name: "Plan: working",
      });
      const body = plan.closest("li")?.querySelector(".st-b") as HTMLElement;
      expect(within(body).getByText("Build it")).toBeInTheDocument();
      expect(container.querySelectorAll(".working")).toHaveLength(1);
      const working = body.querySelector(".working");
      expect(working).not.toBeNull();
      expect(working?.nextElementSibling).toHaveAttribute("data-follow-end");
    });

    it("shows what a station produced on top of its body", async () => {
      run(
        lead(
          {
            guard: true,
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
          },
          "result",
        ),
      );
      const units = await screen.findByRole("button", {
        name: "Units: 1 running",
      });
      const body = units.closest("li")?.querySelector(".st-b") as HTMLElement;
      const table = within(body).getByRole("table");
      expect(within(table).getByText("Zurich")).toBeInTheDocument();
      // The result comes before the conversation.
      expect(body.firstElementChild).toContainElement(table);
      expect(within(body).getByText("Build it")).toBeInTheDocument();
    });

    it("says in the composer's bar that the agents work, with no status box", async () => {
      const container = run(lead({ guard: true, steps }, "bar-working"));
      await screen.findByRole("button", { name: "Plan: working" });
      const bar = container.querySelector(".comp-bar") as HTMLElement;
      expect(within(bar).getByText("working")).toHaveClass("who", "who-work");
      expect(
        screen.queryByRole("region", { name: "Course status" }),
      ).not.toBeInTheDocument();
      expect(container.querySelector(".sb")).toBeNull();
    });

    it("puts the merge's wait line in its station and says the course waits on the owner", async () => {
      const gated: Course = {
        guard: true,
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
      expect(merge.closest("li")).toContainElement(
        screen.getByRole("button", { name: /^Merge: waiting on you/ }),
      );
      const bar = container.querySelector(".comp-bar") as HTMLElement;
      expect(within(bar).getByText("waiting on: you")).toHaveClass(
        "who",
        "who-you",
      );
    });

    it("keeps the flat timeline for a begun course without spans", async () => {
      const container = run(
        lead({
          guard: true,
          steps: [{ ...steps[0], state: "done" }, ...steps.slice(1)],
        }),
      );
      expect(await screen.findByText("Build it")).toBeInTheDocument();
      expect(container.querySelector(".st")).toBeNull();
      expect(
        screen.queryByRole("button", { name: /^Plan: / }),
      ).not.toBeInTheDocument();
    });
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
