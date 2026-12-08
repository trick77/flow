import { act, fireEvent, render, screen, within } from "@testing-library/react";

import { sandboxDot } from "../api";
import { resources } from "../i18n/resources";
import { DrawerContext } from "./drawer";
import { Header, SandboxChip } from "./Header";

const en = resources.en;

describe("Header", () => {
  it("shows a plain title without onRename", () => {
    render(<Header project="riptide" title="Fix the test" branch="" />);
    expect(
      screen.getByRole("heading", { level: 2, name: "Fix the test" }),
    ).toBeInTheDocument();
    expect(screen.queryByRole("button")).toBeNull();
    expect(screen.getByText("riptide")).toBeInTheDocument();
    expect(screen.getByText("riptide")).not.toHaveClass("kind-pill");
  });

  it("shows a scratch project as a pill, its name in the tooltip", () => {
    render(<Header project="scratch 2" scratch title="Try it" branch="" />);
    const proj = screen.getByText("scratch");
    expect(proj).toHaveClass("proj", "kind-pill");
    expect(proj).toHaveAttribute("title", "scratch 2");
    expect(screen.queryByText("scratch 2")).toBeNull();
  });

  it("edits the title in place: Enter saves, Escape cancels", () => {
    const onRename = vi.fn();
    render(
      <Header title="Fix the test" branch="flow/fix" onRename={onRename} />,
    );
    const open = () =>
      fireEvent.click(screen.getByRole("button", { name: "Fix the test" }));
    const field = () =>
      screen.getByRole("textbox", { name: en.shell.renameLabel });

    open();
    expect(field()).toHaveFocus();
    expect(field()).toHaveValue("Fix the test");
    fireEvent.change(field(), { target: { value: "Other" } });
    fireEvent.keyDown(field(), { key: "Escape" });
    expect(screen.queryByRole("textbox")).toBeNull();
    expect(onRename).not.toHaveBeenCalled();

    // Unchanged or empty: nothing saved.
    open();
    fireEvent.keyDown(field(), { key: "Enter" });
    open();
    fireEvent.change(field(), { target: { value: "   " } });
    fireEvent.blur(field());
    expect(onRename).not.toHaveBeenCalled();

    open();
    fireEvent.change(field(), { target: { value: " Fix the flaky test " } });
    fireEvent.keyDown(field(), { key: "Enter" });
    expect(onRename).toHaveBeenCalledWith("Fix the flaky test");
    // The branch chip drops Flow's prefix; the full name is its tooltip.
    // Screen readers read the hidden word first: "Branch fix".
    const chip = screen.getByText("fix").closest(".branch-chip");
    expect(chip).toHaveAttribute("title", "flow/fix");
    expect(chip).toHaveTextContent(`${en.shell.branch} fix`);
    expect(screen.getByText(en.shell.branch)).toHaveClass("sr-only");
    expect(chip).not.toHaveAttribute("aria-label");
    expect(screen.queryByText("flow/fix")).toBeNull();
  });

  it("shows the placeholder while the title is pending, the real one after", () => {
    const onRename = vi.fn();
    const { rerender } = render(
      <Header
        title="fix the flaky test please"
        titlePending
        branch="b"
        onRename={onRename}
      />,
    );
    expect(screen.queryByText("fix the flaky test please")).toBeNull();
    // The field starts on the first message's line; kept unchanged, it
    // still saves: the owner takes it over the helper's.
    fireEvent.click(screen.getByRole("button", { name: en.common.newSession }));
    const field = screen.getByRole("textbox", { name: en.shell.renameLabel });
    expect(field).toHaveValue("fix the flaky test please");
    fireEvent.keyDown(field, { key: "Enter" });
    expect(onRename).toHaveBeenCalledWith("fix the flaky test please");

    rerender(<Header title="Fix flaky test" branch="b" onRename={onRename} />);
    expect(
      screen.getByRole("button", { name: "Fix flaky test" }),
    ).toBeInTheDocument();
    expect(screen.queryByText(en.common.newSession)).toBeNull();
  });

  it("keeps a pending title on a click away from the unchanged field", () => {
    const onRename = vi.fn();
    const { rerender } = render(
      <Header
        title="fix the flaky test please"
        titlePending
        branch="b"
        onRename={onRename}
      />,
    );
    fireEvent.click(screen.getByRole("button", { name: en.common.newSession }));
    fireEvent.blur(screen.getByRole("textbox", { name: en.shell.renameLabel }));
    expect(onRename).not.toHaveBeenCalled();

    // The helper's title comes mid-edit: neither Enter nor a blur saves the
    // stale line; a typed change still does.
    fireEvent.click(screen.getByRole("button", { name: en.common.newSession }));
    rerender(<Header title="Fix flaky test" branch="b" onRename={onRename} />);
    fireEvent.keyDown(
      screen.getByRole("textbox", { name: en.shell.renameLabel }),
      { key: "Enter" },
    );
    expect(onRename).not.toHaveBeenCalled();
    fireEvent.click(screen.getByRole("button", { name: "Fix flaky test" }));
    const field = screen.getByRole("textbox", { name: en.shell.renameLabel });
    fireEvent.change(field, { target: { value: "Mine" } });
    fireEvent.blur(field);
    expect(onRename).toHaveBeenCalledWith("Mine");
  });

  it("shows a branch without Flow's prefix unchanged", () => {
    render(<Header title="T" branch="feature/x" />);
    const chip = screen.getByText("feature/x");
    expect(chip.closest(".branch-chip")).toHaveAttribute("title", "feature/x");
  });

  // A blur that arrives after Escape or Enter but before the re-render runs
  // the same render's handlers (both in one act here).
  it("finishes an edit once: no save after Escape, no second save after Enter", () => {
    const onRename = vi.fn();
    render(<Header title="T" branch="b" onRename={onRename} />);
    const field = () =>
      screen.getByRole("textbox", { name: en.shell.renameLabel });
    fireEvent.click(screen.getByRole("button", { name: "T" }));
    fireEvent.change(field(), { target: { value: "wrong name" } });
    act(() => {
      const f = field();
      fireEvent.keyDown(f, { key: "Escape" });
      fireEvent.blur(f);
    });
    expect(onRename).not.toHaveBeenCalled();

    fireEvent.click(screen.getByRole("button", { name: "T" }));
    fireEvent.change(field(), { target: { value: "right name" } });
    act(() => {
      const f = field();
      fireEvent.keyDown(f, { key: "Enter" });
      fireEvent.blur(f);
    });
    expect(onRename).toHaveBeenCalledTimes(1);
    expect(onRename).toHaveBeenCalledWith("right name");
  });

  it("names every sandbox state in the chip", () => {
    expect(sandboxDot({ state: "warm" })).toBe("warm");
    expect(sandboxDot({ state: "setup", busy: true })).toBe("busy");
    expect(sandboxDot({ state: "warm", busy: true })).toBe("busy");
    expect(sandboxDot({ state: "stopped" })).toBe("down");
    // A setup with nothing running was left behind: it did not finish.
    expect(sandboxDot({ state: "setup" })).toBe("failed");
    const { rerender } = render(<SandboxChip state="warm" />);
    expect(screen.getByTitle(en.shell.sandboxChipWarm)).toHaveClass(
      "tone-warm",
    );
    rerender(<SandboxChip state="setup" busy />);
    expect(screen.getByTitle(en.shell.sandboxChipSetup)).toHaveClass(
      "tone-busy",
    );
    rerender(<SandboxChip state="setup" />);
    expect(screen.getByTitle(en.shell.sandboxChipSetupStale)).toHaveClass(
      "tone-failed",
    );
    rerender(<SandboxChip state="stopping" />);
    expect(screen.getByTitle(en.shell.sandboxChipStopStale)).toHaveClass(
      "tone-failed",
    );
    rerender(<SandboxChip state="failed" />);
    expect(screen.getByTitle(en.shell.sandboxChipFailed)).toHaveClass(
      "tone-failed",
    );
    rerender(<SandboxChip state="stopped" />);
    expect(screen.getByTitle(en.shell.sandboxChipStopped)).toHaveClass(
      "tone-down",
    );
  });

  it("names the running step in the chip's title and spoken text", () => {
    render(
      <SandboxChip state="setup" busy step="setup_script" stepRepo="a/b" />,
    );
    const full = en.shell.sandboxChipWithStep
      .replace("{{label}}", en.shell.sandboxChipSetup)
      .replace("{{step}}", "Running the setup script of a/b…");
    expect(full).toBe("Sandbox setting up: Running the setup script of a/b…");
    const chip = screen.getByTitle(full);
    expect(chip).toHaveClass("tone-busy");
    // The visible label stays short.
    expect(chip.querySelector(".txt")).toHaveTextContent(
      en.shell.sandboxChipSetup,
    );
    expect(chip.querySelector(".sr")).toHaveTextContent(full);
  });

  it("promises no worktree to a session working in another's", () => {
    render(
      <Header
        title="T"
        branch="feat/x"
        repos={[{ name: "app" }, { name: "lib" }]}
        worksIn
      />,
    );
    expect(document.querySelector(".branch-chip")).toHaveTextContent("feat/x");
    fireEvent.click(
      screen.getByRole("button", { name: "2 repositories in this session" }),
    );
    expect(screen.getAllByRole("menuitem")).toHaveLength(2);
    expect(screen.queryByText(en.shell.repoNoWorktree)).toBeNull();
  });

  it("lists a multi-repository session's repositories and opens one's diff", () => {
    const onOpen = vi.fn();
    const repos = [
      { repoId: "r1", name: "org/app", added: 3, removed: 1, path: "/w/app" },
      { repoId: "r2", name: "org/lib" },
    ];
    const { rerender } = render(
      <>
        <Header title="T" branch="feat/x" repos={repos} onOpenRepo={onOpen} />
        <button type="button">outside</button>
      </>,
    );
    const chip = screen.getByRole("button", {
      name: "2 repositories in this session",
    });
    expect(chip).toHaveTextContent("2 repos");
    fireEvent.click(chip);
    const menu = screen.getByRole("menu", { name: en.shell.reposMenu });
    expect(menu).toHaveTextContent("Worktrees on feat/x");
    const [app, lib] = within(menu).getAllByRole("menuitem");
    expect(app).toHaveFocus();
    expect(app).toHaveTextContent("org/app+3 −1/w/app");
    expect(lib).toHaveTextContent(en.shell.repoNoWorktree);
    fireEvent.keyDown(app, { key: "ArrowDown" });
    expect(lib).toHaveFocus();
    fireEvent.keyDown(lib, { key: "ArrowDown" });
    expect(app).toHaveFocus();
    fireEvent.keyDown(app, { key: "ArrowUp" });
    expect(lib).toHaveFocus();
    fireEvent.keyDown(lib, { key: "x" });
    fireEvent.keyDown(lib, { key: "Escape" });
    expect(screen.queryByRole("menu")).toBeNull();
    expect(chip).toHaveFocus();
    fireEvent.keyDown(chip, { key: "Escape" });

    fireEvent.click(chip);
    fireEvent.mouseDown(screen.getByRole("menu"));
    expect(screen.getByRole("menu")).toBeInTheDocument();
    fireEvent.mouseDown(screen.getByRole("button", { name: "outside" }));
    expect(screen.queryByRole("menu")).toBeNull();

    fireEvent.click(chip);
    fireEvent.click(screen.getAllByRole("menuitem")[0]);
    expect(onOpen).toHaveBeenCalledWith("r1");
    expect(screen.queryByRole("menu")).toBeNull();

    // Without worktrees (names only) the items open nothing.
    rerender(
      <Header
        title="T"
        branch="feat/x"
        repos={[{ name: "app" }, { name: "lib" }]}
        onOpenRepo={onOpen}
      />,
    );
    fireEvent.click(chip);
    const item = screen.getAllByRole("menuitem")[0];
    expect(item).toHaveAttribute("aria-disabled", "true");
    fireEvent.click(item);
    expect(onOpen).toHaveBeenCalledTimes(1);
    expect(screen.queryByText(en.shell.reposHint)).toBeNull();

    // A repository without changed lines shows no counts (menu still open).
    rerender(
      <Header
        title="T"
        branch="feat/x"
        repos={[
          { repoId: "r1", name: "org/app", added: 0, removed: 0 },
          { repoId: "r2", name: "org/lib", added: 0, removed: 2 },
        ]}
        onOpenRepo={onOpen}
      />,
    );
    const [zero, some] = screen.getAllByRole("menuitem");
    expect(zero).toHaveTextContent("org/app");
    expect(zero).not.toHaveTextContent(/\+0|−0/);
    expect(some).toHaveTextContent("org/lib+0 −2");
    fireEvent.keyDown(zero, { key: "Escape" });

    // One repository: no menu.
    rerender(<Header title="T" branch="b" repos={[{ name: "app" }]} />);
    expect(screen.queryByRole("button", { name: /repositor/ })).toBeNull();
  });

  it("puts the drawer's menu button first on narrow screens", () => {
    const openDrawer = vi.fn();
    const { rerender } = render(
      <DrawerContext.Provider
        value={{ narrow: false, open: false, openDrawer }}
      >
        <Header title="T" branch="" />
      </DrawerContext.Provider>,
    );
    expect(
      screen.queryByRole("button", { name: en.shell.openSidebar }),
    ).toBeNull();
    rerender(
      <DrawerContext.Provider value={{ narrow: true, open: false, openDrawer }}>
        <Header title="T" branch="" />
      </DrawerContext.Provider>,
    );
    const menu = screen.getByRole("button", { name: en.shell.openSidebar });
    expect(menu).toHaveAttribute("aria-expanded", "false");
    expect(menu).toHaveAttribute("aria-controls", "sidebar");
    fireEvent.click(menu);
    expect(openDrawer).toHaveBeenCalledWith(menu);
  });
});
