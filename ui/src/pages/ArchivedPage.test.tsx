import {
  fireEvent,
  render,
  screen,
  waitFor,
  within,
} from "@testing-library/react";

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
  mergeGuard: true,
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

function renderPage(onBack = vi.fn()) {
  render(<ArchivedPage projects={[proj("pa", "alpha")]} onBack={onBack} />);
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

  it("leaves the branch cell of a session without a branch empty", async () => {
    routeFetch({
      "GET /api/sessions": json(200, {
        items: [
          s("with", "pa", "2026-11-26T09:00:00Z"),
          { ...s("none", "pa", "2026-11-25T09:00:00Z"), branch: "" },
        ],
      }),
    });
    renderPage();
    const list = await screen.findByRole("list", { name: en.archived });
    const [withBranch, none] = within(list)
      .getAllByRole("listitem")
      .map((r) => r.querySelector(".arch-branch"));
    expect(withBranch?.querySelector("svg")).not.toBeNull();
    expect(withBranch).toHaveTextContent("branch-with");
    expect(none).toBeEmptyDOMElement();
  });

  it("shows a scratch project as a pill beside its badge, the match marked inside", async () => {
    routeFetch({
      "GET /api/sessions": json(200, {
        items: [
          s("sc", "ps", "2026-11-26T09:00:00Z"),
          s("std", "pa", "2026-11-25T09:00:00Z"),
        ],
      }),
    });
    render(
      <ArchivedPage
        projects={[
          proj("pa", "alpha"),
          { ...proj("ps", "scratch 2"), kind: "scratch" },
        ]}
      />,
    );
    const list = await screen.findByRole("list", { name: en.archived });
    const [scratch, standard] = within(list).getAllByRole("listitem");
    expect(scratch.querySelector(".arch-proj .nm")).toHaveClass("kind-pill");
    expect(scratch.querySelector(".arch-proj .nm")).toHaveTextContent(
      /^scratch$/,
    );
    expect(scratch.querySelector(".arch-proj .nm")).toHaveAttribute(
      "title",
      "scratch 2",
    );
    expect(standard.querySelector(".arch-proj .nm")).toHaveTextContent(
      /^alpha$/,
    );
    expect(scratch.querySelector(".arch-proj .mono-badge")).not.toBeNull();
    expect(standard.querySelector(".kind-pill")).toBeNull();

    fireEvent.change(
      screen.getByRole("textbox", { name: en.archivedFilterLabel }),
      { target: { value: "scr" } },
    );
    expect(
      within(list).getByRole("listitem").querySelector(".kind-pill mark"),
    ).toHaveTextContent("scr");
  });

  it("filters a scratch session's project by the pill's word, not the hidden name", async () => {
    routeFetch({
      "GET /api/sessions": json(200, {
        items: [
          s("sc", "ps", "2026-11-26T09:00:00Z"),
          s("v2", "pa", "2026-11-25T09:00:00Z"),
          s("pg", "pp", "2026-11-24T09:00:00Z"),
          s("replay", "pa", "2026-11-23T09:00:00Z"),
        ],
      }),
    });
    render(
      <ArchivedPage
        projects={[
          proj("pa", "alpha"),
          { ...proj("ps", "scratch 2"), kind: "scratch" },
          { ...proj("pp", "playground"), kind: "scratch" },
        ]}
      />,
    );
    const list = await screen.findByRole("list", { name: en.archived });
    const type = (value: string) =>
      fireEvent.change(
        screen.getByRole("textbox", { name: en.archivedFilterLabel }),
        { target: { value } },
      );
    const rows = () => within(list).getAllByRole("listitem");
    const titles = () =>
      rows().map((r) => r.querySelector(".arch-title")?.textContent);

    type("scr");
    expect(titles()).toEqual(["Title sc", "Title pg"]);
    expect(rows()[0].querySelector(".kind-pill mark")).toHaveTextContent(
      /^scr$/,
    );
    // The number is only in the tooltip: it keeps the row that shows it.
    type("2");
    expect(titles()).toEqual(["Title v2"]);
    // A scratch project named without the kind is kept by the kind, not by
    // its name.
    type("scratch");
    expect(titles()).toEqual(["Title sc", "Title pg"]);
    expect(rows()[1].querySelector(".kind-pill")).toHaveAttribute(
      "title",
      "playground",
    );
    expect(rows()[1].querySelector(".kind-pill mark")).toHaveTextContent(
      /^scratch$/,
    );
    type("play");
    expect(titles()).toEqual(["Title replay"]);
  });

  it("opens from the search with its query and at its session", async () => {
    routeFetch({
      "GET /api/sessions": json(200, {
        items: [
          { ...s("one", "pa", "2026-11-20T09:00:00Z"), recap: "Long recap." },
          s("two", "pa", "2026-11-26T09:00:00Z"),
          s("three", "pa", "2026-11-25T09:00:00Z"),
        ],
      }),
    });
    const scroll = vi.fn();
    Element.prototype.scrollIntoView = scroll;
    try {
      render(
        <ArchivedPage
          projects={[proj("pa", "alpha")]}
          initialQuery="title one"
          focusId="one"
        />,
      );
      const list = await screen.findByRole("list", { name: en.archived });
      expect(
        screen.getByRole("textbox", { name: en.archivedFilterLabel }),
      ).toHaveValue("title one");
      const rows = within(list).getAllByRole("listitem");
      expect(
        rows.map((r) => r.querySelector(".arch-title")?.textContent),
      ).toEqual(["Title one"]);
      expect(rows[0]).toHaveClass("arch-row", "hit", "open");
      // The scroll is in a passive effect: it may come after the list is in.
      await waitFor(() =>
        expect(scroll).toHaveBeenCalledWith({ block: "center" }),
      );
    } finally {
      // @ts-expect-error jsdom has none: the test's own goes again.
      delete Element.prototype.scrollIntoView;
    }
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
    expect(screen.queryByRole("textbox")).toBeNull();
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

  // Three archived sessions over two projects and a gone one; two with a
  // recap.
  const recapped = () => [
    {
      ...s("new", "pa", "2026-11-26T14:05:00Z"),
      title: "Effort in the model picker",
      recap: "The rail tile drops the effort level.",
      recapAt: "2026-11-26T14:00:00Z",
    },
    {
      ...s("mid", "pb", "2026-11-24T08:00:00Z"),
      title: "Keyset paging",
      branch: "flow/metering-pages",
      recap: "Settled on keyset pagination over the metering tables.",
      recapAt: "2026-11-24T07:00:00Z",
    },
    { ...s("old", "gone", "2026-11-20T09:00:00Z"), title: "Thumbnail cache" },
  ];
  const twoProjects = [proj("pa", "alpha"), proj("pb", "beta")];
  const rows = () =>
    within(screen.getByRole("list", { name: en.archived })).getAllByRole(
      "listitem",
    );
  const titles = () =>
    rows().map((r) => r.querySelector(".arch-title")?.textContent);
  const filter = () =>
    screen.getByRole("textbox", { name: en.archivedFilterLabel });
  const type = (value: string) =>
    fireEvent.change(filter(), { target: { value } });
  const count = () => document.querySelector(".arch-count")?.textContent;
  const renderMany = (rev = 0) => (
    <ArchivedPage projects={twoProjects} rev={rev} />
  );
  // jsdom lays nothing out: a recap overflows its clamp unless it says it
  // fits.
  beforeEach(() => {
    vi.spyOn(HTMLElement.prototype, "scrollHeight", "get").mockImplementation(
      function (this: HTMLElement) {
        return this.textContent?.includes("fits") ? 0 : 60;
      },
    );
  });
  afterEach(() => vi.restoreAllMocks());

  it("shows a recap and opens it in full; a row without one stays plain", async () => {
    const calls = routeFetch({
      "GET /api/sessions": json(200, { items: recapped() }),
    });
    render(renderMany());
    await screen.findByRole("list", { name: en.archived });
    const [first, , last] = rows();
    expect(first.querySelector(".arch-recap")).toHaveTextContent(
      "The rail tile drops the effort level.",
    );
    expect(first).not.toHaveClass("open");
    const btn = within(first).getByRole("button", { name: en.archivedMore });
    expect(btn).toHaveAttribute("aria-expanded", "false");
    expect(btn).toHaveAttribute(
      "aria-controls",
      first.querySelector(".arch-recap")?.id,
    );

    fireEvent.click(btn);
    expect(first).toHaveClass("open");
    expect(btn).toHaveAttribute("aria-expanded", "true");
    expect(btn).toHaveAccessibleName(en.archivedLess);
    // Nothing more to load: the row only shows its whole recap.
    expect(calls).toHaveLength(1);

    fireEvent.click(btn);
    expect(first).not.toHaveClass("open");
    expect(btn).toHaveAccessibleName(en.archivedMore);

    // No recap: no line, no button.
    expect(last.querySelector(".arch-recap")).toBeNull();
    expect(within(last).queryByRole("button")).toBeNull();
    // No filter yet: no count.
    expect(count()).toBe("");
  });

  it("has no fold for a recap that fits its two lines", async () => {
    routeFetch({
      "GET /api/sessions": json(200, {
        items: [{ ...recapped()[0], recap: "Short, it fits." }],
      }),
    });
    render(renderMany());
    await screen.findByRole("list", { name: en.archived });
    expect(rows()[0].querySelector(".arch-recap")).toHaveTextContent(
      "Short, it fits.",
    );
    expect(within(rows()[0]).queryByRole("button")).toBeNull();
  });

  it("filters by title, project, branch and recap, every term, and marks them", async () => {
    routeFetch({ "GET /api/sessions": json(200, { items: recapped() }) });
    render(renderMany());
    await screen.findByRole("list", { name: en.archived });
    expect(filter()).toHaveAttribute("placeholder", en.archivedFilter);

    type("KEYSET");
    expect(titles()).toEqual(["Keyset paging"]);
    expect(count()).toBe("1 of 3");
    expect(rows()[0].querySelector(".arch-title mark")).toHaveTextContent(
      "Keyset",
    );
    type("beta");
    expect(titles()).toEqual(["Keyset paging"]);
    expect(rows()[0].querySelector(".arch-proj mark")).toHaveTextContent(
      "beta",
    );
    // The full branch is searched, the short one is shown and marked.
    type("flow/metering");
    expect(titles()).toEqual(["Keyset paging"]);
    type("metering-pages");
    expect(rows()[0].querySelector(".arch-branch mark")).toHaveTextContent(
      "metering-pages",
    );
    type("rail");
    expect(titles()).toEqual(["Effort in the model picker"]);
    expect(rows()[0].querySelector(".arch-recap mark")).toHaveTextContent(
      "rail",
    );
    // A gone project is searched by what the row shows.
    type(en.otherProjects);
    expect(titles()).toEqual(["Thumbnail cache"]);
    // Every term, across fields.
    type("effort alpha rail");
    expect(titles()).toEqual(["Effort in the model picker"]);
    type("effort beta");
    expect(screen.getByText(en.archivedNoMatch)).toBeInTheDocument();
    expect(screen.queryByRole("list", { name: en.archived })).toBeNull();
    expect(filter()).toHaveValue("effort beta");
    expect(count()).toBe("0 of 3");

    type("  ");
    expect(titles()).toEqual([
      "Effort in the model picker",
      "Keyset paging",
      "Thumbnail cache",
    ]);
    expect(document.querySelector(".arch-list mark")).toBeNull();
    expect(count()).toBe("");
  });

  it("keeps an open row open through filtering and reloads", async () => {
    const reloaded = recapped();
    reloaded[0].title = "Effort, reloaded";
    routeFetch({
      "GET /api/sessions": [
        () => json(200, { items: recapped() }),
        () => json(200, { items: reloaded }),
      ],
    });
    const { rerender } = render(renderMany(1));
    await screen.findByRole("list", { name: en.archived });
    fireEvent.click(
      within(rows()[1]).getByRole("button", { name: en.archivedMore }),
    );
    type("nothing");
    type("keyset");
    expect(rows()[0]).toHaveClass("open");
    type("");
    rerender(renderMany(2));
    expect(await screen.findByText("Effort, reloaded")).toBeInTheDocument();
    expect(rows()[1]).toHaveClass("open");
    expect(rows()[0]).not.toHaveClass("open");
  });
});
