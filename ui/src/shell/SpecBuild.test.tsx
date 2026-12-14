import {
  act,
  fireEvent,
  render,
  screen,
  waitFor,
  within,
} from "@testing-library/react";

import * as api from "../api";
import type { AgentCatalog, Course, SessionSummary } from "../api/types.gen";
import { FakeEventSource } from "../test/fakeEventSource";
import { mk } from "../test/flowEvents";
import { OpenSession } from "../timeline/SessionLink";
import { SessionView } from "./SessionView";

vi.mock("../api", { spy: true });

// A spec session's course: the plan approved, its check done.
const course: Course = {
  steps: [
    { id: "plan", state: "done", round: 1, version: 2 },
    { id: "plan_check", state: "done", round: 1, read: 2 },
  ],
  spans: [
    {
      step: "plan",
      seq: 1,
      at: "2026-12-12T14:00:00Z",
      end: "2026-12-12T14:30:00Z",
    },
    {
      step: "plan_check",
      seq: 4,
      at: "2026-12-12T14:20:00Z",
      end: "2026-12-12T14:30:00Z",
    },
  ],
};

const catalog: AgentCatalog = {
  providers: [
    {
      provider: "claude",
      available: true,
      models: [
        { id: "claude-opus", label: "Opus 5.5", spec: true },
        { id: "claude-haiku", label: "Haiku 5.5" },
      ],
    },
  ],
  modes: ["plan", "auto"],
} as AgentCatalog;

const base = {
  projectId: "p1",
  title: "Usage limits",
  provider: "claude",
  model: "claude-opus",
  mode: "plan",
  modeCap: "plan",
  kind: "spec",
  status: "idle",
  unseen: false,
  repos: ["loom"],
  branch: "flow/limits",
  lastActivityAt: "2026-12-12T14:30:00Z",
  createdAt: "2026-12-12T14:00:00Z",
  course,
} as unknown as SessionSummary;

// Its own id per test: the stream's state outlives a test's mount.
let n = 0;
const spec = (more: Partial<SessionSummary> = {}): SessionSummary => ({
  ...base,
  id: `spec${++n}`,
  specApprovedAt: "2026-12-12T14:35:00Z",
  ...more,
});

const notFound = () =>
  Promise.resolve(
    new Response(JSON.stringify({ code: "not_found" }), { status: 404 }),
  );

function mount(
  s: SessionSummary,
  more: Partial<Parameters<typeof SessionView>[0]> = {},
  open: (id: string) => void = vi.fn(),
) {
  const view = render(
    <OpenSession.Provider value={open}>
      <SessionView
        session={s}
        sandbox={{ state: "warm" }}
        EventSource={FakeEventSource}
        catalog={catalog}
        {...more}
      />
    </OpenSession.Provider>,
  );
  const es = FakeEventSource.forUrl(`/api/sessions/${s.id}/events`)[0];
  act(() => {
    es.open();
    es.emit(
      "flow",
      mk(
        "message.user",
        { messageId: "m1", text: "Plan the limits", origin: "user" },
        { seq: 1, ts: "2026-12-12T14:00:00Z" },
      ),
    );
    es.emit(
      "flow",
      mk("turn.started", { messageId: "m1" }, { seq: 2, turn: "t1" }),
    );
    es.emit(
      "flow",
      mk(
        "assistant.text",
        { blockId: "b1", text: "Here is the plan." },
        { seq: 3, turn: "t1" },
      ),
    );
    es.emit(
      "flow",
      mk(
        "assistant.text",
        { blockId: "b2", text: "The check found nothing." },
        { seq: 5, turn: "t1" },
      ),
    );
    es.emit(
      "flow",
      mk(
        "turn.ended",
        { outcome: "completed", durationMs: 1000 },
        { seq: 6, turn: "t1" },
      ),
    );
    es.caughtUp();
  });
  return { ...view, es };
}

const build = () => screen.queryByRole("button", { name: /^Build: / });

describe("a spec session's Build station", () => {
  beforeEach(() => {
    FakeEventSource.reset();
    vi.stubGlobal("fetch", vi.fn(notFound));
    vi.mocked(api.listPreviews).mockResolvedValue({ items: [] });
  });
  afterEach(() => {
    vi.unstubAllGlobals();
    vi.mocked(api.listPreviews).mockReset();
  });

  it("is not there before the approval", async () => {
    mount(spec({ specApprovedAt: undefined }));
    await screen.findByRole("button", { name: /^Plan check: / });
    expect(build()).toBeNull();
  });

  it("is not there while a plan waits", async () => {
    mount(spec({ status: "plan" }));
    await screen.findByRole("button", { name: /^Plan: / });
    expect(build()).toBeNull();
    expect(
      screen.queryByRole("group", { name: "Ways to build it" }),
    ).toBeNull();
  });

  it("offers two ways once approved, each a new session", async () => {
    mount(spec());
    const row = (await screen.findByRole("button", {
      name: "Build: Choose what builds it",
    })) as HTMLElement;
    expect(row).toHaveAttribute("aria-expanded", "true");
    const ways = screen.getByRole("group", { name: "Ways to build it" });
    expect(within(ways).getByText("New session, simple")).toBeVisible();
    expect(within(ways).getByText("New session, orchestrated")).toBeVisible();
    expect(within(ways).getAllByRole("button")).toHaveLength(2);
  });

  it("starts a new session on this spec", async () => {
    const onBuild = vi.fn();
    const s = spec();
    mount(s, { onBuild });
    fireEvent.click(
      await screen.findByRole("button", {
        name: "Start: New session, orchestrated",
      }),
    );
    expect(onBuild).toHaveBeenLastCalledWith(s.id, "orchestrated");
    fireEvent.click(
      screen.getByRole("button", { name: "Start: New session, simple" }),
    );
    expect(onBuild).toHaveBeenLastCalledWith(s.id, "simple");
  });

  it("keeps a spec composer once approved, the header naming its version", async () => {
    const { container } = mount(spec());
    await screen.findByRole("button", { name: /^Build: / });
    expect(container.querySelector(".pick-kind")).toHaveTextContent("Spec");
    expect(container.querySelector(".hdr .spec-mark")).toHaveTextContent(
      /^Spec v2\s·\sapproved$/,
    );
    // A middot beside the title takes an en space each side.
    const en = String.fromCharCode(0x2002);
    expect(container.querySelector(".hdr .spec-mark")?.textContent).toBe(
      `Spec v2${en}·${en}approved`,
    );
    expect(
      screen.queryByRole("button", { name: /^Permission mode/ }),
    ).toBeNull();
  });
});

describe("a built spec", () => {
  beforeEach(() => {
    FakeEventSource.reset();
    vi.stubGlobal("fetch", vi.fn(notFound));
    vi.mocked(api.listPreviews).mockResolvedValue({ items: [] });
  });
  afterEach(() => {
    vi.unstubAllGlobals();
    vi.mocked(api.listPreviews).mockReset();
  });

  const builder = {
    ...base,
    id: "b1",
    kind: "build",
    title: "Build the limits",
    status: "working",
  } as SessionSummary;

  it("is read-only: a bar in place of the composer, its build named", async () => {
    const open = vi.fn();
    const onRevise = vi.fn();
    const s = spec({ builtBy: "b1" });
    const { container } = mount(
      s,
      { links: { buildId: "b1", build: builder, superseded: false }, onRevise },
      open,
    );
    await screen.findByRole("button", {
      name: "Build: Built in Build the limits",
    });
    expect(
      screen.queryByRole("group", { name: "Ways to build it" }),
    ).toBeNull();
    expect(container.querySelector("textarea")).toBeNull();
    expect(container.querySelector(".pick-kind")).toBeNull();
    expect(
      screen.getByText("This spec is built. Talk to its build session."),
    ).toBeInTheDocument();
    expect(container.querySelector(".hdr .spec-mark")).toHaveTextContent(
      /^Spec v2\s·\sread-only$/,
    );
    fireEvent.click(screen.getByRole("button", { name: "Open the build" }));
    expect(open).toHaveBeenCalledWith("b1");
    fireEvent.click(
      screen.getByRole("button", { name: "Revise as a new spec" }),
    );
    expect(onRevise).toHaveBeenCalledWith(s.id);
  });

  it("keeps Stop on the read-only bar while a turn sent before the build runs", async () => {
    vi.mocked(api.interruptTurn).mockResolvedValue();
    const s = spec({ builtBy: "b1" });
    const { es } = mount(s, {
      links: { buildId: "b1", build: builder, superseded: false },
    });
    await screen.findByText("This spec is built. Talk to its build session.");
    const stop = { name: "Stop the running turn" };
    expect(screen.queryByRole("button", stop)).toBeNull();
    act(() => {
      es.emit(
        "flow",
        mk(
          "message.user",
          { messageId: "m2", text: "One more thing", origin: "user" },
          { seq: 7 },
        ),
      );
      es.emit(
        "flow",
        mk("turn.started", { messageId: "m2" }, { seq: 8, turn: "t2" }),
      );
    });
    fireEvent.click(await screen.findByRole("button", stop));
    expect(api.interruptTurn).toHaveBeenCalledWith(s.id);
    act(() => {
      es.emit(
        "flow",
        mk(
          "turn.ended",
          { outcome: "interrupted", durationMs: 1000 },
          { seq: 9, turn: "t2" },
        ),
      );
    });
    await waitFor(() => expect(screen.queryByRole("button", stop)).toBeNull());
  });

  it("opens the build's revision being written instead of a new one", async () => {
    const open = vi.fn();
    const onRevise = vi.fn();
    const revision = { ...base, id: "r1", revisionOf: "b1" } as SessionSummary;
    mount(
      spec({ builtBy: "b1" }),
      {
        links: {
          buildId: "b1",
          build: builder,
          openRevision: revision,
          superseded: false,
        },
        onRevise,
      },
      open,
    );
    fireEvent.click(
      await screen.findByRole("button", { name: "Open the revision" }),
    );
    expect(open).toHaveBeenCalledWith("r1");
    expect(onRevise).not.toHaveBeenCalled();
  });

  it("says when a later revision holds", async () => {
    mount(spec({ builtBy: "b1" }), {
      links: { buildId: "b1", build: builder, superseded: true },
    });
    expect(
      await screen.findByText(
        "This spec is superseded by a later revision. Talk to its build session.",
      ),
    ).toBeInTheDocument();
  });
});

describe("a revision", () => {
  beforeEach(() => {
    FakeEventSource.reset();
    vi.stubGlobal("fetch", vi.fn(notFound));
    vi.mocked(api.listPreviews).mockResolvedValue({ items: [] });
  });
  afterEach(() => {
    vi.unstubAllGlobals();
    vi.mocked(api.listPreviews).mockReset();
  });

  it("goes to its build when approved: no choice, its composer kept", async () => {
    const { container } = mount(spec({ revisionOf: "b1" }), {
      links: { buildId: "b1", superseded: false },
    });
    const row = await screen.findByRole("button", {
      name: "Build: Will be sent to the build session when approved",
    });
    expect(row.closest("li")).toHaveClass("pending");
    expect(
      screen.queryByRole("group", { name: "Ways to build it" }),
    ).toBeNull();
    expect(container.querySelector("textarea")).not.toBeNull();
    expect(container.querySelector(".hdr .spec-mark")).toHaveTextContent(
      "Revision v2",
    );
  });

  it("is read-only once sent", async () => {
    const { container } = mount(
      spec({ revisionOf: "b1", revisionSentAt: "2026-12-12T14:40:00Z" }),
      { links: { buildId: "b1", superseded: false } },
    );
    const row = await screen.findByRole("button", {
      name: "Build: Sent to the build session",
    });
    expect(row.closest("li")).toHaveClass("done");
    expect(container.querySelector("textarea")).toBeNull();
    expect(
      screen.getByRole("button", { name: "Open the build" }),
    ).toBeInTheDocument();
  });
});
