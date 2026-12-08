import {
  act,
  fireEvent,
  render,
  screen,
  waitFor,
} from "@testing-library/react";

import type {
  AgentCatalog,
  Effort,
  ModelInfo,
  PermissionMode,
  ProviderInfo,
} from "../api/types.gen";
import {
  aboveCap,
  anyModelLabel,
  choiceKey,
  compositionModels,
  compositionOf,
  defaultAuth,
  defaultChoice,
  defaultEffort,
  defaultMode,
  defaultProject,
  efforts,
  findModel,
  hasOwnEfforts,
  loadCatalog,
  modelLabel,
  parseChoiceKey,
  refreshCatalog,
  resetCatalog,
  taskStoppable,
  toggledMode,
  useCatalog,
  useKnownCatalog,
} from "./catalog";

describe("taskStoppable", () => {
  const inTurn = {
    taskStop: true,
    taskStopInTurn: true,
    autoAsks: true,
    planApproval: true,
    planReadOnly: true,
  };
  const outOfTurn = { ...inTurn, taskStopInTurn: false };

  it("with unknown capabilities, offers it only where every agent acts", () => {
    expect(taskStoppable(undefined, true, "user")).toBe(false);
    expect(taskStoppable(undefined, true, "provider")).toBe(true);
    expect(taskStoppable(undefined, false, undefined)).toBe(true);
  });

  it("offers none without taskStop", () => {
    expect(
      taskStoppable({ ...inTurn, taskStop: false }, false, undefined),
    ).toBe(false);
  });

  it("offers it in any turn with taskStopInTurn", () => {
    expect(taskStoppable(inTurn, true, "user")).toBe(true);
  });

  it("without taskStopInTurn: not in the owner's turn, else yes", () => {
    expect(taskStoppable(outOfTurn, true, "user")).toBe(false);
    expect(taskStoppable(outOfTurn, true, "provider")).toBe(true);
    expect(taskStoppable(outOfTurn, false, undefined)).toBe(true);
  });
});

const claude: ProviderInfo = {
  provider: "claude",
  available: true,
  capabilities: {
    taskStop: true,
    taskStopInTurn: true,
    autoAsks: true,
    planApproval: true,
    planReadOnly: true,
  },
  claudeAuths: ["api_key"],
  models: [
    { id: "opus", label: "Opus" },
    { id: "haiku", label: "Haiku" },
  ],
  defaultModel: "haiku",
};
const catalog: AgentCatalog = { providers: [claude], modes: ["plan", "auto"] };

describe("agent catalog", () => {
  const fetchMock = vi.fn<typeof fetch>();
  beforeEach(() => {
    resetCatalog();
    fetchMock.mockReset();
    vi.stubGlobal("fetch", fetchMock);
  });
  afterEach(() => vi.unstubAllGlobals());

  it("is asked once, again when fresh, and again after a failure", async () => {
    fetchMock.mockImplementation(
      async () => new Response(JSON.stringify(catalog)),
    );
    await loadCatalog();
    await loadCatalog();
    expect(fetchMock).toHaveBeenCalledTimes(1);
    await loadCatalog(true);
    expect(fetchMock).toHaveBeenCalledTimes(2);

    resetCatalog();
    fetchMock.mockResolvedValueOnce(
      new Response(JSON.stringify({ code: "internal" }), { status: 500 }),
    );
    await expect(loadCatalog()).rejects.toThrow();
    await expect(loadCatalog()).resolves.toEqual(catalog);
  });

  it("names a model, or falls back to its id", () => {
    expect(modelLabel(catalog, "claude", "opus")).toBe("Opus");
    expect(modelLabel(catalog, "claude", "x")).toBe("x");
    expect(modelLabel(catalog, "opencode", "opus")).toBe("opus");
    expect(modelLabel(undefined, "claude", "opus")).toBe("opus");
  });

  it("picks the defaults", () => {
    expect(defaultChoice(catalog, {})?.model.id).toBe("haiku");
    expect(defaultChoice(catalog, { model: "opus" })?.model.id).toBe("opus");
    expect(
      defaultChoice(
        { ...catalog, providers: [{ ...claude, defaultModel: "gone" }] },
        {},
      )?.model.id,
    ).toBe("opus");
    expect(
      defaultChoice(
        { ...catalog, providers: [{ ...claude, available: false }] },
        {},
      ),
    ).toBeUndefined();

    // Plan, whatever was used before; without plan the most careful offered.
    expect(defaultMode(catalog)).toBe("plan");
    expect(defaultMode({ ...catalog, modes: ["ask", "plan", "auto"] })).toBe(
      "plan",
    );
    expect(defaultMode({ ...catalog, modes: ["ask", "auto"] })).toBe("ask");
    expect(defaultMode({ ...catalog, modes: [] })).toBeUndefined();

    expect(defaultAuth(claude)).toBe("api_key");
    expect(
      defaultAuth({
        ...claude,
        claudeAuths: ["api_key", "subscription_token"],
      }),
    ).toBe("subscription_token");
    expect(defaultAuth({ ...claude, claudeAuths: undefined })).toBeUndefined();

    const p = (id: string) => ({
      id,
      name: id,
      repos: [],
      setup: { state: "none" as const, repos: [] },
      createdAt: "",
      defaultModel: "",
    });
    const list = [p("a"), p("b"), p("c")];
    // The session on screen first, the remembered one only without it.
    expect(defaultProject(list, { projectId: "c" }, "b")?.id).toBe("b");
    expect(defaultProject(list, { projectId: "c" })?.id).toBe("c");
    expect(defaultProject(list, { projectId: "c" }, "gone")?.id).toBe("c");
    expect(defaultProject(list, { projectId: "x" }, "b")?.id).toBe("b");
    expect(defaultProject(list, {})?.id).toBe("a");
    expect(defaultProject([], {})).toBeUndefined();
  });

  it("tells two providers' models with the same id apart", () => {
    const twin: AgentCatalog = {
      providers: [
        claude,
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
          models: [{ id: "opus", label: "Opus via OpenRouter", via: "x" }],
        },
      ],
      modes: [],
    };
    expect(findModel(twin, "opus")?.provider.provider).toBe("claude");
    expect(findModel(twin, "opus", "opencode")?.model.label).toBe(
      "Opus via OpenRouter",
    );
    expect(findModel(twin, "haiku", "opencode")).toBeUndefined();
    expect(
      defaultChoice(twin, { provider: "opencode", model: "opus" })?.provider
        .provider,
    ).toBe("opencode");
    expect(choiceKey("opencode", "a:b")).toBe("opencode:a:b");
    expect(parseChoiceKey("opencode:a:b")).toEqual({
      provider: "opencode",
      model: "a:b",
    });
    expect(parseChoiceKey("nokey")).toBeUndefined();
  });

  it("begins with the stored defaults before the remembered model", () => {
    const offline: ProviderInfo = {
      provider: "opencode",
      available: false,
      capabilities: {
        taskStop: true,
        taskStopInTurn: false,
        autoAsks: false,
        planApproval: false,
        planReadOnly: false,
      },
      models: [{ id: "sonnet", label: "Sonnet" }],
    };
    const both: AgentCatalog = { ...catalog, providers: [claude, offline] };
    const remembered = { model: "opus" };
    // Project beats owner, owner beats the remembered one.
    expect(
      defaultChoice(both, remembered, { project: "haiku", owner: "opus" })
        ?.model.id,
    ).toBe("haiku");
    expect(
      defaultChoice(both, { model: "haiku" }, { project: "", owner: "opus" })
        ?.model.id,
    ).toBe("opus");
    // Both empty: the remembered one, then the catalog's default.
    expect(
      defaultChoice(both, remembered, { project: "", owner: "" })?.model.id,
    ).toBe("opus");
    expect(defaultChoice(both, {}, { project: "", owner: "" })?.model.id).toBe(
      "haiku",
    );
    // A composition the catalog lacks, a model only an unavailable provider
    // offers, and an unknown id are skipped.
    expect(
      defaultChoice(both, remembered, { project: "orchestrated" })?.model.id,
    ).toBe("opus");
    expect(
      defaultChoice(both, remembered, { project: "sonnet", owner: "sonnet" })
        ?.model.id,
    ).toBe("opus");
    expect(
      defaultChoice(both, {}, { project: "gone", owner: "gone" })?.model.id,
    ).toBe("haiku");
    // Without stored defaults as before.
    expect(defaultChoice(both, remembered)?.model.id).toBe("opus");
    expect(defaultChoice(both, {})?.model.id).toBe("haiku");
  });

  it("gives a stored model two agents offer to the remembered agent", () => {
    const sonnet = { id: "sonnet", label: "Sonnet" };
    const twin: AgentCatalog = {
      ...catalog,
      providers: [
        { ...claude, models: [sonnet] },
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
          models: [sonnet],
        },
      ],
    };
    expect(
      defaultChoice(
        twin,
        { provider: "opencode", model: "other" },
        { project: "sonnet" },
      )?.provider.provider,
    ).toBe("opencode");
    expect(
      defaultChoice(twin, { model: "other" }, { project: "sonnet" })?.provider
        .provider,
    ).toBe("claude");
  });

  it("finds a composition and names a bare model id", () => {
    const composed: AgentCatalog = {
      ...catalog,
      providers: [
        {
          ...claude,
          available: false,
          models: [...claude.models, { id: "sonnet", label: "Sonnet" }],
          compositions: [
            {
              id: "orchestrated",
              available: false,
              orchestrator: { name: "orchestrator", model: "opus" },
              subagents: [{ name: "search", model: "sonnet" }],
            },
          ],
        },
      ],
    };
    expect(compositionOf(composed, "orchestrated")?.orchestrator.model).toBe(
      "opus",
    );
    expect(compositionOf(composed, "gone")).toBeUndefined();
    expect(compositionOf(catalog, "orchestrated")).toBeUndefined();
    expect(compositionOf(undefined, "orchestrated")).toBeUndefined();

    expect(anyModelLabel(composed, "sonnet")).toBe("Sonnet");
    expect(anyModelLabel(composed, "gone")).toBe("gone");
    expect(anyModelLabel(undefined, "opus")).toBe("opus");
  });

  it("picks an available composition like a model", () => {
    const orchestrated = {
      id: "orchestrated",
      available: true,
      orchestrator: { name: "orchestrator", model: "opus" },
      subagents: [
        { name: "explore", model: "sonnet" },
        { name: "implementation", model: "opus" },
        { name: "other", model: "gone" },
      ],
    };
    const withSonnet = {
      ...claude,
      models: [...claude.models, { id: "sonnet", label: "Sonnet" }],
    };
    const composed: AgentCatalog = {
      ...catalog,
      providers: [{ ...withSonnet, compositions: [orchestrated] }],
    };
    const found = findModel(composed, "orchestrated");
    expect(found?.provider.provider).toBe("claude");
    expect(found?.model).toEqual({ id: "orchestrated", label: "orchestrated" });
    expect(found?.composition).toBe(orchestrated);
    const key = choiceKey("claude", "orchestrated");
    const parsed = parseChoiceKey(key);
    expect(
      findModel(composed, parsed?.model, parsed?.provider)?.composition,
    ).toBe(orchestrated);
    expect(findModel(composed, "orchestrated", "opencode")).toBeUndefined();
    // A model is no composition.
    expect(findModel(composed, "opus")?.composition).toBeUndefined();

    // Not an unavailable one, nor one of an unavailable provider.
    const off: AgentCatalog = {
      ...catalog,
      providers: [
        {
          ...withSonnet,
          compositions: [{ ...orchestrated, available: false }],
        },
      ],
    };
    expect(findModel(off, "orchestrated")).toBeUndefined();
    const down: AgentCatalog = {
      ...catalog,
      providers: [
        { ...withSonnet, available: false, compositions: [orchestrated] },
      ],
    };
    expect(findModel(down, "orchestrated")).toBeUndefined();

    // A stored one, the project's or the owner's, is what a start begins
    // with; an unavailable one is skipped.
    expect(
      defaultChoice(composed, { model: "haiku" }, { project: "orchestrated" })
        ?.composition,
    ).toBe(orchestrated);
    expect(
      defaultChoice(composed, { model: "haiku" }, { owner: "orchestrated" })
        ?.composition,
    ).toBe(orchestrated);
    expect(
      defaultChoice(composed, { provider: "claude", model: "orchestrated" })
        ?.composition,
    ).toBe(orchestrated);
    expect(
      defaultChoice(off, { model: "opus" }, { project: "orchestrated" })?.model
        .id,
    ).toBe("opus");

    // A role's own provider names its model, whoever else lists the id.
    expect(
      compositionModels(
        {
          ...composed,
          providers: [
            ...composed.providers,
            {
              ...withSonnet,
              provider: "opencode",
              models: [{ id: "sonnet", label: "Sonnet via OpenCode" }],
            },
          ],
        },
        {
          ...orchestrated,
          subagents: [
            { name: "implementer", provider: "opencode", model: "sonnet" },
          ],
        },
      ),
    ).toEqual(["Opus", "Sonnet via OpenCode"]);
    // Its models' labels, orchestrator first, each once.
    expect(compositionModels(composed, orchestrated)).toEqual([
      "Opus",
      "Sonnet",
      "gone",
    ]);
    expect(compositionModels(undefined, orchestrated)).toEqual([
      "opus",
      "sonnet",
      "gone",
    ]);
  });

  it("offers the efforts with the agent's own first, and picks the default", () => {
    const leveled: ProviderInfo = {
      ...claude,
      efforts: ["low", "high", "max"],
      defaultEffort: "default",
    };
    expect(efforts(leveled)).toEqual(["default", "low", "high", "max"]);
    expect(efforts(claude)).toEqual([]);
    expect(efforts(undefined)).toEqual([]);
    // The remembered one while offered, else the catalog's default.
    expect(defaultEffort(leveled, {})).toBe("default");
    expect(defaultEffort(leveled, { effort: "max" })).toBe("max");
    expect(defaultEffort(leveled, { effort: "xhigh" })).toBe("default");
    expect(defaultEffort({ ...leveled, defaultEffort: "high" }, {})).toBe(
      "high",
    );
    expect(defaultEffort({ ...leveled, defaultEffort: "medium" }, {})).toBe(
      "default",
    );
    expect(defaultEffort(claude, { effort: "max" })).toBeUndefined();
  });

  it("offers a model's own efforts over the provider's", () => {
    const leveled: ProviderInfo = {
      ...claude,
      efforts: ["medium", "xhigh"],
      defaultEffort: "xhigh",
    };
    const own: ModelInfo = {
      id: "m",
      label: "M",
      efforts: ["low", "high", "max"],
      defaultEffort: "default",
    };
    const bare: ModelInfo = { id: "n", label: "N" };
    expect(efforts(leveled, own)).toEqual(["default", "low", "high", "max"]);
    expect(efforts(claude, own)).toEqual(["default", "low", "high", "max"]);
    expect(efforts(leveled, bare)).toEqual(["default", "medium", "xhigh"]);
    expect(efforts(leveled, { ...bare, efforts: [] })).toEqual([
      "default",
      "medium",
      "xhigh",
    ]);
    expect(efforts(claude, bare)).toEqual([]);

    expect(hasOwnEfforts(own)).toBe(true);
    expect(hasOwnEfforts({ ...bare, efforts: [] })).toBe(false);
    expect(hasOwnEfforts(bare)).toBe(false);
    expect(hasOwnEfforts(undefined)).toBe(false);

    // What is remembered for the provider's list does not reach the model.
    expect(defaultEffort(leveled, { effort: "max" }, own)).toBe("default");
    const remembering = (effort: Effort) => ({
      effort: "max" as const,
      modelEfforts: { "claude:m": effort },
    });
    expect(defaultEffort(leveled, remembering("low"), own)).toBe("low");
    expect(defaultEffort(leveled, remembering("xhigh"), own)).toBe("default");
    expect(
      defaultEffort(leveled, remembering("low"), { ...own, id: "other" }),
    ).toBe("default");
    expect(
      defaultEffort(
        leveled,
        { effort: "medium", modelEfforts: { "claude:n": "xhigh" } },
        bare,
      ),
    ).toBe("medium");
    expect(defaultEffort(leveled, {}, { ...own, defaultEffort: "high" })).toBe(
      "high",
    );
    // The model names no default: the agent's own, not the provider's.
    expect(
      defaultEffort(
        { ...leveled, defaultEffort: "low" },
        {},
        { ...own, defaultEffort: undefined },
      ),
    ).toBe("default");
    expect(defaultEffort(claude, { effort: "max" }, bare)).toBeUndefined();
  });

  it("compares modes with the cap in the contract's order", () => {
    expect(aboveCap("auto", "ask")).toBe(true);
    expect(aboveCap("ask", "ask")).toBe(false);
    expect(aboveCap("plan", "ask")).toBe(false);
    expect(aboveCap("auto", undefined)).toBe(false);
    expect(aboveCap("full_access", "ask")).toBe(true);
    expect(aboveCap("auto", "bogus" as PermissionMode)).toBe(false);
    // A catalog of plan and auto under a cap it does not list.
    expect(aboveCap("auto", "accept_edits")).toBe(true);
    expect(aboveCap("plan", "accept_edits")).toBe(false);
    expect(aboveCap("auto", "auto")).toBe(false);
  });

  it("toggles plan and auto, any other mode to plan", () => {
    const all: PermissionMode[] = ["plan", "ask", "accept_edits", "auto"];
    expect(toggledMode("plan", all)).toBe("auto");
    expect(toggledMode("auto", all)).toBe("plan");
    expect(toggledMode("accept_edits", all)).toBe("plan");
    // Not offered, or above the cap: no switch.
    expect(toggledMode("plan", ["plan", "ask"])).toBeUndefined();
    expect(toggledMode("ask", ["ask", "auto"])).toBeUndefined();
    expect(toggledMode("plan", all, "accept_edits")).toBeUndefined();
    expect(toggledMode("auto", all, "accept_edits")).toBe("plan");
  });
});

describe("shared catalog state", () => {
  const fetchMock = vi.fn<typeof fetch>();
  beforeEach(() => {
    resetCatalog();
    fetchMock.mockReset();
    vi.stubGlobal("fetch", fetchMock);
  });
  afterEach(() => vi.unstubAllGlobals());

  function Probe({ id }: { id: string }) {
    const [state, retry] = useCatalog();
    const known = useKnownCatalog();
    return (
      <div data-testid={id}>
        {state.state}
        {known ? ` known:${known.modes.join(",")}` : ""}
        <button type="button" onClick={retry}>
          retry {id}
        </button>
      </div>
    );
  }

  it("lets a load anywhere name the models everywhere", async () => {
    fetchMock.mockResolvedValueOnce(
      new Response(JSON.stringify({ code: "internal" }), { status: 500 }),
    );
    render(
      <>
        <Probe id="a" />
        <Probe id="b" />
      </>,
    );
    await waitFor(() =>
      expect(screen.getByTestId("a")).toHaveTextContent("failed"),
    );
    expect(screen.getByTestId("b")).toHaveTextContent("failed");
    expect(fetchMock).toHaveBeenCalledTimes(1);

    fetchMock.mockResolvedValueOnce(new Response(JSON.stringify(catalog)));
    fireEvent.click(screen.getByRole("button", { name: "retry b" }));
    await waitFor(() =>
      expect(screen.getByTestId("a")).toHaveTextContent(
        "ready known:plan,auto",
      ),
    );

    // A refresh that fails keeps the known catalog naming models.
    fetchMock.mockResolvedValueOnce(
      new Response(JSON.stringify({ code: "internal" }), { status: 500 }),
    );
    act(() => refreshCatalog());
    await waitFor(() =>
      expect(screen.getByTestId("a")).toHaveTextContent(
        "failed known:plan,auto",
      ),
    );
  });
});
