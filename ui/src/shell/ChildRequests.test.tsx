import { act, fireEvent, render, screen, within } from "@testing-library/react";

import type { AgentCatalog, SessionSummary } from "../api/types.gen";
import type { TypedEvent } from "../contract/events.gen";
import { resources } from "../i18n/resources";
import { FakeEventSource } from "../test/fakeEventSource";
import { mk } from "../test/flowEvents";
import { json, routeFetch } from "../test/routeFetch";
import { OpenSession } from "../timeline/SessionLink";
import { clearSessionStreamCache } from "../timeline/useSessionStream";
import { ChildRequests } from "./ChildRequests";

const en = resources.en;

const child = (over: Partial<SessionSummary> = {}): SessionSummary => ({
  id: "kid",
  projectId: "p1",
  parentId: "lead",
  title: "Update loom",
  titlePending: false,
  provider: "opencode",
  model: "m",
  mode: "auto",
  status: "approval",
  unseen: false,
  repos: [],
  branch: "",
  backgroundTasks: 0,
  lastSeq: 2,
  lastActivityAt: "2026-12-08T10:00:00Z",
  createdAt: "2026-12-08T10:00:00Z",
  ...over,
});

const turn = mk("turn.started", { messageId: "m" }, { seq: 1, turn: "t" });
const approval = mk(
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
);
const plan = mk(
  "plan.proposed",
  { requestId: "plan", plan: "The plan" },
  { seq: 2, turn: "t" },
);

const catalog: AgentCatalog = {
  providers: [],
  modes: ["plan", "accept_edits", "auto"],
};

const view = (...sessions: SessionSummary[]) => (
  <ChildRequests
    sessions={sessions}
    catalog={catalog}
    EventSource={FakeEventSource}
  />
);
const streams = (id = "kid") =>
  FakeEventSource.forUrl(`/api/sessions/${id}/events`);

// feed hands a (re)opened stream its events and the end of its read-back:
// they show with it.
function feed(es: FakeEventSource, ...events: TypedEvent[]) {
  act(() => {
    es.open();
    for (const e of events) es.emit("flow", e);
    es.caughtUp();
  });
}

// feedBroken hands a (re)opened stream its events with no end of the
// read-back: held back until the stream opens again.
function feedBroken(es: FakeEventSource, ...events: TypedEvent[]) {
  act(() => {
    es.open();
    for (const e of events) es.emit("flow", e);
  });
}

describe("ChildRequests", () => {
  beforeEach(() => {
    FakeEventSource.reset();
    clearSessionStreamCache();
  });
  afterEach(() => {
    vi.unstubAllGlobals();
  });

  it("answers a child's approval under its name, at the child's id", async () => {
    const calls = routeFetch({
      "POST /api/sessions/kid/permissions/perm": json(204),
    });
    const open = vi.fn();
    render(
      <OpenSession.Provider value={open}>{view(child())}</OpenSession.Provider>,
    );
    feed(
      streams()[0],
      mk("assistant.text", { blockId: "b", text: "Some log" }, { seq: 1 }),
      approval,
    );
    const group = await screen.findByRole("group", {
      name: "Update loom waits for you",
    });
    expect(group).toHaveAttribute("data-waits", "kid");
    expect(within(group).getByText("make check")).toBeInTheDocument();
    // Only what waits: the rest is the child's own view's.
    expect(screen.queryByText("Some log")).toBeNull();
    fireEvent.click(within(group).getByRole("link", { name: "Update loom" }));
    expect(open).toHaveBeenCalledWith("kid");
    await act(async () =>
      fireEvent.click(
        within(group).getByRole("button", { name: en.timeline.allowOnce }),
      ),
    );
    expect(calls.map((c) => c.url)).toEqual([
      "/api/sessions/kid/permissions/perm",
    ]);
  });

  it("shows nothing until the log is read back", async () => {
    render(view(child({ lastSeq: 3 }), child({ id: "probe", title: "Probe" })));
    const resolved = mk(
      "permission.resolved",
      { requestId: "perm", decision: "deny" } as never,
      { seq: 3, turn: "t" },
    );
    const request = (id: string, seq: number) =>
      ({
        ...approval,
        seq,
        data: { ...approval.data, requestId: id, command: id },
      }) as TypedEvent;
    const own = () =>
      screen.queryByRole("group", { name: "Update loom waits for you" });
    // This child's stream breaks twice short of its log's end. The reopen
    // applies what the first try left held: folded, the request open, and
    // still no card. The other child's card on screen says a render came.
    feedBroken(streams()[0], turn, approval);
    feed(streams("probe")[0], turn, request("probe 1", 2));
    await screen.findByText("probe 1");
    expect(own()).toBeNull();
    feedBroken(streams()[0], resolved);
    feed(streams("probe")[0], request("probe 2", 3));
    await screen.findByText("probe 2");
    expect(own()).toBeNull();
    feed(streams()[0], request("perm2", 4));
    await screen.findByText("perm2");
    expect(own()).toBeInTheDocument();
  });

  it("offers a plan the child's modes, up to its cap", async () => {
    const calls = routeFetch({
      "POST /api/sessions/kid/plans/plan": json(204),
    });
    render(
      view(child({ status: "plan", mode: "plan", modeCap: "accept_edits" })),
    );
    feed(streams()[0], turn, plan);
    const approve = await screen.findByRole("button", {
      name: en.timeline.approvePlan,
    });
    await act(async () => fireEvent.click(approve));
    expect(calls[0].body).toEqual({
      decision: "approved",
      mode: "accept_edits",
    });
  });

  it("streams a child only while it waits", async () => {
    const other = child({ id: "busy", status: "working" });
    const { rerender } = render(view(child(), other));
    expect(streams("busy")).toHaveLength(0);
    expect(streams()).toHaveLength(1);
    feed(streams()[0], turn, approval);
    expect(await screen.findByRole("group")).toBeInTheDocument();
    rerender(view(child({ status: "working" }), other));
    expect(streams()[0].closed).toBe(true);
    expect(screen.queryByRole("group")).toBeNull();
  });
});
