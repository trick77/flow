import { act, fireEvent, render, screen, within } from "@testing-library/react";

import { resources } from "../i18n/resources";
import { Notifications } from "./Notifications";
import { NOTICE_MS, resetNotices, show, type Notice } from "./store";

const en = resources.en.notify;

const failed: Notice = {
  title: "That did not work",
  body: "The sandbox is not running.",
  icon: "alert",
  error: true,
};

// put shows n in slot id from outside React, as a store change does.
const put = (
  id: string,
  n: Notice,
  opts?: { ms?: number | null; onDismiss?: () => void },
) => act(() => show(id, n, opts));

const titles = () =>
  [...document.querySelectorAll<HTMLElement>(".notify-stack .sb-toast")].map(
    (t) => t.querySelector(".tt")?.textContent,
  );

afterEach(() => {
  act(() => resetNotices());
  vi.useRealTimers();
});

describe("Notifications", () => {
  it("shows a notice with its text, Undo and close", () => {
    const undo = vi.fn();
    const onDismiss = vi.fn();
    render(<Notifications />);
    put(
      "a",
      { title: "Archived", body: "Tidy seen", icon: "archive", undo },
      { onDismiss },
    );
    const toast = screen.getByRole("status");
    expect(toast).toHaveTextContent("Archived");
    expect(toast).toHaveTextContent("Tidy seen");
    fireEvent.click(within(toast).getByRole("button", { name: en.undo }));
    expect(undo).toHaveBeenCalledTimes(1);
    fireEvent.click(within(toast).getByRole("button", { name: en.dismiss }));
    expect(onDismiss).toHaveBeenCalledTimes(1);
  });

  it("shows an error as an alert that Escape from anywhere dismisses", () => {
    const onDismiss = vi.fn();
    render(<Notifications />);
    put("a", failed, { onDismiss });
    expect(screen.getByRole("alert")).toHaveTextContent(failed.body);
    fireEvent.keyDown(document.body, { key: "Escape" });
    expect(onDismiss).toHaveBeenCalledTimes(1);
  });

  it("ends a timed notice after NOTICE_MS while a persistent one stays", () => {
    vi.useFakeTimers();
    render(<Notifications />);
    put("keep", { title: "Archived", body: "", icon: "archive" }, { ms: null });
    put("timed", { title: "Pinned", body: "", icon: "pin" });
    act(() => vi.advanceTimersByTime(NOTICE_MS));
    expect(titles()).toEqual(["Archived"]);
  });

  it("renders at most three, never cutting an Undo", () => {
    render(<Notifications />);
    put(
      "undo",
      { title: "Archived", body: "", icon: "archive", undo: vi.fn() },
      { ms: null },
    );
    for (const t of ["two", "three", "four"]) {
      put(t, { title: t, body: "", icon: "pin" }, { ms: null });
    }
    expect(titles()).toEqual(["Archived", "three", "four"]);
  });

  it("renders a channel's notice next to the store's", () => {
    const onDismiss = vi.fn();
    render(
      <Notifications
        channel={{
          id: "rows",
          notice: { title: "Pinned", body: "Tidy", icon: "pin" },
          onDismiss,
        }}
      />,
    );
    put("other", { title: "Done", body: "", icon: "check" }, { ms: null });
    expect(titles()).toEqual(["Pinned", "Done"]);
    fireEvent.click(
      within(screen.getAllByRole("status")[0]).getByRole("button", {
        name: en.dismiss,
      }),
    );
    expect(onDismiss).toHaveBeenCalledTimes(1);
  });
});
