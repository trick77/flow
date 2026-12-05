import { fireEvent, render, screen, within } from "@testing-library/react";
import { afterEach, describe, expect, it, vi } from "vitest";

import { resources } from "../i18n/resources";
import { DrawerContext } from "./drawer";
import { ErrorBoundary, RootBoundary, ViewBoundary } from "./ErrorBoundary";

const en = resources.en.shell;

let broken = true;
function Child() {
  if (broken) throw new Error("boom");
  return <p>child</p>;
}

afterEach(() => {
  vi.restoreAllMocks();
  vi.unstubAllGlobals();
  broken = true;
});

describe("ErrorBoundary", () => {
  it("shows the fallback for a failing child, keeps its siblings and renders it again", () => {
    const log = vi.spyOn(console, "error").mockImplementation(() => {});
    render(
      <>
        <p>sibling</p>
        <ErrorBoundary label={en.panelBroken}>
          <Child />
        </ErrorBoundary>
      </>,
    );
    expect(screen.getByRole("alert")).toHaveTextContent(en.panelBroken);
    expect(screen.getByText("sibling")).toBeInTheDocument();
    expect(log).toHaveBeenCalledWith(
      en.panelBroken,
      expect.any(Error),
      expect.anything(),
    );
    broken = false;
    fireEvent.click(screen.getByRole("button", { name: en.tryAgain }));
    expect(screen.getByText("child")).toBeInTheDocument();
    expect(screen.queryByRole("alert")).toBeNull();
  });

  it("clears the error on a new reset key", () => {
    vi.spyOn(console, "error").mockImplementation(() => {});
    const { rerender } = render(
      <ErrorBoundary label={en.viewBroken} resetKey="s1">
        <Child />
      </ErrorBoundary>,
    );
    expect(screen.getByRole("alert")).toHaveTextContent(en.viewBroken);
    broken = false;
    rerender(
      <ErrorBoundary label={en.viewBroken} resetKey="s1">
        <Child />
      </ErrorBoundary>,
    );
    expect(screen.getByRole("alert")).toBeInTheDocument();
    rerender(
      <ErrorBoundary label={en.viewBroken} resetKey="s2">
        <Child />
      </ErrorBoundary>,
    );
    expect(screen.getByText("child")).toBeInTheDocument();
  });

  it("keeps a view's menu button, nav and extra, and hides with the view", () => {
    vi.spyOn(console, "error").mockImplementation(() => {});
    const drawer = { narrow: true, open: false, openDrawer: vi.fn() };
    const view = (hidden: boolean) => (
      <DrawerContext.Provider value={drawer}>
        <ViewBoundary
          name="Session"
          hidden={hidden}
          nav={<button type="button">Settings</button>}
          extra={<p>ask</p>}
        >
          <Child />
        </ViewBoundary>
      </DrawerContext.Provider>
    );
    const { rerender } = render(view(false));
    const section = screen.getByRole("region", { name: "Session" });
    expect(within(section).getByRole("alert")).toHaveTextContent(en.viewBroken);
    fireEvent.click(
      within(section).getByRole("button", { name: en.openSidebar }),
    );
    expect(drawer.openDrawer).toHaveBeenCalled();
    expect(
      within(section).getByRole("button", { name: "Settings" }),
    ).toBeInTheDocument();
    expect(within(section).getByText("ask")).toBeInTheDocument();
    rerender(view(true));
    expect(screen.getByText(en.viewBroken)).not.toBeVisible();
    broken = false;
    rerender(view(false));
    fireEvent.click(screen.getByRole("button", { name: en.tryAgain }));
    expect(screen.getByText("child")).toBeInTheDocument();
  });

  it("offers a reload when the whole app cannot render", () => {
    vi.spyOn(console, "error").mockImplementation(() => {});
    const reload = vi.fn();
    vi.stubGlobal("location", { ...window.location, reload });
    render(
      <RootBoundary>
        <Child />
      </RootBoundary>,
    );
    expect(screen.getByRole("alert")).toHaveTextContent(en.appBroken);
    fireEvent.click(screen.getByRole("button", { name: en.reload }));
    expect(reload).toHaveBeenCalled();
  });
});
