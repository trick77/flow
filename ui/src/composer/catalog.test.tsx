import {
  act,
  fireEvent,
  render,
  screen,
  waitFor,
} from "@testing-library/react";

import type {
  AgentCatalog,
  PermissionMode,
  ProviderInfo,
} from "../api/types.gen";
import {
  aboveCap,
  defaultAuth,
  defaultChoice,
  defaultEffort,
  defaultMode,
  defaultProject,
  efforts,
  loadCatalog,
  refreshCatalog,
  resetCatalog,
  taskStoppable,
  toggledMode,
  useCatalog,
  useKnownCatalog,
} from "./catalog";

it("taskStoppable: without taskStopInTurn not in the owner's turn, else yes", () => {
  const inTurn = {
    taskStop: true,
    taskStopInTurn: true,
    autoAsks: true,
    planApproval: true,
    steer: true,
  };
  const outOfTurn = { ...inTurn, taskStopInTurn: false };
  expect(taskStoppable(undefined, true, "user")).toBe(false);
  expect(taskStoppable({ ...inTurn, taskStop: false }, false, undefined)).toBe(
    false,
  );
  expect(taskStoppable(inTurn, true, "user")).toBe(true);
  expect(taskStoppable(outOfTurn, true, "user")).toBe(false);
  expect(taskStoppable(outOfTurn, true, "provider")).toBe(true);
  expect(taskStoppable(outOfTurn, false, undefined)).toBe(true);
});

const claude: ProviderInfo = {
  provider: "claude",
  available: true,
  capabilities: {
    taskStop: true,
    taskStopInTurn: true,
    autoAsks: true,
    planApproval: true,
    steer: true,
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

  it("picks the defaults", () => {
    expect(defaultChoice(catalog, {})?.model.id).toBe("haiku");
    expect(defaultChoice(catalog, { model: "opus" })?.model.id).toBe("opus");
    expect(
      defaultChoice(
        { ...catalog, providers: [{ ...claude, available: false }] },
        {},
      ),
    ).toBeUndefined();

    // Plan, whatever was used before; without plan the most careful offered.
    expect(defaultMode(catalog)).toBe("plan");
    expect(defaultMode({ ...catalog, modes: ["auto"] })).toBe("auto");

    expect(
      defaultAuth({
        ...claude,
        claudeAuths: ["api_key", "subscription_token"],
      }),
    ).toBe("subscription_token");

    const p = (id: string) => ({
      id,
      name: id,
      repos: [],
      setup: { state: "none" as const, repos: [] },
      createdAt: "",
      defaultModel: "",
      mergeGuard: true,
    });
    const list = [p("a"), p("b"), p("c")];
    // The session on screen first, the remembered one only without it.
    expect(defaultProject(list, { projectId: "c" }, "b")?.id).toBe("b");
    expect(defaultProject(list, { projectId: "c" })?.id).toBe("c");
    expect(defaultProject(list, {})?.id).toBe("a");
  });

  it("begins with the stored defaults before the remembered model", () => {
    const remembered = { model: "opus" };
    // Project beats owner, owner beats the remembered one.
    expect(
      defaultChoice(catalog, remembered, { project: "haiku", owner: "opus" })
        ?.model.id,
    ).toBe("haiku");
    expect(
      defaultChoice(catalog, { model: "haiku" }, { project: "", owner: "opus" })
        ?.model.id,
    ).toBe("opus");
    // Both empty: the remembered one.
    expect(
      defaultChoice(catalog, remembered, { project: "", owner: "" })?.model.id,
    ).toBe("opus");
  });

  it("offers the efforts with the agent's own first, and picks the default", () => {
    const leveled: ProviderInfo = {
      ...claude,
      efforts: ["low", "high", "max"],
      defaultEffort: "default",
    };
    expect(efforts(leveled)).toEqual(["default", "low", "high", "max"]);
    expect(efforts(claude)).toEqual([]);
    // The remembered one while offered, else the catalog's default.
    expect(defaultEffort(leveled, {})).toBe("default");
    expect(defaultEffort(leveled, { effort: "max" })).toBe("max");
    expect(defaultEffort(leveled, { effort: "xhigh" })).toBe("default");
  });

  it("compares modes with the cap, and toggles plan and auto", () => {
    expect(aboveCap("auto", "plan")).toBe(true);
    expect(aboveCap("plan", "plan")).toBe(false);
    expect(aboveCap("auto", undefined)).toBe(false);
    const all: PermissionMode[] = ["plan", "auto"];
    expect(toggledMode("plan", all)).toBe("auto");
    expect(toggledMode("auto", all)).toBe("plan");
    expect(toggledMode("plan", all, "plan")).toBeUndefined();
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
