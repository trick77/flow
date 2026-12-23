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

import type {
  AgentCatalog,
  Profile,
  Project,
  SessionSummary,
  UsageLimit,
} from "../api/types.gen";
import { resources } from "../i18n/resources";
import { Notifications, resetNotices } from "../notify";
import { resetCatalog } from "./catalog";
import { resetFableLimit } from "./fableLimit";
import { resetStartProfile } from "./identity";
import { NewSession } from "./NewSession";
import { PREFS_KEY } from "./prefs";

// The start question splits around the project name's span; match the whole line.
const startQuestion = (project: string) => (_: string, el: Element | null) =>
  el?.tagName === "P" &&
  el.textContent === `What should we work on in ${project}?`;

const en = resources.en;

// pngBytes: size bytes that start as a PNG's do.
function pngBytes(size: number): Uint8Array<ArrayBuffer> {
  const b = new Uint8Array(Math.max(size, 8));
  b.set([0x89, 0x50, 0x4e, 0x47, 0x0d, 0x0a, 0x1a, 0x0a]);
  return b;
}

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
    mcpServerIds: [],
  },
  {
    id: "p2",
    name: "harbor",
    repos: [{ id: "r3", fullName: "dev/harbor", defaultBranch: "master" }],
    setup: { state: "none", repos: [] },
    createdAt: "2026-11-01T00:00:00Z",
    defaultModel: "",
    mcpServerIds: [],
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
  modes: ["plan", "auto"],
};

const profile: Profile = {
  gitName: "Jan",
  gitEmail: "jan@example.com",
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
    resetFableLimit();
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
  // read answers with; unset, the profile cannot be read. ownerProfile, when
  // set, changes what the read answers with (a profile without a git
  // identity).
  let ownerDefault: string | undefined;
  let ownerProfile: Partial<Profile> | undefined;
  // profileHold, when set, holds the profile read until it resolves.
  let profileHold: Promise<void> | undefined;
  // fableLimit, when set, is Fable's weekly limit as the limits read answers;
  // unset, the read fails. limitHold holds it until it resolves.
  let fableLimit: Partial<UsageLimit> | null | undefined;
  let limitHold: Promise<void> | undefined;
  beforeEach(() => {
    ownerDefault = undefined;
    ownerProfile = undefined;
    profileHold = undefined;
    fableLimit = undefined;
    limitHold = undefined;
  });

  function serve(cat: AgentCatalog | { code: string } = catalog, status = 200) {
    fetchMock.mockImplementation(async (input, init) => {
      const url = String(input);
      if (url === "/api/agents") return json(status, cat);
      if (url === "/api/usage/limits") await limitHold;
      if (url === "/api/usage/limits" && fableLimit !== undefined) {
        const limit = {
          provider: "claude",
          limitType: "seven_day_overage_included",
          status: "allowed",
          // Now: without a reset it counts for a week (fableFull).
          changedAt: new Date().toISOString(),
          ...fableLimit,
        };
        return json(200, { limits: fableLimit ? [limit] : [], history: [] });
      }
      if (url === "/api/profile") await profileHold;
      if (
        url === "/api/profile" &&
        (ownerDefault !== undefined || ownerProfile !== undefined)
      ) {
        return json(200, {
          ...profile,
          defaultModel: ownerDefault ?? "",
          ...ownerProfile,
        });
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

  it("puts the focus in the box each time it shows", async () => {
    serve();
    const { props, rerender } = viewWithRerender();
    // The box comes with the catalog, and takes the focus then.
    const el = await box();
    await waitFor(() => expect(el).toHaveFocus());
    el.blur();
    rerender({ ...props, hidden: true });
    expect(el).not.toHaveFocus();
    rerender({ ...props, hidden: false });
    expect(el).toHaveFocus();
  });
  // The line under the pickers: which model does what.
  const who = () => document.querySelector(".who-does");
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
      screen.getByRole("button", { name: "Model: Opus 5.5, Claude Code" }),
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

    // A held Enter (the one that opened the view) starts nothing.
    fireEvent.keyDown(await box(), { key: "Enter", repeat: true });
    fireEvent.keyDown(await box(), { key: "Enter" });
    await waitFor(() => expect(props.onCreated).toHaveBeenCalled());
    expect(props.onCreated).toHaveBeenCalledTimes(1);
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
    fireEvent.click(screen.getByRole("menuitemradio", { name: /^Auto/ }));

    fireEvent.change(await box(), { target: { value: "Go" } });
    fireEvent.click(startButton());
    await waitFor(() => expect(props.onCreated).toHaveBeenCalled());
    expect(posted()).toMatchObject({
      projectId: "p1",
      repoIds: ["r1"],
      model: "claude-haiku-5-5",
      mode: "auto",
    });

    // The next new session keeps the project and model, and starts in plan.
    cleanup();
    view();
    await box();
    expect(
      screen.getByRole("button", { name: "Model: Haiku 5.5, Claude Code" }),
    ).toBeInTheDocument();
    expect(
      screen.getByRole("button", { name: "Permission mode: Plan" }),
    ).toBeInTheDocument();
  });

  const modelButton = (label: string) =>
    screen.findByRole("button", {
      name: `Model: ${label}, Claude Code`,
    });
  const remember = (model: string) =>
    window.localStorage.setItem(PREFS_KEY, JSON.stringify({ model }));

  it.each([
    [
      "the project's default over the owner's",
      "",
      "claude-opus-5-5",
      "claude-haiku-5-5",
      "Haiku 5.5",
      "claude-haiku-5-5",
    ],
    [
      "the owner's default over the remembered one",
      "claude-haiku-5-5",
      "claude-opus-5-5",
      "",
      "Opus 5.5",
      "claude-opus-5-5",
    ],
    [
      "the remembered model when no default is stored",
      "claude-haiku-5-5",
      "",
      "",
      "Haiku 5.5",
      "claude-haiku-5-5",
    ],
  ])("starts on %s", async (_, remembered, owner, project, label, model) => {
    if (remembered) remember(remembered);
    ownerDefault = owner;
    serve();
    const props = view({ projects: withDefaults(project) });
    expect(await modelButton(label)).toBeInTheDocument();
    fireEvent.change(await box(), { target: { value: "Go" } });
    await waitFor(() => expect(startButton()).toBeEnabled());
    fireEvent.click(startButton());
    await waitFor(() => expect(props.onCreated).toHaveBeenCalled());
    expect(posted()).toMatchObject({
      projectId: "p1",
      provider: "claude",
      model,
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
    ).toHaveAccessibleName("Model: Haiku 5.5, Claude Code");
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

  it("offers no effort, sends none and remembers none, whatever was stored", async () => {
    window.localStorage.setItem(
      PREFS_KEY,
      JSON.stringify({
        provider: "claude",
        model: "claude-opus-5-5",
        effort: "xhigh",
        modelEfforts: { "claude:claude-opus-5-5": "max" },
      }),
    );
    serve(catalog);
    const props = view();
    await box();
    const model = screen.getByRole("button", {
      name: "Model: Opus 5.5, Claude Code",
    });
    fireEvent.click(model);
    const menu = screen.getByRole("menu");
    expect(menu).not.toHaveTextContent(en.composer.effortDefault);
    expect(menu).not.toHaveTextContent(en.composer.effortXhigh);
    expect(
      within(menu).queryByRole("menuitemradio", { name: /Extra high/ }),
    ).toBeNull();
    fireEvent.change(await box(), { target: { value: "Go" } });
    fireEvent.click(startButton());
    await waitFor(() => expect(props.onCreated).toHaveBeenCalled());
    expect(posted()).toMatchObject({ model: "claude-opus-5-5" });
    expect(posted()).not.toHaveProperty("effort");
    expect(JSON.parse(window.localStorage.getItem(PREFS_KEY)!)).toEqual({
      projectId: "p1",
      provider: "claude",
      model: "claude-opus-5-5",
    });
  });

  it("names the model first, then its agent, with no agent pill", async () => {
    serve();
    view();
    await box();
    const model = screen.getByRole("button", { name: /^Model:/ });
    expect(model).toHaveAccessibleName("Model: Opus 5.5, Claude Code");
    expect(model.textContent).toMatch(/Opus 5\.5.*Claude Code/);
    expect(model.querySelector(".pick-model")).toHaveTextContent("Opus 5.5");
    expect(model.querySelector(".pick-agent")).toHaveTextContent(
      en.common.agentClaude,
    );
    expect(model.querySelector(".prov")).toBeNull();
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
    expect(props.onOpenSettings).toHaveBeenCalledExactlyOnceWith("connections");
  });

  it("points to Settings for a missing identity, with no tab", async () => {
    ownerProfile = { gitName: "", gitEmail: "" };
    serve();
    const props = view();
    expect(await screen.findByText(en.composer.noIdentity)).toBeInTheDocument();
    fireEvent.click(
      screen.getByRole("button", { name: en.composer.openProfile }),
    );
    expect(props.onOpenSettings).toHaveBeenCalledExactlyOnceWith("general");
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

  it("sends a new client id after a lost answer when the setup changes, not for the same one", async () => {
    const ids = ["id-1", "id-2", "id-3"];
    vi.spyOn(crypto, "randomUUID").mockImplementation(
      () => ids.shift() as `${string}-${string}-${string}-${string}-${string}`,
    );
    const bodies: {
      repoIds: string[];
      message: { clientId: string };
    }[] = [];
    fetchMock.mockImplementation(async (input, init) => {
      if (String(input) === "/api/agents") return json(200, catalog);
      if (init?.method === "POST") {
        bodies.push(JSON.parse(String(init.body)));
        throw new TypeError("network");
      }
      return json(404, { code: "not_found" });
    });
    view({ onAnswerLost: () => Promise.resolve() });
    fireEvent.change(await box(), { target: { value: "Go" } });
    const start = async (n: number) => {
      await waitFor(() => expect(startButton()).toBeEnabled());
      fireEvent.click(startButton());
      await waitFor(() => expect(bodies).toHaveLength(n));
    };
    await start(1);
    await start(2);
    await waitFor(() => expect(startButton()).toBeEnabled());
    fireEvent.click(screen.getByRole("checkbox", { name: "dev/riptide-docs" }));
    await start(3);
    expect(bodies[1]).toEqual(bodies[0]);
    expect(bodies[2].message.clientId).toBe("id-2");
    expect(bodies.map((b) => b.repoIds)).toEqual([
      ["r1", "r2"],
      ["r1", "r2"],
      ["r1"],
    ]);
  });

  it("starts nothing on an Enter that confirms an input method's candidate", async () => {
    serve();
    view();
    fireEvent.change(await box(), { target: { value: "東京" } });
    await waitFor(() => expect(startButton()).toBeEnabled());
    fireEvent.keyDown(await box(), { key: "Enter", keyCode: 229 });
    expect(posted()).toBeUndefined();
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

    it("attaches files dropped outside the form", async () => {
      serve();
      view();
      await box();
      fireEvent.drop(document.body, {
        dataTransfer: {
          types: ["Files"],
          files: [png("a.png")],
          dropEffect: "none",
        },
      });
      await waitFor(() => expect(thumbs()).toEqual(["a.png"]));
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
          { id: ia, name: "a.png", mediaType: "image/png", blob: a },
          { id: ib, name: "b c.png", mediaType: "image/png", blob: b },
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

  describe("spec", () => {
    const c = en.composer;
    const DS = "deepseek/deepseek-v4-flash";
    const SONNET = "claude-sonnet-5-5";
    // Opus and Sonnet may write a spec, Haiku, DeepSeek and the composition not.
    const specCatalog: AgentCatalog = {
      ...catalog,
      providers: [
        {
          ...catalog.providers[0],
          models: [
            {
              id: "claude-opus-5-5",
              label: "Opus 5.5",
              spec: true,
              specReviewers: ["DeepSeek Flash", "MiMo-V2.6-Pro"],
            },
            {
              id: SONNET,
              label: "Sonnet 5.5",
              spec: true,
              specReviewers: ["DeepSeek Flash"],
            },
            { id: "claude-haiku-5-5", label: "Haiku 5.5" },
          ],
          compositions: [
            {
              id: "orchestrated",
              available: true,
              orchestrator: { name: "orchestrator", model: "claude-opus-5-5" },
              subagents: [],
            },
          ],
        },
        {
          ...catalog.providers[1],
          available: true,
          models: [{ id: DS, label: "DeepSeek Flash", via: "deepseek" }],
          defaultModel: DS,
        },
      ],
    };
    const specBox = () => screen.findByLabelText(c.specPlaceholder);
    const specTab = () => screen.findByRole("tab", { name: c.kindSpec });
    const buildTab = () => screen.findByRole("tab", { name: c.kindBuild });
    const specIn = (project: string) =>
      c.specIn.replace("{{project}}", project);
    const summary = (over: Partial<SessionSummary>): SessionSummary => ({
      id: "x",
      projectId: "p1",
      title: "t",
      titlePending: false,
      provider: "claude",
      model: "claude-opus-5-5",
      mode: "plan",
      kind: "spec",
      status: "idle",
      unseen: false,
      repos: [],
      branch: "",
      backgroundTasks: 0,
      lastActivityAt: "2026-12-12T10:00:00Z",
      createdAt: "2026-12-10T10:00:00Z",
      ...over,
    });
    // A ready spec of riptide, and one already built (its plan is frozen).
    const readySpec = summary({
      id: "limits",
      title: "Rate limits",
      specApprovedAt: "2026-12-12T14:35:00Z",
    });
    const builtSpec = summary({
      id: "built",
      title: "Built spec",
      builtBy: "bld",
    });

    it("starts as Spec and sends its kind", async () => {
      serve(specCatalog);
      const props = view();
      expect(await specTab()).toHaveAttribute("aria-selected", "true");
      expect(await buildTab()).toHaveAttribute("aria-selected", "false");
      expect(screen.getByText(c.kindSpecHint)).toBeInTheDocument();
      fireEvent.change(await specBox(), { target: { value: "Go" } });
      fireEvent.click(screen.getByRole("button", { name: specIn("riptide") }));
      await waitFor(() => expect(props.onCreated).toHaveBeenCalled());
      expect(posted()).toMatchObject({ kind: "spec" });
    });

    it("falls back to Build without a model that can write a spec", async () => {
      serve(catalog);
      const props = view();
      expect(await buildTab()).toHaveAttribute("aria-selected", "true");
      expect(await specTab()).toHaveAttribute("aria-selected", "false");
      expect(screen.getByText(c.kindBuildHint)).toBeInTheDocument();
      fireEvent.change(await box(), { target: { value: "Go" } });
      fireEvent.click(startButton());
      await waitFor(() => expect(props.onCreated).toHaveBeenCalled());
      expect(posted()).not.toHaveProperty("kind");
    });

    it("is Spec once a late catalog answers, and stays", async () => {
      let release: () => void = () => {};
      const hold = new Promise<void>((r) => (release = r));
      fetchMock.mockImplementation(async (input) => {
        if (String(input) === "/api/agents") {
          await hold;
          return json(200, specCatalog);
        }
        return json(404, { code: "not_found" });
      });
      view();
      expect(await screen.findByText(c.catalogLoading)).toBeInTheDocument();
      // Nothing starts before the catalog answers.
      expect(screen.queryByLabelText(c.specPlaceholder)).toBeNull();
      expect(screen.queryByLabelText(c.startPlaceholder)).toBeNull();
      expect(screen.queryByRole("tablist", { name: c.kindLabel })).toBeNull();
      release();
      expect(await specTab()).toHaveAttribute("aria-selected", "true");
      fireEvent.change(await specBox(), { target: { value: "Limits" } });
      expect(await specTab()).toHaveAttribute("aria-selected", "true");
    });

    it("keeps the default kind when the catalog is read again", async () => {
      serve(catalog);
      const { props, rerender } = viewWithRerender();
      expect(await buildTab()).toHaveAttribute("aria-selected", "true");
      fireEvent.change(await box(), { target: { value: "Go" } });
      // A token was added in Settings: the catalog read again on show knows
      // a spec-capable model. Its label marks the read's landing.
      serve({
        ...specCatalog,
        providers: [
          {
            ...specCatalog.providers[0],
            models: [
              {
                id: "claude-opus-5-5",
                label: "Opus 5.6",
                spec: true,
                specReviewers: ["DeepSeek Flash"],
              },
            ],
          },
        ],
      });
      rerender({ ...props, hidden: true });
      rerender({ ...props, hidden: false });
      await screen.findByRole("button", {
        name: "Model: Opus 5.6, Claude Code",
      });
      // The default is latched: Build stays, with the draft and no kind.
      expect(await buildTab()).toHaveAttribute("aria-selected", "true");
      expect(await box()).toHaveValue("Go");
      fireEvent.click(startButton());
      await waitFor(() => expect(props.onCreated).toHaveBeenCalled());
      expect(posted()).not.toHaveProperty("kind");
    });

    it("shows the shelf on Build alone", async () => {
      serve(specCatalog);
      view({ sessions: [readySpec] });
      expect(await specTab()).toHaveAttribute("aria-selected", "true");
      expect(screen.queryByRole("region", { name: c.readySpecs })).toBeNull();
      fireEvent.click(await buildTab());
      expect(
        await screen.findByRole("region", { name: c.readySpecs }),
      ).toBeInTheDocument();
    });

    it("a build pick later stands over the default and the owner's choice of Spec", async () => {
      serve(specCatalog);
      const { props, rerender } = viewWithRerender({
        sessions: [readySpec],
      });
      expect(await specTab()).toHaveAttribute("aria-selected", "true");
      // The owner chooses Build, then Spec.
      fireEvent.click(await buildTab());
      fireEvent.click(await specTab());
      rerender({
        ...props,
        sessions: [readySpec],
        specPick: { id: "limits", seq: 1, as: "simple" },
      });
      expect(screen.queryByRole("tablist", { name: c.kindLabel })).toBeNull();
      expect(
        await screen.findByLabelText(c.fromSpecPlaceholder),
      ).toBeInTheDocument();
      expect(screen.queryByLabelText(c.specPlaceholder)).toBeNull();
    });

    it("a revision pick stands on Spec, without the switch once the list knows it", async () => {
      serve(specCatalog);
      const { props, rerender } = viewWithRerender();
      // The owner chose Build first.
      fireEvent.click(await buildTab());
      // The pick arrives before the list knows the spec: Spec, as the pick
      // wrote the choice, with the switch still there.
      rerender({ ...props, specPick: { id: "built", seq: 1, as: "revise" } });
      expect(await specTab()).toHaveAttribute("aria-selected", "true");
      expect(await specBox()).toBeInTheDocument();
      expect(
        await screen.findByRole("tablist", { name: c.kindLabel }),
      ).toBeInTheDocument();
      rerender({
        ...props,
        sessions: [builtSpec],
        specPick: { id: "built", seq: 1, as: "revise" },
      });
      expect(screen.queryByRole("tablist", { name: c.kindLabel })).toBeNull();
      expect(
        await screen.findByLabelText(c.revisePlaceholder),
      ).toBeInTheDocument();
      expect(screen.queryByLabelText(c.startPlaceholder)).toBeNull();
    });

    it("an unknown spec pick leaves the kind free and the switch up", async () => {
      serve(specCatalog);
      const { props, rerender } = viewWithRerender();
      rerender({ ...props, specPick: { id: "gone", seq: 1, as: "simple" } });
      // The pick wrote Build; the switch is there and switches.
      expect(await buildTab()).toHaveAttribute("aria-selected", "true");
      expect(
        await screen.findByRole("tablist", { name: c.kindLabel }),
      ).toBeInTheDocument();
      fireEvent.keyDown(await box(), { key: "Tab", shiftKey: true });
      expect(await specTab()).toHaveAttribute("aria-selected", "true");
    });

    it("switches spec and build on Shift+Tab, in the box and with the focus on nothing", async () => {
      serve(specCatalog);
      view();
      const typed = await specBox();
      fireEvent.change(typed, { target: { value: "Limits" } });
      // In the box: the key does not move the focus back, the text stays.
      expect(fireEvent.keyDown(typed, { key: "Tab", shiftKey: true })).toBe(
        false,
      );
      expect(await buildTab()).toHaveAttribute("aria-selected", "true");
      expect(await box()).toHaveValue("Limits");
      // With the focus on nothing, as after a click into the page.
      (document.activeElement as HTMLElement | null)?.blur();
      expect(
        fireEvent.keyDown(document.body, { key: "Tab", shiftKey: true }),
      ).toBe(false);
      expect(await specTab()).toHaveAttribute("aria-selected", "true");
      expect(await specBox()).toHaveValue("Limits");
    });

    it("switches once for a held Shift+Tab", async () => {
      serve(specCatalog);
      view();
      const typed = await specBox();
      fireEvent.keyDown(typed, { key: "Tab", shiftKey: true });
      expect(await buildTab()).toHaveAttribute("aria-selected", "true");
      const held = await box();
      // The repeats neither flip back nor move the focus.
      expect(
        fireEvent.keyDown(held, { key: "Tab", shiftKey: true, repeat: true }),
      ).toBe(false);
      expect(await buildTab()).toHaveAttribute("aria-selected", "true");
    });

    it("starts anew under a new client id when the kind changes after a lost answer", async () => {
      const ids = ["id-1", "id-2"];
      vi.spyOn(crypto, "randomUUID").mockImplementation(
        () =>
          ids.shift() as `${string}-${string}-${string}-${string}-${string}`,
      );
      const bodies: { kind?: string; message: { clientId: string } }[] = [];
      fetchMock.mockImplementation(async (input, init) => {
        if (String(input) === "/api/agents") return json(200, specCatalog);
        if (init?.method === "POST") {
          bodies.push(JSON.parse(String(init.body)));
          throw new TypeError("network");
        }
        return json(404, { code: "not_found" });
      });
      view({ onAnswerLost: () => Promise.resolve() });
      fireEvent.change(await specBox(), { target: { value: "Go" } });
      fireEvent.click(screen.getByRole("button", { name: specIn("riptide") }));
      await screen.findByText(c.startLost, { exact: false });
      fireEvent.keyDown(await specBox(), { key: "Tab", shiftKey: true });
      expect(await buildTab()).toHaveAttribute("aria-selected", "true");
      expect(screen.queryByText(c.startLost, { exact: false })).toBeNull();
      const write = screen.getByRole("button", { name: startIn("riptide") });
      await waitFor(() => expect(write).toBeEnabled());
      fireEvent.click(write);
      await waitFor(() => expect(bodies).toHaveLength(2));
      expect(bodies.map((b) => [b.kind, b.message.clientId])).toEqual([
        ["spec", "id-1"],
        [undefined, "id-2"],
      ]);
    });

    it("writes a spec on a spec model, in plan, and leaves the remembered model", async () => {
      window.localStorage.setItem(
        PREFS_KEY,
        JSON.stringify({ provider: "claude", model: "claude-haiku-5-5" }),
      );
      serve(specCatalog);
      const props = view();
      expect(await specTab()).toHaveAttribute("aria-selected", "true");
      // The arrow keys move between the kinds.
      fireEvent.keyDown(await specTab(), { key: "ArrowRight" });
      expect(await buildTab()).toHaveAttribute("aria-selected", "true");
      fireEvent.keyDown(await buildTab(), { key: "ArrowLeft" });
      expect(await specTab()).toHaveAttribute("aria-selected", "true");
      expect(screen.getByText(c.kindSpecHint)).toBeInTheDocument();
      expect(
        screen.getByText(
          (_, el) =>
            el?.tagName === "P" &&
            el.textContent === "What needs a spec in riptide?",
        ),
      ).toBeInTheDocument();
      // Haiku is remembered, but cannot write a spec: the catalog's default.
      expect(
        screen.getByRole("button", { name: "Model: Opus 5.5, Claude Code" }),
      ).toBeInTheDocument();
      expect(
        screen.queryByRole("button", { name: /^Permission mode/ }),
      ).toBeNull();
      expect(screen.getByText(c.specTools)).toBeInTheDocument();
      // One model: no line says who does what.
      expect(who()).toBeNull();

      fireEvent.click(screen.getByRole("button", { name: /^Model:/ }));
      const items = within(screen.getByRole("menu"))
        .getAllByRole("menuitemradio")
        .map((i) => i.textContent);
      expect(items).toHaveLength(2);
      expect(items[0]).toContain("Opus 5.5");
      expect(items[1]).toContain("Sonnet 5.5");
      fireEvent.click(
        screen.getByRole("menuitemradio", { name: /Sonnet 5.5/ }),
      );

      fireEvent.change(await specBox(), { target: { value: "Rate limits" } });
      const send = screen.getByRole("button", { name: specIn("riptide") });
      await waitFor(() => expect(send).toBeEnabled());
      fireEvent.click(send);
      await waitFor(() => expect(props.onCreated).toHaveBeenCalled());
      expect(posted()).toMatchObject({
        kind: "spec",
        mode: "plan",
        provider: "claude",
        model: SONNET,
      });
      expect(JSON.parse(window.localStorage.getItem(PREFS_KEY)!)).toEqual({
        projectId: "p1",
        provider: "claude",
        model: "claude-haiku-5-5",
      });
    });

    it.each([
      [
        "a composition as the project's default",
        "orchestrated",
        "",
        "Opus 5.5, Claude Code",
        { model: "orchestrated" },
      ],
      [
        "Haiku as the owner's default, Sonnet remembered",
        "",
        "claude-haiku-5-5",
        "Sonnet 5.5, Claude Code",
        { provider: "claude", model: SONNET },
      ],
      [
        "Haiku as the owner's default and DeepSeek, remembered",
        "",
        "claude-haiku-5-5",
        "Opus 5.5, Claude Code",
        { provider: "opencode", model: DS },
      ],
    ])("skips %s", async (_, project, owner, label, remembered) => {
      window.localStorage.setItem(PREFS_KEY, JSON.stringify(remembered));
      ownerDefault = owner;
      serve(specCatalog);
      view({ projects: withDefaults(project) });
      expect(
        await screen.findByRole("button", { name: `Model: ${label}` }),
      ).toBeInTheDocument();
    });

    describe("on Fable or Opus", () => {
      const FABLE = "claude-fable-5-2";
      const withFable: AgentCatalog = {
        ...specCatalog,
        providers: [
          {
            ...specCatalog.providers[0],
            models: [
              ...specCatalog.providers[0].models,
              { id: FABLE, label: "Fable 5.2", spec: true },
            ],
          },
          specCatalog.providers[1],
        ],
      };
      const model = (label: string) =>
        screen.findByRole("button", { name: `Model: ${label}, Claude Code` });

      it.each([
        ["below 90 %", { utilization: 0.89 }, "Fable 5.2"],
        ["at 90 %", { utilization: 0.9 }, "Opus 5.5"],
        ["refused", { status: "rejected" }, "Opus 5.5"],
        ["not reported", null, "Fable 5.2"],
        ["not readable", undefined, "Fable 5.2"],
      ])("begins by Fable's limit: %s", async (_, limit, label) => {
        // Sonnet as the stored default is a build's: the rule stands over it.
        ownerDefault = SONNET;
        fableLimit = limit;
        serve(withFable);
        const props = view();
        fireEvent.change(await specBox(), { target: { value: "Go" } });
        const send = screen.getByRole("button", { name: specIn("riptide") });
        await waitFor(() => expect(send).toBeEnabled());
        // A build keeps its own default.
        fireEvent.click(await buildTab());
        expect(await model("Sonnet 5.5")).toBeInTheDocument();
        fireEvent.click(await specTab());
        expect(await model(label)).toBeInTheDocument();
        fireEvent.click(
          screen.getByRole("button", { name: specIn("riptide") }),
        );
        await waitFor(() => expect(props.onCreated).toHaveBeenCalled());
        expect(posted()).toMatchObject({
          kind: "spec",
          model: label === "Fable 5.2" ? FABLE : "claude-opus-5-5",
        });
      });

      it("leaves the owner's pick alone and waits for the limit", async () => {
        let answer = () => {};
        limitHold = new Promise((r) => (answer = r));
        fableLimit = { utilization: 0.95 };
        serve(withFable);
        view();
        fireEvent.change(await specBox(), { target: { value: "Go" } });
        fireEvent.click(await model("Fable 5.2"));
        fireEvent.click(
          screen.getByRole("menuitemradio", { name: /Sonnet 5.5/ }),
        );
        const send = screen.getByRole("button", { name: specIn("riptide") });
        expect(send).toBeDisabled();
        answer();
        await waitFor(() => expect(send).toBeEnabled());
        expect(await model("Sonnet 5.5")).toBeInTheDocument();
      });

      it("keeps the usual default on an API key, which has no such limit", async () => {
        fableLimit = { utilization: 0.1 };
        serve({
          ...withFable,
          providers: [
            { ...withFable.providers[0], claudeAuths: ["api_key"] },
            withFable.providers[1],
          ],
        });
        view();
        expect(await model("Opus 5.5")).toBeInTheDocument();
      });

      it("leaves Fable once the API key is picked in the form", async () => {
        fableLimit = { utilization: 0.1 };
        serve({
          ...withFable,
          providers: [
            {
              ...withFable.providers[0],
              claudeAuths: ["subscription_token", "api_key"],
            },
            withFable.providers[1],
          ],
        });
        view();
        expect(await model("Fable 5.2")).toBeInTheDocument();
        fireEvent.click(
          screen.getByRole("button", {
            name: c.claudeAuthOf.replace("{{auth}}", c.authSubscriptionToken),
          }),
        );
        fireEvent.click(
          screen.getByRole("menuitemradio", { name: new RegExp(c.authApiKey) }),
        );
        expect(await model("Opus 5.5")).toBeInTheDocument();
      });
    });

    it("blocks the start when no model can write a spec", async () => {
      serve(catalog);
      view();
      fireEvent.click(await specTab());
      expect(screen.getByText(c.specNoModel)).toBeInTheDocument();
      expect(screen.queryByRole("button", { name: /^Model:/ })).toBeNull();
      fireEvent.change(await specBox(), { target: { value: "Go" } });
      expect(
        screen.getByRole("button", { name: specIn("riptide") }),
      ).toBeDisabled();
      // Build still starts on its model.
      fireEvent.click(await buildTab());
      expect(screen.queryByText(c.specNoModel)).toBeNull();
      await waitFor(() => expect(startButton()).toBeEnabled());
    });
  });

  describe("from a spec", () => {
    const c = en.composer;
    const orchestrated = en.common.agentOrchestratedClaude;
    // The catalog with Claude's composition.
    const compCatalog: AgentCatalog = {
      ...catalog,
      providers: [
        {
          ...catalog.providers[0],
          compositions: [
            {
              id: "orchestrated",
              available: true,
              orchestrator: { name: "orchestrator", model: "claude-opus-5-5" },
              subagents: [],
            },
          ],
        },
        catalog.providers[1],
      ],
    };
    const summary = (over: Partial<SessionSummary>): SessionSummary => ({
      id: "x",
      projectId: "p1",
      title: "t",
      titlePending: false,
      provider: "claude",
      model: "claude-opus-5-5",
      mode: "plan",
      kind: "spec",
      status: "idle",
      unseen: false,
      repos: [],
      branch: "",
      backgroundTasks: 0,
      lastActivityAt: "2026-12-12T10:00:00Z",
      createdAt: "2026-12-10T10:00:00Z",
      ...over,
    });
    const planStep = (version: number) => ({
      steps: [
        { id: "plan" as const, state: "done" as const, round: 1, version },
      ],
    });
    const sessions: SessionSummary[] = [
      summary({
        id: "older",
        title: "Sandbox disk usage",
        specApprovedAt: "2026-12-11T09:00:00Z",
      }),
      summary({
        id: "limits",
        title: "Rate limits",
        specApprovedAt: "2026-12-12T14:35:00Z",
        course: planStep(3),
      }),
      // Not ready: not approved, archived, a build, another project's.
      summary({ id: "draft", title: "Still planning" }),
      summary({
        id: "gone",
        title: "Archived spec",
        specApprovedAt: "2026-12-12T15:00:00Z",
        archivedAt: "2026-12-12T16:00:00Z",
      }),
      summary({ id: "bld", title: "A build", kind: "build" }),
      summary({
        id: "harbor",
        projectId: "p2",
        title: "Harbor spec",
        specApprovedAt: "2026-12-12T15:00:00Z",
      }),
    ];
    const shelf = () => screen.findByRole("region", { name: c.readySpecs });
    const buildFrom = (title: string) =>
      within(
        screen
          .getByText(title, { selector: ".spec-row-t" })
          .closest("li") as HTMLElement,
      ).getByRole("button", { name: c.specBuild });
    const chip = (title: string) => c.fromSpecChip.replace("{{title}}", title);
    const modelButton = () => screen.getByRole("button", { name: /^Model:/ });
    const composition = () =>
      screen.getByRole("menuitemradio", {
        name: (n) => n.startsWith(orchestrated),
      });

    it("lists the project's approved specs, newest approval first", async () => {
      serve(compCatalog);
      view({ sessions });
      const rows = within(await shelf()).getAllByRole("listitem");
      expect(
        rows.map((r) => r.querySelector(".spec-row-t")?.textContent),
      ).toEqual(["Rate limits", "Sandbox disk usage"]);
      expect(rows[0]).toHaveTextContent("v3 · approved 12.12.2026");
      expect(rows[1]).toHaveTextContent("approved 11.12.2026");
      expect(rows[1]).not.toHaveTextContent(/v\d/);
      // Another project's: its own.
      pickIn("p2");
      await waitFor(async () =>
        expect(
          within(await shelf())
            .getAllByRole("listitem")
            .map((r) => r.querySelector(".spec-row-t")?.textContent),
        ).toEqual(["Harbor spec"]),
      );
    });

    it("shows no shelf without a ready spec, nor for a spec session", async () => {
      serve(compCatalog);
      view({ sessions: [sessions[2], sessions[3]] });
      await box();
      expect(screen.queryByRole("region", { name: c.readySpecs })).toBeNull();
      cleanup();
      view({ sessions });
      await shelf();
      fireEvent.click(screen.getByRole("tab", { name: c.kindSpec }));
      expect(screen.queryByRole("region", { name: c.readySpecs })).toBeNull();
    });

    it("sends the spec picked, in auto, and takes it out again", async () => {
      serve(compCatalog);
      const base = fetchMock.getMockImplementation()!;
      fetchMock.mockImplementation(async (input, init) =>
        String(input) === "/api/projects/p1/ideas"
          ? json(200, [
              {
                id: "i1",
                projectId: "p1",
                text: "Dark mode",
                createdAt: "2026-12-10T10:00:00Z",
              },
            ])
          : base(input, init),
      );
      const props = view({ sessions });
      await shelf();
      const ideas = { name: c.ideasOf.replace("{{project}}", "riptide") };
      expect(await screen.findByRole("region", ideas)).toBeInTheDocument();
      fireEvent.click(buildFrom("Rate limits"));
      expect(screen.getByText(chip("Rate limits"))).toBeInTheDocument();
      expect(screen.getByRole("button", { name: c.specInBox })).toHaveAttribute(
        "aria-pressed",
        "true",
      );
      const field = await screen.findByLabelText(c.fromSpecPlaceholder);
      // Auto, and no choice: a build from a spec never plans. Nor ideas: the
      // spec's plan is the task.
      expect(
        screen.getByRole("img", { name: "Permission mode: Auto" }),
      ).toHaveAttribute("title", c.modeFromSpec);
      expect(
        screen.queryByRole("button", { name: /^Permission mode:/ }),
      ).toBeNull();
      expect(screen.queryByRole("region", ideas)).toBeNull();
      // Out and in again: the chip's button, then the shelf's.
      fireEvent.click(
        screen.getByRole("button", {
          name: c.fromSpecRemove.replace("{{title}}", "Rate limits"),
        }),
      );
      expect(screen.queryByText(chip("Rate limits"))).toBeNull();
      expect(
        screen.getByRole("button", { name: "Permission mode: Plan" }),
      ).toBeInTheDocument();
      expect(screen.getByRole("region", ideas)).toBeInTheDocument();
      fireEvent.click(buildFrom("Rate limits"));

      // A message only adds to the plan.
      await waitFor(() => expect(startButton()).toBeEnabled());
      fireEvent.change(field, { target: { value: "Start with the table" } });
      await waitFor(() => expect(startButton()).toBeEnabled());
      fireEvent.click(startButton());
      await waitFor(() => expect(props.onCreated).toHaveBeenCalled());
      expect(posted()).toMatchObject({
        projectId: "p1",
        model: "claude-opus-5-5",
        mode: "auto",
        specId: "limits",
      });
    });

    it("fixes the kind while a spec is picked", async () => {
      serve(compCatalog);
      view({ sessions });
      await shelf();
      fireEvent.click(buildFrom("Rate limits"));
      const field = await screen.findByLabelText(c.fromSpecPlaceholder);
      expect(screen.queryByRole("tablist", { name: c.kindLabel })).toBeNull();
      expect(field).not.toHaveAttribute("aria-keyshortcuts");
      // Shift+Tab does what it always does; the chip stays.
      expect(fireEvent.keyDown(field, { key: "Tab", shiftKey: true })).toBe(
        true,
      );
      expect(
        fireEvent.keyDown(field, { key: "Tab", shiftKey: true, repeat: true }),
      ).toBe(true);
      expect(screen.getByText(chip("Rate limits"))).toBeInTheDocument();
      // Out of the box, the kind is free again.
      fireEvent.click(
        screen.getByRole("button", {
          name: c.fromSpecRemove.replace("{{title}}", "Rate limits"),
        }),
      );
      expect(
        screen.getByRole("tablist", { name: c.kindLabel }),
      ).toBeInTheDocument();
      expect(screen.getByLabelText(c.startPlaceholder)).toHaveAttribute(
        "aria-keyshortcuts",
        "Shift+Tab",
      );
    });

    it("starts from a spec with no text", async () => {
      serve(compCatalog);
      const props = view({ sessions });
      await shelf();
      fireEvent.click(buildFrom("Rate limits"));
      await waitFor(() => expect(startButton()).toBeEnabled());
      fireEvent.click(startButton());
      await waitFor(() => expect(props.onCreated).toHaveBeenCalled());
      expect(posted()).toMatchObject({
        specId: "limits",
        message: { text: "" },
      });
      // The echo shows the spec's card, not the bare line.
      expect(props.onCreated.mock.calls[0][1]).toMatchObject({
        text: "",
        spec: { sessionId: "limits", title: "Rate limits", plan: "" },
      });
    });

    it("needs text without a spec", async () => {
      serve(compCatalog);
      view({ sessions });
      await shelf();
      fireEvent.click(buildFrom("Rate limits"));
      fireEvent.click(screen.getByRole("button", { name: c.specInBox }));
      await box();
      expect(startButton()).toBeDisabled();
    });

    it("sends no spec once it is taken out", async () => {
      serve(compCatalog);
      const props = view({ sessions });
      await shelf();
      fireEvent.click(buildFrom("Rate limits"));
      fireEvent.click(screen.getByRole("button", { name: c.specInBox }));
      expect(screen.queryByText(chip("Rate limits"))).toBeNull();
      fireEvent.change(await box(), { target: { value: "Go" } });
      await waitFor(() => expect(startButton()).toBeEnabled());
      fireEvent.click(startButton());
      await waitFor(() => expect(props.onCreated).toHaveBeenCalled());
      expect(posted()).not.toHaveProperty("specId");
      expect(posted()).toMatchObject({ mode: "plan" });
    });

    it("offers compositions only with a spec, and falls back when it goes", async () => {
      serve(compCatalog);
      const props = view({ sessions });
      await shelf();
      fireEvent.click(modelButton());
      expect(composition()).toBeDisabled();
      expect(
        within(screen.getByRole("menu")).getByText(c.compositionsNeedSpec),
      ).toBeInTheDocument();
      // The keys skip it: End lands on the last enabled model.
      fireEvent.keyDown(screen.getByRole("menu"), { key: "End" });
      expect(document.activeElement).toHaveTextContent("Haiku 5.5");
      fireEvent.click(composition());
      expect(modelButton()).toHaveAccessibleName(
        "Model: Opus 5.5, Claude Code",
      );
      fireEvent.keyDown(screen.getByRole("menu"), { key: "Escape" });

      fireEvent.click(buildFrom("Rate limits"));
      fireEvent.click(modelButton());
      expect(composition()).toBeEnabled();
      expect(
        within(screen.getByRole("menu")).queryByText(c.compositionsNeedSpec),
      ).toBeNull();
      fireEvent.click(composition());
      expect(modelButton()).toHaveAccessibleName(
        `Model: ${orchestrated}, Claude Code`,
      );
      // An orchestrated start from a spec runs in auto too, not a choice.
      expect(
        screen.getByRole("img", { name: "Permission mode: Auto" }),
      ).toBeInTheDocument();

      // Without the spec the composition gives way; back with it, it returns.
      fireEvent.click(screen.getByRole("button", { name: c.specInBox }));
      expect(modelButton()).toHaveAccessibleName(
        "Model: Opus 5.5, Claude Code",
      );
      fireEvent.click(buildFrom("Rate limits"));
      expect(modelButton()).toHaveAccessibleName(
        `Model: ${orchestrated}, Claude Code`,
      );

      fireEvent.change(await screen.findByLabelText(c.fromSpecPlaceholder), {
        target: { value: "Build it" },
      });
      await waitFor(() => expect(startButton()).toBeEnabled());
      fireEvent.click(startButton());
      await waitFor(() => expect(props.onCreated).toHaveBeenCalled());
      expect(posted()).toMatchObject({
        model: "orchestrated",
        mode: "auto",
        specId: "limits",
      });
    });

    it("stands in for a remembered composition without a spec, and keeps it remembered", async () => {
      window.localStorage.setItem(
        PREFS_KEY,
        JSON.stringify({ provider: "claude", model: "orchestrated" }),
      );
      serve(compCatalog);
      const props = view({ sessions });
      await shelf();
      expect(modelButton()).toHaveAccessibleName(
        "Model: Opus 5.5, Claude Code",
      );
      fireEvent.change(await box(), { target: { value: "Go" } });
      await waitFor(() => expect(startButton()).toBeEnabled());
      fireEvent.click(startButton());
      await waitFor(() => expect(props.onCreated).toHaveBeenCalled());
      expect(posted()).toMatchObject({ model: "claude-opus-5-5" });
      expect(posted()).not.toHaveProperty("specId");
      expect(JSON.parse(window.localStorage.getItem(PREFS_KEY)!)).toEqual({
        projectId: "p1",
        provider: "claude",
        model: "orchestrated",
      });
    });

    it("builds a picked spec on its own model, a remembered composition aside", async () => {
      window.localStorage.setItem(
        PREFS_KEY,
        JSON.stringify({ provider: "claude", model: "orchestrated" }),
      );
      serve(compCatalog);
      view({ sessions });
      await shelf();
      fireEvent.click(buildFrom("Rate limits"));
      expect(modelButton()).toHaveAccessibleName(
        "Model: Opus 5.5, Claude Code",
      );
    });

    it("starts the way the Build step picked, and says who does what", async () => {
      const claude = compCatalog.providers[0];
      serve({
        ...compCatalog,
        providers: [
          {
            ...claude,
            compositions: [
              {
                ...claude.compositions![0],
                subagents: [
                  { name: "explorer", model: "claude-haiku-5-5" },
                  { name: "implementer", model: "claude-haiku-5-5" },
                  { name: "code-reviewer", model: "claude-opus-5-5" },
                ],
              },
            ],
          },
          compCatalog.providers[1],
        ],
      });
      const props = view({
        sessions,
        specPick: { id: "limits", seq: 1, as: "orchestrated" },
      });
      await waitFor(() =>
        expect(modelButton()).toHaveAccessibleName(
          `Model: ${orchestrated}, Claude Code`,
        ),
      );
      // The explorer is left out: only a help.
      expect(who()).toHaveTextContent(
        "Opus 5.5 orchestrates · Haiku 5.5 builds · Opus 5.5 reviews the code",
      );
      await waitFor(() => expect(startButton()).toBeEnabled());
      fireEvent.click(startButton());
      await waitFor(() => expect(props.onCreated).toHaveBeenCalled());
      expect(posted()).toMatchObject({
        model: "orchestrated",
        specId: "limits",
        message: { text: "" },
      });
    });

    it("holds an orchestrated build without a composition until a model is picked", async () => {
      serve(catalog);
      view({
        sessions,
        specPick: { id: "limits", seq: 1, as: "orchestrated" },
      });
      expect(await screen.findByText(c.compositionNone)).toBeInTheDocument();
      expect(startButton()).toBeDisabled();
      fireEvent.click(modelButton());
      fireEvent.click(screen.getByRole("menuitemradio", { name: /Opus 5.5/ }));
      await waitFor(() => expect(startButton()).toBeEnabled());
      expect(screen.queryByText(c.compositionNone)).toBeNull();
    });

    it("begins a build on the spec's repositories, and keeps another choice", async () => {
      serve(compCatalog);
      const props = view({
        // GitHub's spelling; a session names its repositories in lower case.
        projects: [
          {
            ...projects[0],
            repos: [
              projects[0].repos[0],
              { ...projects[0].repos[1], fullName: "dev/Riptide-Docs" },
            ],
          },
        ],
        sessions: sessions.map((x) =>
          x.id === "limits" ? { ...x, repos: ["riptide-docs"] } : x,
        ),
        specPick: { id: "limits", seq: 1, as: "simple" },
      });
      expect(await screen.findByText(c.startHintFromSpec)).toBeInTheDocument();
      const repo = (name: string) => screen.getByRole("checkbox", { name });
      expect(repo("dev/riptide")).not.toBeChecked();
      expect(repo("dev/Riptide-Docs")).toBeChecked();
      fireEvent.click(repo("dev/riptide"));
      await waitFor(() => expect(startButton()).toBeEnabled());
      fireEvent.click(startButton());
      await waitFor(() => expect(props.onCreated).toHaveBeenCalled());
      expect(posted()).toMatchObject({ repoIds: ["r1", "r2"] });
    });

    it("forgets the Build step's way once the spec is taken out", async () => {
      serve(compCatalog);
      view({
        sessions,
        specPick: { id: "limits", seq: 1, as: "orchestrated" },
      });
      await waitFor(() =>
        expect(modelButton()).toHaveAccessibleName(
          `Model: ${orchestrated}, Claude Code`,
        ),
      );
      fireEvent.click(screen.getByRole("button", { name: c.specInBox }));
      fireEvent.click(buildFrom("Rate limits"));
      expect(modelButton()).toHaveAccessibleName(
        "Model: Opus 5.5, Claude Code",
      );
    });

    it("builds a Fable spec on Opus, unless picked otherwise", async () => {
      const FABLE = "claude-fable-5-2";
      serve({
        ...compCatalog,
        providers: [
          {
            ...compCatalog.providers[0],
            models: [
              { id: FABLE, label: "Fable 5.2", spec: true },
              ...compCatalog.providers[0].models,
            ],
          },
          ...compCatalog.providers.slice(1),
        ],
      });
      view({
        sessions: sessions.map((x) =>
          x.id === "limits" ? { ...x, model: FABLE } : x,
        ),
        specPick: { id: "limits", seq: 1, as: "simple" },
      });
      await waitFor(() =>
        expect(modelButton()).toHaveAccessibleName(
          "Model: Opus 5.5, Claude Code",
        ),
      );
      expect(who()).toBeNull();
      fireEvent.click(modelButton());
      fireEvent.click(screen.getByRole("menuitemradio", { name: /Fable 5.2/ }));
      expect(modelButton()).toHaveAccessibleName(
        "Model: Fable 5.2, Claude Code",
      );
    });

    it("starts a simple build on the spec's model", async () => {
      serve(compCatalog);
      const props = view({
        sessions: sessions.map((x) =>
          x.id === "limits" ? { ...x, model: "claude-haiku-5-5" } : x,
        ),
        specPick: { id: "limits", seq: 1, as: "simple" },
      });
      await waitFor(() =>
        expect(modelButton()).toHaveAccessibleName(
          "Model: Haiku 5.5, Claude Code",
        ),
      );
      fireEvent.click(startButton());
      await waitFor(() => expect(props.onCreated).toHaveBeenCalled());
      expect(posted()).toMatchObject({
        provider: "claude",
        model: "claude-haiku-5-5",
        specId: "limits",
      });
      expect(posted()).not.toHaveProperty("kind");
    });

    it("writes a revision of a built spec: a spec session naming it", async () => {
      serve({
        ...compCatalog,
        providers: [
          {
            ...compCatalog.providers[0],
            models: [
              {
                id: "claude-opus-5-5",
                label: "Opus 5.5",
                spec: true,
                specReviewers: ["DeepSeek Flash"],
              },
            ],
          },
          compCatalog.providers[1],
        ],
      });
      const built = sessions.map((x) =>
        x.id === "limits" ? { ...x, builtBy: "bld" } : x,
      );
      const props = view({
        sessions: built,
        specPick: { id: "limits", seq: 1, as: "revise" },
      });
      expect(
        await screen.findByText(
          c.reviseChip.replace("{{title}}", "Rate limits"),
        ),
      ).toBeInTheDocument();
      expect(screen.queryByRole("tab", { name: c.kindBuild })).toBeNull();
      expect(screen.queryByRole("region", { name: c.readySpecs })).toBeNull();
      fireEvent.change(screen.getByLabelText(c.revisePlaceholder), {
        target: { value: "Cover merge queues too" },
      });
      const write = screen.getByRole("button", { name: c.reviseIn });
      await waitFor(() => expect(write).toBeEnabled());
      fireEvent.click(write);
      await waitFor(() => expect(props.onCreated).toHaveBeenCalled());
      expect(posted()).toMatchObject({
        kind: "spec",
        revises: "limits",
        model: "claude-opus-5-5",
        mode: "plan",
        message: { text: "Cover merge queues too" },
      });
      expect(posted()).not.toHaveProperty("specId");
    });

    it("preselects the spec a link names, on its project, in Build", async () => {
      serve(compCatalog);
      view({ sessions, specPick: { id: "harbor", seq: 1 } });
      expect(await screen.findByText(chip("Harbor spec"))).toBeInTheDocument();
      expect(screen.getByText(startQuestion("harbor"))).toBeInTheDocument();
      // The chip stands in Build alone, the kind fixed with it.
      expect(screen.queryByRole("tablist", { name: c.kindLabel })).toBeNull();
    });

    it("picks the spec a later link names, from a spec session too", async () => {
      serve(compCatalog);
      const { props, rerender } = viewWithRerender({ sessions });
      await shelf();
      fireEvent.click(screen.getByRole("tab", { name: c.kindSpec }));
      rerender({ ...props, specPick: { id: "older", seq: 1 } });
      expect(
        await screen.findByText(chip("Sandbox disk usage")),
      ).toBeInTheDocument();
      // The chip stands in Build alone, the kind fixed with it.
      expect(screen.queryByRole("tablist", { name: c.kindLabel })).toBeNull();
    });

    it("waits for the list to know the linked spec", async () => {
      serve(compCatalog);
      const { props, rerender } = viewWithRerender({
        specPick: { id: "harbor", seq: 1 },
      });
      await box();
      expect(screen.queryByText(chip("Harbor spec"))).toBeNull();
      rerender({ ...props, sessions });
      expect(await screen.findByText(chip("Harbor spec"))).toBeInTheDocument();
      expect(screen.getByText(startQuestion("harbor"))).toBeInTheDocument();
    });

    it("tells a spec_required refusal as any other", async () => {
      fetchMock.mockImplementation(async (input, init) => {
        const url = String(input);
        if (url === "/api/agents") return json(200, compCatalog);
        if (url === "/api/sessions" && init?.method === "POST") {
          return json(409, { code: "spec_required", message: "spec" });
        }
        return json(404, { code: "not_found" });
      });
      render(
        withNotices(
          <NewSession
            projects={projects}
            sessions={sessions}
            onCreated={vi.fn()}
            onOpenSettings={vi.fn()}
            onOpenProjects={vi.fn()}
          />,
        ),
      );
      await shelf();
      fireEvent.click(buildFrom("Rate limits"));
      fireEvent.change(await screen.findByLabelText(c.fromSpecPlaceholder), {
        target: { value: "Go" },
      });
      await waitFor(() => expect(startButton()).toBeEnabled());
      fireEvent.click(startButton());
      expect(
        await screen.findByText(en.errors.spec_required),
      ).toBeInTheDocument();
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
    });

    function serveIdeas() {
      serve();
      const base = fetchMock.getMockImplementation()!;
      fetchMock.mockImplementation(async (input, init) => {
        const url = String(input);
        const method = init?.method ?? "GET";
        const list = /^\/api\/projects\/([^/]+)\/ideas$/.exec(url);
        if (!list) return base(input, init);
        const body = init?.body ? JSON.parse(String(init.body)) : undefined;
        asked.push(
          [method, url, body ? JSON.stringify(body) : ""].join(" ").trim(),
        );
        if (method === "GET") {
          const rows = [...(stored[list[1]] ?? [])];
          await listHold;
          return json(200, rows);
        }
        const row = idea("new", body.text, "12-11", { projectId: list[1] });
        stored[list[1]] = [row, ...(stored[list[1]] ?? [])];
        return json(201, row);
      });
    }

    const section = (project = "riptide") =>
      screen.findByRole("region", {
        name: c.ideasOf.replace("{{project}}", project),
      });
    // The rows on screen as "day text", top to bottom; the buttons left out.
    const rows = (el: HTMLElement) =>
      within(el)
        .queryAllByRole("listitem")
        .map(
          (li) =>
            `${li.querySelector(".idea-when")?.textContent ?? ""}${li.querySelector(".idea-text")?.textContent ?? ""}`,
        );
    const rowOf = (el: HTMLElement, text: string) =>
      within(el).getByText(text).closest("li")!;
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

    it("puts an idea into the box by its button, as a build or a spec", async () => {
      serveIdeas();
      view();
      const el = await section();
      const take = (label: string, text: string) =>
        within(rowOf(el, text)).getByRole("button", { name: label });
      // Only the open ideas have one.
      expect(
        within(el).getAllByRole("button", { name: c.ideaTake }),
      ).toHaveLength(2);
      fireEvent.click(take(c.ideaTake, "Search in tool output"));
      expect(await box()).toHaveValue("Search in tool output");

      fireEvent.change(await box(), { target: { value: "" } });
      fireEvent.click(screen.getByRole("tab", { name: c.kindSpec }));
      expect(within(el).getByText(c.ideasHintSpec)).toBeInTheDocument();
      expect(within(el).queryByRole("button", { name: c.ideaTake })).toBeNull();
      fireEvent.click(take(c.ideaTakeSpec, "Admin UI for downloads"));
      expect(await screen.findByLabelText(c.specPlaceholder)).toHaveValue(
        "Admin UI for downloads",
      );
      expect(screen.getByRole("tab", { name: c.kindSpec })).toHaveAttribute(
        "aria-selected",
        "true",
      );
      expect(posted()).toBeUndefined();
    });

    it("keeps an idea's new text when its save fails", async () => {
      serveIdeas();
      const base = fetchMock.getMockImplementation()!;
      fetchMock.mockImplementation(async (input, init) =>
        init?.method === "PATCH"
          ? json(500, { code: "internal" })
          : base(input, init),
      );
      view();
      const el = await section();
      const edit = () =>
        within(el).getByRole("textbox", { name: c.ideaEditLabel });
      fireEvent.click(
        within(rowOf(el, "Admin UI for downloads")).getByRole("button", {
          name: c.ideaEdit,
        }),
      );
      fireEvent.change(edit(), { target: { value: "Admin UI for uploads" } });
      fireEvent.keyDown(edit(), { key: "Enter" });
      expect(await screen.findByRole("alert")).toHaveTextContent(
        en.errors.internal,
      );
      expect(edit()).toHaveValue("Admin UI for uploads");
      // Escape drops it: the next edit starts from the stored text.
      fireEvent.keyDown(edit(), { key: "Escape" });
      fireEvent.click(
        within(rowOf(el, "Admin UI for downloads")).getByRole("button", {
          name: c.ideaEdit,
        }),
      );
      expect(edit()).toHaveValue("Admin UI for downloads");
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
  });
});
