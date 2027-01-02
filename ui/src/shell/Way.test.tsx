import { fireEvent, render, renderHook, screen } from "@testing-library/react";

import type {
  AgentCatalog,
  SessionRoleEntry,
  SessionSummary,
} from "../api/types.gen";
import { RecapLine, RecapNote } from "./Recap";
import { useWayView, WayRoles } from "./Way";

const EN = String.fromCharCode(0x2002);
const sep = `${EN}·${EN}`;

const s = (over: Partial<SessionSummary>): SessionSummary => ({
  id: "a",
  projectId: "p",
  title: "First",
  titlePending: false,
  provider: "claude",
  model: "claude-opus-5-5",
  mode: "auto",
  status: "idle",
  unseen: false,
  repos: [],
  branch: "b",
  backgroundTasks: 0,
  lastActivityAt: "2026-12-05T08:00:00Z",
  createdAt: "2026-12-04T08:00:00Z",
  ...over,
});

const catalog = {
  modes: ["plan", "auto"],
  providers: [
    {
      provider: "claude",
      available: true,
      capabilities: {},
      models: [
        {
          id: "claude-opus-5-5",
          label: "Opus 5.5",
          spec: true,
          specReviewers: ["DeepSeek Flash", "MiMo-V2.6-Pro"],
        },
        { id: "claude-fable-5-2", label: "Fable 5.2" },
        { id: "claude-sonnet-5-5", label: "Sonnet 5.5" },
      ],
      compositions: [
        {
          id: "orchestrated-opencode",
          available: true,
          orchestrator: { name: "orchestrator", model: "claude-fable-5-2" },
          subagents: [
            { name: "Explore", model: "claude-sonnet-5-5" },
            {
              name: "implementer",
              provider: "opencode",
              session: true,
              model: "deepseek-flash",
            },
            // One entry per model that reads the plan.
            {
              name: "plan-reviewer",
              provider: "opencode",
              session: true,
              model: "deepseek-flash",
            },
            {
              name: "plan-reviewer",
              provider: "opencode",
              session: true,
              model: "mimo-v2.6-pro",
            },
            { name: "code-reviewer", model: "claude-opus-5-5" },
            { name: "acceptance-reviewer", model: "claude-opus-5-5" },
          ],
        },
      ],
    },
    {
      provider: "opencode",
      available: true,
      capabilities: {},
      models: [
        { id: "deepseek-flash", label: "DeepSeek Flash" },
        { id: "mimo-v2.6-pro", label: "MiMo-V2.6-Pro" },
        { id: "glm-6", label: "GLM 6" },
      ],
    },
  ],
} as unknown as AgentCatalog;

const view = (
  over: Partial<SessionSummary>,
  given?: readonly SessionRoleEntry[],
) => renderHook(() => useWayView(s(over), catalog, given)).result.current;

const build = {
  fromSpec: true,
  role: "orchestrator",
  composition: "orchestrated-opencode",
} as const;
// What the server names, on purpose not what the catalog's composition lists:
// another implementer, a reader of the plan that no list names.
const given: SessionRoleEntry[] = [
  {
    name: "orchestrator",
    provider: "claude",
    model: "claude-fable-5-2",
    effort: "high",
    runs: "self",
  },
  {
    name: "Explore",
    provider: "claude",
    model: "claude-sonnet-5-5",
    runs: "subagent",
  },
  {
    name: "implementer",
    provider: "claude",
    model: "claude-opus-5-5",
    effort: "medium",
    runs: "subagent",
  },
  {
    name: "plan-reviewer",
    provider: "opencode",
    model: "deepseek-flash",
    runs: "session",
  },
  {
    name: "plan-reviewer",
    provider: "opencode",
    model: "glm-6",
    runs: "session",
  },
  {
    name: "acceptance-reviewer",
    provider: "claude",
    model: "claude-opus-5-5",
    effort: "high",
    runs: "subagent",
  },
  {
    name: "spec-writer",
    provider: "claude",
    model: "claude-fable-5-2",
    effort: "high",
    runs: "session",
  },
];
// rows are the list's lines as they read.
const rows = (roles: readonly SessionRoleEntry[]) => {
  const { container } = render(<WayRoles roles={view(build, roles)!.roles} />);
  return [...container.querySelectorAll("dl > div")].map(
    (row) =>
      `${row.querySelector("dt")!.textContent}: ${row.querySelector("dd")!.textContent}`,
  );
};

describe("useWayView", () => {
  it("names the way and the model or composition", () => {
    expect(view({ kind: "spec" })?.line).toBe(`Spec${sep}Opus 5.5`);
    // Ad hoc: none, its model stands under the composer.
    expect(view({ kind: "build" })).toBeUndefined();
    expect(view({})).toBeUndefined();
    expect(view({ fromSpec: true })?.line).toBe(`Planned${sep}Opus 5.5`);
    // Forked from its spec: in the spec's worktrees, no parent, the owner's.
    expect(view({ fromSpec: true, worksIn: "spec" })?.line).toBe(
      `Planned${sep}Opus 5.5`,
    );
    expect(
      view({
        fromSpec: true,
        role: "orchestrator",
        composition: "orchestrated-opencode",
      })?.line,
    ).toBe(`Reviewed${sep}DeepSeek`);
    expect(view({ role: "orchestrator" })?.line).toBe(`Reviewed${sep}Claude`);
    expect(
      view({ role: "orchestrator", composition: "orchestrated-next" })?.line,
    ).toBe(`Reviewed${sep}orchestrated-next`);
    expect(view({ parentId: "p", fromSpec: true })).toBeUndefined();
  });

  it("lists the roles the server names, whatever the catalog's composition does", () => {
    expect(rows(given)).toEqual([
      `Orchestrator: Fable 5.2${sep}High${sep}Claude Code`,
      `Explore: Sonnet 5.5${sep}Subagent`,
      `Implementer: Opus 5.5${sep}Medium${sep}Subagent`,
      `Plan reviewer: DeepSeek Flash${sep}OpenCode`,
      `Plan reviewer: GLM 6${sep}OpenCode`,
      `Acceptance: Opus 5.5${sep}High${sep}Subagent`,
      `Spec writer: Fable 5.2${sep}High${sep}Spec session`,
    ]);
  });

  it("notes the implementer's own sessions and shows an unknown role by its name", () => {
    expect(
      rows([
        {
          name: "implementer",
          provider: "opencode",
          model: "deepseek-flash",
          runs: "session",
        },
        {
          name: "test-writer",
          provider: "claude",
          model: "claude-sonnet-5-5",
          effort: "low",
          runs: "subagent",
        },
      ]),
    ).toEqual([
      `Implementer: DeepSeek Flash${sep}OpenCodeown session per unit`,
      `test-writer: Sonnet 5.5${sep}Low${sep}Subagent`,
    ]);
  });

  it("lists a spec's model and its plan reviewers from the catalog", () => {
    expect(view({ kind: "spec" })?.roles).toEqual([
      { name: "Model", model: "Opus 5.5", via: "Claude Code" },
      { name: "Plan reviewer", model: "DeepSeek Flash", via: "OpenCode" },
      { name: "Plan reviewer", model: "MiMo-V2.6-Pro", via: "OpenCode" },
    ]);
  });
});

describe("WayRoles", () => {
  it("lists the roles with their costs, and what no role covers", () => {
    const costs = vi.fn((roles: readonly SessionRoleEntry[]) => ({
      roles: roles.map((r) => (r.name === "implementer" ? "$0.42" : "–")),
      other: "$0.05",
    }));
    const { result } = renderHook(() =>
      useWayView(s(build), catalog, given, costs),
    );
    expect(costs).toHaveBeenLastCalledWith(given);
    const { container } = render(<WayRoles roles={result.current!.roles} />);
    expect(container.querySelectorAll(".way-cost")).toHaveLength(8);
    expect(screen.getByText("Implementer").parentElement).toHaveTextContent(
      /\$0\.42$/,
    );
    expect(container.querySelector("dl")!.lastChild).toHaveTextContent(
      /^OtherAgents without a role\$0\.05$/,
    );
  });
});

describe("the way in the recap", () => {
  const reviewed = (roles?: readonly SessionRoleEntry[]) => view(build, roles);
  const at = "2026-12-18T13:05:00Z";

  it("stands above the time in the note's meta; a click opens the ladder, Escape and a click outside close it", () => {
    render(
      <RecapNote recap={{ text: "Units merged.", at, way: reviewed(given) }} />,
    );
    const button = screen.getByRole("button", {
      name: `Reviewed${sep}DeepSeek`,
    });
    const meta = button.closest(".recap-meta");
    expect(meta?.textContent).toMatch(/^Reviewed.*DeepSeekUpdated/);
    expect(button).toHaveAttribute("aria-expanded", "false");

    fireEvent.click(button);
    const pop = screen.getByRole("group", { name: `Reviewed${sep}DeepSeek` });
    expect(pop).toHaveClass("way-pop");
    expect(pop).toHaveTextContent("yes: Plan up front");
    expect(pop).toHaveTextContent("yes: Plan checkin the spec session");
    expect(pop).toHaveTextContent("yes: Code reviewby a reviewer of its own");
    expect(pop).toHaveTextContent("RolesOrchestratorFable 5.2");

    fireEvent.keyDown(pop, { key: "Escape" });
    expect(screen.queryByRole("group")).toBeNull();
    expect(button).toHaveFocus();

    fireEvent.click(button);
    expect(screen.getByRole("group")).toBeInTheDocument();
    fireEvent.mouseDown(document.body);
    expect(screen.queryByRole("group")).toBeNull();
  });

  it.each([
    ["not read yet", undefined],
    ["empty", []],
  ])("shows no roles and no label for them while they are %s", (_, roles) => {
    render(
      <RecapNote recap={{ text: "Units merged.", at, way: reviewed(roles) }} />,
    );
    fireEvent.click(screen.getByRole("button", { name: /^Reviewed/ }));
    const pop = screen.getByRole("group");
    expect(pop).toHaveTextContent("yes: Plan up front");
    expect(pop).not.toHaveTextContent("Roles");
    expect(pop.querySelector("dl")).toBeNull();
  });

  it("planned on one model: a sentence and the model, no ladder", () => {
    render(
      <RecapNote recap={{ text: "Fixed.", way: view({ fromSpec: true }) }} />,
    );
    fireEvent.click(
      screen.getByRole("button", { name: `Planned${sep}Opus 5.5` }),
    );
    const pop = screen.getByRole("group");
    expect(pop).toHaveTextContent("A code review runs when you ask for one.");
    expect(pop).toHaveTextContent("ModelOpus 5.5");
    expect(pop.querySelector("ul")).toBeNull();
  });

  it("keeps a spec session's ladder", () => {
    render(
      <RecapNote recap={{ text: "Planned.", way: view({ kind: "spec" }) }} />,
    );
    fireEvent.click(screen.getByRole("button", { name: `Spec${sep}Opus 5.5` }));
    const pop = screen.getByRole("group");
    expect(pop).toHaveTextContent("yes: Plan check");
    expect(pop).toHaveTextContent("no: Code review");
  });

  it("is not in the narrow line's band; in its open panel a tap folds the ladder out", () => {
    render(
      <RecapLine recap={{ text: "Units merged.", at, way: reviewed() }} />,
    );
    expect(screen.queryByRole("button", { name: /Reviewed/ })).toBeNull();
    fireEvent.click(screen.getByRole("button", { expanded: false }));
    const way = screen.getByRole("button", { name: `Reviewed${sep}DeepSeek` });
    fireEvent.click(way);
    const detail = screen.getByRole("group", {
      name: `Reviewed${sep}DeepSeek`,
    });
    expect(detail).toHaveClass("way-detail");
    expect(screen.getByRole("region", { name: "Recap" })).toContainElement(
      detail,
    );
  });
});
