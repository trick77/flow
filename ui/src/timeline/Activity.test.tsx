import { act, fireEvent, render, screen } from "@testing-library/react";

import type { AgentCatalog, ProviderCapabilities } from "../api/types.gen";
import {
  loadCatalog,
  resetCatalog,
  STOP_PENDING_MS,
} from "../composer/catalog";
import type { TypedEvent } from "../contract/events.gen";
import { mk } from "../test/flowEvents";
import { json, routeFetch } from "../test/routeFetch";
import { foldEvents, JOB_STARTED } from "./fold";
import { emptyStream, reduceStream, type StreamState } from "./state";
import { Timeline } from "./Timeline";

const claudeCaps: ProviderCapabilities = {
  taskStop: true,
  taskStopInTurn: true,
  autoAsks: true,
  planApproval: true,
  steer: true,
};
const opencodeCaps: ProviderCapabilities = {
  taskStop: true,
  taskStopInTurn: false,
  autoAsks: false,
  planApproval: false,
  steer: false,
};

function catalogWith(opencode: ProviderCapabilities): AgentCatalog {
  return {
    providers: [
      {
        provider: "claude",
        available: true,
        capabilities: claudeCaps,
        models: [{ id: "claude-opus-5-5", label: "Opus 5.5" }],
      },
      {
        provider: "opencode",
        available: true,
        capabilities: opencode,
        models: [{ id: "deepseek/deepseek-flash", label: "DeepSeek Flash" }],
      },
    ],
    modes: ["plan", "auto"],
  };
}

// seed loads the catalog that supplies the agents' capabilities: Timeline
// never fetches it (useLoadedCatalog), the app shell does.
async function seed(cat: AgentCatalog) {
  vi.stubGlobal(
    "fetch",
    vi.fn(async () => json(200, cat)),
  );
  await loadCatalog();
  vi.unstubAllGlobals();
}

// A turn that ended with an OpenCode shell job still running.
const jobTurn: TypedEvent[] = [
  mk("turn.started", { messageId: "m" }, { seq: 1, turn: "t1" }),
  mk(
    "tool.started",
    { toolId: "call_1", name: "bash", kind: "bash", command: "sleep 40" },
    { seq: 2, turn: "t1" },
  ),
  mk(
    "tool.finished",
    { toolId: "call_1", status: "ok" },
    { seq: 3, turn: "t1" },
  ),
  mk(
    "provider.passthrough",
    {
      provider: "opencode",
      name: JOB_STARTED,
      raw: { id: "sh_1", kind: "shell", title: "sleep 40" },
    },
    { seq: 4, turn: "t1", parentTool: "call_1" },
  ),
  mk(
    "turn.ended",
    { outcome: "completed", durationMs: 5000 },
    { seq: 5, turn: "t1" },
  ),
];
// The owner's next turn, still open.
const ownerTurn = mk(
  "turn.started",
  { messageId: "m2" },
  { seq: 6, turn: "t2" },
);

function show(events: TypedEvent[]) {
  const state = events.reduce<StreamState>(
    (acc, event) => reduceStream(acc, { type: "event", event }),
    emptyStream,
  );
  const view = render(
    <Timeline
      sessionId="s1"
      folded={foldEvents(state)}
      working={false}
      provider="opencode"
    />,
  );
  // The first turn's group opens by hand.
  fireEvent.click(screen.getAllByRole("button", { expanded: false })[0]);
  return view;
}

// A merge waits behind other sessions' (flowd land) in the background, its
// call finished: its place shows until it is its turn or the task ends.
describe("a landing's place", () => {
  const place = (position: number, seq: number) =>
    mk("gate.queued", { toolId: "call_1", position, landing: true }, { seq });
  const waits = (n: number) => `Waiting to land (place ${n})`;

  it("follows the queue on the call's row and on the live line", () => {
    show([...jobTurn, place(2, 6), place(1, 7)]);
    // The row and, since no turn runs, the line below the timeline.
    expect(screen.getAllByText(waits(1))).toHaveLength(2);
    expect(screen.queryByText(waits(2))).toBeNull();
  });

  it("is gone once it lands", () => {
    show([
      ...jobTurn,
      place(1, 6),
      mk(
        "gate.started",
        { toolId: "call_1", waitedMs: 1000, landing: true },
        { seq: 7 },
      ),
    ]);
    expect(screen.queryByText(waits(1))).toBeNull();
    expect(screen.getByText("running in background")).toBeVisible();
  });

  it("is gone with a call that ended while it waited", () => {
    const folded = foldEvents(
      [
        jobTurn[0],
        jobTurn[1],
        place(1, 3),
        mk(
          "tool.finished",
          { toolId: "call_1", status: "interrupted" },
          { seq: 4, turn: "t1" },
        ),
      ].reduce<StreamState>(
        (acc, event) => reduceStream(acc, { type: "event", event }),
        emptyStream,
      ),
    );
    render(
      <Timeline
        sessionId="s1"
        folded={folded}
        working={true}
        provider="opencode"
      />,
    );
    expect(screen.queryByText(waits(1))).toBeNull();
  });

  it("shows in the open turn as what the call does", () => {
    show([jobTurn[0], jobTurn[1], place(1, 3)]);
    expect(screen.getAllByText(new RegExp("Waiting to land"))).not.toHaveLength(
      0,
    );
  });
});

const stopButton = () => screen.queryByRole("button", { name: /^Stop / });

describe("a background task's stop in the timeline", () => {
  beforeEach(() => resetCatalog());
  afterEach(() => {
    vi.unstubAllGlobals();
    vi.useRealTimers();
    resetCatalog();
  });

  it.each([
    ["on OpenCode while no turn is open", opencodeCaps, jobTurn, true],
    [
      "none during the owner's turn",
      opencodeCaps,
      [...jobTurn, ownerTurn],
      false,
    ],
    [
      "none without taskStop",
      { ...opencodeCaps, taskStop: false },
      jobTurn,
      false,
    ],
  ])("offers it %s", async (_, caps, events, offered) => {
    await seed(catalogWith(caps));
    show(events);
    if (offered) expect(stopButton()).toHaveAccessibleName("Stop sleep 40");
    else expect(stopButton()).toBeNull();
  });

  it("can be tried again once a taken stop stayed pending STOP_PENDING_MS", async () => {
    await seed(catalogWith(opencodeCaps));
    vi.useFakeTimers({ toFake: ["setTimeout", "clearTimeout"] });
    const calls = routeFetch({
      "POST /api/sessions/s1/interrupt": new Response(null, { status: 204 }),
    });
    show(jobTurn);
    const stop = stopButton()!;
    fireEvent.click(stop);
    await act(async () => {
      await vi.advanceTimersByTimeAsync(0);
    });
    expect(calls).toHaveLength(1);
    expect(calls[0].body).toEqual({ taskId: "sh_1" });
    expect(stop).toBeDisabled();
    await act(async () => {
      await vi.advanceTimersByTimeAsync(STOP_PENDING_MS - 1);
    });
    expect(stop).toBeDisabled();
    await act(async () => {
      await vi.advanceTimersByTimeAsync(1);
    });
    expect(stop).toBeEnabled();
  });
});
