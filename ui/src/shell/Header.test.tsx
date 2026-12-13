import { fireEvent, render, screen } from "@testing-library/react";

import { sandboxDot } from "../api";
import { resources } from "../i18n/resources";
import { DrawerContext } from "./drawer";
import { Header } from "./Header";

const en = resources.en;

describe("Header", () => {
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
    expect(field()).toHaveValue("Fix the test");
    fireEvent.change(field(), { target: { value: "Other" } });
    fireEvent.keyDown(field(), { key: "Escape" });
    expect(screen.queryByRole("textbox")).toBeNull();
    expect(onRename).not.toHaveBeenCalled();

    open();
    fireEvent.change(field(), { target: { value: " Fix the flaky test " } });
    fireEvent.keyDown(field(), { key: "Enter" });
    expect(onRename).toHaveBeenCalledWith("Fix the flaky test");
  });

  it("never saves a pending title that the helper's replaced mid-edit", () => {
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
    rerender(<Header title="Fix flaky test" branch="b" onRename={onRename} />);
    fireEvent.keyDown(
      screen.getByRole("textbox", { name: en.shell.renameLabel }),
      { key: "Enter" },
    );
    expect(onRename).not.toHaveBeenCalled();
  });

  it.each([
    [{ state: "warm" }, "warm"],
    [{ state: "warm", busy: true }, "busy"],
    [{ state: "stopped" }, "down"],
    // A setup with nothing running was left behind: it did not finish.
    [{ state: "setup" }, "failed"],
  ] as const)("names sandbox %o %s", (sandbox, dot) => {
    expect(sandboxDot(sandbox)).toBe(dot);
  });

  it("marks a spec session with its pill after the title", () => {
    const { container, rerender } = render(
      <Header title="Limits per project" spec />,
    );
    const pill = screen.getByText(en.common.specPill);
    expect(pill).toHaveClass("spec-pill");
    expect(pill.previousElementSibling).toHaveTextContent("Limits per project");
    rerender(<Header title="Limits per project" />);
    expect(container.querySelector(".spec-pill")).toBeNull();
  });

  it("names a child's main session before its title and opens it", () => {
    const onOpen = vi.fn();
    render(
      <Header project="app" main={{ title: "Lead", onOpen }} title="Kid" />,
    );
    expect(document.querySelector(".crumb")).toHaveTextContent("app/Lead/Kid");
    fireEvent.click(screen.getByRole("button", { name: "Lead" }));
    expect(onOpen).toHaveBeenCalledTimes(1);
  });

  it("lists a multi-repository session's repositories and opens one's diff", () => {
    const onOpen = vi.fn();
    render(
      <Header
        title="T"
        branch="feat/x"
        repos={[
          { repoId: "r1", name: "org/app", path: "/w/app" },
          { repoId: "r2", name: "org/lib", path: "/w/lib" },
        ]}
        onOpenRepo={onOpen}
      />,
    );
    fireEvent.click(
      screen.getByRole("button", { name: "2 repositories in this session" }),
    );
    fireEvent.click(screen.getAllByRole("menuitem")[1]);
    expect(onOpen).toHaveBeenCalledWith("r2");
    expect(screen.queryByRole("menu")).toBeNull();
  });

  it("puts the drawer's menu button first on narrow screens", () => {
    const openDrawer = vi.fn();
    render(
      <DrawerContext.Provider value={{ narrow: true, open: false, openDrawer }}>
        <Header title="T" branch="" />
      </DrawerContext.Provider>,
    );
    const menu = screen.getByRole("button", { name: en.shell.openSidebar });
    fireEvent.click(menu);
    expect(openDrawer).toHaveBeenCalledWith(menu);
  });
});
