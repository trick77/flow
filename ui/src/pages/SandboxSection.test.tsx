import { act, fireEvent, render, screen, within } from "@testing-library/react";

import type { Profile } from "../api/types.gen";
import { resources } from "../i18n/resources";
import { Notifications, resetNotices } from "../notify";
import { json, routeFetch } from "../test/routeFetch";
import { SandboxSection } from "./SandboxSection";

const en = resources.en.settings;
const errors = resources.en.errors;
const setupLog = resources.en.projects.setupLog;

const profile = { sandboxAutoUpdate: true } as Profile;

const row = () => screen.getByRole("group", { name: en.sandbox });
const buttons = () =>
  within(row())
    .queryAllByRole("button")
    .map((b) => b.textContent);

afterEach(() => {
  vi.unstubAllGlobals();
  act(() => resetNotices());
});

describe("SandboxSection", () => {
  it("shows the state and offers stop and rebuild while warm", () => {
    render(<SandboxSection sandbox={{ state: "warm" }} />);
    expect(within(row()).getByRole("status")).toHaveTextContent(en.sandboxWarm);
    expect(buttons()).toEqual([en.sandboxStop, en.sandboxRebuild]);
  });

  it("shows an outdated sandbox as an update pill, without prose", () => {
    render(<SandboxSection sandbox={{ state: "warm", outdated: true }} />);
    const pill = within(row()).getByText(en.sandboxUpdate);
    expect(pill).toHaveAttribute("title", en.sandboxOutdatedHint);
    expect(screen.queryByText(en.sandboxOutdatedHint)).not.toBeInTheDocument();
  });

  it("offers nothing that would wait while busy", async () => {
    routeFetch({
      "GET /api/sandbox/setup-log": json(200, {
        state: "setup",
        lines: [],
        run: "r1",
      }),
    });
    await act(async () =>
      render(<SandboxSection sandbox={{ state: "warm", busy: true }} />),
    );
    expect(buttons()).toEqual([]);
    expect(screen.getByText(en.sandboxBusyNote)).toBeInTheDocument();
  });

  it("starts and stops it and says why a stop failed", async () => {
    const calls = routeFetch({
      "POST /api/sandbox/start": json(202, { state: "warm" }),
      "POST /api/sandbox/stop": json(409, { code: "sandbox_busy" }),
    });
    render(<Notifications />);
    const { rerender } = render(
      <SandboxSection sandbox={{ state: "stopped" }} />,
    );
    await act(async () => {
      fireEvent.click(screen.getByRole("button", { name: en.sandboxStart }));
    });
    rerender(<SandboxSection sandbox={{ state: "warm" }} />);
    await act(async () => {
      fireEvent.click(screen.getByRole("button", { name: en.sandboxStop }));
    });
    expect(screen.getByRole("alert")).toHaveTextContent(errors.sandbox_busy);
    expect(calls.map((c) => `${c.method} ${c.url}`)).toEqual([
      "POST /api/sandbox/start",
      "POST /api/sandbox/stop",
    ]);
  });

  it("asks before a rebuild", async () => {
    const calls = routeFetch({
      "POST /api/sandbox/rebuild": json(202, { state: "setup", busy: true }),
    });
    render(<SandboxSection sandbox={{ state: "warm" }} />);
    fireEvent.click(screen.getByRole("button", { name: en.sandboxRebuild }));
    expect(screen.getByRole("alertdialog")).toHaveTextContent(
      en.confirmRebuild,
    );
    expect(calls).toHaveLength(0);
    await act(async () => {
      fireEvent.click(
        screen.getByRole("button", { name: en.confirmRebuildAction }),
      );
    });
    expect(calls.map((c) => c.url)).toEqual(["/api/sandbox/rebuild"]);
  });

  it("offers the setup log for a failed setup", async () => {
    routeFetch({
      "GET /api/sandbox/setup-log": json(200, {
        state: "failed",
        lines: [
          { n: 1, text: "== dev/a (web): .flow/setup.sh ==" },
          { n: 2, text: "exit 1" },
        ],
      }),
    });
    render(
      <SandboxSection
        sandbox={{ state: "failed", errorCode: "sandbox_setup_failed" }}
      />,
    );
    expect(
      screen.getByText(resources.en.notify.sandboxSetupFailed),
    ).toBeInTheDocument();
    await act(async () => {
      fireEvent.click(screen.getByRole("button", { name: setupLog }));
    });
    expect(screen.getByLabelText(setupLog).textContent).toBe(
      "== dev/a (web): .flow/setup.sh ==\nexit 1",
    );
  });

  it("shows the profile's auto-update switch and saves a change at once", async () => {
    const calls = routeFetch({
      "PATCH /api/profile": json(200, { sandboxAutoUpdate: false }),
    });
    render(<SandboxSection sandbox={{ state: "warm" }} profile={profile} />);
    const on = screen.getByRole("checkbox", { name: en.sandboxAutoUpdate });
    expect(on).toBeChecked();
    await act(async () => {
      fireEvent.click(on);
    });
    expect(on).not.toBeChecked();
    expect(calls[calls.length - 1]).toEqual({
      method: "PATCH",
      url: "/api/profile",
      body: { sandboxAutoUpdate: false },
    });
  });

  it("holds the switch while its save is under way", async () => {
    let answer: (r: Response) => void = () => {};
    const calls = routeFetch({
      "PATCH /api/profile": () =>
        new Promise<Response>((r) => {
          answer = r;
        }) as unknown as Response,
    });
    render(<SandboxSection sandbox={{ state: "warm" }} profile={profile} />);
    const on = screen.getByRole("checkbox", { name: en.sandboxAutoUpdate });
    await act(async () => {
      fireEvent.click(on);
    });
    expect(on).toBeDisabled();
    expect(calls).toHaveLength(1);
    await act(async () => answer(json(200, { sandboxAutoUpdate: false })));
    expect(on).toBeEnabled();
    expect(on).not.toBeChecked();
  });

  it("puts the switch back and says why when the save fails", async () => {
    routeFetch({ "PATCH /api/profile": json(500, { code: "internal" }) });
    render(<Notifications />);
    render(<SandboxSection sandbox={{ state: "warm" }} profile={profile} />);
    const on = screen.getByRole("checkbox", { name: en.sandboxAutoUpdate });
    await act(async () => {
      fireEvent.click(on);
    });
    expect(on).toBeChecked();
    expect(screen.getByRole("alert")).toHaveTextContent(errors.internal);
  });

  it("holds its switch back until the profile is known", () => {
    render(<SandboxSection sandbox={{ state: "warm" }} />);
    expect(
      screen.getByRole("checkbox", { name: en.sandboxAutoUpdate }),
    ).toBeDisabled();
  });

  it("keeps the switch where the owner put it through a profile read", async () => {
    routeFetch({
      "PATCH /api/profile": json(200, { sandboxAutoUpdate: false }),
    });
    const { rerender } = render(
      <SandboxSection sandbox={{ state: "warm" }} profile={profile} />,
    );
    const on = screen.getByRole("checkbox", { name: en.sandboxAutoUpdate });
    await act(async () => {
      fireEvent.click(on);
    });
    expect(on).not.toBeChecked();
    // The profile reads around the save hand new objects; one holding the
    // value Settings was loaded with (a read that landed before the save)
    // does not take the switch back.
    rerender(
      <SandboxSection
        sandbox={{ state: "warm" }}
        profile={{ ...profile, configSync: { state: "synced" } }}
      />,
    );
    expect(on).not.toBeChecked();
  });
});
