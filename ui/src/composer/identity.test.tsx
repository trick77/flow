import {
  act,
  fireEvent,
  render,
  renderHook,
  screen,
  waitFor,
} from "@testing-library/react";

import type { AgentCatalog, Profile } from "../api/types.gen";
import { resources } from "../i18n/resources";
import { resetCatalog } from "./catalog";
import {
  identityMissing,
  resetStartProfile,
  useStartProfile,
} from "./identity";
import { NewSession } from "./NewSession";

const en = resources.en.composer;

const catalog: AgentCatalog = {
  providers: [
    {
      provider: "claude",
      available: true,
      capabilities: {
        taskStop: true,
        taskStopInTurn: true,
        autoAsks: true,
        planApproval: true,
        steer: true,
      },
      claudeAuths: ["subscription_token"],
      models: [{ id: "claude-opus-5-5", label: "Opus 5.5" }],
      defaultModel: "claude-opus-5-5",
    },
  ],
  modes: ["plan", "auto"],
};

const profile: Profile = {
  gitName: "Jan",
  gitEmail: "jan@example.com",
  language: "en",
  formatLocale: "en-CH",
  timeZone: "Europe/Zurich",
  sidebarGrouping: "status",
  configSync: { state: "never" },
  claudeAttribution: false,
  agentLanguage: "auto",
  agentInstructions: "",
  defaultModel: "",
  notifyNeedsYou: true,
  notifyTurnDone: true,
  notifyTurnFailed: true,
  notifySystem: true,
};

const json = (status: number, body: unknown) =>
  new Response(JSON.stringify(body), { status });

describe("identityMissing", () => {
  it("is true when name or email is empty, false before the profile is known", () => {
    expect(identityMissing(undefined)).toBe(false);
    expect(identityMissing(profile)).toBe(false);
    expect(identityMissing({ gitName: "", gitEmail: "" })).toBe(true);
    expect(identityMissing({ gitName: "Jan", gitEmail: "" })).toBe(true);
    expect(identityMissing({ gitName: " ", gitEmail: "jan@example.com" })).toBe(
      true,
    );
  });
});

describe("useStartProfile", () => {
  const fetchMock = vi.fn<typeof fetch>();
  let answer: () => Response | Promise<Response>;

  beforeEach(() => {
    resetStartProfile();
    fetchMock.mockReset();
    vi.stubGlobal("fetch", fetchMock);
    fetchMock.mockImplementation(async (input) =>
      String(input) === "/api/profile"
        ? answer()
        : json(404, { code: "not_found" }),
    );
  });

  afterEach(() => {
    vi.unstubAllGlobals();
  });

  // pending answers the next profile read when its resolve is called.
  function pending() {
    let resolve: (r: Response) => void = () => {};
    const p = new Promise<Response>((r) => {
      resolve = r;
    });
    answer = () => p;
    return (r: Response) => act(async () => resolve(r));
  }

  function hook() {
    return renderHook(
      ({ hidden, rev }: { hidden: boolean; rev: number }) =>
        useStartProfile(hidden, rev),
      { initialProps: { hidden: false, rev: 0 } },
    );
  }

  it("reads the owner's default model", async () => {
    answer = () => json(200, { ...profile, defaultModel: "claude-haiku-5-5" });
    const { result } = hook();
    expect(result.current).toEqual({
      identityMissing: false,
      defaultModel: "",
      settled: false,
    });
    await waitFor(() =>
      expect(result.current).toEqual({
        identityMissing: false,
        defaultModel: "claude-haiku-5-5",
        settled: true,
      }),
    );
  });

  it("settles on a failed read, and again for each showing", async () => {
    answer = () => json(503, { code: "internal" });
    const { result, rerender } = hook();
    expect(result.current.settled).toBe(false);
    await waitFor(() => expect(result.current.settled).toBe(true));
    // A re-read while shown leaves it settled.
    const answerNow = pending();
    rerender({ hidden: false, rev: 1 });
    expect(result.current.settled).toBe(true);
    await answerNow(json(200, profile));
    rerender({ hidden: true, rev: 1 });
    expect(result.current.settled).toBe(false);
    const shownAgain = pending();
    rerender({ hidden: false, rev: 1 });
    expect(result.current.settled).toBe(false);
    await shownAgain(json(200, profile));
    expect(result.current.settled).toBe(true);
  });

  it("drops a superseded read that answers late", async () => {
    answer = () => json(200, { ...profile, defaultModel: "claude-opus-5-5" });
    const first = hook();
    await waitFor(() =>
      expect(first.result.current.defaultModel).toBe("claude-opus-5-5"),
    );
    // An older read answers after a newer one.
    const late = pending();
    first.rerender({ hidden: false, rev: 1 });
    answer = () => json(200, { ...profile, defaultModel: "claude-haiku-5-5" });
    first.rerender({ hidden: false, rev: 2 });
    await waitFor(() =>
      expect(first.result.current.defaultModel).toBe("claude-haiku-5-5"),
    );
    await late(json(200, { ...profile, defaultModel: "claude-opus-5-5" }));
    expect(first.result.current.defaultModel).toBe("claude-haiku-5-5");
    first.unmount();
    answer = () => new Promise<Response>(() => {});
    const second = hook();
    expect(second.result.current.defaultModel).toBe("claude-haiku-5-5");
  });

  it("keeps the default model while hidden, dropping the identity notice", async () => {
    answer = () =>
      json(200, { ...profile, gitEmail: "", defaultModel: "claude-haiku-5-5" });
    const { result, rerender } = hook();
    await waitFor(() =>
      expect(result.current).toEqual({
        identityMissing: true,
        defaultModel: "claude-haiku-5-5",
        settled: true,
      }),
    );
    rerender({ hidden: true, rev: 0 });
    expect(result.current).toEqual({
      identityMissing: false,
      defaultModel: "claude-haiku-5-5",
      settled: false,
    });
  });

  it("begins a later mount on the default model read before", async () => {
    answer = () => json(200, { ...profile, defaultModel: "claude-haiku-5-5" });
    const first = hook();
    await waitFor(() =>
      expect(first.result.current.defaultModel).toBe("claude-haiku-5-5"),
    );
    first.unmount();
    // The second mount's read has not answered yet.
    answer = () => new Promise<Response>(() => {});
    const second = hook();
    expect(second.result.current.defaultModel).toBe("claude-haiku-5-5");
  });

  it("keeps the earlier default model when a later mount's read fails", async () => {
    answer = () => json(200, { ...profile, defaultModel: "claude-haiku-5-5" });
    const first = hook();
    await waitFor(() =>
      expect(first.result.current.defaultModel).toBe("claude-haiku-5-5"),
    );
    first.unmount();
    answer = () => json(503, { code: "internal" });
    const second = hook();
    await act(async () => {});
    expect(
      fetchMock.mock.calls.filter(([u]) => String(u) === "/api/profile"),
    ).toHaveLength(2);
    expect(second.result.current.defaultModel).toBe("claude-haiku-5-5");
  });

  it("keeps the default model when a read again fails", async () => {
    answer = () => json(200, { ...profile, defaultModel: "claude-haiku-5-5" });
    const { result, rerender } = hook();
    await waitFor(() =>
      expect(result.current.defaultModel).toBe("claude-haiku-5-5"),
    );
    answer = () => json(503, { code: "internal" });
    rerender({ hidden: false, rev: 1 });
    await act(async () => {});
    expect(
      fetchMock.mock.calls.filter(([u]) => String(u) === "/api/profile"),
    ).toHaveLength(2);
    expect(result.current.defaultModel).toBe("claude-haiku-5-5");
    // The next good read corrects it.
    answer = () => json(200, profile);
    rerender({ hidden: false, rev: 2 });
    await waitFor(() => expect(result.current.defaultModel).toBe(""));
  });
});

describe("NewSession without a git identity", () => {
  const fetchMock = vi.fn<typeof fetch>();
  let answer: () => Response | Promise<Response>;

  beforeEach(() => {
    resetCatalog();
    resetStartProfile();
    window.localStorage.clear();
    fetchMock.mockReset();
    vi.stubGlobal("fetch", fetchMock);
    fetchMock.mockImplementation(async (input, init) => {
      const url = String(input);
      if (url === "/api/agents") return json(200, catalog);
      if (url === "/api/profile") return answer();
      if (url === "/api/sessions" && init?.method === "POST") {
        return json(201, {
          summary: { id: "s-new", projectId: "p1" },
          worktrees: [],
          dir: "/w",
          lastSeq: 0,
        });
      }
      return json(404, { code: "not_found" });
    });
  });

  afterEach(() => {
    vi.unstubAllGlobals();
  });

  function view(hidden = false) {
    const props = {
      projects: [
        {
          id: "p1",
          name: "riptide",
          repos: [
            { id: "r1", fullName: "dev/riptide", defaultBranch: "master" },
          ],
          setup: { state: "none" as const, repos: [] },
          createdAt: "2026-11-01T00:00:00Z",
          defaultModel: "",
          mergeGuard: true,
        },
      ],
      onCreated: vi.fn(),
      onOpenSettings: vi.fn(),
      onOpenProjects: vi.fn(),
      hidden,
    };
    const r = render(<NewSession {...props} />);
    return {
      props,
      rerender: (h: boolean, profileRev = 0) =>
        r.rerender(
          <NewSession {...props} hidden={h} profileRev={profileRev} />,
        ),
    };
  }

  // pending answers the next profile read when its resolve is called.
  function pending() {
    let resolve: (r: Response) => void = () => {};
    const p = new Promise<Response>((r) => {
      resolve = r;
    });
    answer = () => p;
    return (r: Response) => act(async () => resolve(r));
  }

  it("says commits will fail, links to the profile, and still starts", async () => {
    answer = () => json(200, { ...profile, gitEmail: "" });
    const { props } = view();
    const notice = await screen.findByText(en.noIdentity);
    expect(notice.closest(".start-notice")).toHaveAttribute("role", "status");
    fireEvent.click(screen.getByRole("button", { name: en.openProfile }));
    expect(props.onOpenSettings).toHaveBeenCalled();
    fireEvent.change(screen.getByLabelText(en.startPlaceholder), {
      target: { value: "Fix it" },
    });
    await act(async () => {
      fireEvent.keyDown(screen.getByLabelText(en.startPlaceholder), {
        key: "Enter",
      });
    });
    await waitFor(() => expect(props.onCreated).toHaveBeenCalled());
  });

  it("says nothing with both set, or when the profile cannot be read", async () => {
    answer = () => json(200, profile);
    view();
    await screen.findByLabelText(en.startPlaceholder);
    await act(async () => {});
    expect(screen.queryByText(en.noIdentity)).toBeNull();
    answer = () => json(503, { code: "internal" });
    view();
    await act(async () => {});
    expect(screen.queryByText(en.noIdentity)).toBeNull();
  });

  it("reads the profile again when it shows again: an identity set meanwhile clears the notice", async () => {
    answer = () => json(200, { ...profile, gitName: "" });
    const { rerender } = view();
    await screen.findByText(en.noIdentity);
    rerender(true);
    answer = () => json(200, profile);
    rerender(false);
    await waitFor(() => expect(screen.queryByText(en.noIdentity)).toBeNull());
  });

  it("shown again, says nothing until its own read answers", async () => {
    answer = () => json(200, { ...profile, gitEmail: "" });
    const { rerender } = view();
    await screen.findByText(en.noIdentity);
    rerender(true);
    const answerNow = pending();
    rerender(false);
    expect(screen.queryByText(en.noIdentity)).toBeNull();
    await answerNow(json(200, { ...profile, gitEmail: "" }));
    expect(screen.getByText(en.noIdentity)).toBeInTheDocument();
  });

  it("a failed read after a missing answer hides the notice", async () => {
    answer = () => json(200, { ...profile, gitEmail: "" });
    const { rerender } = view();
    await screen.findByText(en.noIdentity);
    answer = () => json(503, { code: "internal" });
    rerender(false, 1);
    await waitFor(() => expect(screen.queryByText(en.noIdentity)).toBeNull());
  });

  it("reads the profile again on profile.updated while it shows", async () => {
    answer = () => json(200, { ...profile, gitEmail: "" });
    const { rerender } = view();
    await screen.findByText(en.noIdentity);
    const reads = () =>
      fetchMock.mock.calls.filter(([u]) => String(u) === "/api/profile").length;
    const before = reads();
    answer = () => json(200, profile);
    rerender(false, 1);
    await waitFor(() => expect(screen.queryByText(en.noIdentity)).toBeNull());
    expect(reads()).toBe(before + 1);
  });
});
