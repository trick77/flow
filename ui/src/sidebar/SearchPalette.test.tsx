import { act, fireEvent, render, screen, within } from "@testing-library/react";

import type { Project, SessionSummary } from "../api/types.gen";
import { formatDateTime, formatNumber } from "../i18n/format";
import { resources } from "../i18n/resources";
import { json, routeFetch } from "../test/routeFetch";
import { SearchPalette } from "./SearchPalette";
import { Sidebar } from "./Sidebar";

function s(
  id: string,
  title: string,
  at: string,
  over: Partial<SessionSummary> = {},
): SessionSummary {
  return {
    id,
    projectId: "p1",
    title,
    titlePending: false,
    provider: "claude",
    model: "m",
    mode: "auto",
    status: "idle",
    unseen: false,
    repos: [],
    branch: `flow/${id}`,
    backgroundTasks: 0,
    lastActivityAt: at,
    createdAt: at,
    ...over,
  };
}

const projects: Project[] = [
  {
    id: "p1",
    name: "riptide",
    repos: [],
    setup: { state: "none", repos: [] },
    createdAt: "2026-11-01T00:00:00Z",
    defaultModel: "",
    mergeGuard: true,
  },
  {
    id: "p2",
    name: "harbor",
    repos: [],
    setup: { state: "none", repos: [] },
    createdAt: "2026-11-01T00:00:00Z",
    defaultModel: "",
    mergeGuard: true,
  },
];

const sessions = [
  s("a", "Fix flaky migration test", "2026-11-26T10:00:00Z", {
    status: "approval",
  }),
  s("b", "Persist sidebar width", "2026-11-27T10:00:00Z", {
    projectId: "p2",
    provider: "opencode",
    repos: ["harbor", "toolkit"],
  }),
  s("c", "Tidy imports", "2026-11-20T10:00:00Z", { branch: "fix/migration" }),
];

function palette(over: Partial<Parameters<typeof SearchPalette>[0]> = {}) {
  const onSelect = vi.fn();
  const onClose = vi.fn();
  render(
    <SearchPalette
      sessions={sessions}
      projects={projects}
      onSelect={onSelect}
      onClose={onClose}
      {...over}
    />,
  );
  return { onSelect, onClose };
}

const input = () => screen.getByRole("combobox", { name: "Search sessions" });
const options = () => screen.queryAllByRole("option");

describe("SearchPalette", () => {
  it("is a labelled modal dialog with the recent sessions first", () => {
    palette();
    const dialog = screen.getByRole("dialog", { name: "Search sessions" });
    expect(dialog).toHaveAttribute("aria-modal", "true");
    expect(input()).toHaveFocus();
    expect(screen.getByText("Recent sessions")).toBeInTheDocument();
    const opts = options();
    expect(opts.map((o) => o.textContent)).toEqual([
      expect.stringContaining("Persist sidebar width"),
      expect.stringContaining("Fix flaky migration test"),
      expect.stringContaining("Tidy imports"),
    ]);
    expect(opts[0]).toHaveAttribute("aria-selected", "true");
    expect(input()).toHaveAttribute("aria-activedescendant", opts[0].id);
    expect(within(opts[0]).getByText("HA")).toBeInTheDocument();
    expect(within(opts[0]).getByText("OpenCode")).toBeInTheDocument();
    expect(within(opts[1]).getByText("Approval")).toBeInTheDocument();
  });

  it("marks an orchestrated session by its composition, a standard one by its agent", () => {
    palette({
      sessions: [
        s("o", "Lead", "2026-11-27T10:00:00Z", {
          role: "orchestrator",
          composition: "orchestrated-opencode",
        }),
        s("w", "Worker", "2026-11-26T10:00:00Z", { role: "standard" }),
        s("c", "Chief", "2026-11-25T10:00:00Z", {
          role: "orchestrator",
          composition: "orchestrated",
        }),
      ],
    });
    const [lead, worker, chief] = options();
    expect(chief.querySelector(".prov-or")).toHaveTextContent(/^CC/);
    expect(within(lead).getByText("OR")).toHaveAttribute("aria-hidden", "true");
    const mixed = resources.en.common.agentOrchestrated;
    expect(lead.querySelector(".prov-or")).toHaveAttribute("title", mixed);
    expect(lead).toHaveAccessibleName(expect.stringContaining(mixed));
    expect(within(lead).queryByText("CC")).toBeNull();
    expect(within(worker).getByText("CC")).toBeInTheDocument();
    expect(within(worker).getByTitle("Claude Code")).toHaveClass("prov-cc");
  });

  it("shows a session branch without Flow's prefix, finds it by the full name", () => {
    palette();
    const branches = () =>
      Array.from(document.querySelectorAll(".pal-branch")).map(
        (b) => b.textContent,
      );
    expect(branches()).toEqual(["b", "a", "fix/migration"]);
    const titles = Array.from(document.querySelectorAll(".pal-branch")).map(
      (b) => b.getAttribute("title"),
    );
    expect(titles).toEqual(["flow/b", "flow/a", "fix/migration"]);
    fireEvent.change(input(), { target: { value: "flow/a" } });
    const opts = options();
    expect(opts).toHaveLength(1);
    expect(opts[0]).toHaveTextContent("Fix flaky migration test");
    expect(branches()).toEqual(["a"]);
  });

  it("shows no branch for a session without one", () => {
    palette({
      sessions: [
        s("n", "No repository", "2026-11-27T10:00:00Z", { branch: "" }),
        s("w", "With one", "2026-11-26T10:00:00Z"),
      ],
    });
    const [none, withBranch] = options().map((o) =>
      o.querySelector(".pal-sub"),
    );
    expect(none).toHaveTextContent(/^riptide$/);
    expect(none?.querySelector("svg, .pal-branch")).toBeNull();
    expect(withBranch?.querySelector("svg")).not.toBeNull();
    expect(withBranch?.querySelector(".pal-branch")).toHaveTextContent("w");
  });

  it("filters by every term, marks the matches and puts titles first", () => {
    palette();
    fireEvent.change(input(), { target: { value: "MIGRATION" } });
    expect(screen.getByText("2 matches")).toBeInTheDocument();
    const opts = options();
    expect(opts).toHaveLength(2);
    expect(opts[0]).toHaveTextContent("Fix flaky migration test");
    expect(opts[1]).toHaveTextContent("Tidy imports");
    const marks = opts[0].querySelectorAll("mark");
    expect(Array.from(marks).map((m) => m.textContent)).toEqual(["migration"]);
    expect(opts[1].querySelector("mark")?.textContent).toBe("migration");

    fireEvent.change(input(), { target: { value: "harbor width" } });
    expect(screen.getByText("1 match")).toBeInTheDocument();
    fireEvent.change(input(), { target: { value: "harbor nothing" } });
    expect(options()).toHaveLength(0);
    expect(screen.getByRole("status")).toHaveTextContent("No session matches.");
    expect(input()).not.toHaveAttribute("aria-activedescendant");
    expect(input()).toHaveAttribute("aria-expanded", "false");
  });

  it("shows a scratch project as a pill beside its badge, the match marked inside", () => {
    palette({
      projects: [
        ...projects,
        { ...projects[0], id: "ps", name: "scratch 2", kind: "scratch" },
      ],
      sessions: [
        ...sessions,
        s("d", "Try a regex", "2026-11-28T10:00:00Z", { projectId: "ps" }),
      ],
    });
    const row = options().find((o) => o.textContent?.includes("Try a regex"))!;
    const pill = row.querySelector(".pal-proj.kind-pill");
    expect(pill).toHaveTextContent(/^scratch$/);
    expect(pill).toHaveAttribute("title", "scratch 2");
    expect(row.querySelector(".mono-badge")).not.toBeNull();
    const plain = options().find((o) => o.textContent?.includes("Tidy"))!;
    expect(plain.querySelector(".kind-pill")).toBeNull();

    fireEvent.change(input(), { target: { value: "scr" } });
    const hit = options()[0];
    expect(hit).toHaveTextContent("Try a regex");
    expect(hit.querySelector(".pal-proj.kind-pill mark")).toHaveTextContent(
      "scr",
    );
  });

  it("searches a scratch session's project by the pill's word, not the hidden name", () => {
    const titles = () =>
      options().map((o) => o.querySelector(".pal-title")?.textContent);
    palette({
      projects: [
        ...projects,
        { ...projects[0], id: "ps", name: "scratch 2", kind: "scratch" },
        { ...projects[0], id: "pp", name: "playground", kind: "scratch" },
      ],
      sessions: [
        s("d", "Try a regex", "2026-11-28T10:00:00Z", { projectId: "ps" }),
        s("e", "Upgrade to v2", "2026-11-27T10:00:00Z"),
        s("f", "Sketch a parser", "2026-11-26T10:00:00Z", { projectId: "pp" }),
        s("g", "Replay the log", "2026-11-25T10:00:00Z"),
      ],
    });
    // The number is only in the tooltip: it finds the session that shows it.
    fireEvent.change(input(), { target: { value: "2" } });
    expect(titles()).toEqual(["Upgrade to v2"]);
    // A scratch project named without the kind is found by the kind, its
    // pill marked, and not by its name.
    fireEvent.change(input(), { target: { value: "scratch" } });
    expect(titles()).toEqual(["Try a regex", "Sketch a parser"]);
    const pill = options()[1].querySelector(".pal-proj.kind-pill");
    expect(pill).toHaveAttribute("title", "playground");
    expect(pill?.querySelector("mark")).toHaveTextContent(/^scratch$/);
    fireEvent.change(input(), { target: { value: "play" } });
    expect(titles()).toEqual(["Replay the log"]);
  });

  it("finds a session by its recap and shows the matching part", () => {
    palette({
      sessions: [
        ...sessions,
        s("d", "Session tiles", "2026-11-25T10:00:00Z", {
          recap: "The rail tile shows the model but drops the effort level.",
        }),
      ],
    });
    // Nothing in a recap: no third line.
    fireEvent.change(input(), { target: { value: "migration" } });
    expect(document.querySelector(".pal-recap")).toBeNull();

    fireEvent.change(input(), { target: { value: "tiles effort" } });
    const [opt] = options();
    expect(options()).toHaveLength(1);
    const line = opt.querySelector(".pal-recap")!;
    expect(line).toHaveTextContent(
      "The rail tile shows the model but drops the effort level.",
    );
    expect(
      Array.from(line.querySelectorAll("mark"), (m) => m.textContent),
    ).toEqual(["effort"]);

    // Matched by its title only: no third line.
    fireEvent.change(input(), { target: { value: "tiles" } });
    expect(options()[0].querySelector(".pal-recap")).toBeNull();
  });

  it("shortens the recap line on a narrow screen", () => {
    const recap =
      "alpha beta gamma delta epsilon zeta eta theta iota kappa lambda mu nu xi omicron pi rho sigma tau upsilon phi chi psi omega one two three four five six seven eight nine ten eleven twelve";
    const list = [s("g", "Greek", "2026-11-25T10:00:00Z", { recap })];
    const line = () => document.querySelector(".pal-recap")?.textContent ?? "";
    vi.stubGlobal("matchMedia", (q: string) => ({
      matches: q === "(max-width: 900px)",
      addEventListener: () => {},
      removeEventListener: () => {},
    }));
    try {
      palette({ sessions: list });
      fireEvent.change(input(), { target: { value: "omega" } });
      expect(line().length).toBeLessThanOrEqual(80 + 4);
      expect(line()).toContain("omega");
    } finally {
      vi.unstubAllGlobals();
    }
  });

  it("finds projects to start a session in, ones without sessions too", () => {
    const onNewSession = vi.fn();
    const withEmpty = [
      ...projects,
      { ...projects[0], id: "p3", name: "ovh-restock" },
    ];
    const { onClose, onSelect } = palette({
      projects: withEmpty,
      onNewSession,
    });
    // No query: sessions only.
    expect(screen.queryByText("Projects")).not.toBeInTheDocument();
    fireEvent.change(input(), { target: { value: "ovh" } });
    expect(screen.queryByText("No session matches.")).not.toBeInTheDocument();
    const opt = screen.getByRole("option", {
      name: "New session in ovh-restock",
    });
    expect(opt.querySelector("mark")?.textContent).toBe("ovh");
    expect(opt).toHaveAttribute("aria-selected", "true");
    fireEvent.keyDown(input(), { key: "Enter" });
    expect(onNewSession).toHaveBeenCalledWith("p3");
    expect(onSelect).not.toHaveBeenCalled();
    expect(onClose).toHaveBeenCalled();
  });

  it("lists sessions then matching projects, arrows over both", () => {
    const onNewSession = vi.fn();
    palette({ onNewSession });
    fireEvent.change(input(), { target: { value: "harbor" } });
    const opts = options();
    expect(opts).toHaveLength(2);
    expect(opts[0]).toHaveTextContent("Persist sidebar width");
    expect(opts[1]).toHaveAccessibleName("New session in harbor");
    fireEvent.keyDown(input(), { key: "ArrowDown" });
    expect(opts[1]).toHaveAttribute("aria-selected", "true");
    fireEvent.click(opts[1]);
    expect(onNewSession).toHaveBeenCalledWith("p2");
  });

  it("lists every project while there is no session", () => {
    palette({ sessions: [], onNewSession: vi.fn() });
    expect(screen.getByRole("status")).toHaveTextContent("No sessions yet.");
    expect(options().map((o) => o.getAttribute("aria-label"))).toEqual([
      "New session in riptide",
      "New session in harbor",
    ]);
  });

  it("counts every match when it lists only the first ones", () => {
    const many = Array.from({ length: 1203 }, (_, i) =>
      s(`m${i}`, `flow task ${i}`, "2026-11-01T00:00:00Z"),
    );
    palette({ sessions: many });
    fireEvent.change(input(), { target: { value: "flow" } });
    expect(
      screen.getByText(`First 50 of ${formatNumber(1203)} matches`),
    ).toBeInTheDocument();
    expect(options()).toHaveLength(50);
  });

  it("moves with the arrows, wraps, and opens with Enter", () => {
    const { onSelect, onClose } = palette();
    fireEvent.keyDown(input(), { key: "ArrowDown" });
    expect(options()[1]).toHaveAttribute("aria-selected", "true");
    fireEvent.keyDown(input(), { key: "ArrowUp" });
    fireEvent.keyDown(input(), { key: "ArrowUp" });
    expect(options()[2]).toHaveAttribute("aria-selected", "true");
    fireEvent.keyDown(input(), { key: "ArrowDown" });
    expect(options()[0]).toHaveAttribute("aria-selected", "true");
    fireEvent.keyDown(input(), { key: "ArrowDown" });
    fireEvent.keyDown(input(), { key: "Enter" });
    expect(onSelect).toHaveBeenCalledWith("a");
    expect(onClose).toHaveBeenCalled();
  });

  it("does nothing on arrows or Enter without results", () => {
    const { onSelect } = palette({ sessions: [] });
    expect(screen.getByRole("status")).toHaveTextContent("No sessions yet.");
    fireEvent.keyDown(input(), { key: "ArrowDown" });
    fireEvent.keyDown(input(), { key: "Enter" });
    expect(onSelect).not.toHaveBeenCalled();
  });

  it("opens a session on click and follows the pointer", () => {
    const { onSelect } = palette();
    fireEvent.mouseMove(options()[2]);
    expect(options()[2]).toHaveAttribute("aria-selected", "true");
    fireEvent.click(options()[1]);
    expect(onSelect).toHaveBeenCalledWith("a");
  });

  it("closes on Escape and on a click beside it, not inside", () => {
    const { onClose } = palette();
    fireEvent.mouseDown(screen.getByRole("dialog"));
    expect(onClose).not.toHaveBeenCalled();
    fireEvent.mouseDown(screen.getByRole("dialog").parentElement!);
    expect(onClose).toHaveBeenCalledTimes(1);
    fireEvent.keyDown(input(), { key: "Escape" });
    expect(onClose).toHaveBeenCalledTimes(2);
  });

  it("keeps focus in the input on a click inside the dialog", () => {
    palette();
    // fireEvent returns false when the default (moving focus) is prevented.
    expect(fireEvent.mouseDown(screen.getByText("Recent sessions"))).toBe(
      false,
    );
    expect(fireEvent.mouseDown(screen.getByText("Esc"))).toBe(false);
    expect(fireEvent.mouseDown(options()[0])).toBe(false);
    expect(fireEvent.mouseDown(input())).toBe(true);
  });

  it("keeps Tab inside the dialog", () => {
    palette();
    fireEvent.keyDown(input(), { key: "Tab" });
    expect(input()).toHaveFocus();
    fireEvent.keyDown(input(), { key: "Tab", shiftKey: true });
    expect(input()).toHaveFocus();
  });

  it("sizes the list to its content, clamped to 60% of the viewport", () => {
    const measure = vi.fn(() => 300);
    palette({ measure });
    const body = document.querySelector<HTMLElement>(".pal-body")!;
    expect(body.style.height).toBe("300px");
    measure.mockReturnValue(5000);
    fireEvent.change(input(), { target: { value: "i" } });
    expect(body.style.height).toBe(`${Math.round(window.innerHeight * 0.6)}px`);
    measure.mockReturnValue(120);
    fireEvent(window, new Event("resize"));
    expect(body.style.height).toBe("120px");
  });
});

describe("SearchPalette archived", () => {
  afterEach(() => vi.unstubAllGlobals());

  const gone = (
    id: string,
    title: string,
    over: Partial<SessionSummary> = {},
  ) =>
    s(id, title, "2026-11-10T10:00:00Z", {
      archivedAt: "2026-11-12T09:30:00Z",
      status: "done",
      ...over,
    });

  // Lets the archived list's answer land.
  const settle = () => act(() => Promise.resolve());

  it("lists archived matches after the sessions, before the projects, and opens the archived page at one", async () => {
    const calls = routeFetch({
      "GET /api/sessions": json(200, {
        items: [
          gone("x", "Old migration rewrite"),
          gone("y", "Unrelated", { recap: "Moved the migration runner." }),
        ],
      }),
    });
    const onOpenArchived = vi.fn();
    const { onClose } = palette({ onOpenArchived, onNewSession: vi.fn() });
    await settle();
    // Without a query the archived sessions stay out, not even asked for.
    expect(calls).toHaveLength(0);
    expect(options()).toHaveLength(3);

    fireEvent.change(input(), { target: { value: "migration" } });
    await settle();
    expect(calls.map((c) => c.url)).toEqual(["/api/sessions?archived=true"]);
    const opts = options();
    expect(opts.map((o) => o.querySelector(".pal-title")?.textContent)).toEqual(
      [
        "Fix flaky migration test",
        "Tidy imports",
        "Old migration rewrite",
        "Unrelated",
      ],
    );
    expect(screen.getByText("Archived")).toBeInTheDocument();
    expect(opts[2]).toHaveTextContent(
      `Archived ${formatDateTime(new Date("2026-11-12T09:30:00Z"))}`,
    );
    // Found by its recap: the snippet shows it.
    expect(opts[3].querySelector(".pal-recap")).toHaveTextContent(
      "Moved the migration runner.",
    );

    fireEvent.keyDown(input(), { key: "ArrowDown" });
    fireEvent.keyDown(input(), { key: "ArrowDown" });
    fireEvent.keyDown(input(), { key: "ArrowDown" });
    expect(input()).toHaveAttribute("aria-activedescendant", opts[3].id);
    fireEvent.keyDown(input(), { key: "Enter" });
    expect(onOpenArchived).toHaveBeenCalledWith("migration", "y");
    expect(onClose).toHaveBeenCalled();
  });

  it("shows no branch for an archived match without one", async () => {
    routeFetch({
      "GET /api/sessions": json(200, {
        items: [
          gone("x", "Zebra none", { branch: "" }),
          gone("y", "Zebra with"),
        ],
      }),
    });
    palette({ onOpenArchived: vi.fn() });
    fireEvent.change(input(), { target: { value: "zebra" } });
    await settle();
    const sub = (title: string) =>
      options()
        .find((o) => o.textContent?.includes(title))
        ?.querySelector(".pal-sub");
    expect(sub("Zebra none")).toHaveTextContent(/^riptide$/);
    expect(sub("Zebra none")?.querySelector("svg, .pal-branch")).toBeNull();
    expect(sub("Zebra with")?.querySelector("svg")).not.toBeNull();
    expect(sub("Zebra with")?.querySelector(".pal-branch")).not.toBeNull();
  });

  it("puts the projects after the archived matches", async () => {
    routeFetch({
      "GET /api/sessions": json(200, { items: [gone("x", "harbor notes")] }),
    });
    const onNewSession = vi.fn();
    palette({ onOpenArchived: vi.fn(), onNewSession });
    fireEvent.change(input(), { target: { value: "harbor" } });
    await settle();
    const titles = options().map(
      (o) => o.querySelector(".pal-title")?.textContent,
    );
    // The harbor session, the archived one, then the harbor project.
    expect(titles).toEqual(["Persist sidebar width", "harbor notes", "harbor"]);
  });

  it("lists the first archived matches and one more option for the rest", async () => {
    routeFetch({
      "GET /api/sessions": json(200, {
        items: Array.from({ length: 11 }, (_, i) => gone(`g${i}`, `Gone ${i}`)),
      }),
    });
    const onOpenArchived = vi.fn();
    palette({ onOpenArchived });
    fireEvent.change(input(), { target: { value: "gone" } });
    await settle();
    const opts = options();
    expect(opts).toHaveLength(9);
    expect(opts[8]).toHaveTextContent("3 more in Archived");
    fireEvent.click(opts[8]);
    expect(onOpenArchived).toHaveBeenCalledWith("gone", undefined);
  });

  it("lists no archived session when the list fails", async () => {
    const calls = routeFetch({ "GET /api/sessions": json(500, {}) });
    palette({ onOpenArchived: vi.fn() });
    fireEvent.change(input(), { target: { value: "zzz" } });
    await settle();
    expect(screen.getByText("No session matches.")).toBeInTheDocument();
    expect(screen.queryByText("Archived")).toBeNull();
    expect(calls).toHaveLength(1);
  });

  it("asks for no archived sessions without onOpenArchived", async () => {
    const calls = routeFetch({});
    palette();
    fireEvent.change(input(), { target: { value: "migration" } });
    await settle();
    expect(calls).toHaveLength(0);
  });

  it("keeps the active option when the archived matches arrive", async () => {
    let answer: (r: Response) => void = () => {};
    routeFetch({
      "GET /api/sessions": () =>
        new Promise<Response>((r) => {
          answer = r;
        }) as unknown as Response,
    });
    const onNewSession = vi.fn();
    const onOpenArchived = vi.fn();
    palette({ onOpenArchived, onNewSession });
    fireEvent.change(input(), { target: { value: "harbor" } });
    fireEvent.keyDown(input(), { key: "ArrowDown" });
    // The harbor project is active, then the archived match lands above it.
    await act(async () => {
      answer(json(200, { items: [gone("x", "harbor notes")] }));
    });
    await settle();
    expect(options()).toHaveLength(3);
    fireEvent.keyDown(input(), { key: "Enter" });
    expect(onNewSession).toHaveBeenCalledWith("p2");
    expect(onOpenArchived).not.toHaveBeenCalled();
  });

  it("finds an archived session of a gone project as Other, as the archived page does", async () => {
    routeFetch({
      "GET /api/sessions": json(200, {
        items: [gone("x", "Lost work", { projectId: "gone" })],
      }),
    });
    palette({ onOpenArchived: vi.fn() });
    fireEvent.change(input(), { target: { value: "other" } });
    await settle();
    const [hit] = options();
    expect(hit).toHaveTextContent("Lost work");
    expect(hit.querySelector(".pal-proj")).toHaveTextContent("Other");
  });
});

describe("Sidebar search", () => {
  function sidebar() {
    const onSelect = vi.fn();
    render(
      <>
        <button type="button">elsewhere</button>
        <Sidebar
          sessions={sessions}
          projects={projects}
          onSelect={onSelect}
          loaded
          error={null}
        />
      </>,
    );
    return { onSelect };
  }

  it("opens from the button and gives focus back to it", () => {
    const { onSelect } = sidebar();
    const button = screen.getByRole("button", { name: "Search sessions" });
    button.focus();
    fireEvent.click(button);
    expect(input()).toHaveFocus();
    fireEvent.change(input(), { target: { value: "tidy" } });
    fireEvent.keyDown(input(), { key: "Enter" });
    expect(onSelect).toHaveBeenCalledWith("c");
    expect(screen.queryByRole("dialog")).not.toBeInTheDocument();
    expect(button).toHaveFocus();
  });

  it("opens and closes with Cmd+K or Ctrl+K from anywhere", () => {
    sidebar();
    const elsewhere = screen.getByRole("button", { name: "elsewhere" });
    elsewhere.focus();
    fireEvent.keyDown(elsewhere, { key: "k", metaKey: true });
    expect(screen.getByRole("dialog")).toBeInTheDocument();
    fireEvent.keyDown(input(), { key: "k", ctrlKey: true });
    expect(screen.queryByRole("dialog")).not.toBeInTheDocument();
    expect(elsewhere).toHaveFocus();
    fireEvent.keyDown(elsewhere, { key: "k" });
    expect(screen.queryByRole("dialog")).not.toBeInTheDocument();
  });

  it("ignores the repeats of a held shortcut", () => {
    sidebar();
    const elsewhere = screen.getByRole("button", { name: "elsewhere" });
    fireEvent.keyDown(elsewhere, { key: "k", metaKey: true });
    const repeat = new KeyboardEvent("keydown", {
      key: "k",
      metaKey: true,
      repeat: true,
      bubbles: true,
      cancelable: true,
    });
    expect(fireEvent(input(), repeat)).toBe(false);
    expect(fireEvent(input(), repeat)).toBe(false);
    expect(screen.getByRole("dialog")).toBeInTheDocument();
  });

  it("sets an unseen session's title in bold", () => {
    render(
      <Sidebar
        sessions={[{ ...sessions[2], unseen: true }, sessions[1]]}
        projects={projects}
        onSelect={vi.fn()}
        loaded
        error={null}
      />,
    );
    const unseen = screen.getByRole("button", { name: /Tidy imports/ });
    expect(unseen).toHaveClass("srow", "unseen");
    expect(unseen).toHaveAttribute("aria-description", "New activity");
    const seen = screen.getByRole("button", { name: /Persist sidebar/ });
    expect(seen).not.toHaveClass("unseen");
  });

  it("shows each row's project badge and agent pill", () => {
    sidebar();
    const row = screen.getByRole("button", { name: /Persist sidebar width/ });
    expect(within(row).getByText("HA")).toBeInTheDocument();
    expect(within(row).getByText("2 repos")).toBeInTheDocument();
    expect(within(row).getByText("OC")).toHaveAttribute("aria-hidden", "true");
    expect(within(row).getByTitle("OpenCode")).toHaveClass("prov-oc");
    const other = screen.getByRole("button", { name: /Fix flaky/ });
    expect(within(other).getByText("RI")).toBeInTheDocument();
    expect(within(other).queryByText(/repo/)).toBeNull();
    expect(within(other).getByTitle("Claude Code")).toHaveClass("prov-cc");
  });
});
