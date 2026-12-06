import { act, fireEvent, render, screen, within } from "@testing-library/react";

import { SIDEBAR_ID } from "../shell/drawer";
import { resources } from "../i18n/resources";
import { Notifications } from "./Notifications";
import {
  clear,
  NOTICE_MS,
  notify,
  resetNotices,
  show,
  type Notice,
} from "./store";

const en = resources.en.notify;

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

// put shows n in slot id from outside React, as a store change does.
const put = (
  id: string,
  n: Notice,
  opts?: { ms?: number | null; onDismiss?: () => void },
) => act(() => show(id, n, opts));

const toasts = () => [
  ...document.querySelectorAll<HTMLElement>(".notify-stack .sb-toast"),
];

afterEach(() => {
  act(() => resetNotices());
  vi.useRealTimers();
});

describe("Notifications", () => {
  it("floats outside the app with its title, full text, Undo and close", () => {
    const undo = vi.fn();
    const onDismiss = vi.fn();
    const { container } = render(<Notifications />);
    put(
      "a",
      { title: "Archived", body: long, icon: "archive", undo },
      {
        onDismiss,
      },
    );
    const toast = screen.getByRole("status");
    expect(container).not.toContainElement(toast);
    expect(toast.parentElement).toHaveClass("notify-stack");
    expect(toast.parentElement?.parentElement).toBe(document.body);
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

  it("shows extra actions after Undo, styled alike but not as Undo", () => {
    const run = vi.fn();
    render(<Notifications />);
    put("a", {
      title: "Archived",
      body: "",
      icon: "archive",
      undo: vi.fn(),
      actions: [{ label: "Open", run }],
    });
    const buttons = [...document.querySelectorAll(".sb-toast .acts button")];
    expect(buttons.map((b) => b.textContent)).toEqual([en.undo, "Open"]);
    expect(buttons[0]).toHaveClass("undo");
    expect(buttons[1]).toHaveClass("act");
    expect(buttons[1]).not.toHaveClass("undo");
    fireEvent.click(buttons[1]);
    expect(run).toHaveBeenCalledTimes(1);
  });

  it("closes a notice without onDismiss by clearing its slot", () => {
    render(<Notifications />);
    put("a", { title: "Pinned", body: "", icon: "pin" });
    fireEvent.click(screen.getByRole("button", { name: en.dismiss }));
    expect(document.querySelector(".sb-toast")).toBeNull();
  });

  it("shows an error as an alert without Undo, a text-less notice without its line", () => {
    render(<Notifications />);
    put("a", {
      title: "That did not work",
      body: "The sandbox is not running.",
      icon: "alert",
      error: true,
    });
    const alert = screen.getByRole("alert");
    expect(alert).toHaveClass("sb-toast", "is-error");
    expect(alert).toHaveTextContent("That did not work");
    expect(alert).toHaveTextContent("The sandbox is not running.");
    expect(within(alert).queryByRole("button", { name: en.undo })).toBeNull();
    expect(alert.querySelector(".acts")).toBeNull();

    put("a", { title: "Pinned", body: "", icon: "pin" });
    const status = screen.getByRole("status");
    expect(status.querySelector(".tt")).toHaveTextContent("Pinned");
    expect(status.querySelector(".tx")).toBeNull();

    act(() => clear("a"));
    expect(screen.queryByRole("alert")).toBeNull();
    expect(screen.queryByRole("status")).toBeNull();
    expect(document.querySelector(".sb-toast")).toBeNull();
  });

  it("dismisses an error on Escape from anywhere, once, and only an error", () => {
    const error: Notice = {
      title: "That did not work",
      body: "The sandbox is not running.",
      icon: "alert",
      error: true,
    };
    const onDismiss = vi.fn();
    render(<Notifications />);
    put("a", error, { onDismiss });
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
    put(
      "a",
      { title: "Pinned", body: "Tidy seen", icon: "pin" },
      {
        ms: null,
        onDismiss,
      },
    );
    fireEvent.keyDown(document.body, { key: "Escape" });
    expect(onDismiss).toHaveBeenCalledTimes(2);

    // Gone with the notice.
    put("a", error, { onDismiss });
    act(() => clear("a"));
    fireEvent.keyDown(document.body, { key: "Escape" });
    expect(onDismiss).toHaveBeenCalledTimes(2);
  });

  it("leaves Escape alone while composing, held, or taken by another handler", () => {
    const onDismiss = vi.fn();
    render(<Notifications />);
    put("a", failed(1), { onDismiss });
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
    render(<Notifications />);
    put("a", failed(1));
    const before = screen.getByRole("alert");
    put("a", failed(1));
    expect(screen.getByRole("alert")).toBe(before);
    put("a", failed(2));
    const after = screen.getByRole("alert");
    expect(after).not.toBe(before);
    expect(before.isConnected).toBe(false);
    expect(after).toHaveTextContent("The sandbox is not running.");
  });

  // chain shows the notices one after the other in one slot, as a row's
  // actions do: each dismiss (close, Escape, Undo) brings the next, then
  // none.
  function chain(list: Notice[]) {
    const at = (i: number) => {
      const n = list[i];
      if (n === undefined) {
        clear("chain");
        return;
      }
      show(
        "chain",
        { ...n, undo: n.undo && (() => at(i + 1)) },
        { ms: null, onDismiss: () => at(i + 1) },
      );
    };
    act(() => at(0));
  }

  function Page() {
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
        <Notifications />
      </>
    );
  }

  const row = () =>
    document.querySelector<HTMLElement>(
      `#${SIDEBAR_ID} nav.sb-list .srow`,
    ) as HTMLElement;
  const close = () => screen.getByRole("button", { name: en.dismiss });

  it("hands focus to the next error's close, then to the first row", () => {
    render(<Page />);
    chain([failed(1), failed(2), failed(3)]);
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
    render(<Page />);
    chain([archived]);
    const undo = screen.getByRole("button", { name: en.undo });
    undo.focus();
    fireEvent.click(undo);
    expect(screen.queryByRole("status")).toBeNull();
    expect(row()).toHaveFocus();
  });

  it("keeps focus inside across a new showing that nobody dismissed", () => {
    render(<Notifications />);
    put("a", failed(1));
    close().focus();
    put("a", failed(2));
    expect(close()).toHaveFocus();
  });

  it("moves no focus when the toast goes while focus is elsewhere", () => {
    render(<Page />);
    chain([failed(1), failed(2)]);
    const elsewhere = screen.getByRole("button", { name: "Elsewhere" });
    elsewhere.focus();
    fireEvent.keyDown(document.body, { key: "Escape" });
    expect(screen.getByRole("alert")).toBeInTheDocument();
    expect(elsewhere).toHaveFocus();
    fireEvent.keyDown(document.body, { key: "Escape" });
    expect(screen.queryByRole("alert")).toBeNull();
    expect(elsewhere).toHaveFocus();
  });

  it("stacks two notices at once, newest at the bottom", () => {
    render(<Notifications />);
    put("a", { title: "Pinned", body: "", icon: "pin" });
    put("b", failed(1));
    expect(toasts().map((t) => t.querySelector(".tt")?.textContent)).toEqual([
      "Pinned",
      "That did not work",
    ]);
    expect(screen.getByRole("status")).toBeInTheDocument();
    expect(screen.getByRole("alert")).toBeInTheDocument();
  });

  it("ends a timed notice after NOTICE_MS while a persistent one stays", () => {
    vi.useFakeTimers();
    render(<Notifications />);
    put("keep", { title: "Archived", body: "", icon: "archive" }, { ms: null });
    put("timed", { title: "Pinned", body: "", icon: "pin" });
    act(() => vi.advanceTimersByTime(NOTICE_MS - 1));
    expect(toasts()).toHaveLength(2);
    act(() => vi.advanceTimersByTime(1));
    expect(toasts()).toHaveLength(1);
    expect(toasts()[0]).toHaveTextContent("Archived");
    act(() => vi.advanceTimersByTime(NOTICE_MS * 10));
    expect(toasts()).toHaveLength(1);
  });

  it("updates a slot in place", () => {
    render(<Notifications />);
    put("a", { title: "Pinned", body: "", icon: "pin" });
    put("b", { title: "Done", body: "", icon: "check" });
    put("a", { title: "Unpinned", body: "", icon: "pin" });
    expect(toasts().map((t) => t.querySelector(".tt")?.textContent)).toEqual([
      "Unpinned",
      "Done",
    ]);
  });

  it("re-announces the same sentence instead of stacking it", () => {
    render(<Notifications />);
    let first = "";
    act(() => {
      first = notify(failed(0));
    });
    const before = screen.getByRole("alert");
    let second = "";
    act(() => {
      second = notify(failed(0));
    });
    expect(second).toBe(first);
    expect(toasts()).toHaveLength(1);
    // A new showing: the element re-entered.
    expect(screen.getByRole("alert")).not.toBe(before);
  });

  it("renders at most three, the newest", () => {
    render(<Notifications />);
    for (const t of ["one", "two", "three", "four"]) {
      put(t, { title: t, body: "", icon: "pin" }, { ms: null });
    }
    expect(toasts().map((t) => t.querySelector(".tt")?.textContent)).toEqual([
      "two",
      "three",
      "four",
    ]);
    // Room frees up: the oldest comes back.
    act(() => clear("four"));
    expect(toasts().map((t) => t.querySelector(".tt")?.textContent)).toEqual([
      "one",
      "two",
      "three",
    ]);
  });

  it("moves a slot's new showing to the newest place, where the cap shows it", () => {
    render(<Notifications />);
    for (const t of ["one", "two", "three", "four"]) {
      put(t, { title: t, body: "", icon: "pin", seq: 0 }, { ms: null });
    }
    // Same showing: in place, still waiting behind the cap.
    put("one", { title: "one", body: "", icon: "pin", seq: 0 }, { ms: null });
    expect(toasts().map((t) => t.querySelector(".tt")?.textContent)).toEqual([
      "two",
      "three",
      "four",
    ]);
    // A new showing: newest, on screen.
    put("one", { title: "one", body: "", icon: "pin", seq: 1 }, { ms: null });
    expect(toasts().map((t) => t.querySelector(".tt")?.textContent)).toEqual([
      "three",
      "four",
      "one",
    ]);
  });

  it("never cuts an Undo for the cap: the oldest without one waits", () => {
    render(<Notifications />);
    put(
      "undo",
      { title: "Archived", body: "", icon: "archive", undo: vi.fn() },
      { ms: null },
    );
    for (const t of ["two", "three", "four"]) {
      put(t, { title: t, body: "", icon: "pin" }, { ms: null });
    }
    expect(toasts().map((t) => t.querySelector(".tt")?.textContent)).toEqual([
      "Archived",
      "three",
      "four",
    ]);
    expect(screen.getByRole("button", { name: en.undo })).toBeVisible();
  });

  it("dismisses only the newest error on Escape from the body", () => {
    render(<Notifications />);
    put("old", { ...failed(1), title: "Old failure" });
    put("info", { title: "Pinned", body: "", icon: "pin" }, { ms: null });
    put("new", { ...failed(1), title: "New failure" });
    put("last", { title: "Done", body: "", icon: "check" }, { ms: null });
    fireEvent.keyDown(document.body, { key: "Escape" });
    expect(toasts().map((t) => t.querySelector(".tt")?.textContent)).toEqual([
      "Old failure",
      "Pinned",
      "Done",
    ]);
  });

  it("renders a channel's notice in the same commit and keeps it in the store", () => {
    const onDismiss = vi.fn();
    const { rerender } = render(<Notifications />);
    put("other", { title: "Done", body: "", icon: "check" }, { ms: null });
    rerender(
      <Notifications
        channel={{
          id: "rows",
          notice: { title: "Pinned", body: "Tidy", icon: "pin" },
          onDismiss,
        }}
      />,
    );
    expect(toasts().map((t) => t.querySelector(".tt")?.textContent)).toEqual([
      "Done",
      "Pinned",
    ]);
    fireEvent.click(
      within(toasts()[1]).getByRole("button", { name: en.dismiss }),
    );
    expect(onDismiss).toHaveBeenCalledTimes(1);
    rerender(
      <Notifications channel={{ id: "rows", notice: null, onDismiss }} />,
    );
    expect(toasts()).toHaveLength(1);
  });
});
