import { act, fireEvent, render, screen } from "@testing-library/react";

import type { AgentCatalog, ProviderCapabilities } from "../api/types.gen";
import {
  loadCatalog,
  resetCatalog,
  STOP_PENDING_MS,
} from "../composer/catalog";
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
  planReadOnly: true,
};
const opencodeCaps: ProviderCapabilities = {
  taskStop: true,
  taskStopInTurn: false,
  autoAsks: false,
  planApproval: false,
  planReadOnly: false,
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
// A turn the agent began itself, still open.
const agentTurn = mk(
  "turn.started",
  { messageId: "m2", origin: "provider" },
  { seq: 6, turn: "t2" },
);

function fold(events: TypedEvent[]) {
  return foldEvents(
    events.reduce<StreamState>(
      (acc, event) => reduceStream(acc, { type: "event", event }),
      emptyStream,
    ),
  );
}

function show(
  events: TypedEvent[],
  provider: Provider = "opencode",
  turn: { turnOpen?: boolean } = {},
) {
  const state = events.reduce<StreamState>(
    (acc, event) => reduceStream(acc, { type: "event", event }),
    emptyStream,
  );
  const view = render(
    <Timeline
      sessionId="s1"
      folded={foldEvents(state)}
      working={false}
      provider={provider}
      {...turn}
    />,
  );
  // The first turn's group opens by hand.
  fireEvent.click(screen.getAllByRole("button", { expanded: false })[0]);
  return view;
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

  it("with the catalog unknown, offers none during the owner's turn", () => {
    show([...jobTurn, ownerTurn], "claude");
    expect(stopButton()).toBeNull();
  });

  it("with the catalog unknown, offers it while no turn is open", () => {
    show(jobTurn, "claude");
    expect(stopButton()).toBeInTheDocument();
  });

  it("shows a refusal that came after the button went, until no stop is offered", async () => {
    await seed(catalogWith(opencodeCaps));
    let refuse: (r: Response) => void = () => {};
    vi.stubGlobal(
      "fetch",
      vi.fn(
        () =>
          new Promise<Response>((resolve) => {
            refuse = resolve;
          }),
      ),
    );
    const folded = fold(jobTurn);
    const view = render(
      <Timeline
        sessionId="s1"
        folded={folded}
        working={false}
        provider="opencode"
      />,
    );
    fireEvent.click(screen.getAllByRole("button", { expanded: false })[0]);
    fireEvent.click(stopButton()!);
    // The stop goes while the POST is out (the sandbox went down), and
    // comes back before the refusal arrives.
    view.rerender(
      <Timeline
        sessionId="s1"
        folded={folded}
        working={false}
        provider="opencode"
        turnOpen
      />,
    );
    expect(stopButton()).toBeNull();
    view.rerender(
      <Timeline
        sessionId="s1"
        folded={folded}
        working={false}
        provider="opencode"
      />,
    );
    await act(async () => {
      refuse(json(409, { code: "not_running" }));
    });
    expect(await screen.findByRole("alert")).toBeInTheDocument();
    expect(stopButton()).toBeEnabled();

    // No stop offered: the error goes, and a later offer starts clean.
    view.rerender(
      <Timeline
        sessionId="s1"
        folded={folded}
        working={false}
        provider="opencode"
        turnOpen
      />,
    );
    expect(screen.queryByRole("alert")).toBeNull();
    view.rerender(
      <Timeline
        sessionId="s1"
        folded={folded}
        working={false}
        provider="opencode"
      />,
    );
    expect(stopButton()).toBeInTheDocument();
    expect(screen.queryByRole("alert")).toBeNull();
  });

  it.each([
    ["offers it on a typed task", false, true],
    ["offers none on a typed task the agent cannot stop", true, false],
  ])("%s", async (_, noStop, offered) => {
    await seed(catalogWith(opencodeCaps));
    const typed = jobTurn.map((e) =>
      e.kind === "provider.passthrough"
        ? mk(
            "task.started",
            {
              taskId: "sh_1",
              kind: "shell",
              background: true,
              output: true,
              title: "sleep 40",
              ...(noStop && { noStop }),
            },
            { seq: 4, turn: "t1", parentTool: "call_1" },
          )
        : e,
    );
    show(typed);
    if (offered) expect(stopButton()).toHaveAccessibleName("Stop sleep 40");
    else expect(stopButton()).toBeNull();
  });

  it("follows the turn state it is handed over the folded one", async () => {
    await seed(catalogWith(opencodeCaps));
    // The log holds the owner's turn open; the sandbox is down, so the
    // session view hands no open turn, as it does to the composer's chip.
    show([...jobTurn, ownerTurn], "opencode", { turnOpen: false });
    expect(stopButton()).toBeInTheDocument();
  });

  it("arms no release once the row went before the answer", async () => {
    await seed(catalogWith(opencodeCaps));
    vi.useFakeTimers({ toFake: ["setTimeout", "clearTimeout"] });
    let answer: (r: Response) => void = () => {};
    vi.stubGlobal(
      "fetch",
      vi.fn(
        () =>
          new Promise<Response>((resolve) => {
            answer = resolve;
          }),
      ),
    );
    const view = show(jobTurn);
    fireEvent.click(stopButton()!);
    view.unmount();
    const before = vi.getTimerCount();
    await act(async () => {
      answer(new Response(null, { status: 204 }));
      await vi.advanceTimersByTimeAsync(0);
    });
    expect(vi.getTimerCount()).toBe(before);
    expect(vi.getTimerCount()).toBe(0);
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
