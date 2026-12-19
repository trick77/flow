import { act, fireEvent, render, screen, within } from "@testing-library/react";

import type { Sandbox } from "../api/types.gen";
import { formatDateTime } from "../i18n/format";
import { resources } from "../i18n/resources";
import { json, routeFetch } from "../test/routeFetch";
import { Notifications } from "./Notifications";
import { NOTICE_MS, resetNotices } from "./store";
import { useSandboxUpdateNotice } from "./useSandboxUpdateNotice";

const enShell = resources.en.shell;
const errors = resources.en.errors;

const AT = "2026-11-26T14:05:00Z";
const AT2 = "2026-11-27T08:30:00Z";
const when = formatDateTime(new Date(AT));

// updated is a warm sandbox that rebuilt itself at AT: Claude Code came
// from 2.1.0 to 2.1.3, OpenCode did not change.
function updated(over: Partial<Sandbox> = {}): Sandbox {
  return {
    state: "warm",
    autoUpdate: {
      at: AT,
      from: [
        { id: "claude", version: "2.1.0" },
        { id: "opencode", version: "0.9.0" },
      ],
    },
    harnesses: [
      { id: "claude", version: "2.1.3" },
      { id: "opencode", version: "0.9.0" },
    ],
    ...over,
  };
}

function Harness({ sandbox }: { sandbox: Sandbox | null }) {
  useSandboxUpdateNotice(sandbox);
  return <Notifications />;
}

// Bare is the hook alone, without the stack (an unmount's clear shows).
function Bare({ sandbox }: { sandbox: Sandbox | null }) {
  useSandboxUpdateNotice(sandbox);
  return null;
}

const slot = () =>
  document.querySelector<HTMLElement>(
    '.sb-toast[data-notice="sandbox-update"]',
  );

// mount renders the hook and the stack at sb; again moves it to the next
// state.
function mount(sb: Sandbox | null) {
  const view = render(<Harness sandbox={sb} />);
  const again = (next: Sandbox | null) =>
    view.rerender(<Harness sandbox={next} />);
  return { again, ...view };
}

afterEach(() => {
  act(() => resetNotices());
  vi.useRealTimers();
  vi.unstubAllGlobals();
});

describe("useSandboxUpdateNotice", () => {
  it("shows the versions the rebuild brought and when it ran", () => {
    mount(updated());
    expect(slot()).toHaveTextContent(enShell.sandboxUpdated);
    expect(slot()).toHaveTextContent("Claude Code 2.1.0 → 2.1.3");
    expect(slot()).toHaveTextContent(when);
    // The harness that did not change says nothing.
    expect(slot()).not.toHaveTextContent("OpenCode");
  });

  it("says only where the rebuild came from when nothing changed", () => {
    mount(
      updated({
        harnesses: [
          { id: "claude", version: "2.1.0" },
          { id: "opencode", version: "0.9.0" },
        ],
      }),
    );
    expect(slot()).toHaveTextContent(enShell.sandboxUpdatedRebuilt);
    expect(slot()).toHaveTextContent(when);
    expect(slot()).not.toHaveTextContent("→");
  });

  it("stays until the owner closes it", () => {
    vi.useFakeTimers();
    mount(updated());
    act(() => vi.advanceTimersByTime(NOTICE_MS * 10));
    expect(slot()).not.toBeNull();
  });

  it("marks it seen on close and takes the notice down", async () => {
    const calls = routeFetch({
      "POST /api/sandbox/auto-update/seen": json(200, { state: "warm" }),
    });
    mount(updated());
    await act(async () => {
      fireEvent.click(
        within(slot()!).getByRole("button", {
          name: resources.en.notify.dismiss,
        }),
      );
    });
    expect(calls).toEqual([
      {
        method: "POST",
        url: "/api/sandbox/auto-update/seen",
        body: { at: AT },
      },
    ]);
    expect(slot()).toBeNull();
  });

  it("keeps the notice up and says why when the ask is refused", async () => {
    routeFetch({
      "POST /api/sandbox/auto-update/seen": json(500, { code: "internal" }),
    });
    mount(updated());
    await act(async () => {
      fireEvent.click(
        within(slot()!).getByRole("button", {
          name: resources.en.notify.dismiss,
        }),
      );
    });
    expect(slot()).not.toBeNull();
    const alert = await screen.findByRole("alert");
    expect(alert).toHaveTextContent(enShell.sandboxUpdateSeenFailed);
    expect(alert).toHaveTextContent(errors.internal);
  });

  it("leaves a newer rebuild's notice alone when the older one's ask answers", async () => {
    let answer: (r: Response) => void = () => undefined;
    routeFetch({
      "POST /api/sandbox/auto-update/seen": (() =>
        new Promise<Response>(
          (resolve) => (answer = resolve),
        )) as unknown as () => Response,
    });
    const { again } = mount(updated());
    fireEvent.click(
      within(slot()!).getByRole("button", {
        name: resources.en.notify.dismiss,
      }),
    );
    const newer = updated({
      autoUpdate: { at: AT2, from: [{ id: "claude", version: "2.1.3" }] },
      harnesses: [{ id: "claude", version: "2.2.0" }],
    });
    again(newer);
    expect(slot()).toHaveTextContent("Claude Code 2.1.3 → 2.2.0");
    await act(async () => answer(json(500, { code: "internal" })));
    await screen.findByRole("alert");
    expect(slot()).toHaveTextContent("Claude Code 2.1.3 → 2.2.0");
    expect(slot()).not.toHaveTextContent("2.1.0");
  });

  it("shows no notice again after unmount when the ask is refused", async () => {
    let answer: (r: Response) => void = () => undefined;
    routeFetch({
      "POST /api/sandbox/auto-update/seen": (() =>
        new Promise<Response>(
          (resolve) => (answer = resolve),
        )) as unknown as () => Response,
    });
    const hook = render(<Bare sandbox={updated()} />);
    render(<Notifications />);
    fireEvent.click(
      within(slot()!).getByRole("button", {
        name: resources.en.notify.dismiss,
      }),
    );
    hook.unmount();
    await act(async () => answer(json(500, { code: "internal" })));
    await screen.findByRole("alert");
    expect(slot()).toBeNull();
  });

  it("takes the notice down when the stream marks it seen", () => {
    const { again } = mount(updated());
    expect(slot()).not.toBeNull();
    again({ state: "warm" });
    expect(slot()).toBeNull();
  });

  it("shows a newer rebuild as a new one", () => {
    const { again } = mount(updated());
    again(
      updated({
        autoUpdate: {
          at: AT2,
          from: [{ id: "claude", version: "2.1.3" }],
        },
        harnesses: [{ id: "claude", version: "2.2.0" }],
      }),
    );
    expect(slot()).toHaveTextContent("Claude Code 2.1.3 → 2.2.0");
    expect(slot()).not.toHaveTextContent("2.1.0");
  });

  it("takes the notice down when the app goes away", () => {
    const hook = render(<Bare sandbox={updated()} />);
    render(<Notifications />);
    expect(slot()).not.toBeNull();
    hook.unmount();
    expect(slot()).toBeNull();
  });
});
