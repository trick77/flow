import {
  act,
  fireEvent,
  render,
  screen,
  waitFor,
} from "@testing-library/react";

import type { AgentCatalog, Project } from "../api/types.gen";
import { resetCatalog } from "../composer/catalog";
import { resources } from "../i18n/resources";
import { ProjectsPage } from "./ProjectsPage";
import { SetupLog } from "./SetupLog";

const en = resources.en.projects;

// The agent catalog a project card's default model is picked from.
const catalog: AgentCatalog = {
  modes: ["plan", "auto"],
  providers: [
    {
      provider: "claude",
      available: true,
      capabilities: {
        taskStop: true,
        taskStopInTurn: true,
        autoAsks: true,
        planApproval: true,
        steer: true,
      },
      models: [{ id: "opus", label: "Opus" }],
    },
  ],
};

// serve answers the agent catalog, then each other call with the next queued
// response. The catalog's load is not counted among the calls.
function serve(answers: { status: number; body: unknown }[]) {
  const calls: string[] = [];
  vi.stubGlobal(
    "fetch",
    vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      if (
        (init?.method ?? "GET") === "GET" &&
        String(input) === "/api/agents"
      ) {
        return new Response(JSON.stringify(catalog), { status: 200 });
      }
      calls.push(String(input));
      const a = answers.shift();
      if (!a) throw new Error("no answer");
      return new Response(JSON.stringify(a.body), { status: a.status });
    }),
  );
  return calls;
}

const lines = (from: number, n: number) =>
  Array.from({ length: n }, (_, i) => ({
    n: from + i,
    text: `line ${from + i}`,
  }));

// follow answers the agent catalog and the setup log of a run that has
// written log.total lines so far (log.fail: the sandbox refuses), a page of
// at most 1000 lines per answer, as the server does; log.run names the run,
// log.text a line's text (default "line <n>").
function follow(log: {
  total: number;
  fail?: boolean;
  run?: string;
  text?: (n: number) => string;
}) {
  const calls: string[] = [];
  vi.stubGlobal(
    "fetch",
    vi.fn(async (input: RequestInfo | URL) => {
      const url = String(input);
      if (url === "/api/agents") {
        return new Response(JSON.stringify(catalog), { status: 200 });
      }
      calls.push(url);
      if (log.fail) {
        return new Response(JSON.stringify({ code: "sandbox_unavailable" }), {
          status: 503,
        });
      }
      const q = new URL(url, "http://flow").searchParams;
      const tail = Number(q.get("tail") ?? 0);
      const after = Number(q.get("after") ?? 0);
      const from = tail > 0 ? Math.max(log.total - tail, 0) : after;
      const n = Math.max(Math.min(log.total - from, 1000), 0);
      const text = log.text;
      return new Response(
        JSON.stringify({
          state: "setup",
          run: log.run ?? "r1",
          lines: text
            ? lines(from + 1, n).map((l) => ({ ...l, text: text(l.n) }))
            : lines(from + 1, n),
        }),
        { status: 200 },
      );
    }),
  );
  return calls;
}

const tick = () =>
  act(async () => {
    vi.advanceTimersByTime(2000);
  });

let hidden = false;

beforeEach(() => {
  resetCatalog();
  hidden = false;
  Object.defineProperty(document, "hidden", {
    configurable: true,
    get: () => hidden,
  });
});

afterEach(() => {
  vi.useRealTimers();
  vi.unstubAllGlobals();
});

describe("SetupLog live", () => {
  // Only the poll's interval is faked: the reads' promises and waitFor run
  // as they would.
  beforeEach(() => {
    vi.useFakeTimers({ toFake: ["setInterval", "clearInterval"] });
  });

  it("reads newer lines every 2 s while live and once more when it ends", async () => {
    const log = { total: 3 };
    const calls = follow(log);
    const { rerender } = render(<SetupLog live />);
    const pre = await screen.findByLabelText(en.setupLog);
    expect(pre.textContent).toBe("line 1\nline 2\nline 3");
    log.total = 5;
    await tick();
    await waitFor(() => expect(pre.textContent).toMatch(/line 4\nline 5$/));
    log.total = 6;
    await tick();
    await waitFor(() => expect(pre.textContent).toMatch(/line 5\nline 6$/));
    log.total = 8;
    rerender(<SetupLog live={false} />);
    await waitFor(() => expect(pre.textContent).toMatch(/line 7\nline 8$/));
    log.total = 9;
    await tick();
    await tick();
    expect(pre.textContent?.split("\n")).toHaveLength(8);
    expect(calls).toEqual([
      "/api/sandbox/setup-log?tail=1000",
      "/api/sandbox/setup-log?after=3",
      "/api/sandbox/setup-log?after=5",
      "/api/sandbox/setup-log?after=6",
    ]);
  });

  it("does not poll a log that is not live", async () => {
    const calls = follow({ total: 3 });
    render(<SetupLog />);
    await screen.findByLabelText(en.setupLog);
    await tick();
    await tick();
    expect(calls).toEqual(["/api/sandbox/setup-log?tail=1000"]);
  });

  it("pauses while the page is hidden and reads when it shows again", async () => {
    const log = { total: 3 };
    const calls = follow(log);
    render(<SetupLog live />);
    const pre = await screen.findByLabelText(en.setupLog);
    hidden = true;
    log.total = 4;
    await tick();
    await tick();
    expect(calls).toHaveLength(1);
    hidden = false;
    await act(async () => {
      document.dispatchEvent(new Event("visibilitychange"));
    });
    await waitFor(() => expect(pre.textContent).toMatch(/line 4$/));
    expect(calls).toEqual([
      "/api/sandbox/setup-log?tail=1000",
      "/api/sandbox/setup-log?after=3",
    ]);
  });

  it("reads on right away after a full page", async () => {
    const log = { total: 3 };
    const calls = follow(log);
    render(<SetupLog live />);
    const pre = await screen.findByLabelText(en.setupLog);
    log.total = 2503;
    await tick();
    await waitFor(() => expect(pre.textContent).toMatch(/line 2503$/));
    expect(pre.textContent?.split("\n")).toHaveLength(2503);
    expect(calls).toEqual([
      "/api/sandbox/setup-log?tail=1000",
      "/api/sandbox/setup-log?after=3",
      "/api/sandbox/setup-log?after=1003",
      "/api/sandbox/setup-log?after=2003",
    ]);
  });

  it("keeps the lines when a read fails and tries again", async () => {
    const log = { total: 3, fail: false };
    follow(log);
    render(<SetupLog live />);
    const pre = await screen.findByLabelText(en.setupLog);
    log.fail = true;
    await tick();
    expect(await screen.findByText(/^Newer lines could not be read/)).toBe(
      screen.getByRole("status"),
    );
    expect(pre.textContent).toBe("line 1\nline 2\nline 3");
    log.fail = false;
    log.total = 4;
    await tick();
    await waitFor(() => expect(pre.textContent).toMatch(/line 4$/));
    expect(screen.queryByText(/^Newer lines could not be read/)).toBeNull();
  });

  it("reads the end again when an answer is of another run", async () => {
    const log: Parameters<typeof follow>[0] = { total: 3, run: "r1" };
    const calls = follow(log);
    render(<SetupLog live />);
    const pre = await screen.findByLabelText(en.setupLog);
    expect(pre.textContent).toBe("line 1\nline 2\nline 3");
    // A retry: the new run's lines are numbered on from the old one's, so
    // the poll's page follows the last line read; only run tells.
    log.run = "r2";
    log.total = 5;
    log.text = (n) => `new ${n}`;
    await tick();
    await waitFor(() =>
      expect(pre.textContent).toBe("new 1\nnew 2\nnew 3\nnew 4\nnew 5"),
    );
    expect(calls).toEqual([
      "/api/sandbox/setup-log?tail=1000",
      "/api/sandbox/setup-log?after=3",
      "/api/sandbox/setup-log?tail=1000",
    ]);
  });

  it("keeps the lines while an answer names no run", async () => {
    const log: Parameters<typeof follow>[0] = { total: 3, run: "r1" };
    const calls = follow(log);
    const { rerender } = render(<SetupLog live />);
    const pre = await screen.findByLabelText(en.setupLog);
    // flowd does not answer for now: no run, no lines.
    log.run = "";
    log.total = 0;
    // The reads change nothing shown: wait for each by its call (waitFor
    // polls on the faked interval).
    const reads = async (n: number) => {
      for (let i = 0; i < 50 && calls.length < n; i++) {
        await act(() => new Promise((r) => setTimeout(r, 0)));
      }
      await act(() => new Promise((r) => setTimeout(r, 0)));
      expect(calls).toHaveLength(n);
    };
    await tick();
    await reads(2);
    rerender(<SetupLog live={false} />);
    await reads(3);
    rerender(<SetupLog live />);
    await reads(4);
    expect(pre.textContent).toBe("line 1\nline 2\nline 3");
    log.run = "r1";
    log.total = 4;
    await tick();
    await waitFor(() => expect(pre.textContent).toMatch(/line 3\nline 4$/));
    expect(calls).toEqual([
      "/api/sandbox/setup-log?tail=1000",
      "/api/sandbox/setup-log?after=3",
      "/api/sandbox/setup-log?after=3",
      "/api/sandbox/setup-log?tail=1000",
      "/api/sandbox/setup-log?after=3",
    ]);
  });

  it("reads the log from its end again when it starts over", async () => {
    const log = { total: 5 };
    const calls = follow(log);
    const { rerender } = render(<SetupLog />);
    const pre = await screen.findByLabelText(en.setupLog);
    // A retried setup goes live: a new run, a new log.
    log.total = 2;
    rerender(<SetupLog live />);
    await waitFor(() => expect(pre.textContent).toBe("line 1\nline 2"));
    expect(calls).toEqual([
      "/api/sandbox/setup-log?tail=1000",
      "/api/sandbox/setup-log?tail=1000",
    ]);
  });
});

describe("SetupLog", () => {
  it("shows the end first, says it is truncated and loads earlier lines", async () => {
    const calls = serve([
      { status: 200, body: { state: "failed", lines: lines(1501, 1000) } },
      { status: 200, body: { state: "failed", lines: lines(501, 1000) } },
      { status: 200, body: { state: "failed", lines: lines(1, 1000) } },
    ]);
    render(<SetupLog />);
    expect(screen.getByRole("status")).toHaveTextContent(en.setupLogLoading);
    const log = await screen.findByLabelText(en.setupLog);
    expect(log.textContent?.split("\n")).toHaveLength(1000);
    expect(log.textContent).toMatch(/^line 1501\n/);
    expect(log.textContent).toMatch(/line 2500$/);
    expect(
      screen.getByText("Truncated — showing the last 1'000 lines."),
    ).toBeInTheDocument();
    fireEvent.click(screen.getByRole("button", { name: en.setupLogEarlier }));
    expect(
      await screen.findByText("Truncated — showing the last 2'000 lines."),
    ).toBeInTheDocument();
    expect(log.textContent).toMatch(/^line 501\n/);
    fireEvent.click(screen.getByRole("button", { name: en.setupLogEarlier }));
    await waitFor(() => expect(screen.queryByText(/Truncated/)).toBeNull());
    expect(log.textContent).toMatch(/^line 1\n/);
    expect(log.textContent?.split("\n")).toHaveLength(2500);
    expect(calls).toEqual([
      "/api/sandbox/setup-log?tail=1000",
      "/api/sandbox/setup-log?after=500",
      "/api/sandbox/setup-log",
    ]);
  });

  it("shows only the given project's parts", async () => {
    // A leading "!" marks the server's header lines.
    const text = [
      "tail of an earlier part",
      "!== dev/a (web): .flow/setup.sh ==",
      "a 1",
      // A script printing a header's text: no header, a's part goes on.
      "== dev/b (web): .flow/setup.sh ==",
      "!== dev/b (web): .flow/setup.sh ==",
      "b 1",
      // The same text in b's part: still b's line, not a new part.
      "== dev/a (web): .flow/setup.sh ==",
      "b 2",
      // The same repository in another project: not this card's.
      "!== dev/b (api): .flow/setup.sh ==",
      "other b",
      "!== dev/c (web): checkout failed: exit 128 ==",
    ];
    serve([
      {
        status: 200,
        body: {
          state: "failed",
          lines: text.map((t, i) =>
            t.startsWith("!")
              ? { n: i + 1, text: t.slice(1), header: true }
              : { n: i + 1, text: t },
          ),
        },
      },
    ]);
    render(<SetupLog project={{ name: "web", repos: ["dev/b", "dev/c"] }} />);
    expect((await screen.findByLabelText(en.setupLog)).textContent).toBe(
      [
        "== dev/b (web): .flow/setup.sh ==",
        "b 1",
        "== dev/a (web): .flow/setup.sh ==",
        "b 2",
        "== dev/c (web): checkout failed: exit 128 ==",
      ].join("\n"),
    );
  });

  it("says nothing of truncation for a log shown whole", async () => {
    serve([{ status: 200, body: { state: "failed", lines: lines(1, 3) } }]);
    render(<SetupLog />);
    expect(await screen.findByLabelText(en.setupLog)).toHaveTextContent(
      "line 3",
    );
    expect(screen.queryByText(/Truncated/)).toBeNull();
  });

  it("says an empty log and a refusal", async () => {
    serve([{ status: 200, body: { state: "failed", lines: [] } }]);
    const { unmount } = render(<SetupLog />);
    expect(await screen.findByText(en.setupLogEmpty)).toBeInTheDocument();
    unmount();
    serve([{ status: 503, body: { code: "sandbox_unavailable" } }]);
    render(<SetupLog />);
    expect(await screen.findByRole("alert")).toHaveTextContent(
      `${en.setupLogFailed} ${resources.en.errors.sandbox_unavailable}`,
    );
  });

  it("is offered on a card while its setup runs and closed when it is done", async () => {
    const p = (state: "running" | "done"): Project => ({
      id: "web",
      name: "web",
      repos: [{ id: "web-r", fullName: "dev/web", defaultBranch: "main" }],
      setup: { state, repos: [{ repo: "dev/web", state }] },
      createdAt: "2026-11-26T10:00:00Z",
      defaultModel: "",
      mergeGuard: true,
    });
    serve([
      {
        status: 200,
        body: {
          state: "setup",
          lines: [
            { n: 1, text: "== dev/web (web): .flow/setup.sh ==", header: true },
            { n: 2, text: "installing" },
          ],
        },
      },
    ]);
    const page = (state: "running" | "done") => (
      <ProjectsPage
        projects={[p(state)]}
        loaded
        error={null}
        onEvent={() => {}}
      />
    );
    const { rerender } = render(page("running"));
    expect(
      screen.queryByRole("button", { name: en.retrySetup }),
    ).not.toBeInTheDocument();
    fireEvent.click(screen.getByRole("button", { name: en.setupLog }));
    expect((await screen.findByLabelText(en.setupLog)).textContent).toBe(
      "== dev/web (web): .flow/setup.sh ==\ninstalling",
    );
    rerender(page("done"));
    expect(screen.queryByLabelText(en.setupLog)).toBeNull();
    expect(screen.queryByRole("button", { name: en.setupLog })).toBeNull();
    expect(screen.queryByRole("button", { name: en.hideSetupLog })).toBeNull();
  });

  it("is offered on the Projects page only for a failed or running setup", async () => {
    const p = (id: string, state: "failed" | "running" | "done"): Project => ({
      id,
      name: id,
      repos: [{ id: `${id}-r`, fullName: `dev/${id}`, defaultBranch: "main" }],
      setup: { state, repos: [{ repo: `dev/${id}`, state }] },
      createdAt: "2026-11-26T10:00:00Z",
      defaultModel: "",
      mergeGuard: true,
    });
    serve([
      {
        status: 200,
        body: {
          state: "warm",
          lines: [
            {
              n: 1,
              text: "== dev/broken (broken): .flow/setup.sh ==",
              header: true,
            },
            { n: 2, text: "exit 1" },
            {
              n: 3,
              text: "== dev/fine (fine): .flow/setup.sh ==",
              header: true,
            },
            { n: 4, text: "ok" },
          ],
        },
      },
    ]);
    render(
      <ProjectsPage
        projects={[p("broken", "failed"), p("fine", "done")]}
        loaded
        error={null}
        onEvent={() => {}}
      />,
    );
    expect(
      screen.getByText(en.setupFailed.replace("{{repos}}", "dev/broken")),
    ).toBeInTheDocument();
    const show = screen.getAllByRole("button", { name: en.setupLog });
    expect(show).toHaveLength(1);
    fireEvent.click(show[0]);
    const log = await screen.findByLabelText(en.setupLog);
    expect(log.textContent).toBe(
      "== dev/broken (broken): .flow/setup.sh ==\nexit 1",
    );
    const hide = screen.getByRole("button", { name: en.hideSetupLog });
    expect(hide).toHaveAttribute("aria-expanded", "true");
    fireEvent.click(hide);
    expect(screen.queryByLabelText(en.setupLog)).toBeNull();
  });
});
