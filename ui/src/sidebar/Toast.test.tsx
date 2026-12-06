import { fireEvent, render, screen, within } from "@testing-library/react";
import { useState } from "react";

import { SIDEBAR_ID } from "../shell/drawer";
import { resources } from "../i18n/resources";
import { Toast } from "./Toast";
import type { Notice } from "./useSessionActions";

const en = resources.en.sidebar;

// failed is an error notice in its showing seq.
const failed = (seq: number): Notice => ({
  title: "That did not work",
  body: "The sandbox is not running.",
  icon: "alert",
  error: true,
  seq,
});

const long =
  "Fix the flaky cold setup test that holds the bring-up until it has read the state of every sandbox";

describe("Toast", () => {
  it("floats outside the sidebar with its title, full text, Undo and close", () => {
    const undo = vi.fn();
    const onDismiss = vi.fn();
    const { container } = render(
      <Toast
        notice={{ title: "Archived", body: long, icon: "archive", undo }}
        onDismiss={onDismiss}
      />,
    );
    const toast = screen.getByRole("status");
    expect(container).not.toContainElement(toast);
    expect(toast.parentElement).toBe(document.body);
    expect(toast).toHaveClass("sb-toast");
    expect(toast).not.toHaveClass("is-error");
    expect(toast.querySelector(".tile svg")).not.toBeNull();
    expect(within(toast).getByText("Archived")).toHaveClass("tt");
    const text = within(toast).getByText(long);
    expect(text).toHaveClass("tx");
    // The full text shows, no tooltip stands in for it.
    expect(text).not.toHaveAttribute("title");
    expect(toast.querySelector(".tt")).not.toHaveAttribute("title");

    fireEvent.click(within(toast).getByRole("button", { name: en.undo }));
    expect(undo).toHaveBeenCalledTimes(1);
    fireEvent.keyDown(toast, { key: "Escape" });
    expect(onDismiss).toHaveBeenCalledTimes(1);
    fireEvent.click(within(toast).getByRole("button", { name: en.dismiss }));
    expect(onDismiss).toHaveBeenCalledTimes(2);
  });

  it("shows an error as an alert without Undo, a text-less notice without its line", () => {
    const { rerender } = render(
      <Toast
        notice={{
          title: "That did not work",
          body: "The sandbox is not running.",
          icon: "alert",
          error: true,
        }}
        onDismiss={vi.fn()}
      />,
    );
    const alert = screen.getByRole("alert");
    expect(alert).toHaveClass("sb-toast", "is-error");
    expect(alert).toHaveTextContent("That did not work");
    expect(alert).toHaveTextContent("The sandbox is not running.");
    expect(within(alert).queryByRole("button", { name: en.undo })).toBeNull();
    expect(alert.querySelector(".acts")).toBeNull();

    rerender(
      <Toast
        notice={{ title: "Pinned", body: "", icon: "pin" }}
        onDismiss={vi.fn()}
      />,
    );
    const status = screen.getByRole("status");
    expect(status.querySelector(".tt")).toHaveTextContent("Pinned");
    expect(status.querySelector(".tx")).toBeNull();

    rerender(<Toast notice={null} onDismiss={vi.fn()} />);
    expect(screen.queryByRole("alert")).toBeNull();
    expect(screen.queryByRole("status")).toBeNull();
    expect(document.querySelector(".sb-toast")).toBeNull();
  });

  it("dismisses an error on Escape from anywhere, once, and only an error", () => {
    const error = {
      title: "That did not work",
      body: "The sandbox is not running.",
      icon: "alert" as const,
      error: true,
    };
    const onDismiss = vi.fn();
    const { rerender } = render(<Toast notice={error} onDismiss={onDismiss} />);
    fireEvent.keyDown(document.body, { key: "Escape" });
    expect(onDismiss).toHaveBeenCalledTimes(1);
    // Another key does nothing.
    fireEvent.keyDown(document.body, { key: "Enter" });
    expect(onDismiss).toHaveBeenCalledTimes(1);

    // Focus inside the toast: its own handler, still once.
    const close = screen.getByRole("button", { name: en.dismiss });
    close.focus();
    fireEvent.keyDown(close, { key: "Escape" });
    expect(onDismiss).toHaveBeenCalledTimes(2);

    // A notice that is no error listens only inside.
    rerender(
      <Toast
        notice={{ title: "Pinned", body: "Tidy seen", icon: "pin" }}
        onDismiss={onDismiss}
      />,
    );
    fireEvent.keyDown(document.body, { key: "Escape" });
    expect(onDismiss).toHaveBeenCalledTimes(2);

    // Gone with the notice.
    rerender(<Toast notice={error} onDismiss={onDismiss} />);
    rerender(<Toast notice={null} onDismiss={onDismiss} />);
    fireEvent.keyDown(document.body, { key: "Escape" });
    expect(onDismiss).toHaveBeenCalledTimes(2);
  });

  it("leaves Escape alone while composing, held, or taken by another handler", () => {
    const onDismiss = vi.fn();
    render(<Toast notice={failed(1)} onDismiss={onDismiss} />);
    fireEvent.keyDown(document.body, { key: "Escape", isComposing: true });
    fireEvent.keyDown(document.body, { key: "Escape", repeat: true });
    // A drawer, dialog or menu took it.
    const taken = (e: KeyboardEvent) => e.preventDefault();
    document.body.addEventListener("keydown", taken);
    fireEvent.keyDown(document.body, { key: "Escape" });
    document.body.removeEventListener("keydown", taken);
    expect(onDismiss).not.toHaveBeenCalled();
    // The next one dismisses it.
    fireEvent.keyDown(document.body, { key: "Escape" });
    expect(onDismiss).toHaveBeenCalledTimes(1);
  });

  it("enters anew for each showing", () => {
    const { rerender } = render(
      <Toast notice={failed(1)} onDismiss={vi.fn()} />,
    );
    const before = screen.getByRole("alert");
    rerender(<Toast notice={failed(1)} onDismiss={vi.fn()} />);
    expect(screen.getByRole("alert")).toBe(before);
    rerender(<Toast notice={failed(2)} onDismiss={vi.fn()} />);
    const after = screen.getByRole("alert");
    expect(after).not.toBe(before);
    expect(before.isConnected).toBe(false);
    expect(after).toHaveTextContent("The sandbox is not running.");
  });

  // Chain shows the notices one after the other as the app does: each
  // dismiss (close, Escape, Undo) brings the next, then none.
  function Chain({ list }: { list: Notice[] }) {
    const [at, setAt] = useState(0);
    const next = () => setAt((i) => i + 1);
    const n = list[at];
    return (
      <>
        <aside id={SIDEBAR_ID}>
          <nav className="sb-list">
            <button type="button" className="srow">
              Row
            </button>
          </nav>
        </aside>
        <button type="button">Elsewhere</button>
        <Toast
          notice={n ? { ...n, undo: n.undo && next } : null}
          onDismiss={next}
        />
      </>
    );
  }

  const row = () =>
    document.querySelector<HTMLElement>(
      `#${SIDEBAR_ID} nav.sb-list .srow`,
    ) as HTMLElement;
  const close = () => screen.getByRole("button", { name: en.dismiss });

  it("hands focus to the next error's close, then to the first row", () => {
    render(<Chain list={[failed(1), failed(2), failed(3)]} />);
    close().focus();
    fireEvent.click(close());
    expect(close()).toHaveFocus();
    expect(screen.getByRole("alert")).toHaveClass("is-error");
    fireEvent.keyDown(close(), { key: "Escape" });
    expect(close()).toHaveFocus();
    fireEvent.click(close());
    expect(screen.queryByRole("alert")).toBeNull();
    expect(row()).toHaveFocus();
  });

  it("moves focus to the first row when the toast goes with focus inside", () => {
    const archived: Notice = {
      title: "Archived",
      body: "Tidy seen",
      icon: "archive",
      seq: 1,
      undo: () => undefined,
    };
    render(<Chain list={[archived]} />);
    const undo = screen.getByRole("button", { name: en.undo });
    undo.focus();
    fireEvent.click(undo);
    expect(screen.queryByRole("status")).toBeNull();
    expect(row()).toHaveFocus();
  });

  it("keeps focus inside across a new showing that nobody dismissed", () => {
    const { rerender } = render(
      <Toast notice={failed(1)} onDismiss={vi.fn()} />,
    );
    close().focus();
    rerender(<Toast notice={failed(2)} onDismiss={vi.fn()} />);
    expect(close()).toHaveFocus();
  });

  it("moves no focus when the toast goes while focus is elsewhere", () => {
    render(<Chain list={[failed(1), failed(2)]} />);
    const elsewhere = screen.getByRole("button", { name: "Elsewhere" });
    elsewhere.focus();
    fireEvent.keyDown(document.body, { key: "Escape" });
    expect(screen.getByRole("alert")).toBeInTheDocument();
    expect(elsewhere).toHaveFocus();
    fireEvent.keyDown(document.body, { key: "Escape" });
    expect(screen.queryByRole("alert")).toBeNull();
    expect(elsewhere).toHaveFocus();
  });
});
