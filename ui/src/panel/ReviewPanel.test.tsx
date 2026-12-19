import {
  act,
  fireEvent,
  render,
  screen,
  waitFor,
  within,
} from "@testing-library/react";

import type { Diff, Worktree } from "../api/types.gen";
import { resources } from "../i18n/resources";
import { PreviewProvider } from "../preview";
import { ReviewPanel } from "./ReviewPanel";

const en = resources.en.panel;

const wt = (repoId: string, repo: string): Worktree => ({
  repoId,
  repo,
  branch: "feat/x",
  path: `/w/${repo}`,
  baseRef: "origin/main",
});

const diff: Diff = {
  repo: "org/app",
  baseRef: "origin/main",
  baseSha: "abc",
  truncated: true,
  files: [
    {
      path: "src/a.ts",
      change: "modified",
      added: 1,
      removed: 1,
      hunks: [
        {
          header: "@@ -3,2 +3,2 @@",
          oldStart: 3,
          oldLines: 2,
          newStart: 3,
          newLines: 2,
          lines: [" keep", "-old", "+new"],
        },
      ],
    },
    {
      path: "src/b.ts",
      oldPath: "src/old-b.ts",
      change: "renamed",
      added: 0,
      removed: 0,
      hunks: [],
    },
  ],
};
const empty = { ...diff, files: [], truncated: false };

type Answer = { status: number; body: unknown } | Promise<never>;

function serve(answers: Record<string, Answer[]>) {
  const calls: string[] = [];
  vi.stubGlobal(
    "fetch",
    vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const url = String(input);
      calls.push(`${init?.method ?? "GET"} ${url}`);
      const next = answers[url]?.shift();
      if (!next) throw new Error("no answer for " + url);
      const a = await next;
      return new Response(JSON.stringify(a.body), { status: a.status });
    }),
  );
  return calls;
}

const URL1 = "/api/sessions/s1/repos/r1/diff";
const URL2 = "/api/sessions/s1/repos/r2/diff";

function renderPanel(over: Partial<Parameters<typeof ReviewPanel>[0]> = {}) {
  const props = {
    sessionId: "s1",
    branch: "feat/x",
    noRepos: false,
    worktrees: [wt("r1", "org/app"), wt("r2", "org/lib")],
    rev: 0,
    onRepo: vi.fn(),
    onRefresh: vi.fn(),
    onClose: vi.fn(),
    ...over,
  };
  const view = render(<ReviewPanel {...props} />);
  return { ...view, props };
}

afterEach(() => {
  vi.unstubAllGlobals();
  vi.restoreAllMocks();
  window.localStorage.clear();
});

describe("ReviewPanel", () => {
  it("shows the files and their hunks", async () => {
    serve({ [URL1]: [{ status: 200, body: diff }] });
    renderPanel();
    const list = await screen.findByRole("list", { name: en.filesLabel });
    expect(within(list).getAllByRole("button")).toHaveLength(2);
    const a = screen.getByRole("region", { name: "src/a.ts" });
    const rows = within(a)
      .getAllByRole("row")
      .map((r) => r.textContent);
    expect(rows).toEqual(["@@ -3,2 +3,2 @@", "33keep", "4−old", "4+new"]);
    expect(screen.getByText("src/old-b.ts → src/b.ts")).toBeInTheDocument();
  });

  it("switches repositories with the tabs", async () => {
    serve({
      [URL1]: [{ status: 200, body: diff }],
      [URL2]: [{ status: 200, body: empty }],
    });
    const { props, rerender } = renderPanel();
    await screen.findByRole("list", { name: en.filesLabel });
    const group = screen.getByRole("radiogroup", { name: en.repository });
    fireEvent.click(within(group).getAllByRole("radio")[1]);
    expect(props.onRepo).toHaveBeenCalledWith("r2");
    rerender(<ReviewPanel {...props} repoId="r2" />);
    expect(
      await screen.findByText("No changes against origin/main yet."),
    ).toBeInTheDocument();
  });

  it("reads again on a new rev and drops an older answer", async () => {
    let release: (a: { status: number; body: unknown }) => void = () => {};
    const slow = new Promise<{ status: number; body: unknown }>((r) => {
      release = r;
    });
    const calls = serve({
      [URL1]: [slow as unknown as Answer, { status: 200, body: empty }],
    });
    const { props, rerender } = renderPanel();
    rerender(<ReviewPanel {...props} rev={1} />);
    expect(
      await screen.findByText("No changes against origin/main yet."),
    ).toBeInTheDocument();
    await act(async () => release({ status: 200, body: diff }));
    expect(screen.queryByRole("list", { name: en.filesLabel })).toBeNull();
    expect(calls).toEqual([`GET ${URL1}`, `GET ${URL1}`]);
  });

  it("says a session without worktrees has none yet", () => {
    serve({});
    renderPanel({ worktrees: [] });
    expect(screen.getByText(en.noWorktree)).toBeInTheDocument();
  });

  it("offers Start when the sandbox does not run", async () => {
    const calls = serve({
      [URL1]: [{ status: 503, body: { code: "sandbox_unavailable" } }],
      "/api/sandbox/start": [{ status: 202, body: { state: "setup" } }],
    });
    renderPanel({ sandboxState: "stopped" });
    fireEvent.click(
      await screen.findByRole("button", { name: en.startSandbox }),
    );
    expect(screen.getByText(en.sandboxStarting)).toBeInTheDocument();
    expect(calls).toContain("POST /api/sandbox/start");
  });

  it("closes on Escape while it overlays", async () => {
    serve({ [URL1]: [{ status: 200, body: diff }] });
    const { props } = renderPanel({ narrow: true, overlay: true });
    await screen.findByRole("list", { name: en.filesLabel });
    fireEvent.keyDown(screen.getByRole("button", { name: en.close }), {
      key: "Escape",
    });
    expect(props.onClose).toHaveBeenCalledTimes(1);
  });
});

describe("ReviewPanel: a changed HTML page", () => {
  const ID = "0190a1b2-c3d4-7e5f-8a9b-0123456789ab";
  const TICKET = `/api/sessions/${ID}/previews/0/ticket?to=%2Fapp-dir%2Fweb%2Fmy%2520page.html`;

  it("opens pages of another session's worktrees by the ports of the one on screen", async () => {
    serve({
      [`/api/sessions/${ID}/repos/r1/diff`]: [
        {
          status: 200,
          body: {
            ...empty,
            files: [
              {
                path: "web/my page.html",
                change: "added",
                added: 3,
                removed: 0,
                hunks: [],
              },
            ],
          },
        },
      ],
      "/api/sessions/s-build/previews": [{ status: 200, body: { items: [] } }],
    });
    render(
      <PreviewProvider sessionId="s-build" enabled>
        <ReviewPanel
          sessionId={ID}
          previewsOf="s-build"
          branch="feat/x"
          noRepos={false}
          worktrees={[
            { ...wt("r1", "org/app"), path: "/w/.sessions/s/app-dir" },
          ]}
          rev={0}
          onRepo={vi.fn()}
          onRefresh={vi.fn()}
          onClose={vi.fn()}
        />
      </PreviewProvider>,
    );
    expect(
      await screen.findByRole("button", { name: en.openPage }),
    ).toBeInTheDocument();
  });

  it("opens a page that is still there in a new tab, signed in", async () => {
    const calls = serve({
      [`/api/sessions/${ID}/repos/r1/diff`]: [
        {
          status: 200,
          body: {
            ...empty,
            files: [
              {
                path: "web/my page.html",
                change: "added",
                added: 3,
                removed: 0,
                hunks: [],
              },
            ],
          },
        },
      ],
      [`/api/sessions/${ID}/previews`]: [{ status: 200, body: { items: [] } }],
      [TICKET]: [{ status: 201, body: { url: "https://t.example/" } }],
    });
    const tab = { opener: {}, location: { href: "" }, close: vi.fn() };
    const open = vi.fn(() => tab);
    vi.stubGlobal("open", open);
    render(
      <PreviewProvider sessionId={ID} enabled>
        <ReviewPanel
          sessionId={ID}
          branch="feat/x"
          noRepos={false}
          worktrees={[
            { ...wt("r1", "org/app"), path: "/w/.sessions/s/app-dir" },
          ]}
          rev={0}
          onRepo={vi.fn()}
          onRefresh={vi.fn()}
          onClose={vi.fn()}
        />
      </PreviewProvider>,
    );
    const page = await screen.findByRole("region", {
      name: "web/my page.html",
    });
    const button = await within(page).findByRole("button", {
      name: en.openPage,
    });
    fireEvent.click(button);
    expect(open).toHaveBeenCalledWith("", "_blank");
    await waitFor(() => expect(tab.location.href).toBe("https://t.example/"));
    expect(calls).toContain(`POST ${TICKET}`);
  });
});
