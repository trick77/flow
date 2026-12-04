import { render, screen, within } from "@testing-library/react";

import type { Project, SessionSummary } from "../api/types.gen";
import { formatDateTime } from "../i18n/format";
import { resources } from "../i18n/resources";
import { json, routeFetch } from "../test/routeFetch";
import { ArchivedPage } from "./ArchivedPage";

// The page's strings are the pages area's; "Other" is the sidebar's.
const en = {
  ...resources.en.projects,
  archived: resources.en.projects.archivedTitle,
  otherProjects: resources.en.sidebar.otherProjects,
};

const proj = (id: string, name: string): Project => ({
  id,
  name,
  repos: [],
  setup: { state: "none", repos: [] },
  createdAt: "2026-11-20T10:00:00Z",
  defaultModel: "",
  color: "teal",
});

const s = (
  id: string,
  projectId: string,
  archivedAt: string,
): SessionSummary => ({
  id,
  projectId,
  title: `Title ${id}`,
  provider: "claude",
  model: "m",
  mode: "ask",
  status: "done",
  unseen: false,
  repos: [],
  branch: `branch-${id}`,
  lastActivityAt: "2026-11-25T10:00:00Z",
  createdAt: "2026-11-20T10:00:00Z",
  archivedAt,
});

function renderPage(onBack = vi.fn()) {
  render(
    <ArchivedPage
      projects={[proj("pa", "alpha")]}
      nav={<span>nav</span>}
      onBack={onBack}
    />,
  );
  return onBack;
}

describe("ArchivedPage", () => {
  afterEach(() => vi.unstubAllGlobals());

  it("lists archived sessions newest first, with project, branch and date", async () => {
    const calls = routeFetch({
      "GET /api/sessions": json(200, {
        items: [
          s("old", "pa", "2026-11-20T09:00:00Z"),
          s("new", "pa", "2026-11-26T14:05:00Z"),
          s("lost", "gone", "2026-11-24T08:00:00Z"),
        ],
      }),
    });
    renderPage();
    expect(screen.getByText(en.archivedLoading)).toBeInTheDocument();
    const list = await screen.findByRole("list", { name: en.archived });
    expect(calls[0].url).toBe("/api/sessions?archived=true");
    const rows = within(list).getAllByRole("listitem");
    expect(
      rows.map((r) => r.querySelector(".arch-title")?.textContent),
    ).toEqual(["Title new", "Title lost", "Title old"]);
    const first = rows[0];
    expect(first).toHaveTextContent("alpha");
    expect(first.querySelector(".mono-badge")).toHaveClass("bc-teal");
    expect(within(first).getByText("branch-new")).toHaveClass("mono");
    expect(first).toHaveTextContent(
      `Archived ${formatDateTime(new Date("2026-11-26T14:05:00Z"))}`,
    );
    // An unknown project reads "Other", its badge grey.
    expect(rows[1]).toHaveTextContent(en.otherProjects);
    // A list only: nothing in a row opens anything.
    expect(within(list).queryByRole("button")).toBeNull();
    expect(within(list).queryByRole("link")).toBeNull();
  });

  it("reads the list again when a session is removed", async () => {
    const calls = routeFetch({
      "GET /api/sessions": [
        json(200, { items: [s("one", "pa", "2026-11-20T09:00:00Z")] }),
        json(200, {
          items: [
            s("one", "pa", "2026-11-20T09:00:00Z"),
            s("two", "pa", "2026-11-26T09:00:00Z"),
          ],
        }),
      ],
    });
    const props = {
      projects: [proj("pa", "alpha")],
      nav: <span>nav</span>,
    };
    const { rerender } = render(<ArchivedPage {...props} rev={3} />);
    const list = await screen.findByRole("list", { name: en.archived });
    expect(within(list).getAllByRole("listitem")).toHaveLength(1);
    rerender(<ArchivedPage {...props} rev={4} />);
    // The old list stays until the new one is in.
    expect(screen.getByRole("list", { name: en.archived })).toBeInTheDocument();
    expect(await screen.findByText("Title two")).toBeInTheDocument();
    expect(calls).toHaveLength(2);
  });

  it("says when there is none", async () => {
    routeFetch({ "GET /api/sessions": json(200, { items: [] }) });
    renderPage();
    expect(await screen.findByText(en.archivedEmpty)).toBeInTheDocument();
  });

  it("says why the list failed", async () => {
    routeFetch({
      "GET /api/sessions": json(503, { code: "sandbox_unavailable" }),
    });
    renderPage();
    expect(await screen.findByRole("alert")).toHaveTextContent(
      resources.en.errors.sandbox_unavailable,
    );
  });
});
