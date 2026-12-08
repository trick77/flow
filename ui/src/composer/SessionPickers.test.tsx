import {
  cleanup,
  fireEvent,
  render,
  screen,
  waitFor,
} from "@testing-library/react";
import { useState } from "react";

import type { AgentCatalog } from "../api/types.gen";
import { resources } from "../i18n/resources";
import {
  SessionPickers,
  useSessionSettings,
  type SettingsPatch,
} from "./SessionPickers";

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
        planReadOnly: true,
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
        planReadOnly: false,
      },
      models: [{ id: "qwen", label: "Qwen3 Coder", via: "openrouter" }],
    },
  ],
  modes: ["plan", "ask", "accept_edits", "auto", "full_access"],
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
        mode="ask"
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
    fireEvent.click(
      screen.getByRole("button", { name: "Model: Claude Code, Opus 5.5" }),
    );
    // Only the session's own agent's models.
    expect(screen.queryByRole("menuitemradio", { name: /Qwen/ })).toBeNull();
    fireEvent.click(screen.getByRole("menuitemradio", { name: /Haiku/ }));
    const picker = screen.getByRole("button", {
      name: "Model: Claude Code, Haiku 5.5",
    });
    expect(picker).toBeDisabled();
    expect(fetchMock.mock.calls[0][0]).toBe("/api/sessions/s1");
    expect(fetchMock.mock.calls[0][1]?.method).toBe("PATCH");
    expect(JSON.parse(String(fetchMock.mock.calls[0][1]?.body))).toEqual({
      model: "claude-haiku-5-5",
    });
    answer(
      json(200, {
        summary: { model: "claude-haiku-5-5", mode: "ask" },
      }),
    );
    await waitFor(() =>
      expect(props.onUpdated).toHaveBeenCalledWith({
        model: "claude-haiku-5-5",
      }),
    );
    expect(props.onError).toHaveBeenLastCalledWith(null);
  });

  it("puts the old mode back on a refusal", async () => {
    fetchMock.mockResolvedValueOnce(json(501, { code: "not_implemented" }));
    const props = view();
    fireEvent.click(
      screen.getByRole("button", { name: "Permission mode: Ask" }),
    );
    fireEvent.click(screen.getByRole("menuitemradio", { name: /^Auto/ }));
    expect(
      screen.getByRole("button", { name: "Permission mode: Auto" }),
    ).toBeInTheDocument();
    await waitFor(() =>
      expect(props.onError).toHaveBeenLastCalledWith("not_implemented"),
    );
    expect(
      screen.getByRole("button", { name: "Permission mode: Ask" }),
    ).toBeEnabled();
    expect(props.onUpdated).not.toHaveBeenCalled();
  });

  it("hints Auto by autoAsks: risky commands ask, or nothing does", () => {
    view();
    fireEvent.click(screen.getByRole("button", { name: /^Permission mode/ }));
    expect(
      screen.getByRole("menuitemradio", { name: /^Auto/ }),
    ).toHaveTextContent(en.composer.modeAutoHint);
    cleanup();
    view({ provider: "opencode", model: "qwen" });
    fireEvent.click(screen.getByRole("button", { name: /^Permission mode/ }));
    expect(
      screen.getByRole("menuitemradio", { name: /^Auto/ }),
    ).toHaveTextContent(en.composer.modeAutoHintNothingAsks);
  });

  it("hints Plan by planApproval: no approval step where it is false", () => {
    view();
    fireEvent.click(screen.getByRole("button", { name: /^Permission mode/ }));
    expect(
      screen.getByRole("menuitemradio", { name: /^Plan/ }),
    ).toHaveTextContent(en.composer.modePlanHint);
    cleanup();
    view({ provider: "opencode", model: "qwen" });
    fireEvent.click(screen.getByRole("button", { name: /^Permission mode/ }));
    expect(
      screen.getByRole("menuitemradio", { name: /^Plan/ }),
    ).toHaveTextContent(en.composer.modePlanHintNoApproval);
  });

  it("hints Plan by planReadOnly: commands still run where it is false", () => {
    view({
      provider: "opencode",
      model: "qwen",
      catalog: {
        ...catalog,
        providers: catalog.providers.map((p) => ({
          ...p,
          capabilities: {
            ...p.capabilities,
            planApproval: true,
            planReadOnly: false,
          },
        })),
      },
    });
    fireEvent.click(screen.getByRole("button", { name: /^Permission mode/ }));
    expect(
      screen.getByRole("menuitemradio", { name: /^Plan/ }),
    ).toHaveTextContent(en.composer.modePlanHintCommandsRun);
  });

  it("gives Auto and Plan no hint while the agent's capabilities are unknown", () => {
    // The catalog does not list the session's agent.
    view({
      provider: "opencode",
      model: "qwen",
      catalog: { ...catalog, providers: [catalog.providers[0]] },
    });
    fireEvent.click(screen.getByRole("button", { name: /^Permission mode/ }));
    for (const name of [/^Auto/, /^Plan/]) {
      const item = screen.getByRole("menuitemradio", { name });
      expect(item).not.toHaveTextContent(en.composer.modeAutoHint);
      expect(item).not.toHaveTextContent(en.composer.modeAutoHintNothingAsks);
      expect(item).not.toHaveTextContent(en.composer.modePlanHint);
      expect(item).not.toHaveTextContent(en.composer.modePlanHintNoApproval);
      expect(item).not.toHaveTextContent(en.composer.modePlanHintCommandsRun);
    }
    expect(
      screen.getByRole("menuitemradio", { name: /^Ask/ }),
    ).toHaveTextContent(en.composer.modeAskHint);
  });

  it("keeps the default hints when the agent declares the steps", () => {
    view({
      provider: "opencode",
      model: "qwen",
      catalog: {
        ...catalog,
        providers: catalog.providers.map((p) => ({
          ...p,
          capabilities: {
            taskStop: true,
            taskStopInTurn: true,
            autoAsks: true,
            planApproval: true,
            planReadOnly: true,
          },
        })),
      },
    });
    fireEvent.click(screen.getByRole("button", { name: /^Permission mode/ }));
    expect(
      screen.getByRole("menuitemradio", { name: /^Auto/ }),
    ).toHaveTextContent(en.composer.modeAutoHint);
    expect(
      screen.getByRole("menuitemradio", { name: /^Plan/ }),
    ).toHaveTextContent(en.composer.modePlanHint);
  });

  it("disables a mode above a cap the catalog does not list", () => {
    view({
      catalog: { ...catalog, modes: ["plan", "auto"] },
      mode: "plan",
      modeCap: "accept_edits",
    });
    fireEvent.click(screen.getByRole("button", { name: /^Permission mode/ }));
    expect(screen.getByText(en.composer.modeCapped)).toBeInTheDocument();
    expect(screen.getByRole("menuitemradio", { name: /^Plan/ })).toBeEnabled();
    expect(screen.getByRole("menuitemradio", { name: /^Auto/ })).toBeDisabled();
  });

  it("disables the modes above the cap and says why", () => {
    view({ modeCap: "accept_edits" });
    fireEvent.click(
      screen.getByRole("button", { name: "Permission mode: Ask" }),
    );
    expect(screen.getByText(en.composer.modeCapped)).toBeInTheDocument();
    expect(
      screen.getByRole("menuitemradio", { name: /Accept edits/ }),
    ).toBeEnabled();
    expect(screen.getByRole("menuitemradio", { name: /^Auto/ })).toBeDisabled();
    expect(
      screen.getByRole("menuitemradio", { name: /Full access/ }),
    ).toBeDisabled();
  });

  it("takes a model while a turn runs, for the next turn, and says so", () => {
    fetchMock.mockReturnValueOnce(new Promise(() => {}));
    view({ turnRunning: true });
    const model = screen.getByRole("button", { name: /^Model:/ });
    expect(model).toBeEnabled();
    expect(model).toHaveAttribute("title", en.composer.modelNextTurn);
    expect(
      screen.getByRole("button", { name: /^Permission mode/ }),
    ).toBeEnabled();
    fireEvent.click(model);
    expect(screen.getByRole("menu")).toHaveTextContent(
      en.composer.modelNextTurn,
    );
    fireEvent.click(screen.getByRole("menuitemradio", { name: /Haiku/ }));
    expect(JSON.parse(String(fetchMock.mock.calls[0][1]?.body))).toEqual({
      model: "claude-haiku-5-5",
    });
  });

  it("gives no next-turn hint between turns", () => {
    view();
    const model = screen.getByRole("button", { name: /^Model:/ });
    expect(model).not.toHaveAttribute("title");
    fireEvent.click(model);
    expect(screen.getByRole("menu")).not.toHaveTextContent(
      en.composer.modelNextTurn,
    );
  });

  it("sends nothing for the value already set", () => {
    view();
    fireEvent.click(screen.getByRole("button", { name: /^Permission mode/ }));
    fireEvent.click(screen.getByRole("menuitemradio", { name: /^Ask/ }));
    expect(fetchMock).not.toHaveBeenCalled();
  });

  const withEfforts: AgentCatalog = {
    ...catalog,
    providers: catalog.providers.map((p) =>
      p.provider === "claude"
        ? {
            ...p,
            efforts: ["low", "medium", "high", "xhigh", "max"],
            defaultEffort: "default",
          }
        : p,
    ),
  };

  it("changes the effort in the model's menu, and back to the agent's own", async () => {
    fetchMock.mockResolvedValueOnce(
      json(200, { summary: { model: "claude-opus-5-5", effort: "max" } }),
    );
    const props = view({ catalog: withEfforts });
    const model = screen.getByRole("button", {
      name: "Model: Claude Code, Opus 5.5, effort: Agent default",
    });
    // The agent's own effort shows no suffix.
    expect(model.querySelector(".pick-sub")).toBeNull();
    fireEvent.click(model);
    expect(screen.getByRole("menu")).toHaveTextContent(en.composer.effort);
    expect(screen.getByRole("menu")).toHaveTextContent(
      en.composer.effortLowered,
    );
    // After the models: the agent's own first, then the catalog's levels in
    // order.
    expect(
      screen
        .getAllByRole("menuitemradio")
        .slice(-6)
        .map((o) => o.textContent),
    ).toEqual([
      expect.stringContaining("Agent default"),
      "Low",
      "Medium",
      "High",
      "Extra high",
      "Max",
    ]);
    expect(
      screen.getByRole("menuitemradio", { name: /Agent default/ }),
    ).toHaveAttribute("aria-checked", "true");
    fireEvent.click(screen.getByRole("menuitemradio", { name: "Max" }));
    // Pending: every picker waits for the answer.
    const pending = screen.getByRole("button", {
      name: "Model: Claude Code, Opus 5.5, effort: Max",
    });
    expect(pending).toBeDisabled();
    expect(pending.querySelector(".pick-sub")).toHaveTextContent(/^Max$/);
    expect(
      screen.getByRole("button", { name: /^Permission mode/ }),
    ).toBeDisabled();
    expect(JSON.parse(String(fetchMock.mock.calls[0][1]?.body))).toEqual({
      effort: "max",
    });
    await waitFor(() =>
      expect(props.onUpdated).toHaveBeenCalledWith({ effort: "max" }),
    );
  });

  it("sends default to go back to the agent's own effort", () => {
    fetchMock.mockReturnValueOnce(new Promise(() => {}));
    view({ catalog: withEfforts, effort: "high" });
    const model = screen.getByRole("button", {
      name: "Model: Claude Code, Opus 5.5, effort: High",
    });
    expect(model.querySelector(".pick-sub")).toHaveTextContent(/^High$/);
    fireEvent.click(model);
    expect(screen.getByRole("menuitemradio", { name: "High" })).toHaveAttribute(
      "aria-checked",
      "true",
    );
    fireEvent.click(
      screen.getByRole("menuitemradio", { name: /Agent default/ }),
    );
    expect(JSON.parse(String(fetchMock.mock.calls[0][1]?.body))).toEqual({
      effort: "default",
    });
  });

  it("leaves the shown effort alone when a model change is answered with another", async () => {
    fetchMock.mockResolvedValueOnce(
      json(200, { summary: { model: "claude-haiku-5-5", effort: "default" } }),
    );
    // Holder keeps the answered fields, as the app's session list does.
    function Holder() {
      const [fields, setFields] = useState<SettingsPatch>({
        model: "claude-opus-5-5",
        effort: "high",
      });
      return (
        <Pickers
          provider="claude"
          model={fields.model ?? ""}
          effort={fields.effort}
          mode="ask"
          catalog={withEfforts}
          turnRunning={false}
          onUpdated={(f) => setFields((old) => ({ ...old, ...f }))}
          onError={() => {}}
        />
      );
    }
    render(<Holder />);
    fireEvent.click(
      screen.getByRole("button", {
        name: "Model: Claude Code, Opus 5.5, effort: High",
      }),
    );
    fireEvent.click(screen.getByRole("menuitemradio", { name: /Haiku/ }));
    expect(JSON.parse(String(fetchMock.mock.calls[0][1]?.body))).toEqual({
      model: "claude-haiku-5-5",
    });
    // Enabled again: the answer is in.
    await waitFor(() =>
      expect(
        screen.getByRole("button", { name: /^Model: Claude Code, Haiku 5.5/ }),
      ).toBeEnabled(),
    );
    expect(
      screen.getByRole("button", {
        name: "Model: Claude Code, Haiku 5.5, effort: High",
      }),
    ).toBeInTheDocument();
  });

  it("takes an effort while a turn runs, for the next turn, and says so", () => {
    view({ catalog: withEfforts, turnRunning: true });
    const model = screen.getByRole("button", { name: /effort: / });
    expect(model).toBeEnabled();
    expect(model).toHaveAttribute("title", en.composer.modelNextTurn);
    fireEvent.click(model);
    const menu = screen.getByRole("menu");
    expect(menu).toHaveTextContent(en.composer.effort);
    // The next-turn note once on top; the effort section keeps its own.
    expect(
      [...menu.querySelectorAll(".pop-note")].map((n) => n.textContent),
    ).toEqual([en.composer.modelNextTurn, en.composer.effortLowered]);
  });

  it("shows no effort for an agent that takes none", () => {
    view();
    expect(screen.queryByRole("button", { name: /effort/i })).toBeNull();
    fireEvent.click(
      screen.getByRole("button", { name: "Model: Claude Code, Opus 5.5" }),
    );
    expect(screen.getByRole("menu")).not.toHaveTextContent(
      en.composer.effortLowered,
    );
    expect(
      screen.queryByRole("menuitemradio", { name: /Agent default/ }),
    ).toBeNull();
  });

  const ownEfforts: AgentCatalog = {
    ...catalog,
    providers: catalog.providers.map((p) =>
      p.provider === "opencode"
        ? {
            ...p,
            models: [
              {
                id: "deepseek/deepseek-flash",
                label: "DeepSeek Flash",
                efforts: ["low", "high", "max"],
                defaultEffort: "default",
              },
              ...p.models,
            ],
          }
        : p,
    ),
  };

  it("offers the model's own efforts where the agent takes none", async () => {
    fetchMock.mockResolvedValueOnce(
      json(200, {
        summary: { model: "deepseek/deepseek-flash", effort: "low" },
      }),
    );
    const props = view({
      provider: "opencode",
      model: "deepseek/deepseek-flash",
      catalog: ownEfforts,
    });
    fireEvent.click(
      screen.getByRole("button", {
        name: "Model: OpenCode, DeepSeek Flash, effort: Agent default",
      }),
    );
    expect(screen.getByRole("menu")).not.toHaveTextContent(
      en.composer.effortLowered,
    );
    expect(
      screen
        .getAllByRole("menuitemradio")
        .slice(-4)
        .map((o) => o.textContent),
    ).toEqual([expect.stringContaining("Agent default"), "Low", "High", "Max"]);
    fireEvent.click(screen.getByRole("menuitemradio", { name: "Low" }));
    expect(fetchMock.mock.calls[0][0]).toBe("/api/sessions/s1");
    expect(fetchMock.mock.calls[0][1]?.method).toBe("PATCH");
    expect(JSON.parse(String(fetchMock.mock.calls[0][1]?.body))).toEqual({
      effort: "low",
    });
    await waitFor(() =>
      expect(props.onUpdated).toHaveBeenCalledWith({ effort: "low" }),
    );
  });

  it("shows no effort on a model without efforts of its own or its agent's", () => {
    view({ provider: "opencode", model: "qwen", catalog: ownEfforts });
    expect(screen.queryByRole("button", { name: /effort/i })).toBeNull();
  });

  it("hides the model's own efforts from an orchestrator", () => {
    view({
      provider: "opencode",
      model: "deepseek/deepseek-flash",
      catalog: ownEfforts,
      role: "orchestrator",
    });
    expect(screen.queryByRole("button", { name: /^Model:/ })).toBeNull();
    expect(screen.queryByRole("button", { name: /effort/i })).toBeNull();
  });

  it("fixes an orchestrated session's model and effort, the mode still changes", async () => {
    fetchMock.mockResolvedValueOnce(
      json(200, { summary: { model: "claude-opus-5-5", mode: "auto" } }),
    );
    const props = view({
      catalog: withEfforts,
      role: "orchestrator",
      composition: "orchestrated-opencode",
    });
    expect(screen.queryByRole("button", { name: /^Model:/ })).toBeNull();
    expect(screen.queryByRole("button", { name: /effort/i })).toBeNull();
    const model = screen.getByRole("img", {
      name: "Model: Claude Code, Orchestrated",
    });
    expect(model).toHaveTextContent("OR");
    expect(model).toHaveTextContent("Orchestrated");
    fireEvent.click(
      screen.getByRole("button", { name: "Permission mode: Ask" }),
    );
    fireEvent.click(screen.getByRole("menuitemradio", { name: /^Auto/ }));
    expect(JSON.parse(String(fetchMock.mock.calls[0][1]?.body))).toEqual({
      mode: "auto",
    });
    await waitFor(() =>
      expect(props.onUpdated).toHaveBeenCalledWith({ mode: "auto" }),
    );
  });

  it.each(["orchestrated", undefined])(
    "names the Claude mode of an orchestrated session (composition %s)",
    (composition) => {
      view({ catalog: withEfforts, role: "orchestrator", composition });
      const name = en.common.agentOrchestratedClaude;
      const model = screen.getByRole("img", {
        name: `Model: Claude Code, ${name}`,
      });
      expect(model.querySelector(".prov-or")).toHaveTextContent(/^CC/);
      expect(model.textContent).toContain(name);
    },
  );

  it("offers model and effort to a standard session", () => {
    view({ catalog: withEfforts, role: "standard" });
    fireEvent.click(
      screen.getByRole("button", {
        name: "Model: Claude Code, Opus 5.5, effort: Agent default",
      }),
    );
    expect(
      screen.getByRole("menuitemradio", { name: "Medium" }),
    ).toBeInTheDocument();
  });

  it("is read-only for an agent the catalog does not list", () => {
    view({
      provider: "opencode",
      model: "glm",
      catalog: { ...catalog, providers: [] },
    });
    expect(
      screen.getByRole("img", { name: "Model: OpenCode, glm" }),
    ).toBeInTheDocument();
  });
});
