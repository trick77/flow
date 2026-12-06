import { act, fireEvent, render, screen } from "@testing-library/react";

import type { SessionRecap, SessionSummary } from "../api/types.gen";
import { json, routeFetch } from "../test/routeFetch";
import { RecapBar } from "./Recap";

const session = (over: Partial<SessionSummary> = {}): SessionSummary => ({
  id: "s1",
  projectId: "p1",
  title: "Title",
  provider: "claude",
  model: "m",
  mode: "ask",
  status: "done",
  unseen: false,
  repos: [],
  branch: "b",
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

const recap = (entries: string[]): SessionRecap => ({
  recap: "whole",
  updatedAt: "2026-12-05T08:21:00Z",
  entries: entries.map((text, i) => ({
    fromSeq: i * 10,
    toSeq: i * 10 + 9,
    text,
    createdAt: `2026-12-04T0${i + 1}:12:00Z`,
  })),
});

const URL = "GET /api/sessions/s1/recap";

const button = () => screen.getByRole("button", { name: /Recap/ });

// A promise settled from the test, for answers that arrive out of order.
function deferred() {
  let resolve!: (r: Response) => void;
  const promise = new Promise<Response>((r) => (resolve = r));
  return { promise, resolve };
}

afterEach(() => {
  vi.unstubAllGlobals();
});

describe("RecapBar", () => {
  it("renders nothing without a recap", () => {
    const calls = routeFetch({});
    const { container, rerender } = render(<RecapBar session={session()} />);
    expect(container).toBeEmptyDOMElement();
    rerender(<RecapBar session={session({ recap: "" })} pinned />);
    expect(container).toBeEmptyDOMElement();
    expect(calls).toHaveLength(0);
  });

  it("shows the recap in one line and opens a panel with its entries", async () => {
    const calls = routeFetch({ [URL]: json(200, recap(["first", "second"])) });
    render(<RecapBar session={withRecap()} />);
    expect(button()).toHaveAttribute("aria-expanded", "false");
    expect(button()).toHaveTextContent(
      "RecapMoved the effort setting into the model picker.",
    );
    expect(screen.queryByRole("region")).toBeNull();
    expect(calls).toHaveLength(0);

    fireEvent.click(button());
    expect(button()).toHaveAttribute("aria-expanded", "true");
    const panel = screen.getByRole("region", { name: "Recap" });
    expect(button()).toHaveAttribute("aria-controls", panel.id);
    expect(panel).not.toHaveClass("inline");
    expect(panel).toHaveTextContent(
      "Moved the effort setting into the model picker.",
    );
    expect(screen.getByText("Updated 05.12.2026, 09:21")).toBeInTheDocument();
    expect(screen.getByText("Loading entries…")).toBeInTheDocument();

    expect(
      await screen.findByRole("heading", { name: "2 entries" }),
    ).toBeInTheDocument();
    const items = screen.getAllByRole("listitem");
    expect(items.map((li) => li.textContent)).toEqual([
      "04.12.2026, 02:12first",
      "04.12.2026, 03:12second",
    ]);
    expect(items[0].querySelector("time")).toHaveAttribute(
      "dateTime",
      "2026-12-04T01:12:00Z",
    );
    expect(calls).toEqual([
      { method: "GET", url: "/api/sessions/s1/recap", body: undefined },
    ]);

    fireEvent.click(button());
    expect(screen.queryByRole("region")).toBeNull();
  });

  it("counts one entry and leaves the time out when it has none", async () => {
    routeFetch({ [URL]: json(200, recap(["only"])) });
    render(<RecapBar session={withRecap({ recapAt: undefined })} />);
    fireEvent.click(button());
    expect(
      await screen.findByRole("heading", { name: "1 entry" }),
    ).toBeInTheDocument();
    expect(screen.queryByText(/Updated/)).toBeNull();
  });

  it("shows no heading without entries", async () => {
    routeFetch({ [URL]: json(200, recap([])) });
    render(<RecapBar session={withRecap()} />);
    fireEvent.click(button());
    await screen.findByText("Moved the effort setting into the model picker.", {
      selector: ".recap-text",
    });
    await act(async () => {});
    expect(screen.queryByText("Loading entries…")).toBeNull();
    expect(screen.queryByRole("heading")).toBeNull();
  });

  it("closes on Escape, focusing the button, and on a mousedown outside", async () => {
    routeFetch({ [URL]: json(200, recap([])) });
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
    await act(async () => {});
  });

  it("stands open in place while pinned", async () => {
    routeFetch({ [URL]: json(200, recap([])) });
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
    await act(async () => {});
  });

  it("opens when the sandbox goes down and stays open when it comes back", async () => {
    routeFetch({ [URL]: json(200, recap([])) });
    const { rerender } = render(<RecapBar session={withRecap()} />);
    expect(screen.queryByRole("region")).toBeNull();
    rerender(<RecapBar session={withRecap()} pinned />);
    expect(screen.getByRole("region")).toHaveClass("inline");
    rerender(<RecapBar session={withRecap()} />);
    expect(screen.getByRole("region")).not.toHaveClass("inline");
    await act(async () => {});
  });

  it("shows why the entries could not be loaded", async () => {
    routeFetch({ [URL]: json(503, { code: "sandbox_unavailable" }) });
    render(<RecapBar session={withRecap()} />);
    fireEvent.click(button());
    const alert = await screen.findByRole("alert");
    expect(alert).toHaveClass("recap-note");
    expect(alert).toHaveTextContent("The sandbox is not reachable right now.");
  });

  it("drops a failure that arrives after a newer answer", async () => {
    const first = deferred();
    const calls = routeFetch({
      [URL]: [() => first.promise as never, () => json(200, recap(["new"]))],
    });
    const { rerender } = render(<RecapBar session={withRecap()} />);
    fireEvent.click(button());
    rerender(
      <RecapBar session={withRecap({ recapAt: "2026-12-05T09:00:00Z" })} />,
    );
    expect(calls).toHaveLength(2);
    expect(
      await screen.findByRole("heading", { name: "1 entry" }),
    ).toBeInTheDocument();
    await act(async () =>
      first.resolve(json(503, { code: "sandbox_unavailable" })),
    );
    expect(screen.queryByRole("alert")).toBeNull();
    expect(screen.getByRole("listitem")).toHaveTextContent("new");
  });

  it("loads again when the recap changes, keeping only the newest answer", async () => {
    const first = deferred();
    const second = deferred();
    const calls = routeFetch({
      [URL]: [() => first.promise as never, () => second.promise as never],
    });
    const { rerender } = render(<RecapBar session={withRecap()} />);
    fireEvent.click(button());
    rerender(
      <RecapBar session={withRecap({ recapAt: "2026-12-05T09:00:00Z" })} />,
    );
    expect(calls).toHaveLength(2);
    await act(async () => second.resolve(json(200, recap(["new"]))));
    expect(
      await screen.findByRole("heading", { name: "1 entry" }),
    ).toBeInTheDocument();
    await act(async () => first.resolve(json(200, recap(["old", "older"]))));
    expect(
      screen.getByRole("heading", { name: "1 entry" }),
    ).toBeInTheDocument();
    expect(screen.getByRole("listitem")).toHaveTextContent("new");
  });
});
