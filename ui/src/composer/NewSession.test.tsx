import {
  act,
  cleanup,
  fireEvent,
  render,
  screen,
  waitFor,
  within,
} from "@testing-library/react";
import type { ReactNode } from "react";

import type { AgentCatalog, Profile, Project } from "../api/types.gen";
import { resources } from "../i18n/resources";
import { Notifications, resetNotices } from "../notify";
import { resetCatalog } from "./catalog";
import { resetStartProfile } from "./identity";
import { NewSession } from "./NewSession";
import { PREFS_KEY } from "./prefs";

// The start question splits around the project name's span; match the whole line.
const startQuestion = (project: string) => (_: string, el: Element | null) =>
  el?.tagName === "P" &&
  el.textContent === `What should we work on in ${project}?`;

const en = resources.en;
// The name of the orchestrated mode in which Claude implements too.
const claudeOnly = en.common.agentOrchestratedClaude;

// claudeModel matches the Claude model button's name, with or without the
// effort its menu offers.
const claudeModel = (label: string) =>
  new RegExp(
    `^Model: Claude Code, ${label.replace(/[.*+?^${}()|[\]\\]/g, "\\$&")}(, effort: .+)?$`,
  );

// pngBytes: size bytes that start as a PNG's do.
function pngBytes(size: number): Uint8Array<ArrayBuffer> {
  const b = new Uint8Array(Math.max(size, 8));
  b.set([0x89, 0x50, 0x4e, 0x47, 0x0d, 0x0a, 0x1a, 0x0a]);
  return b;
}
const PNG_SIG = pngBytes(8);

const projects: Project[] = [
  {
    id: "p1",
    name: "riptide",
    repos: [
      { id: "r1", fullName: "dev/riptide", defaultBranch: "master" },
      { id: "r2", fullName: "dev/riptide-docs", defaultBranch: "main" },
    ],
    setup: { state: "none", repos: [] },
    createdAt: "2026-11-01T00:00:00Z",
    defaultModel: "",
  },
  {
    id: "p2",
    name: "harbor",
    repos: [{ id: "r3", fullName: "dev/harbor", defaultBranch: "master" }],
    setup: { state: "none", repos: [] },
    createdAt: "2026-11-01T00:00:00Z",
    defaultModel: "",
  },
];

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
      models: [
        { id: "claude-opus-5-5", label: "Opus 5.5" },
        { id: "claude-haiku-5-5", label: "Haiku 5.5" },
      ],
      defaultModel: "claude-opus-5-5",
    },
    {
      provider: "opencode",
      available: false,
      capabilities: {
        taskStop: true,
        taskStopInTurn: false,
        autoAsks: false,
        planApproval: false,
        steer: false,
      },
      models: [{ id: "qwen", label: "Qwen3 Coder", via: "openrouter" }],
    },
  ],
  modes: ["plan", "accept_edits", "auto", "full_access"],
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

// withDefaults gives riptide (p1) and harbor (p2) these stored defaults.
const withDefaults = (p1: string, p2 = ""): Project[] => [
  { ...projects[0], defaultModel: p1 },
  { ...projects[1], defaultModel: p2 },
];

function json(status: number, body: unknown): Response {
  return new Response(JSON.stringify(body), { status });
}

// withNotices puts the app's notices beside the form: its failures show
// there.
const withNotices = (node: ReactNode) => (
  <>
    {node}
    <Notifications />
  </>
);

describe("NewSession", () => {
  const fetchMock = vi.fn<typeof fetch>();

  beforeEach(() => {
    resetCatalog();
    resetStartProfile();
    window.localStorage.clear();
    fetchMock.mockReset();
    vi.stubGlobal("fetch", fetchMock);
    vi.spyOn(crypto, "randomUUID").mockReturnValue(
      "0193a8f2-0000-7000-8000-000000000009",
    );
  });

  afterEach(() => {
    vi.unstubAllGlobals();
    vi.restoreAllMocks();
    act(() => resetNotices());
  });

  // ownerDefault, when set, is the owner's stored default model the profile
  // read answers with; unset, the profile cannot be read.
  let ownerDefault: string | undefined;
  // profileHold, when set, holds the profile read until it resolves.
  let profileHold: Promise<void> | undefined;
  beforeEach(() => {
    ownerDefault = undefined;
    profileHold = undefined;
  });

  function serve(cat: AgentCatalog | { code: string } = catalog, status = 200) {
    fetchMock.mockImplementation(async (input, init) => {
      const url = String(input);
      if (url === "/api/agents") return json(status, cat);
      if (url === "/api/profile") await profileHold;
      if (url === "/api/profile" && ownerDefault !== undefined) {
        return json(200, { ...profile, defaultModel: ownerDefault });
      }
      if (url === "/api/sessions" && init?.method === "POST") {
        const body = JSON.parse(String(init.body));
        return json(201, {
          summary: { id: "s-new", projectId: body.projectId },
          worktrees: [],
          dir: "/w",
          lastSeq: 0,
        });
      }
      return json(404, { code: "not_found" });
    });
  }

  // pickIn picks a project in the last view, as the sidebar's launcher does.
  let pickIn: (projectId: string) => void = () => {};
  function view(over: Partial<Parameters<typeof NewSession>[0]> = {}) {
    const props = {
      onCreated: vi.fn(),
      onOpenSettings: vi.fn(),
      onOpenProjects: vi.fn(),
    };
    const all = { projects, ...props, ...over };
    const r = render(withNotices(<NewSession {...all} />));
    let seq = 0;
    pickIn = (projectId) =>
      r.rerender(
        withNotices(<NewSession {...all} pick={{ projectId, seq: ++seq }} />),
      );
    return props;
  }

  type Props = Parameters<typeof NewSession>[0];
  function viewWithRerender(over: Partial<Props> = {}) {
    const props: Props = {
      projects,
      onCreated: vi.fn(),
      onOpenSettings: vi.fn(),
      onOpenProjects: vi.fn(),
      ...over,
    };
    const r = render(withNotices(<NewSession {...props} />));
    return {
      props,
      rerender: (p: Props) => r.rerender(withNotices(<NewSession {...p} />)),
    };
  }

  const box = () => screen.findByLabelText(en.composer.startPlaceholder);
  // The send button names the project: "Start in <project>".
  const startIn = (project: string) =>
    en.composer.startIn.replace("{{project}}", project);
  const startButton = () =>
    screen.getByRole("button", {
      name: (n) => n.startsWith(startIn("")),
    });
  const posted = () => {
    const call = fetchMock.mock.calls.find(
      ([url, init]) => url === "/api/sessions" && init?.method === "POST",
    );
    return call ? JSON.parse(String(call[1]?.body)) : undefined;
  };

  it("starts a session with every repository, the default model and Plan", async () => {
    serve();
    const props = view();
    fireEvent.change(await box(), { target: { value: "  Fix the test  " } });
    expect(
      screen.getByRole("heading", { level: 2, name: en.composer.newTitle }),
    ).toBeInTheDocument();
    expect(screen.getByText(startQuestion("riptide"))).toBeInTheDocument();
    expect(
      screen.getByText(startQuestion("riptide")).querySelector("span"),
    ).toHaveClass("empty-start__name");
    const repos = within(
      screen.getByRole("group", { name: en.composer.repos }),
    ).getAllByRole("checkbox");
    expect(repos).toHaveLength(2);
    repos.forEach((r) => expect(r).toBeChecked());
    expect(
      screen.getByRole("button", { name: "Model: Claude Code, Opus 5.5" }),
    ).toBeInTheDocument();
    expect(
      screen.getByRole("button", { name: "Permission mode: Plan" }),
    ).toBeInTheDocument();
    expect(
      screen.getByRole("button", { name: startIn("riptide") }),
    ).toBeInTheDocument();
    // The header names the project as text, no button.
    const crumb = document.querySelector(".hdr .crumb") as HTMLElement;
    expect(crumb).toHaveTextContent("riptide");
    expect(within(crumb).queryByRole("button")).toBeNull();

    fireEvent.keyDown(await box(), { key: "Enter" });
    await waitFor(() => expect(props.onCreated).toHaveBeenCalled());
    expect(posted()).toEqual({
      projectId: "p1",
      repoIds: ["r1", "r2"],
      provider: "claude",
      claudeAuth: "subscription_token",
      model: "claude-opus-5-5",
      mode: "plan",
      message: {
        clientId: "0193a8f2-0000-7000-8000-000000000009",
        text: "Fix the test",
      },
    });
    expect(props.onCreated.mock.calls[0][0].summary.id).toBe("s-new");
    // The mode is not remembered.
    expect(JSON.parse(window.localStorage.getItem(PREFS_KEY)!)).toEqual({
      projectId: "p1",
      provider: "claude",
      model: "claude-opus-5-5",
    });
  });

  it("shows the model and mode pickers in the row under the composer", async () => {
    serve();
    view();
    await box();
    const form = screen.getByRole("form", { name: en.composer.newTitle });
    const under = document.querySelector(".comp-under") as HTMLElement;
    expect(under).not.toBeNull();
    expect(form.contains(under)).toBe(false);
    expect(form.nextElementSibling).toBe(under);
    for (const name of [
      "Model: Claude Code, Opus 5.5",
      "Permission mode: Plan",
    ]) {
      const button = screen.getByRole("button", { name });
      expect(button.closest(".comp-under")).toBe(under);
      expect(button.closest(".comp-bar")).toBeNull();
    }
    const bar = form.querySelector(".comp-bar") as HTMLElement;
    expect(
      within(bar).getByRole("button", { name: startIn("riptide") }),
    ).toBeInTheDocument();
  });

  it("takes the picked project, repositories, model and mode", async () => {
    serve();
    const props = view({ currentProjectId: "p2" });
    await box();
    // The session on screen gives the project when nothing is remembered.
    expect(screen.getByText(startQuestion("harbor"))).toBeInTheDocument();
    expect(startButton()).toHaveTextContent(startIn("harbor"));
    // No project menu: the sidebar's launcher picks.
    expect(
      screen.queryByRole("button", { name: /^Project/ }),
    ).not.toBeInTheDocument();

    act(() => pickIn("p1"));
    // The send button follows the switch.
    expect(startButton()).toHaveTextContent(startIn("riptide"));
    expect(document.querySelector(".hdr .crumb")).toHaveTextContent("riptide");

    fireEvent.click(screen.getByRole("checkbox", { name: "dev/riptide-docs" }));
    fireEvent.click(screen.getByRole("button", { name: /^Model:/ }));
    const modelMenu = screen.getByRole("menu");
    expect(within(modelMenu).getByText("OpenCode")).toBeInTheDocument();
    expect(
      within(modelMenu).getByRole("menuitemradio", { name: /Qwen3 Coder/ }),
    ).toBeDisabled();
    fireEvent.click(
      within(modelMenu).getByRole("menuitemradio", { name: /Haiku 5.5/ }),
    );
    fireEvent.click(screen.getByRole("button", { name: /^Permission mode:/ }));
    const full = screen.getByRole("menuitemradio", { name: /Full access/ });
    expect(full).toHaveClass("warn");
    fireEvent.click(full);

    fireEvent.change(await box(), { target: { value: "Go" } });
    fireEvent.click(startButton());
    await waitFor(() => expect(props.onCreated).toHaveBeenCalled());
    expect(posted()).toMatchObject({
      projectId: "p1",
      repoIds: ["r1"],
      model: "claude-haiku-5-5",
      mode: "full_access",
    });

    // The next new session keeps the project and model, and starts in plan.
    cleanup();
    view();
    await box();
    expect(
      screen.getByRole("button", { name: "Model: Claude Code, Haiku 5.5" }),
    ).toBeInTheDocument();
    expect(
      screen.getByRole("button", { name: "Permission mode: Plan" }),
    ).toBeInTheDocument();
  });

  it("starts from what this browser used last, while it is still valid", async () => {
    window.localStorage.setItem(
      PREFS_KEY,
      JSON.stringify({
        projectId: "p2",
        model: "claude-haiku-5-5",
        mode: "full_access",
      }),
    );
    serve();
    view();
    await box();
    // Without a session on screen the remembered project applies.
    expect(startButton()).toHaveTextContent(startIn("harbor"));
    expect(
      screen.getByRole("button", { name: "Model: Claude Code, Haiku 5.5" }),
    ).toBeInTheDocument();
    // A mode an earlier version remembered does not apply: plan, always.
    expect(
      screen.getByRole("button", { name: "Permission mode: Plan" }),
    ).toBeInTheDocument();
  });

  const modelButton = (label: string) =>
    screen.findByRole("button", { name: claudeModel(label) });
  const profileRead = () =>
    waitFor(() =>
      expect(
        fetchMock.mock.calls.some(([u]) => String(u) === "/api/profile"),
      ).toBe(true),
    );
  const remember = (model: string) =>
    window.localStorage.setItem(PREFS_KEY, JSON.stringify({ model }));
  const switchProject = (projectId: string) => act(() => pickIn(projectId));

  it("begins with the project's default model over the owner's", async () => {
    ownerDefault = "claude-opus-5-5";
    serve();
    view({ projects: withDefaults("claude-haiku-5-5") });
    await box();
    await profileRead();
    await act(async () => {});
    expect(await modelButton("Haiku 5.5")).toBeInTheDocument();
  });

  it("begins with the owner's default model over the remembered one", async () => {
    remember("claude-haiku-5-5");
    ownerDefault = "claude-opus-5-5";
    serve();
    view();
    expect(await modelButton("Opus 5.5")).toBeInTheDocument();
  });

  it("begins with the remembered model when no default is stored", async () => {
    remember("claude-haiku-5-5");
    ownerDefault = "";
    serve();
    view();
    await box();
    await profileRead();
    await act(async () => {});
    expect(await modelButton("Haiku 5.5")).toBeInTheDocument();
  });

  // composed: Claude with efforts and an orchestrated composition of three
  // models, available or not.
  const composed = (available = true): AgentCatalog => ({
    ...catalog,
    providers: [
      {
        ...catalog.providers[0],
        models: [
          ...catalog.providers[0].models,
          { id: "claude-sonnet-5-5", label: "Sonnet 5.5" },
        ],
        efforts: ["low", "high", "xhigh"],
        defaultEffort: "default",
        compositions: [
          {
            id: "orchestrated",
            available,
            orchestrator: {
              name: "orchestrator",
              model: "claude-opus-5-5",
              effort: "high",
            },
            subagents: [
              { name: "explore", model: "claude-sonnet-5-5" },
              { name: "search", model: "claude-haiku-5-5" },
              {
                name: "implementation",
                model: "claude-opus-5-5",
                effort: "xhigh",
              },
            ],
          },
        ],
      },
      catalog.providers[1],
    ],
  });

  // fixedPlan is the read-only mode of an orchestrated start.
  const fixedPlan = () =>
    screen.getByRole("img", {
      name: `Permission mode: Plan. ${en.composer.orchestratedPlans}`,
    });
  // pickModel opens the model picker showing from and picks the option
  // named to.
  const pickModel = (from: string, to: RegExp) => {
    fireEvent.click(screen.getByRole("button", { name: claudeModel(from) }));
    fireEvent.click(
      within(screen.getByRole("menu")).getByRole("menuitemradio", {
        name: to,
      }),
    );
  };

  it("lists an orchestrated session with its models", async () => {
    ownerDefault = "";
    serve(composed());
    view();
    fireEvent.click(await modelButton("Opus 5.5"));
    const item = within(screen.getByRole("menu")).getByRole("menuitemradio", {
      name: new RegExp(claudeOnly),
    });
    expect(item).toBeEnabled();
    expect(item).toHaveTextContent("Opus 5.5, Sonnet 5.5, Haiku 5.5");
    fireEvent.click(item);
    expect(await modelButton(claudeOnly)).toBeInTheDocument();
  });

  it("begins orchestrated on a stored default and starts it in plan without an effort", async () => {
    remember("claude-haiku-5-5");
    ownerDefault = "";
    serve(composed());
    const props = view({ projects: withDefaults("orchestrated") });
    expect(await modelButton(claudeOnly)).toBeInTheDocument();
    await profileRead();
    await act(async () => {});
    expect(screen.queryByRole("button", { name: /effort/i })).toBeNull();
    expect(fixedPlan()).toHaveAttribute("title", en.composer.orchestratedPlans);
    expect(fixedPlan()).toHaveTextContent("Plan");
    expect(
      screen.queryByRole("button", { name: /^Permission mode:/ }),
    ).toBeNull();

    fireEvent.change(await box(), { target: { value: "Go" } });
    fireEvent.click(startButton());
    await waitFor(() => expect(props.onCreated).toHaveBeenCalled());
    const body = posted();
    expect(body).toMatchObject({
      provider: "claude",
      model: "orchestrated",
      mode: "plan",
    });
    expect(body).not.toHaveProperty("effort");
  });

  it("switches plan and auto on Shift+Tab, never for a composition", async () => {
    ownerDefault = "";
    serve(composed());
    const props = view();
    const input = await box();
    await screen.findByRole("button", { name: "Permission mode: Plan" });
    expect(fireEvent.keyDown(input, { key: "Tab", shiftKey: true })).toBe(
      false,
    );
    expect(
      screen.getByRole("button", { name: "Permission mode: Auto" }),
    ).toBeInTheDocument();
    fireEvent.keyDown(input, { key: "Tab", shiftKey: true });
    expect(
      screen.getByRole("button", { name: "Permission mode: Plan" }),
    ).toBeInTheDocument();
    fireEvent.click(await modelButton("Opus 5.5"));
    fireEvent.click(
      within(screen.getByRole("menu")).getByRole("menuitemradio", {
        name: new RegExp(claudeOnly),
      }),
    );
    expect(fireEvent.keyDown(input, { key: "Tab", shiftKey: true })).toBe(true);
    expect(fixedPlan()).toBeInTheDocument();
    fireEvent.change(input, { target: { value: "Go" } });
    fireEvent.click(startButton());
    await waitFor(() => expect(props.onCreated).toHaveBeenCalled());
    expect(posted()).toMatchObject({ model: "orchestrated", mode: "plan" });
  });

  it("starts an orchestrated session in plan after another mode was picked", async () => {
    ownerDefault = "";
    serve(composed());
    const props = view();
    fireEvent.click(
      await screen.findByRole("button", { name: "Permission mode: Plan" }),
    );
    fireEvent.click(screen.getByRole("menuitemradio", { name: /Auto/ }));
    fireEvent.click(await modelButton("Opus 5.5"));
    fireEvent.click(
      within(screen.getByRole("menu")).getByRole("menuitemradio", {
        name: new RegExp(claudeOnly),
      }),
    );
    expect(fixedPlan()).toBeInTheDocument();
    fireEvent.change(await box(), { target: { value: "Go" } });
    fireEvent.click(startButton());
    await waitFor(() => expect(props.onCreated).toHaveBeenCalled());
    expect(posted()).toMatchObject({ model: "orchestrated", mode: "plan" });
  });

  it("drops a picked mode once a composition is picked", async () => {
    ownerDefault = "";
    serve(composed());
    view();
    fireEvent.click(
      await screen.findByRole("button", { name: "Permission mode: Plan" }),
    );
    fireEvent.click(screen.getByRole("menuitemradio", { name: /Auto/ }));
    pickModel("Opus 5.5", new RegExp(claudeOnly));
    expect(fixedPlan()).toBeInTheDocument();
    pickModel(claudeOnly, /^Haiku 5\.5/);
    expect(
      await screen.findByRole("button", { name: "Permission mode: Plan" }),
    ).toBeInTheDocument();
  });

  it("closes an open mode menu and drops its pick when the owner's composition arrives", async () => {
    ownerDefault = "orchestrated";
    let release: () => void = () => {};
    profileHold = new Promise<void>((r) => {
      release = r;
    });
    serve(composed());
    view();
    fireEvent.click(
      await screen.findByRole("button", { name: "Permission mode: Plan" }),
    );
    fireEvent.click(screen.getByRole("menuitemradio", { name: /Auto/ }));
    fireEvent.click(
      screen.getByRole("button", { name: "Permission mode: Auto" }),
    );
    expect(screen.getByRole("menu")).toBeInTheDocument();
    await act(async () => release());
    expect(await modelButton(claudeOnly)).toBeInTheDocument();
    expect(screen.queryByRole("menu")).toBeNull();
    expect(fixedPlan()).toBeInTheDocument();
    // The Auto picked before the composition took over does not come back.
    pickModel(claudeOnly, /^Haiku 5\.5/);
    expect(
      await screen.findByRole("button", { name: "Permission mode: Plan" }),
    ).toBeInTheDocument();
  });

  it("sends plan for a composition when the catalog offers no plan", async () => {
    ownerDefault = "";
    serve({ ...composed(), modes: ["accept_edits", "auto"] });
    const props = view();
    await modelButton("Opus 5.5");
    pickModel("Opus 5.5", new RegExp(claudeOnly));
    expect(fixedPlan()).toBeInTheDocument();
    fireEvent.change(await box(), { target: { value: "Go" } });
    fireEvent.click(startButton());
    await waitFor(() => expect(props.onCreated).toHaveBeenCalled());
    expect(posted()).toMatchObject({ model: "orchestrated", mode: "plan" });
  });

  it("lists an unavailable composition disabled and does not begin on it", async () => {
    ownerDefault = "claude-haiku-5-5";
    serve(composed(false));
    view({ projects: withDefaults("orchestrated") });
    fireEvent.click(await modelButton("Haiku 5.5"));
    const item = within(screen.getByRole("menu")).getByRole("menuitemradio", {
      name: new RegExp(claudeOnly),
    });
    expect(item).toBeDisabled();
    expect(item).toHaveTextContent(en.composer.agentUnavailable);
  });

  // twoModes: both compositions, the second's implementer on OpenCode.
  // claude: Claude is signed in; key: OpenCode has its key.
  const twoModes = (claude = true, key = true): AgentCatalog => {
    const c = composed(claude);
    const [p] = c.providers;
    const [first] = p.compositions ?? [];
    return {
      ...c,
      providers: [
        {
          ...p,
          available: claude,
          compositions: [
            first,
            {
              ...first,
              id: "orchestrated-opencode",
              available: claude && key,
              subagents: [
                { name: "explore", model: "claude-sonnet-5-5" },
                {
                  name: "implementer",
                  provider: "opencode",
                  model: "qwen",
                  session: true,
                },
              ],
            },
          ],
        },
        // Without Claude some agent must run for the form to show.
        { ...catalog.providers[1], available: key },
      ],
    };
  };
  const modeItems = () =>
    within(screen.getByRole("menu")).getAllByRole("menuitemradio", {
      name: new RegExp(`${claudeOnly}|${en.common.agentOrchestrated}`),
    });

  it("lists both orchestrated modes by name, with their models", async () => {
    ownerDefault = "";
    serve(twoModes());
    view();
    fireEvent.click(await modelButton("Opus 5.5"));
    const [claude, opencode, ...rest] = modeItems();
    expect(rest).toEqual([]);
    expect(claude.textContent).toContain(claudeOnly);
    expect(claude).toHaveTextContent("Opus 5.5, Sonnet 5.5, Haiku 5.5");
    expect(opencode.textContent).not.toContain(claudeOnly);
    expect(opencode).toHaveTextContent("Opus 5.5, Sonnet 5.5, Qwen3 Coder");
    fireEvent.click(opencode);
    const button = await modelButton(en.common.agentOrchestrated);
    expect(button.querySelector(".prov-or")).toHaveTextContent(/^OR/);
  });

  it("says OpenCode's key is missing when only that is", async () => {
    ownerDefault = "";
    serve(twoModes(true, false));
    view();
    fireEvent.click(await modelButton("Opus 5.5"));
    const [claude, opencode] = modeItems();
    expect(claude).toBeEnabled();
    expect(opencode).toBeDisabled();
    expect(opencode).toHaveTextContent(en.composer.agentNoKey);
  });

  it("says Claude is not signed in for both modes without it", async () => {
    ownerDefault = "";
    serve(twoModes(false));
    view();
    fireEvent.click(
      await screen.findByRole("button", {
        name: "Model: OpenCode, Qwen3 Coder",
      }),
    );
    for (const item of modeItems()) {
      expect(item).toBeDisabled();
      expect(item).toHaveTextContent(en.composer.agentUnavailable);
    }
  });

  it.each([
    ["orchestrated", claudeOnly, /^CC/],
    ["orchestrated-opencode", en.common.agentOrchestrated, /^OR/],
  ])("begins on a stored %s and starts it", async (id, name, pill) => {
    ownerDefault = id;
    serve(twoModes());
    const props = view();
    const button = await modelButton(name);
    expect(button.querySelector(".prov-or")).toHaveTextContent(pill);
    fireEvent.change(await box(), { target: { value: "Go" } });
    fireEvent.click(startButton());
    await waitFor(() => expect(props.onCreated).toHaveBeenCalled());
    expect(posted()).toMatchObject({ provider: "claude", model: id });
  });

  it("names a mode it does not know by its id", async () => {
    ownerDefault = "later";
    const c = twoModes();
    const [p, oc] = c.providers;
    const later = { ...p.compositions![0], id: "later" };
    serve({ ...c, providers: [{ ...p, compositions: [later] }, oc] });
    view();
    expect(await modelButton("Orchestrated later")).toBeInTheDocument();
  });

  it("follows the default of the project switched to", async () => {
    ownerDefault = "";
    serve();
    view({ projects: withDefaults("", "claude-haiku-5-5") });
    expect(await modelButton("Opus 5.5")).toBeInTheDocument();
    switchProject("p2");
    expect(await modelButton("Haiku 5.5")).toBeInTheDocument();
    switchProject("p1");
    expect(await modelButton("Opus 5.5")).toBeInTheDocument();
  });

  it("keeps a model picked by hand across a project switch", async () => {
    ownerDefault = "";
    serve();
    view({ projects: withDefaults("claude-haiku-5-5") });
    fireEvent.click(await modelButton("Haiku 5.5"));
    fireEvent.click(
      within(screen.getByRole("menu")).getByRole("menuitemradio", {
        name: /Opus 5.5/,
      }),
    );
    switchProject("p2");
    expect(await modelButton("Opus 5.5")).toBeInTheDocument();
    switchProject("p1");
    expect(await modelButton("Opus 5.5")).toBeInTheDocument();
  });

  it("starts with the preselected model", async () => {
    ownerDefault = "";
    serve();
    const props = view({ projects: withDefaults("claude-haiku-5-5") });
    fireEvent.change(await box(), { target: { value: "Go" } });
    fireEvent.click(startButton());
    await waitFor(() => expect(props.onCreated).toHaveBeenCalled());
    expect(posted()).toMatchObject({
      projectId: "p1",
      provider: "claude",
      model: "claude-haiku-5-5",
    });
  });

  it("does not remember a model preselected from a stored default", async () => {
    window.localStorage.setItem(
      PREFS_KEY,
      JSON.stringify({ provider: "claude", model: "claude-opus-5-5" }),
    );
    ownerDefault = "";
    serve();
    const props = view({ projects: withDefaults("claude-haiku-5-5") });
    expect(await modelButton("Haiku 5.5")).toBeInTheDocument();
    fireEvent.change(await box(), { target: { value: "Go" } });
    fireEvent.click(startButton());
    await waitFor(() => expect(props.onCreated).toHaveBeenCalled());
    expect(posted()).toMatchObject({ model: "claude-haiku-5-5" });
    expect(JSON.parse(window.localStorage.getItem(PREFS_KEY)!)).toMatchObject({
      projectId: "p1",
      provider: "claude",
      model: "claude-opus-5-5",
    });
  });

  it("holds a start until the owner's default is known", async () => {
    window.localStorage.setItem(
      PREFS_KEY,
      JSON.stringify({ provider: "claude", model: "claude-haiku-5-5" }),
    );
    ownerDefault = "claude-opus-5-5";
    let release: () => void = () => {};
    profileHold = new Promise<void>((r) => {
      release = r;
    });
    serve();
    const props = view();
    fireEvent.change(await box(), { target: { value: "Go" } });
    // Still on the remembered model: a start now would run on it.
    expect(
      screen.getByRole("button", { name: /^Model:/ }),
    ).toHaveAccessibleName("Model: Claude Code, Haiku 5.5");
    expect(startButton()).toBeDisabled();
    fireEvent.keyDown(await box(), { key: "Enter" });
    fireEvent.click(startButton());
    await act(async () => {});
    expect(posted()).toBeUndefined();
    await act(async () => release());
    expect(await modelButton("Opus 5.5")).toBeInTheDocument();
    fireEvent.keyDown(await box(), { key: "Enter" });
    await waitFor(() => expect(props.onCreated).toHaveBeenCalled());
    expect(posted()).toMatchObject({ model: "claude-opus-5-5" });
  });

  it("leaves the remembered effort alone on a start from a stored default", async () => {
    window.localStorage.setItem(
      PREFS_KEY,
      JSON.stringify({
        provider: "claude",
        model: "claude-opus-5-5",
        effort: "max",
      }),
    );
    ownerDefault = "";
    serve({
      ...catalog,
      providers: [
        {
          ...catalog.providers[0],
          efforts: ["low", "medium", "high", "xhigh", "max"],
          defaultEffort: "default",
        },
        {
          ...catalog.providers[1],
          available: true,
          efforts: ["low", "medium"],
          defaultEffort: "low",
        },
      ],
    });
    const props = view({ projects: withDefaults("qwen") });
    expect(
      (
        await screen.findByRole("button", {
          name: "Model: OpenCode, Qwen3 Coder, effort: Low",
        })
      ).querySelector(".pick-sub"),
    ).toHaveTextContent(/^Low$/);
    fireEvent.change(await box(), { target: { value: "Go" } });
    fireEvent.click(startButton());
    await waitFor(() => expect(props.onCreated).toHaveBeenCalled());
    expect(posted()).toMatchObject({
      provider: "opencode",
      model: "qwen",
      effort: "low",
    });
    expect(JSON.parse(window.localStorage.getItem(PREFS_KEY)!)).toEqual({
      projectId: "p1",
      provider: "claude",
      model: "claude-opus-5-5",
      effort: "max",
    });
  });

  it("remembers a model picked by hand over a stored default", async () => {
    ownerDefault = "claude-opus-5-5";
    serve();
    const props = view();
    fireEvent.click(await modelButton("Opus 5.5"));
    fireEvent.click(
      within(screen.getByRole("menu")).getByRole("menuitemradio", {
        name: /Haiku 5.5/,
      }),
    );
    fireEvent.change(await box(), { target: { value: "Go" } });
    fireEvent.click(startButton());
    await waitFor(() => expect(props.onCreated).toHaveBeenCalled());
    expect(JSON.parse(window.localStorage.getItem(PREFS_KEY)!)).toMatchObject({
      provider: "claude",
      model: "claude-haiku-5-5",
    });
  });

  it("takes the project of the session on screen over the remembered one", async () => {
    window.localStorage.setItem(PREFS_KEY, JSON.stringify({ projectId: "p2" }));
    serve();
    const { rerender, props } = viewWithRerender({ currentProjectId: "p1" });
    await box();
    expect(startButton()).toHaveTextContent(startIn("riptide"));
    // An empty draft follows the session on screen.
    rerender({ ...props, currentProjectId: "p2" });
    expect(startButton()).toHaveTextContent(startIn("harbor"));
    // A draft keeps its project whatever is opened meanwhile.
    fireEvent.change(await box(), { target: { value: "Go" } });
    rerender({ ...props, currentProjectId: "p1" });
    expect(startButton()).toHaveTextContent(startIn("harbor"));
  });

  it("keys the model by its agent: the same id from two agents", async () => {
    window.localStorage.setItem(
      PREFS_KEY,
      JSON.stringify({ provider: "opencode", model: "claude-opus-5-5" }),
    );
    const twin: AgentCatalog = {
      ...catalog,
      providers: [
        catalog.providers[0],
        {
          provider: "opencode",
          available: true,
          capabilities: {
            taskStop: true,
            taskStopInTurn: false,
            autoAsks: false,
            planApproval: false,
            steer: false,
          },
          models: [
            { id: "claude-opus-5-5", label: "Opus 5.5", via: "openrouter" },
          ],
        },
      ],
    };
    serve(twin);
    const props = view();
    await box();
    expect(
      screen.getByRole("button", { name: "Model: OpenCode, Opus 5.5" }),
    ).toBeInTheDocument();
    fireEvent.click(screen.getByRole("button", { name: /^Model:/ }));
    const opts = within(screen.getByRole("menu")).getAllByRole(
      "menuitemradio",
      { name: /Opus 5.5/ },
    );
    expect(opts).toHaveLength(2);
    // Only the OpenCode row is checked, not every row with the id.
    expect(
      opts.filter((o) => o.getAttribute("aria-checked") === "true"),
    ).toEqual([opts[1]]);
    fireEvent.click(opts[0]);
    fireEvent.change(await box(), { target: { value: "Go" } });
    fireEvent.click(startButton());
    await waitFor(() => expect(props.onCreated).toHaveBeenCalled());
    expect(posted()).toMatchObject({
      provider: "claude",
      model: "claude-opus-5-5",
    });
  });

  it("says when the projects are loading or failed, not to create one", async () => {
    serve();
    const { rerender, props } = viewWithRerender({
      projects: [],
      projectsLoaded: false,
    });
    expect(screen.getByRole("status")).toHaveTextContent(
      en.composer.projectsLoading,
    );
    rerender({
      ...props,
      projects: [],
      projectsLoaded: true,
      projectsError: "internal",
    });
    expect(screen.getByRole("alert")).toHaveTextContent(
      en.composer.projectsFailed,
    );
    expect(screen.queryByText(en.composer.noProject)).toBeNull();
  });

  it("keeps the client id across retries and reloads the list after a lost answer", async () => {
    let calls = 0;
    const ids: string[] = [];
    fetchMock.mockImplementation(async (input, init) => {
      const url = String(input);
      if (url === "/api/agents") return json(200, catalog);
      if (url === "/api/sessions" && init?.method === "POST") {
        ids.push(JSON.parse(String(init.body)).message.clientId);
        calls++;
        if (calls === 1) throw new TypeError("network");
        return json(201, {
          summary: { id: "s-new", projectId: "p1" },
          worktrees: [],
          dir: "/w",
          lastSeq: 0,
        });
      }
      return json(404, { code: "not_found" });
    });
    const uuids = vi.spyOn(crypto, "randomUUID");
    uuids.mockReturnValueOnce("0193a8f2-0000-7000-8000-00000000000a");
    uuids.mockReturnValueOnce("0193a8f2-0000-7000-8000-00000000000b");
    let settle!: () => void;
    const onAnswerLost = vi.fn(
      () => new Promise<void>((resolve) => (settle = resolve)),
    );
    const props = view({ onAnswerLost });
    fireEvent.change(await box(), { target: { value: "Go" } });
    fireEvent.click(startButton());
    expect(await screen.findByRole("alert")).toHaveTextContent(
      en.errors.internal,
    );
    // The notice can render before the form takes the failure in.
    await waitFor(() =>
      expect(screen.getByText(en.composer.startLostChecking)).toHaveAttribute(
        "role",
        "status",
      ),
    );
    expect(onAnswerLost).toHaveBeenCalledTimes(1);
    // The text is back in the field for the retry.
    const input = await box();
    await waitFor(() => expect(input).toHaveValue("Go"));
    // No retry while the list is being reloaded.
    expect(startButton()).toBeDisabled();
    act(() => settle());
    await waitFor(() =>
      expect(screen.getByText(en.composer.startLost)).toHaveAttribute(
        "role",
        "status",
      ),
    );
    expect(startButton()).toBeEnabled();
    fireEvent.click(startButton());
    await waitFor(() => expect(props.onCreated).toHaveBeenCalled());
    expect(ids).toEqual([
      "0193a8f2-0000-7000-8000-00000000000a",
      "0193a8f2-0000-7000-8000-00000000000a",
    ]);
  });

  it("does not reload the list after a plain refusal", async () => {
    fetchMock.mockImplementation(async (input) =>
      String(input) === "/api/agents"
        ? json(200, catalog)
        : json(501, { code: "not_implemented" }),
    );
    const onAnswerLost = vi.fn(() => Promise.resolve());
    view({ onAnswerLost });
    fireEvent.change(await box(), { target: { value: "Go" } });
    fireEvent.click(startButton());
    expect(await screen.findByRole("alert")).toHaveTextContent(
      en.errors.not_implemented,
    );
    expect(onAnswerLost).not.toHaveBeenCalled();
  });

  it("asks for the catalog again when it shows again", async () => {
    serve();
    const { rerender, props } = viewWithRerender();
    await box();
    const agents = () =>
      fetchMock.mock.calls.filter(([u]) => u === "/api/agents").length;
    expect(agents()).toBe(1);
    rerender({ ...props, hidden: true });
    expect(screen.getByRole("region", { hidden: true })).not.toBeVisible();
    expect(agents()).toBe(1);
    rerender({ ...props, hidden: false });
    await waitFor(() => expect(agents()).toBe(2));
  });

  it("ignores remembered values the lists no longer hold", async () => {
    window.localStorage.setItem(
      PREFS_KEY,
      JSON.stringify({ projectId: "gone", model: "qwen", mode: "yolo" }),
    );
    serve();
    view();
    await box();
    expect(startButton()).toHaveTextContent(startIn("riptide"));
    expect(
      screen.getByRole("button", { name: "Model: Claude Code, Opus 5.5" }),
    ).toBeInTheDocument();
    expect(
      screen.getByRole("button", { name: "Permission mode: Plan" }),
    ).toBeInTheDocument();
  });

  it("needs a message", async () => {
    serve();
    view();
    fireEvent.change(await box(), { target: { value: "Go" } });
    expect(startButton()).toBeEnabled();
    fireEvent.change(await box(), { target: { value: "   " } });
    expect(startButton()).toBeDisabled();
    fireEvent.keyDown(await box(), { key: "Enter" });
    expect(posted()).toBeUndefined();
  });

  it("starts without a repository when every one is unticked", async () => {
    serve();
    const props = view();
    fireEvent.change(await box(), { target: { value: "Go" } });
    expect(screen.getByText(en.composer.startHint)).toBeInTheDocument();
    fireEvent.click(screen.getByRole("checkbox", { name: "dev/riptide" }));
    expect(screen.getByText(en.composer.startHint)).toBeInTheDocument();
    fireEvent.click(screen.getByRole("checkbox", { name: "dev/riptide-docs" }));
    expect(screen.getByText(en.composer.startHintNoRepo)).toBeInTheDocument();
    expect(screen.queryByText(en.composer.startHint)).toBeNull();
    expect(screen.queryByRole("alert")).toBeNull();
    expect(startButton()).toBeEnabled();
    fireEvent.click(startButton());
    await waitFor(() => expect(props.onCreated).toHaveBeenCalled());
    expect(posted()).toMatchObject({ projectId: "p1", repoIds: [] });
  });

  it("starts in a project that has no repository", async () => {
    serve();
    const props = view({ projects: [{ ...projects[0], repos: [] }] });
    expect(await box()).toBeInTheDocument();
    expect(screen.getByText(en.composer.startHintNoRepo)).toBeInTheDocument();
    expect(screen.queryByRole("group", { name: en.composer.repos })).toBeNull();
    expect(screen.queryByRole("alert")).toBeNull();
    expect(startButton()).toBeDisabled();
    fireEvent.change(await box(), { target: { value: "Go" } });
    expect(startButton()).toBeEnabled();
    fireEvent.click(startButton());
    await waitFor(() => expect(props.onCreated).toHaveBeenCalled());
    expect(posted()).toMatchObject({ projectId: "p1", repoIds: [] });
  });

  it("shows a refusal at the form and keeps the draft", async () => {
    serve();
    fetchMock.mockImplementation(async (input) =>
      String(input) === "/api/agents"
        ? json(200, catalog)
        : json(429, { code: "too_many_sessions" }),
    );
    const props = view();
    fireEvent.change(await box(), { target: { value: "Go" } });
    fireEvent.click(startButton());
    expect(await screen.findByRole("alert")).toHaveTextContent(
      en.errors.too_many_sessions,
    );
    // The notice can render before the form takes the refusal in.
    const input = await box();
    await waitFor(() => {
      expect(input).toHaveValue("Go");
      expect(startButton()).toBeEnabled();
    });
    expect(props.onCreated).not.toHaveBeenCalled();
  });

  // holdCreate holds the start's answer until answer() is called with it.
  function holdCreate() {
    let answer!: (r: Response) => void;
    fetchMock.mockImplementation(async (input, init) => {
      const url = String(input);
      if (url === "/api/agents") return json(200, catalog);
      if (url === "/api/sessions" && init?.method === "POST") {
        return new Promise<Response>((resolve) => (answer = resolve));
      }
      return json(404, { code: "not_found" });
    });
    return (r: Response) => act(() => answer(r));
  }

  it("shows the first message and a starting status until the server answers", async () => {
    const answer = holdCreate();
    const props = view();
    fireEvent.change(await box(), { target: { value: "  Fix the test  " } });
    fireEvent.keyDown(await box(), { key: "Enter" });
    // The same frame: the bubble and the status, no page in between.
    expect(
      screen.getByText("Fix the test", { selector: ".bubble" }),
    ).toBeInTheDocument();
    expect(screen.getByRole("status")).toHaveTextContent(
      en.composer.startingSession,
    );
    expect(screen.queryByText(startQuestion("riptide"))).toBeNull();
    // Sent: the text left the field for the bubble.
    expect(await box()).toHaveValue("");
    expect(await box()).toHaveAttribute("readonly");
    // Locked: no placeholder inviting a follow-up nobody takes.
    expect(await box()).not.toHaveAttribute("placeholder");
    await waitFor(() => expect(posted()).toBeDefined());
    expect(props.onCreated).not.toHaveBeenCalled();

    await answer(
      json(201, {
        summary: { id: "s-new", projectId: "p1" },
        worktrees: [],
        dir: "/w",
        lastSeq: 0,
      }),
    );
    await waitFor(() => expect(props.onCreated).toHaveBeenCalled());
    const [session, echo] = props.onCreated.mock.calls[0];
    expect(session.summary.id).toBe("s-new");
    expect(echo).toEqual({
      messageId: "0193a8f2-0000-7000-8000-000000000009",
      text: "Fix the test",
      ts: expect.any(String),
    });
    expect(Number.isNaN(Date.parse(echo.ts))).toBe(false);
  });

  it("holds the composer under the question until the first message docks it", async () => {
    holdCreate();
    view();
    const input = await box();
    expect(document.querySelector(".new-start")).not.toBeNull();
    expect(document.querySelector(".new-start .empty-start")).not.toBeNull();
    expect(document.querySelector(".new-start__comp form")).not.toBeNull();
    expect(document.querySelector(".dock")).toBeNull();
    expect(document.querySelector(".tl")).toBeNull();

    fireEvent.change(input, { target: { value: "Go" } });
    fireEvent.keyDown(input, { key: "Enter" });
    expect(document.querySelector(".dock .dock-in form")).not.toBeNull();
    expect(document.querySelector(".new-start")).toBeNull();
    // The same composer, docked: not rebuilt.
    expect(await box()).toBe(input);
    await waitFor(() => expect(posted()).toBeDefined());
  });

  it("undocks the same composer on a refusal, text kept", async () => {
    const answer = holdCreate();
    view();
    const input = await box();
    fireEvent.change(input, { target: { value: "Go on" } });
    fireEvent.keyDown(input, { key: "Enter" });
    expect(document.querySelector(".dock")).not.toBeNull();
    await waitFor(() => expect(posted()).toBeDefined());

    await answer(json(429, { code: "too_many_sessions" }));
    await screen.findByRole("alert");
    // The notice can render before the form takes the refusal in.
    await waitFor(() => {
      expect(document.querySelector(".new-start")).not.toBeNull();
      expect(document.querySelector(".dock")).toBeNull();
      const back = document.querySelector(".new-start__comp textarea");
      expect(back).toBe(input);
      expect(back).toHaveValue("Go on");
      expect(back).not.toHaveAttribute("readonly");
    });
  });

  it("drops the first message on a refusal and keeps the text", async () => {
    const answer = holdCreate();
    const props = view();
    fireEvent.change(await box(), { target: { value: "Go on" } });
    fireEvent.keyDown(await box(), { key: "Enter" });
    expect(
      screen.getByText("Go on", { selector: ".bubble" }),
    ).toBeInTheDocument();
    await waitFor(() => expect(posted()).toBeDefined());

    await answer(json(429, { code: "too_many_sessions" }));
    expect(await screen.findByRole("alert")).toHaveTextContent(
      en.errors.too_many_sessions,
    );
    // The notice can render before the form takes the refusal in.
    const input = await box();
    await waitFor(() => {
      expect(screen.queryByText("Go on", { selector: ".bubble" })).toBeNull();
      expect(screen.queryByText(en.composer.startingSession)).toBeNull();
      expect(screen.getByText(startQuestion("riptide"))).toBeInTheDocument();
      expect(input).toHaveValue("Go on");
      expect(input).not.toHaveAttribute("readonly");
    });
    expect(props.onCreated).not.toHaveBeenCalled();
  });

  const withEfforts: AgentCatalog = {
    ...catalog,
    providers: [
      {
        ...catalog.providers[0],
        efforts: ["low", "medium", "high", "xhigh", "max"],
        defaultEffort: "default",
      },
      catalog.providers[1],
    ],
  };

  it("starts on the agent's own effort, takes a picked one and remembers it", async () => {
    serve(withEfforts);
    const props = view();
    await box();
    const model = screen.getByRole("button", {
      name: "Model: Claude Code, Opus 5.5, effort: Agent default",
    });
    expect(model.querySelector(".pick-sub")).toBeNull();
    fireEvent.click(model);
    expect(screen.getByRole("menu")).toHaveTextContent(en.composer.effort);
    expect(screen.getByRole("menu")).toHaveTextContent(
      en.composer.effortLowered,
    );
    expect(
      screen.getByRole("menuitemradio", { name: /Agent default/ }),
    ).toHaveAttribute("aria-checked", "true");
    fireEvent.click(screen.getByRole("menuitemradio", { name: "Extra high" }));
    expect(
      screen
        .getByRole("button", {
          name: "Model: Claude Code, Opus 5.5, effort: Extra high",
        })
        .querySelector(".pick-sub"),
    ).toHaveTextContent(/^Extra high$/);
    fireEvent.change(await box(), { target: { value: "Go" } });
    fireEvent.click(startButton());
    await waitFor(() => expect(props.onCreated).toHaveBeenCalled());
    expect(posted()).toMatchObject({
      model: "claude-opus-5-5",
      effort: "xhigh",
    });
    expect(JSON.parse(window.localStorage.getItem(PREFS_KEY)!)).toEqual({
      projectId: "p1",
      provider: "claude",
      model: "claude-opus-5-5",
      effort: "xhigh",
    });

    // The next new session starts on it; default goes back to the agent's own.
    cleanup();
    fetchMock.mockClear();
    const next = view();
    await box();
    fireEvent.click(
      screen.getByRole("button", {
        name: "Model: Claude Code, Opus 5.5, effort: Extra high",
      }),
    );
    expect(
      screen.getByRole("menuitemradio", { name: "Extra high" }),
    ).toHaveAttribute("aria-checked", "true");
    fireEvent.click(
      screen.getByRole("menuitemradio", { name: /Agent default/ }),
    );
    fireEvent.change(await box(), { target: { value: "Again" } });
    fireEvent.click(startButton());
    await waitFor(() => expect(next.onCreated).toHaveBeenCalled());
    expect(posted()?.effort).toBe("default");
  });

  it("shows no effort for an agent that takes none, and ignores a remembered one", async () => {
    window.localStorage.setItem(
      PREFS_KEY,
      JSON.stringify({ model: "claude-opus-5-5", effort: "max" }),
    );
    serve();
    const props = view();
    await box();
    expect(screen.queryByRole("button", { name: /effort/i })).toBeNull();
    fireEvent.click(screen.getByRole("button", { name: /^Model:/ }));
    expect(screen.getByRole("menu")).not.toHaveTextContent(
      en.composer.effortLowered,
    );
    fireEvent.keyDown(document.activeElement ?? document.body, {
      key: "Escape",
    });
    fireEvent.change(await box(), { target: { value: "Go" } });
    fireEvent.click(startButton());
    await waitFor(() => expect(props.onCreated).toHaveBeenCalled());
    expect(posted()).not.toHaveProperty("effort");
  });

  describe("mode hints follow the agent's declared capabilities", () => {
    const withOpencode = () =>
      serve({
        ...catalog,
        providers: [
          catalog.providers[0],
          {
            provider: "opencode",
            available: true,
            capabilities: {
              taskStop: true,
              taskStopInTurn: false,
              autoAsks: false,
              planApproval: false,
              steer: false,
            },
            models: [
              { id: "deepseek/deepseek-flash", label: "DeepSeek Flash" },
            ],
          },
        ],
      });
    const hint = (name: RegExp) => {
      fireEvent.click(
        screen.getByRole("button", { name: /^Permission mode:/ }),
      );
      const text = screen.getByRole("menuitemradio", { name }).textContent;
      fireEvent.keyDown(document.activeElement ?? document.body, {
        key: "Escape",
      });
      return text;
    };
    const pickOpencode = () => {
      fireEvent.click(screen.getByRole("button", { name: /^Model:/ }));
      fireEvent.click(
        screen.getByRole("menuitemradio", { name: /DeepSeek Flash/ }),
      );
    };

    it("hints Auto: risky commands ask where autoAsks, nothing asks where not", async () => {
      withOpencode();
      view();
      await box();
      expect(hint(/^Auto/)).toContain(en.composer.modeAutoHint);
      pickOpencode();
      expect(hint(/^Auto/)).toContain(en.composer.modeAutoHintNothingAsks);
    });

    it("hints Plan without an approval step where planApproval is false", async () => {
      withOpencode();
      view();
      await box();
      expect(hint(/^Plan/)).toContain(en.composer.modePlanHint);
      pickOpencode();
      expect(hint(/^Plan/)).toContain(en.composer.modePlanHintNoApproval);
    });
  });

  it("starts on OpenCode without an effort control, keeping the stored effort", async () => {
    window.localStorage.setItem(
      PREFS_KEY,
      JSON.stringify({
        projectId: "p1",
        provider: "claude",
        model: "claude-opus-5-5",
        effort: "high",
      }),
    );
    serve({
      ...catalog,
      providers: [
        withEfforts.providers[0],
        {
          provider: "opencode",
          available: true,
          capabilities: {
            taskStop: true,
            taskStopInTurn: false,
            autoAsks: false,
            planApproval: false,
            steer: false,
          },
          models: [{ id: "deepseek/deepseek-flash", label: "DeepSeek Flash" }],
        },
      ],
    });
    const props = view();
    await box();
    // Before the switch Claude, which takes an effort, offers the section.
    fireEvent.click(screen.getByRole("button", { name: /effort: High$/ }));
    expect(screen.getByRole("menuitemradio", { name: "High" })).toHaveAttribute(
      "aria-checked",
      "true",
    );
    fireEvent.click(
      screen.getByRole("menuitemradio", { name: /DeepSeek Flash/ }),
    );
    expect(screen.queryByRole("button", { name: /effort/i })).toBeNull();
    fireEvent.click(screen.getByRole("button", { name: /^Model:/ }));
    expect(
      screen.queryByRole("menuitemradio", { name: /Agent default/ }),
    ).toBeNull();
    fireEvent.keyDown(document.activeElement ?? document.body, {
      key: "Escape",
    });
    fireEvent.change(await box(), { target: { value: "Go" } });
    fireEvent.click(startButton());
    await waitFor(() => expect(props.onCreated).toHaveBeenCalled());
    expect(posted()).toMatchObject({
      provider: "opencode",
      model: "deepseek/deepseek-flash",
    });
    expect(posted()).not.toHaveProperty("claudeAuth");
    expect(posted()).not.toHaveProperty("effort");
    // The agent takes no effort, so it leaves the remembered one alone: the
    // next Claude session still starts on high.
    expect(JSON.parse(window.localStorage.getItem(PREFS_KEY)!)).toEqual({
      projectId: "p1",
      provider: "opencode",
      model: "deepseek/deepseek-flash",
      effort: "high",
    });
  });

  describe("a model's own efforts", () => {
    // OpenCode takes no effort as an agent; only DeepSeek Flash names some.
    const ownEfforts = (): AgentCatalog => ({
      ...catalog,
      providers: [
        composed().providers[0],
        {
          ...catalog.providers[1],
          available: true,
          models: [
            {
              id: "deepseek/deepseek-flash",
              label: "DeepSeek Flash",
              efforts: ["low", "high", "max"],
              defaultEffort: "default",
            },
            { id: "qwen", label: "Qwen3 Coder" },
          ],
        },
      ],
    });
    const openMenu = () =>
      fireEvent.click(screen.getByRole("button", { name: /^Model:/ }));
    const pickItem = (name: RegExp | string) => {
      openMenu();
      fireEvent.click(screen.getByRole("menuitemradio", { name }));
    };
    const go = async () => {
      fireEvent.change(await box(), { target: { value: "Go" } });
      fireEvent.click(startButton());
    };
    // noEffort: neither the model button nor its open menu offers one.
    const noEffort = () => {
      expect(screen.queryByRole("button", { name: /effort/i })).toBeNull();
      openMenu();
      expect(
        screen.queryByRole("menuitemradio", { name: /Agent default/ }),
      ).toBeNull();
      fireEvent.keyDown(document.activeElement ?? document.body, {
        key: "Escape",
      });
    };

    it("are offered where the agent takes none, and the pick is sent", async () => {
      serve(ownEfforts());
      const props = view();
      await box();
      pickItem(/DeepSeek Flash/);
      openMenu();
      const menu = screen.getByRole("menu");
      expect(menu).toHaveTextContent(en.composer.effort);
      expect(menu).not.toHaveTextContent(en.composer.effortLowered);
      expect(
        within(menu)
          .getAllByRole("menuitemradio")
          .slice(-4)
          .map((o) => o.textContent),
      ).toEqual([
        expect.stringContaining("Agent default"),
        "Low",
        "High",
        "Max",
      ]);
      fireEvent.click(screen.getByRole("menuitemradio", { name: "Low" }));
      expect(
        screen.getByRole("button", {
          name: "Model: OpenCode, DeepSeek Flash, effort: Low",
        }),
      ).toBeInTheDocument();
      await go();
      await waitFor(() => expect(props.onCreated).toHaveBeenCalled());
      expect(posted()).toMatchObject({
        provider: "opencode",
        model: "deepseek/deepseek-flash",
        effort: "low",
      });
    });

    it("are remembered per model, apart from the agent's effort", async () => {
      const stored = () =>
        JSON.parse(window.localStorage.getItem(PREFS_KEY) ?? "{}");
      const others = { "opencode:other": "high" };
      window.localStorage.setItem(
        PREFS_KEY,
        JSON.stringify({
          provider: "claude",
          model: "claude-opus-5-5",
          effort: "max",
          modelEfforts: others,
        }),
      );
      const cat = ownEfforts();
      cat.providers[0].efforts = ["low", "high", "max"];
      serve(cat);
      const first = view();
      await box();
      pickItem(/DeepSeek Flash/);
      openMenu();
      expect(
        screen.getByRole("menuitemradio", { name: /Agent default/ }),
      ).toHaveAttribute("aria-checked", "true");
      fireEvent.click(screen.getByRole("menuitemradio", { name: "Low" }));
      await go();
      await waitFor(() => expect(first.onCreated).toHaveBeenCalled());
      expect(posted()).toMatchObject({ effort: "low" });
      const efforts = {
        effort: "max",
        modelEfforts: { ...others, "opencode:deepseek/deepseek-flash": "low" },
      };
      expect(stored()).toMatchObject(efforts);

      // The next start on it begins at Low, one on Claude still at max.
      cleanup();
      fetchMock.mockClear();
      const next = view();
      await box();
      expect(
        screen.getByRole("button", {
          name: "Model: OpenCode, DeepSeek Flash, effort: Low",
        }),
      ).toBeInTheDocument();
      pickItem(/Opus 5.5$/);
      expect(
        screen.getByRole("button", {
          name: "Model: Claude Code, Opus 5.5, effort: Max",
        }),
      ).toBeInTheDocument();
      await go();
      await waitFor(() => expect(next.onCreated).toHaveBeenCalled());
      expect(posted()).toMatchObject({ provider: "claude", effort: "max" });
      expect(stored()).toMatchObject(efforts);
    });

    it("are not remembered on a start from a stored default", async () => {
      ownerDefault = "";
      serve(ownEfforts());
      const props = view({
        projects: withDefaults("deepseek/deepseek-flash"),
      });
      await screen.findByRole("button", { name: /DeepSeek Flash/ });
      await go();
      await waitFor(() => expect(props.onCreated).toHaveBeenCalled());
      expect(posted()).toMatchObject({ effort: "default" });
      const prefs = JSON.parse(window.localStorage.getItem(PREFS_KEY)!);
      expect(prefs).not.toHaveProperty("effort");
      expect(prefs).not.toHaveProperty("modelEfforts");
    });

    it("go with a switch to a model without any", async () => {
      serve(ownEfforts());
      const props = view();
      await box();
      pickItem(/DeepSeek Flash/);
      pickItem("Low");
      pickItem(/Qwen3 Coder/);
      noEffort();
      await go();
      await waitFor(() => expect(props.onCreated).toHaveBeenCalled());
      expect(posted()).toMatchObject({ provider: "opencode", model: "qwen" });
      expect(posted()).not.toHaveProperty("effort");
    });

    // rememberClaude stores a Claude start on default; the catalog offers
    // Claude the same levels as DeepSeek Flash.
    const rememberClaude = () => {
      window.localStorage.setItem(
        PREFS_KEY,
        JSON.stringify({
          provider: "claude",
          model: "claude-opus-5-5",
          effort: "default",
        }),
      );
      const cat = ownEfforts();
      cat.providers[0].efforts = ["low", "high", "max"];
      serve(cat);
    };
    const storedPrefs = () =>
      JSON.parse(window.localStorage.getItem(PREFS_KEY)!);

    it("keep a pick on them from the agent's list", async () => {
      rememberClaude();
      const props = view();
      await box();
      pickItem(/DeepSeek Flash/);
      pickItem("Max");
      pickItem(/Opus 5.5$/);
      expect(
        screen.getByRole("button", {
          name: "Model: Claude Code, Opus 5.5, effort: Agent default",
        }),
      ).toBeInTheDocument();
      await go();
      await waitFor(() => expect(props.onCreated).toHaveBeenCalled());
      expect(posted()).toMatchObject({ provider: "claude", effort: "default" });
      expect(storedPrefs().effort).toBe("default");
      expect(storedPrefs()).not.toHaveProperty("modelEfforts");
    });

    it("take no pick from the agent's list", async () => {
      rememberClaude();
      const props = view();
      await box();
      pickItem("High");
      pickItem(/DeepSeek Flash/);
      await go();
      await waitFor(() => expect(props.onCreated).toHaveBeenCalled());
      expect(posted()).toMatchObject({
        provider: "opencode",
        effort: "default",
      });
      expect(storedPrefs().effort).toBe("default");
      expect(Object.values(storedPrefs().modelEfforts ?? {})).not.toContain(
        "high",
      );
    });

    it("leave a pick to follow between models on the agent's list", async () => {
      rememberClaude();
      const props = view();
      await box();
      pickItem("High");
      pickItem(/^Haiku 5.5/);
      await go();
      await waitFor(() => expect(props.onCreated).toHaveBeenCalled());
      expect(posted()).toMatchObject({
        model: "claude-haiku-5-5",
        effort: "high",
      });
      expect(storedPrefs().effort).toBe("high");
    });

    it("replace a picked effort they do not include by the default", async () => {
      serve(ownEfforts());
      view();
      await box();
      pickItem("Extra high");
      pickItem(/DeepSeek Flash/);
      expect(
        screen.getByRole("button", {
          name: "Model: OpenCode, DeepSeek Flash, effort: Agent default",
        }),
      ).toBeInTheDocument();
    });

    it("are not offered on an orchestrated start", async () => {
      serve(ownEfforts());
      const props = view();
      await box();
      pickItem(/DeepSeek Flash/);
      pickItem("Low");
      pickItem(new RegExp(`^${claudeOnly}`));
      noEffort();
      await go();
      await waitFor(() => expect(props.onCreated).toHaveBeenCalled());
      expect(posted()).toMatchObject({ model: "orchestrated" });
      expect(posted()).not.toHaveProperty("effort");
    });
  });

  it("names the DeepSeek key when no agent can run", async () => {
    serve({
      ...catalog,
      providers: [
        { ...catalog.providers[0], available: false, claudeAuths: [] },
        catalog.providers[1],
      ],
    });
    view();
    const notice = await screen.findByRole("alert");
    expect(notice).toHaveTextContent(en.composer.noAgent);
    expect(notice).toHaveTextContent("a DeepSeek API key");
  });

  it("says what an unavailable agent lacks: a sign-in for Claude, a key for OpenCode", async () => {
    const opencode = {
      ...catalog.providers[1],
      models: [{ id: "deepseek/deepseek-flash", label: "DeepSeek Flash" }],
    };
    // Claude runs, OpenCode has no key: its model is off and says why.
    serve({ ...catalog, providers: [catalog.providers[0], opencode] });
    view();
    await box();
    fireEvent.click(screen.getByRole("button", { name: /^Model:/ }));
    const menu = screen.getByRole("menu");
    const flash = within(menu).getByRole("menuitemradio", {
      name: /DeepSeek Flash/,
    });
    expect(flash).toBeDisabled();
    expect(flash).toHaveTextContent(en.composer.agentNoKey);
    const opus = within(menu).getByRole("menuitemradio", { name: /Opus 5.5/ });
    expect(opus).toBeEnabled();
    expect(opus).not.toHaveTextContent(en.composer.agentUnavailable);

    // The other way around: Claude is not signed in, OpenCode has its key.
    cleanup();
    resetCatalog();
    serve({
      ...catalog,
      providers: [
        { ...catalog.providers[0], available: false, claudeAuths: [] },
        { ...opencode, available: true },
      ],
    });
    view();
    await box();
    fireEvent.click(screen.getByRole("button", { name: /^Model:/ }));
    const menu2 = screen.getByRole("menu");
    const opus2 = within(menu2).getByRole("menuitemradio", {
      name: /Opus 5.5/,
    });
    expect(opus2).toBeDisabled();
    expect(opus2).toHaveTextContent(en.composer.agentUnavailable);
    expect(
      within(menu2).getByRole("menuitemradio", { name: /DeepSeek Flash/ }),
    ).toBeEnabled();
  });

  it("offers the credential when more than one can be used", async () => {
    serve({
      ...catalog,
      providers: [
        {
          ...catalog.providers[0],
          claudeAuths: ["api_key", "subscription_token"],
        },
      ],
    });
    view();
    await box();
    fireEvent.click(
      screen.getByRole("button", {
        name: "Claude credential: Subscription token",
      }),
    );
    fireEvent.click(screen.getByRole("menuitemradio", { name: /API key/ }));
    fireEvent.change(await box(), { target: { value: "Go" } });
    fireEvent.click(startButton());
    await waitFor(() => expect(posted()?.claudeAuth).toBe("api_key"));
  });

  it("points to Settings when no agent can run", async () => {
    serve({
      ...catalog,
      providers: [
        { ...catalog.providers[0], available: false, claudeAuths: [] },
      ],
    });
    const props = view();
    expect(await screen.findByRole("alert")).toHaveTextContent(
      en.composer.noAgent,
    );
    expect(screen.queryByLabelText(en.composer.startPlaceholder)).toBeNull();
    fireEvent.click(
      screen.getByRole("button", { name: en.composer.openSettings }),
    );
    expect(props.onOpenSettings).toHaveBeenCalled();
  });

  it("points to Projects without a project", async () => {
    serve();
    const props = view({ projects: [] });
    expect(screen.getByRole("status")).toHaveTextContent(en.composer.noProject);
    fireEvent.click(
      screen.getByRole("button", { name: en.composer.openProjects }),
    );
    expect(props.onOpenProjects).toHaveBeenCalled();
  });

  it("offers a scratch project without a project, one at a time", async () => {
    serve();
    view({ projects: [] });
    expect(
      screen.queryByRole("button", { name: en.composer.newScratch }),
    ).toBeNull();
    cleanup();
    let done = () => {};
    const onNewScratch = vi.fn(
      () => new Promise<void>((resolve) => (done = resolve)),
    );
    view({ projects: [], onNewScratch });
    const button = screen.getByRole("button", { name: en.composer.newScratch });
    fireEvent.click(button);
    expect(onNewScratch).toHaveBeenCalledTimes(1);
    expect(button).toBeDisabled();
    await act(async () => done());
    expect(button).toBeEnabled();
  });

  it("says when the catalog fails and asks again", async () => {
    serve({ code: "internal" }, 500);
    view();
    expect(await screen.findByRole("alert")).toHaveTextContent(
      en.composer.catalogFailed,
    );
    serve();
    fireEvent.click(screen.getByRole("button", { name: en.composer.retry }));
    expect(await box()).toBeInTheDocument();
  });

  const withRepos = (id: string, n: number): Project => ({
    id,
    name: id,
    repos: Array.from({ length: n }, (_, i) => ({
      id: `${id}-r${i}`,
      fullName: `dev/${id}-${i}`,
      defaultBranch: "main",
    })),
    setup: { state: "none", repos: [] },
    createdAt: "2026-11-01T00:00:00Z",
    defaultModel: "",
  });

  it("names a single repository instead of offering a checkbox", async () => {
    serve();
    const props = view({ currentProjectId: "p2" });
    await box();
    expect(screen.queryByRole("checkbox")).not.toBeInTheDocument();
    expect(screen.getByText("Working in dev/harbor")).toBeInTheDocument();
    fireEvent.change(await box(), { target: { value: "Go" } });
    fireEvent.click(startButton());
    await waitFor(() => expect(props.onCreated).toHaveBeenCalled());
    expect(posted()).toMatchObject({ projectId: "p2", repoIds: ["r3"] });
  });

  it("shows up to six repositories as labelled chips", async () => {
    serve();
    view({ projects: [withRepos("six", 6)] });
    await box();
    const group = screen.getByRole("group", { name: en.composer.repos });
    expect(within(group).getAllByRole("checkbox")).toHaveLength(6);
    expect(within(group).getByText(en.composer.repos)).toBeInTheDocument();
  });

  it("puts seven and more repositories in a searchable menu", async () => {
    serve();
    const props = view({ projects: [withRepos("big", 12)] });
    await box();
    expect(screen.queryByRole("checkbox")).not.toBeInTheDocument();
    const button = () =>
      screen.getByRole("button", { name: /^Repositories in this session:/ });
    expect(button()).toHaveTextContent("12 of 12 repositories");

    // Opens from the keyboard with the focus in the search field.
    fireEvent.keyDown(button(), { key: "ArrowDown" });
    const field = screen.getByRole("combobox", {
      name: en.composer.repoSearch,
    });
    expect(field).toHaveFocus();
    const opts = () => screen.getAllByRole("option");
    expect(opts()).toHaveLength(12);
    expect(opts()[0]).toHaveAttribute("aria-selected", "true");
    expect(screen.getByRole("listbox")).toHaveAttribute(
      "aria-multiselectable",
      "true",
    );

    // Enter toggles the active one and the menu stays open.
    fireEvent.keyDown(field, { key: "ArrowDown" });
    expect(field).toHaveAttribute("aria-activedescendant", opts()[1].id);
    fireEvent.keyDown(field, { key: "Enter" });
    expect(opts()[1]).toHaveAttribute("aria-selected", "false");
    expect(button()).toHaveTextContent("11 of 12 repositories");

    // A query narrows the list; none and all act on what it leaves.
    fireEvent.change(field, { target: { value: "big-1" } });
    expect(opts().map((o) => o.textContent)).toEqual([
      "dev/big-1",
      "dev/big-10",
      "dev/big-11",
    ]);
    fireEvent.click(screen.getByRole("button", { name: en.composer.repoNone }));
    expect(button()).toHaveTextContent("9 of 12 repositories");
    fireEvent.click(screen.getByRole("button", { name: en.composer.repoAll }));
    expect(button()).toHaveTextContent("12 of 12 repositories");
    fireEvent.change(field, { target: { value: "nothing" } });
    expect(screen.getByRole("status")).toHaveTextContent(
      en.composer.repoSearchNone,
    );
    fireEvent.change(field, { target: { value: "" } });
    fireEvent.click(screen.getByRole("button", { name: en.composer.repoNone }));
    expect(screen.getByText(en.composer.startHintNoRepo)).toBeInTheDocument();

    // Escape closes and gives the focus back.
    fireEvent.keyDown(field, { key: "Escape" });
    expect(screen.queryByRole("listbox")).not.toBeInTheDocument();
    expect(button()).toHaveFocus();

    // A click picks one back; what is sent follows the list's order.
    fireEvent.click(button());
    fireEvent.click(screen.getByRole("option", { name: "dev/big-3" }));
    fireEvent.click(screen.getByRole("option", { name: "dev/big-1" }));
    fireEvent.change(await box(), { target: { value: "Go" } });
    fireEvent.click(startButton());
    await waitFor(() => expect(props.onCreated).toHaveBeenCalled());
    expect(posted()).toMatchObject({ repoIds: ["big-r1", "big-r3"] });
  });

  it("switches to the project a + asks for, keeping the draft", async () => {
    serve();
    const { props, rerender } = viewWithRerender({
      pick: { projectId: "p2", seq: 1 },
    });
    // A first open lands on the asked project.
    await box();
    expect(screen.getByText(startQuestion("harbor"))).toBeInTheDocument();
    fireEvent.change(await box(), { target: { value: "Draft" } });
    // The same ask again changes nothing; a new one switches.
    rerender({ ...props, pick: { projectId: "p2", seq: 1 } });
    rerender({ ...props, pick: { projectId: "p1", seq: 2 } });
    expect(screen.getByText(startQuestion("riptide"))).toBeInTheDocument();
    expect(await box()).toHaveValue("Draft");
  });

  it("puts the focus in the textarea on a pick", async () => {
    serve();
    const { props, rerender } = viewWithRerender();
    const textarea = await box();
    // Focus elsewhere (the sidebar's launcher), then a pick.
    const outside = document.createElement("button");
    document.body.append(outside);
    outside.focus();
    expect(textarea).not.toHaveFocus();
    rerender({ ...props, pick: { projectId: "p2", seq: 1 } });
    expect(textarea).toHaveFocus();
    // The same pick again moves nothing.
    outside.focus();
    rerender({ ...props, pick: { projectId: "p2", seq: 1 } });
    expect(outside).toHaveFocus();
    outside.remove();
  });

  it("says when a start runs and when it ended", async () => {
    const answer = holdCreate();
    const onBusy = vi.fn();
    view({ onBusy });
    fireEvent.change(await box(), { target: { value: "Go" } });
    expect(onBusy).not.toHaveBeenCalled();
    fireEvent.keyDown(await box(), { key: "Enter" });
    await waitFor(() => expect(posted()).toBeDefined());
    expect(onBusy.mock.calls).toEqual([[true]]);
    await answer(json(409, { code: "conflict" }));
    await waitFor(() => expect(onBusy.mock.calls).toEqual([[true], [false]]));
    // The form going ends a start under way, too.
    fireEvent.keyDown(await box(), { key: "Enter" });
    expect(onBusy).toHaveBeenLastCalledWith(true);
    cleanup();
    expect(onBusy).toHaveBeenLastCalledWith(false);
  });

  it("does not switch the project while a start runs", async () => {
    let answer: (r: Response) => void = () => {};
    fetchMock.mockImplementation(async (input, init) => {
      if (String(input) === "/api/agents") return json(200, catalog);
      if (init?.method === "POST")
        return new Promise<Response>((r) => (answer = r));
      return json(404, { code: "not_found" });
    });
    const { props, rerender } = viewWithRerender();
    fireEvent.change(await box(), { target: { value: "Go" } });
    fireEvent.click(startButton());
    rerender({ ...props, pick: { projectId: "p2", seq: 1 } });
    expect(document.querySelector(".hdr .crumb")).toHaveTextContent("riptide");
    // Refused: the "+" was dropped; the refusal stays with its draft.
    await act(async () => answer(json(409, { code: "conflict" })));
    expect(await screen.findByRole("alert")).toHaveTextContent(
      en.errors.conflict,
    );
    // The notice can render before the form takes the refusal in.
    await waitFor(() =>
      expect(screen.getByText(startQuestion("riptide"))).toBeInTheDocument(),
    );
    // The refusal was told in a notice; the form keeps no line for it.
    expect(screen.getByRole("alert").closest(".notify-stack")).not.toBeNull();
    // A later "+" applies, and another project's draft leaves the refusal
    // behind.
    rerender({ ...props, pick: { projectId: "p2", seq: 2 } });
    expect(screen.getByText(startQuestion("harbor"))).toBeInTheDocument();
    expect(screen.queryByRole("alert")).toBeNull();
  });

  it("drops a + pressed while a start runs that then succeeds", async () => {
    let answer: (r: Response) => void = () => {};
    fetchMock.mockImplementation(async (input, init) => {
      if (String(input) === "/api/agents") return json(200, catalog);
      if (init?.method === "POST")
        return new Promise<Response>((r) => (answer = r));
      return json(404, { code: "not_found" });
    });
    const { props, rerender } = viewWithRerender();
    fireEvent.change(await box(), { target: { value: "Go" } });
    fireEvent.click(startButton());
    rerender({ ...props, pick: { projectId: "p2", seq: 1 } });
    await act(async () =>
      answer(
        json(201, {
          summary: { id: "s-new", projectId: "p1" },
          worktrees: [],
          dir: "/w",
          lastSeq: 0,
        }),
      ),
    );
    await waitFor(() => expect(props.onCreated).toHaveBeenCalled());
    expect(document.querySelector(".hdr .crumb")).toHaveTextContent("riptide");
  });

  it("sends a new client id after a lost answer when the project changes", async () => {
    const ids = ["id-1", "id-2", "id-3"];
    vi.spyOn(crypto, "randomUUID").mockImplementation(
      () => ids.shift() as `${string}-${string}-${string}-${string}-${string}`,
    );
    const bodies: { projectId: string; message: { clientId: string } }[] = [];
    fetchMock.mockImplementation(async (input, init) => {
      if (String(input) === "/api/agents") return json(200, catalog);
      if (init?.method === "POST") {
        bodies.push(JSON.parse(String(init.body)));
        throw new TypeError("network");
      }
      return json(404, { code: "not_found" });
    });
    const { props, rerender } = viewWithRerender({
      onAnswerLost: () => Promise.resolve(),
    });
    fireEvent.change(await box(), { target: { value: "Go" } });
    fireEvent.click(startButton());
    await screen.findByText(en.composer.startLost, { exact: false });
    // Same project: the retry keeps the id.
    fireEvent.click(startButton());
    await waitFor(() => expect(bodies).toHaveLength(2));
    // "+" to another project: a new id.
    rerender({ ...props, pick: { projectId: "p2", seq: 1 } });
    expect(
      screen.queryByText(en.composer.startLost, { exact: false }),
    ).not.toBeInTheDocument();
    await waitFor(() => expect(startButton()).toBeEnabled());
    fireEvent.click(startButton());
    await waitFor(() => expect(bodies).toHaveLength(3));
    // Back to the first: again a new id.
    rerender({ ...props, pick: { projectId: "p1", seq: 2 } });
    await waitFor(() => expect(startButton()).toBeEnabled());
    fireEvent.click(startButton());
    await waitFor(() => expect(bodies).toHaveLength(4));
    expect(bodies.map((b) => [b.projectId, b.message.clientId])).toEqual([
      ["p1", "id-1"],
      ["p1", "id-1"],
      ["p2", "id-2"],
      ["p1", "id-3"],
    ]);
  });

  describe("images", () => {
    const c = en.composer;
    let revoke: ReturnType<typeof vi.fn>;

    beforeEach(() => {
      vi.stubGlobal(
        "createImageBitmap",
        vi.fn(async () => ({ width: 100, height: 80, close: () => {} })),
      );
      let n = 0;
      URL.createObjectURL = vi.fn(
        () => `blob:${++n}`,
      ) as unknown as typeof URL.createObjectURL;
      revoke = vi.fn();
      URL.revokeObjectURL = revoke as unknown as typeof URL.revokeObjectURL;
      let id = 0;
      vi.spyOn(crypto, "randomUUID").mockImplementation(
        () =>
          `0193a8f2-0000-7000-8000-${String(++id).padStart(12, "0")}` as `${string}-${string}-${string}-${string}-${string}`,
      );
    });

    const png = (name: string, size = 3) =>
      new File([pngBytes(size)], name, { type: "image/png" });
    const pick = (files: File[]) =>
      fireEvent.change(
        document.querySelector<HTMLInputElement>('input[type="file"]')!,
        { target: { files } },
      );
    const thumbs = () =>
      Array.from(document.querySelectorAll(".att-strip img")).map((img) =>
        img.getAttribute("alt"),
      );
    const files = (list: File[]) => ({
      dataTransfer: { types: ["Files"], files: list, dropEffect: "none" },
    });

    it("takes picked, dropped and pasted images and still needs a text", async () => {
      serve();
      view();
      const input = await box();
      const form = screen.getByRole("form", { name: c.newTitle });
      // The actions menu's item opens the file dialog and closes the menu.
      const click = vi
        .spyOn(HTMLInputElement.prototype, "click")
        .mockImplementation(() => {});
      fireEvent.click(screen.getByRole("button", { name: c.actions }));
      fireEvent.click(screen.getByRole("menuitem", { name: c.attach }));
      expect(click).toHaveBeenCalledTimes(1);
      expect(click.mock.contexts[0]).toBe(
        document.querySelector('input[type="file"]'),
      );
      expect(screen.queryByRole("menu")).toBeNull();
      click.mockRestore();

      pick([png("a.png")]);
      await waitFor(() => expect(thumbs()).toEqual(["a.png"]));
      fireEvent.dragEnter(form, files([png("b.png")]));
      expect(screen.getByText(c.attachDrop)).toBeInTheDocument();
      fireEvent.drop(form, files([png("b.png")]));
      expect(screen.queryByText(c.attachDrop)).toBeNull();
      await waitFor(() => expect(thumbs()).toEqual(["a.png", "b.png"]));
      const pasted = fireEvent.paste(input, {
        clipboardData: {
          files: [new File([PNG_SIG], "", { type: "image/png" })],
        },
      });
      expect(pasted).toBe(false);
      await waitFor(() =>
        expect(thumbs()).toEqual(["a.png", "b.png", "image.png"]),
      );

      // Images alone start nothing.
      expect(startButton()).toBeDisabled();
      fireEvent.keyDown(input, { key: "Enter" });
      expect(posted()).toBeUndefined();

      fireEvent.click(
        screen.getByRole("button", {
          name: c.attachRemove.replace("{{name}}", "b.png"),
        }),
      );
      expect(thumbs()).toEqual(["a.png", "image.png"]);
    });

    it("attaches an image dropped on the picker row", async () => {
      serve();
      view();
      await box();
      const row = document.querySelector(".comp-under")!;
      fireEvent.dragEnter(row, files([png("a.png")]));
      expect(screen.getByText(c.attachDrop)).toBeInTheDocument();
      fireEvent.drop(row, files([png("a.png")]));
      expect(screen.queryByText(c.attachDrop)).toBeNull();
      await waitFor(() => expect(thumbs()).toEqual(["a.png"]));
    });

    it("shows an attach error where the form shows its errors", async () => {
      serve();
      view();
      await box();
      pick(Array.from({ length: 11 }, (_, i) => png(`${i}.png`)));
      expect(await screen.findByRole("alert")).toHaveTextContent(
        c.attachTooMany,
      );
    });

    it("starts with images: holds the message and hands over the draft", async () => {
      const answer = holdCreate();
      const props = view();
      const input = await box();
      const a = png("a.png", 10);
      const b = png("b c.png", 12);
      pick([a, b]);
      await waitFor(() => expect(thumbs()).toHaveLength(2));
      const [ia, ib] = [
        "0193a8f2-0000-7000-8000-000000000001",
        "0193a8f2-0000-7000-8000-000000000002",
      ];
      const clientId = "0193a8f2-0000-7000-8000-000000000003";
      fireEvent.change(input, { target: { value: "  What is this?  " } });
      fireEvent.keyDown(input, { key: "Enter" });

      // The echo names the images; nothing to read them from yet.
      const bubble = screen
        .getByText("What is this?", { selector: ".bubble" })
        .closest(".u-msg")!;
      expect(
        Array.from(bubble.querySelectorAll(".u-att-name")).map(
          (n) => n.textContent,
        ),
      ).toEqual(["a.png", "b c.png"]);
      expect(screen.getByRole("status")).toHaveTextContent(c.startingSession);
      expect(screen.getByRole("button", { name: c.actions })).toBeDisabled();

      await waitFor(() => expect(posted()).toBeDefined());
      expect(posted()).toEqual({
        projectId: "p1",
        repoIds: ["r1", "r2"],
        provider: "claude",
        claudeAuth: "subscription_token",
        model: "claude-opus-5-5",
        mode: "plan",
        message: { clientId, text: "What is this?" },
        holdMessage: true,
      });
      // Only the create: the images wait for the session.
      expect(
        fetchMock.mock.calls.filter(([, init]) => init?.method === "PUT"),
      ).toEqual([]);

      await answer(
        json(201, {
          summary: { id: "s-new", projectId: "p1" },
          worktrees: [],
          dir: "/w",
          lastSeq: 0,
        }),
      );
      await waitFor(() => expect(props.onCreated).toHaveBeenCalled());
      const [session, echo, draft] = props.onCreated.mock.calls[0];
      expect(session.summary.id).toBe("s-new");
      expect(echo).toEqual({
        messageId: clientId,
        text: "What is this?",
        ts: expect.any(String),
        attachments: [
          { id: ia, name: "a.png", mediaType: "image/png", size: 10 },
          { id: ib, name: "b c.png", mediaType: "image/png", size: 12 },
        ],
      });
      expect(draft).toEqual({
        clientId,
        text: "What is this?",
        items: [
          { id: ia, name: "a.png", blob: a },
          { id: ib, name: "b c.png", blob: b },
        ],
      });
      expect(revoke).not.toHaveBeenCalled();
    });

    it("keeps text and images after a failed create", async () => {
      const answer = holdCreate();
      const props = view();
      const input = await box();
      pick([png("a.png"), png("b.png")]);
      await waitFor(() => expect(thumbs()).toHaveLength(2));
      fireEvent.change(input, { target: { value: "Look" } });
      fireEvent.keyDown(input, { key: "Enter" });
      // While pending the images show with the echo, not in the composer.
      expect(input).toHaveValue("");
      expect(thumbs()).toEqual([]);
      expect(document.querySelectorAll(".u-msg .u-att-name")).toHaveLength(2);
      await waitFor(() => expect(posted()).toBeDefined());

      await answer(json(429, { code: "too_many_sessions" }));
      expect(await screen.findByRole("alert")).toHaveTextContent(
        en.errors.too_many_sessions,
      );
      // The notice can render before the form takes the refusal in.
      await waitFor(() => {
        expect(input).toHaveValue("Look");
        expect(thumbs()).toEqual(["a.png", "b.png"]);
        expect(screen.getByRole("button", { name: c.actions })).toBeEnabled();
      });
      expect(revoke).not.toHaveBeenCalled();
      expect(props.onCreated).not.toHaveBeenCalled();
    });
  });

  describe("ideas", () => {
    const c = en.composer;
    type Row = {
      id: string;
      projectId: string;
      text: string;
      createdAt: string;
      doneAt?: string;
    };
    const idea = (
      id: string,
      text: string,
      day: string,
      over: Partial<Row> = {},
    ): Row => ({
      id,
      projectId: "p1",
      text,
      createdAt: `2026-${day}T10:00:00Z`,
      ...over,
    });
    // The ideas the server holds, per project; changed by the requests.
    let stored: Record<string, Row[]>;
    // What was asked of the ideas routes, as "METHOD url body".
    let asked: string[];
    // listHold, when set, holds every list read until it resolves.
    let listHold: Promise<void> | undefined;
    // refuse, when set, answers every change with this code.
    let refuse: { status: number; code: string } | undefined;
    // listFails is how many list reads still fail.
    let listFails: number;
    beforeEach(() => {
      stored = {
        p1: [
          idea("i3", "Admin UI for downloads", "12-10"),
          idea("i2", "Search in tool output", "12-07"),
          idea("i1", "Export as markdown", "11-19", {
            doneAt: "2026-12-02T09:00:00Z",
          }),
        ],
        p2: [idea("h1", "Harbor idea", "12-05", { projectId: "p2" })],
      };
      asked = [];
      listHold = undefined;
      refuse = undefined;
      listFails = 0;
    });

    function serveIdeas() {
      serve();
      const base = fetchMock.getMockImplementation()!;
      fetchMock.mockImplementation(async (input, init) => {
        const url = String(input);
        const method = init?.method ?? "GET";
        const list = /^\/api\/projects\/([^/]+)\/ideas$/.exec(url);
        const one = /^\/api\/ideas\/([^/]+)$/.exec(url);
        if (!list && !one) return base(input, init);
        const body = init?.body ? JSON.parse(String(init.body)) : undefined;
        asked.push(
          [method, url, body ? JSON.stringify(body) : ""].join(" ").trim(),
        );
        if (list && method === "GET") {
          if (listFails > 0) {
            listFails -= 1;
            return json(500, { code: "internal" });
          }
          const rows = [...(stored[list[1]] ?? [])];
          await listHold;
          return json(200, rows);
        }
        if (refuse) return json(refuse.status, { code: refuse.code });
        if (list) {
          const row = idea("new", body.text, "12-11", { projectId: list[1] });
          stored[list[1]] = [row, ...(stored[list[1]] ?? [])];
          return json(201, row);
        }
        const id = one![1];
        const project = Object.keys(stored).find((p) =>
          stored[p].some((r) => r.id === id),
        );
        if (!project) return json(404, { code: "not_found" });
        if (method === "DELETE") {
          stored[project] = stored[project].filter((r) => r.id !== id);
          return new Response(null, { status: 204 });
        }
        const old = stored[project].find((r) => r.id === id)!;
        const next: Row = { ...old, ...(body.text ? { text: body.text } : {}) };
        if (body.done === true) next.doneAt = "2026-12-11T08:00:00Z";
        if (body.done === false) delete next.doneAt;
        stored[project] = stored[project].map((r) => (r.id === id ? next : r));
        return json(200, next);
      });
    }

    const section = (project = "riptide") =>
      screen.findByRole("region", {
        name: c.ideasOf.replace("{{project}}", project),
      });
    // The rows on screen as "day text", top to bottom.
    const rows = (el: HTMLElement) =>
      within(el)
        .queryAllByRole("listitem")
        .map((li) => li.textContent);
    const rowOf = (el: HTMLElement, text: string) =>
      within(el).getByText(text).closest("li")!;
    const act1 = (el: HTMLElement, text: string, name: string) =>
      fireEvent.click(within(rowOf(el, text)).getByRole("button", { name }));
    const changes = () => asked.filter((a) => !a.startsWith("GET "));

    it("lists the project's open ideas under the box with their day, the done ones folded", async () => {
      serveIdeas();
      view();
      const el = await section();
      expect(rows(el)).toEqual([
        "10.12.2026Admin UI for downloads",
        "07.12.2026Search in tool output",
      ]);
      expect(within(el).getByText(c.ideasHint)).toBeInTheDocument();
      const fold = within(el).getByRole("button", { expanded: false });
      expect(fold).toHaveTextContent(`${c.ideasDone}1`);
      fireEvent.click(fold);
      expect(rows(el)).toEqual([
        "10.12.2026Admin UI for downloads",
        "07.12.2026Search in tool output",
        "19.11.2026Export as markdown",
      ]);
      expect(rowOf(el, "Export as markdown")).toHaveClass("done");
      expect(asked).toEqual(["GET /api/projects/p1/ideas"]);
    });

    it("shows no list for a project without ideas", async () => {
      stored.p1 = [];
      serveIdeas();
      view();
      await box();
      await waitFor(() => expect(asked.length).toBeGreaterThanOrEqual(1));
      expect(asked).toEqual(["GET /api/projects/p1/ideas"]);
      // The empty answer is in: an idea kept now lists, alone.
      const input = await box();
      fireEvent.change(input, { target: { value: "/idea First" } });
      expect(screen.queryByRole("region", { name: /Ideas/ })).toBeNull();
      fireEvent.keyDown(input, { key: "Enter" });
      expect(rows(await section())).toEqual(["11.12.2026First"]);
    });

    it("puts a clicked idea into the box, under a text already typed", async () => {
      serveIdeas();
      view();
      const el = await section();
      const input = await box();
      fireEvent.click(within(el).getByText("Search in tool output"));
      expect(input).toHaveValue("Search in tool output");
      expect(input).toHaveFocus();
      fireEvent.change(input, { target: { value: "First this. " } });
      fireEvent.click(within(el).getByText("Admin UI for downloads"));
      expect(input).toHaveValue("First this.\n\nAdmin UI for downloads");
      // Taken, not used up: the idea stays until it is marked done.
      expect(changes()).toEqual([]);
      expect(rows(el)).toHaveLength(2);
    });

    it("keeps /idea typed into the box, lists it first and starts no session", async () => {
      serveIdeas();
      const props = view();
      const el = await section();
      const input = await box();
      fireEvent.change(input, { target: { value: "/idea Dark mode" } });
      expect(input.closest("form")).toHaveClass("idea");
      const save = screen.getByRole("button", { name: c.ideaSave });
      expect(save).toBeEnabled();
      fireEvent.keyDown(input, { key: "Enter" });

      const saved = await screen.findByText(
        c.ideaSaved.replace("{{project}}", "riptide"),
      );
      expect(saved.closest("p")).toHaveTextContent("11.12.2026");
      expect(input).toHaveValue("");
      expect(rows(el)[0]).toBe("11.12.2026Dark mode");
      expect(rows(el)).toHaveLength(3);
      expect(changes()).toEqual([
        'POST /api/projects/p1/ideas {"text":"Dark mode"}',
      ]);
      expect(posted()).toBeUndefined();
      expect(props.onCreated).not.toHaveBeenCalled();
      expect(startButton()).toBeInTheDocument();
    });

    it("offers /idea for a lone slash; Enter puts it into the box and starts nothing", async () => {
      serveIdeas();
      const props = view();
      const input = await box();
      fireEvent.change(input, { target: { value: "/" } });
      const list = screen.getByRole("listbox", { name: c.slashLabel });
      expect(
        within(list).getByRole("option", { selected: true }),
      ).toHaveTextContent(`/idea${c.slashIdea}`);
      fireEvent.keyDown(input, { key: "Enter" });
      expect(input).toHaveValue("/idea ");
      expect(screen.queryByRole("listbox")).toBeNull();
      expect(input.closest("form")).toHaveClass("idea");
      expect(changes()).toEqual([]);
      expect(posted()).toBeUndefined();
      expect(props.onCreated).not.toHaveBeenCalled();
    });

    it("keeps an idea before the agents have answered", async () => {
      serveIdeas();
      profileHold = new Promise(() => {});
      view();
      const input = await box();
      fireEvent.change(input, { target: { value: "/idee Dark mode" } });
      fireEvent.keyDown(input, { key: "Enter" });
      await screen.findByText(c.ideaSaved.replace("{{project}}", "riptide"));
      expect(changes()).toHaveLength(1);
    });

    it("tells a refused idea and keeps its text", async () => {
      serveIdeas();
      refuse = { status: 400, code: "invalid_request" };
      view();
      const input = await box();
      fireEvent.change(input, { target: { value: "/idea Dark mode" } });
      fireEvent.keyDown(input, { key: "Enter" });
      expect(await screen.findByRole("alert")).toHaveTextContent(
        en.errors.invalid_request,
      );
      await waitFor(() => expect(input).not.toHaveAttribute("readonly"));
      expect(input).toHaveValue("/idea Dark mode");
    });

    it("marks an idea done and opens it again", async () => {
      serveIdeas();
      view();
      const el = await section();
      act1(el, "Search in tool output", c.ideaDone);
      await waitFor(() =>
        expect(rows(el)).toEqual(["10.12.2026Admin UI for downloads"]),
      );
      const fold = within(el).getByRole("button", { expanded: false });
      expect(fold).toHaveTextContent(`${c.ideasDone}2`);
      fireEvent.click(fold);
      act1(el, "Search in tool output", c.ideaReopen);
      await waitFor(() => expect(rows(el)).toHaveLength(3));
      expect(rowOf(el, "Search in tool output")).not.toHaveClass("done");
      expect(changes()).toEqual([
        'PATCH /api/ideas/i2 {"done":true}',
        'PATCH /api/ideas/i2 {"done":false}',
      ]);
    });

    it("edits an idea's text in place: Enter saves, Escape and an unchanged text do not", async () => {
      serveIdeas();
      view();
      const el = await section();
      const edit = () => within(el).getByLabelText(c.ideaEditLabel);

      act1(el, "Search in tool output", c.ideaEdit);
      fireEvent.change(edit(), { target: { value: "thrown away" } });
      fireEvent.keyDown(edit(), { key: "Escape" });
      expect(within(el).queryByLabelText(c.ideaEditLabel)).toBeNull();

      act1(el, "Search in tool output", c.ideaEdit);
      fireEvent.keyDown(edit(), { key: "Enter" });
      expect(changes()).toEqual([]);

      act1(el, "Search in tool output", c.ideaEdit);
      expect(edit()).toHaveValue("Search in tool output");
      fireEvent.change(edit(), { target: { value: " Search everywhere " } });
      fireEvent.keyDown(edit(), { key: "Enter" });
      expect(await within(el).findByText("Search everywhere")).toBeVisible();
      expect(changes()).toEqual([
        'PATCH /api/ideas/i2 {"text":"Search everywhere"}',
      ]);
      expect(rows(el)[1]).toBe("07.12.2026Search everywhere");
    });

    it("keeps an idea's line breaks while it is edited: Shift+Enter breaks the line", async () => {
      stored.p1 = [idea("i5", "first line\nsecond line", "12-09")];
      serveIdeas();
      view();
      const el = await section();
      fireEvent.click(within(el).getByRole("button", { name: c.ideaEdit }));
      const edit = within(el).getByLabelText(c.ideaEditLabel);
      expect(edit).toHaveValue("first line\nsecond line");
      fireEvent.keyDown(edit, { key: "Enter", shiftKey: true });
      expect(changes()).toEqual([]);
      fireEvent.change(edit, {
        target: { value: "first line\nsecond line\nthird" },
      });
      fireEvent.keyDown(edit, { key: "Enter" });
      await waitFor(() => expect(changes().length).toBeGreaterThanOrEqual(1));
      expect(changes()).toEqual([
        `PATCH /api/ideas/i5 ${JSON.stringify({ text: "first line\nsecond line\nthird" })}`,
      ]);
    });

    it("lists an idea kept after the list could not be read", async () => {
      listFails = 1;
      serveIdeas();
      view();
      const input = await box();
      await waitFor(() => expect(asked.length).toBeGreaterThanOrEqual(1));
      fireEvent.change(input, { target: { value: "/idea Dark mode" } });
      fireEvent.keyDown(input, { key: "Enter" });
      // The list is read again and holds the new idea with the old ones.
      const el = await section();
      expect(rows(el)).toEqual([
        "11.12.2026Dark mode",
        "10.12.2026Admin UI for downloads",
        "07.12.2026Search in tool output",
      ]);
    });

    it("deletes an idea", async () => {
      serveIdeas();
      view();
      const el = await section();
      act1(el, "Admin UI for downloads", c.ideaDelete);
      await waitFor(() =>
        expect(rows(el)).toEqual(["07.12.2026Search in tool output"]),
      );
      expect(changes()).toEqual(["DELETE /api/ideas/i3"]);
    });

    it("drops an idea that is gone already and tells it", async () => {
      serveIdeas();
      view();
      const el = await section();
      refuse = { status: 404, code: "not_found" };
      act1(el, "Admin UI for downloads", c.ideaDone);
      expect(await screen.findByRole("alert")).toHaveTextContent(
        en.errors.not_found,
      );
      await waitFor(() =>
        expect(rows(el)).toEqual(["07.12.2026Search in tool output"]),
      );
    });

    it("shows the other project's ideas after a switch, never the old one's", async () => {
      serveIdeas();
      view();
      await section();
      let release: () => void = () => {};
      listHold = new Promise((r) => (release = r));
      pickIn("p2");
      // The new project's list has not answered: nothing of riptide stays.
      await waitFor(() =>
        expect(asked).toContain("GET /api/projects/p2/ideas"),
      );
      expect(screen.queryByText("Admin UI for downloads")).toBeNull();
      expect(screen.queryByRole("region", { name: /Ideas/ })).toBeNull();
      release();
      const el = await section("harbor");
      expect(rows(el)).toEqual(["05.12.2026Harbor idea"]);
    });

    it("reads the ideas again each time the view shows", async () => {
      serveIdeas();
      const { props, rerender } = viewWithRerender();
      const el = await section();
      expect(rows(el)).toHaveLength(2);
      rerender({ ...props, hidden: true });
      // Kept in a session meanwhile.
      stored.p1 = [idea("i9", "From a session", "12-11"), ...stored.p1];
      rerender({ ...props, hidden: false });
      await waitFor(() => expect(rows(el)).toHaveLength(3));
      expect(rows(el)[0]).toBe("11.12.2026From a session");
      expect(asked).toEqual([
        "GET /api/projects/p1/ideas",
        "GET /api/projects/p1/ideas",
      ]);
    });

    it("reads the list once more when an idea was kept while it was being read", async () => {
      serveIdeas();
      let release: () => void = () => {};
      listHold = new Promise((r) => (release = r));
      view();
      const input = await box();
      await waitFor(() => expect(asked.length).toBeGreaterThanOrEqual(1));
      expect(asked).toEqual(["GET /api/projects/p1/ideas"]);
      fireEvent.change(input, { target: { value: "/idea Dark mode" } });
      fireEvent.keyDown(input, { key: "Enter" });
      await screen.findByText(c.ideaSaved.replace("{{project}}", "riptide"));
      // The held read began before the idea was kept: its answer lacks it.
      release();
      const el = await section();
      await waitFor(() => expect(rows(el)).toHaveLength(3));
      expect(rows(el)[0]).toBe("11.12.2026Dark mode");
      expect(asked.filter((a) => a.startsWith("GET "))).toHaveLength(2);
    });
  });
});
