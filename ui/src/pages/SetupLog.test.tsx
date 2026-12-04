import { fireEvent, render, screen, waitFor } from "@testing-library/react";

import type { AgentCatalog, Project } from "../api/types.gen";
import { resetCatalog } from "../composer/catalog";
import { resources } from "../i18n/resources";
import { ProjectsPage } from "./ProjectsPage";
import { SetupLog } from "./SetupLog";

const en = resources.en.projects;

// The agent catalog a project card's default model is picked from.
const catalog: AgentCatalog = {
  modes: ["plan", "ask"],
  providers: [
    {
      provider: "claude",
      available: true,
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

beforeEach(() => {
  resetCatalog();
});

afterEach(() => vi.unstubAllGlobals());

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

  it("is offered on the Projects page only for a failed setup", async () => {
    const p = (id: string, state: "failed" | "running" | "done"): Project => ({
      id,
      name: id,
      repos: [{ id: `${id}-r`, fullName: `dev/${id}`, defaultBranch: "main" }],
      setup: { state, repos: [{ repo: `dev/${id}`, state }] },
      createdAt: "2026-11-26T10:00:00Z",
      defaultModel: "",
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
        nav={null}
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
