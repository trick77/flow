import { fireEvent, render, screen } from "@testing-library/react";
import { afterEach, describe, expect, it, vi } from "vitest";

import { resources } from "../i18n/resources";
import { ErrorBoundary, RootBoundary } from "./ErrorBoundary";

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
    vi.spyOn(console, "error").mockImplementation(() => {});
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
    broken = false;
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
    fireEvent.click(screen.getByRole("button", { name: en.reload }));
    expect(reload).toHaveBeenCalled();
  });
});
