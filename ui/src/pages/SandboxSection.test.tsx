import { act, fireEvent, render, screen, within } from "@testing-library/react";

import type { Sandbox } from "../api/types.gen";
import { formatDateTime } from "../i18n/format";
import { resources } from "../i18n/resources";
import { json, routeFetch } from "../test/routeFetch";
import { SandboxSection } from "./SandboxSection";

const en = resources.en.settings;
const errors = resources.en.errors;
const sep = String.fromCharCode(0x2002) + "·" + String.fromCharCode(0x2002);

const row = () => screen.getByRole("group", { name: en.sandbox });
const buttons = () =>
  within(row())
    .queryAllByRole("button")
    .map((b) => b.textContent);

afterEach(() => vi.unstubAllGlobals());

describe("SandboxSection", () => {
  it("shows the state, last use, flowd, memory and disk", () => {
    const lastUsedAt = "2026-11-26T13:05:00Z";
    render(
      <SandboxSection
        sandbox={{
          state: "warm",
          lastUsedAt,
          flowdVersion: "0.1.0-abc",
          memoryBytes: 1.5 * 1024 ** 3,
          diskBytes: 512 * 1024 ** 2,
        }}
      />,
    );
    expect(within(row()).getByRole("status")).toHaveTextContent(en.sandboxWarm);
    expect(within(row()).getByRole("status")).toHaveClass("pill-ok");
    expect(row().querySelector(".ds")?.textContent).toBe(
      [
        "Last used " + formatDateTime(new Date(lastUsedAt)),
        "flowd 0.1.0-abc",
        "Memory 1.5 GiB",
        "Disk 512 MiB",
      ].join(sep),
    );
    expect(buttons()).toEqual([en.sandboxStop, en.sandboxRebuild]);
  });

  it("says when the state is not known yet", () => {
    render(<SandboxSection />);
    expect(screen.getByRole("status")).toHaveTextContent(en.sandboxUnknown);
    expect(screen.queryByRole("button")).toBeNull();
  });

  it("says a setup or stop left behind and offers start and rebuild", () => {
    for (const [state, text] of [
      ["setup", en.sandboxStaleSetup],
      ["stopping", en.sandboxStaleStop],
    ] as const) {
      const { unmount } = render(<SandboxSection sandbox={{ state }} />);
      expect(within(row()).getByRole("status")).toHaveTextContent(text);
      expect(within(row()).getByRole("status")).toHaveClass("pill-err");
      // A setup's log is offered in state setup.
      expect(buttons()).toEqual(
        state === "setup"
          ? [en.sandboxStart, en.sandboxRebuild, resources.en.projects.setupLog]
          : [en.sandboxStart, en.sandboxRebuild],
      );
      unmount();
    }
  });

  it("shows what runs while busy and offers nothing that would wait", () => {
    for (const [state, text] of [
      ["setup", en.sandboxBusySetup],
      ["none", en.sandboxBusySetup],
      ["stopping", en.sandboxBusyStopping],
      ["warm", en.sandboxBusyWorking],
    ] as const) {
      const { unmount } = render(
        <SandboxSection sandbox={{ state, busy: true }} />,
      );
      expect(within(row()).getByRole("status")).toHaveTextContent(text);
      expect(within(row()).getByRole("status")).toHaveClass("pill-sun");
      // Nothing but the running setup's log.
      expect(buttons()).toEqual(
        state === "setup" ? [resources.en.projects.setupLog] : [],
      );
      expect(screen.getByText(en.sandboxBusyNote)).toBeInTheDocument();
      unmount();
    }
  });

  it("starts and stops it and leaves its state to the stream", async () => {
    const calls = routeFetch({
      "POST /api/sandbox/start": json(202, { state: "warm" }),
      "POST /api/sandbox/stop": json(409, { code: "sandbox_busy" }),
    });
    const { rerender } = render(
      <SandboxSection sandbox={{ state: "stopped" }} />,
    );
    await act(async () => {
      fireEvent.click(screen.getByRole("button", { name: en.sandboxStart }));
    });
    // The answer is not shown: the stream says when it runs.
    expect(within(row()).getByRole("status")).toHaveTextContent(
      en.sandboxStopped,
    );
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

  it("asks before a rebuild and drops the question once busy", async () => {
    const calls = routeFetch({
      "POST /api/sandbox/rebuild": json(202, { state: "setup", busy: true }),
    });
    const { rerender } = render(
      <SandboxSection sandbox={{ state: "warm", outdated: true }} />,
    );
    expect(screen.getByText(en.sandboxOutdatedHint)).toBeInTheDocument();
    fireEvent.click(screen.getByRole("button", { name: en.sandboxRebuild }));
    const ask = screen.getByRole("alertdialog");
    expect(ask).toHaveTextContent(en.confirmRebuild);
    fireEvent.click(within(ask).getByRole("button", { name: en.cancel }));
    expect(screen.queryByRole("alertdialog")).toBeNull();
    expect(calls).toHaveLength(0);
    // Asked again, the sandbox turns busy meanwhile: the question goes and
    // does not come back on its own.
    fireEvent.click(screen.getByRole("button", { name: en.sandboxRebuild }));
    rerender(<SandboxSection sandbox={{ state: "setup", busy: true }} />);
    expect(screen.queryByRole("alertdialog")).toBeNull();
    rerender(<SandboxSection sandbox={{ state: "warm" }} />);
    expect(screen.queryByRole("alertdialog")).toBeNull();
    fireEvent.click(screen.getByRole("button", { name: en.sandboxRebuild }));
    await act(async () => {
      fireEvent.click(
        screen.getByRole("button", { name: en.confirmRebuildAction }),
      );
    });
    expect(calls.map((c) => `${c.method} ${c.url}`)).toEqual([
      "POST /api/sandbox/rebuild",
    ]);
  });

  it("says why it failed and offers the setup log for a failed setup", async () => {
    const failed = (errorCode: Sandbox["errorCode"]): Sandbox => ({
      state: "failed",
      errorCode,
    });
    const { unmount } = render(
      <SandboxSection sandbox={failed("sandbox_network_missing")} />,
    );
    expect(
      screen.getByText(errors.sandbox_network_missing),
    ).toBeInTheDocument();
    expect(
      screen.queryByRole("button", { name: resources.en.projects.setupLog }),
    ).toBeNull();
    expect(buttons()).toEqual([en.sandboxStart, en.sandboxRebuild]);
    unmount();

    routeFetch({
      "GET /api/sandbox/setup-log": json(200, {
        state: "failed",
        lines: [
          { n: 1, text: "== dev/a (web): .flow/setup.sh ==" },
          { n: 2, text: "exit 1" },
        ],
      }),
    });
    render(<SandboxSection sandbox={failed("sandbox_setup_failed")} />);
    expect(screen.getByText(en.sandboxSetupFailed)).toBeInTheDocument();
    await act(async () => {
      fireEvent.click(
        screen.getByRole("button", { name: resources.en.projects.setupLog }),
      );
    });
    expect(
      screen.getByLabelText(resources.en.projects.setupLog).textContent,
    ).toBe("== dev/a (web): .flow/setup.sh ==\nexit 1");
  });

  it("offers the setup log while a setup runs and closes it once warm", async () => {
    const calls = routeFetch({
      "GET /api/sandbox/setup-log": json(200, {
        state: "setup",
        lines: [
          { n: 1, text: "== dev/a (web): .flow/setup.sh ==", header: true },
          { n: 2, text: "installing" },
        ],
      }),
    });
    const { rerender } = render(
      <SandboxSection sandbox={{ state: "setup", busy: true }} />,
    );
    await act(async () => {
      fireEvent.click(
        screen.getByRole("button", { name: resources.en.projects.setupLog }),
      );
    });
    expect(
      screen.getByLabelText(resources.en.projects.setupLog).textContent,
    ).toBe("== dev/a (web): .flow/setup.sh ==\ninstalling");
    expect(calls.map((c) => c.url)).toEqual([
      "/api/sandbox/setup-log?tail=1000",
    ]);
    rerender(<SandboxSection sandbox={{ state: "warm" }} />);
    expect(screen.queryByLabelText(resources.en.projects.setupLog)).toBeNull();
    expect(
      screen.queryByRole("button", { name: resources.en.projects.setupLog }),
    ).toBeNull();
  });

  it("shows a setup left behind its log without following it", async () => {
    vi.useFakeTimers({ toFake: ["setInterval", "clearInterval"] });
    try {
      const calls = routeFetch({
        "GET /api/sandbox/setup-log": json(200, {
          state: "setup",
          lines: [
            { n: 1, text: "== dev/a (web): .flow/setup.sh ==", header: true },
            { n: 2, text: "installing" },
          ],
        }),
      });
      render(<SandboxSection sandbox={{ state: "setup" }} />);
      await act(async () => {
        fireEvent.click(
          screen.getByRole("button", { name: resources.en.projects.setupLog }),
        );
      });
      expect(
        screen.getByLabelText(resources.en.projects.setupLog).textContent,
      ).toBe("== dev/a (web): .flow/setup.sh ==\ninstalling");
      await act(async () => {
        vi.advanceTimersByTime(6000);
      });
      expect(calls.map((c) => c.url)).toEqual([
        "/api/sandbox/setup-log?tail=1000",
      ]);
    } finally {
      vi.useRealTimers();
    }
  });
});
