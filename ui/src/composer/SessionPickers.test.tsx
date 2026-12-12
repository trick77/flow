import {
  fireEvent,
  render,
  renderHook,
  screen,
  waitFor,
} from "@testing-library/react";

import type { AgentCatalog } from "../api/types.gen";
import { resources } from "../i18n/resources";
import {
  SessionPickers,
  useSessionSettings,
  type SettingsPatch,
} from "./SessionPickers";
import { useSessionOptions } from "./sessionOptions";

const en = resources.en;

const catalog: AgentCatalog = {
  providers: [
    {
      provider: "claude",
      available: true,
      capabilities: {
        taskStop: true,
        taskStopInTurn: true,
        autoAsks: true,
        planApproval: true,
        steer: true,
      },
      models: [
        { id: "claude-opus-5-5", label: "Opus 5.5" },
        { id: "claude-haiku-5-5", label: "Haiku 5.5" },
      ],
      efforts: ["low", "medium", "high", "xhigh", "max"],
      defaultEffort: "default",
    },
    {
      provider: "opencode",
      available: true,
      capabilities: {
        taskStop: true,
        taskStopInTurn: false,
        autoAsks: false,
        planApproval: false,
        steer: false,
      },
      models: [{ id: "qwen", label: "Qwen3 Coder", via: "openrouter" }],
    },
  ],
  modes: ["plan", "auto"],
};

function json(status: number, body: unknown): Response {
  return new Response(JSON.stringify(body), { status });
}

describe("SessionPickers", () => {
  const fetchMock = vi.fn<typeof fetch>();
  beforeEach(() => {
    fetchMock.mockReset();
    vi.stubGlobal("fetch", fetchMock);
  });
  afterEach(() => vi.unstubAllGlobals());

  type Props = Omit<Parameters<typeof SessionPickers>[0], "settings">;
  function Pickers({
    onUpdated,
    onError,
    ...rest
  }: Props & {
    onUpdated: (fields: SettingsPatch) => void;
    onError: (code: string | null) => void;
  }) {
    const settings = useSessionSettings("s1", onUpdated, onError);
    return <SessionPickers {...rest} settings={settings} />;
  }
  function view(over: Partial<Props> = {}) {
    const props = { onUpdated: vi.fn(), onError: vi.fn() };
    render(
      <Pickers
        provider="claude"
        model="claude-opus-5-5"
        mode="plan"
        catalog={catalog}
        turnRunning={false}
        {...props}
        {...over}
      />,
    );
    return props;
  }

  it("changes the model at once and keeps the answer", async () => {
    let answer: (r: Response) => void = () => {};
    fetchMock.mockReturnValueOnce(new Promise((r) => (answer = r)));
    const props = view();
    fireEvent.click(screen.getByRole("button", { name: /^Model: / }));
    // Only the session's own agent's models.
    expect(screen.queryByRole("menuitemradio", { name: /Qwen/ })).toBeNull();
    fireEvent.click(screen.getByRole("menuitemradio", { name: /Haiku/ }));
    const picker = screen.getByRole("button", {
      name: /^Model: Claude Code, Haiku 5.5/,
    });
    // Waiting for the answer: no second change, but not dimmed (disabled).
    expect(picker).toHaveAttribute("aria-disabled", "true");
    expect(picker).toBeEnabled();
    fireEvent.click(picker);
    expect(screen.queryByRole("menu")).toBeNull();
    expect(fetchMock.mock.calls[0][0]).toBe("/api/sessions/s1");
    expect(fetchMock.mock.calls[0][1]?.method).toBe("PATCH");
    expect(JSON.parse(String(fetchMock.mock.calls[0][1]?.body))).toEqual({
      model: "claude-haiku-5-5",
    });
    answer(
      json(200, {
        summary: { model: "claude-haiku-5-5", mode: "plan" },
      }),
    );
    await waitFor(() =>
      expect(props.onUpdated).toHaveBeenCalledWith({
        model: "claude-haiku-5-5",
      }),
    );
    expect(props.onError).toHaveBeenLastCalledWith(null);
  });

  it("lists an OpenCode model by its label only, not its key provider", () => {
    view({ provider: "opencode", model: "qwen" });
    fireEvent.click(screen.getByRole("button", { name: /^Model: / }));
    expect(
      screen.getByRole("menuitemradio", { name: /Qwen3 Coder/ }),
    ).toBeInTheDocument();
    expect(screen.queryByText("openrouter")).toBeNull();
  });

  it("fixes an orchestrated session's model and effort, the mode still changes", async () => {
    fetchMock.mockResolvedValueOnce(
      json(200, { summary: { model: "claude-opus-5-5", mode: "auto" } }),
    );
    const props = view({
      role: "orchestrator",
      composition: "orchestrated-opencode",
    });
    expect(screen.queryByRole("button", { name: /^Model:/ })).toBeNull();
    expect(
      screen.getByRole("img", {
        name: `Model: Claude Code, ${en.common.agentOrchestrated}`,
      }),
    ).toBeInTheDocument();
    fireEvent.click(
      screen.getByRole("button", { name: "Permission mode: Plan" }),
    );
    fireEvent.click(screen.getByRole("menuitemradio", { name: /^Auto/ }));
    expect(JSON.parse(String(fetchMock.mock.calls[0][1]?.body))).toEqual({
      mode: "auto",
    });
    await waitFor(() =>
      expect(props.onUpdated).toHaveBeenCalledWith({ mode: "auto" }),
    );
  });
});

describe("useSessionOptions", () => {
  // Claude signed in, both mixed compositions listed; MiMo's has no key.
  const mixed = (id: string, model: string, available: boolean) => ({
    id,
    available,
    orchestrator: { name: "orchestrator", model: "claude-opus-5-5" },
    subagents: [{ name: "implementer", provider: "opencode" as const, model }],
  });
  const withMixed: AgentCatalog = {
    ...catalog,
    providers: [
      {
        ...catalog.providers[0],
        compositions: [
          mixed("orchestrated-opencode", "qwen", true),
          mixed(
            "orchestrated-mimo",
            "xiaomi-token-plan-sgp/mimo-v2.6-pro",
            false,
          ),
        ],
      },
      catalog.providers[1],
    ],
  };

  it("lists a mixed composition without its key disabled, saying so", () => {
    const { result } = renderHook(() => useSessionOptions());
    const options = result.current.models(withMixed, { compositions: true });
    expect(
      options.find((o) => o.value === "claude:orchestrated-mimo"),
    ).toMatchObject({
      label: en.common.agentOrchestratedMimo,
      description: en.composer.agentNoKey,
      disabled: true,
    });
    expect(
      options.find((o) => o.value === "claude:orchestrated-opencode"),
    ).toMatchObject({
      label: en.common.agentOrchestrated,
      disabled: false,
    });
  });

  it("lists an available OpenCode model without a description", () => {
    const { result } = renderHook(() => useSessionOptions());
    const option = result.current
      .models(withMixed, { compositions: true })
      .find((o) => o.value === "opencode:qwen");
    expect(option).toBeDefined();
    expect(option).toEqual(
      expect.objectContaining({ label: "Qwen3 Coder", disabled: false }),
    );
    expect(option?.description).toBeUndefined();
  });
});
