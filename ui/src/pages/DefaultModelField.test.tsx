import { act, fireEvent, render, screen, within } from "@testing-library/react";

import type { AgentCatalog } from "../api/types.gen";
import { resetCatalog } from "../composer/catalog";
import { resources } from "../i18n/resources";
import {
  CompositionList,
  DefaultModelSelect,
  useDefaultModelLabel,
} from "./DefaultModelField";

const en = resources.en.settings;
const common = resources.en.common;

const catalog: AgentCatalog = {
  modes: ["plan", "auto"],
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
            // A role run on several models: one entry each.
            {
              name: "plan-reviewer",
              provider: "opencode",
              session: true,
              model: "deepseek-chat",
            },
            { name: "plan-reviewer", model: "sonnet" },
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
        steer: false,
      },
      models: [
        { id: "deepseek-chat", label: "DeepSeek Chat" },
        // Listed by claude already: not offered twice.
        { id: "sonnet", label: "Sonnet again" },
      ],
    },
  ],
};

async function renderField(value: string, onChange = vi.fn()) {
  vi.stubGlobal(
    "fetch",
    vi.fn(async () => new Response(JSON.stringify(catalog), { status: 200 })),
  );
  await act(async () =>
    render(
      <>
        <label htmlFor="dm">Default</label>
        <DefaultModelSelect
          id="dm"
          noneLabel="None"
          value={value}
          onChange={onChange}
        />
        <CompositionList value={value} />
      </>,
    ),
  );
  return onChange;
}

const select = () => screen.getByLabelText("Default");

beforeEach(() => {
  resetCatalog();
});

afterEach(() => {
  vi.unstubAllGlobals();
});

describe("DefaultModelSelect", () => {
  it("offers none, each provider's models (model, then agent), then the compositions", async () => {
    const onChange = await renderField("");
    const sep = `${String.fromCharCode(0x2002)}·${String.fromCharCode(0x2002)}`;
    expect(
      within(select())
        .getAllByRole("option")
        .map((o) => [o.getAttribute("value"), o.textContent]),
    ).toEqual([
      ["", "None"],
      ["opus", `Opus${sep}${common.agentClaude}`],
      ["sonnet", `Sonnet${sep}${common.agentClaude}`],
      [
        "deepseek-chat",
        `DeepSeek Chat${sep}${common.agentOpencode} (not available)`,
      ],
      ["orchestrated", common.agentOrchestratedClaude],
    ]);
    // No agent groups: the order model, then agent, is the options' own.
    expect(select().querySelector("optgroup")).toBeNull();
    fireEvent.change(select(), { target: { value: "deepseek-chat" } });
    expect(onChange).toHaveBeenCalledWith("deepseek-chat");
  });

  it("keeps a stored value the catalog does not know", async () => {
    await renderField("gone-model");
    expect(select()).toHaveValue("gone-model");
  });

  it("names a stored model in its label as its option does", async () => {
    function Label({ value }: { value: string }) {
      const label = useDefaultModelLabel()(value, "None");
      return <output aria-label={`label:${value}`}>{label}</output>;
    }
    await renderField("");
    const values = ["", "opus", "deepseek-chat", "orchestrated"];
    render(
      <>
        {values.map((v) => (
          <Label key={v} value={v} />
        ))}
      </>,
    );
    const options = within(select()).getAllByRole("option");
    for (const v of values) {
      const option = options.find((o) => o.getAttribute("value") === v);
      expect(screen.getByLabelText(`label:${v}`).textContent).toBe(
        option?.textContent,
      );
    }
  });

  it("shows a chosen composition's models, read-only, a role once per model", async () => {
    const errors = vi.spyOn(console, "error").mockImplementation(() => {});
    await renderField("orchestrated");
    const list = within(screen.getByLabelText(en.compositionLabel));
    expect(list.getAllByRole("definition").map((x) => x.textContent)).toEqual([
      "Opus, effort High",
      "Sonnet",
      "Opus, effort Extra high",
      "DeepSeek Chat",
      "Sonnet",
    ]);
    expect(list.getAllByText("plan-reviewer")).toHaveLength(2);
    // No duplicate React keys for the role named twice.
    expect(errors).not.toHaveBeenCalled();
    errors.mockRestore();
  });
});
