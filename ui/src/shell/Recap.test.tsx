import { fireEvent, render, screen } from "@testing-library/react";

import type { SessionSummary } from "../api/types.gen";
import { RecapBar } from "./Recap";

const session = (over: Partial<SessionSummary> = {}): SessionSummary => ({
  id: "s1",
  projectId: "p1",
  title: "Title",
  titlePending: false,
  provider: "claude",
  model: "m",
  mode: "auto",
  status: "done",
  unseen: false,
  repos: [],
  branch: "b",
  backgroundTasks: 0,
  lastActivityAt: "2026-12-05T08:00:00Z",
  createdAt: "2026-12-04T08:00:00Z",
  ...over,
});

const withRecap = (over: Partial<SessionSummary> = {}) =>
  session({
    recap: "Moved the effort setting into the model picker.",
    recapAt: "2026-12-05T08:21:00Z",
    ...over,
  });

const button = () => screen.getByRole("button", { name: /Recap/ });

describe("RecapBar", () => {
  it("renders nothing without a recap", () => {
    const { container, rerender } = render(<RecapBar session={session()} />);
    expect(container).toBeEmptyDOMElement();
    rerender(<RecapBar session={session({ recap: "" })} pinned />);
    expect(container).toBeEmptyDOMElement();
  });

  it("shows the recap in one line and opens a panel with all of it", () => {
    render(<RecapBar session={withRecap()} />);
    expect(button()).toHaveAttribute("aria-expanded", "false");
    expect(button()).toHaveTextContent(
      "RecapMoved the effort setting into the model picker.",
    );
    expect(screen.queryByRole("region")).toBeNull();

    fireEvent.click(button());
    expect(button()).toHaveAttribute("aria-expanded", "true");
    const panel = screen.getByRole("region", { name: "Recap" });
    expect(button()).toHaveAttribute("aria-controls", panel.id);
    expect(panel).not.toHaveClass("inline");
    expect(panel).toHaveTextContent(
      "Moved the effort setting into the model picker.",
    );
    expect(screen.getByText("Updated 05.12.2026, 09:21")).toBeInTheDocument();
    fireEvent.click(button());
    expect(screen.queryByRole("region")).toBeNull();
  });

  it("leaves the time out when the recap has none", () => {
    render(<RecapBar session={withRecap({ recapAt: undefined })} />);
    fireEvent.click(button());
    expect(screen.getByRole("region")).toHaveTextContent(
      "Moved the effort setting into the model picker.",
    );
    expect(screen.queryByText(/Updated/)).toBeNull();
  });

  it("closes on Escape, focusing the button, and on a mousedown outside", () => {
    render(
      <>
        <RecapBar session={withRecap()} />
        <p>outside</p>
      </>,
    );
    fireEvent.click(button());
    const panel = screen.getByRole("region");
    fireEvent.mouseDown(panel);
    fireEvent.keyDown(panel, { key: "Enter" });
    expect(screen.getByRole("region")).toBeInTheDocument();
    fireEvent.keyDown(panel, { key: "Escape" });
    expect(screen.queryByRole("region")).toBeNull();
    expect(button()).toHaveFocus();

    fireEvent.click(button());
    expect(screen.getByRole("region")).toBeInTheDocument();
    fireEvent.mouseDown(screen.getByText("outside"));
    expect(screen.queryByRole("region")).toBeNull();
  });

  it("stands open in place while pinned", () => {
    render(
      <>
        <RecapBar session={withRecap()} pinned />
        <p>outside</p>
      </>,
    );
    const panel = screen.getByRole("region");
    expect(panel).toHaveClass("recap-pop", "inline");
    expect(button()).toHaveAttribute("aria-expanded", "true");
    fireEvent.keyDown(panel, { key: "Escape" });
    fireEvent.mouseDown(screen.getByText("outside"));
    expect(screen.getByRole("region")).toBeInTheDocument();
    fireEvent.click(button());
    expect(screen.queryByRole("region")).toBeNull();
  });

  it("opens when the sandbox goes down and stays open when it comes back", () => {
    const { rerender } = render(<RecapBar session={withRecap()} />);
    expect(screen.queryByRole("region")).toBeNull();
    rerender(<RecapBar session={withRecap()} pinned />);
    expect(screen.getByRole("region")).toHaveClass("inline");
    rerender(<RecapBar session={withRecap()} />);
    expect(screen.getByRole("region")).not.toHaveClass("inline");
  });
});
