import {
  cleanup,
  fireEvent,
  render,
  screen,
  within,
} from "@testing-library/react";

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
  mergeGuard: true,
});

const at = (day: number) => `2026-11-${String(day).padStart(2, "0")}T12:00:00Z`;

// Created on days 1 to 7: by last use g, f, e, d, c, b, a.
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
  // Children count for nothing, whatever their main session is.
  s({ id: "a4", status: "done", parentId: "a3" }),
  s({ id: "a5", status: "working", parentId: "a1" }),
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
// The groups of the listbox, by their headings.
const groupNames = () =>
  screen
    .queryAllByRole("group")
    .map(
      (g) =>
        document.getElementById(g.getAttribute("aria-labelledby") ?? "")
          ?.textContent,
    );
const names = () =>
  screen.getAllByRole("option").map((o) => o.querySelector(".t")?.textContent);
const activeName = () => {
  const id = input().getAttribute("aria-activedescendant");
  return id
    ? document.getElementById(id)?.querySelector(".t")?.textContent
    : null;
};

describe("ProjectLauncher", () => {
  it("lists Recent, then all projects by name, the recent ones again", () => {
    renderLauncher();
    expect(
      screen.getByRole("dialog", { name: en.launcherLabel }),
    ).toBeVisible();
    expect(input()).toHaveFocus();
    expect(input()).toHaveAttribute("placeholder", en.launcherPlaceholder);
    expect(groupNames()).toEqual([en.launcherRecent, en.launcherAll]);
    // Each group holds its own options: listbox > group > option.
    const [recent, all] = screen.getAllByRole("group");
    expect(within(recent).getAllByRole("option")).toHaveLength(5);
    expect(within(all).getAllByRole("option")).toHaveLength(7);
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
    const alpha = screen.getAllByRole("option")[0];
    expect(alpha).toHaveTextContent("2 open sessions");
    const delta = screen.getAllByRole("option")[4];
    expect(delta.querySelector(".d")).toBeNull();
  });

  it("starts on the initial project's option, else the first", () => {
    renderLauncher({ initialProjectId: "pb" });
    expect(activeName()).toBe("bravo");
    expect(screen.getAllByRole("option")[6]).toHaveClass("active");
  });

  it("starts on the first option without an initial project", () => {
    renderLauncher();
    expect(activeName()).toBe("alpha");
    expect(screen.getAllByRole("option")[0]).toHaveAttribute(
      "aria-selected",
      "true",
    );
  });

  it("filters by name in order of last use, no headings", () => {
    const props = renderLauncher({ initialProjectId: "pc" });
    fireEvent.change(input(), { target: { value: "L" } });
    expect(groupNames()).toEqual([]);
    expect(names()).toEqual(["alpha", "golf", "delta", "charlie"]);
    expect(activeName()).toBe("alpha");
    fireEvent.keyDown(input(), { key: "ArrowDown" });
    fireEvent.keyDown(input(), { key: "Enter" });
    expect(props.onPick).toHaveBeenCalledWith("pg");

    fireEvent.change(input(), { target: { value: "zulu" } });
    expect(screen.queryAllByRole("option")).toHaveLength(0);
    expect(screen.getByRole("status")).toHaveTextContent(en.launcherNone);
    fireEvent.keyDown(input(), { key: "Enter" });
    expect(props.onPick).toHaveBeenCalledTimes(1);
  });

  it("wraps around with the arrow keys", () => {
    renderLauncher();
    fireEvent.keyDown(input(), { key: "ArrowUp" });
    expect(screen.getAllByRole("option")[11]).toHaveClass("active");
    expect(activeName()).toBe("golf");
    fireEvent.keyDown(input(), { key: "ArrowDown" });
    expect(screen.getAllByRole("option")[0]).toHaveClass("active");
    fireEvent.keyDown(input(), { key: "ArrowDown" });
    expect(activeName()).toBe("golf");
    expect(screen.getAllByRole("option")[1]).toHaveClass("active");
  });

  it("picks the active option with Enter, not while composing", () => {
    const props = renderLauncher({ initialProjectId: "pe" });
    fireEvent.keyDown(input(), { key: "Enter", isComposing: true });
    expect(props.onPick).not.toHaveBeenCalled();
    fireEvent.keyDown(input(), { key: "Enter" });
    expect(props.onPick).toHaveBeenCalledWith("pe");
  });

  it("closes on Escape without letting it through, and on Tab", () => {
    const outer = vi.fn();
    const onClose = vi.fn();
    render(
      <div onKeyDown={outer}>
        <ProjectLauncher
          projects={projects}
          used={used}
          sessions={sessions}
          onPick={vi.fn()}
          onClose={onClose}
        />
      </div>,
    );
    fireEvent.keyDown(input(), { key: "Escape" });
    expect(onClose).toHaveBeenCalledTimes(1);
    expect(outer).not.toHaveBeenCalled();
    fireEvent.keyDown(input(), { key: "Tab" });
    expect(onClose).toHaveBeenCalledTimes(2);
  });

  it("lists in Recent only projects with sessions", () => {
    renderLauncher({ used: new Map([["pb", Date.parse(at(20))]]) });
    expect(groupNames()).toEqual([en.launcherRecent, en.launcherAll]);
    const [recent] = screen.getAllByRole("group");
    expect(
      within(recent)
        .getAllByRole("option")
        .map((o) => o.querySelector(".t")?.textContent),
    ).toEqual(["bravo"]);
  });

  it("leaves Recent out when no project has sessions, or there are few", () => {
    renderLauncher({ used: new Map() });
    expect(groupNames()).toEqual([en.launcherAll]);
    expect(names()).toHaveLength(7);
    cleanup();
    renderLauncher({ projects: projects.slice(0, 5) });
    expect(groupNames()).toEqual([en.launcherAll]);
    expect(names()).toEqual(["alpha", "bravo", "charlie", "delta", "echo"]);
  });

  it("leaves a scratch project out of Recent, lists it in All and a query", () => {
    const scratch = {
      ...proj("ps", "scratch", at(8)),
      kind: "scratch" as const,
    };
    const withScratch = [...projects, scratch];
    const usedScratch = new Map([...used, ["ps", Date.parse(at(25))]]);
    renderLauncher({ projects: withScratch, used: usedScratch });
    expect(groupNames()).toEqual([en.launcherRecent, en.launcherAll]);
    const [recent, all] = screen.getAllByRole("group");
    const inGroup = (g: HTMLElement) =>
      within(g)
        .getAllByRole("option")
        .map((o) => o.querySelector(".t")?.textContent);
    expect(inGroup(recent)).toEqual([
      "alpha",
      "golf",
      "foxtrot",
      "echo",
      "delta",
    ]);
    expect(inGroup(all)).toContain("scratch");
    fireEvent.change(input(), { target: { value: "scra" } });
    expect(names()).toEqual(["scratch"]);
  });

  it("counts only standard projects toward Recent's threshold", () => {
    const scratch = {
      ...proj("ps", "scratch", at(8)),
      kind: "scratch" as const,
    };
    const usedScratch = new Map([...used, ["ps", Date.parse(at(25))]]);
    // 5 standard + 1 scratch: no Recent.
    renderLauncher({
      projects: [...projects.slice(0, 5), scratch],
      used: usedScratch,
    });
    expect(groupNames()).toEqual([en.launcherAll]);
    expect(names()).toHaveLength(6);
    cleanup();
    // 6 standard + 1 used scratch: Recent without it.
    renderLauncher({
      projects: [...projects.slice(0, 6), scratch],
      used: usedScratch,
    });
    expect(groupNames()).toEqual([en.launcherRecent, en.launcherAll]);
    const [recent] = screen.getAllByRole("group");
    expect(
      within(recent)
        .getAllByRole("option")
        .map((o) => o.querySelector(".t")?.textContent),
    ).toEqual(["alpha", "foxtrot", "echo", "delta", "charlie"]);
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
    expect(screen.getAllByRole("option")[3]).toHaveClass("active");
    // A query starts on the first option again.
    fireEvent.change(input(), { target: { value: "o" } });
    expect(screen.getAllByRole("option")[0]).toHaveClass("active");
  });

  it("follows the pointer and picks on click", () => {
    const props = renderLauncher();
    const options = screen.getAllByRole("option");
    fireEvent.mouseMove(options[8]);
    expect(options[8]).toHaveClass("active");
    expect(activeName()).toBe("delta");
    fireEvent.click(options[7]);
    expect(props.onPick).toHaveBeenCalledWith("pc");
  });

  it("offers a scratch project only with onScratch, after the projects", () => {
    renderLauncher();
    expect(screen.queryByText(en.launcherScratch)).toBeNull();
    cleanup();
    const onScratch = vi.fn();
    const props = renderLauncher({ onScratch });
    expect(names()).toHaveLength(13);
    const entry = screen.getByRole("option", {
      name: new RegExp(en.launcherScratch),
    });
    expect(entry).toBe(screen.getAllByRole("option")[12]);
    expect(entry).toHaveTextContent(en.launcherScratchHint);
    expect(activeName()).toBe("alpha");

    // Down from the last project reaches it, Enter makes it.
    for (let i = 0; i < 12; i++) {
      fireEvent.keyDown(input(), { key: "ArrowDown" });
    }
    expect(activeName()).toBe(en.launcherScratch);
    expect(entry).toHaveAttribute("aria-selected", "true");
    fireEvent.keyDown(input(), { key: "Enter" });
    expect(onScratch).toHaveBeenCalledTimes(1);
    // Round to the first project, and back with Up.
    fireEvent.keyDown(input(), { key: "ArrowDown" });
    expect(activeName()).toBe("alpha");
    fireEvent.keyDown(input(), { key: "ArrowUp" });
    expect(activeName()).toBe(en.launcherScratch);

    fireEvent.click(entry);
    expect(onScratch).toHaveBeenCalledTimes(2);
    expect(props.onPick).not.toHaveBeenCalled();
  });

  it("keeps the scratch entry when no project matches, active once moved to", () => {
    const onScratch = vi.fn();
    renderLauncher({ onScratch });
    fireEvent.change(input(), { target: { value: "zulu" } });
    expect(screen.getByRole("status")).toHaveTextContent(en.launcherNone);
    expect(names()).toEqual([en.launcherScratch]);
    // A mistyped name and Enter make no project.
    expect(activeName()).toBeNull();
    fireEvent.keyDown(input(), { key: "Enter" });
    expect(onScratch).not.toHaveBeenCalled();
    fireEvent.keyDown(input(), { key: "ArrowUp" });
    expect(activeName()).toBe(en.launcherScratch);
    fireEvent.keyDown(input(), { key: "Enter" });
    expect(onScratch).toHaveBeenCalledTimes(1);
  });
});
