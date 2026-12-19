import { act, fireEvent, render, screen, within } from "@testing-library/react";

import type {
  Harness,
  Sandbox,
  SystemHistory,
  SystemOperations,
  SystemStatus,
} from "../api/types.gen";
import { resources } from "../i18n/resources";
import { json, routeFetch, type Answer } from "../test/routeFetch";
import { SystemPage } from "./SystemPage";

const en = resources.en.system;
const STORAGE = "flow:system-page:v1";
const GB = 1024 ** 3;

function status(over: Partial<SystemStatus> = {}): SystemStatus {
  return {
    version: "0.1.152",
    startedAt: new Date(Date.now() - 3_600_000).toISOString(),
    databaseBytes: 184 * 1024 ** 2,
    hostMemoryBytes: 64 * GB,
    live: {
      cpuSomeAvg10: 12,
      cpuFullAvg10: 3,
      memCurrent: 9.4 * GB,
      memMax: 16 * GB,
      processes: 412,
      processLimit: 4096,
      disks: [{ mount: "/", total: 60 * GB, used: 21.3 * GB }],
      sizes: [{ kind: "cache", name: "go-build", bytes: 18.4 * GB }],
      sizedAt: new Date(Date.now() - 6 * 60_000).toISOString(),
    },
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

const history: SystemHistory = {
  from: "2026-12-10T13:00:00Z",
  to: "2026-12-11T13:00:00Z",
  stepSeconds: 900,
  points: [
    {
      at: "2026-12-11T12:45:00Z",
      cpuAvg: 10,
      cpuMax: 40,
      memAvg: 8 * GB,
      memMax: 12 * GB,
      memLimit: 16 * GB,
      processesAvg: 300,
      processesMax: 900,
      processLimit: 4096,
    },
  ],
};

const operations: SystemOperations = {
  from: "2026-12-10T13:00:00Z",
  to: "2026-12-11T13:00:00Z",
  sessionsRunning: 3,
  sessionsWaiting: 2,
  sessionsIdle: 11,
  turns: 248,
  turnErrors: 4,
  counters: [],
  waits: [],
};

function routes(over: Record<string, Answer | Answer[]> = {}) {
  return routeFetch({
    "GET /api/system": json(200, status()),
    "GET /api/sandbox": json(200, sandbox),
    "GET /api/harnesses": json(200, harnesses),
    "GET /api/system/history": json(200, history),
    "GET /api/system/operations": json(200, operations),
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
    expect(within(versions).getByText("0.1.152")).toBeInTheDocument();
    expect(within(versions).getByText("Claude Code")).toBeInTheDocument();
    expect(
      within(section(en.resources)).getAllByRole("meter").length,
    ).toBeGreaterThan(0);
    expect(
      within(section(en.storage)).getByText(en.sizeGoBuild),
    ).toBeInTheDocument();
    expect(within(section(en.operations)).getByText("248")).toBeInTheDocument();
  });

  it("shows a stopped sandbox: a note, no meters, the database still", async () => {
    routes({
      "GET /api/system": json(200, status({ live: undefined })),
      "GET /api/sandbox": json(200, { ...sandbox, state: "stopped" }),
    });
    await show();
    expect(section(en.resources)).toHaveTextContent(
      "Sandbox is stopped. Showing history up to",
    );
    expect(screen.queryByRole("meter")).toBeNull();
    expect(
      within(section(en.storage)).getByText(en.database),
    ).toBeInTheDocument();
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
    expect(JSON.parse(localStorage.getItem(STORAGE) ?? "{}")).toMatchObject({
      history: "7d",
    });
  });

  it("keeps a range's numbers through a failed poll and says why", async () => {
    vi.useFakeTimers({ toFake: ["setInterval", "clearInterval"] });
    try {
      const calls = routes({
        "GET /api/system/operations": [
          json(200, operations),
          json(503, { code: "sandbox_unavailable" }),
        ],
      });
      await show();
      const ops = section(en.operations);
      expect(within(ops).getByText("248")).toBeInTheDocument();
      await act(async () => {
        vi.advanceTimersByTime(60_000);
      });
      expect(urls(calls, "/api/system/operations")).toHaveLength(2);
      expect(within(ops).getByRole("alert")).toBeVisible();
      expect(within(ops).getByText("248")).toBeInTheDocument();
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

      await act(async () => {
        vi.advanceTimersByTime(5000);
      });
      expect(system()).toBe(2);
      // The failure shows, the last good answer stays.
      expect(within(section(en.versions)).getByRole("alert")).toBeVisible();
      expect(screen.getByText("0.1.152")).toBeInTheDocument();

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
      expect(screen.getByText("0.1.153")).toBeInTheDocument();

      view.unmount();
      await act(async () => {
        vi.advanceTimersByTime(20000);
      });
      expect(system()).toBe(3);
    } finally {
      vi.useRealTimers();
    }
  });
});
