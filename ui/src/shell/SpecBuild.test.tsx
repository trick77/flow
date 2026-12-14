import {
  act,
  fireEvent,
  render,
  screen,
  waitFor,
  within,
} from "@testing-library/react";

import * as api from "../api";
import type {
  AgentCatalog,
  Course,
  Session,
  SessionSummary,
} from "../api/types.gen";
import { FakeEventSource } from "../test/fakeEventSource";
import { mk } from "../test/flowEvents";
import { OpenSession } from "../timeline/SessionLink";
import { SessionView } from "./SessionView";

vi.mock("../api", { spy: true });

const SEP = " · ";

// A spec session's frozen course: the plan approved, its check done.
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
) {
  const view = render(
    <OpenSession.Provider value={vi.fn()}>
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
    vi.mocked(api.updateSession).mockReset();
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
    expect(screen.queryByRole("button", { name: "Continue here" })).toBeNull();
  });

  it("offers three ways once approved, the continue as the one accent", async () => {
    mount(spec());
    const row = (await screen.findByRole("button", {
      name: "Build: Choose what builds it",
    })) as HTMLElement;
    expect(row).toHaveAttribute("aria-expanded", "true");
    const ways = screen.getByRole("group", { name: "Ways to build it" });
    // The text matcher reads en spaces as plain ones.
    expect(within(ways).getByText("In this session · Opus 5.5")).toBeVisible();
    expect(within(ways).getByText("New session, simple")).toBeVisible();
    expect(within(ways).getByText("New session, orchestrated")).toBeVisible();
    expect(
      within(ways).getByRole("button", { name: "Continue here" }),
    ).toHaveClass("btn", "primary");
    expect(ways.querySelectorAll(".btn.primary")).toHaveLength(1);
  });

  it("continues here with a mode change to auto", async () => {
    const onUpdated = vi.fn();
    const s = spec();
    vi.mocked(api.updateSession).mockResolvedValue({
      summary: {
        ...s,
        mode: "auto",
        modeCap: "auto",
        specContinuedAt: "2026-12-12T15:00:00Z",
      },
    } as Session);
    mount(s, { onUpdated });
    fireEvent.click(
      await screen.findByRole("button", { name: "Continue here" }),
    );
    // Continue here builds at once: no message to type first.
    expect(api.updateSession).toHaveBeenCalledWith(s.id, {
      mode: "auto",
      build: true,
    });
    await waitFor(() =>
      expect(onUpdated).toHaveBeenCalledWith({
        mode: "auto",
        modeCap: "auto",
        specContinuedAt: "2026-12-12T15:00:00Z",
      }),
    );
  });

  it("says why a continue failed", async () => {
    vi.mocked(api.updateSession).mockRejectedValue(new Error("down"));
    mount(spec());
    const go = await screen.findByRole("button", { name: "Continue here" });
    fireEvent.click(go);
    expect(await screen.findByRole("alert")).toHaveTextContent(
      "The session did not continue. Something went wrong on the server.",
    );
    expect(go).toBeEnabled();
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
    expect(onBuild).toHaveBeenCalledWith(s.id);
    fireEvent.click(
      screen.getByRole("button", { name: "Start: New session, simple" }),
    );
    expect(onBuild).toHaveBeenCalledTimes(2);
  });

  it("runs while a session built from the spec works, listing it, no choice, no pill", async () => {
    const s = spec();
    const built = {
      ...base,
      id: "b1",
      kind: "build",
      title: "Build the limits",
      status: "working",
      specId: s.id,
    } as SessionSummary;
    const { container } = mount(s, { builds: [built] });
    const row = await screen.findByRole("button", {
      name: "Build: Building in Build the limits",
    });
    expect(row).toHaveAttribute("aria-expanded", "true");
    expect(row.closest("li")).toHaveClass("running");
    expect(row.closest("li")).not.toHaveClass("st-wait");
    const list = screen.getByText("Built from this spec")
      .parentElement as HTMLElement;
    expect(
      within(list).getByRole("link", { name: "Build the limits" }),
    ).toHaveAttribute("href", "/session/b1");
    expect(within(list).getByText("Working")).toBeInTheDocument();
    expect(screen.queryByRole("button", { name: "Continue here" })).toBeNull();
    expect(container.querySelector(".spec-pill")).toBeNull();
  });

  it("is done once the build from the spec ended", async () => {
    const s = spec();
    const built = {
      ...base,
      id: "b1",
      kind: "build",
      title: "Build the limits",
      status: "done",
      specId: s.id,
    } as SessionSummary;
    mount(s, { builds: [built] });
    const row = await screen.findByRole("button", {
      name: "Build: Built in Build the limits",
    });
    expect(row.closest("li")).toHaveClass("done");
  });

  it("holds the build's items in the Build station once continued", async () => {
    const { container, es } = mount(
      spec({
        mode: "auto",
        modeCap: "auto",
        specContinuedAt: "2026-12-12T15:00:00Z",
      }),
    );
    act(() => {
      es.emit(
        "flow",
        mk(
          "message.user",
          { messageId: "m2", text: "Build it here", origin: "user" },
          { seq: 7, ts: "2026-12-12T15:01:00Z" },
        ),
      );
      es.emit(
        "flow",
        mk("turn.started", { messageId: "m2" }, { seq: 8, turn: "t2" }),
      );
      es.emit(
        "flow",
        mk(
          "assistant.text",
          { blockId: "b3", text: "Starting with the migration." },
          { seq: 9, turn: "t2" },
        ),
      );
    });
    const said = await screen.findByText("Starting with the migration.");
    const row = screen.getByRole("button", {
      name: `Build: In this session${SEP}Opus 5.5`,
    });
    expect(row).toHaveAttribute("aria-expanded", "true");
    const li = row.closest("li") as HTMLElement;
    expect(li).not.toHaveClass("st-wait");
    // The spec's stations stay closed above the build.
    expect(
      screen.getByRole("button", { name: /^Plan check: / }),
    ).toHaveAttribute("aria-expanded", "false");
    expect(li).toContainElement(said);
    expect(within(li).getByText("Build it here")).toBeInTheDocument();
    expect(container.querySelector(".st-thread")).toBeNull();
    // Continued, the header drops the pill.
    expect(container.querySelector(".spec-pill")).toBeNull();
    // A build composer: the mode picker is back, no Spec label.
    expect(
      screen.getByRole("button", { name: "Permission mode: Auto" }),
    ).toBeInTheDocument();
    expect(container.querySelector(".pick-kind")).toBeNull();
  });

  it("keeps a spec composer before the continue", async () => {
    const { container } = mount(spec());
    await screen.findByRole("button", { name: /^Build: / });
    expect(container.querySelector(".pick-kind")).toHaveTextContent("Spec");
    // Nothing builds it yet: the header keeps the pill.
    expect(container.querySelector(".spec-pill")).not.toBeNull();
    expect(
      screen.queryByRole("button", { name: /^Permission mode/ }),
    ).toBeNull();
  });
});
