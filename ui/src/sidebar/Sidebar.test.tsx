import {
  act,
  cleanup,
  fireEvent,
  render,
  screen,
  within,
} from "@testing-library/react";
import { useState } from "react";

import type { Project, SessionSummary } from "../api/types.gen";
import { resources } from "../i18n/resources";
import { AccountContext } from "../shell/AuthGate";
import { RECAP_CARD_DELAY } from "./RecapCard";
import { Sidebar } from "./Sidebar";
import { Notifications, resetNotices, show, type Notice } from "../notify";

const en = resources.en.sidebar;
const enNotify = resources.en.notify;

const NOW = new Date("2026-11-27T14:00:00Z");
const ago = (min: number) =>
  new Date(NOW.getTime() - min * 60_000).toISOString();

const proj = (id: string, name: string): Project => ({
  id,
  name,
  repos: [],
  setup: { state: "none", repos: [] },
  createdAt: ago(9000),
  defaultModel: "",
});

const s = (over: Partial<SessionSummary>): SessionSummary => ({
  id: "s",
  projectId: "pa",
  title: "t",
  titlePending: false,
  provider: "claude",
  model: "m",
  mode: "ask",
  status: "idle",
  unseen: false,
  repos: ["a"],
  branch: "b",
  backgroundTasks: 0,
  lastActivityAt: ago(1),
  createdAt: ago(9000),
  ...over,
});

const sessions = [
  s({ id: "ask", title: "Needs an answer", status: "question" }),
  s({ id: "new", title: "Done unseen", status: "done", unseen: true }),
  s({
    id: "seen",
    title: "Tidy seen",
    status: "done",
    lastActivityAt: ago(125),
  }),
  s({
    id: "lost",
    title: "Orphan",
    projectId: "gone",
    lastActivityAt: ago(3 * 1440),
  }),
  s({ id: "b1", title: "Beta work", projectId: "pb", status: "working" }),
];
const projects = [proj("pa", "alpha"), proj("pb", "beta")];

function renderSidebar(over: Partial<Parameters<typeof Sidebar>[0]> = {}) {
  const props = {
    sessions,
    projects,
    onSelect: vi.fn(),
    onNewSession: vi.fn(),
    loaded: true,
    error: null,
    onGrouping: vi.fn(),
    onRail: vi.fn(),
    onCloseDrawer: vi.fn(),
    onOpenSettings: vi.fn(),
    ...over,
  };
  const view = render(
    <AccountContext.Provider value={{ name: "owner", signOut: vi.fn() }}>
      <Sidebar {...props} />
    </AccountContext.Provider>,
  );
  return { ...view, props };
}

// head is a project's head: its heading (the fold button), what it hides
// while folded and the "+".
const head = (name: string) =>
  screen
    .getByRole("heading", { level: 2, name: new RegExp(`^${name}`) })
    .closest(".sb-proj-head") as HTMLElement;

// item opens the actions menu of the row (its wrapper) and returns the item
// named name.
const item = (wrap: HTMLElement, name: string) => {
  fireEvent.click(within(wrap).getByRole("button", { name: en.rowActions }));
  return screen.getByRole("menuitem", { name });
};

describe("Sidebar", () => {
  beforeEach(() => {
    vi.useFakeTimers({ toFake: ["Date"] });
    vi.setSystemTime(NOW);
  });
  afterEach(() => {
    vi.useRealTimers();
    vi.unstubAllGlobals();
    window.localStorage.clear();
    resetNotices();
  });

  it("groups by status: done only while unseen, idle rows with their time", () => {
    renderSidebar();
    const sec = (name: string) => screen.getByRole("region", { name });
    expect(sec(en.sectionDone).querySelectorAll(".srow")).toHaveLength(1);
    const idle = sec(en.sectionIdle);
    const seen = within(idle).getByRole("button", { name: /Tidy seen/ });
    expect(seen).toHaveTextContent("2h");
    expect(seen).not.toHaveTextContent(en.statusDone);
    expect(
      within(idle).getByRole("button", { name: /Orphan/ }),
    ).toHaveTextContent("3d");
    expect(
      within(sec(en.sectionNeeds)).getByRole("button", {
        name: /Needs an answer/,
      }),
    ).toHaveTextContent(en.statusQuestion);
  });

  it("shows a pending title as the placeholder until the helper's arrives", () => {
    const pending = s({
      id: "p",
      title: "please fix the flaky test",
      titlePending: true,
    });
    const { container, rerender, props } = renderSidebar({
      sessions: [pending],
    });
    // The sidebar's own New session button says the same: the row's title.
    const title = () => container.querySelector(".s-title");
    expect(title()).toHaveTextContent(resources.en.common.newSession);
    expect(screen.queryByText("please fix the flaky test")).toBeNull();

    rerender(
      <AccountContext.Provider value={{ name: "owner", signOut: vi.fn() }}>
        <Sidebar
          {...props}
          sessions={[
            { ...pending, title: "Fix flaky test", titlePending: false },
          ]}
        />
      </AccountContext.Provider>,
    );
    expect(title()).toHaveTextContent("Fix flaky test");
  });

  it("shows a clock on sessions the list marks scheduled", () => {
    renderSidebar({
      sessions: sessions.map((x) =>
        x.id === "b1"
          ? { ...x, scheduled: true }
          : x.id === "seen"
            ? { ...x, scheduled: false }
            : x,
      ),
    });
    const clocks = screen.getAllByRole("img", { name: en.scheduled });
    expect(clocks).toHaveLength(1);
    expect(clocks[0].closest("[data-session]")).toHaveAttribute(
      "data-session",
      "b1",
    );
  });

  it("shows a ring on sessions whose background tasks run, status untouched", () => {
    renderSidebar({
      sessions: sessions.map((x) =>
        x.id === "seen"
          ? { ...x, backgroundTasks: 2 }
          : x.id === "new"
            ? { ...x, backgroundTasks: 1 }
            : x,
      ),
    });
    const two = screen.getByRole("img", { name: "2 background tasks run" });
    expect(two).toHaveAttribute("title", "2 background tasks run");
    expect(two).toHaveTextContent("");
    const row = two.closest("[data-session]") as HTMLElement;
    expect(row).toHaveAttribute("data-session", "seen");
    expect(row).not.toHaveTextContent(en.statusWorking);
    expect(
      screen.getByRole("img", { name: "1 background task runs" }),
    ).toBeInTheDocument();
    expect(
      screen.getAllByRole("img", { name: /background task/ }),
    ).toHaveLength(2);
  });

  it("keeps a seen failed session's status word and colour; only the bold title goes", () => {
    const failed = (unseen: boolean) =>
      s({
        id: `f${unseen}`,
        title: `Broke ${unseen}`,
        status: "failed",
        unseen,
      });
    const { container } = renderSidebar({
      sessions: [failed(true), failed(false)],
    });
    for (const unseen of [true, false]) {
      const row = screen.getByRole("button", {
        name: new RegExp(`Broke ${unseen}`),
      });
      expect(row.classList.contains("unseen")).toBe(unseen);
      const word = within(row).getByText(en.statusFailed);
      expect(word).toHaveClass("status", "st-failed");
      expect(row.querySelector(".s-time")).toBeNull();
    }
    expect(container.querySelectorAll(".srow.unseen")).toHaveLength(1);
  });

  it("marks an orchestrated session by its composition, a standard one by its agent", () => {
    renderSidebar({
      sessions: [
        s({
          id: "o",
          title: "Lead",
          role: "orchestrator",
          composition: "orchestrated-opencode",
        }),
        s({
          id: "c",
          title: "Claude chief",
          role: "orchestrator",
          composition: "orchestrated",
        }),
        s({
          id: "k",
          title: "Kid",
          provider: "opencode",
          role: "standard",
          status: "question",
          parentId: "o",
          worksIn: "o",
        }),
        s({ id: "w", title: "Worker", role: "standard" }),
      ],
    });
    const chief = screen.getByRole("button", { name: /Claude chief/ });
    expect(within(chief).getByText("CC")).toHaveAttribute(
      "aria-hidden",
      "true",
    );
    const framed = chief.querySelector(".prov") as HTMLElement;
    expect(framed).toHaveClass("prov-or");
    expect(framed.title).toBe(resources.en.common.agentOrchestratedClaude);
    const kid = screen.getByRole("button", { name: /Kid/ });
    expect(within(kid).getByText("OC")).toBeInTheDocument();
    expect(within(kid).getByTitle("OpenCode")).toHaveClass("prov-oc");
    const lead = screen.getByRole("button", { name: /Lead/ });
    expect(within(lead).getByText("OR")).toHaveAttribute("aria-hidden", "true");
    const mixed = resources.en.common.agentOrchestrated;
    expect(lead.querySelector(".prov-or")).toHaveAttribute("title", mixed);
    expect(lead).toHaveAccessibleName(expect.stringContaining(mixed));
    expect(within(lead).queryByText("CC")).toBeNull();
    const worker = screen.getByRole("button", { name: /Worker/ });
    expect(within(worker).getByText("CC")).toBeInTheDocument();
    expect(within(worker).getByTitle("Claude Code")).toHaveClass("prov-cc");
  });

  it("switches the grouping with clicks and arrow keys", () => {
    const { props, rerender } = renderSidebar();
    const group = screen.getByRole("radiogroup", { name: en.groupLabel });
    const byStatus = within(group).getByRole("radio", {
      name: en.groupByStatus,
    });
    const byProject = within(group).getByRole("radio", {
      name: en.groupByProject,
    });
    expect(byStatus).toHaveAttribute("aria-checked", "true");
    expect(byProject).toHaveAttribute("tabindex", "-1");
    fireEvent.click(byProject);
    expect(props.onGrouping).toHaveBeenLastCalledWith("project");
    fireEvent.keyDown(byStatus, { key: "ArrowRight" });
    expect(props.onGrouping).toHaveBeenLastCalledWith("project");
    expect(byProject).toHaveFocus();
    fireEvent.keyDown(byStatus, { key: "Enter" });
    expect(props.onGrouping).toHaveBeenCalledTimes(2);

    rerender(<Sidebar {...props} grouping="project" />);
    const heads = screen
      .getAllByRole("heading", { level: 2 })
      .map((h) => h.querySelector(".nm")?.textContent ?? h.textContent);
    expect(heads).toEqual(["alpha", "beta", en.otherProjects]);
    fireEvent.keyDown(screen.getByRole("radio", { name: en.groupByProject }), {
      key: "ArrowLeft",
    });
    expect(props.onGrouping).toHaveBeenLastCalledWith("status");
  });

  it("lists projects without sessions by project, each with its +", () => {
    const { props } = renderSidebar({
      sessions: [sessions[4]],
      grouping: "project",
      projects: [proj("pa", "alpha"), proj("pb", "beta"), proj("pc", "gamma")],
    });
    // beta has a session: its own head. The one sandbox has no dot per
    // project.
    const beta = head("beta");
    expect(within(beta).queryByRole("img")).toBeNull();
    fireEvent.click(
      within(beta).getByRole("button", { name: "New session in beta" }),
    );
    expect(props.onNewSession).toHaveBeenLastCalledWith("pb");
    // alpha and gamma: one line each under "No sessions yet".
    const idle = screen.getByRole("region", { name: en.noSessionsYet });
    expect(within(idle).getAllByRole("listitem")).toHaveLength(2);
    expect(within(idle).queryByRole("img")).toBeNull();
    // No "+" per line: the line itself is the button.
    expect(idle.querySelector(".sb-add")).toBeNull();
    fireEvent.click(
      within(idle).getByRole("button", { name: "New session in gamma" }),
    );
    expect(props.onNewSession).toHaveBeenLastCalledWith("pc");
    expect(props.onNewSession).toHaveBeenCalledTimes(2);
    fireEvent.click(within(idle).getByText("alpha"));
    expect(props.onNewSession).toHaveBeenLastCalledWith("pa");
  });

  it("lists idle projects last used first, five until expanded, foldable", () => {
    const names = ["p1", "p2", "p3", "p4", "p5", "p6", "p7"];
    // p4 was worked in last (its session settled), p6 before it; the rest
    // never were: newest project first.
    const many = names.map((n, i) => ({
      ...proj(n, n),
      createdAt: ago(9000 - i),
    }));
    renderSidebar({
      sessions: [
        s({ id: "x4", projectId: "p4", settled: true, lastActivityAt: ago(5) }),
        s({
          id: "x6",
          projectId: "p6",
          settled: true,
          lastActivityAt: ago(50),
        }),
      ],
      projects: many,
      grouping: "project",
    });
    const idle = screen.getByRole("region", { name: en.noSessionsYet });
    const shown = () =>
      within(idle)
        .queryAllByRole("listitem")
        .map((li) => li.querySelector(".nm")?.textContent);
    expect(shown()).toEqual(["p4", "p6", "p7", "p5", "p3"]);
    expect(idle.querySelector(".sb-section-h .n")).toHaveTextContent("7");
    fireEvent.click(within(idle).getByRole("button", { name: "Show 2 more" }));
    expect(shown()).toEqual(["p4", "p6", "p7", "p5", "p3", "p2", "p1"]);
    fireEvent.click(within(idle).getByRole("button", { name: en.showLess }));
    expect(shown()).toHaveLength(5);
    const fold = within(idle).getByRole("button", {
      name: new RegExp(`^${en.noSessionsYet}`),
    });
    fireEvent.click(fold);
    expect(fold).toHaveAttribute("aria-expanded", "false");
    expect(within(idle).queryAllByRole("listitem")).toHaveLength(0);
    expect(within(idle).queryByRole("button", { name: /Show/ })).toBeNull();
  });

  it("leaves idle scratch projects out of the idle list", () => {
    renderSidebar({
      sessions: [],
      grouping: "project",
      projects: [
        proj("pa", "alpha"),
        { ...proj("ps", "scratch"), kind: "scratch" },
      ],
    });
    const idle = screen.getByRole("region", { name: en.noSessionsYet });
    const shown = within(idle)
      .getAllByRole("listitem")
      .map((li) => li.querySelector(".nm")?.textContent);
    expect(shown).toEqual(["alpha"]);
    expect(idle.querySelector(".sb-section-h .n")).toHaveTextContent("1");
    expect(screen.queryByText("scratch")).not.toBeInTheDocument();
  });

  it("keeps the head of a scratch project with an open session", () => {
    renderSidebar({
      sessions: [s({ id: "x", projectId: "ps", title: "Try it" })],
      grouping: "project",
      projects: [{ ...proj("ps", "scratch"), kind: "scratch" }],
    });
    const h = head("scratch");
    expect(
      within(h).getByRole("button", { name: "New session in scratch" }),
    ).toBeInTheDocument();
    expect(
      within(screen.getByRole("region", { name: "scratch" })).getByRole(
        "button",
        { name: /Try it/ },
      ),
    ).toBeInTheDocument();
    expect(
      screen.queryByRole("region", { name: en.noSessionsYet }),
    ).not.toBeInTheDocument();
  });

  it("shows a scratch project as a pill beside its badge, not in the rail", () => {
    const scratchProps = {
      sessions: [
        s({ id: "x", projectId: "ps", title: "Try it" }),
        s({ id: "y", projectId: "pa", title: "Plain" }),
      ],
      projects: [
        proj("pa", "alpha"),
        { ...proj("ps", "scratch 2"), kind: "scratch" as const },
      ],
    };
    const { props, rerender } = renderSidebar(scratchProps);
    const row = (title: string) =>
      screen.getByRole("button", { name: new RegExp(title) });
    const pill = row("Try it").querySelector(".s-proj .kind-pill");
    expect(pill).toHaveTextContent(/^scratch$/);
    expect(pill).toHaveAttribute("title", "scratch 2");
    expect(row("Try it").querySelector(".s-proj .mono-badge")).not.toBeNull();
    expect(row("Plain").querySelector(".kind-pill")).toBeNull();

    const wrap = (over: Partial<typeof props>) => (
      <AccountContext.Provider value={{ name: "owner", signOut: vi.fn() }}>
        <Sidebar {...props} {...over} />
      </AccountContext.Provider>
    );
    rerender(wrap({ grouping: "project" }));
    // The head reads the kind; its "+" still names the project.
    const scratchHead = head("scratch");
    expect(scratchHead.querySelector(".nm")).toHaveClass("kind-pill");
    expect(scratchHead.querySelector(".nm")).toHaveTextContent(/^scratch$/);
    expect(scratchHead.querySelector(".nm")).toHaveAttribute(
      "title",
      "scratch 2",
    );
    expect(
      within(scratchHead).getByRole("button", {
        name: "New session in scratch 2",
      }),
    ).toBeInTheDocument();
    expect(head("alpha").querySelector(".nm")).not.toHaveClass("kind-pill");
    expect(head("alpha").querySelector(".nm")).toHaveTextContent(/^alpha$/);

    rerender(wrap({ rail: true }));
    const rail = screen.getByRole("navigation", { name: en.railLabel });
    const tile = within(rail).getByRole("button", { name: /Try it/ });
    expect(tile.querySelector(".mono-badge")).not.toBeNull();
    expect(rail.querySelector(".kind-pill")).toBeNull();
  });

  it("says empty when the only projects are idle scratch projects", () => {
    const onOpenProjects = vi.fn();
    const onNewScratch = vi.fn(async () => {});
    renderSidebar({
      sessions: [],
      grouping: "project",
      projects: [
        { ...proj("ps", "scratch"), kind: "scratch" },
        { ...proj("pt", "scratch 2"), kind: "scratch" },
      ],
      onOpenProjects,
      onNewScratch,
    });
    expect(screen.getByText(en.empty)).toBeInTheDocument();
    expect(screen.queryByText(en.noProjects)).not.toBeInTheDocument();
    expect(
      screen.queryByRole("region", { name: en.noSessionsYet }),
    ).not.toBeInTheDocument();
    expect(screen.queryByText("scratch")).not.toBeInTheDocument();
    // The same links as without any project.
    fireEvent.click(screen.getByRole("button", { name: en.addProject }));
    expect(onOpenProjects).toHaveBeenCalled();
    fireEvent.click(screen.getByRole("button", { name: en.launcherScratch }));
    expect(onNewScratch).toHaveBeenCalledTimes(1);
  });

  it("keeps the + out of the heading, the project out of its rows", () => {
    renderSidebar({ grouping: "project" });
    const alpha = screen.getByRole("region", { name: "alpha" });
    const h = screen.getByRole("heading", { level: 2, name: /^alpha/ });
    expect(h).toHaveAccessibleName(/^alpha\s*3$/);
    // The heading holds its fold button only.
    const fold = within(h).getByRole("button");
    expect(fold).toHaveAttribute("aria-expanded", "true");
    expect(within(h).getByTitle("3 sessions")).toHaveTextContent("3");
    expect(within(h).queryByRole("img")).not.toBeInTheDocument();
    expect(
      within(head("alpha")).getByRole("button", {
        name: "New session in alpha",
      }),
    ).toBeInTheDocument();
    const row = within(alpha).getByRole("button", { name: /Needs an answer/ });
    expect(row).toHaveClass("in-proj");
    expect(row).not.toHaveTextContent("alpha");
    // By status the rows keep their project.
    cleanup();
    renderSidebar();
    expect(
      screen.getByRole("button", { name: /Needs an answer/ }),
    ).toHaveTextContent("alpha");
  });

  it("lists projects without sessions inert when nothing can start", () => {
    renderSidebar({
      sessions: [],
      grouping: "project",
      onNewSession: undefined,
    });
    expect(screen.getByText("alpha").closest("button")).toBeNull();
    expect(screen.queryByRole("button", { name: /New session in/ })).toBeNull();
  });

  it("says nothing about projects when the session list failed", () => {
    renderSidebar({
      sessions: [],
      projects: [],
      grouping: "project",
      error: "internal",
    });
    expect(screen.getByRole("alert")).toBeInTheDocument();
    expect(screen.queryByText(en.noProjects)).not.toBeInTheDocument();
    expect(screen.queryByText(en.empty)).not.toBeInTheDocument();
  });

  it("closes the drawer after a + on narrow screens", () => {
    const { props } = renderSidebar({
      sessions: [],
      grouping: "project",
      narrow: true,
      drawerOpen: true,
    });
    fireEvent.click(
      screen.getByRole("button", { name: "New session in alpha" }),
    );
    expect(props.onNewSession).toHaveBeenCalledWith("pa");
    expect(props.onCloseDrawer).toHaveBeenCalled();
  });

  it("points to the projects page without any project", () => {
    const onOpenProjects = vi.fn();
    renderSidebar({
      sessions: [],
      projects: [],
      grouping: "project",
      onOpenProjects,
    });
    expect(screen.getByText(en.noProjects)).toBeInTheDocument();
    fireEvent.click(screen.getByRole("button", { name: en.addProject }));
    expect(onOpenProjects).toHaveBeenCalled();
    cleanup();
    // A failed project list is not "no project".
    renderSidebar({
      sessions: [],
      projects: [],
      grouping: "project",
      projectsError: "internal",
    });
    expect(screen.queryByText(en.noProjects)).not.toBeInTheDocument();
    expect(screen.getByText(en.empty)).toBeInTheDocument();
  });

  it("opens the project launcher from New session, a pick starts there", () => {
    const { props } = renderSidebar({ selectedId: "b1" });
    const btn = screen.getByRole("button", { name: en.newSession });
    expect(btn).toHaveAttribute("aria-haspopup", "dialog");
    expect(btn).toHaveAttribute("aria-expanded", "false");
    fireEvent.click(btn);
    expect(btn).toHaveAttribute("aria-expanded", "true");
    expect(props.onNewSession).not.toHaveBeenCalled();
    const launcher = screen.getByRole("dialog", { name: en.launcherLabel });
    const input = within(launcher).getByRole("combobox");
    expect(input).toHaveFocus();
    // The selected session's project is active.
    const active = input.getAttribute("aria-activedescendant") as string;
    expect(document.getElementById(active)).toHaveTextContent("beta");

    // Escape closes it, focus back on the button.
    fireEvent.keyDown(input, { key: "Escape" });
    expect(screen.queryByRole("dialog", { name: en.launcherLabel })).toBeNull();
    expect(btn).toHaveFocus();

    // A click on the button again closes it too.
    fireEvent.click(btn);
    fireEvent.click(btn);
    expect(screen.queryByRole("dialog", { name: en.launcherLabel })).toBeNull();

    // A mousedown outside closes it.
    fireEvent.click(btn);
    fireEvent.mouseDown(document.body);
    expect(screen.queryByRole("dialog", { name: en.launcherLabel })).toBeNull();

    fireEvent.click(btn);
    fireEvent.click(screen.getAllByRole("option", { name: /alpha/ })[0]);
    expect(props.onNewSession).toHaveBeenCalledWith("pa");
    expect(screen.queryByRole("dialog", { name: en.launcherLabel })).toBeNull();
  });

  it("makes a scratch project from the launcher and closes it", () => {
    const onNewScratch = vi.fn(async () => {});
    const { props } = renderSidebar({
      onNewScratch,
      narrow: true,
      drawerOpen: true,
    });
    fireEvent.click(screen.getByRole("button", { name: en.newSession }));
    fireEvent.click(screen.getByText(en.launcherScratch));
    expect(onNewScratch).toHaveBeenCalledTimes(1);
    expect(props.onNewSession).not.toHaveBeenCalled();
    expect(props.onCloseDrawer).toHaveBeenCalled();
    expect(screen.queryByRole("dialog", { name: en.launcherLabel })).toBeNull();
  });

  it("offers a scratch project without any project", () => {
    const onNewScratch = vi.fn(async () => {});
    const over = { sessions: [], projects: [], grouping: "project" as const };
    renderSidebar(over);
    expect(
      screen.queryByRole("button", { name: en.launcherScratch }),
    ).toBeNull();
    cleanup();
    renderSidebar({ ...over, onNewScratch });
    expect(screen.getByText(en.noProjects)).toBeInTheDocument();
    expect(screen.queryByText(en.empty)).not.toBeInTheDocument();
    fireEvent.click(screen.getByRole("button", { name: en.launcherScratch }));
    expect(onNewScratch).toHaveBeenCalledTimes(1);
  });

  it("opens the project launcher from the rail's New session", () => {
    const { props } = renderSidebar({ rail: true });
    const btn = screen.getByRole("button", { name: en.newSession });
    expect(btn).toHaveAttribute("aria-haspopup", "dialog");
    fireEvent.click(btn);
    const launcher = screen.getByRole("dialog", { name: en.launcherLabel });
    fireEvent.click(
      within(launcher).getAllByRole("option", { name: /beta/ })[0],
    );
    expect(props.onNewSession).toHaveBeenCalledWith("pb");
  });

  it("closes the launcher when the search opens", () => {
    renderSidebar();
    const btn = screen.getByRole("button", { name: en.newSession });
    const launcher = () =>
      screen.queryByRole("dialog", { name: en.launcherLabel });
    fireEvent.click(btn);
    expect(launcher()).not.toBeNull();
    fireEvent.keyDown(window, { key: "k", metaKey: true });
    expect(launcher()).toBeNull();
    expect(
      screen.getByPlaceholderText(en.searchPlaceholder),
    ).toBeInTheDocument();
    fireEvent.keyDown(window, { key: "k", metaKey: true });
    expect(screen.queryByPlaceholderText(en.searchPlaceholder)).toBeNull();

    // The search button too.
    fireEvent.click(btn);
    expect(launcher()).not.toBeNull();
    fireEvent.click(screen.getByRole("button", { name: en.search }));
    expect(launcher()).toBeNull();
  });

  it("closes the launcher with the drawer", () => {
    const { props, rerender } = renderSidebar({
      narrow: true,
      drawerOpen: true,
    });
    fireEvent.click(screen.getByRole("button", { name: en.newSession }));
    expect(
      screen.getByRole("dialog", { name: en.launcherLabel }),
    ).toBeInTheDocument();
    const at = (drawerOpen: boolean) =>
      rerender(
        <AccountContext.Provider value={{ name: "owner", signOut: vi.fn() }}>
          <Sidebar {...props} narrow drawerOpen={drawerOpen} />
        </AccountContext.Provider>,
      );
    at(false);
    at(true);
    expect(screen.queryByRole("dialog", { name: en.launcherLabel })).toBeNull();
  });

  it("starts a plain new session from New session without any project", () => {
    const { props } = renderSidebar({ sessions: [], projects: [] });
    const btn = screen.getByRole("button", { name: en.newSession });
    expect(btn).not.toHaveAttribute("aria-haspopup");
    fireEvent.click(btn);
    expect(props.onNewSession).toHaveBeenCalledWith(undefined);
    expect(screen.queryByRole("dialog", { name: en.launcherLabel })).toBeNull();
  });

  it("collapses to the rail: icons, sessions with status dots, the account", () => {
    const { props, rerender } = renderSidebar();
    fireEvent.click(screen.getByRole("button", { name: en.collapse }));
    expect(props.onRail).toHaveBeenCalledWith(true);

    rerender(
      <AccountContext.Provider value={{ name: "owner", signOut: vi.fn() }}>
        <Sidebar {...props} rail selectedId="ask" newSessionOpen />
      </AccountContext.Provider>,
    );
    const expand = screen.getByRole("button", { name: en.expand });
    expect(expand).toHaveAttribute("aria-pressed", "true");
    expect(screen.queryByRole("navigation", { name: en.listLabel })).toBeNull();
    const rail = screen.getByRole("navigation", { name: en.railLabel });
    const items = within(rail).getAllByRole("button");
    expect(items.map((b) => b.getAttribute("aria-label"))).toEqual([
      "alpha: Needs an answer (Question)",
      "beta: Beta work (Working)",
      "alpha: Done unseen (Done)",
      "alpha: Tidy seen",
      ": Orphan",
    ]);
    expect(items[0]).toHaveAttribute("aria-current", "true");
    expect(items[0].querySelector(".rail-dot")).not.toBeNull();
    expect(items[3].querySelector(".rail-dot")).toBeNull();
    fireEvent.click(items[1]);
    expect(props.onSelect).toHaveBeenCalledWith("b1");
    expect(props.onCloseDrawer).not.toHaveBeenCalled();

    const newBtn = screen.getByRole("button", { name: en.newSession });
    expect(newBtn).toHaveAttribute("aria-current", "page");
    fireEvent.click(newBtn);
    fireEvent.click(screen.getAllByRole("option", { name: /alpha/ })[0]);
    expect(props.onNewSession).toHaveBeenCalledWith("pa");
    fireEvent.click(screen.getByRole("button", { name: "Account: owner" }));
    expect(props.onOpenSettings).toHaveBeenCalled();
    fireEvent.click(screen.getByRole("button", { name: en.search }));
    expect(
      screen.getByPlaceholderText(en.searchPlaceholder),
    ).toBeInTheDocument();
    fireEvent.click(expand);
    expect(props.onRail).toHaveBeenLastCalledWith(false);
  });

  it("is a modal drawer on narrow screens: focus inside, Tab kept, Escape and choices close it", () => {
    const { props, rerender, container } = renderSidebar({
      narrow: true,
      rail: true,
    });
    const aside = container.querySelector("aside") as HTMLElement;
    // Closed: out of reach, the rail ignored.
    expect(aside).toHaveAttribute("inert");
    expect(screen.queryByRole("dialog")).toBeNull();

    rerender(
      <AccountContext.Provider value={{ name: "owner", signOut: vi.fn() }}>
        <Sidebar {...props} narrow rail drawerOpen />
      </AccountContext.Provider>,
    );
    const dialog = screen.getByRole("dialog", { name: en.label });
    expect(dialog).toHaveAttribute("aria-modal", "true");
    const close = screen.getByRole("button", { name: en.closeSidebar });
    // The drawer has the grouping switch too: its checked radio comes first.
    const first = screen.getByRole("radio", { name: en.groupByStatus });
    expect(first).toHaveFocus();
    expect(close).not.toHaveAttribute("aria-pressed");

    // Tab from the last control wraps to the first, Shift+Tab back.
    const account = screen.getByRole("button", { name: "Account: owner" });
    account.focus();
    fireEvent.keyDown(account, { key: "Tab" });
    expect(first).toHaveFocus();
    fireEvent.keyDown(first, { key: "Tab", shiftKey: true });
    expect(account).toHaveFocus();
    fireEvent.keyDown(account, { key: "a" });

    fireEvent.keyDown(close, { key: "Escape" });
    expect(props.onCloseDrawer).toHaveBeenCalledTimes(1);
    fireEvent.click(close);
    expect(props.onCloseDrawer).toHaveBeenCalledTimes(2);
    fireEvent.click(screen.getByRole("button", { name: /Beta work/ }));
    expect(props.onSelect).toHaveBeenCalledWith("b1");
    expect(props.onCloseDrawer).toHaveBeenCalledTimes(3);
    fireEvent.click(screen.getByRole("button", { name: en.newSession }));
    fireEvent.click(screen.getAllByRole("option", { name: /alpha/ })[0]);
    expect(props.onNewSession).toHaveBeenCalledWith("pa");
    expect(props.onCloseDrawer).toHaveBeenCalledTimes(4);
    fireEvent.click(account);
    fireEvent.click(
      screen.getByRole("menuitem", { name: resources.en.shell.settings }),
    );
    expect(props.onOpenSettings).toHaveBeenCalled();
    expect(props.onCloseDrawer).toHaveBeenCalledTimes(5);
  });

  // Owner decision: no search field; a magnifier icon beside the wordmark and
  // the collapse button, and Cmd/Ctrl+K.
  it("opens the search from an icon button at the top and from Cmd+K", () => {
    const { container } = renderSidebar();
    const search = screen.getByRole("button", { name: en.search });
    expect(search).toHaveClass("icon-btn");
    expect(search).toHaveTextContent("");
    expect(search.closest(".sb-top")).not.toBeNull();
    expect(screen.getAllByRole("button", { name: en.search })).toHaveLength(1);
    expect(container.querySelector(".sb-tools kbd")).toBeNull();
    fireEvent.click(search);
    expect(
      screen.getByPlaceholderText(en.searchPlaceholder),
    ).toBeInTheDocument();
    fireEvent.keyDown(window, { key: "k", metaKey: true });
    expect(screen.queryByPlaceholderText(en.searchPlaceholder)).toBeNull();
    fireEvent.keyDown(window, { key: "k", ctrlKey: true });
    expect(
      screen.getByPlaceholderText(en.searchPlaceholder),
    ).toBeInTheDocument();
  });

  it("puts the grouping switch in the top bar, New session alone below", () => {
    const { container, props } = renderSidebar();
    const group = screen.getByRole("radiogroup", { name: en.groupLabel });
    expect(group.closest(".sb-top-btns")).not.toBeNull();
    expect(container.querySelector(".sb-tools [role=radiogroup]")).toBeNull();
    const byProject = within(group).getByRole("radio", {
      name: en.groupByProject,
    });
    expect(byProject).toHaveAttribute("title", en.groupByProject);
    expect(byProject).toHaveTextContent("");
    fireEvent.keyDown(byProject, { key: "ArrowDown" });
    expect(props.onGrouping).toHaveBeenLastCalledWith("project");
    fireEvent.click(byProject);
    expect(props.onGrouping).toHaveBeenCalledTimes(2);
  });

  it("lists pinned sessions first, with their project, in both groupings", () => {
    const list = [
      ...sessions,
      s({ id: "pin", title: "Pinned one", status: "approval", pinned: true }),
    ];
    for (const grouping of ["status", "project"] as const) {
      renderSidebar({ sessions: list, grouping });
      const pinned = screen.getByRole("region", { name: en.sectionPinned });
      const row = within(pinned).getByRole("button", { name: /Pinned one/ });
      expect(row).toHaveTextContent("alpha");
      expect(row).not.toHaveClass("in-proj");
      expect(
        screen.getAllByRole("button", { name: /Pinned one/ }),
      ).toHaveLength(1);
      // The heading does not fold.
      const h = screen.getByRole("heading", { name: /^Pinned/ });
      expect(within(h).queryByRole("button")).toBeNull();
      cleanup();
    }
  });

  it("folds a status section", () => {
    renderSidebar();
    const fold = screen.getByRole("button", { name: /^Seen/ });
    expect(fold).toHaveAttribute("aria-expanded", "true");
    expect(fold.querySelector(".chev.open")).not.toBeNull();
    fireEvent.click(fold);
    expect(fold).toHaveAttribute("aria-expanded", "false");
    expect(fold.querySelector(".chev.open")).toBeNull();
    // The section keeps its heading, inside it, and drops its rows.
    const seen = screen.getByRole("region", { name: en.sectionIdle });
    expect(within(seen).getByRole("heading")).toContainElement(fold);
    expect(within(seen).getAllByRole("button")).toEqual([fold]);
    expect(screen.queryByRole("button", { name: /Tidy seen/ })).toBeNull();
    // The others stay open.
    expect(
      within(screen.getByRole("region", { name: en.sectionWorking })).getByRole(
        "button",
        { name: /Beta work/ },
      ),
    ).toBeInTheDocument();
  });

  it("folds a project, says what it hides, and keeps it folded", () => {
    const list = [
      ...sessions,
      s({ id: "run", title: "Running", status: "working" }),
    ];
    renderSidebar({ sessions: list, grouping: "project" });
    fireEvent.click(
      within(head("alpha")).getByRole("button", { name: /^alpha/ }),
    );
    expect(
      screen.getByRole("region", { name: "alpha" }).querySelector(".srow"),
    ).toBeNull();
    expect(
      screen.queryByRole("button", { name: /Needs an answer/ }),
    ).toBeNull();
    // Needs you wins over working and unseen.
    const hint = within(head("alpha")).getByTitle("1 needs you");
    expect(hint).toHaveClass("status", "st-approval", "head-urg");
    expect(hint).toHaveTextContent("1");
    // beta, open, shows no hint.
    expect(head("beta").querySelector(".head-urg")).toBeNull();
    // A new mount (a reload) reads the fold back.
    cleanup();
    renderSidebar({ sessions: list, grouping: "project" });
    expect(
      screen.queryByRole("button", { name: /Needs an answer/ }),
    ).toBeNull();
    expect(
      within(head("alpha")).getByRole("button", { name: /^alpha/ }),
    ).toHaveAttribute("aria-expanded", "false");
    // Folded beta: working, no one waits.
    fireEvent.click(
      within(head("beta")).getByRole("button", { name: /^beta/ }),
    );
    expect(within(head("beta")).getByTitle("1 working")).toHaveClass(
      "st-working",
    );
  });

  it("counts sessions, not rows, and keeps an all-pinned project's head", () => {
    const list = [
      s({ id: "lead", title: "Lead", status: "working" }),
      s({ id: "k1", title: "Kid one", status: "question", parentId: "lead" }),
      s({ id: "k2", title: "Kid two", status: "plan", parentId: "lead" }),
      s({ id: "kp", title: "Kid pinned", pinned: true, parentId: "lead" }),
      s({ id: "bp", title: "Beta pinned", projectId: "pb", pinned: true }),
      s({ id: "ca", title: "Gamma aside", projectId: "pc", settled: true }),
    ];
    const three = [...projects, proj("pc", "gamma")];
    renderSidebar({ sessions: list, projects: three, grouping: "project" });
    const pinned = screen.getByRole("region", { name: en.sectionPinned });
    // The pinned child is a row of its own in Pinned.
    expect(
      within(pinned).getByRole("button", { name: /Kid pinned/ }),
    ).toBeInTheDocument();
    expect(pinned.querySelector(".sb-section-h .n")).toHaveTextContent("2");
    // Its parent counts itself and the two children left with it.
    expect(within(head("alpha")).getByTitle("3 sessions")).toHaveTextContent(
      "3",
    );
    const alpha = screen.getByRole("region", { name: "alpha" });
    expect(alpha.querySelector(".srow")).toHaveTextContent(
      "2 started sessions",
    );
    // beta's only open session is pinned: its head stays, with 0 and its +.
    expect(within(head("beta")).getByTitle("0 sessions")).toHaveTextContent(
      "0",
    );
    expect(
      within(head("beta")).getByRole("button", { name: "New session in beta" }),
    ).toBeInTheDocument();
    expect(
      screen.getByRole("region", { name: "beta" }).querySelector(".srow"),
    ).toBeNull();
    // Only gamma, whose one session is set aside, is idle.
    const idle = screen.getByRole("region", { name: en.noSessionsYet });
    expect(within(idle).getByText("gamma")).toBeInTheDocument();
    expect(within(idle).queryByText("beta")).toBeNull();
    // Folded, the hint counts the waiting sessions, not the one row.
    fireEvent.click(
      within(head("alpha")).getByRole("button", { name: /^alpha/ }),
    );
    expect(within(head("alpha")).getByTitle("2 need you")).toHaveTextContent(
      "2",
    );
    // By status, a section counts sessions too.
    cleanup();
    renderSidebar({ sessions: list, projects: three, grouping: "status" });
    expect(
      screen
        .getByRole("region", { name: en.sectionNeeds })
        .querySelector(".sb-section-h .n"),
    ).toHaveTextContent("3");
  });

  it("names unseen rows on a folded head when nothing needs or works", () => {
    renderSidebar({
      sessions: [sessions[1], sessions[2]],
      grouping: "project",
    });
    fireEvent.click(
      within(head("alpha")).getByRole("button", { name: /^alpha/ }),
    );
    expect(within(head("alpha")).getByTitle("1 unseen")).toHaveClass(
      "st-unseen",
    );
  });

  const quiet = (n: number) =>
    Array.from({ length: n }, (_, i) =>
      s({ id: `q${i}`, title: `Quiet ${i}`, lastActivityAt: ago(10 + i) }),
    );

  it("cuts a long quiet list to Show N more and back", () => {
    renderSidebar({ sessions: quiet(8) });
    const seen = () => screen.getByRole("region", { name: en.sectionIdle });
    const titles = () =>
      within(seen())
        .getAllByRole("button")
        .filter((b) => b.classList.contains("srow"))
        .map((b) => b.querySelector(".s-title")?.textContent);
    expect(titles()).toEqual([
      "Quiet 0",
      "Quiet 1",
      "Quiet 2",
      "Quiet 3",
      "Quiet 4",
    ]);
    const more = within(seen()).getByRole("button", { name: "Show 3 more" });
    expect(more).toHaveClass("sb-more");
    fireEvent.click(more);
    expect(titles()).toHaveLength(8);
    fireEvent.click(within(seen()).getByRole("button", { name: en.showLess }));
    expect(titles()).toHaveLength(5);
  });

  it("keeps loud rows and the selected one beyond the limit", () => {
    const loud = Array.from({ length: 6 }, (_, i) =>
      s({
        id: `w${i}`,
        title: `Busy ${i}`,
        status: "working",
        lastActivityAt: ago(i),
      }),
    );
    renderSidebar({
      sessions: [...loud, ...quiet(4)],
      grouping: "project",
      selectedId: "q3",
    });
    const alpha = screen.getByRole("region", { name: "alpha" });
    for (let i = 0; i < 6; i++)
      expect(
        within(alpha).getByRole("button", { name: new RegExp(`Busy ${i}`) }),
      );
    // No room left for quiet rows, but the selected one stays.
    expect(
      within(alpha).getByRole("button", { name: /Quiet 3/ }),
    ).toHaveAttribute("aria-current", "true");
    expect(within(alpha).queryByRole("button", { name: /Quiet 0/ })).toBeNull();
    expect(
      within(alpha).getByRole("button", { name: "Show 3 more" }),
    ).toBeInTheDocument();
  });

  it("indents a started session under its parent", () => {
    const { container } = renderSidebar({
      sessions: [
        s({
          id: "lead",
          title: "Lead",
          status: "working",
          role: "orchestrator",
        }),
        s({ id: "kid", title: "Kid", status: "question", parentId: "lead" }),
      ],
    });
    // The child's question pulls the row into Needs you.
    const needs = screen.getByRole("region", { name: en.sectionNeeds });
    const [parent, child] = [...needs.querySelectorAll(".srow")];
    expect(parent).toHaveTextContent("Lead");
    expect(parent).toHaveTextContent("1 started session");
    expect(parent).toHaveTextContent("alpha");
    expect(child).toHaveTextContent("Kid");
    expect(child).toHaveClass("srow", "in-proj");
    // Indent and guide line are the wrapper's.
    expect(child.parentElement).toHaveClass("srow-wrap", "child");
    expect(parent.parentElement).not.toHaveClass("child");
    expect(child).not.toHaveTextContent("alpha");
    expect(container.querySelectorAll(".srow")).toHaveLength(2);
  });

  it("shelves settled sessions under a folded Done", () => {
    const list = [
      ...sessions,
      s({
        id: "set",
        title: "Set aside",
        status: "question",
        settled: true,
        lastActivityAt: ago(9 * 1440),
      }),
    ];
    renderSidebar({ sessions: list });
    expect(screen.queryByRole("button", { name: /Set aside/ })).toBeNull();
    const fold = screen.getByRole("button", { name: /^Done/ });
    expect(fold).toHaveAttribute("aria-expanded", "false");
    expect(fold).toHaveTextContent("1");
    fireEvent.click(fold);
    const shelf = screen.getByRole("region", { name: en.sectionSettled });
    const row = within(shelf).getByRole("button", { name: /Set aside/ });
    expect(row).toHaveClass("settled");
    expect(row).toHaveTextContent("1w");
    expect(row).not.toHaveTextContent(en.statusQuestion);
  });

  it("shelves a quiet child under its settled parent", () => {
    renderSidebar({
      sessions: [
        s({ id: "plain", title: "Plain seen", status: "done" }),
        s({
          id: "lead",
          title: "Lead",
          status: "done",
          role: "orchestrator",
          settled: true,
        }),
        s({ id: "kid", title: "Kid", status: "done", parentId: "lead" }),
      ],
      onPin: vi.fn(),
      onSettle: vi.fn(),
      onRename: vi.fn(),
      onArchive: vi.fn(),
    });
    const seen = screen.getByRole("region", { name: en.sectionIdle });
    expect(
      within(seen).getByRole("button", { name: /Plain seen/ }),
    ).toBeInTheDocument();
    expect(within(seen).queryByRole("button", { name: /Kid/ })).toBeNull();
    fireEvent.click(screen.getByRole("button", { name: /^Done/ }));
    const shelf = screen.getByRole("region", { name: en.sectionSettled });
    const [parent, child] = [...shelf.querySelectorAll(".srow")];
    expect(parent).toHaveTextContent("Lead");
    expect(parent).toHaveTextContent("1 started session");
    expect(child).toHaveTextContent("Kid");
    expect(child.parentElement).toHaveClass("srow-wrap", "child");
    expect(within(seen).queryByRole("button", { name: /Kid/ })).toBeNull();
    // It stands there by its parent: its menu neither sets it aside nor
    // brings it back.
    item(child.parentElement as HTMLElement, en.archiveRow);
    expect(screen.getAllByRole("menuitem").map((i) => i.textContent)).toEqual([
      en.pin,
      en.rename,
      en.archiveRow,
    ]);
  });

  it("shows a settled session's quiet child as a shelf row", () => {
    renderSidebar({
      sessions: [
        s({ id: "lead", title: "Lead", settled: true }),
        s({
          id: "kid",
          title: "Kid",
          status: "failed",
          parentId: "lead",
          branch: "flow/kid-branch",
        }),
      ],
    });
    fireEvent.click(screen.getByRole("button", { name: /^Done/ }));
    const kid = screen.getByRole("button", { name: /Kid/ });
    expect(kid).toHaveClass("settled");
    expect(kid).not.toHaveTextContent(en.statusFailed);
    expect(kid.querySelector(".s-time")).not.toBeNull();
    expect(kid).not.toHaveTextContent("kid-branch");
  });

  it("shelves the selected child of a settled session too, once seen", () => {
    const list = [
      s({ id: "plain", title: "Plain seen", status: "done" }),
      s({ id: "lead", title: "Lead", settled: true }),
      s({
        id: "kid",
        title: "Kid",
        status: "done",
        unseen: true,
        parentId: "lead",
      }),
    ];
    function Owner() {
      const [seen, setSeen] = useState<string[]>([]);
      return (
        <Sidebar
          sessions={list.map((x) =>
            seen.includes(x.id) ? { ...x, unseen: false } : x,
          )}
          projects={projects}
          selectedId={seen[seen.length - 1]}
          onSelect={(id) => setSeen((was) => [...was, id])}
          loaded
          error={null}
        />
      );
    }
    render(<Owner />);
    const sec = (name: string) => within(screen.getByRole("region", { name }));
    fireEvent.click(sec(en.sectionDone).getByRole("button", { name: /Kid/ }));
    expect(
      sec(en.sectionIdle).queryByRole("button", { name: /Kid/ }),
    ).toBeNull();
    fireEvent.click(screen.getByRole("button", { name: /^Done/ }));
    const kid = sec(en.sectionSettled).getByRole("button", { name: /Kid/ });
    expect(kid).toHaveAttribute("aria-current", "true");
    expect(kid.parentElement).toHaveClass("child");
  });

  it("offers Reopen on a settled session, not on a settled child under it", () => {
    renderSidebar({
      sessions: [
        s({ id: "lead", title: "Lead", settled: true }),
        s({ id: "kid", title: "Kid", settled: true, parentId: "lead" }),
      ],
      onPin: vi.fn(),
      onSettle: vi.fn(),
      onRename: vi.fn(),
      onArchive: vi.fn(),
    });
    fireEvent.click(screen.getByRole("button", { name: /^Done/ }));
    const menuOf = (name: RegExp) => {
      const row = screen.getByRole("button", { name });
      item(row.parentElement as HTMLElement, en.archiveRow);
      return screen.getAllByRole("menuitem").map((i) => i.textContent);
    };
    expect(menuOf(/Lead/)).toEqual([
      en.unsettle,
      en.pin,
      en.rename,
      en.archiveRow,
    ]);
    expect(menuOf(/Kid/)).toEqual([en.pin, en.rename, en.archiveRow]);
  });

  it("shows no branch on the row of a session without one, its meta stays", () => {
    renderSidebar({
      sessions: [
        s({ id: "o", title: "With branch", branch: "flow/open-branch" }),
        s({
          id: "n",
          title: "Without branch",
          branch: "",
          repos: [],
          scheduled: true,
        }),
      ],
    });
    const line = (name: RegExp) =>
      screen
        .getByRole("button", { name })
        .querySelector(".s-branch") as HTMLElement;
    expect(line(/With branch/)).toHaveTextContent("open-branch");
    expect(line(/With branch/).querySelectorAll("svg")).toHaveLength(1);
    const none = line(/Without branch/);
    expect(none.children).toHaveLength(1);
    expect(
      within(none).getByRole("img", { name: en.scheduled }),
    ).toBeInTheDocument();
  });

  it("marks the meta line of a row without a branch, its started sessions first", () => {
    renderSidebar({
      sessions: [
        s({ id: "o", title: "With branch", branch: "flow/open-branch" }),
        s({ id: "ok", title: "Kid one", parentId: "o" }),
        s({ id: "n", title: "Without branch", branch: "", repos: [] }),
        s({ id: "nk", title: "Kid two", parentId: "n" }),
      ],
    });
    const line = (name: RegExp) =>
      screen
        .getByRole("button", { name })
        .querySelector(".s-branch") as HTMLElement;
    const none = line(/Without branch/);
    expect(none).toHaveClass("nobranch");
    expect(none.querySelector("svg")).toBeNull();
    // The first child, which the CSS hides on this line.
    expect(none.firstElementChild).toHaveClass("s-sep");
    expect(none.lastElementChild).toHaveTextContent(/^1 started session$/);
    const withBranch = line(/With branch/);
    expect(withBranch).not.toHaveClass("nobranch");
    expect(withBranch.querySelector("svg")).not.toBeNull();
    expect(withBranch).toHaveTextContent("open-branch");
    expect(withBranch.lastElementChild).toHaveTextContent(
      /^1 started session$/,
    );
    const sep = withBranch.lastElementChild?.previousElementSibling;
    expect(sep).toHaveClass("s-sep");
    expect(sep).toHaveTextContent(en.metaSeparator);
    expect(sep).toHaveAttribute("aria-hidden", "true");
  });

  it("drops the branch line of a settled row, its counts beside the project", () => {
    const list = [
      s({ id: "o", title: "Open one", branch: "flow/open-branch" }),
      s({
        id: "set",
        title: "Set aside",
        settled: true,
        branch: "flow/set-branch",
        repos: ["a", "b"],
        scheduled: true,
      }),
      s({
        id: "kid",
        title: "Its child",
        parentId: "set",
        settled: true,
        branch: "flow/kid-branch",
      }),
    ];
    for (const grouping of ["status", "project"] as const) {
      renderSidebar({ sessions: list, grouping });
      const open = screen.getByRole("button", { name: /Open one/ });
      expect(open).toHaveTextContent("open-branch");
      expect(open.querySelector(".s-branch")).not.toBeNull();
      fireEvent.click(screen.getByRole("button", { name: /^Done/ }));
      const row = screen.getByRole("button", { name: /Set aside/ });
      expect(row).not.toHaveTextContent("set-branch");
      expect(row.querySelector(".s-branch")).toBeNull();
      const meta = row.querySelector(".s-meta") as HTMLElement;
      expect(meta).toHaveTextContent("2 repos");
      expect(meta).toHaveTextContent("1 started session");
      expect(
        within(meta).getByRole("img", { name: en.scheduled }),
      ).toBeTruthy();
      // Beside the project, on the first line.
      expect(meta.parentElement?.querySelector(".s-proj")).toHaveTextContent(
        "alpha",
      );
      const kid = screen.getByRole("button", { name: /Its child/ });
      expect(kid).toHaveClass("in-proj", "settled");
      expect(kid).not.toHaveTextContent("kid-branch");
      // Alone on its line: no separator before the first count.
      expect(meta).not.toHaveClass("alone");
      expect(kid.querySelector(".s-meta")).toHaveClass("alone");
      cleanup();
      window.localStorage.clear();
    }
  });

  it("keeps the background-task icon on a settled row", () => {
    renderSidebar({
      sessions: [
        s({ id: "set", title: "Set aside", settled: true, backgroundTasks: 2 }),
      ],
    });
    fireEvent.click(screen.getByRole("button", { name: /^Done/ }));
    const row = screen.getByRole("button", { name: /Set aside/ });
    expect(row.querySelector(".s-meta .s-bg")).not.toBeNull();
  });

  const acts = () => ({
    onPin: vi.fn(),
    onSettle: vi.fn(),
    onRename: vi.fn(),
    onArchive: vi.fn(),
  });
  const wrapOf = (name: RegExp) =>
    screen.getByRole("button", { name }).parentElement as HTMLElement;
  const items = () => screen.getAllByRole("menuitem").map((i) => i.textContent);

  it("offers mark done, pin, rename and archive in each row's menu", () => {
    const handlers = acts();
    const list = [
      s({ id: "p", title: "Pinned row", pinned: true }),
      s({ id: "x", title: "Shelved", settled: true }),
      s({ id: "o", title: "Open row" }),
    ];
    renderSidebar({ sessions: list, ...handlers });
    const open = wrapOf(/Open row/);
    expect(open).toHaveClass("srow-wrap", "has-acts");
    // The row itself stays one button, the menu button its sibling.
    expect(within(open).getByRole("button", { name: /Open row/ })).toHaveClass(
      "srow",
    );
    const button = within(open).getByRole("button", { name: en.rowActions });
    expect(button).toHaveAttribute("aria-haspopup", "menu");
    expect(button).toHaveAttribute("aria-expanded", "false");
    fireEvent.click(button);
    expect(button).toHaveAttribute("aria-expanded", "true");
    // On the body: the list would clip it.
    const menu = screen.getByRole("menu", { name: en.rowActions });
    expect(menu.parentElement).toBe(document.body);
    expect(items()).toEqual([en.settle, en.pin, en.rename, en.archiveRow]);
    expect(within(menu).getByRole("separator")).toBeInTheDocument();
    expect(screen.getByRole("menuitem", { name: en.archiveRow })).toHaveClass(
      "danger",
    );
    // The first item takes the focus.
    expect(screen.getByRole("menuitem", { name: en.settle })).toHaveFocus();
    fireEvent.click(screen.getByRole("menuitem", { name: en.pin }));
    expect(handlers.onPin).toHaveBeenCalledWith("o", true);
    // Choosing closes the menu, the focus back on its button.
    expect(screen.queryByRole("menu")).toBeNull();
    expect(button).toHaveFocus();
    fireEvent.click(item(open, en.settle));
    expect(handlers.onSettle).toHaveBeenCalledWith("o", true);
    fireEvent.click(item(open, en.archiveRow));
    expect(handlers.onArchive).toHaveBeenCalledWith("o");
    // The labels follow the row's flags.
    fireEvent.click(item(wrapOf(/Pinned row/), en.unpin));
    expect(handlers.onPin).toHaveBeenLastCalledWith("p", false);
    fireEvent.click(screen.getByRole("button", { name: /^Done/ }));
    fireEvent.click(item(wrapOf(/Shelved/), en.unsettle));
    expect(handlers.onSettle).toHaveBeenLastCalledWith("x", false);
    expect(handlers.onArchive).toHaveBeenCalledTimes(1);
  });

  it("opens one row's menu at a time; Escape or a tap beside it closes it", () => {
    renderSidebar({ ...acts() });
    const [first, second] = screen.getAllByRole("button", {
      name: en.rowActions,
    });
    fireEvent.click(first);
    expect(first.closest(".srow-wrap")).toHaveClass("acts-open");
    fireEvent.pointerDown(second);
    fireEvent.click(second);
    expect(first).toHaveAttribute("aria-expanded", "false");
    expect(second).toHaveAttribute("aria-expanded", "true");
    expect(screen.getAllByRole("menu")).toHaveLength(1);
    // A tap in the menu keeps it, one beside it closes it.
    fireEvent.pointerDown(screen.getByRole("menu"));
    expect(second).toHaveAttribute("aria-expanded", "true");
    fireEvent.pointerDown(document.body);
    expect(screen.queryByRole("menu")).toBeNull();
    // Up and Down move, Escape closes and gives the focus back.
    fireEvent.click(second);
    const menu = screen.getByRole("menu");
    fireEvent.keyDown(menu, { key: "ArrowUp" });
    expect(screen.getByRole("menuitem", { name: en.archiveRow })).toHaveFocus();
    fireEvent.keyDown(menu, { key: "ArrowDown" });
    expect(screen.getByRole("menuitem", { name: en.settle })).toHaveFocus();
    fireEvent.keyDown(menu, { key: "Escape" });
    expect(screen.queryByRole("menu")).toBeNull();
    expect(second).toHaveFocus();
    // A scroll elsewhere (the timeline following a turn) or in the menu
    // keeps it; the list scrolling closes it.
    fireEvent.click(second);
    const pane = document.createElement("div");
    document.body.append(pane);
    fireEvent.scroll(pane);
    fireEvent.scroll(screen.getByRole("menu"));
    expect(screen.getByRole("menu")).toBeInTheDocument();
    pane.remove();
    fireEvent.scroll(screen.getByRole("navigation", { name: en.listLabel }));
    expect(screen.queryByRole("menu")).toBeNull();
  });

  it("offers no Mark done on a row that waits for the owner", () => {
    renderSidebar({
      sessions: [
        s({ id: "a", title: "Asks", status: "question" }),
        s({ id: "p", title: "Plans", status: "plan" }),
        s({ id: "o", title: "Quiet one" }),
      ],
      ...acts(),
    });
    for (const name of [/Asks/, /Plans/]) {
      fireEvent.click(
        within(wrapOf(name)).getByRole("button", { name: en.rowActions }),
      );
      expect(items()).toEqual([en.pin, en.rename, en.archiveRow]);
      fireEvent.keyDown(screen.getByRole("menu"), { key: "Escape" });
    }
    item(wrapOf(/Quiet one/), en.settle);
  });

  it("renames a row's session from its dialog", () => {
    const handlers = acts();
    renderSidebar({
      sessions: [s({ id: "o", title: "Old title" })],
      ...handlers,
    });
    const button = within(wrapOf(/Old title/)).getByRole("button", {
      name: en.rowActions,
    });
    const ask = () => {
      fireEvent.click(item(wrapOf(/Old title/), en.rename));
      return screen.getByRole("dialog", { name: en.renameTitle });
    };
    const field = () => screen.getByRole("textbox", { name: en.renameLabel });
    ask();
    expect(field()).toHaveValue("Old title");
    expect(field()).toHaveFocus();
    // Tab goes round the dialog.
    const save = screen.getByRole("button", { name: en.save });
    save.focus();
    fireEvent.keyDown(save, { key: "Tab" });
    expect(field()).toHaveFocus();
    fireEvent.keyDown(field(), { key: "Tab", shiftKey: true });
    expect(save).toHaveFocus();
    fireEvent.change(field(), { target: { value: "  New title " } });
    fireEvent.click(screen.getByRole("button", { name: en.save }));
    expect(handlers.onRename).toHaveBeenCalledWith("o", "New title");
    expect(screen.queryByRole("dialog")).toBeNull();
    expect(button).toHaveFocus();
    // Enter saves.
    ask();
    fireEvent.change(field(), { target: { value: "Typed" } });
    fireEvent.submit(field());
    expect(handlers.onRename).toHaveBeenLastCalledWith("o", "Typed");
    // Empty or unchanged sends nothing; Cancel and Escape keep it.
    handlers.onRename.mockClear();
    ask();
    fireEvent.change(field(), { target: { value: "   " } });
    fireEvent.click(screen.getByRole("button", { name: en.save }));
    ask();
    fireEvent.click(screen.getByRole("button", { name: en.save }));
    ask();
    fireEvent.change(field(), { target: { value: "Dropped" } });
    fireEvent.click(screen.getByRole("button", { name: en.cancel }));
    ask();
    fireEvent.change(field(), { target: { value: "Dropped" } });
    fireEvent.keyDown(field(), { key: "Escape" });
    expect(screen.queryByRole("dialog")).toBeNull();
    // A click on the title or padding focuses the dialog: keys still work.
    const dialog = ask();
    dialog.focus();
    fireEvent.keyDown(dialog, { key: "Tab", shiftKey: true });
    expect(screen.getByRole("button", { name: en.save })).toHaveFocus();
    fireEvent.keyDown(dialog, { key: "Escape" });
    expect(screen.queryByRole("dialog")).toBeNull();
    expect(handlers.onRename).not.toHaveBeenCalled();
  });

  it("closes the rename dialog on a click that began on its scrim", () => {
    const handlers = acts();
    renderSidebar({
      sessions: [s({ id: "o", title: "Old title" })],
      ...handlers,
    });
    const button = within(wrapOf(/Old title/)).getByRole("button", {
      name: en.rowActions,
    });
    fireEvent.click(item(wrapOf(/Old title/), en.rename));
    const dialog = screen.getByRole("dialog", { name: en.renameTitle });
    const scrim = dialog.parentElement as HTMLElement;
    const field = screen.getByRole("textbox", { name: en.renameLabel });
    // A press on the scrim keeps focus in the dialog, one on the field not
    // held back.
    expect(fireEvent.mouseDown(scrim)).toBe(false);
    expect(fireEvent.mouseDown(field)).toBe(true);
    // A selection dragged out of the field and released on the scrim.
    fireEvent.pointerDown(field);
    fireEvent.pointerUp(scrim);
    fireEvent.click(scrim);
    expect(screen.getByRole("dialog")).toBeTruthy();
    // A press on the scrim released over the dialog.
    fireEvent.pointerDown(scrim);
    fireEvent.pointerUp(field);
    fireEvent.click(scrim);
    expect(screen.getByRole("dialog")).toBeTruthy();
    // The click reset both: a click alone closes nothing.
    fireEvent.click(scrim);
    expect(screen.getByRole("dialog")).toBeTruthy();
    // A press alone closes nothing.
    fireEvent.pointerDown(scrim);
    expect(screen.getByRole("dialog")).toBeTruthy();
    fireEvent.pointerUp(scrim);
    fireEvent.click(scrim);
    expect(screen.queryByRole("dialog")).toBeNull();
    expect(button).toHaveFocus();
    expect(handlers.onRename).not.toHaveBeenCalled();
  });

  it("re-seeds an untouched rename field with the helper's title", () => {
    const handlers = acts();
    const pending = s({ id: "p", title: "the first line", titlePending: true });
    const { rerender, props } = renderSidebar({
      sessions: [pending],
      ...handlers,
    });
    const field = () => screen.getByRole("textbox", { name: en.renameLabel });
    const ask = () =>
      fireEvent.click(
        item(
          document.querySelector("[data-session='p']") as HTMLElement,
          en.rename,
        ),
      );
    const arrive = (title: string) =>
      rerender(
        <AccountContext.Provider value={{ name: "owner", signOut: vi.fn() }}>
          <Sidebar
            {...props}
            sessions={[{ ...pending, title, titlePending: false }]}
          />
        </AccountContext.Provider>,
      );
    ask();
    expect(field()).toHaveValue("the first line");
    arrive("Helper title");
    expect(field()).toHaveValue("Helper title");
    fireEvent.click(screen.getByRole("button", { name: en.save }));
    expect(handlers.onRename).not.toHaveBeenCalled();
    // A typed draft stays when the title changes, and is saved.
    ask();
    fireEvent.change(field(), { target: { value: "Mine" } });
    arrive("Other helper title");
    expect(field()).toHaveValue("Mine");
    fireEvent.click(screen.getByRole("button", { name: en.save }));
    expect(handlers.onRename).toHaveBeenCalledWith("p", "Mine");
  });

  it("drops the rename for a session gone meanwhile, also when it comes back", () => {
    const handlers = acts();
    const one = s({ id: "o", title: "Old title" });
    const { rerender, props } = renderSidebar({ sessions: [one], ...handlers });
    const list = (sessions: SessionSummary[]) =>
      rerender(
        <AccountContext.Provider value={{ name: "owner", signOut: vi.fn() }}>
          <Sidebar {...props} sessions={sessions} />
        </AccountContext.Provider>,
      );
    fireEvent.click(item(wrapOf(/Old title/), en.rename));
    expect(screen.getByRole("dialog", { name: en.renameTitle })).toBeTruthy();
    list([]);
    expect(screen.queryByRole("dialog")).toBeNull();
    list([one]);
    expect(screen.queryByRole("dialog")).toBeNull();
    expect(handlers.onRename).not.toHaveBeenCalled();
  });

  it("colours a project head's badge", () => {
    renderSidebar({
      grouping: "project",
      projects: [{ ...proj("pa", "alpha"), color: "teal" }, proj("pb", "beta")],
    });
    expect(head("alpha").querySelector(".mono-badge")).toHaveClass("bc-teal");
    // beta is on auto: a derived colour, not the grey default.
    const beta = head("beta").querySelector(".mono-badge") as HTMLElement;
    expect([...beta.classList].some((c) => c.startsWith("bc-"))).toBe(true);
    // A session row's project line carries the same colour.
    const row = screen.getByRole("button", { name: /Needs an answer/ });
    expect(row.querySelector(".mono-badge")).toBeNull();
    cleanup();
    renderSidebar({
      projects: [{ ...proj("pa", "alpha"), color: "teal" }, proj("pb", "beta")],
    });
    expect(
      screen
        .getByRole("button", { name: /Needs an answer/ })
        .querySelector(".mono-badge"),
    ).toHaveClass("bc-teal");
    // An unknown project's badge stays grey.
    const orphan = screen
      .getByRole("button", { name: /Orphan/ })
      .querySelector(".mono-badge") as HTMLElement;
    expect([...orphan.classList].some((c) => c.startsWith("bc-"))).toBe(false);
  });

  it("ends the list with Archived sessions, not in the rail", () => {
    const onOpenArchived = vi.fn();
    const { props, rerender } = renderSidebar({ onOpenArchived });
    const list = screen.getByRole("navigation", { name: en.listLabel });
    const entry = within(list).getByRole("button", { name: en.archived });
    expect(entry).toHaveClass("nav-row", "arch");
    expect(list.lastElementChild).toBe(entry);
    fireEvent.click(entry);
    expect(onOpenArchived).toHaveBeenCalledTimes(1);
    expect(props.onCloseDrawer).not.toHaveBeenCalled();
    // The drawer closes on it, like the other entries.
    rerender(
      <AccountContext.Provider value={{ name: "owner", signOut: vi.fn() }}>
        <Sidebar {...props} narrow drawerOpen />
      </AccountContext.Provider>,
    );
    fireEvent.click(screen.getByRole("button", { name: en.archived }));
    expect(onOpenArchived).toHaveBeenCalledTimes(2);
    expect(props.onCloseDrawer).toHaveBeenCalledTimes(1);
    // The rail has none.
    rerender(
      <AccountContext.Provider value={{ name: "owner", signOut: vi.fn() }}>
        <Sidebar {...props} rail />
      </AccountContext.Provider>,
    );
    expect(screen.queryByRole("button", { name: en.archived })).toBeNull();
    // Without the handler there is no entry.
    cleanup();
    renderSidebar();
    expect(screen.queryByRole("button", { name: en.archived })).toBeNull();
  });

  it("has Projects first in the account menu and in the rail, marking the page shown", () => {
    const shell = resources.en.shell;
    const onOpenProjects = vi.fn();
    const { props, rerender } = renderSidebar({ onOpenProjects });
    const wrap = (over: Partial<Parameters<typeof Sidebar>[0]>) => (
      <AccountContext.Provider value={{ name: "owner", signOut: vi.fn() }}>
        <Sidebar {...props} {...over} />
      </AccountContext.Provider>
    );
    expect(screen.queryByRole("button", { name: en.projects })).toBeNull();
    fireEvent.click(screen.getByRole("button", { name: "Account: owner" }));
    const items = screen.getAllByRole("menuitem");
    expect(items.map((i) => i.textContent)).toEqual([
      shell.projects,
      shell.settings,
      shell.signOut,
    ]);
    expect(items[0]).toHaveFocus();
    expect(items[0]).not.toHaveAttribute("aria-current");
    fireEvent.click(items[0]);
    expect(onOpenProjects).toHaveBeenCalledTimes(1);
    expect(screen.queryByRole("menu")).toBeNull();

    // The page shown is marked; the drawer closes on a pick.
    rerender(wrap({ projectsOpen: true, narrow: true, drawerOpen: true }));
    fireEvent.click(screen.getByRole("button", { name: "Account: owner" }));
    expect(
      screen.getByRole("menuitem", { name: shell.projects }),
    ).toHaveAttribute("aria-current", "page");
    expect(
      screen.getByRole("menuitem", { name: shell.settings }),
    ).not.toHaveAttribute("aria-current");
    fireEvent.click(screen.getByRole("menuitem", { name: shell.projects }));
    expect(onOpenProjects).toHaveBeenCalledTimes(2);
    expect(props.onCloseDrawer).toHaveBeenCalledTimes(1);
    rerender(wrap({ settingsOpen: true }));
    fireEvent.click(screen.getByRole("button", { name: "Account: owner" }));
    expect(
      screen.getByRole("menuitem", { name: shell.settings }),
    ).toHaveAttribute("aria-current", "page");

    // The rail: an icon button, marked while the page shows.
    rerender(wrap({ rail: true, projectsOpen: true }));
    const icon = screen.getByRole("button", { name: en.projects });
    expect(icon).toHaveClass("icon-btn");
    expect(icon).toHaveAttribute("aria-current", "page");
    fireEvent.click(icon);
    expect(onOpenProjects).toHaveBeenCalledTimes(3);
    // Settings shows: the rail's avatar, which opens it, is marked.
    rerender(wrap({ rail: true, settingsOpen: true }));
    expect(
      screen.getByRole("button", { name: en.projects }),
    ).not.toHaveAttribute("aria-current");
    expect(
      screen.getByRole("button", { name: "Account: owner" }),
    ).toHaveAttribute("aria-current", "page");
  });

  it("has a Log item in the account menu, with a dot for unseen warnings", () => {
    const shell = resources.en.shell;
    const onOpenLogs = vi.fn();
    const { props, rerender, container } = renderSidebar({ onOpenLogs });
    // No row in the list or the foot: only the menu has it.
    expect(screen.queryByRole("button", { name: en.log })).toBeNull();
    const account = screen.getByRole("button", { name: "Account: owner" });
    expect(container.querySelector(".log-dot")).toBeNull();
    expect(account).not.toHaveAttribute("aria-describedby");
    fireEvent.click(account);
    const items = screen.getAllByRole("menuitem");
    // Between Settings and Log out.
    expect(items.map((i) => i.textContent)).toEqual([
      shell.settings,
      shell.log,
      shell.signOut,
    ]);
    expect(items[1]).not.toHaveAttribute("aria-current");
    expect(screen.queryByRole("img", { name: shell.logUnseen })).toBeNull();
    // Arrow keys reach it.
    expect(items[0]).toHaveFocus();
    fireEvent.keyDown(items[0], { key: "ArrowDown" });
    expect(items[1]).toHaveFocus();
    fireEvent.keyDown(items[1], { key: "ArrowDown" });
    expect(items[2]).toHaveFocus();
    fireEvent.keyDown(items[2], { key: "ArrowUp" });
    expect(items[1]).toHaveFocus();
    fireEvent.click(items[1]);
    expect(onOpenLogs).toHaveBeenCalledTimes(1);
    expect(screen.queryByRole("menu")).toBeNull();

    const wrap = (p: object) => (
      <AccountContext.Provider value={{ name: "owner", signOut: vi.fn() }}>
        <Sidebar {...props} {...p} />
      </AccountContext.Provider>
    );
    // Unseen: a dot on the avatar with the menu closed, and on the item; the
    // account keeps its name, the unseen state is its description. The log
    // page open: the item is the current page.
    rerender(wrap({ logsOpen: true, logUnseen: true }));
    const dotted = screen.getByRole("button", { name: "Account: owner" });
    expect(dotted).toHaveAccessibleDescription(shell.logUnseen);
    expect(dotted.querySelector(".avatar .log-dot")).not.toBeNull();
    fireEvent.click(dotted);
    const item = screen.getByRole("menuitem", {
      name: new RegExp(`^${shell.log}(?! out)`),
    });
    expect(item).toHaveAttribute("aria-current", "page");
    expect(
      within(item).getByRole("img", { name: shell.logUnseen }),
    ).toBeInTheDocument();
    fireEvent.click(item);

    // The drawer closes on it.
    rerender(wrap({ narrow: true, drawerOpen: true }));
    const plain = screen.getByRole("button", { name: "Account: owner" });
    expect(plain).not.toHaveAttribute("aria-describedby");
    fireEvent.click(plain);
    fireEvent.click(screen.getByRole("menuitem", { name: shell.log }));
    expect(onOpenLogs).toHaveBeenCalledTimes(3);
    expect(props.onCloseDrawer).toHaveBeenCalledTimes(1);

    // The rail: an icon button with the dot.
    rerender(wrap({ rail: true, logUnseen: true }));
    const icon = screen.getByRole("button", { name: en.log });
    expect(icon).toHaveClass("icon-btn");
    expect(
      within(icon).getByRole("img", { name: en.logUnseen }),
    ).toBeInTheDocument();
    fireEvent.click(icon);
    expect(onOpenLogs).toHaveBeenCalledTimes(4);

    // Without the handler there is none, and no dot on the avatar.
    cleanup();
    const { container: bare } = renderSidebar({ logUnseen: true });
    expect(screen.queryByRole("button", { name: en.log })).toBeNull();
    expect(bare.querySelector(".log-dot")).toBeNull();
    fireEvent.click(screen.getByRole("button", { name: "Account: owner" }));
    expect(screen.getAllByRole("menuitem").map((i) => i.textContent)).toEqual([
      resources.en.shell.settings,
      resources.en.shell.signOut,
    ]);
  });

  it("has no row actions without handlers or in the rail", () => {
    const { container } = renderSidebar();
    expect(container.querySelector(".row-menu")).toBeNull();
    cleanup();
    const view = renderSidebar({ ...acts(), rail: true });
    expect(view.container.querySelector(".row-menu")).toBeNull();
    expect(screen.queryByRole("button", { name: en.pin })).toBeNull();
  });

  it("never cuts the pinned sessions", () => {
    const pinned = Array.from({ length: 8 }, (_, i) =>
      s({
        id: `p${i}`,
        title: `Kept ${i}`,
        pinned: true,
        lastActivityAt: ago(10 + i),
      }),
    );
    for (const grouping of ["status", "project"] as const) {
      renderSidebar({ sessions: pinned, grouping });
      const section = screen.getByRole("region", { name: en.sectionPinned });
      expect(section.querySelectorAll(".srow")).toHaveLength(8);
      expect(section.querySelector(".sb-more")).toBeNull();
      cleanup();
    }
  });

  it("shows a settled session's quiet child in the rail only while selected", () => {
    const list = [
      s({ id: "open", title: "Open one" }),
      s({ id: "lead", title: "Lead", settled: true }),
      s({ id: "kid", title: "Kid", status: "done", parentId: "lead" }),
    ];
    const titles = () =>
      [...document.querySelectorAll(".rail-sess")].map((b) =>
        b.getAttribute("aria-label"),
      );
    renderSidebar({ sessions: list, rail: true, selectedId: "kid" });
    expect(titles()).toEqual(["alpha: Open one", "alpha: Kid"]);
    cleanup();
    renderSidebar({ sessions: list, rail: true, selectedId: "open" });
    expect(titles()).toEqual(["alpha: Open one"]);
  });

  it("shows the selected session in the rail when it is set aside, last", () => {
    const list = [
      s({ id: "open", title: "Open one" }),
      s({ id: "aside", title: "Aside one", settled: true }),
      s({ id: "other", title: "Other aside", settled: true }),
    ];
    renderSidebar({ sessions: list, rail: true, selectedId: "aside" });
    const rail = screen.getByRole("navigation", { name: en.railLabel });
    const titles = [...rail.querySelectorAll(".rail-sess")].map((b) =>
      b.getAttribute("aria-label"),
    );
    expect(titles).toEqual(["alpha: Open one", "alpha: Aside one"]);
    expect(
      rail.querySelector('.rail-sess[aria-current="true"]'),
    ).toHaveAttribute("aria-label", "alpha: Aside one");
    cleanup();
    renderSidebar({ sessions: list, rail: true, selectedId: "open" });
    expect(
      screen
        .getByRole("navigation", { name: en.railLabel })
        .querySelectorAll(".rail-sess"),
    ).toHaveLength(1);
  });

  // Live keeps the sessions and the toast as the app does: an action takes
  // the row out (archive) and leaves a notice, with or without an Undo.
  // checked: an archive leaves only after a later check answers, as the
  // app's does.
  function Live({
    withUndo,
    drawer = false,
    checked = false,
  }: {
    withUndo: boolean;
    drawer?: boolean;
    checked?: boolean;
  }) {
    const [list, setList] = useState(sessions);
    const [notice, setNotice] = useState<Notice | null>(null);
    const leave = (id: string) => {
      setList((l) => l.filter((x) => x.id !== id));
      setNotice(
        withUndo
          ? {
              title: "Archived",
              body: "Tidy seen",
              icon: "archive",
              undo: () => setNotice(null),
            }
          : {
              title: "That did not work",
              body: "The sandbox is not running.",
              icon: "alert",
              error: true,
            },
      );
    };
    return (
      <AccountContext.Provider value={{ name: "owner", signOut: vi.fn() }}>
        <Sidebar
          sessions={list}
          projects={projects}
          onSelect={vi.fn()}
          loaded
          error={null}
          onPin={(id) => leave(id)}
          onSettle={(id) => leave(id)}
          onRename={vi.fn()}
          onArchive={(id) =>
            checked ? void Promise.resolve().then(() => leave(id)) : leave(id)
          }
          narrow={drawer}
          drawerOpen={drawer}
        />
        <Notifications
          channel={{
            id: "session-actions",
            notice,
            onDismiss: () => setNotice(null),
          }}
        />
      </AccountContext.Provider>
    );
  }

  it("focuses the row's Undo, not another notice's action, after a keyboard archive", async () => {
    // A sandbox notice with an action is up first, above the row's.
    act(() =>
      show("sandbox", {
        title: "Sandbox stopped",
        body: "",
        icon: "box",
        actions: [{ label: "Start", run: vi.fn() }],
      }),
    );
    render(<Live withUndo checked />);
    const archive = item(
      screen.getByRole("button", { name: /Tidy seen/ })
        .parentElement as HTMLElement,
      en.archiveRow,
    );
    archive.focus();
    fireEvent.keyDown(archive, { key: "Enter" });
    fireEvent.click(archive);
    // The check answers later: the row goes, its notice comes.
    await act(async () => {});
    expect(screen.queryByRole("button", { name: /Tidy seen/ })).toBeNull();
    expect(screen.getByRole("button", { name: enNotify.undo })).toHaveFocus();
    expect(screen.getByRole("button", { name: "Start" })).not.toHaveFocus();
  });

  it("moves focus to the toast's Undo after a row's action, else to the nearest row", () => {
    render(<Live withUndo />);
    const wrapOf = (name: RegExp) =>
      screen.getByRole("button", { name }).parentElement as HTMLElement;
    fireEvent.click(item(wrapOf(/Tidy seen/), en.archiveRow));
    expect(screen.queryByRole("button", { name: /Tidy seen/ })).toBeNull();
    expect(screen.getByRole("button", { name: enNotify.undo })).toHaveFocus();
    cleanup();

    // No Undo: the row button now where the row was.
    render(<Live withUndo={false} />);
    const list = screen.getByRole("navigation", { name: en.listLabel });
    const before = [...list.querySelectorAll<HTMLElement>(".srow")];
    const at = before.findIndex((b) => b.textContent?.includes("Tidy seen"));
    fireEvent.click(item(before[at].parentElement as HTMLElement, en.pin));
    const after = [...list.querySelectorAll<HTMLElement>(".srow")];
    expect(document.activeElement).not.toBe(document.body);
    expect(after[Math.min(at, after.length - 1)]).toHaveFocus();
  });

  it("keeps focus in the open drawer after a row's action, and off the body when the toast leaves", () => {
    // The drawer is a modal: the toast's Undo is outside it.
    render(<Live withUndo drawer />);
    const list = screen.getByRole("navigation", { name: en.listLabel });
    const wrap = [...list.querySelectorAll<HTMLElement>(".srow-wrap")].find(
      (w) => w.textContent?.includes("Tidy seen"),
    ) as HTMLElement;
    fireEvent.click(item(wrap, en.archiveRow));
    expect(
      screen.getByRole("button", { name: enNotify.undo }),
    ).not.toHaveFocus();
    expect(document.activeElement).toHaveClass("srow");
    cleanup();

    // Focus on the toast's button goes to a row, not the body, as it leaves.
    render(<Live withUndo />);
    const close = () => screen.getByRole("button", { name: enNotify.dismiss });
    const act = () => {
      const row = screen
        .getByRole("navigation", { name: en.listLabel })
        .querySelector<HTMLElement>(".srow-wrap") as HTMLElement;
      fireEvent.click(item(row, en.pin));
    };
    act();
    close().focus();
    fireEvent.click(close());
    expect(screen.queryByRole("status")).toBeNull();
    expect(document.activeElement).toHaveClass("srow");
    act();
    fireEvent.click(screen.getByRole("button", { name: enNotify.undo }));
    expect(screen.queryByRole("status")).toBeNull();
    expect(document.activeElement).toHaveClass("srow");
  });

  // jsdom has no Web Animations API: with it stubbed, a folded section's
  // rows stay mounted, inert, until their roll-up finishes.
  describe("while a section rolls up", () => {
    let finish: (() => void)[] = [];
    beforeEach(() => {
      finish = [];
      Object.defineProperty(Element.prototype, "animate", {
        value: () => {
          const finished = new Promise<void>((res) => finish.push(res));
          return { finished, cancel: () => {} } as unknown as Animation;
        },
        configurable: true,
        writable: true,
      });
    });
    afterEach(() => {
      delete (Element.prototype as { animate?: unknown }).animate;
    });
    const foldSeen = () => {
      fireEvent.click(screen.getByRole("button", { name: /^Seen/ }));
      const rows = screen
        .getByRole("button", { name: /Orphan/ })
        .closest(".roll");
      expect(rows).toHaveAttribute("inert");
      return rows as HTMLElement;
    };

    it("keeps the drawer's Tab off the inert rows", async () => {
      // No account at the foot: the folded Seen section ends the drawer.
      render(
        <Sidebar
          sessions={sessions}
          projects={projects}
          onSelect={vi.fn()}
          loaded
          error={null}
          onGrouping={vi.fn()}
          narrow
          rail
          drawerOpen
        />,
      );
      const first = screen.getByRole("radio", { name: en.groupByStatus });
      expect(first).toHaveFocus();
      foldSeen();
      const last = screen.getByRole("button", { name: /^Seen/ });
      fireEvent.keyDown(last, { key: "Tab" });
      expect(first).toHaveFocus();
      fireEvent.keyDown(first, { key: "Tab", shiftKey: true });
      expect(last).toHaveFocus();
      // Rolled up: the rows are gone.
      await act(async () => finish.forEach((f) => f()));
      expect(screen.queryByRole("button", { name: /Orphan/ })).toBeNull();
    });

    it("refocuses a row outside the inert rows after a row's action", async () => {
      render(<Live withUndo={false} checked />);
      // The last row before Seen: its successors are Seen's rows.
      fireEvent.click(
        item(
          screen.getByRole("button", { name: /Done unseen/ })
            .parentElement as HTMLElement,
          en.archiveRow,
        ),
      );
      const rows = foldSeen();
      // The check answers while Seen still rolls up.
      await act(async () => {});
      expect(screen.queryByRole("button", { name: /Done unseen/ })).toBeNull();
      expect(rows).toBeInTheDocument();
      expect(screen.getByRole("button", { name: /Beta work/ })).toHaveFocus();
    });
  });

  it("leaves keys from the search palette to the palette", () => {
    const { props } = renderSidebar({ narrow: true, drawerOpen: true });
    fireEvent.click(screen.getByRole("button", { name: en.search }));
    const box = screen.getByPlaceholderText(en.searchPlaceholder);
    fireEvent.keyDown(box, { key: "Tab" });
    fireEvent.keyDown(box, { key: "Escape" });
    expect(props.onCloseDrawer).not.toHaveBeenCalled();
    expect(screen.queryByPlaceholderText(en.searchPlaceholder)).toBeNull();
  });
});

describe("Sidebar recap card", () => {
  const withRecap = sessions.map((x) =>
    x.id === "seen"
      ? {
          ...x,
          recap: "Tidied the seen list.",
          recapAt: "2026-11-27T12:00:00Z",
        }
      : x,
  );
  const hover = (matches: boolean) =>
    vi.stubGlobal("matchMedia", (query: string) => ({
      matches: matches && query === "(hover: hover)",
      addEventListener: () => {},
      removeEventListener: () => {},
    }));
  const card = () => document.querySelector<HTMLElement>(".recap-card");
  const rest = () => act(() => vi.advanceTimersByTime(RECAP_CARD_DELAY));
  // focus: a focus the keyboard moved (visible) or one the browser gave
  // back; jsdom has no :focus-visible of its own.
  const focus = (el: HTMLElement, visible: boolean) => {
    vi.spyOn(el, "matches").mockImplementation(
      (q) => visible && q === ":focus-visible",
    );
    fireEvent.focus(el);
  };

  beforeEach(() => {
    vi.useFakeTimers();
    vi.setSystemTime(NOW);
    hover(true);
  });
  afterEach(() => {
    vi.useRealTimers();
    vi.unstubAllGlobals();
    window.localStorage.clear();
  });

  it("shows a row's recap at rest, only for a row with one, until the pointer leaves", () => {
    renderSidebar({ sessions: withRecap });
    const seen = screen.getByRole("button", { name: /Tidy seen/ });
    fireEvent.mouseEnter(seen);
    rest();
    expect(card()).toHaveTextContent("Tidy seen");
    expect(card()).toHaveTextContent("Tidied the seen list.");
    expect(card()).toHaveTextContent("Updated 27.11.2026, 13:00");
    expect(seen).toHaveAttribute("aria-describedby", card()!.id);
    fireEvent.mouseLeave(seen);
    expect(card()).toBeNull();
    expect(seen).not.toHaveAttribute("aria-describedby");

    // A focus the browser gives back (window switch, a click) arms nothing.
    focus(seen, false);
    rest();
    expect(card()).toBeNull();
    fireEvent.blur(seen);
    // A keyboard focus arms it.
    focus(seen, true);
    rest();
    expect(card()).not.toBeNull();
    fireEvent.blur(seen);
    expect(card()).toBeNull();

    const other = screen.getByRole("button", { name: /Beta work/ });
    fireEvent.mouseEnter(other);
    rest();
    expect(card()).toBeNull();
    fireEvent.mouseLeave(other);
  });

  it("hides the card when a session is selected", () => {
    const { props } = renderSidebar({ sessions: withRecap });
    const seen = screen.getByRole("button", { name: /Tidy seen/ });
    fireEvent.mouseEnter(seen);
    rest();
    expect(card()).not.toBeNull();
    fireEvent.click(seen);
    expect(props.onSelect).toHaveBeenCalledWith("seen");
    expect(card()).toBeNull();
  });

  it("shows the card on a rail tile in place of its title", () => {
    renderSidebar({ sessions: withRecap, rail: true });
    const rail = screen.getByRole("navigation", { name: en.railLabel });
    const tile = within(rail).getByRole("button", { name: "alpha: Tidy seen" });
    expect(tile).not.toHaveAttribute("title");
    fireEvent.mouseEnter(tile);
    rest();
    expect(card()!.querySelector(".rc-title")).toHaveTextContent(
      "alpha: Tidy seen",
    );
    expect(card()).toHaveTextContent("Tidied the seen list.");
    expect(tile).toHaveAttribute("aria-describedby", card()!.id);
    fireEvent.mouseLeave(tile);
    expect(card()).toBeNull();

    // Without a recap: the project and title only.
    const beta = within(rail).getByRole("button", { name: /Beta work/ });
    focus(beta, false);
    rest();
    expect(card()).toBeNull();
    fireEvent.blur(beta);
    focus(beta, true);
    rest();
    expect(card()).toHaveTextContent(/^beta: Beta work$/);
    fireEvent.blur(beta);
    expect(card()).toBeNull();
  });

  it("shows nothing without hover or in the narrow drawer", () => {
    hover(false);
    const { unmount } = renderSidebar({ sessions: withRecap });
    fireEvent.mouseEnter(screen.getByRole("button", { name: /Tidy seen/ }));
    rest();
    expect(card()).toBeNull();
    unmount();

    hover(true);
    renderSidebar({ sessions: withRecap, narrow: true, drawerOpen: true });
    fireEvent.mouseEnter(screen.getByRole("button", { name: /Tidy seen/ }));
    rest();
    expect(card()).toBeNull();
  });
});
