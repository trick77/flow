import { act, fireEvent, render, screen, within } from "@testing-library/react";

import type { Sandbox } from "../api/types.gen";
import { resources } from "../i18n/resources";
import { json, routeFetch } from "../test/routeFetch";
import { Notifications } from "./Notifications";
import { NOTICE_MS, resetNotices } from "./store";
import { useSandboxNotice } from "./useSandboxNotice";

const en = resources.en.sidebar;
const enShell = resources.en.shell;

function Harness({
  sandbox,
  open,
  onSettings,
}: {
  sandbox: Sandbox | null;
  open: () => void;
  onSettings?: boolean;
}) {
  useSandboxNotice(sandbox, open, onSettings);
  return <Notifications />;
}

const toasts = () => [
  ...document.querySelectorAll<HTMLElement>(".notify-stack .sb-toast"),
];
const slot = () =>
  document.querySelector<HTMLElement>('.sb-toast[data-notice="sandbox"]');

// mount renders the harness at sb; again moves it to the next state.
function mount(sb: Sandbox | null) {
  const open = vi.fn();
  const view = render(<Harness sandbox={sb} open={open} />);
  const again = (next: Sandbox | null) =>
    view.rerender(<Harness sandbox={next} open={open} />);
  return { open, again, ...view };
}

afterEach(() => {
  act(() => resetNotices());
  vi.useRealTimers();
  vi.unstubAllGlobals();
});

describe("useSandboxNotice", () => {
  it("shows a running operation with its step, updated in place", () => {
    const { open, again } = mount({
      state: "setup",
      busy: true,
      step: "checkout",
      stepRepo: "a/b",
    });
    const box = slot()!;
    expect(box).toHaveTextContent(enShell.sandboxChipSetup);
    expect(box).toHaveTextContent("Fetching a/b…");
    fireEvent.click(
      within(box).getByRole("button", { name: en.sandboxSettings }),
    );
    expect(open).toHaveBeenCalledTimes(1);

    again({
      state: "setup",
      busy: true,
      step: "setup_script",
      stepRepo: "a/b",
    });
    expect(toasts()).toHaveLength(1);
    // The same showing: not mounted anew.
    expect(slot()).toBe(box);
    expect(box).toHaveTextContent("Running the setup script of a/b…");
  });

  it("leaves Settings off a running operation while that page is open", () => {
    const sb: Sandbox = { state: "setup", busy: true, step: "env" };
    const open = vi.fn();
    const view = render(<Harness sandbox={sb} open={open} onSettings />);
    const box = slot()!;
    expect(box).toHaveTextContent("Preparing the environment…");
    expect(
      within(box).queryByRole("button", { name: en.sandboxSettings }),
    ).toBeNull();

    view.rerender(<Harness sandbox={sb} open={open} />);
    expect(slot()).toBe(box);
    expect(
      within(box).getByRole("button", { name: en.sandboxSettings }),
    ).toBeInTheDocument();

    // Opening Settings with the notice up takes the button away in place.
    view.rerender(<Harness sandbox={sb} open={open} onSettings />);
    expect(slot()).toBe(box);
    expect(
      within(box).queryByRole("button", { name: en.sandboxSettings }),
    ).toBeNull();
  });

  it("leaves Details off a failure while Settings is open", () => {
    const sb: Sandbox = { state: "failed", errorCode: "sandbox_setup_failed" };
    const open = vi.fn();
    const view = render(<Harness sandbox={sb} open={open} onSettings />);
    expect(
      within(slot()!).queryByRole("button", { name: en.sandboxDetails }),
    ).toBeNull();

    view.rerender(<Harness sandbox={sb} open={open} />);
    expect(
      within(slot()!).getByRole("button", { name: en.sandboxDetails }),
    ).toBeInTheDocument();
  });

  it("says running once an operation ends, then goes", () => {
    vi.useFakeTimers();
    const { again } = mount({ state: "warm", busy: true, step: "env" });
    expect(slot()).toHaveTextContent(enShell.sandboxChipWarm);
    again({ state: "warm" });
    expect(toasts()).toHaveLength(1);
    expect(slot()).toHaveTextContent(enShell.sandboxChipWarm);
    expect(slot()).not.toHaveTextContent("Preparing the environment…");
    act(() => vi.advanceTimersByTime(NOTICE_MS));
    expect(slot()).toBeNull();
  });

  it("keeps saying running while idle news (a step's text) comes after it", () => {
    vi.useFakeTimers();
    const { again } = mount({ state: "warm", busy: true, step: "env" });
    again({ state: "warm", step: "env" });
    expect(slot()).toHaveTextContent(enShell.sandboxChipWarm);
    act(() => vi.advanceTimersByTime(NOTICE_MS / 2));
    again({ state: "warm" });
    expect(slot()).toHaveTextContent(enShell.sandboxChipWarm);
    act(() => vi.advanceTimersByTime(NOTICE_MS / 2 - 1));
    expect(slot()).toHaveTextContent(enShell.sandboxChipWarm);
    act(() => vi.advanceTimersByTime(1));
    expect(slot()).toBeNull();
  });

  it("shows nothing for a sandbox running idle on load", () => {
    mount({ state: "warm" });
    expect(toasts()).toHaveLength(0);
  });

  it("shows a failed sandbox with its error and Details", () => {
    const { open } = mount({
      state: "failed",
      errorCode: "sandbox_setup_failed",
    });
    const box = slot()!;
    expect(box).toHaveAttribute("role", "alert");
    expect(box).toHaveTextContent(enShell.sandboxChipFailed);
    expect(box).toHaveTextContent(resources.en.settings.sandboxSetupFailed);
    expect(
      within(box).queryByRole("button", { name: en.sandboxStart }),
    ).toBeNull();
    fireEvent.click(
      within(box).getByRole("button", { name: en.sandboxDetails }),
    );
    expect(open).toHaveBeenCalledTimes(1);
  });

  it("starts a stopped sandbox and says why a start was refused", async () => {
    const calls = routeFetch({
      "POST /api/sandbox/start": json(409, { code: "sandbox_busy" }),
    });
    mount({ state: "stopped" });
    const box = slot()!;
    expect(box).toHaveTextContent(enShell.sandboxChipStopped);
    fireEvent.click(within(box).getByRole("button", { name: en.sandboxStart }));
    expect(slot()).toHaveTextContent(enShell.sandboxStarting);
    expect(calls.map((c) => `${c.method} ${c.url}`)).toEqual([
      "POST /api/sandbox/start",
    ]);
    const alert = await screen.findByRole("alert");
    expect(alert).toHaveTextContent(resources.en.notify.actionFailed);
    expect(alert).toHaveTextContent(resources.en.errors.sandbox_busy);
    // The start is over: Start again.
    expect(
      within(slot()!).getByRole("button", { name: en.sandboxStart }),
    ).toBeInTheDocument();
  });

  it("stays away once dismissed until the state changes", () => {
    const { again } = mount({ state: "stopped" });
    fireEvent.click(
      within(slot()!).getByRole("button", {
        name: resources.en.notify.dismiss,
      }),
    );
    expect(slot()).toBeNull();
    again({ state: "stopped" });
    expect(slot()).toBeNull();
    again({ state: "setup", busy: true });
    expect(slot()).toHaveTextContent(enShell.sandboxChipSetup);
  });

  it("goes when the sandbox is not known or the owner unmounts", () => {
    const { again, unmount } = mount({ state: "stopped" });
    again(null);
    expect(slot()).toBeNull();
    again({ state: "stopped" });
    expect(slot()).not.toBeNull();
    unmount();
    act(() => undefined);
    render(<Notifications />);
    expect(slot()).toBeNull();
  });
});
