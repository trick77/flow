import { fireEvent, render, screen } from "@testing-library/react";

import { sandboxDot } from "../api";
import { resources } from "../i18n/resources";
import { DrawerContext } from "./drawer";
import { Header } from "./Header";

const en = resources.en;

describe("Header", () => {
  it("shows the MCP chip from the session's report", () => {
    render(
      <Header
        title="t"
        mcp={[{ name: "github", status: "needs-auth", central: true }]}
      />,
    );
    expect(
      screen.getByRole("button", { name: "MCP servers: 0 of 1 connected" }),
    ).toBeInTheDocument();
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

  it("puts the spec's mark after the title", () => {
    render(
      <Header
        title="Limits per project"
        spec={<span className="spec-mark">Spec v3</span>}
      />,
    );
    const mark = screen.getByText("Spec v3");
    expect(mark.previousElementSibling).toHaveTextContent("Limits per project");
  });

  it("names the session's repository between the project and the title", () => {
    render(<Header project="lens" repo="lens-gateway" title="T" />);
    expect(document.querySelector(".crumb")).toHaveTextContent(
      "lens/lens-gateway/T",
    );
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
