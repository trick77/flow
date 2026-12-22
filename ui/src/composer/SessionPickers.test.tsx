import {
  cleanup,
  fireEvent,
  render,
  renderHook,
  screen,
  waitFor,
} from "@testing-library/react";

import type { AgentCatalog, Effort } from "../api/types.gen";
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

  type Props = Omit<Parameters<typeof SessionPickers>[0], "settings"> & {
    effort?: Effort;
  };
  function Pickers({
    onUpdated,
    onError,
    effort,
    ...rest
  }: Props & {
    onUpdated: (fields: SettingsPatch) => void;
    onError: (code: string | null) => void;
  }) {
    const settings = useSessionSettings(
      "s1",
      { effort, role: rest.role },
      onUpdated,
      onError,
    );
    return <SessionPickers {...rest} settings={settings} />;
  }
  const sent = (call: number) =>
    JSON.parse(String(fetchMock.mock.calls[call][1]?.body)) as unknown;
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

  it("names an alias by the release its last turn ran on", () => {
    const aliases: AgentCatalog = {
      ...catalog,
      providers: [
        {
          ...catalog.providers[0],
          models: [
            { id: "opus", label: "Opus" },
            { id: "haiku", label: "Haiku" },
          ],
        },
      ],
    };
    view({ model: "opus", catalog: aliases });
    expect(screen.getByRole("button", { name: /Opus/ })).not.toHaveTextContent(
      "Opus 5",
    );
    cleanup();
    view({
      model: "opus",
      catalog: aliases,
      ran: ["claude-sonnet-5-5", "claude-opus-5-5"],
    });
    expect(screen.getByRole("button", { name: /Opus/ })).toHaveTextContent(
      "Opus 5.5",
    );
  });

  it("changes the model at once and keeps the answer", async () => {
    let answer: (r: Response) => void = () => {};
    fetchMock.mockReturnValueOnce(new Promise((r) => (answer = r)));
    const props = view();
    const model = screen.getByRole("button", { name: /^Model: / });
    // The model first, then its agent; no agent pill.
    expect(model).toHaveAccessibleName("Model: Opus 5.5, Claude Code");
    expect(model.textContent).toMatch(/Opus 5\.5.*Claude Code/);
    expect(model.querySelector(".prov")).toBeNull();
    fireEvent.click(model);
    // Only the session's own agent's models, and no effort.
    expect(screen.queryByRole("menuitemradio", { name: /Qwen/ })).toBeNull();
    expect(
      screen.queryByRole("menuitemradio", { name: /Extra high/ }),
    ).toBeNull();
    expect(screen.queryByRole("button", { name: /^Effort/ })).toBeNull();
    fireEvent.click(screen.getByRole("menuitemradio", { name: /Haiku/ }));
    const picker = screen.getByRole("button", {
      name: "Model: Haiku 5.5, Claude Code",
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

  it("offers a spec session no mode and only the models that write specs", () => {
    const specCatalog: AgentCatalog = {
      ...catalog,
      providers: catalog.providers.map((p) =>
        p.provider === "claude"
          ? {
              ...p,
              models: [
                {
                  id: "claude-opus-5-5",
                  label: "Opus 5.5",
                  spec: true,
                  specReviewers: ["DeepSeek Flash"],
                },
                { id: "claude-haiku-5-5", label: "Haiku 5.5" },
              ],
            }
          : p,
      ),
    };
    view({ kind: "spec", catalog: specCatalog });
    expect(
      screen.queryByRole("button", { name: /^Permission mode/ }),
    ).toBeNull();
    expect(screen.queryByRole("img", { name: /^Permission mode/ })).toBeNull();
    expect(screen.getByText(en.common.spec)).toHaveClass("pick-kind");
    fireEvent.click(screen.getByRole("button", { name: /^Model: / }));
    expect(
      screen.getByRole("menuitemradio", { name: /Opus 5\.5/ }),
    ).toBeInTheDocument();
    expect(screen.queryByRole("menuitemradio", { name: /Haiku/ })).toBeNull();
  });

  it("shows a build from a spec's auto read-only; one left in plan can only go to auto", () => {
    view({ fromSpec: true, mode: "auto" });
    expect(
      screen.queryByRole("button", { name: /^Permission mode/ }),
    ).toBeNull();
    expect(
      screen.getByRole("img", { name: "Permission mode: Auto" }),
    ).toHaveAttribute("title", en.composer.modeFromSpec);
    cleanup();
    view({ fromSpec: true, mode: "plan" });
    fireEvent.click(
      screen.getByRole("button", { name: "Permission mode: Plan" }),
    );
    expect(screen.getByRole("menuitemradio", { name: /^Plan/ })).toBeDisabled();
    expect(screen.getByRole("menuitemradio", { name: /^Auto/ })).toBeEnabled();
  });

  it("fixes an orchestrated session's model, the mode still changes", async () => {
    fetchMock.mockResolvedValueOnce(
      json(200, { summary: { model: "claude-opus-5-5", mode: "auto" } }),
    );
    const props = view({
      role: "orchestrator",
      composition: "orchestrated-opencode",
    });
    expect(screen.queryByRole("button", { name: /^Model:/ })).toBeNull();
    const fixed = screen.getByRole("img", {
      name: `Model: ${en.common.agentOrchestrated}, Claude Code`,
    });
    // The composition's name alone, no pill, set as a model and its agent.
    expect(fixed.querySelector(".pick-model")?.textContent).toBe(
      "Orchestrated",
    );
    expect(fixed.querySelector(".pick-agent")?.textContent).toBe(
      "Mixed (DeepSeek)",
    );
    expect(fixed.querySelector(".prov")).toBeNull();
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

  it("puts a session's stored effort back to default with a model change", async () => {
    fetchMock.mockResolvedValueOnce(
      json(200, {
        summary: { model: "claude-haiku-5-5", effort: "default", mode: "plan" },
      }),
    );
    const props = view({ effort: "max" });
    fireEvent.click(screen.getByRole("button", { name: /^Model: / }));
    fireEvent.click(screen.getByRole("menuitemradio", { name: /Haiku/ }));
    expect(sent(0)).toEqual({ model: "claude-haiku-5-5", effort: "default" });
    await waitFor(() =>
      expect(props.onUpdated).toHaveBeenCalledWith({
        model: "claude-haiku-5-5",
        effort: "default",
      }),
    );
  });

  it("sends no effort for a session on the default one", async () => {
    fetchMock.mockResolvedValueOnce(
      json(200, { summary: { model: "claude-haiku-5-5", mode: "plan" } }),
    );
    const props = view({ effort: "default" });
    fireEvent.click(screen.getByRole("button", { name: /^Model: / }));
    fireEvent.click(screen.getByRole("menuitemradio", { name: /Haiku/ }));
    expect(sent(0)).toEqual({ model: "claude-haiku-5-5" });
    await waitFor(() =>
      expect(props.onUpdated).toHaveBeenCalledWith({
        model: "claude-haiku-5-5",
      }),
    );
  });

  it("leaves an orchestrator's effort alone: the server refuses another", async () => {
    fetchMock.mockResolvedValueOnce(
      json(200, { summary: { model: "claude-opus-5-5", mode: "auto" } }),
    );
    const props = view({
      role: "orchestrator",
      composition: "orchestrated-opencode",
      effort: "high",
    });
    fireEvent.click(
      screen.getByRole("button", { name: "Permission mode: Plan" }),
    );
    fireEvent.click(screen.getByRole("menuitemradio", { name: /^Auto/ }));
    expect(sent(0)).toEqual({ mode: "auto" });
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
});
