import { act, fireEvent, render, screen, within } from "@testing-library/react";
import { useState } from "react";

import * as api from "../api";
import type { CourseUnit, Project, SessionSummary } from "../api/types.gen";
import { schedule } from "../test/schedules";
import { resources } from "../i18n/resources";
import { AccountContext } from "../shell/AuthGate";
import { RECAP_CARD_DELAY } from "./RecapCard";
import { Sidebar } from "./Sidebar";
import { Notifications, resetNotices, type Notice } from "../notify";

vi.mock("../api", { spy: true });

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
  mcpServerIds: [],
});

const s = (over: Partial<SessionSummary>): SessionSummary => ({
  id: "s",
  projectId: "pa",
  title: "t",
  titlePending: false,
  provider: "claude",
  model: "m",
  mode: "auto",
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
  const wrap = (p: Partial<Parameters<typeof Sidebar>[0]> = {}) => (
    <AccountContext.Provider value={{ name: "owner", signOut: vi.fn() }}>
      <Sidebar {...props} {...p} />
    </AccountContext.Provider>
  );
  const view = render(wrap());
  return {
    ...view,
    props,
    update: (p: Partial<Parameters<typeof Sidebar>[0]>) =>
      view.rerender(wrap(p)),
  };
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

const acts = () => ({
  onPin: vi.fn(),
  onSettle: vi.fn(),
  onRename: vi.fn(),
  onArchive: vi.fn(),
});
const wrapOf = (name: RegExp) =>
  screen.getByRole("button", { name }).parentElement as HTMLElement;

// openWorking: the owner opened the Working section before (it starts
// folded), for tests about what its rows say.
const openWorking = () =>
  window.localStorage.setItem(
    "flow.sidebar.folds",
    JSON.stringify({ working: false }),
  );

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
    expect(
      within(idle).getByRole("button", { name: /Tidy seen/ }),
    ).toHaveTextContent("2h");
    expect(
      within(sec(en.sectionNeeds)).getByRole("button", {
        name: /Needs an answer/,
      }),
    ).toHaveTextContent(en.statusQuestion);
  });

  it("switches the grouping with clicks and arrow keys", () => {
    const { props, update } = renderSidebar();
    const group = screen.getByRole("radiogroup", { name: en.groupLabel });
    const byStatus = within(group).getByRole("radio", {
      name: en.groupByStatus,
    });
    const byProject = within(group).getByRole("radio", {
      name: en.groupByProject,
    });
    fireEvent.click(byProject);
    expect(props.onGrouping).toHaveBeenLastCalledWith("project");
    fireEvent.keyDown(byStatus, { key: "ArrowRight" });
    expect(byProject).toHaveFocus();

    update({ grouping: "project" });
    const heads = screen
      .getAllByRole("heading", { level: 2 })
      .map((h) => h.querySelector(".nm")?.textContent ?? h.textContent);
    expect(heads).toEqual(["alpha", "beta", en.otherProjects]);
  });

  it("lists only projects with open sessions by project, each a new session there", () => {
    const { props } = renderSidebar({
      sessions: [{ ...sessions[4], status: "idle" }],
      grouping: "project",
      projects: [proj("pa", "alpha"), proj("pb", "beta"), proj("pc", "gamma")],
    });
    fireEvent.click(
      within(head("beta")).getByRole("button", {
        name: "New session in beta",
      }),
    );
    expect(props.onNewSession).toHaveBeenLastCalledWith("pb");
    expect(screen.queryByText("alpha")).toBeNull();
    expect(screen.queryByText("gamma")).toBeNull();
  });

  it("says so by project when no project has a session", () => {
    renderSidebar({
      sessions: [],
      grouping: "project",
      projects: [proj("pa", "alpha")],
    });
    expect(screen.getByText(en.empty)).toBeInTheDocument();
    expect(screen.queryByText("alpha")).toBeNull();
  });

  it("opens the project launcher from New session, a pick starts there", () => {
    const { props } = renderSidebar({ selectedId: "b1" });
    const btn = screen.getByRole("button", { name: en.newSession });
    fireEvent.click(btn);
    expect(props.onNewSession).not.toHaveBeenCalled();
    const launcher = screen.getByRole("dialog", { name: en.launcherLabel });
    const input = within(launcher).getByRole("combobox");
    expect(input).toHaveFocus();
    // The selected session's project is active.
    const active = input.getAttribute("aria-activedescendant") as string;
    expect(document.getElementById(active)).toHaveTextContent("beta");
    fireEvent.keyDown(input, { key: "Escape" });
    expect(screen.queryByRole("dialog", { name: en.launcherLabel })).toBeNull();
    expect(btn).toHaveFocus();

    fireEvent.click(btn);
    fireEvent.click(screen.getAllByRole("option", { name: /alpha/ })[0]);
    expect(props.onNewSession).toHaveBeenCalledWith("pa");
    expect(screen.queryByRole("dialog", { name: en.launcherLabel })).toBeNull();
  });

  it("makes a scratch project from the launcher", () => {
    const onNewScratch = vi.fn(async () => {});
    const { props } = renderSidebar({ onNewScratch });
    fireEvent.click(screen.getByRole("button", { name: en.newSession }));
    fireEvent.click(screen.getByText(en.launcherScratch));
    expect(onNewScratch).toHaveBeenCalledTimes(1);
    expect(props.onNewSession).not.toHaveBeenCalled();
  });

  it("collapses to the rail: sessions with status dots, the account", () => {
    const { props, update } = renderSidebar();
    fireEvent.click(screen.getByRole("button", { name: en.collapse }));
    expect(props.onRail).toHaveBeenCalledWith(true);

    update({ rail: true, selectedId: "ask" });
    const rail = screen.getByRole("navigation", { name: en.railLabel });
    const items = within(rail).getAllByRole("button");
    expect(items[0]).toHaveAttribute(
      "aria-label",
      "alpha: Needs an answer (Question)",
    );
    expect(items[0]).toHaveAttribute("aria-current", "true");
    // Working comes last, as in the list.
    fireEvent.click(items[items.length - 1]);
    expect(props.onSelect).toHaveBeenCalledWith("b1");
    fireEvent.click(screen.getByRole("button", { name: "Account: owner" }));
    expect(props.onOpenSettings).toHaveBeenCalled();
    fireEvent.click(screen.getByRole("button", { name: en.expand }));
    expect(props.onRail).toHaveBeenLastCalledWith(false);
  });

  it("hands the Settings alerts to the avatar, in the sidebar and the rail", () => {
    const settingsAlerts = ["Sandbox outdated", "2 new unapproved hosts"];
    const { update } = renderSidebar({ settingsAlerts });
    const avatar = () => screen.getByRole("button", { name: "Account: owner" });
    expect(avatar()).toHaveAccessibleDescription(
      "Sandbox outdated, 2 new unapproved hosts",
    );
    update({ rail: true });
    expect(avatar()).toHaveAccessibleDescription(
      "Sandbox outdated, 2 new unapproved hosts",
    );
    expect(avatar().querySelector(".log-dot")).not.toBeNull();
  });

  it("is a modal drawer on narrow screens: focus kept inside, choices close it", () => {
    const { props } = renderSidebar({
      narrow: true,
      rail: true,
      drawerOpen: true,
    });
    const dialog = screen.getByRole("dialog", { name: en.label });
    expect(dialog).toHaveAttribute("aria-modal", "true");
    const first = screen.getByRole("radio", { name: en.groupByStatus });
    expect(first).toHaveFocus();
    const account = screen.getByRole("button", { name: "Account: owner" });
    account.focus();
    fireEvent.keyDown(account, { key: "Tab" });
    expect(first).toHaveFocus();

    fireEvent.keyDown(first, { key: "Escape" });
    expect(props.onCloseDrawer).toHaveBeenCalledTimes(1);
    fireEvent.click(screen.getByRole("button", { name: /Needs an answer/ }));
    expect(props.onSelect).toHaveBeenCalledWith("ask");
    expect(props.onCloseDrawer).toHaveBeenCalledTimes(2);
  });

  it("keeps the focus in the drawer when the section that held it goes", () => {
    const { props, update } = renderSidebar({
      narrow: true,
      drawerOpen: true,
    });
    screen.getByRole("button", { name: /^Working/ }).focus();
    update({ sessions: sessions.filter((x) => x.id !== "b1") });
    expect(screen.queryByRole("button", { name: /^Working/ })).toBeNull();
    const held = document.activeElement as HTMLElement;
    expect(screen.getByRole("dialog", { name: en.label })).toContainElement(
      held,
    );
    fireEvent.keyDown(held, { key: "Escape" });
    expect(props.onCloseDrawer).toHaveBeenCalledTimes(1);
  });

  it("opens the search from its button and from Cmd+K", () => {
    renderSidebar();
    fireEvent.click(screen.getByRole("button", { name: en.search }));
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

  it("lists pinned sessions first", () => {
    renderSidebar({
      sessions: [
        ...sessions,
        s({ id: "pin", title: "Pinned one", status: "done", pinned: true }),
      ],
    });
    const pinned = screen.getByRole("region", { name: en.sectionPinned });
    expect(
      within(pinned).getByRole("button", { name: /Pinned one/ }),
    ).toBeInTheDocument();
    expect(screen.getAllByRole("button", { name: /Pinned one/ })).toHaveLength(
      1,
    );
  });

  it("stands a pinned session that waits in Needs you with its pin, then back in Pinned", () => {
    const pin = (over: Partial<SessionSummary>) => [
      s({ id: "pin", title: "Pinned one", pinned: true, ...over }),
    ];
    const { update } = renderSidebar({ sessions: pin({ status: "question" }) });
    expect(screen.queryByRole("region", { name: en.sectionPinned })).toBeNull();
    const needs = screen.getByRole("region", { name: en.sectionNeeds });
    expect(within(needs).getByText(/Pinned one/)).toBeInTheDocument();
    expect(
      within(needs).getByRole("img", { name: en.sectionPinned }),
    ).toBeInTheDocument();
    update({ sessions: pin({ status: "working" }) });
    expect(screen.queryByRole("region", { name: en.sectionNeeds })).toBeNull();
    const pinned = screen.getByRole("region", { name: en.sectionPinned });
    expect(within(pinned).getByText(/Pinned one/)).toBeInTheDocument();
    expect(
      within(pinned).queryByRole("img", { name: en.sectionPinned }),
    ).toBeNull();
  });

  it("says in Needs you how long a row waits, and does not fold it", () => {
    // Folded in an older version: it shows all the same.
    window.localStorage.setItem(
      "flow.sidebar.folds",
      JSON.stringify({ "section:needs": true }),
    );
    const { update } = renderSidebar({
      sessions: [
        s({
          id: "ask",
          title: "Ask",
          status: "question",
          waitingFor: "Keep it?",
          lastActivityAt: ago(4),
        }),
      ],
    });
    const needs = screen.getByRole("region", { name: en.sectionNeeds });
    expect(within(needs).queryByRole("button", { name: /^Needs/ })).toBeNull();
    const row = needs.querySelector('[data-session="ask"] > .srow')!;
    expect(row.querySelector(".s-since time")).toHaveTextContent(/^4m$/);
    // The word stays for a screen reader.
    expect(row.querySelector(".s-since .sr")).toHaveTextContent(
      en.statusQuestion,
    );
    expect(row.querySelector(".s-lead")).toHaveTextContent(/^Keep it\?$/);
    // By project no heading says that it waits: the word does.
    update({
      grouping: "project",
      sessions: [s({ id: "ask", title: "Ask", status: "question" })],
    });
    expect(document.querySelector(".s-since")).toBeNull();
    expect(
      document.querySelector('[data-session="ask"] .s-stat'),
    ).toHaveTextContent(en.statusQuestion);
  });

  it("leaves out sections without rows", () => {
    renderSidebar({ sessions: [s({ id: "one", title: "One" })] });
    expect(
      screen.getAllByRole("region").map((r) => r.getAttribute("aria-label")),
    ).toEqual([en.sectionIdle]);
  });

  it("folds a status section", () => {
    renderSidebar();
    const fold = screen.getByRole("button", { name: /^Seen/ });
    fireEvent.click(fold);
    expect(fold).toHaveAttribute("aria-expanded", "false");
    expect(screen.queryByRole("button", { name: /Tidy seen/ })).toBeNull();
    expect(
      screen.getByRole("button", { name: /Done unseen/ }),
    ).toBeInTheDocument();
  });

  it("folds Working, last of the sections, until the owner opens it, and keeps the choice", () => {
    // An old fold of the section by its former key opens nothing.
    window.localStorage.setItem(
      "flow.sidebar.folds",
      JSON.stringify({ "section:working": false }),
    );
    const { unmount } = renderSidebar();
    const names = screen
      .getAllByRole("region")
      .map((r) => r.getAttribute("aria-label"));
    expect(names).toEqual([
      en.sectionNeeds,
      en.sectionDone,
      en.sectionIdle,
      en.sectionWorking,
    ]);
    const fold = screen.getByRole("button", { name: /^Working/ });
    expect(fold).toHaveAttribute("aria-expanded", "false");
    expect(fold).not.toHaveAttribute("aria-disabled");
    expect(fold).toHaveTextContent("1");
    expect(screen.queryByRole("button", { name: /Beta work/ })).toBeNull();
    fireEvent.click(fold);
    expect(fold).toHaveAttribute("aria-expanded", "true");
    expect(
      screen.getByRole("button", { name: /Beta work/ }),
    ).toBeInTheDocument();
    unmount();

    // A reload: still open.
    renderSidebar();
    expect(screen.getByRole("button", { name: /^Working/ })).toHaveAttribute(
      "aria-expanded",
      "true",
    );
  });

  it("lists working rows in their project by project, no fold of their own", () => {
    const list = [
      ...sessions,
      s({ id: "w2", title: "Alpha work", status: "working" }),
    ];
    const { unmount } = renderSidebar({ sessions: list, grouping: "project" });
    const beta = screen.getByRole("region", { name: "beta" });
    expect(
      within(beta).getByRole("button", { name: /Beta work/ }),
    ).toBeInTheDocument();
    expect(
      within(screen.getByRole("region", { name: "alpha" })).getByRole(
        "button",
        { name: /Alpha work/ },
      ),
    ).toBeInTheDocument();
    expect(screen.queryByRole("button", { name: /working$/ })).toBeNull();
    expect(
      screen.queryByRole("region", { name: en.sectionWorking }),
    ).toBeNull();
    unmount();
    // By status Working stays folded.
    renderSidebar({ sessions: list });
    expect(screen.getByRole("button", { name: /^Working/ })).toHaveAttribute(
      "aria-expanded",
      "false",
    );
  });

  it("keeps the selected row in place while its turn runs", () => {
    const { update } = renderSidebar({ selectedId: "seen" });
    const seenRow = () =>
      within(screen.getByRole("region", { name: en.sectionIdle })).queryByRole(
        "button",
        { name: /Tidy seen/ },
      );
    expect(seenRow()).not.toBeNull();

    // The owner sends: it works and is the latest, still under Seen.
    const sent = sessions.map((x) =>
      x.id === "seen"
        ? { ...x, status: "working" as const, lastActivityAt: ago(0) }
        : x,
    );
    update({ sessions: sent });
    expect(seenRow()).toHaveTextContent(en.statusWorking);

    // A page shows (nothing selected): it still holds.
    update({ sessions: sent, selectedId: undefined });
    expect(seenRow()).toHaveTextContent(en.statusWorking);

    // It asks: it stands in Needs you, in Working once answered.
    const asks = sent.map((x) =>
      x.id === "seen" ? { ...x, status: "approval" as const } : x,
    );
    update({ sessions: asks, selectedId: "seen" });
    expect(seenRow()).toBeNull();
    expect(
      within(screen.getByRole("region", { name: en.sectionNeeds })).getByRole(
        "button",
        { name: /Tidy seen/ },
      ),
    ).toBeInTheDocument();
    update({ sessions: sent, selectedId: "seen" });
    const working = () =>
      within(
        screen.getByRole("region", { name: en.sectionWorking }),
      ).queryByRole("button", { name: /Tidy seen/ });
    expect(working()).toHaveAttribute("aria-current", "true");

    // Picking another leaves its count alone.
    update({ sessions: sent, selectedId: "ask" });
    expect(working()).toBeNull();
    expect(
      within(screen.getByRole("region", { name: en.sectionWorking })).getByRole(
        "button",
        { name: /^Working/ },
      ),
    ).toHaveTextContent("2");
  });

  it("shows only the session being read under a folded Working heading, in one line", () => {
    const more = [
      ...sessions.map((x) =>
        x.id === "b1" ? { ...x, turnStartedAt: ago(3) } : x,
      ),
      s({ id: "k", title: "Kid", parentId: "b1", status: "working" }),
      s({ id: "w2", title: "Other work", status: "working" }),
    ];
    const { update, props } = renderSidebar({
      sessions: more,
      selectedId: "b1",
    });
    const working = screen.getByRole("region", { name: en.sectionWorking });
    const fold = within(working).getByRole("button", { name: /^Working/ });
    expect(fold).toHaveAttribute("aria-expanded", "false");
    expect(fold).toHaveTextContent("2");
    const line = () => screen.queryByRole("button", { name: /Beta work/ });
    expect(line()).toHaveAttribute("aria-current", "true");
    expect(line()).toHaveClass("one-line");
    expect(line()?.querySelector(".s-stat")).toHaveTextContent(/^3m$/);
    expect(line()?.querySelector(".s-branch")).toBeNull();
    expect(
      within(working).queryByRole("button", { name: en.showChildren }),
    ).toBeNull();
    expect(screen.queryByRole("button", { name: /Other work/ })).toBeNull();
    // A session it started is read: the line stands for it, and leads back.
    update({ sessions: more, selectedId: "k" });
    fireEvent.click(line()!);
    expect(props.onSelect).toHaveBeenLastCalledWith("b1");
    // Another one is read: the count alone.
    update({ sessions: more, selectedId: "ask" });
    expect(line()).toBeNull();
    update({ sessions: more, selectedId: "b1" });
    fireEvent.click(fold);
    expect(
      within(working).getByRole("button", { name: /Beta work/ }),
    ).toHaveAttribute("aria-current", "true");
  });

  it("lets the selected row out of Working once it ends, then holds it where it came to", () => {
    // Another row in each section: they stay on the page without b1.
    const all = [
      ...sessions,
      s({ id: "w2", title: "Other work", status: "working" }),
    ];
    openWorking();
    const { update } = renderSidebar({ sessions: all, selectedId: "b1" });
    const at = (over: Partial<SessionSummary>) =>
      update({
        selectedId: "b1",
        sessions: all.map((x) => (x.id === "b1" ? { ...x, ...over } : x)),
      });
    const rowIn = (section: string) =>
      within(screen.getByRole("region", { name: section })).queryByRole(
        "button",
        { name: /Beta work/ },
      );
    expect(rowIn(en.sectionWorking)).not.toBeNull();

    // It asks, then goes on: back in Working.
    at({ status: "approval" });
    expect(rowIn(en.sectionNeeds)).not.toBeNull();
    at({ status: "working" });
    expect(rowIn(en.sectionWorking)).not.toBeNull();

    // Its turn ends with a message queued: the next turn starts at once.
    at({ status: "done", unseen: true, queued: 1 });
    expect(rowIn(en.sectionWorking)).not.toBeNull();
    at({ status: "working", queued: 0 });
    expect(rowIn(en.sectionWorking)).not.toBeNull();

    // Its turn ends: it leaves Working while still selected. Its status may
    // come before its unseen mark; seen, it goes on to Seen.
    at({ status: "done" });
    expect(rowIn(en.sectionWorking)).toBeNull();
    expect(rowIn(en.sectionIdle)).not.toBeNull();
    at({ status: "done", unseen: true });
    expect(rowIn(en.sectionDone)).toHaveTextContent(en.statusDone);
    at({ status: "done" });
    expect(rowIn(en.sectionIdle)).not.toBeNull();

    // The next message does not take it away, nor does its end move it.
    at({ status: "working" });
    expect(rowIn(en.sectionWorking)).toBeNull();
    expect(rowIn(en.sectionIdle)).toHaveTextContent(en.statusWorking);
    at({ status: "done", unseen: true });
    expect(rowIn(en.sectionIdle)).toHaveTextContent(en.statusDone);
  });

  it("hides a row that ended unseen under a folded Working heading while its child runs", () => {
    renderSidebar({
      sessions: [
        s({ id: "m", title: "Main ended", status: "done", unseen: true }),
        s({ id: "c", title: "Kid runs", parentId: "m", status: "working" }),
        s({ id: "w", title: "Plain work", status: "working" }),
      ],
    });
    const working = screen.getByRole("region", { name: en.sectionWorking });
    const fold = within(working).getByRole("button", { name: /^Working/ });
    expect(fold).toHaveAttribute("aria-expanded", "false");
    expect(screen.queryByRole("button", { name: /Main ended/ })).toBeNull();
    // The tab's title counts it: the folded heading says where it is.
    expect(within(working).getByTitle("1 unseen")).toBeInTheDocument();
    fireEvent.click(fold);
    expect(
      within(working).getByRole("button", { name: /Main ended/ }),
    ).toBeInTheDocument();
    expect(within(working).queryByTitle("1 unseen")).toBeNull();
  });

  it("keeps a pinned working session in Pinned", () => {
    const pinned = [
      s({ id: "pw", title: "Pinned work", status: "working", pinned: true }),
    ];
    const { update } = renderSidebar({ sessions: pinned });
    const pin = () => screen.getByRole("region", { name: en.sectionPinned });
    expect(
      within(pin()).getByRole("button", { name: /Pinned work/ }),
    ).toBeInTheDocument();
    update({ grouping: "project" });
    expect(
      within(pin()).getByRole("button", { name: /Pinned work/ }),
    ).toBeInTheDocument();
    expect(
      screen.queryByRole("region", { name: en.sectionWorking }),
    ).toBeNull();
  });

  it("counts open network questions in Needs you, one line at its top", () => {
    const onOpenAsks = vi.fn();
    renderSidebar({ asks: 2, onOpenAsks });
    const needs = screen.getByRole("region", { name: en.sectionNeeds });
    expect(
      within(needs).getByRole("heading", { name: /^Needs/ }),
    ).toHaveTextContent("3");
    fireEvent.click(
      within(needs).getByRole("button", { name: "Network: 2 hosts waiting" }),
    );
    expect(onOpenAsks).toHaveBeenCalledTimes(1);
  });

  it("folds a project, says what it hides, and keeps it folded", () => {
    renderSidebar({ grouping: "project" });
    fireEvent.click(
      within(head("alpha")).getByRole("button", { name: /^alpha/ }),
    );
    expect(
      screen.queryByRole("button", { name: /Needs an answer/ }),
    ).toBeNull();
    expect(within(head("alpha")).getByTitle("1 needs you")).toHaveTextContent(
      "1",
    );
  });

  it("says a folded project's unseen rows before its working ones", () => {
    renderSidebar({
      grouping: "project",
      sessions: [
        s({ id: "w", title: "Works", status: "working" }),
        s({ id: "u", title: "Ended", status: "done", unseen: true }),
      ],
    });
    fireEvent.click(
      within(head("alpha")).getByRole("button", { name: /^alpha/ }),
    );
    expect(within(head("alpha")).getByTitle("1 unseen")).toBeInTheDocument();
    expect(within(head("alpha")).queryByTitle("1 working")).toBeNull();
  });

  it("cuts a long quiet list to Show N more and back", () => {
    renderSidebar({
      sessions: Array.from({ length: 8 }, (_, i) =>
        s({ id: `q${i}`, title: `Quiet ${i}`, lastActivityAt: ago(10 + i) }),
      ),
    });
    const seen = screen.getByRole("region", { name: en.sectionIdle });
    const rows = () => seen.querySelectorAll(".srow");
    expect(rows()).toHaveLength(5);
    fireEvent.click(within(seen).getByRole("button", { name: "Show 3 more" }));
    expect(rows()).toHaveLength(8);
  });

  // The main session "Lead" and its children, opened and folded by the
  // chevron on its row.
  const lead = (over: Partial<SessionSummary> = {}) =>
    s({ id: "lead", title: "Lead", branch: "flow/lead-branch", ...over });
  const kid = (id: string, over: Partial<SessionSummary> = {}) =>
    s({ id, title: `Kid ${id}`, parentId: "lead", branch: "flow/kb", ...over });
  const leadRow = () =>
    document.querySelector('[data-session="lead"] > .srow') as HTMLElement;
  const chevron = () =>
    within(leadRow().parentElement as HTMLElement).getByRole("button", {
      name: /specs, sessions and units$/,
    });
  const kids = () =>
    [...document.querySelectorAll(".srow-wrap.child > .srow")].map(
      (b) => b.querySelector(".s-title")?.textContent,
    );

  // Owned keeps the selection, as the app does.
  function Owned({ list, start }: { list: SessionSummary[]; start?: string }) {
    const [id, setId] = useState(start);
    return (
      <Sidebar
        sessions={list}
        projects={projects}
        selectedId={id}
        onSelect={setId}
        loaded
        error={null}
      />
    );
  }

  it("folds a session's children until its chevron opens them, and keeps it", () => {
    const list = [lead(), kid("a"), s({ id: "plain", title: "Plain" })];
    const { props, unmount } = renderSidebar({ sessions: list });
    expect(kids()).toEqual([]);
    fireEvent.click(chevron());
    expect(props.onSelect).not.toHaveBeenCalled();
    expect(kids()).toEqual(["Kid a"]);
    fireEvent.click(screen.getByRole("button", { name: /Kid a/ }));
    expect(props.onSelect).toHaveBeenCalledWith("a");
    unmount();
    renderSidebar({ sessions: list });
    expect(kids()).toEqual(["Kid a"]);
  });

  it("keeps the saved folds while the list has not loaded, though a stream frame already listed a session", () => {
    const list = [lead(), kid("a"), s({ id: "plain", title: "Plain" })];
    const first = renderSidebar({ sessions: list });
    fireEvent.click(chevron());
    first.unmount();
    // Before the first load answers only the frame's session is known; a
    // failed load knows no more.
    const early = renderSidebar({
      sessions: [s({ id: "plain", title: "Plain" })],
      loaded: false,
    });
    early.update({ loaded: true, error: "internal" });
    early.update({ sessions: list, loaded: true, error: null });
    expect(kids()).toEqual(["Kid a"]);
  });

  it("selects a main session on the first click, folds its children on a click on the selected row", () => {
    const plainRow = () =>
      document.querySelector('[data-session="plain"] > .srow') as HTMLElement;
    render(
      <Owned
        list={[lead(), kid("a"), s({ id: "plain", title: "Plain" })]}
        start="plain"
      />,
    );
    fireEvent.click(leadRow());
    expect(leadRow()).toHaveAttribute("aria-current", "true");
    expect(kids()).toEqual([]);
    fireEvent.click(leadRow());
    expect(kids()).toEqual(["Kid a"]);
    fireEvent.click(leadRow());
    expect(kids()).toEqual([]);
    // Open, picked from elsewhere: the first click leaves it open.
    fireEvent.click(chevron());
    fireEvent.click(plainRow());
    expect(kids()).toEqual(["Kid a"]);
    fireEvent.click(leadRow());
    expect(leadRow()).toHaveAttribute("aria-current", "true");
    expect(kids()).toEqual(["Kid a"]);
    // A row without children only selects.
    fireEvent.click(plainRow());
    fireEvent.click(plainRow());
    expect(plainRow()).toHaveAttribute("aria-current", "true");
    expect(kids()).toEqual(["Kid a"]);
  });

  it("leaves the fold to the chevron in the narrow drawer: picking a row closes it", () => {
    const { props } = renderSidebar({
      sessions: [lead(), kid("a")],
      narrow: true,
      drawerOpen: true,
    });
    fireEvent.click(leadRow());
    expect(props.onSelect).toHaveBeenLastCalledWith("lead");
    expect(props.onCloseDrawer).toHaveBeenCalled();
    expect(kids()).toEqual([]);
  });

  it("keeps a selected child's group open on a click on its main row, which selects the main session", () => {
    render(<Owned list={[lead(), kid("a")]} start="a" />);
    expect(kids()).toEqual(["Kid a"]);
    fireEvent.click(leadRow());
    expect(leadRow()).toHaveAttribute("aria-current", "true");
    expect(kids()).toEqual(["Kid a"]);
    fireEvent.click(leadRow());
    expect(kids()).toEqual([]);
  });

  it("keeps an ended child under its main session, quiet and without a menu; a failed one keeps its word", () => {
    const endedAt = "2026-11-26T09:00:00Z";
    renderSidebar({
      sessions: [
        lead({ status: "done" }),
        kid("a", { status: "done", endedAt }),
        kid("b", { status: "failed", endedAt }),
      ],
    });
    fireEvent.click(chevron());
    expect(kids()).toEqual(["Kid a", "Kid b"]);
    const line = (id: string) =>
      document.querySelector(`[data-session="${id}"]`) as HTMLElement;
    expect(line("a").textContent).toMatch(/Ended · /);
    expect(line("a").querySelector(".s-title.quiet")).not.toBeNull();
    expect(line("a").querySelectorAll("button")).toHaveLength(1);
    expect(line("b").textContent).toContain("Failed");
  });

  it("gives every row its last line, where its work stands when nothing else leads it; no agent", () => {
    openWorking();
    const course = {
      steps: [
        { id: "mock" as const, state: "done" as const, round: 1 },
        { id: "plan" as const, state: "pending" as const, round: 0 },
      ],
    };
    renderSidebar({
      sessions: [
        s({
          id: "plain",
          title: "Plain",
          branch: "flow/plain-branch",
          course: {
            steps: [],
            ship: true,
            work: [{ repo: "o/plain", ahead: 3, pushed: false }],
          },
        }),
        s({ id: "crs", title: "Coursed", branch: "flow/crs", course }),
        lead(),
        kid("a", { status: "working" }),
      ],
    });
    const row = (id: string) =>
      document.querySelector(`[data-session="${id}"] > .srow`) as HTMLElement;
    expect(row("plain").querySelector(".s-branch")).toHaveTextContent(
      /^3 commits not pushed$/,
    );
    expect(row("plain").querySelector(".s-lead")).toHaveAttribute(
      "title",
      "o/plain: 3 commits not pushed",
    );
    // A steered course says its station and step.
    expect(row("crs").querySelector(".s-branch")).toHaveTextContent(
      /^Planning · Plan$/,
    );
    expect(row("crs")).not.toHaveTextContent("flow/crs");
    expect(leadRow().querySelector(".s-branch")).toHaveTextContent(
      en.busyChild.replace("{{title}}", "Kid a"),
    );
    expect(leadRow()).not.toHaveTextContent("lead-branch");
    expect(document.querySelector(".prov")).toBeNull();
  });

  it("leads the last line with what a session waits for, its work, never its recap, or no repository", () => {
    renderSidebar({
      sessions: [
        s({
          id: "ask",
          title: "Ask",
          status: "question",
          waitingFor: "Keep the old index?",
          recap: "Added the index. Asks next.",
        }),
        s({ id: "old", title: "Old wait", status: "plan" }),
        s({
          id: "rest",
          title: "Rest",
          recap: "Raised the timeout. PR open.",
          course: {
            steps: [{ id: "merge", state: "pending", round: 1 }],
            pull: { number: 241 },
            ship: true,
            work: [{ repo: "o/a", ahead: 1, pushed: true }],
          },
        }),
        s({
          id: "red",
          title: "Red",
          course: {
            steps: [],
            ship: true,
            work: [
              {
                repo: "o/a",
                ahead: 1,
                pushed: true,
                gateFailed: true,
                gateStep: "go test",
              },
            ],
          },
        }),
        s({ id: "unread", title: "Unread", recap: "Did it." }),
        s({ id: "none", title: "None", repos: [], branch: "" }),
      ],
    });
    const last = (id: string) =>
      document.querySelector(
        `[data-session="${id}"] > .srow .s-branch`,
      ) as HTMLElement;
    expect(last("ask")).toHaveTextContent(/^Keep the old index\?$/);
    expect(last("ask").firstElementChild).toHaveClass("waiting", "question");
    expect(last("old")).toHaveTextContent(en.waitsPlanBare);
    expect(last("rest")).toHaveTextContent(/^PR #241 open$/);
    expect(last("red")).toHaveTextContent(/^Gate failed: go test$/);
    expect(last("red").firstElementChild).toHaveClass("work", "warn");
    expect(last("unread")).toBeEmptyDOMElement();
    expect(last("none")).toHaveTextContent(en.noRepo);
    expect(document.querySelector(".srow.one")).toBeNull();
  });

  it("leads the last line with a ship course's deploy, a failed one in red", () => {
    renderSidebar({
      sessions: [
        s({
          id: "shipped",
          title: "Shipped",
          course: {
            steps: [
              { id: "merge", state: "done", round: 1, pr: 371 },
              { id: "release", state: "done", round: 1 },
            ],
            release: { at: NOW.toISOString(), version: "0.1.232" },
            deploy: {
              state: "done",
              version: "0.1.232",
              target: "flow/flow",
              at: NOW.toISOString(),
            },
            ship: true,
            work: [{ repo: "o/a", ahead: 0, pushed: false }],
          },
        }),
        s({
          id: "broke",
          title: "Broke",
          course: {
            steps: [],
            deploy: {
              state: "failed",
              version: "0.1.233",
              at: NOW.toISOString(),
            },
            ship: true,
            work: [
              {
                repo: "o/a",
                ahead: 1,
                pushed: true,
                gateFailed: true,
              },
            ],
          },
        }),
      ],
    });
    const last = (id: string) =>
      document.querySelector(
        `[data-session="${id}"] > .srow .s-branch`,
      ) as HTMLElement;
    expect(last("shipped")).toHaveTextContent(/^Deployed 0\.1\.232$/);
    expect(last("shipped").firstElementChild).toHaveAttribute(
      "title",
      "flow/flow: Deployed 0.1.232",
    );
    expect(last("broke")).toHaveTextContent(/^Deploy 0\.1\.233 failed$/);
    expect(last("broke").firstElementChild).toHaveClass("work", "warn");
  });

  it("leads a running turn with what it does, then how long it runs; a folded child's too", () => {
    openWorking();
    const started = new Date(Date.now() - 17 * 60_000).toISOString();
    renderSidebar({
      sessions: [
        s({
          id: "run",
          title: "Run",
          status: "working",
          turnStartedAt: started,
          doing: "Fixing the merge guard",
        }),
        s({
          id: "plain",
          title: "Plain",
          status: "working",
          turnStartedAt: started,
        }),
        lead(),
        kid("a", { status: "working", doing: "Reviewing the diff" }),
      ],
    });
    const last = (id: string) =>
      document.querySelector(
        `[data-session="${id}"] > .srow .s-branch`,
      ) as HTMLElement;
    expect(last("run")).toHaveTextContent(/^Fixing the merge guard · 17m$/);
    expect(last("plain")).toHaveTextContent(/^Working 17m$/);
    expect(leadRow().querySelector(".s-branch")).toHaveTextContent(
      en.busyChild.replace("{{title}}", "Reviewing the diff"),
    );
  });

  it("names a folded child that waits for the owner by its title, not its words", () => {
    renderSidebar({
      sessions: [
        lead(),
        kid("a", { status: "approval", doing: "Reviewing the diff" }),
      ],
    });
    expect(leadRow().querySelector(".s-branch")).toHaveTextContent(
      en.busyChild.replace("{{title}}", "Kid a"),
    );
  });

  it("says where a steered build stands, its waits as a wait", () => {
    openWorking();
    const started = new Date(Date.now() - 5 * 60_000).toISOString();
    const work = [{ repo: "o/a", ahead: 2, pushed: false }];
    const unit = (id: string, state: "running" | "done") => ({
      id,
      step: "units" as const,
      state,
      at: started,
    });
    const units = {
      steps: [{ id: "units" as const, state: "running" as const, round: 1 }],
      units: [unit("u1", "done"), unit("u2", "running")],
      work,
    };
    const ship = (
      merge: "pending" | "refused",
      gate: "done" | "stale" = "done",
    ) => ({
      steps: [
        { id: "units" as const, state: "done" as const, round: 1 },
        { id: "gate" as const, state: gate, round: 1 },
        { id: "merge" as const, state: merge, round: 1 },
      ],
      pull: { number: 372 },
      work,
    });
    renderSidebar({
      sessions: [
        s({
          id: "run",
          title: "Run",
          status: "working",
          turnStartedAt: started,
          doing: "Writing the tests",
          course: units,
        }),
        s({ id: "rest", title: "Rest", course: units }),
        s({
          id: "merge",
          title: "Merge",
          status: "done",
          course: ship("pending"),
          openPulls: [{ repo: "o/a", number: 372 }],
        }),
        s({ id: "refused", title: "Refused", course: ship("refused") }),
        s({ id: "stale", title: "Stale", course: ship("pending", "stale") }),
        s({
          id: "go",
          title: "Go",
          status: "working",
          turnStartedAt: started,
          course: { ...ship("pending"), go: { through: "deploy" as const } },
        }),
      ],
    });
    const last = (id: string) =>
      document.querySelector(
        `[data-session="${id}"] > .srow .s-branch`,
      ) as HTMLElement;
    const stat = (id: string) =>
      document.querySelector(`[data-session="${id}"] > .srow .s-stat`);
    expect(last("run")).toHaveTextContent(/^Workshop · Build 1 of 2$/);
    expect(last("run").querySelector(".s-lead.work")).not.toBeNull();
    expect(stat("run")).toHaveTextContent(en.statusWorking);
    // At rest at an open step: where it stands, no wait.
    expect(last("rest")).toHaveTextContent(/^Workshop · Build 1 of 2$/);
    expect(last("rest").querySelector(".s-lead.waiting")).toBeNull();
    expect(stat("rest")?.querySelector(".st-approval") ?? null).toBeNull();
    // What the owner has to do, not where it stands.
    expect(last("merge")).toHaveTextContent(/^Merge #372$/);
    expect(last("merge").querySelector(".s-lead.waiting")).not.toBeNull();
    expect(stat("merge")).toHaveTextContent(en.statusWaits);
    expect(stat("merge")?.querySelector(".st-approval")).not.toBeNull();
    expect(last("refused")).toHaveTextContent(/^Shipping · Merge refused$/);
    expect(last("refused").querySelector(".s-lead.warn")).not.toBeNull();
    expect(stat("refused")).toHaveTextContent(en.statusWaits);
    // A stale gate holds the course at Inspection, ahead of the merge.
    expect(last("stale")).toHaveTextContent(/^Inspection · Gate stale$/);
    // The owner's word stands while the session works: how far it goes.
    expect(last("go")).toHaveTextContent(/^Shipping · Merge, through Deploy$/);
  });

  it("marks a spec with a sheet, no course on its line, Ready once approved", () => {
    const course = {
      steps: [
        { id: "plan" as const, state: "done" as const, round: 1, version: 3 },
        { id: "plan_check" as const, state: "done" as const, round: 1 },
      ],
    };
    renderSidebar({
      sessions: [
        s({ id: "fresh", title: "Fresh spec", kind: "spec", course }),
        s({
          id: "ready",
          title: "Approved spec",
          kind: "spec",
          course,
          specApprovedAt: "2026-11-27T10:00:00Z",
        }),
        // No plan version known: the state starts the line, capitalised.
        s({
          id: "bare",
          title: "Bare spec",
          kind: "spec",
          specApprovedAt: "2026-11-28T10:00:00Z",
        }),
        s({ id: "plain", title: "Plain" }),
      ],
    });
    const row = (id: string) =>
      document.querySelector(`[data-session="${id}"] > .srow`) as HTMLElement;
    const sheet = (id: string) =>
      row(id).querySelector(".s-title > .k-ico.spec");
    expect(sheet("fresh")).not.toBeNull();
    expect(sheet("ready")).not.toBeNull();
    expect(row("plain").querySelector(".k-ico")).toBeNull();
    expect(row("fresh").querySelector(".s-branch")).toBeEmptyDOMElement();
    expect(row("ready").querySelector(".s-branch")).toHaveTextContent(
      "v3 · approved 27.11.2026",
    );
    expect(row("bare").querySelector(".s-branch")).toHaveTextContent(
      /^Approved 28\.11\.2026$/,
    );
    expect(row("ready").querySelector(".st-ready")).toHaveTextContent(
      en.statusReady,
    );
    expect(row("fresh")).not.toHaveTextContent(en.statusReady);
  });

  it("offers no Mark done on an approved spec before its build", () => {
    renderSidebar({
      sessions: [
        s({ id: "fresh", title: "Fresh spec", kind: "spec" }),
        s({
          id: "ready",
          title: "Approved spec",
          kind: "spec",
          specApprovedAt: "2026-11-27T10:00:00Z",
        }),
      ],
      ...acts(),
    });
    const items = (id: string) => {
      const row = document.querySelector(
        `[data-session="${id}"]`,
      ) as HTMLElement;
      fireEvent.click(within(row).getByRole("button", { name: en.rowActions }));
      return screen.getAllByRole("menuitem").map((i) => i.textContent);
    };
    expect(items("fresh")).toEqual([
      en.settle,
      en.pin,
      en.rename,
      en.archiveRow,
    ]);
    expect(items("ready")).toEqual([en.pin, en.rename, en.archiveRow]);
  });

  describe("a build and its specs", () => {
    // A spec course at plan version n.
    const v = (n: number) => ({
      steps: [
        { id: "plan" as const, state: "done" as const, round: 1, version: n },
      ],
    });
    const spec = (over: Partial<SessionSummary> = {}) =>
      s({
        id: "spec",
        title: "Rate limits",
        kind: "spec",
        specApprovedAt: "2026-11-27T10:00:00Z",
        builtBy: "bld",
        lastActivityAt: ago(30),
        createdAt: ago(9000),
        course: v(3),
        ...over,
      });
    const build = (over: Partial<SessionSummary> = {}) =>
      s({
        id: "bld",
        title: "Build rate limits",
        specId: "spec",
        createdAt: ago(100),
        ...over,
      });
    const row = (id: string) =>
      document.querySelector(`[data-session="${id}"] > .srow`) as HTMLElement;
    const wrap = (id: string) =>
      document.querySelector(`[data-session="${id}"]`) as HTMLElement;

    // A session the build started.
    const impl = (over: Partial<SessionSummary> = {}) =>
      s({ id: "impl", title: "Implement unit", parentId: "bld", ...over });
    const kidsOf = (id: string) =>
      wrap(id).nextElementSibling?.classList.contains("kids-roll")
        ? [
            ...(wrap(id).nextElementSibling as HTMLElement).querySelectorAll(
              ":scope > .srow-wrap > .srow .s-title",
            ),
          ].map((t) => t.textContent)
        : [];
    // The roll's direct lines in order: a row's title or the older-specs line.
    const lines = (id: string) =>
      [...(wrap(id).nextElementSibling as HTMLElement).children]
        .filter((e) => e.matches(".srow-wrap, .sb-more"))
        .map((e) =>
          e.matches(".sb-more")
            ? e.textContent
            : e.querySelector(":scope > .srow .s-title")?.textContent,
        );

    it("rolls an orchestrated build's specs, then its sessions, under it", () => {
      openWorking();
      const course = {
        steps: [{ id: "units" as const, state: "running" as const, round: 1 }],
      };
      const list = [
        spec(),
        spec({
          id: "rev",
          builtBy: undefined,
          revisionOf: "bld",
          revisionSentAt: ago(10),
          specApprovedAt: "2026-11-27T13:00:00Z",
          createdAt: ago(20),
          course: v(4),
        }),
        build({ role: "orchestrator", status: "working", course }),
        impl({ status: "working" }),
      ];
      render(<Owned list={list} start="impl" />);
      expect(kidsOf("bld")).toEqual([
        "v4 · approved 27.11.2026",
        "Implement unit",
      ]);
      // The superseded spec folds behind a line above the current one.
      expect(lines("bld")).toEqual([
        "Show 1 older spec",
        "v4 · approved 27.11.2026",
        "Implement unit",
      ]);
      expect(wrap("rev").querySelector(".k-ico.spec")).not.toBeNull();
      expect(wrap("impl").querySelector(".k-ico.build")).not.toBeNull();
      expect(row("bld").querySelector(".k-ico")).toBeNull();
      expect(row("spec")).toBeNull();
      fireEvent.click(
        screen.getByRole("button", { name: "Show 1 older spec" }),
      );
      expect(kidsOf("bld")).toEqual([
        "v3 · superseded",
        "v4 · approved 27.11.2026",
        "Implement unit",
      ]);
      // A built spec under its build rests: quiet, no status.
      expect(row("spec").querySelector(".s-title")).toHaveClass("quiet");
      expect(row("spec").querySelector(".s-right")).toBeNull();
      // Folded, one row, led by its course's step.
      fireEvent.click(
        within(wrap("bld")).getByRole("button", { name: en.hideChildren }),
      );
      expect(kidsOf("bld")).toEqual([]);
      expect(row("bld").querySelector(".s-branch")).toHaveTextContent(
        /^Workshop · Build$/,
      );
      expect(row("bld")).toHaveAttribute("aria-current", "true");
    });

    it("opens a shelved build's group while its spec is selected; folding it selects the build", () => {
      render(<Owned list={[spec(), build({ settled: true })]} start="spec" />);
      fireEvent.click(screen.getByRole("button", { name: /^Done/ }));
      const shelf = screen.getByRole("region", { name: en.sectionSettled });
      expect(within(shelf).getByText("Build rate limits")).toBeInTheDocument();
      expect(kidsOf("bld")).toEqual(["v3 · approved 27.11.2026"]);
      expect(row("spec")).toHaveAttribute("aria-current", "true");
      fireEvent.click(
        within(wrap("bld")).getByRole("button", { name: en.hideChildren }),
      );
      expect(kidsOf("bld")).toEqual([]);
      expect(row("bld")).toHaveAttribute("aria-current", "true");
      // Nothing selected in it, the chevron opens and folds it.
      fireEvent.click(
        within(wrap("bld")).getByRole("button", { name: en.showChildren }),
      );
      expect(kidsOf("bld")).toEqual(["v3 · approved 27.11.2026"]);
      fireEvent.click(
        within(wrap("bld")).getByRole("button", { name: en.hideChildren }),
      );
      expect(kidsOf("bld")).toEqual([]);
    });

    it("keeps a shelved build's group open when its row is picked away from its spec", () => {
      render(<Owned list={[spec(), build({ settled: true })]} start="spec" />);
      fireEvent.click(screen.getByRole("button", { name: /^Done/ }));
      fireEvent.click(row("bld"));
      expect(row("bld")).toHaveAttribute("aria-current", "true");
      expect(kidsOf("bld")).toEqual(["v3 · approved 27.11.2026"]);
      fireEvent.click(row("bld"));
      expect(kidsOf("bld")).toEqual([]);
    });

    it("lifts the build by a revision that waits for the owner", () => {
      renderSidebar({
        sessions: [
          spec(),
          spec({
            id: "rev",
            builtBy: undefined,
            specApprovedAt: undefined,
            revisionOf: "bld",
            status: "plan",
            unseen: true,
            course: v(4),
          }),
          build({ role: "orchestrator", status: "working" }),
        ],
        selectedId: "rev",
      });
      const needs = screen.getByRole("region", { name: en.sectionNeeds });
      expect(within(needs).getByText("Build rate limits")).toBeInTheDocument();
      expect(row("bld").querySelector(".s-stat")).toHaveTextContent(
        en.statusPlan,
      );
      expect(row("rev")).toHaveClass("unseen");
      expect(row("rev")).toHaveTextContent("v4 · being written");
      expect(row("rev").querySelector(".s-right")).toHaveTextContent(
        en.statusPlan,
      );
    });

    it("archives an open revision from its own line, a built spec has none", () => {
      const handlers = acts();
      renderSidebar({
        sessions: [
          spec(),
          spec({
            id: "rev",
            builtBy: undefined,
            specApprovedAt: undefined,
            revisionOf: "bld",
            status: "plan",
            course: undefined,
          }),
          build({ role: "orchestrator", status: "working" }),
        ],
        selectedId: "rev",
        ...handlers,
      });
      // No plan version yet: the state starts the line, capitalised.
      expect(row("rev").querySelector(".s-title")).toHaveTextContent(
        /^Being written$/,
      );
      expect(
        within(wrap("spec")).queryByRole("button", { name: en.rowActions }),
      ).toBeNull();
      fireEvent.click(
        within(wrap("rev")).getByRole("button", { name: en.rowActions }),
      );
      expect(screen.getAllByRole("menuitem").map((i) => i.textContent)).toEqual(
        [en.archiveRow],
      );
      fireEvent.click(screen.getByRole("menuitem", { name: en.archiveRow }));
      expect(handlers.onArchive).toHaveBeenCalledWith("rev");
    });

    it("rolls a simple build's specs under it", () => {
      renderSidebar({
        sessions: [
          spec({ status: "done", unseen: true }),
          build({ status: "question", worksIn: "spec" }),
        ],
        selectedId: "spec",
      });
      expect(wrap("bld").querySelector(".kids-btn")).not.toBeNull();
      expect(row("bld").querySelector(".k-ico")).toBeNull();
      expect(kidsOf("bld")).toEqual(["v3 · approved 27.11.2026"]);
      // A built spec under its build rests: quiet, no status.
      expect(row("spec").querySelector(".s-title")).toHaveClass("quiet");
      expect(row("spec").querySelector(".s-right")).toBeNull();
      // Not a row of its own in Seen.
      expect(screen.queryByRole("region", { name: en.sectionIdle })).toBeNull();
      expect(screen.queryByText("Rate limits")).toBeNull();
    });

    it("rests a built spec whose build is not listed on a row of its own in Seen", () => {
      renderSidebar({
        sessions: [spec({ status: "done", unseen: true, course: v(2) })],
      });
      const idle = screen.getByRole("region", { name: en.sectionIdle });
      expect(within(idle).getByText("Rate limits")).toBeInTheDocument();
      expect(row("spec")).not.toHaveClass("unseen");
      expect(row("spec").querySelector(".s-time")).not.toBeNull();
      expect(row("spec")).not.toHaveTextContent(en.statusReady);
      expect(row("spec").querySelector(".s-branch")).toHaveTextContent(
        "v2 · approved",
      );
    });

    it("lifts a simple build by a revision that waits for the owner", () => {
      renderSidebar({
        sessions: [
          spec(),
          spec({
            id: "rev",
            builtBy: undefined,
            specApprovedAt: undefined,
            revisionOf: "bld",
            status: "plan",
            unseen: true,
            course: v(4),
          }),
          build({ status: "working" }),
        ],
        selectedId: "rev",
      });
      const needs = screen.getByRole("region", { name: en.sectionNeeds });
      expect(within(needs).getByText("Build rate limits")).toBeInTheDocument();
      expect(row("bld").querySelector(".s-stat")).toHaveTextContent(
        en.statusPlan,
      );
    });

    it("lifts an idle build to Unseen by an open revision that ended unseen", () => {
      renderSidebar({
        sessions: [
          spec(),
          spec({
            id: "rev",
            builtBy: undefined,
            specApprovedAt: undefined,
            revisionOf: "bld",
            status: "failed",
            unseen: true,
            course: v(4),
          }),
          build({ status: "idle" }),
        ],
      });
      const unseen = screen.getByRole("region", { name: en.sectionDone });
      expect(within(unseen).getByText("Build rate limits")).toBeInTheDocument();
      expect(row("bld")).toHaveClass("unseen");
      expect(row("bld").querySelector(".s-stat")).toHaveTextContent(
        en.statusFailed,
      );
    });

    // An idle build whose open revision ended done, unseen.
    const doneRevision = () => [
      spec(),
      spec({
        id: "rev",
        builtBy: undefined,
        specApprovedAt: undefined,
        revisionOf: "bld",
        status: "done",
        unseen: true,
        course: v(4),
      }),
      build({ status: "idle" }),
    ];

    it("gives a rail tile the status of an open revision that ended unseen", () => {
      renderSidebar({ sessions: doneRevision(), rail: true });
      const rail = screen.getByRole("navigation", { name: en.railLabel });
      const tile = within(rail).getByRole("button", {
        name: `alpha: Build rate limits (${en.statusDone})`,
      });
      expect(tile.querySelector(".rail-dot")).not.toBeNull();
    });

    it("marks an open revision's unseen end seen with Mark done", () => {
      vi.mocked(api.markSessionSeen).mockResolvedValueOnce(undefined);
      const handlers = acts();
      const list = doneRevision().map((x) =>
        x.id === "rev" ? { ...x, lastSeq: 42 } : x,
      );
      renderSidebar({ sessions: list, ...handlers });
      fireEvent.click(
        within(wrap("bld")).getByRole("button", { name: en.rowActions }),
      );
      const items = screen.getAllByRole("menuitem").map((i) => i.textContent);
      expect(items).toEqual([en.settle, en.pin, en.rename, en.archiveRow]);
      fireEvent.click(screen.getByRole("menuitem", { name: en.settle }));
      expect(handlers.onSettle).toHaveBeenCalledWith("bld", true);
      expect(api.markSessionSeen).toHaveBeenCalledWith("rev", 42);
    });

    it("keeps an unfolded build's own status, the revision's line shows its end", () => {
      renderSidebar({
        sessions: [
          spec(),
          spec({
            id: "rev",
            builtBy: undefined,
            specApprovedAt: undefined,
            revisionOf: "bld",
            status: "failed",
            unseen: true,
            course: v(4),
          }),
          build({ status: "idle" }),
        ],
        selectedId: "rev",
      });
      expect(row("bld").querySelector(".s-stat")).not.toHaveTextContent(
        en.statusFailed,
      );
      expect(row("rev").querySelector(".s-right")).toHaveTextContent(
        en.statusFailed,
      );
    });

    it("groups the same way by project", () => {
      renderSidebar({
        grouping: "project",
        sessions: [
          spec(),
          build({ role: "orchestrator", status: "working" }),
          spec({ id: "alone", title: "Not built", builtBy: undefined }),
        ],
        selectedId: "spec",
      });
      expect(kidsOf("bld")).toEqual(["v3 · approved 27.11.2026"]);
      expect(row("alone").querySelector(".st-ready")).not.toBeNull();
    });

    // A revision sent at ago(sent), version n.
    const sent = (n: number, sentAgo: number) =>
      spec({
        id: `v${n}`,
        builtBy: undefined,
        revisionOf: "bld",
        revisionSentAt: ago(sentAgo),
        specApprovedAt: `2026-11-27T1${n}:00:00Z`,
        createdAt: ago(sentAgo + 5),
        course: v(n),
      });
    // v1 built and superseded, v2 sent and superseded, v3 sent later
    // (current), v4 being written.
    const revisions = () => [
      spec({ id: "v1", course: v(1) }),
      sent(2, 60),
      sent(3, 20),
      spec({
        id: "v4",
        builtBy: undefined,
        specApprovedAt: undefined,
        revisionOf: "bld",
        status: "plan",
        createdAt: ago(5),
        course: v(4),
      }),
    ];
    const olderBtn = () =>
      within(wrap("bld").nextElementSibling as HTMLElement).getByRole(
        "button",
        { name: /older spec/ },
      );

    it("folds a build's superseded specs behind one line", () => {
      renderSidebar({
        sessions: [...revisions(), build({ specId: "v1", status: "working" })],
        selectedId: "v4",
      });
      expect(lines("bld")).toEqual([
        "Show 2 older specs",
        "v3 · approved 27.11.2026",
        "v4 · being written",
      ]);
      expect(olderBtn()).toHaveAttribute("aria-expanded", "false");
      fireEvent.click(olderBtn());
      expect(lines("bld")).toEqual([
        en.hideOlderSpecs,
        "v1 · superseded",
        "v2 · superseded",
        "v3 · approved 27.11.2026",
        "v4 · being written",
      ]);
      expect(olderBtn()).toHaveAttribute("aria-expanded", "true");
      fireEvent.click(olderBtn());
      expect(kidsOf("bld")).toEqual([
        "v3 · approved 27.11.2026",
        "v4 · being written",
      ]);
      expect(olderBtn()).toHaveAttribute("aria-expanded", "false");
    });

    it("keeps a selected superseded spec in sight while the rest folds", () => {
      renderSidebar({
        sessions: [...revisions(), build({ specId: "v1", status: "working" })],
        selectedId: "v1",
      });
      expect(lines("bld")).toEqual([
        "Show 1 older spec",
        "v1 · superseded",
        "v3 · approved 27.11.2026",
        "v4 · being written",
      ]);
      fireEvent.click(olderBtn());
      expect(lines("bld")).toEqual([
        en.hideOlderSpecs,
        "v1 · superseded",
        "v2 · superseded",
        "v3 · approved 27.11.2026",
        "v4 · being written",
      ]);
    });

    it("puts the older-specs line above the specs, the started sessions below them", () => {
      renderSidebar({
        sessions: [
          ...revisions(),
          build({ specId: "v1", role: "orchestrator", status: "working" }),
          impl({ status: "working" }),
        ],
        selectedId: "impl",
      });
      expect(lines("bld")).toEqual([
        "Show 2 older specs",
        "v3 · approved 27.11.2026",
        "v4 · being written",
        "Implement unit",
      ]);
      fireEvent.click(olderBtn());
      expect(lines("bld")).toEqual([
        en.hideOlderSpecs,
        "v1 · superseded",
        "v2 · superseded",
        "v3 · approved 27.11.2026",
        "v4 · being written",
        "Implement unit",
      ]);
    });

    it("has no older-specs line without superseded specs", () => {
      renderSidebar({
        sessions: [
          spec(),
          spec({
            id: "rev",
            builtBy: undefined,
            specApprovedAt: undefined,
            revisionOf: "bld",
            status: "plan",
            course: v(4),
          }),
          build({ status: "working" }),
        ],
        selectedId: "rev",
      });
      expect(lines("bld")).toEqual([
        "v4 · being written",
        "v3 · approved 27.11.2026",
      ]);
      expect(screen.queryByRole("button", { name: /older spec/ })).toBeNull();
    });

    // Units of the build's course: two it ran as subagents, one as the
    // session "impl".
    const unit = (id: string, over: Partial<CourseUnit> = {}): CourseUnit => ({
      id,
      step: "units",
      state: "done",
      at: ago(50),
      ...over,
    });
    const units = [
      unit("u1", { title: "Remove segments", files: 15, ms: 304_000 }),
      unit("impl", { title: "Implement unit", session: true, at: ago(30) }),
      unit("u2", { title: "Fix ids", state: "running", at: ago(10) }),
    ];
    const withUnits = (over: Partial<SessionSummary> = {}) =>
      build({
        role: "orchestrator",
        status: "working",
        course: {
          steps: [{ id: "units", state: "running", round: 1 }],
          units,
        },
        ...over,
      });
    const unitLine = (id: string) =>
      document.querySelector(`[data-unit="${id}"]`) as HTMLElement;

    it("gives a unit run as a subagent a line among what the build started, oldest first", () => {
      openWorking();
      const onUnit = vi.fn();
      const { props } = renderSidebar({
        sessions: [spec(), withUnits(), impl({ createdAt: ago(30) })],
        onUnit,
      });
      fireEvent.click(
        within(wrap("bld")).getByRole("button", { name: /and units$/ }),
      );
      // The unit run as a session is its session's line, once.
      expect(lines("bld")).toEqual([
        "v3 · approved 27.11.2026",
        "Remove segments",
        "Implement unit",
        "Fix ids",
      ]);
      expect(unitLine("u1").querySelector(".k-ico.build")).not.toBeNull();
      expect(unitLine("u1").querySelector(".s-title")).toHaveClass("quiet");
      expect(unitLine("u1").querySelector(".s-right")).toHaveTextContent(
        "15 files · 5m",
      );
      expect(unitLine("u2").querySelector(".s-right")).toHaveTextContent(
        en.statusWorking,
      );
      fireEvent.click(within(unitLine("u1")).getByRole("button"));
      expect(onUnit).toHaveBeenCalledWith("bld", "u1");
      expect(props.onSelect).not.toHaveBeenCalled();
    });

    it("says a failed unit failed and a done one without figures nothing", () => {
      openWorking();
      renderSidebar({
        sessions: [
          withUnits({
            specId: undefined,
            course: {
              steps: [{ id: "units", state: "running", round: 1 }],
              units: [
                unit("u1", { state: "failed" }),
                unit("u2", { at: ago(10) }),
              ],
            },
          }),
        ],
        selectedId: "bld",
        unitId: "u1",
      });
      // A unit without a title has the word for one.
      expect(lines("bld")).toEqual([en.unitUntitled, en.unitUntitled]);
      expect(unitLine("u1").querySelector(".s-right")).toHaveTextContent(
        en.statusFailed,
      );
      expect(unitLine("u2").querySelector(".s-right")).toBeEmptyDOMElement();
    });

    it("unfolds a build shown at a unit, whose line is the current one; folding shows the build", () => {
      openWorking();
      const { props } = renderSidebar({
        sessions: [withUnits({ specId: undefined })],
        selectedId: "bld",
        unitId: "u2",
      });
      // Units alone give the row its chevron and its lines.
      expect(lines("bld")).toEqual(["Remove segments", "Fix ids"]);
      expect(within(unitLine("u2")).getByRole("button")).toHaveAttribute(
        "aria-current",
        "true",
      );
      expect(row("bld")).not.toHaveAttribute("aria-current");
      fireEvent.click(
        within(wrap("bld")).getByRole("button", { name: /and units$/ }),
      );
      expect(props.onSelect).toHaveBeenCalledWith("bld");
    });

    it("keeps a build's lines open when its row is picked away from a unit", () => {
      openWorking();
      const { props, update } = renderSidebar({
        sessions: [withUnits({ specId: undefined })],
        selectedId: "bld",
        unitId: "u2",
      });
      fireEvent.click(row("bld"));
      expect(props.onSelect).toHaveBeenCalledWith("bld");
      update({ unitId: undefined });
      expect(lines("bld")).toEqual(["Remove segments", "Fix ids"]);
      expect(row("bld")).toHaveAttribute("aria-current", "true");
    });

    it("lets a unit left running rest under a build that works no more", () => {
      renderSidebar({
        sessions: [withUnits({ specId: undefined, status: "done" })],
        selectedId: "bld",
        unitId: "u1",
      });
      expect(unitLine("u2").querySelector(".s-title")).toHaveClass("quiet");
      expect(unitLine("u2").querySelector(".s-right")).toBeEmptyDOMElement();
    });

    it("keeps the build's row current on the shelf while its unit's line is folded away", () => {
      renderSidebar({
        sessions: [
          withUnits({ specId: undefined, status: "done", settled: true }),
        ],
        selectedId: "bld",
        unitId: "u1",
      });
      fireEvent.click(screen.getByRole("button", { name: /^Done/ }));
      expect(unitLine("u1")).toBeNull();
      expect(row("bld")).toHaveAttribute("aria-current", "true");
      fireEvent.click(
        within(wrap("bld")).getByRole("button", { name: /and units$/ }),
      );
      expect(within(unitLine("u1")).getByRole("button")).toHaveAttribute(
        "aria-current",
        "true",
      );
      expect(row("bld")).not.toHaveAttribute("aria-current");
    });

    it("leaves a shelved build's group folded when its row is picked away from a unit", () => {
      const { props } = renderSidebar({
        sessions: [
          withUnits({ specId: undefined, status: "done", settled: true }),
        ],
        selectedId: "bld",
        unitId: "u1",
      });
      fireEvent.click(screen.getByRole("button", { name: /^Done/ }));
      fireEvent.click(row("bld"));
      expect(props.onSelect).toHaveBeenCalledWith("bld");
      expect(unitLine("u1")).toBeNull();
    });

    it("shows the build for a unit's line when nothing takes the unit", () => {
      openWorking();
      const { props } = renderSidebar({
        sessions: [withUnits({ specId: undefined })],
      });
      fireEvent.click(
        within(wrap("bld")).getByRole("button", { name: /and units$/ }),
      );
      fireEvent.click(within(unitLine("u1")).getByRole("button"));
      expect(props.onSelect).toHaveBeenCalledWith("bld");
    });
  });

  it("marks what a line does under every kind of main session: a hammer builds, a lens checks", () => {
    renderSidebar({
      sessions: [lead(), kid("a"), kid("r", { reviewRole: "plan-reviewer" })],
      selectedId: "a",
    });
    const line = (id: string) =>
      document.querySelector(`[data-session="${id}"]`) as HTMLElement;
    expect(line("a").querySelector(".k-ico.build")).not.toBeNull();
    expect(line("r").querySelector(".k-ico.review")).not.toBeNull();
    expect(line("r").querySelector(".k-ico.build")).toBeNull();
  });

  it("unfolds the group asked for once its session is listed, and lets the owner fold it", () => {
    const onUnfolded = vi.fn();
    const { update } = renderSidebar({
      sessions: [s({ id: "plain", title: "Plain" })],
      unfoldId: "lead",
      onUnfolded,
    });
    expect(kids()).toEqual([]);
    expect(onUnfolded).not.toHaveBeenCalled();
    update({ sessions: [lead(), kid("a")], unfoldId: "lead", onUnfolded });
    expect(kids()).toEqual(["Kid a"]);
    // Told once, so the asker forgets it and a later listing unfolds nothing.
    expect(onUnfolded).toHaveBeenCalledTimes(1);
    fireEvent.click(chevron());
    expect(kids()).toEqual([]);
  });

  it("opens the group of the selected child; folding it selects the main session", () => {
    render(<Owned list={[lead(), kid("a")]} start="a" />);
    expect(kids()).toEqual(["Kid a"]);
    fireEvent.click(chevron());
    expect(kids()).toEqual([]);
    expect(leadRow()).toHaveAttribute("aria-current", "true");
  });

  it("shelves settled sessions under a folded Done", () => {
    renderSidebar({
      sessions: [
        ...sessions,
        s({ id: "set", title: "Set aside", status: "question", settled: true }),
      ],
    });
    expect(screen.queryByRole("button", { name: /Set aside/ })).toBeNull();
    const fold = screen.getByRole("button", { name: /^Done/ });
    expect(fold).toHaveTextContent("1");
    fireEvent.click(fold);
    const shelf = screen.getByRole("region", { name: en.sectionSettled });
    expect(
      within(shelf).getByRole("button", { name: /Set aside/ }),
    ).toHaveClass("settled");
  });

  it("acts on the row's own session from its menu", () => {
    const handlers = acts();
    renderSidebar({
      sessions: [
        s({ id: "p", title: "Pinned row", pinned: true }),
        s({ id: "o", title: "Open row" }),
      ],
      ...handlers,
    });
    const open = wrapOf(/Open row/);
    const button = within(open).getByRole("button", { name: en.rowActions });
    fireEvent.click(button);
    expect(screen.getAllByRole("menuitem").map((i) => i.textContent)).toEqual([
      en.settle,
      en.pin,
      en.rename,
      en.archiveRow,
    ]);
    fireEvent.click(screen.getByRole("menuitem", { name: en.pin }));
    expect(handlers.onPin).toHaveBeenCalledWith("o", true);
    expect(screen.queryByRole("menu")).toBeNull();
    expect(button).toHaveFocus();
    fireEvent.click(item(open, en.settle));
    expect(handlers.onSettle).toHaveBeenCalledWith("o", true);
    fireEvent.click(item(open, en.archiveRow));
    expect(handlers.onArchive).toHaveBeenCalledWith("o");
    fireEvent.click(item(wrapOf(/Pinned row/), en.unpin));
    expect(handlers.onPin).toHaveBeenLastCalledWith("p", false);
  });

  it("renames a row's session from its dialog, empty sends nothing", () => {
    const handlers = acts();
    renderSidebar({
      sessions: [s({ id: "o", title: "Old title" })],
      ...handlers,
    });
    const field = () => screen.getByRole("textbox", { name: en.renameLabel });
    fireEvent.click(item(wrapOf(/Old title/), en.rename));
    expect(field()).toHaveValue("Old title");
    expect(field()).toHaveFocus();
    fireEvent.change(field(), { target: { value: "  New title " } });
    fireEvent.click(screen.getByRole("button", { name: en.save }));
    expect(handlers.onRename).toHaveBeenCalledWith("o", "New title");
    expect(screen.queryByRole("dialog")).toBeNull();

    handlers.onRename.mockClear();
    fireEvent.click(item(wrapOf(/Old title/), en.rename));
    fireEvent.change(field(), { target: { value: "   " } });
    fireEvent.click(screen.getByRole("button", { name: en.save }));
    expect(handlers.onRename).not.toHaveBeenCalled();
  });

  it("keeps a typed rename draft when the helper's title arrives", () => {
    const handlers = acts();
    const pending = s({ id: "p", title: "the first line", titlePending: true });
    const { update } = renderSidebar({ sessions: [pending], ...handlers });
    const field = () => screen.getByRole("textbox", { name: en.renameLabel });
    fireEvent.click(
      item(
        document.querySelector("[data-session='p']") as HTMLElement,
        en.rename,
      ),
    );
    fireEvent.change(field(), { target: { value: "Mine" } });
    update({
      sessions: [{ ...pending, title: "Helper title", titlePending: false }],
    });
    expect(field()).toHaveValue("Mine");
    fireEvent.click(screen.getByRole("button", { name: en.save }));
    expect(handlers.onRename).toHaveBeenCalledWith("p", "Mine");
  });

  it("drops the rename for a session gone meanwhile, also when it comes back", () => {
    const handlers = acts();
    const one = s({ id: "o", title: "Old title" });
    const { update } = renderSidebar({ sessions: [one], ...handlers });
    fireEvent.click(item(wrapOf(/Old title/), en.rename));
    update({ sessions: [] });
    expect(screen.queryByRole("dialog")).toBeNull();
    update({ sessions: [one] });
    expect(screen.queryByRole("dialog")).toBeNull();
    expect(handlers.onRename).not.toHaveBeenCalled();
  });

  it("opens Archived and Schedules from the list's foot", () => {
    const onOpenArchived = vi.fn();
    const onOpenSchedules = vi.fn();
    renderSidebar({ onOpenArchived, onOpenSchedules });
    fireEvent.click(screen.getByRole("button", { name: en.archived }));
    expect(onOpenArchived).toHaveBeenCalledTimes(1);
    fireEvent.click(screen.getByRole("button", { name: en.schedules }));
    // Called bare: the handler's argument is a schedule's id.
    expect(onOpenSchedules).toHaveBeenCalledWith();
  });

  it("counts on Schedules the unseen sessions of known schedules and their unseen failures", () => {
    const done = (id: string, unseen: boolean, scheduleId?: string) =>
      s({ id, title: id, status: "done", unseen, scheduleId });
    renderSidebar({
      sessions: [
        done("u1", true, "a"),
        done("u2", false, "a"),
        // Its schedule was deleted since.
        done("u3", true, "gone"),
        done("u4", true),
      ],
      schedules: [
        schedule({ id: "a", unacknowledged: 2 }),
        schedule({ id: "b", unacknowledged: 1 }),
      ],
      onOpenSchedules: vi.fn(),
    });
    const entry = screen.getByRole("button", {
      name: new RegExp(`^${en.schedules}`),
    });
    expect(entry.querySelector(".nav-count [aria-hidden]")).toHaveTextContent(
      /^4$/,
    );
  });

  it("opens projects, settings and the log from the account menu", () => {
    const shell = resources.en.shell;
    const onOpenProjects = vi.fn();
    const onOpenLogs = vi.fn();
    const { props } = renderSidebar({ onOpenProjects, onOpenLogs });
    const account = screen.getByRole("button", { name: "Account: owner" });
    fireEvent.click(account);
    expect(screen.getAllByRole("menuitem").map((i) => i.textContent)).toEqual([
      shell.projects,
      shell.settings,
      shell.log,
      shell.signOut,
    ]);
    fireEvent.click(screen.getByRole("menuitem", { name: shell.projects }));
    expect(onOpenProjects).toHaveBeenCalledTimes(1);
    fireEvent.click(account);
    fireEvent.click(screen.getByRole("menuitem", { name: shell.settings }));
    expect(props.onOpenSettings).toHaveBeenCalledTimes(1);
    fireEvent.click(account);
    fireEvent.click(screen.getByRole("menuitem", { name: shell.log }));
    expect(onOpenLogs).toHaveBeenCalledTimes(1);
  });

  // Live keeps the sessions and the toast as the app does: an action takes
  // the row out and leaves a notice, with or without an Undo.
  function Live({ withUndo }: { withUndo: boolean }) {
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
          onPin={leave}
          onSettle={leave}
          onRename={vi.fn()}
          onArchive={leave}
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

  it("moves focus to the toast's Undo after a row's action, else to the nearest row", () => {
    const { unmount } = render(<Live withUndo />);
    fireEvent.click(item(wrapOf(/Tidy seen/), en.archiveRow));
    expect(screen.queryByRole("button", { name: /Tidy seen/ })).toBeNull();
    expect(screen.getByRole("button", { name: enNotify.undo })).toHaveFocus();
    unmount();

    render(<Live withUndo={false} />);
    fireEvent.click(item(wrapOf(/Tidy seen/), en.pin));
    expect(document.activeElement).toHaveClass("srow");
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
  const card = () => document.querySelector<HTMLElement>(".recap-card");
  const rest = () => act(() => vi.advanceTimersByTime(RECAP_CARD_DELAY));

  beforeEach(() => {
    vi.useFakeTimers();
    vi.setSystemTime(NOW);
    vi.stubGlobal("matchMedia", (query: string) => ({
      matches: query === "(hover: hover)",
      addEventListener: () => {},
      removeEventListener: () => {},
    }));
  });
  afterEach(() => {
    vi.useRealTimers();
    vi.unstubAllGlobals();
    window.localStorage.clear();
  });

  it("shows a row's recap at rest until the pointer leaves", () => {
    renderSidebar({ sessions: withRecap });
    const seen = screen.getByRole("button", { name: /Tidy seen/ });
    fireEvent.mouseEnter(seen);
    rest();
    expect(card()).toHaveTextContent("Tidied the seen list.");
    expect(seen).toHaveAttribute("aria-describedby", card()!.id);
    fireEvent.mouseLeave(seen);
    expect(card()).toBeNull();
  });
});

describe("Sidebar: what opens a session is heard of", () => {
  const kid = s({
    id: "kid",
    title: "Kid",
    parentId: "seen",
    status: "working",
  });
  const withKid = [...sessions, kid];
  const warmer = () => ({ onWarm: vi.fn(), onWarmCancel: vi.fn() });
  const wait = (ms: number) => act(() => vi.advanceTimersByTime(ms));
  const told = (fn: ReturnType<typeof vi.fn>) =>
    fn.mock.calls.map(([x]) => (typeof x === "string" ? x : x.id));
  const rowOf = () => screen.getByRole("button", { name: /Tidy seen/ });
  const kidRow = () =>
    document.querySelector<HTMLElement>(`[data-session="kid"] > button`)!;

  beforeEach(() => {
    vi.useFakeTimers();
    vi.setSystemTime(NOW);
  });
  afterEach(() => {
    vi.useRealTimers();
    window.localStorage.clear();
  });

  const places: [string, () => HTMLElement, string, object][] = [
    ["a row", rowOf, "seen", {}],
    ["a child's row", kidRow, "kid", { grouping: "project" }],
    ["a rail tile", rowOf, "seen", { rail: true }],
  ];
  it.each(places)(
    "tells of %s the pointer rests on, and that it left",
    (_, find, id, over) => {
      const on = warmer();
      renderSidebar({ sessions: withKid, selectedId: "kid", ...on, ...over });
      const el = find();
      fireEvent.mouseEnter(el);
      wait(59);
      fireEvent.mouseLeave(el);
      wait(1000);
      expect(on.onWarm).not.toHaveBeenCalled();
      expect(on.onWarmCancel).not.toHaveBeenCalled();
      fireEvent.mouseEnter(el);
      wait(60);
      expect(told(on.onWarm)).toEqual([id]);
      fireEvent.mouseLeave(el);
      expect(told(on.onWarmCancel)).toEqual([id]);
    },
  );

  it.each(places)("tells of %s pressed at once", (_, find, id, over) => {
    const on = warmer();
    renderSidebar({ sessions: withKid, selectedId: "kid", ...on, ...over });
    fireEvent.mouseEnter(find());
    fireEvent.pointerDown(find());
    expect(told(on.onWarm)).toEqual([id]);
    // The rest it began is over with it.
    wait(1000);
    expect(on.onWarm).toHaveBeenCalledTimes(1);
  });

  it.each(places)(
    "tells that %s was left when its press became a scroll",
    (_, find, id, over) => {
      const on = warmer();
      renderSidebar({ sessions: withKid, selectedId: "kid", ...on, ...over });
      fireEvent.pointerDown(find());
      expect(on.onWarmCancel).not.toHaveBeenCalled();
      fireEvent.pointerCancel(find());
      expect(told(on.onWarmCancel)).toEqual([id]);
    },
  );

  it("tells of a row the keyboard came to, not of a focus given back", () => {
    const on = warmer();
    renderSidebar({ selectedId: "seen", ...on });
    const el = rowOf();
    const matches = vi.spyOn(el, "matches").mockReturnValue(false);
    fireEvent.focus(el);
    wait(1000);
    expect(on.onWarm).not.toHaveBeenCalled();
    matches.mockReturnValue(true);
    fireEvent.focus(el);
    wait(60);
    expect(told(on.onWarm)).toEqual(["seen"]);
    fireEvent.blur(el);
    expect(told(on.onWarmCancel)).toEqual(["seen"]);
  });

  it("tells nobody without a listener, one that comes hears the next", () => {
    const { update } = renderSidebar({ selectedId: "seen" });
    fireEvent.pointerDown(rowOf());
    fireEvent.mouseEnter(rowOf());
    wait(1000);
    fireEvent.mouseLeave(rowOf());
    const on = warmer();
    update(on);
    expect(on.onWarmCancel).not.toHaveBeenCalled();
    fireEvent.pointerDown(rowOf());
    expect(told(on.onWarm)).toEqual(["seen"]);
  });
});
