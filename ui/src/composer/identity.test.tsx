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
  sandboxAutoUpdate: true,
};

const json = (status: number, body: unknown) =>
  new Response(JSON.stringify(body), { status });

it("identityMissing is true when name or email is empty, false before the profile is known", () => {
  expect(identityMissing(undefined)).toBe(false);
  expect(identityMissing(profile)).toBe(false);
  expect(identityMissing({ gitName: "Jan", gitEmail: "" })).toBe(true);
  expect(identityMissing({ gitName: " ", gitEmail: "jan@example.com" })).toBe(
    true,
  );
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

  function view() {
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
          mcpServerIds: [],
        },
      ],
      onCreated: vi.fn(),
      onOpenSettings: vi.fn(),
      onOpenProjects: vi.fn(),
      hidden: false,
    };
    render(<NewSession {...props} />);
    return { props };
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
});
