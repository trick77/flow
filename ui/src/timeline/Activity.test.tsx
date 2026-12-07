import { fireEvent, render, screen, within } from "@testing-library/react";

import type { AgentCatalog, ProviderCapabilities } from "../api/types.gen";
import { resetCatalog } from "../composer/catalog";
import type { Provider } from "../contract/events.gen";
import { ActivityFold } from "./Activity";
import type { FoldItem } from "./fold";

function json(status: number, body: unknown): Response {
  return new Response(JSON.stringify(body), { status });
}

function catalogWith(opencode: ProviderCapabilities): AgentCatalog {
  return {
    providers: [
      {
        provider: "claude",
        available: true,
        capabilities: { taskStop: true, autoAsks: true, planApproval: true },
        models: [{ id: "claude-opus-5-5", label: "Opus 5.5" }],
      },
      {
        provider: "opencode",
        available: true,
        capabilities: opencode,
        models: [{ id: "deepseek/deepseek-flash", label: "DeepSeek Flash" }],
      },
    ],
    modes: ["plan", "ask", "accept_edits", "auto", "full_access"],
  };
}

// A running turn's group holding one background task that still runs.
const fold: FoldItem = {
  type: "fold",
  key: "fold:1",
  running: true,
  latest: true,
  rows: [
    {
      type: "task",
      key: "task:sh_1",
      taskId: "sh_1",
      description: "sleep 40",
      background: true,
      ambient: false,
      nested: false,
    },
  ],
};

describe("ActivityFold task stop", () => {
  const fetchMock = vi.fn<typeof fetch>();

  beforeEach(() => {
    resetCatalog();
    fetchMock.mockReset();
    vi.stubGlobal("fetch", fetchMock);
  });

  afterEach(() => {
    vi.unstubAllGlobals();
  });

  function show(provider: Provider, cat: AgentCatalog) {
    fetchMock.mockImplementation(async (input) => {
      if (String(input) === "/api/agents") return json(200, cat);
      return json(204, null);
    });
    render(<ActivityFold fold={fold} sessionId="s1" provider={provider} />);
    fireEvent.click(screen.getByRole("button", { expanded: false }));
  }

  it("offers stop for an OpenCode task when its agent declares taskStop", async () => {
    show(
      "opencode",
      catalogWith({ taskStop: true, autoAsks: false, planApproval: false }),
    );
    expect(
      await screen.findByRole("button", { name: "Stop sleep 40" }),
    ).toBeInTheDocument();
  });

  it("offers no stop when the agent declares taskStop false", async () => {
    const cat = catalogWith({
      taskStop: false,
      autoAsks: false,
      planApproval: false,
    });
    fetchMock.mockImplementation(async (input) => {
      if (String(input) === "/api/agents") return json(200, cat);
      return json(204, null);
    });
    // A Claude group beside it: its stop shows once the catalog is in.
    render(
      <>
        <div data-testid="oc">
          <ActivityFold fold={fold} sessionId="s1" provider="opencode" />
        </div>
        <div data-testid="claude">
          <ActivityFold fold={fold} sessionId="s2" provider="claude" />
        </div>
      </>,
    );
    for (const head of screen.getAllByRole("button", { expanded: false })) {
      fireEvent.click(head);
    }
    const stop = await screen.findByRole("button", { name: "Stop sleep 40" });
    expect(screen.getByTestId("claude")).toContainElement(stop);
    expect(
      within(screen.getByTestId("oc")).queryByRole("button", {
        name: /^Stop /,
      }),
    ).toBeNull();
  });

  it("offers no stop before the catalog names the agent's capabilities", () => {
    fetchMock.mockImplementation(() => new Promise(() => {}));
    render(<ActivityFold fold={fold} sessionId="s1" provider="claude" />);
    fireEvent.click(screen.getByRole("button", { expanded: false }));
    expect(screen.queryByRole("button", { name: /^Stop / })).toBeNull();
  });
});
