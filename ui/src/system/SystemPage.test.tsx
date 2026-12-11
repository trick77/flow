import { act, fireEvent, render, screen, within } from "@testing-library/react";

import type {
  Harness,
  Sandbox,
  SystemHistory,
  SystemOperations,
  SystemStatus,
} from "../api/types.gen";
import { formatBytes } from "../i18n/format";
import { resources } from "../i18n/resources";
import { json, routeFetch, type Answer } from "../test/routeFetch";
import { SystemPage } from "./SystemPage";

const en = resources.en.system;
const errors = resources.en.errors;
const STORAGE = "flow:system-page:v1";
const GB = 1024 ** 3;

const live = (over: Partial<NonNullable<SystemStatus["live"]>> = {}) => ({
  cpuSomeAvg10: 12,
  cpuFullAvg10: 3,
  memCurrent: 9.4 * GB,
  memMax: 16 * GB,
  processes: 412,
  processLimit: 4096,
  disks: [
    { mount: "/", total: 60 * GB, used: 21.3 * GB },
    { mount: "/srv/flow-work", total: 100 * GB, used: 83.1 * GB },
    { mount: "/data", total: 10 * GB, used: 1 * GB },
  ],
  sizes: [
    { kind: "cache" as const, name: "go-build", bytes: 18.4 * GB },
    { kind: "project" as const, name: "flow", bytes: 5.8 * GB },
    { kind: "logs" as const, name: "logs", bytes: 0.7 * GB },
  ],
  sizedAt: new Date(Date.now() - 6 * 60_000).toISOString(),
  ...over,
});

function status(over: Partial<SystemStatus> = {}): SystemStatus {
  return {
    version: "0.1.152",
    startedAt: new Date(Date.now() - (6 * 24 + 4) * 3_600_000).toISOString(),
    databaseBytes: 184 * 1024 ** 2,
    hostMemoryBytes: 64 * GB,
    live: live(),
    ...over,
  };
}

const sandbox: Sandbox = {
  state: "warm",
  flowdVersion: "0.1.150",
  lastUsedAt: new Date(Date.now() - 2 * 60_000).toISOString(),
};

const harnesses: Harness[] = [
  {
    id: "claude",
    name: "Claude Code",
    pinned: "2.1.31",
    latest: "2.1.34",
    updateAvailable: true,
    outdated: false,
  },
];

function history(points = 3): SystemHistory {
  const to = Date.parse("2026-12-11T13:00:00Z");
  const step = 900;
  return {
    from: new Date(to - 96 * step * 1000).toISOString(),
    to: new Date(to).toISOString(),
    stepSeconds: step,
    points: Array.from({ length: points }, (_, i) => ({
      at: new Date(to - (points - i) * step * 1000).toISOString(),
      cpuAvg: 10 + i,
      cpuMax: 40 + i,
      memAvg: (8 + i) * GB,
      memMax: (12 + i) * GB,
      memLimit: 16 * GB,
      processesAvg: 300,
      processesMax: 900,
      processLimit: 4096,
    })),
  };
}

function operations(over: Partial<SystemOperations> = {}): SystemOperations {
  return {
    from: "2026-12-10T13:00:00Z",
    to: "2026-12-11T13:00:00Z",
    sessionsRunning: 3,
    sessionsWaiting: 2,
    sessionsIdle: 11,
    turns: 248,
    turnErrors: 4,
    counters: [
      { counter: "turn_error", count: 4 },
      { counter: "turn_lost", count: 0 },
      { counter: "provider_error", count: 2 },
      { counter: "flow_restart", count: 1 },
    ],
    waits: [
      { reason: "owner_approval", totalMs: 192 * 60_000, count: 14 },
      { reason: "owner_question", totalMs: 100 * 60_000, count: 1 },
      { reason: "owner_plan", totalMs: 52 * 60_000, count: 4 },
      { reason: "check_queue", totalMs: 0, count: 0 },
      { reason: "started_sessions", totalMs: 5 * 60_000, count: 2 },
      { reason: "mystery_wait", totalMs: 60_000, count: 1 },
    ],
    ...over,
  };
}

// held answers with body once released.
function held(body: unknown) {
  let controller!: ReadableStreamDefaultController<Uint8Array>;
  const stream = new ReadableStream<Uint8Array>({
    start(c) {
      controller = c;
    },
  });
  return {
    response: new Response(stream, { status: 200 }),
    release() {
      controller.enqueue(new TextEncoder().encode(JSON.stringify(body)));
      controller.close();
    },
  };
}

function routes(over: Record<string, Answer | Answer[]> = {}) {
  return routeFetch({
    "GET /api/system": json(200, status()),
    "GET /api/sandbox": json(200, sandbox),
    "GET /api/harnesses": json(200, harnesses),
    "GET /api/system/history": json(200, history()),
    "GET /api/system/operations": json(200, operations()),
    ...over,
  });
}

async function show() {
  let view: ReturnType<typeof render> | undefined;
  await act(async () => {
    view = render(<SystemPage />);
  });
  return view!;
}

const section = (name: string) => screen.getByRole("region", { name });
const urls = (calls: { url: string }[], path: string) =>
  calls.filter((c) => c.url.split("?")[0] === path);

let hidden = false;

beforeAll(() => {
  Object.defineProperty(document, "hidden", {
    configurable: true,
    get: () => hidden,
  });
});

afterEach(() => {
  hidden = false;
  localStorage.removeItem(STORAGE);
  vi.unstubAllGlobals();
});

describe("SystemPage", () => {
  it("renders the four sections", async () => {
    routes();
    await show();
    const versions = section(en.versions);
    expect(within(versions).getByText("flow 0.1.152")).toBeInTheDocument();
    expect(within(versions).getByText("0.1.150")).toBeInTheDocument();
    expect(within(versions).getByText("Claude Code")).toBeInTheDocument();
    expect(within(versions).getByText(en.updateAvailable)).toBeInTheDocument();
    expect(within(versions).getByText(en.stateWarm)).toHaveClass("tone-warm");
    expect(versions).toHaveTextContent("6d 4h");

    const res = section(en.resources);
    expect(within(res).getAllByRole("meter")).toHaveLength(3);
    expect(res.querySelector('[data-row="cpu"] .sys-res-h')).toHaveTextContent(
      en.cpu + "12%",
    );
    expect(
      res.querySelector('[data-row="memory"] .sys-res-sub'),
    ).toHaveTextContent(/^9\.4 GB of 16 GB\s·\s59%$/);
    expect(res).toHaveTextContent(en.hostMemory + " 64 GB");

    const storage = section(en.storage);
    expect(within(storage).getByText(en.diskRoot)).toBeInTheDocument();
    expect(within(storage).getByText(en.diskWork)).toBeInTheDocument();
    // An unknown mount goes by its path, as name and as the mono line.
    expect(within(storage).getAllByText("/data")).toHaveLength(2);
    expect(within(storage).getByText(en.sizeGoBuild)).toBeInTheDocument();
    expect(within(storage).getByText(en.sizeLogs)).toBeInTheDocument();
    expect(within(storage).getByText(en.kindProject)).toBeInTheDocument();
    expect(within(storage).queryByText(en.sizeDocker)).toBeNull();
    expect(storage).toHaveTextContent("Sizes measured 6m ago");
    expect(within(storage).getByText(en.database)).toBeInTheDocument();
    expect(within(storage).getByText("184 MB")).toBeInTheDocument();

    const ops = section(en.operations);
    expect(within(ops).getByText("248")).toBeInTheDocument();
    expect(within(ops).getByText("1.6%")).toBeInTheDocument();
  });

  it("labels counters and waits, an unknown reason by its code", async () => {
    routes();
    await show();
    const ops = section(en.operations);
    for (const label of [
      en.counterTurnError,
      en.counterTurnLost,
      en.counterProviderError,
      en.counterFlowRestart,
      en.waitOwnerApproval,
      en.waitOwnerQuestion,
      en.waitOwnerPlan,
      en.waitCheckQueue,
      en.waitStartedSessions,
      "mystery_wait",
    ]) {
      expect(within(ops).getByText(label)).toBeInTheDocument();
    }
    expect(within(ops).getByText("3h 12m")).toBeInTheDocument();
    expect(within(ops).getByText("14 times")).toBeInTheDocument();
    expect(within(ops).getAllByText("1 time")).toHaveLength(2);
  });

  it("shows a stopped sandbox: a note, no meters, the database still", async () => {
    routes({
      "GET /api/system": json(200, status({ live: undefined })),
      "GET /api/sandbox": json(200, { ...sandbox, state: "stopped" }),
    });
    await show();
    expect(within(section(en.versions)).getByText(en.stateStopped)).toHaveClass(
      "tone-down",
    );
    const res = section(en.resources);
    expect(res).toHaveTextContent("Sandbox is stopped. Showing history up to");
    expect(screen.queryByRole("meter")).toBeNull();
    expect(within(res).getAllByText(en.notRunning)).toHaveLength(3);
    const storage = section(en.storage);
    expect(within(storage).getByText(en.storageStopped)).toBeInTheDocument();
    expect(within(storage).getByText(en.database)).toBeInTheDocument();
  });

  it("says the sandbox is stopped without any history", async () => {
    routes({
      "GET /api/system": json(200, status({ live: undefined })),
      "GET /api/sandbox": json(200, { ...sandbox, state: "none" }),
      "GET /api/system/history": json(200, history(0)),
    });
    await show();
    expect(screen.getByText(en.stopped)).toBeInTheDocument();
    expect(screen.getAllByText(en.noSamples)).toHaveLength(3);
  });

  it("calls a failed sandbox stopped too", async () => {
    routes({
      "GET /api/system": json(200, status({ live: undefined })),
      "GET /api/sandbox": json(200, { ...sandbox, state: "failed" }),
    });
    await show();
    const res = section(en.resources);
    expect(res).toHaveTextContent("Sandbox is stopped. Showing history up to");
    expect(within(res).getAllByText(en.notRunning)).toHaveLength(3);
    expect(
      within(section(en.storage)).getByText(en.storageStopped),
    ).toBeInTheDocument();
  });

  it.each(["warm", "setup", "stopping"] as const)(
    "says the figures are unavailable, not stopped, while %s",
    async (state) => {
      routes({
        "GET /api/system": json(200, status({ live: undefined })),
        "GET /api/sandbox": json(200, { ...sandbox, state }),
      });
      await show();
      const res = section(en.resources);
      expect(within(res).getByText(en.unavailableNote)).toBeInTheDocument();
      expect(res).not.toHaveTextContent(en.stopped);
      expect(screen.queryByRole("meter")).toBeNull();
      expect(within(res).getAllByText(en.unavailable)).toHaveLength(3);
      expect(within(res).queryByText(en.notRunning)).toBeNull();
      const storage = section(en.storage);
      expect(
        within(storage).getByText(en.storageUnavailable),
      ).toBeInTheDocument();
      expect(within(storage).queryByText(en.storageStopped)).toBeNull();
      expect(within(storage).getByText(en.database)).toBeInTheDocument();
    },
  );

  it("has no memory meter without a limit", async () => {
    routes({
      "GET /api/system": json(200, status({ live: live({ memMax: 0 }) })),
    });
    await show();
    expect(screen.getByText(en.noLimit)).toBeInTheDocument();
    expect(screen.queryByRole("meter", { name: en.memory })).toBeNull();
  });

  it("measures sizes before listing them", async () => {
    routes({
      "GET /api/system": json(
        200,
        status({ live: live({ sizedAt: undefined, sizes: [] }) }),
      ),
    });
    await show();
    expect(screen.getByText(en.measuring)).toBeInTheDocument();
    expect(screen.queryByText(en.sizeGoBuild)).toBeNull();
  });

  it("lists docker data only when it was measured", async () => {
    routes({
      "GET /api/system": json(
        200,
        status({
          live: live({
            sizes: [{ kind: "docker", name: "docker", bytes: 12.9 * GB }],
          }),
        }),
      ),
    });
    await show();
    expect(screen.getByText(en.sizeDocker)).toBeInTheDocument();
    expect(screen.getByText(formatBytes(12.9 * GB))).toBeInTheDocument();
  });

  it("shows a failed operations read in its section, the others still", async () => {
    routes({
      "GET /api/system/operations": json(500, { code: "internal" }),
    });
    await show();
    expect(within(section(en.operations)).getByRole("alert")).toHaveTextContent(
      errors.internal,
    );
    expect(within(section(en.versions)).queryByRole("alert")).toBeNull();
    expect(screen.getByText("flow 0.1.152")).toBeInTheDocument();
    expect(screen.getAllByRole("meter").length).toBeGreaterThan(0);
  });

  it("opens in one step once every first read is in", async () => {
    const list = held(harnesses);
    routes({ "GET /api/harnesses": list.response });
    // The grace never runs out here: only the last answer reveals the page.
    await act(async () => {
      render(<SystemPage grace={3_600_000} />);
    });
    expect(screen.queryByRole("heading", { name: en.versions })).toBeNull();
    expect(screen.queryByText(en.loading)).toBeNull();
    await act(async () => list.release());
    expect(
      await screen.findByRole("heading", { name: en.versions }),
    ).toBeInTheDocument();
    // Everything came with it: no section still loading.
    expect(screen.getByText("Claude Code")).toBeInTheDocument();
    expect(screen.getByText("flow 0.1.152")).toBeInTheDocument();
    expect(screen.getAllByRole("meter").length).toBeGreaterThan(0);
    expect(screen.queryByText(en.loading)).toBeNull();
  });

  it("shows what it has once a read keeps it waiting past the grace", async () => {
    const list = held(harnesses);
    routes({ "GET /api/harnesses": list.response });
    await show();
    // The grace is the least it waits; the hang guard is the test timeout.
    expect(await screen.findByText("flow 0.1.152")).toBeInTheDocument();
    expect(screen.queryByText("Claude Code")).toBeNull();
    await act(async () => list.release());
    expect(await screen.findByText("Claude Code")).toBeInTheDocument();
  });

  it("reads the history again for a new range and keeps it", async () => {
    const calls = routes();
    await show();
    await act(async () => {
      fireEvent.click(
        within(section(en.resources)).getByRole("radio", { name: "7d" }),
      );
    });
    expect(urls(calls, "/api/system/history").map((c) => c.url)).toEqual([
      "/api/system/history?range=24h",
      "/api/system/history?range=7d",
    ]);
    expect(JSON.parse(localStorage.getItem(STORAGE) ?? "{}")).toEqual({
      history: "7d",
      operations: "24h",
    });
  });

  it("restores the ranges, unknown ones as 24h", async () => {
    localStorage.setItem(
      STORAGE,
      JSON.stringify({ history: "14d", operations: "1y" }),
    );
    const calls = routes();
    await show();
    expect(urls(calls, "/api/system/history")[0].url).toBe(
      "/api/system/history?range=14d",
    );
    expect(urls(calls, "/api/system/operations")[0].url).toBe(
      "/api/system/operations?range=24h",
    );
    expect(
      within(section(en.resources)).getByRole("radio", { name: "14d" }),
    ).toHaveAttribute("aria-checked", "true");
  });

  it("reads the operations again every minute while visible", async () => {
    vi.useFakeTimers({ toFake: ["setInterval", "clearInterval"] });
    try {
      const calls = routes({
        "GET /api/system/operations": [
          json(200, operations()),
          json(200, operations({ sessionsRunning: 7 })),
          json(200, operations({ sessionsRunning: 9 })),
        ],
      });
      const view = await show();
      const ops = () => urls(calls, "/api/system/operations").length;
      expect(ops()).toBe(1);

      await act(async () => {
        vi.advanceTimersByTime(59_000);
      });
      expect(ops()).toBe(1);
      await act(async () => {
        vi.advanceTimersByTime(1000);
      });
      expect(ops()).toBe(2);
      expect(within(section(en.operations)).getByText("7")).toBeInTheDocument();

      hidden = true;
      await act(async () => {
        vi.advanceTimersByTime(180_000);
      });
      expect(ops()).toBe(2);

      hidden = false;
      await act(async () => {
        document.dispatchEvent(new Event("visibilitychange"));
      });
      expect(ops()).toBe(3);
      expect(within(section(en.operations)).getByText("9")).toBeInTheDocument();

      view.unmount();
      await act(async () => {
        vi.advanceTimersByTime(180_000);
      });
      expect(ops()).toBe(3);
    } finally {
      vi.useRealTimers();
    }
  });

  it("polls while visible, after a failure too, and stops on unmount", async () => {
    vi.useFakeTimers({ toFake: ["setInterval", "clearInterval"] });
    try {
      const calls = routes({
        "GET /api/system": [
          json(200, status()),
          json(503, { code: "sandbox_unavailable" }),
          json(200, status({ version: "0.1.153" })),
        ],
      });
      const view = await show();
      const system = () => urls(calls, "/api/system").length;
      expect(system()).toBe(1);

      await act(async () => {
        vi.advanceTimersByTime(5000);
      });
      expect(system()).toBe(2);
      // The failure shows, the last good answer stays.
      expect(within(section(en.versions)).getByRole("alert")).toHaveTextContent(
        errors.sandbox_unavailable,
      );
      expect(screen.getByText("flow 0.1.152")).toBeInTheDocument();

      hidden = true;
      await act(async () => {
        vi.advanceTimersByTime(15000);
      });
      expect(system()).toBe(2);

      hidden = false;
      await act(async () => {
        document.dispatchEvent(new Event("visibilitychange"));
      });
      expect(system()).toBe(3);
      expect(screen.getByText("flow 0.1.153")).toBeInTheDocument();
      expect(within(section(en.versions)).queryByRole("alert")).toBeNull();

      view.unmount();
      await act(async () => {
        vi.advanceTimersByTime(20000);
        document.dispatchEvent(new Event("visibilitychange"));
      });
      expect(system()).toBe(3);
    } finally {
      vi.useRealTimers();
    }
  });
});
