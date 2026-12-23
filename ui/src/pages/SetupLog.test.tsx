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

// serve answers the agent catalog and the cards' flaky tests (none), then each
// other call with the next queued response. Neither load is counted among the
// calls.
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
      if (
        (init?.method ?? "GET") === "GET" &&
        String(input).endsWith("/flaky-tests")
      ) {
        return new Response("[]", { status: 200 });
      }
      if (String(input) === "/api/deploy/targets")
        return new Response(JSON.stringify({ targets: [], failed: [] }));
      if (String(input) === "/api/mcp/servers")
        return new Response('{"servers":[]}', { status: 200 });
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

// follow answers the setup log of a run that has written log.total lines so
// far, a page of at most 1000 lines per answer, as the server does.
function follow(log: { total: number }) {
  const calls: string[] = [];
  vi.stubGlobal(
    "fetch",
    vi.fn(async (input: RequestInfo | URL) => {
      const url = String(input);
      calls.push(url);
      const q = new URL(url, "http://flow").searchParams;
      const tail = Number(q.get("tail") ?? 0);
      const after = Number(q.get("after") ?? 0);
      const from = tail > 0 ? Math.max(log.total - tail, 0) : after;
      const n = Math.max(Math.min(log.total - from, 1000), 0);
      return new Response(
        JSON.stringify({
          state: "setup",
          run: "r1",
          lines: lines(from + 1, n),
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

beforeEach(() => {
  resetCatalog();
});

afterEach(() => {
  vi.useRealTimers();
  vi.unstubAllGlobals();
});

describe("SetupLog", () => {
  it("reads newer lines every 2 s while live", async () => {
    vi.useFakeTimers({ toFake: ["setInterval", "clearInterval"] });
    const log = { total: 3 };
    const calls = follow(log);
    render(<SetupLog live />);
    const pre = await screen.findByLabelText(en.setupLog);
    expect(pre.textContent).toBe("line 1\nline 2\nline 3");
    log.total = 5;
    await tick();
    await waitFor(() => expect(pre.textContent).toMatch(/line 4\nline 5$/));
    expect(calls).toEqual([
      "/api/sandbox/setup-log?tail=1000",
      "/api/sandbox/setup-log?after=3",
    ]);
  });

  it("shows the end first and loads earlier lines", async () => {
    const calls = serve([
      { status: 200, body: { state: "failed", lines: lines(501, 1000) } },
      { status: 200, body: { state: "failed", lines: lines(1, 1000) } },
    ]);
    render(<SetupLog />);
    const log = await screen.findByLabelText(en.setupLog);
    expect(log.textContent).toMatch(/^line 501\n/);
    fireEvent.click(screen.getByRole("button", { name: en.setupLogEarlier }));
    await waitFor(() => expect(log.textContent).toMatch(/^line 1\n/));
    expect(log.textContent?.split("\n")).toHaveLength(1500);
    expect(calls).toEqual([
      "/api/sandbox/setup-log?tail=1000",
      "/api/sandbox/setup-log",
    ]);
  });

  it("shows only the given project's parts", async () => {
    // A leading "!" marks the server's header lines.
    const text = [
      "!== dev/a (web): .flow/setup.sh ==",
      "a 1",
      "!== dev/b (web): .flow/setup.sh ==",
      "b 1",
      // The same repository in another project: not this card's.
      "!== dev/b (api): .flow/setup.sh ==",
      "other b",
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
    render(<SetupLog project={{ name: "web", repos: ["dev/b"] }} />);
    expect((await screen.findByLabelText(en.setupLog)).textContent).toBe(
      "== dev/b (web): .flow/setup.sh ==\nb 1",
    );
  });

  it("is offered on the Projects page only for a failed setup", async () => {
    const p = (id: string, state: "failed" | "done"): Project => ({
      id,
      name: id,
      repos: [{ id: `${id}-r`, fullName: `dev/${id}`, defaultBranch: "main" }],
      setup: { state, repos: [{ repo: `dev/${id}`, state }] },
      createdAt: "2026-11-26T10:00:00Z",
      defaultModel: "",
      mcpServerIds: [],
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
    const show = screen.getAllByRole("button", { name: en.setupLog });
    expect(show).toHaveLength(1);
    fireEvent.click(show[0]);
    expect((await screen.findByLabelText(en.setupLog)).textContent).toBe(
      "== dev/broken (broken): .flow/setup.sh ==\nexit 1",
    );
  });
});
