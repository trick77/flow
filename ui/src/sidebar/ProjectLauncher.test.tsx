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
// alpha was used last of all.
const used = new Map([["pa", Date.parse(at(20))]]);

const s = (over: Partial<SessionSummary>): SessionSummary => ({
  id: "s",
  projectId: "pa",
  title: "t",
  provider: "claude",
  model: "m",
  mode: "ask",
  status: "idle",
  unseen: false,
  repos: ["a"],
  branch: "b",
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
  it("lists Recent, then all projects by name, the recent ones again", () => {
    renderLauncher();
    expect(
      screen.getByRole("dialog", { name: en.launcherLabel }),
    ).toBeVisible();
    expect(input()).toHaveFocus();
    expect(input()).toHaveAttribute("placeholder", en.launcherPlaceholder);
    const heads = screen.getAllByRole("presentation").map((h) => h.textContent);
    expect(heads).toEqual([en.launcherRecent, en.launcherAll]);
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
    // Open sessions: neither settled nor archived.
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
    expect(screen.queryAllByRole("presentation")).toHaveLength(0);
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

  it("follows the pointer and picks on click", () => {
    const props = renderLauncher();
    const options = screen.getAllByRole("option");
    fireEvent.mouseMove(options[8]);
    expect(options[8]).toHaveClass("active");
    expect(activeName()).toBe("delta");
    fireEvent.click(options[7]);
    expect(props.onPick).toHaveBeenCalledWith("pc");
  });
});
