import { fireEvent, render, screen, within } from "@testing-library/react";

import type { Project, SessionSummary } from "../api/types.gen";
import { resources } from "../i18n/resources";
import { json, routeFetch } from "../test/routeFetch";
import { ArchivedPage } from "./ArchivedPage";

const en = resources.en.projects;

const proj = (id: string, name: string): Project => ({
  id,
  name,
  repos: [],
  setup: { state: "none", repos: [] },
  createdAt: "2026-11-20T10:00:00Z",
  defaultModel: "",
  mcpServerIds: [],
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
  titlePending: false,
  provider: "claude",
  model: "m",
  mode: "auto",
  status: "done",
  unseen: false,
  repos: [],
  branch: `branch-${id}`,
  backgroundTasks: 0,
  lastActivityAt: "2026-11-25T10:00:00Z",
  createdAt: "2026-11-20T10:00:00Z",
  archivedAt,
});

const titles = () =>
  within(screen.getByRole("list", { name: en.archivedTitle }))
    .getAllByRole("listitem")
    .map((r) => r.querySelector(".arch-title")?.textContent);

describe("ArchivedPage", () => {
  afterEach(() => vi.unstubAllGlobals());

  it("lists archived sessions newest first and filters them", async () => {
    const calls = routeFetch({
      "GET /api/sessions": json(200, {
        items: [
          s("old", "pa", "2026-11-20T09:00:00Z"),
          s("new", "pa", "2026-11-26T14:05:00Z"),
          { ...s("keyset", "pa", "2026-11-24T08:00:00Z"), recap: "paging" },
        ],
      }),
    });
    render(<ArchivedPage projects={[proj("pa", "alpha")]} />);
    await screen.findByRole("list", { name: en.archivedTitle });
    expect(calls[0].url).toBe("/api/sessions?archived=true");
    expect(titles()).toEqual(["Title new", "Title keyset", "Title old"]);
    fireEvent.change(
      screen.getByRole("textbox", { name: en.archivedFilterLabel }),
      { target: { value: "paging" } },
    );
    expect(titles()).toEqual(["Title keyset"]);
  });

  it("keeps the list through a failed reload and says why", async () => {
    routeFetch({
      "GET /api/sessions": [
        json(200, { items: [s("new", "pa", "2026-11-26T14:05:00Z")] }),
        json(503, { code: "sandbox_unavailable" }),
      ],
    });
    const projects = [proj("pa", "alpha")];
    const { rerender } = render(<ArchivedPage projects={projects} rev={0} />);
    await screen.findByRole("list", { name: en.archivedTitle });
    rerender(<ArchivedPage projects={projects} rev={1} />);
    expect(await screen.findByRole("alert")).toHaveTextContent(
      resources.en.errors.sandbox_unavailable,
    );
    expect(titles()).toEqual(["Title new"]);
  });

  it("says why the list failed", async () => {
    routeFetch({
      "GET /api/sessions": json(503, { code: "sandbox_unavailable" }),
    });
    render(<ArchivedPage projects={[proj("pa", "alpha")]} />);
    expect(await screen.findByRole("alert")).toHaveTextContent(
      resources.en.errors.sandbox_unavailable,
    );
  });
});
