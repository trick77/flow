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

const catalog: AgentCatalog = { providers: [], modes: ["plan", "auto"] };

const view = (...sessions: SessionSummary[]) => (
  <ChildRequests
    sessions={sessions}
    catalog={catalog}
    EventSource={FakeEventSource}
  />
);
const streams = (id = "kid") =>
  FakeEventSource.forUrl(`/api/sessions/${id}/events`);

function feed(es: FakeEventSource, ...events: TypedEvent[]) {
  act(() => {
    es.open();
    for (const e of events) es.emit("flow", e);
    es.caughtUp();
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
    feed(streams()[0], turn, approval);
    const group = await screen.findByRole("group", {
      name: "Update loom waits for you",
    });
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

  it("streams a child only while it waits", async () => {
    const other = child({ id: "busy", status: "working" });
    const { rerender } = render(view(child(), other));
    expect(streams("busy")).toHaveLength(0);
    feed(streams()[0], turn, approval);
    expect(await screen.findByRole("group")).toBeInTheDocument();
    rerender(view(child({ status: "working" }), other));
    expect(streams()[0].closed).toBe(true);
    expect(screen.queryByRole("group")).toBeNull();
  });
});
