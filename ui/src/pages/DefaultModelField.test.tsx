import { act, fireEvent, render, screen, within } from "@testing-library/react";

import type { AgentCatalog } from "../api/types.gen";
import { resetCatalog } from "../composer/catalog";
import { resources } from "../i18n/resources";
import { DefaultModelField, DefaultModelSelect } from "./DefaultModelField";

const en = resources.en.settings;
const common = resources.en.common;

const catalog: AgentCatalog = {
  modes: ["plan", "ask"],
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
        { id: "opus", label: "Opus" },
        { id: "sonnet", label: "Sonnet" },
      ],
      compositions: [
        {
          id: "orchestrated",
          available: true,
          orchestrator: { name: "orchestrator", model: "opus", effort: "high" },
          subagents: [
            { name: "explore", model: "sonnet" },
            { name: "implementation", model: "opus", effort: "xhigh" },
          ],
        },
      ],
    },
    {
      provider: "opencode",
      available: false,
      capabilities: {
        taskStop: true,
        taskStopInTurn: false,
        autoAsks: false,
        planApproval: false,
        planReadOnly: false,
      },
      models: [
        { id: "deepseek-chat", label: "DeepSeek Chat" },
        // Listed by claude already: not offered twice.
        { id: "sonnet", label: "Sonnet again" },
      ],
    },
  ],
};

function serveCatalog(c: AgentCatalog = catalog) {
  vi.stubGlobal(
    "fetch",
    vi.fn(async (input: RequestInfo | URL) => {
      const url = String(input);
      if (url === "/api/agents") {
        return new Response(JSON.stringify(c), { status: 200 });
      }
      throw new Error("unexpected " + url);
    }),
  );
}

async function renderField(value: string, onChange = vi.fn()) {
  const view = await act(async () =>
    render(
      <DefaultModelField
        id="dm"
        label="Default"
        hint="Pick one"
        noneLabel="None"
        value={value}
        onChange={onChange}
      />,
    ),
  );
  return { onChange, view };
}

const select = () => screen.getByLabelText("Default");

beforeEach(() => {
  resetCatalog();
});

afterEach(() => {
  vi.unstubAllGlobals();
});

describe("DefaultModelField", () => {
  it("offers none, each provider's models in a group, then the compositions", async () => {
    serveCatalog();
    await renderField("");
    const s = select();
    expect(s).toHaveAttribute("aria-describedby", "dm-hint");
    expect(screen.getByText("Pick one")).toHaveAttribute("id", "dm-hint");
    expect(
      within(s)
        .getAllByRole("option")
        .map((o) => [o.getAttribute("value"), o.textContent]),
    ).toEqual([
      ["", "None"],
      ["opus", "Opus"],
      ["sonnet", "Sonnet"],
      ["deepseek-chat", "DeepSeek Chat (not available)"],
      ["orchestrated", common.agentOrchestratedClaude],
    ]);
    const groups = within(s).getAllByRole("group");
    expect(groups.map((g) => g.getAttribute("label"))).toEqual([
      "Claude Code",
      "OpenCode",
    ]);
    expect(
      within(groups[1])
        .getAllByRole("option")
        .map((o) => o.getAttribute("value")),
    ).toEqual(["deepseek-chat"]);
    expect(screen.queryByRole("definition")).toBeNull();
  });

  it("says when a composition is not available", async () => {
    const c = structuredClone(catalog);
    c.providers[0].available = false;
    c.providers[0].compositions![0].available = false;
    serveCatalog(c);
    await renderField("");
    const texts = within(select())
      .getAllByRole("option")
      .map((o) => o.textContent);
    expect(texts).toContain("Opus (not available)");
    expect(texts).toContain(
      `${common.agentOrchestratedClaude} (not available)`,
    );
  });

  it("names the compositions as the model menu does", async () => {
    const c = structuredClone(catalog);
    const [first] = c.providers[0].compositions!;
    c.providers[0].compositions = [
      first,
      { ...first, id: "orchestrated-opencode" },
      { ...first, id: "later" },
    ];
    serveCatalog(c);
    await renderField("orchestrated-opencode");
    expect(select()).toHaveValue("orchestrated-opencode");
    expect(
      within(select())
        .getAllByRole("option")
        .slice(-3)
        .map((o) => [o.getAttribute("value"), o.textContent]),
    ).toEqual([
      ["orchestrated", common.agentOrchestratedClaude],
      ["orchestrated-opencode", common.agentOrchestrated],
      ["later", "Orchestrated later"],
    ]);
  });

  it("keeps a stored value the catalog does not know", async () => {
    serveCatalog();
    await renderField("gone-model");
    const s = select();
    expect(s).toHaveValue("gone-model");
    expect(
      within(s).getByRole("option", {
        name: "gone-model (not in the catalog)",
      }),
    ).toBeInTheDocument();
  });

  it("keeps the stored value while the catalog has not loaded", async () => {
    vi.stubGlobal(
      "fetch",
      vi.fn(() => new Promise<Response>(() => {})),
    );
    await renderField("opus");
    expect(select()).toHaveValue("opus");
    expect(
      within(select()).getByRole("option", { name: "opus" }),
    ).toBeInTheDocument();
    expect(screen.queryByText(/not in the catalog/)).toBeNull();
  });

  it("names a role's model as the role's provider does", async () => {
    const c = structuredClone(catalog);
    c.providers[0].compositions![0].subagents[0].provider = "opencode";
    serveCatalog(c);
    await renderField("orchestrated");
    expect(
      within(screen.getByLabelText(en.compositionLabel))
        .getAllByRole("definition")
        .map((x) => x.textContent),
    ).toEqual(["Opus, effort High", "Sonnet again", "Opus, effort Extra high"]);
  });

  it("shows a chosen composition's models, read-only", async () => {
    serveCatalog();
    await renderField("orchestrated");
    const dl = screen.getByLabelText(en.compositionLabel);
    expect(
      within(dl)
        .getAllByRole("term")
        .map((x) => x.textContent),
    ).toEqual([en.roleOrchestrator, "explore", "implementation"]);
    expect(
      within(dl)
        .getAllByRole("definition")
        .map((x) => x.textContent),
    ).toEqual(["Opus, effort High", "Sonnet", "Opus, effort Extra high"]);
    // A start can pick the composition: no note says it cannot.
    expect(
      [...document.querySelectorAll(".hint")].map((x) => x.textContent),
    ).toEqual(["Pick one"]);
  });

  it("calls a model available when any available provider offers it", async () => {
    // The unavailable provider lists it first and keeps the group; a start
    // still gets it from the available one.
    serveCatalog({
      modes: ["plan"],
      providers: [
        {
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
        },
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
            { id: "sonnet", label: "Sonnet" },
            { id: "opus", label: "Opus" },
          ],
        },
      ],
    });
    await renderField("");
    const groups = within(select()).getAllByRole("group");
    expect(
      within(groups[0])
        .getAllByRole("option")
        .map((o) => o.textContent),
    ).toEqual(["Sonnet"]);
    expect(
      within(groups[1])
        .getAllByRole("option")
        .map((o) => o.textContent),
    ).toEqual(["Opus"]);
  });

  it("renders the select alone, without hint or composition list", async () => {
    serveCatalog();
    const onChange = vi.fn();
    await act(async () => {
      render(
        <DefaultModelSelect
          aria-label="Model"
          noneLabel="None"
          value="orchestrated"
          onChange={onChange}
        />,
      );
    });
    const s = screen.getByRole("combobox", { name: "Model" });
    expect(s).toHaveClass("input", "select");
    expect(s).toHaveValue("orchestrated");
    expect(
      within(s)
        .getAllByRole("option")
        .map((o) => o.getAttribute("value")),
    ).toEqual(["", "opus", "sonnet", "deepseek-chat", "orchestrated"]);
    expect(screen.queryByLabelText(en.compositionLabel)).toBeNull();
    expect(document.querySelector(".hint")).toBeNull();
    fireEvent.change(s, { target: { value: "opus" } });
    expect(onChange).toHaveBeenCalledWith("opus");
  });

  it("hands the bare model id to onChange", async () => {
    serveCatalog();
    const { onChange } = await renderField("");
    fireEvent.change(select(), { target: { value: "deepseek-chat" } });
    expect(onChange).toHaveBeenCalledWith("deepseek-chat");
  });
});
