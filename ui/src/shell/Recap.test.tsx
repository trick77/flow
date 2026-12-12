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

describe("RecapBar", () => {
  it("renders nothing without a recap", () => {
    const { container } = render(<RecapBar session={session()} />);
    expect(container).toBeEmptyDOMElement();
  });

  it("opens a panel with the recap and closes on Escape", () => {
    render(
      <RecapBar session={session({ recap: "Moved the effort setting." })} />,
    );
    const button = screen.getByRole("button", { name: /Recap/ });
    fireEvent.click(button);
    const panel = screen.getByRole("region", { name: "Recap" });
    expect(panel).toHaveTextContent("Moved the effort setting.");
    fireEvent.keyDown(panel, { key: "Escape" });
    expect(screen.queryByRole("region")).toBeNull();
    expect(button).toHaveFocus();
  });
});
