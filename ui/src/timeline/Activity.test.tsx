import { act, fireEvent, render, screen } from "@testing-library/react";

import type { AgentCatalog, ProviderCapabilities } from "../api/types.gen";
import { STOP_PENDING_MS } from "../composer/BackgroundChip";
import { loadCatalog, resetCatalog } from "../composer/catalog";
import type { Provider, TypedEvent } from "../contract/events.gen";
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
};
const opencodeCaps: ProviderCapabilities = {
  taskStop: true,
  taskStopInTurn: false,
  autoAsks: false,
  planApproval: false,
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

// seed loads the catalog before a test stubs fetch: its fetch stays out of
// the counted calls.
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
// A turn the agent began itself, still open.
const agentTurn = mk(
  "turn.started",
  { messageId: "m2", origin: "provider" },
  { seq: 6, turn: "t2" },
);

function show(events: TypedEvent[], provider: Provider = "opencode") {
  const state = events.reduce<StreamState>(
    (acc, event) => reduceStream(acc, { type: "event", event }),
    emptyStream,
  );
  render(
    <Timeline
      sessionId="s1"
      folded={foldEvents(state)}
      working={false}
      provider={provider}
    />,
  );
  // The first turn's group opens by hand.
  fireEvent.click(screen.getAllByRole("button", { expanded: false })[0]);
}

const stopButton = () => screen.queryByRole("button", { name: /^Stop / });

describe("a background task's stop in the timeline", () => {
  beforeEach(() => resetCatalog());
  afterEach(() => {
    vi.unstubAllGlobals();
    vi.useRealTimers();
    resetCatalog();
  });

  it("offers it on OpenCode while no turn is open", async () => {
    await seed(catalogWith(opencodeCaps));
    show(jobTurn);
    expect(stopButton()).toHaveAccessibleName("Stop sleep 40");
  });

  it("offers none on OpenCode during the owner's turn", async () => {
    await seed(catalogWith(opencodeCaps));
    show([...jobTurn, ownerTurn]);
    expect(stopButton()).toBeNull();
  });

  it("offers it on OpenCode during a turn the agent began", async () => {
    await seed(catalogWith(opencodeCaps));
    show([...jobTurn, agentTurn]);
    expect(stopButton()).toBeInTheDocument();
  });

  it("offers it during the owner's turn where taskStopInTurn holds", async () => {
    await seed(catalogWith({ ...opencodeCaps, taskStopInTurn: true }));
    show([...jobTurn, ownerTurn]);
    expect(stopButton()).toBeInTheDocument();
  });

  it("offers none where the agent declares no taskStop", async () => {
    await seed(catalogWith({ ...opencodeCaps, taskStop: false }));
    show(jobTurn);
    expect(stopButton()).toBeNull();
  });

  it("offers it while the catalog is unknown (fails open)", () => {
    vi.stubGlobal(
      "fetch",
      vi.fn(() => new Promise<Response>(() => {})),
    );
    show([...jobTurn, ownerTurn]);
    expect(stopButton()).toBeInTheDocument();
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
