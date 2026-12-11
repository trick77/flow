import { act, fireEvent, render, screen, within } from "@testing-library/react";

import type { Sandbox } from "../api/types.gen";
import { formatDateTime } from "../i18n/format";
import { resources } from "../i18n/resources";
import { Notifications, resetNotices } from "../notify";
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

// A setup log with a line, and one without (no repository has a setup script).
const withLines = () =>
  json(200, {
    state: "setup",
    lines: [
      { n: 1, text: "== dev/a (web): .flow/setup.sh ==", header: true },
      { n: 2, text: "installing" },
    ],
    run: "r1",
  });
const empty = () =>
  json(200, { state: "setup", lines: [], run: "e3b0c44298fc1c14" });

afterEach(() => {
  vi.unstubAllGlobals();
  act(() => resetNotices());
});

describe("SandboxSection", () => {
  it("shows the state, last use and flowd", () => {
    const lastUsedAt = "2026-11-26T13:05:00Z";
    render(
      <SandboxSection
        sandbox={{
          state: "warm",
          lastUsedAt,
          flowdVersion: "0.1.0-abc",
        }}
      />,
    );
    expect(within(row()).getByRole("status")).toHaveTextContent(en.sandboxWarm);
    expect(within(row()).getByRole("status")).toHaveClass("pill-ok");
    expect(row().querySelector(".ds")?.textContent).toBe(
      [
        "Last used " + formatDateTime(new Date(lastUsedAt)),
        "flowd 0.1.0-abc",
      ].join(sep),
    );
    expect(buttons()).toEqual([en.sandboxStop, en.sandboxRebuild]);
  });

  it("says when the state is not known yet", () => {
    render(<SandboxSection />);
    expect(screen.getByRole("status")).toHaveTextContent(en.sandboxUnknown);
    expect(screen.queryByRole("button")).toBeNull();
  });

  it("says a setup or stop left behind and offers start and rebuild", async () => {
    routeFetch({ "GET /api/sandbox/setup-log": withLines() });
    for (const [state, text] of [
      ["setup", en.sandboxStaleSetup],
      ["stopping", en.sandboxStaleStop],
    ] as const) {
      const { unmount } = await act(async () =>
        render(<SandboxSection sandbox={{ state }} />),
      );
      expect(within(row()).getByRole("status")).toHaveTextContent(text);
      expect(within(row()).getByRole("status")).toHaveClass("pill-err");
      // A setup's log is offered in state setup, once it has lines.
      expect(buttons()).toEqual(
        state === "setup"
          ? [en.sandboxStart, en.sandboxRebuild, resources.en.projects.setupLog]
          : [en.sandboxStart, en.sandboxRebuild],
      );
      unmount();
    }
  });

  it("shows what runs while busy and offers nothing that would wait", async () => {
    routeFetch({ "GET /api/sandbox/setup-log": withLines() });
    for (const [state, text] of [
      ["setup", en.sandboxBusySetup],
      ["none", en.sandboxBusySetup],
      ["stopping", en.sandboxBusyStopping],
      ["warm", en.sandboxBusyWorking],
    ] as const) {
      const { unmount } = await act(async () =>
        render(<SandboxSection sandbox={{ state, busy: true }} />),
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

  it("names the step that runs, above the busy note", async () => {
    routeFetch({ "GET /api/sandbox/setup-log": withLines() });
    const { rerender } = await act(async () =>
      render(
        <SandboxSection
          sandbox={{
            state: "setup",
            busy: true,
            step: "checkout",
            stepRepo: "a/b",
          }}
        />,
      ),
    );
    const step = screen.getByText("Fetching a/b…");
    expect(step).toHaveClass("conn-note", "ds");
    expect(step.nextElementSibling).toHaveTextContent(en.sandboxBusyNote);
    await act(async () =>
      rerender(<SandboxSection sandbox={{ state: "setup", busy: true }} />),
    );
    expect(screen.queryByText("Fetching a/b…")).toBeNull();
    expect(screen.getByText(en.sandboxBusyNote)).toBeInTheDocument();
  });

  it("starts and stops it and leaves its state to the stream", async () => {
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
    // The answer is not shown: the stream says when it runs.
    expect(within(row()).getByRole("status")).toHaveTextContent(
      en.sandboxStopped,
    );
    expect(within(row()).getByText(en.sandboxStoppedNote)).toBeInTheDocument();
    rerender(<SandboxSection sandbox={{ state: "warm" }} />);
    expect(within(row()).queryByText(en.sandboxStoppedNote)).toBeNull();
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
      "GET /api/sandbox/setup-log": empty(),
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
    expect(calls.filter((c) => c.method === "POST").map((c) => c.url)).toEqual([
      "/api/sandbox/rebuild",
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

  it("offers no setup log while a setup's log is empty, until it has lines", async () => {
    vi.useFakeTimers({ toFake: ["setInterval", "clearInterval"] });
    try {
      const calls = routeFetch({
        "GET /api/sandbox/setup-log": [
          empty(),
          json(503, { code: "sandbox_unavailable" }),
          withLines(),
        ],
      });
      await act(async () => {
        render(<SandboxSection sandbox={{ state: "setup", busy: true }} />);
      });
      expect(buttons()).toEqual([]);
      // A failed read counts as no lines; asking goes on.
      await act(async () => {
        vi.advanceTimersByTime(2000);
      });
      expect(buttons()).toEqual([]);
      await act(async () => {
        vi.advanceTimersByTime(2000);
      });
      expect(buttons()).toEqual([resources.en.projects.setupLog]);
      expect(calls.map((c) => c.url)).toEqual([
        "/api/sandbox/setup-log?tail=1",
        "/api/sandbox/setup-log?tail=1",
        "/api/sandbox/setup-log?tail=1",
      ]);
    } finally {
      vi.useRealTimers();
    }
  });

  it("asks a setup left behind once and does not follow it", async () => {
    vi.useFakeTimers({ toFake: ["setInterval", "clearInterval"] });
    try {
      const calls = routeFetch({ "GET /api/sandbox/setup-log": empty() });
      await act(async () => {
        render(<SandboxSection sandbox={{ state: "setup" }} />);
      });
      await act(async () => {
        vi.advanceTimersByTime(10000);
      });
      expect(buttons()).toEqual([en.sandboxStart, en.sandboxRebuild]);
      expect(calls.map((c) => c.url)).toEqual([
        "/api/sandbox/setup-log?tail=1",
      ]);
    } finally {
      vi.useRealTimers();
    }
  });

  it("takes the offer back when a new run's log is empty", async () => {
    vi.useFakeTimers({ toFake: ["setInterval", "clearInterval"] });
    try {
      routeFetch({
        "GET /api/sandbox/setup-log": [
          withLines(),
          withLines(),
          // flowd does not answer: no run, the offer stays.
          json(200, { state: "setup", lines: [], run: "" }),
          empty(),
        ],
      });
      // A setup to warm and into a new setup, batched: this component sees
      // the state setup throughout.
      const { rerender } = await act(async () =>
        render(<SandboxSection sandbox={{ state: "setup", busy: true }} />),
      );
      expect(buttons()).toEqual([resources.en.projects.setupLog]);
      rerender(
        <SandboxSection
          sandbox={{
            state: "setup",
            busy: true,
            lastUsedAt: "2026-12-05T13:00:00Z",
          }}
        />,
      );
      for (let i = 0; i < 2; i++) {
        await act(async () => {
          vi.advanceTimersByTime(2000);
        });
        expect(buttons()).toEqual([resources.en.projects.setupLog]);
      }
      await act(async () => {
        vi.advanceTimersByTime(2000);
      });
      expect(buttons()).toEqual([]);
    } finally {
      vi.useRealTimers();
    }
  });

  it("opens a rebuild after a failed setup with its log closed", async () => {
    routeFetch({ "GET /api/sandbox/setup-log": withLines() });
    const { rerender } = render(
      <SandboxSection
        sandbox={{ state: "failed", errorCode: "sandbox_setup_failed" }}
      />,
    );
    await act(async () => {
      fireEvent.click(
        screen.getByRole("button", { name: resources.en.projects.setupLog }),
      );
    });
    expect(
      screen.getByLabelText(resources.en.projects.setupLog),
    ).toBeInTheDocument();
    await act(async () => {
      rerender(<SandboxSection sandbox={{ state: "setup", busy: true }} />);
    });
    const toggle = screen.getByRole("button", {
      name: resources.en.projects.setupLog,
    });
    expect(toggle).toHaveAttribute("aria-expanded", "false");
    expect(screen.queryByLabelText(resources.en.projects.setupLog)).toBeNull();
  });

  it("asks again for a setup started after one that had lines", async () => {
    const calls = routeFetch({
      "GET /api/sandbox/setup-log": [withLines(), empty()],
    });
    const { rerender } = await act(async () =>
      render(<SandboxSection sandbox={{ state: "setup", busy: true }} />),
    );
    expect(buttons()).toEqual([resources.en.projects.setupLog]);
    rerender(<SandboxSection sandbox={{ state: "warm" }} />);
    await act(async () => {
      rerender(<SandboxSection sandbox={{ state: "setup", busy: true }} />);
    });
    expect(buttons()).toEqual([]);
    expect(calls.map((c) => c.url)).toEqual([
      "/api/sandbox/setup-log?tail=1",
      "/api/sandbox/setup-log?tail=1",
    ]);
  });

  it("offers the setup log while a setup runs and closes it once warm", async () => {
    const calls = routeFetch({ "GET /api/sandbox/setup-log": withLines() });
    const { rerender } = await act(async () =>
      render(<SandboxSection sandbox={{ state: "setup", busy: true }} />),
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
      "/api/sandbox/setup-log?tail=1",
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
      const calls = routeFetch({ "GET /api/sandbox/setup-log": withLines() });
      await act(async () => {
        render(<SandboxSection sandbox={{ state: "setup" }} />);
      });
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
        "/api/sandbox/setup-log?tail=1",
        "/api/sandbox/setup-log?tail=1000",
      ]);
    } finally {
      vi.useRealTimers();
    }
  });
});
