import { fireEvent, render, screen } from "@testing-library/react";

import type { Project, SessionSummary } from "../api/types.gen";
import { resources } from "../i18n/resources";
import { ProjectLauncher } from "./ProjectLauncher";

const en = resources.en.sidebar;

const proj = (id: string, name: string, createdAt: string): Project => ({
  id,
  name,
  repos: [],
  setup: { state: "none", repos: [] },
  createdAt,
  defaultModel: "",
  mcpServerIds: [],
});

const at = (day: number) => `2026-11-${String(day).padStart(2, "0")}T12:00:00Z`;

const projects = [
  proj("pa", "alpha", at(1)),
  proj("pb", "bravo", at(2)),
  proj("pc", "charlie", at(3)),
  proj("pd", "delta", at(4)),
  proj("pe", "echo", at(5)),
  proj("pf", "foxtrot", at(6)),
  proj("pg", "golf", at(7)),
];
// Used: alpha last of all, then golf, foxtrot, echo, delta, charlie; bravo
// never (no session).
const used = new Map([
  ["pa", Date.parse(at(20))],
  ["pg", Date.parse(at(19))],
  ["pf", Date.parse(at(18))],
  ["pe", Date.parse(at(17))],
  ["pd", Date.parse(at(16))],
  ["pc", Date.parse(at(15))],
]);

const s = (over: Partial<SessionSummary>): SessionSummary => ({
  id: "s",
  projectId: "pa",
  title: "t",
  titlePending: false,
  provider: "claude",
  model: "m",
  mode: "auto",
  status: "idle",
  unseen: false,
  repos: ["a"],
  branch: "b",
  backgroundTasks: 0,
  lastActivityAt: at(20),
  createdAt: at(20),
  ...over,
});
const sessions = [
  s({ id: "a1" }),
  s({ id: "a2" }),
  s({ id: "a3", settled: true }),
  s({ id: "d1", projectId: "pd", archivedAt: at(21) }),
];

function renderLauncher(
  over: Partial<Parameters<typeof ProjectLauncher>[0]> = {},
) {
  const props = {
    projects,
    used,
    sessions,
    onPick: vi.fn(),
    onClose: vi.fn(),
    ...over,
  };
  render(<ProjectLauncher {...props} />);
  return props;
}

const input = () => screen.getByRole("combobox", { name: en.launcherLabel });
const names = () =>
  screen.getAllByRole("option").map((o) => o.querySelector(".t")?.textContent);
const activeName = () => {
  const id = input().getAttribute("aria-activedescendant");
  return id
    ? document.getElementById(id)?.querySelector(".t")?.textContent
    : null;
};

describe("ProjectLauncher", () => {
  it("lists Recent, then all projects by name, starting on the initial one", () => {
    renderLauncher({ initialProjectId: "pb" });
    expect(input()).toHaveFocus();
    expect(names()).toEqual([
      "alpha",
      "golf",
      "foxtrot",
      "echo",
      "delta",
      "alpha",
      "bravo",
      "charlie",
      "delta",
      "echo",
      "foxtrot",
      "golf",
    ]);
    // Open sessions: neither shelved nor archived.
    expect(screen.getAllByRole("option")[0]).toHaveTextContent(
      "2 open sessions",
    );
    expect(activeName()).toBe("bravo");
  });

  it("counts a build with its specs as one open session", () => {
    renderLauncher({
      sessions: [
        s({ id: "bld", specId: "spec" }),
        s({ id: "spec", kind: "spec", specApprovedAt: at(19), builtBy: "bld" }),
        s({
          id: "rev",
          kind: "spec",
          revisionOf: "bld",
          revisionSentAt: at(20),
        }),
      ],
    });
    expect(screen.getAllByRole("option")[0]).toHaveTextContent(
      "1 open session",
    );
  });

  it("filters by name in order of last use and picks with Enter", () => {
    const props = renderLauncher();
    fireEvent.change(input(), { target: { value: "L" } });
    expect(names()).toEqual(["alpha", "golf", "delta", "charlie"]);
    fireEvent.keyDown(input(), { key: "ArrowDown" });
    fireEvent.keyDown(input(), { key: "Enter" });
    expect(props.onPick).toHaveBeenCalledWith("pg", undefined);

    fireEvent.change(input(), { target: { value: "zulu" } });
    expect(screen.getByRole("status")).toHaveTextContent(en.launcherNone);
    fireEvent.keyDown(input(), { key: "Enter" });
    expect(props.onPick).toHaveBeenCalledTimes(1);
  });

  const withRepos = (names: string[]) =>
    projects.map((p) =>
      p.id === "pa"
        ? {
            ...p,
            repos: names.map((n) => ({
              id: `r-${n}`,
              fullName: `dev/${n}`,
              defaultBranch: "main",
            })),
          }
        : p,
    );

  it("lists a project's repositories once, below its first line, and picks one or all", () => {
    const props = renderLauncher({
      projects: withRepos(["core", "console", "gateway"]),
    });
    const all = en.launcherAllRepos.replace("{{n}}", "3");
    expect(names().slice(0, 6)).toEqual([
      "alpha",
      "core",
      "console",
      "gateway",
      all,
      "golf",
    ]);
    expect(names().filter((n) => n === "core")).toHaveLength(1);
    fireEvent.click(screen.getByRole("option", { name: `alpha: ${all}` }));
    expect(props.onPick).toHaveBeenLastCalledWith("pa", [
      "r-core",
      "r-console",
      "r-gateway",
    ]);
    // A repository's name alone and Enter start in it.
    fireEvent.change(input(), { target: { value: "gate" } });
    expect(names()).toEqual(["alpha", "gateway"]);
    fireEvent.keyDown(input(), { key: "Enter" });
    expect(props.onPick).toHaveBeenLastCalledWith("pa", ["r-gateway"]);
  });

  it("shows many repositories only where the query finds them", () => {
    renderLauncher({
      projects: withRepos(["a1", "a2", "a3", "a4", "a5", "a6", "gateway"]),
    });
    expect(names().slice(0, 2)).toEqual(["alpha", "golf"]);
    fireEvent.change(input(), { target: { value: "gate" } });
    expect(names()).toEqual(["alpha", "gateway"]);
  });

  it("keeps the active project when a live update reorders Recent", () => {
    const props = {
      projects,
      used,
      sessions,
      onPick: vi.fn(),
      onClose: vi.fn(),
    };
    const { rerender } = render(<ProjectLauncher {...props} />);
    fireEvent.keyDown(input(), { key: "ArrowDown" });
    fireEvent.keyDown(input(), { key: "ArrowDown" });
    expect(activeName()).toBe("foxtrot");
    // echo was just worked in: it moves to the top of Recent.
    const reordered = new Map(used);
    reordered.set("pe", Date.parse(at(25)));
    rerender(<ProjectLauncher {...props} used={reordered} />);
    expect(screen.getAllByRole("option")[0]).toHaveTextContent("echo");
    expect(activeName()).toBe("foxtrot");
  });

  it("keeps the scratch entry when no project matches, made only once moved to", () => {
    const onScratch = vi.fn();
    renderLauncher({ onScratch });
    fireEvent.change(input(), { target: { value: "zulu" } });
    expect(names()).toEqual([en.launcherScratch]);
    // A mistyped name and Enter make no project.
    fireEvent.keyDown(input(), { key: "Enter" });
    expect(onScratch).not.toHaveBeenCalled();
    fireEvent.keyDown(input(), { key: "ArrowUp" });
    fireEvent.keyDown(input(), { key: "Enter" });
    expect(onScratch).toHaveBeenCalledTimes(1);
  });
});
