import { fireEvent, render, renderHook, screen } from "@testing-library/react";

import type { AgentCatalog, SessionSummary } from "../api/types.gen";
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
      ],
    },
  ],
} as unknown as AgentCatalog;

const view = (over: Partial<SessionSummary>) =>
  renderHook(() => useWayView(s(over), catalog)).result.current;

describe("useWayView", () => {
  it("names the way and the model or composition", () => {
    expect(view({ kind: "spec" })?.line).toBe(`Spec${sep}Opus 5.5`);
    expect(view({ kind: "build" })?.line).toBe(`Ad hoc${sep}Opus 5.5`);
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

  it("lists a composition's roles with their models, and a spec's plan reviewer", () => {
    expect(
      view({
        fromSpec: true,
        role: "orchestrator",
        model: "claude-fable-5-2",
        composition: "orchestrated-opencode",
      })?.roles,
    ).toEqual([
      {
        name: "Orchestrator",
        model: "Fable 5.2",
        via: "Claude Code",
        note: undefined,
      },
      {
        name: "Explore",
        model: "Sonnet 5.5",
        via: "subagent",
        note: undefined,
      },
      {
        name: "Implementer",
        model: "DeepSeek Flash",
        via: "OpenCode",
        note: "own session per unit",
      },
      {
        name: "Plan reviewer",
        model: "DeepSeek Flash",
        via: "OpenCode",
        note: "own session per unit",
      },
      {
        name: "Plan reviewer",
        model: "MiMo-V2.6-Pro",
        via: "OpenCode",
        note: "own session per unit",
      },
      {
        name: "Code review",
        model: "Opus 5.5",
        via: "subagent",
        note: undefined,
      },
      {
        name: "Acceptance",
        model: "Opus 5.5",
        via: "subagent",
        note: undefined,
      },
    ]);
    expect(view({ kind: "spec" })?.roles).toEqual([
      { name: "Model", model: "Opus 5.5", via: "Claude Code" },
      { name: "Plan reviewer", model: "DeepSeek Flash", via: "OpenCode" },
      { name: "Plan reviewer", model: "MiMo-V2.6-Pro", via: "OpenCode" },
    ]);
  });

  it("shows every plan reviewer of a composition in its detail", () => {
    render(
      <RecapNote
        recap={{
          way: view({
            fromSpec: true,
            role: "orchestrator",
            composition: "orchestrated-opencode",
          }),
        }}
      />,
    );
    fireEvent.click(
      screen.getByRole("button", { name: `Reviewed${sep}DeepSeek` }),
    );
    const reviewers = screen
      .getAllByText("Plan reviewer")
      .map((dt) => dt.nextElementSibling?.querySelector(".way-model"));
    expect(reviewers.map((m) => m?.textContent)).toEqual([
      "DeepSeek Flash",
      "MiMo-V2.6-Pro",
    ]);
  });
});

describe("WayRoles", () => {
  it("lists the roles with their costs, and what no role covers", () => {
    const { result } = renderHook(() =>
      useWayView(
        s({
          fromSpec: true,
          role: "orchestrator",
          composition: "orchestrated-opencode",
        }),
        catalog,
        (roles) => ({
          roles: roles.map((r) => (r.name === "implementer" ? "$0.42" : "–")),
          other: "$0.05",
          specWriter: { cost: "$2.36", model: "claude-opus-5-5" },
        }),
      ),
    );
    const { container } = render(<WayRoles roles={result.current!.roles} />);
    expect(container.querySelectorAll(".way-cost")).toHaveLength(9);
    expect(screen.getByText("Spec writer").parentElement).toHaveTextContent(
      /^Spec writerOpus 5\.5\s·\sspec session\$2\.36$/,
    );
    expect(screen.getByText("Implementer").parentElement).toHaveTextContent(
      /\$0\.42$/,
    );
    expect(screen.getByText("Other").parentElement).toHaveTextContent(
      "Otheragents without a role$0.05",
    );
  });
});

describe("the way in the recap", () => {
  const reviewed = () =>
    view({
      fromSpec: true,
      role: "orchestrator",
      composition: "orchestrated-opencode",
    });
  const at = "2026-12-18T13:05:00Z";

  it("stands above the time in the note's meta; a click opens the ladder, Escape and a click outside close it", () => {
    render(
      <RecapNote recap={{ text: "Units merged.", at, way: reviewed() }} />,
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
    expect(pop).toHaveTextContent("ImplementerDeepSeek Flash");

    fireEvent.keyDown(pop, { key: "Escape" });
    expect(screen.queryByRole("group")).toBeNull();
    expect(button).toHaveFocus();

    fireEvent.click(button);
    expect(screen.getByRole("group")).toBeInTheDocument();
    fireEvent.mouseDown(document.body);
    expect(screen.queryByRole("group")).toBeNull();
  });

  it("marks what an ad hoc build lacks", () => {
    render(<RecapNote recap={{ text: "Fixed.", way: view({}) }} />);
    fireEvent.click(
      screen.getByRole("button", { name: `Ad hoc${sep}Opus 5.5` }),
    );
    const pop = screen.getByRole("group");
    expect(pop).toHaveTextContent("no: Plan up front");
    expect(pop).toHaveTextContent("no: Plan check");
    expect(pop).toHaveTextContent("no: Code review");
  });

  it("stands alone on the column's top before the first recap", () => {
    const { container } = render(<RecapNote recap={{ way: reviewed() }} />);
    expect(container.querySelector(".recap-way-only")).not.toBeNull();
    expect(container.querySelector(".recap-note")).toBeNull();
    expect(
      screen.getByRole("button", { name: `Reviewed${sep}DeepSeek` }),
    ).toBeInTheDocument();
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

  it("renders nothing without a recap or a way", () => {
    const { container } = render(<RecapNote recap={{}} />);
    expect(container).toBeEmptyDOMElement();
  });
});
