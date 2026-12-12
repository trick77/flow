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
}: {
  sandbox: Sandbox | null;
  open: () => void;
}) {
  useSandboxNotice(sandbox, open);
  return <Notifications />;
}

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
  it("shows a running operation with its step, then running, then goes", () => {
    vi.useFakeTimers();
    const { open, again } = mount({
      state: "setup",
      busy: true,
      step: "checkout",
      stepRepo: "a/b",
    });
    expect(slot()).toHaveTextContent("Fetching a/b…");
    fireEvent.click(
      within(slot()!).getByRole("button", { name: en.sandboxSettings }),
    );
    expect(open).toHaveBeenCalledTimes(1);
    again({ state: "warm" });
    expect(slot()).toHaveTextContent(enShell.sandboxChipWarm);
    act(() => vi.advanceTimersByTime(NOTICE_MS));
    expect(slot()).toBeNull();
  });

  it("shows nothing for a sandbox running idle on load", () => {
    mount({ state: "warm" });
    expect(slot()).toBeNull();
  });

  it("shows a failed sandbox with its error", () => {
    mount({ state: "failed", errorCode: "sandbox_setup_failed" });
    expect(slot()).toHaveAttribute("role", "alert");
    expect(slot()).toHaveTextContent(resources.en.settings.sandboxSetupFailed);
  });

  it("starts a stopped sandbox and says why a start was refused", async () => {
    const calls = routeFetch({
      "POST /api/sandbox/start": json(409, { code: "sandbox_busy" }),
    });
    mount({ state: "stopped" });
    fireEvent.click(
      within(slot()!).getByRole("button", { name: en.sandboxStart }),
    );
    expect(calls.map((c) => `${c.method} ${c.url}`)).toEqual([
      "POST /api/sandbox/start",
    ]);
    const alert = await screen.findByRole("alert");
    expect(alert).toHaveTextContent(resources.en.errors.sandbox_busy);
  });

  it("stays away once dismissed until the state changes", () => {
    const { again } = mount({ state: "stopped" });
    fireEvent.click(
      within(slot()!).getByRole("button", {
        name: resources.en.notify.dismiss,
      }),
    );
    again({ state: "stopped" });
    expect(slot()).toBeNull();
    again({ state: "setup", busy: true });
    expect(slot()).toHaveTextContent(enShell.sandboxChipSetup);
  });
});
