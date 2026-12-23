import { useState } from "react";
import { act, fireEvent, render, screen, within } from "@testing-library/react";

import type {
  AgentCatalog,
  ApiKey,
  EgressOverview,
  McpServer,
  Profile,
} from "../api/types.gen";
import { resetCatalog } from "../composer/catalog";
import { SEP } from "../i18n/middot";
import { resources } from "../i18n/resources";
import { Notifications, resetNotices } from "../notify";
import type { SettingsTab } from "../shell/route";
import { normaliseInstructions, SettingsPage } from "./SettingsPage";

// A byte order mark, written by its code: as a literal it is invisible.
const bom = String.fromCharCode(0xfeff);

const en = resources.en.settings;

const profile: Profile = {
  gitName: "",
  gitEmail: "",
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

const token: ApiKey = {
  id: "k1",
  kind: "claude_token",
  label: "",
  envName: "CLAUDE_CODE_OAUTH_TOKEN",
  createdAt: "2026-11-26T13:05:00Z",
};

// The DeepSeek key OpenCode runs on.
const deepseek: ApiKey = {
  id: "k4",
  kind: "opencode_provider",
  provider: "deepseek",
  label: "",
  envName: "DEEPSEEK_API_KEY",
  createdAt: "2026-11-28T08:00:00Z",
};

// The Xiaomi MiMo key OpenCode runs on, the same kind as DeepSeek's.
const xiaomi: ApiKey = {
  id: "k7",
  kind: "opencode_provider",
  provider: "xiaomi",
  label: "",
  envName: "XIAOMI_API_KEY",
  createdAt: "2026-11-29T10:30:00Z",
};

// The agent catalog the default model is picked from.
const catalog: AgentCatalog = {
  modes: ["plan", "auto"],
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
      models: [
        { id: "opus", label: "Opus" },
        { id: "sonnet", label: "Sonnet" },
      ],
    },
  ],
};

interface Call {
  method: string;
  url: string;
  body?: unknown;
}

const json = (status: number, body?: unknown) =>
  new Response(body === undefined ? null : JSON.stringify(body), { status });

// The Network section's overview: the switch off.
const egress: EgressOverview = {
  enabled: false,
  mode: "off",
  state: "off",
  today: { connections: 0, blocked: 0, waiting: 0 },
  allowed: 0,
  blocked: 0,
  builtin: [],
  own: [],
  merge: [],
};

// The central MCP servers and which of them the signal settings name, as the
// server holds them now; afterEach empties both.
let mcpServers: McpServer[] = [];
let signalServerId = "";

const signalSettings = () => ({
  enabled: true,
  hasToken: false,
  tokenPrefix: "",
  model: "claude-opus-5-5",
  mcpServerId: signalServerId,
  projects: [],
});

// serve answers the first load (profile, connections, agent catalog), then
// each call with the next queued response. A profile given as a function is
// asked at every read: what the server holds now.
function serve(
  p: Profile | (() => Profile),
  keys: ApiKey[],
  answers: Response[] = [],
  github: () => unknown = () => ({ state: "disconnected" }),
) {
  const calls: Call[] = [];
  vi.stubGlobal(
    "fetch",
    vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const url = String(input);
      const method = init?.method ?? "GET";
      // The API tokens, deploy and MCP servers, harnesses, notifications and
      // signals sections read on their own; left out of calls.
      if (method === "GET" && url === "/api/tokens") return json(200, []);
      if (method === "GET" && url === "/api/deploy/servers") {
        return json(200, { servers: [] });
      }
      if (method === "GET" && url === "/api/mcp/servers") {
        return json(200, {
          servers: mcpServers.map((s) =>
            s.id === signalServerId ? { ...s, signalServer: true } : s,
          ),
        });
      }
      if (method === "GET" && url === "/api/signals/settings") {
        return json(200, signalSettings());
      }
      if (method === "GET" && url === "/api/projects") {
        return json(200, { items: [] });
      }
      if (method === "GET" && url === "/api/harnesses") return json(200, []);
      if (method === "GET" && url === "/api/push") {
        return json(200, { available: false, publicKey: "" });
      }
      if (method === "GET" && url === "/api/egress") return json(200, egress);
      if (method === "GET" && url === "/api/github/installations") {
        return json(200, { installations: [] });
      }
      calls.push({
        method,
        url,
        body: init?.body ? JSON.parse(String(init.body)) : undefined,
      });
      if (method === "GET" && url === "/api/profile") {
        return json(200, typeof p === "function" ? p() : p);
      }
      if (method === "GET" && url === "/api/connections") {
        return json(200, {
          github: github(),
          apiKeys: keys,
        });
      }
      if (method === "GET" && url === "/api/agents") return json(200, catalog);
      if (method === "PUT" && url === "/api/signals/settings") {
        signalServerId = JSON.parse(String(init?.body)).mcpServerId;
        return json(200, signalSettings());
      }
      const next = answers.shift();
      if (!next) throw new Error("no answer queued for " + url);
      return next;
    }),
  );
  return calls;
}

// renderPage shows the page bare (it holds its tab) or on one tab, as the
// test names it.
async function renderPage(tab?: SettingsTab) {
  await act(async () => {
    render(<SettingsPage tab={tab} />);
  });
}

const row = (name: string) => screen.getByRole("group", { name });
// toggle is a setting row's header: its label and value, open or not.
const toggle = (name: string) =>
  within(row(name)).getByRole("button", { name: new RegExp(`^${name}`) });
// openRow opens a setting's row for editing: queries within it.
const openRow = (name: string) => {
  if (toggle(name).getAttribute("aria-expanded") !== "true") {
    fireEvent.click(toggle(name));
  }
  return within(row(name));
};
// saveRow presses Save in a setting's open row.
const saveRow = (name: string) =>
  act(async () => {
    fireEvent.click(within(row(name)).getByRole("button", { name: en.save }));
  });
const isOpen = (name: string) =>
  toggle(name).getAttribute("aria-expanded") === "true";

const lastBody = (calls: Call[]) => calls[calls.length - 1].body;

beforeEach(() => {
  resetCatalog();
  // An action's outcome is told in the notices.
  render(<Notifications />);
});

afterEach(() => {
  vi.unstubAllGlobals();
  mcpServers = [];
  signalServerId = "";
  act(() => resetNotices());
});

describe("SettingsPage", () => {
  it("shows the profile and which secrets are stored, never a value", async () => {
    serve({ ...profile, gitName: "Jan", gitEmail: "jan@example.com" }, [token]);
    await renderPage();
    expect(toggle(en.gitName)).toHaveTextContent("Jan");
    expect(toggle(en.gitEmail)).toHaveTextContent("jan@example.com");
    fireEvent.click(screen.getByRole("tab", { name: en.tabConnections }));
    const claude = row(en.claudeToken);
    expect(within(claude).getByText(en.stored)).toBeInTheDocument();
    expect(
      within(claude).getByRole("button", { name: en.replace }),
    ).toBeInTheDocument();
    expect(
      within(row(en.anthropicKey)).getByText(en.notStored),
    ).toBeInTheDocument();
  });

  it("says when the page cannot load", async () => {
    vi.stubGlobal(
      "fetch",
      vi.fn(async (input: RequestInfo | URL) =>
        String(input) === "/api/agents"
          ? json(200, catalog)
          : json(503, { code: "sandbox_unavailable" }),
      ),
    );
    await renderPage();
    expect(screen.getByRole("alert")).toHaveTextContent(en.loadFailed);
  });

  it("saves a git identity field on its own and puts a refusal at its field", async () => {
    const calls = serve(
      profile,
      [],
      [
        json(400, { code: "invalid_request", field: "gitEmail" }),
        json(200, { ...profile, gitEmail: "jan@example.com" }),
      ],
    );
    await renderPage("general");
    const email = openRow(en.gitEmail).getByLabelText(en.gitEmail);
    fireEvent.change(email, { target: { value: "nope" } });
    await saveRow(en.gitEmail);
    expect(calls[calls.length - 1]).toEqual({
      method: "PATCH",
      url: "/api/profile",
      body: { gitEmail: "nope" },
    });
    expect(within(row(en.gitEmail)).getByRole("alert")).toHaveTextContent(
      en.invalidGitEmail,
    );
    expect(email).toHaveAttribute("aria-invalid", "true");
    fireEvent.change(email, { target: { value: "jan@example.com" } });
    await saveRow(en.gitEmail);
    expect(lastBody(calls)).toEqual({ gitEmail: "jan@example.com" });
    expect(screen.getByText(en.saved)).toBeInTheDocument();
    expect(isOpen(en.gitEmail)).toBe(false);
    expect(toggle(en.gitEmail)).toHaveTextContent("jan@example.com");
  });

  it("saves Claude's attribution switch alone", async () => {
    const calls = serve(
      profile,
      [],
      [json(200, { ...profile, claudeAttribution: true })],
    );
    await renderPage("agent");
    const box = within(row(en.attributionLabel)).getByRole("checkbox", {
      name: new RegExp(en.attribution),
    });
    expect(box).not.toBeChecked();
    await act(async () => {
      fireEvent.click(box);
    });
    expect(lastBody(calls)).toEqual({ claudeAttribution: true });
    expect(box).toBeChecked();
  });

  it("takes only the attribution from its save's answer", async () => {
    serve(
      profile,
      [],
      [
        json(200, { ...profile, agentInstructions: "Be brief." }),
        // Answered from before the instructions were saved.
        json(200, { ...profile, claudeAttribution: true }),
      ],
    );
    await renderPage("agent");
    const area = openRow(en.instructions).getByLabelText(en.instructions);
    fireEvent.change(area, { target: { value: "Be brief." } });
    await saveRow(en.instructions);
    expect(toggle(en.instructions)).toHaveTextContent("Be brief.");
    const box = within(row(en.attributionLabel)).getByRole("checkbox", {
      name: new RegExp(en.attribution),
    });
    await act(async () => {
      fireEvent.click(box);
    });
    expect(box).toBeChecked();
    expect(toggle(en.instructions)).toHaveTextContent("Be brief.");
  });

  it("saves two open rows one after the other, neither overwriting the other", async () => {
    const calls = serve(
      profile,
      [],
      [
        json(200, { ...profile, agentInstructions: "Be brief." }),
        json(200, {
          ...profile,
          agentInstructions: "Be brief.",
          agentLanguage: "en",
        }),
      ],
    );
    await renderPage("agent");
    const select = openRow(en.agentLanguage).getByLabelText(en.agentLanguage);
    const area = openRow(en.instructions).getByLabelText(en.instructions);
    fireEvent.change(select, { target: { value: "en" } });
    fireEvent.change(area, { target: { value: "Be brief." } });
    await saveRow(en.instructions);
    expect(lastBody(calls)).toEqual({ agentInstructions: "Be brief." });
    // The other row's draft is still there, its row open.
    expect(isOpen(en.agentLanguage)).toBe(true);
    expect(select).toHaveValue("en");
    await saveRow(en.agentLanguage);
    expect(lastBody(calls)).toEqual({ agentLanguage: "en" });
    expect(toggle(en.agentLanguage)).toHaveTextContent("English");
  });

  it("keeps open rows and their drafts through a connections and a profile read", async () => {
    const keys: ApiKey[] = [];
    serve(profile, keys);
    const { rerender } = await act(async () =>
      render(<SettingsPage connectionsRev={0} profileRev={0} />),
    );
    fireEvent.change(openRow(en.gitName).getByLabelText(en.gitName), {
      target: { value: "Draft name" },
    });
    keys.push(token);
    await act(async () => {
      rerender(<SettingsPage connectionsRev={1} profileRev={1} />);
    });
    // The token read landed where the connections show.
    fireEvent.click(screen.getByRole("tab", { name: en.tabConnections }));
    expect(
      within(row(en.claudeToken)).getByText(en.stored),
    ).toBeInTheDocument();
    // The open row and its draft are still there.
    fireEvent.click(screen.getByRole("tab", { name: en.tabGeneral }));
    expect(isOpen(en.gitName)).toBe(true);
    expect(within(row(en.gitName)).getByLabelText(en.gitName)).toHaveValue(
      "Draft name",
    );
  });

  it("keeps the auto-update switch off through the profile read after the save", async () => {
    const current: Profile = { ...profile, sandboxAutoUpdate: true };
    const calls = serve(
      () => current,
      [],
      [json(200, { ...current, sandboxAutoUpdate: false })],
    );
    const { rerender } = await act(async () =>
      render(<SettingsPage tab="sandbox" connectionsRev={0} profileRev={0} />),
    );
    const on = screen.getByRole("checkbox", { name: en.sandboxAutoUpdate });
    expect(on).toBeChecked();
    await act(async () => {
      fireEvent.click(on);
    });
    expect(on).not.toBeChecked();
    expect(lastBody(calls)).toEqual({ sandboxAutoUpdate: false });
    // The server stores it and publishes profile.updated: the profile read
    // that follows is a new object holding what was saved.
    current.sandboxAutoUpdate = false;
    await act(async () => {
      rerender(
        <SettingsPage tab="sandbox" connectionsRev={0} profileRev={1} />,
      );
    });
    expect(on).not.toBeChecked();
  });

  it("follows an auto-update value changed by a profile read", async () => {
    const current: Profile = { ...profile, sandboxAutoUpdate: true };
    serve(() => current, []);
    const { rerender } = await act(async () =>
      render(<SettingsPage tab="sandbox" connectionsRev={0} profileRev={0} />),
    );
    const on = screen.getByRole("checkbox", { name: en.sandboxAutoUpdate });
    expect(on).toBeChecked();
    // Changed on another device: the read on profile.updated carries it.
    current.sandboxAutoUpdate = false;
    await act(async () => {
      rerender(
        <SettingsPage tab="sandbox" connectionsRev={0} profileRev={1} />,
      );
    });
    expect(on).not.toBeChecked();
  });

  // The same rule as TestNormaliseInstructions in
  // backend/internal/profile/api_test.go: the page compares and counts what
  // the server stores.
  it.each([
    [bom + " Text", "Text"],
    ["Te" + bom + "xt", "Te" + bom + "xt"],
    ["a\r\nb\rc", "a\nb\nc"],
    [String.fromCharCode(0x85) + "Text\t\n", "Text"],
  ])("normalises %j as the backend stores it", (input, want) => {
    expect(normaliseInstructions(input)).toBe(want);
  });

  it("counts the standing instructions in bytes and refuses to save past the limit", async () => {
    const calls = serve(
      profile,
      [],
      [json(200, { ...profile, agentInstructions: "Line one\nLine two" })],
    );
    await renderPage("agent");
    const agent = openRow(en.instructions);
    const area = agent.getByLabelText(en.instructions);
    const save = agent.getByRole("button", { name: en.save });
    // Umlauts are two bytes each: 2001 of them are 4002 bytes.
    fireEvent.change(area, { target: { value: "ä".repeat(2001) } });
    expect(agent.getByText("4'002 / 4'000 bytes")).toBeInTheDocument();
    expect(save).toBeDisabled();
    fireEvent.change(area, { target: { value: "Line one\nLine two\n" } });
    await act(async () => {
      fireEvent.click(save);
    });
    expect(lastBody(calls)).toEqual({
      agentInstructions: "Line one\nLine two\n",
    });
    expect(toggle(en.instructions)).toHaveTextContent("Line one …");
  });

  it("stores a token from a blank password field and clears it after", async () => {
    const stored = { ...token, id: "k2", createdAt: "2026-11-27T09:00:00Z" };
    const calls = serve(profile, [], [json(201, stored)]);
    await renderPage("connections");
    const claude = row(en.claudeToken);
    fireEvent.click(within(claude).getByRole("button", { name: en.add }));
    const field = within(claude).getByLabelText(en.claudeToken);
    expect(field).toHaveAttribute("type", "password");
    expect(field).toHaveAttribute("autocomplete", "off");
    fireEvent.change(field, { target: { value: "sk-ant-oat01-FAKE" } });
    await act(async () => {
      fireEvent.click(
        within(claude).getByRole("button", { name: en.storeAction }),
      );
    });
    expect(calls[calls.length - 1]).toEqual({
      method: "POST",
      url: "/api/connections/api-keys",
      body: { kind: "claude_token", value: "sk-ant-oat01-FAKE" },
    });
    expect(within(claude).getByText(en.stored)).toBeInTheDocument();
    expect(within(claude).queryByLabelText(en.claudeToken)).toBeNull();
    expect(document.body.textContent).not.toContain("FAKE");
  });

  it("keeps a stored Claude token and a stored DeepSeek key apart", async () => {
    const dsAgain: ApiKey = { ...deepseek, id: "k6" };
    const calls = serve(
      profile,
      [token, deepseek],
      [json(201, dsAgain), json(204)],
    );
    await renderPage("connections");
    const claude = row(en.claudeToken);
    const ds = row(en.deepseekKey);
    fireEvent.click(within(ds).getByRole("button", { name: en.replace }));
    fireEvent.change(within(ds).getByLabelText(en.deepseekKey), {
      target: { value: "deepseek-two" },
    });
    await act(async () => {
      fireEvent.click(within(ds).getByRole("button", { name: en.storeAction }));
    });
    expect(lastBody(calls)).toEqual({
      kind: "opencode_provider",
      provider: "deepseek",
      value: "deepseek-two",
    });
    expect(
      within(claude).getByText("Stored 26.11.2026, 14:05"),
    ).toBeInTheDocument();
    // Deleting the token, after confirmation, keeps the key's row.
    fireEvent.click(within(claude).getByRole("button", { name: en.remove }));
    await act(async () => {
      fireEvent.click(
        within(within(claude).getByRole("alertdialog")).getByRole("button", {
          name: en.remove,
        }),
      );
    });
    expect(calls[calls.length - 1]).toMatchObject({
      method: "DELETE",
      url: "/api/connections/api-keys/k1",
    });
    expect(within(claude).getByText(en.notStored)).toBeInTheDocument();
    expect(within(ds).getByText(en.stored)).toBeInTheDocument();
  });

  it("stores a Xiaomi MiMo key as an OpenCode provider key", async () => {
    const calls = serve(profile, [], [json(201, xiaomi)]);
    await renderPage("connections");
    const mimo = row(en.xiaomiKey);
    expect(within(mimo).getByText(en.notStored)).toBeInTheDocument();
    fireEvent.click(within(mimo).getByRole("button", { name: en.add }));
    fireEvent.change(within(mimo).getByLabelText(en.xiaomiKey), {
      target: { value: "mimo-one" },
    });
    await act(async () => {
      fireEvent.click(
        within(mimo).getByRole("button", { name: en.storeAction }),
      );
    });
    expect(calls[calls.length - 1]).toEqual({
      method: "POST",
      url: "/api/connections/api-keys",
      body: {
        kind: "opencode_provider",
        provider: "xiaomi",
        value: "mimo-one",
      },
    });
    expect(within(mimo).getByText(en.stored)).toBeInTheDocument();
    expect(
      within(row(en.deepseekKey)).getByText(en.notStored),
    ).toBeInTheDocument();
  });

  it("keeps a stored Xiaomi MiMo key and a stored DeepSeek key apart", async () => {
    const calls = serve(profile, [deepseek, xiaomi], [json(204)]);
    await renderPage("connections");
    const ds = row(en.deepseekKey);
    const mimo = row(en.xiaomiKey);
    expect(
      within(ds).getByText("Stored 28.11.2026, 09:00"),
    ).toBeInTheDocument();
    expect(
      within(mimo).getByText("Stored 29.11.2026, 11:30"),
    ).toBeInTheDocument();
    // Deleting the DeepSeek key, after confirmation, keeps the MiMo key's row.
    fireEvent.click(within(ds).getByRole("button", { name: en.remove }));
    await act(async () => {
      fireEvent.click(
        within(within(ds).getByRole("alertdialog")).getByRole("button", {
          name: en.remove,
        }),
      );
    });
    expect(calls[calls.length - 1]).toMatchObject({
      method: "DELETE",
      url: "/api/connections/api-keys/k4",
    });
    expect(within(ds).getByText(en.notStored)).toBeInTheDocument();
    expect(within(mimo).getByText(en.stored)).toBeInTheDocument();
  });

  describe("config repository", () => {
    const withRepo: Profile = { ...profile, configRepo: "jan/agent-config" };
    const sha = "0123456789abcdef0123456789abcdef01234567";
    // The repository's row, opened.
    const repoRow = () => openRow(en.configRepo);
    const syncNow = () =>
      repoRow().getByRole("button", { name: en.configSyncNow });
    const statusLine = () => repoRow().queryByRole("status");

    it("saves the repository on its own", async () => {
      // A changed repository reads the profile again after the save.
      let current = profile;
      const calls = serve(
        () => current,
        [],
        [json(200, { ...withRepo, configSync: { state: "syncing" } })],
      );
      await renderPage("agent");
      expect(toggle(en.configRepo)).toHaveTextContent(en.notSet);
      fireEvent.change(repoRow().getByLabelText(en.configRepo), {
        target: { value: " jan/agent-config " },
      });
      current = { ...withRepo, configSync: { state: "syncing" } };
      await saveRow(en.configRepo);
      expect(calls.filter((c) => c.method === "PATCH").pop()).toEqual({
        method: "PATCH",
        url: "/api/profile",
        body: { configRepo: "jan/agent-config" },
      });
      expect(isOpen(en.configRepo)).toBe(false);
      expect(statusLine()).toHaveTextContent(en.configSyncing);
    });

    it.each([
      [
        {
          state: "synced",
          commit: sha,
          files: 1234,
          syncedAt: "2026-11-26T13:05:00Z",
        },
        ["Synced 0123456", "1'234 files", "26.11.2026, 14:05"].join(SEP),
      ],
      [{ state: "failed", errorCode: "upstream" }, en.configSyncUpstream],
    ] as [Profile["configSync"], string][])(
      "shows the sync state %o",
      async (configSync, line) => {
        serve({ ...withRepo, configSync }, []);
        await renderPage("agent");
        expect(statusLine()?.textContent).toBe(line);
      },
    );

    it("syncs on Sync now and holds the button while it runs", async () => {
      const calls = serve(withRepo, [], [json(202, { state: "syncing" })]);
      await renderPage("agent");
      const button = syncNow();
      await act(async () => {
        fireEvent.click(button);
      });
      expect(calls[calls.length - 1]).toMatchObject({
        method: "POST",
        url: "/api/profile/config-sync",
      });
      expect(statusLine()).toHaveTextContent(en.configSyncing);
      expect(syncNow()).toBeDisabled();
    });
  });

  it("reads the GitHub connection again on connectionsRev and after a disconnect", async () => {
    let github: unknown = { state: "connected", login: "octo-user" };
    const calls = serve(profile, [], [json(204)], () => github);
    const view = render(<SettingsPage tab="connections" connectionsRev={0} />);
    await act(async () => undefined);
    const gh = row(en.github);
    expect(gh).toHaveTextContent("octo-user");
    github = { state: "expired", login: "octo-user" };
    await act(async () => {
      view.rerender(<SettingsPage tab="connections" connectionsRev={1} />);
    });
    expect(gh).toHaveTextContent(en.githubExpiredHint);
    github = { state: "disconnected" };
    fireEvent.click(within(gh).getByRole("button", { name: en.disconnect }));
    await act(async () => {
      fireEvent.click(
        within(within(gh).getByRole("alertdialog")).getByRole("button", {
          name: en.disconnect,
        }),
      );
    });
    expect(gh).toHaveTextContent(en.pillNotConnected);
    expect(
      calls.filter((c) => c.method === "DELETE").map((c) => c.url),
    ).toEqual(["/api/connections/github"]);
  });

  it("marks the MCP server Signals chose without reading the list again", async () => {
    const mcp = resources.en.mcp;
    const server = (id: string, name: string): McpServer => ({
      id,
      name,
      url: `https://${name}.example.org/mcp`,
      headers: [],
      projectIds: [],
      createdAt: "2026-12-01T09:00:00Z",
      updatedAt: "2026-12-01T09:00:00Z",
    });
    mcpServers = [server("m1", "github"), server("m2", "radar")];
    signalServerId = "m1";
    const calls = serve(profile, []);
    await renderPage("connections");
    const github = await screen.findByRole("group", { name: "github" });
    const radar = screen.getByRole("group", { name: "radar" });
    expect(within(github).getByText(mcp.signalSessions)).toBeInTheDocument();
    expect(within(radar).getByText(mcp.activeNone)).toBeInTheDocument();
    const choice = await screen.findByRole("radio", { name: /radar/ });
    // The MCP servers and the Signals section each read the list once.
    const listReads = () =>
      vi
        .mocked(fetch)
        .mock.calls.filter(([url]) => String(url) === "/api/mcp/servers");
    expect(listReads()).toHaveLength(2);

    fireEvent.click(choice);
    expect(
      await within(radar).findByText(mcp.signalSessions),
    ).toBeInTheDocument();
    expect(within(radar).queryByText(mcp.activeNone)).toBeNull();
    expect(within(github).getByText(mcp.activeNone)).toBeInTheDocument();
    expect(lastBody(calls)).toEqual({ mcpServerId: "m2" });

    fireEvent.click(
      screen.getByRole("radio", { name: resources.en.signals.mcpNone }),
    );
    expect(await within(radar).findByText(mcp.activeNone)).toBeInTheDocument();
    expect(screen.queryByText(mcp.signalSessions)).toBeNull();
    expect(listReads()).toHaveLength(2);
  });

  describe("tabs", () => {
    // A section's heading, in whichever tab it is: a hidden tab's one is
    // still found, just not visible.
    const heading = (text: string) =>
      screen.getByText(text, { selector: "h2" });
    const tabNames: Record<SettingsTab, string> = {
      general: en.tabGeneral,
      agent: en.tabAgent,
      connections: en.tabConnections,
      sandbox: en.tabSandbox,
    };
    // The sections of each tab, by heading, in the table's order.
    const sectionsOf: Record<SettingsTab, string[]> = {
      general: [en.profile, resources.en.notifications.title, en.tokens],
      agent: [en.agent, en.harnesses],
      connections: [en.connections, resources.en.mcp.section, en.deploy],
      sandbox: [en.sandbox, resources.en.egress.section],
    };
    const bar = () => screen.getByRole("tablist", { name: en.tabs });

    it("shows the four tabs and each tab's own sections only", async () => {
      serve(profile, []);
      await renderPage();
      expect(
        within(bar())
          .getAllByRole("tab")
          .map((tab) => tab.textContent),
      ).toEqual([en.tabGeneral, en.tabAgent, en.tabConnections, en.tabSandbox]);
      for (const tab of Object.keys(sectionsOf) as SettingsTab[]) {
        fireEvent.click(
          within(bar()).getByRole("tab", { name: tabNames[tab] }),
        );
        for (const name of sectionsOf[tab]) {
          expect(heading(name)).toBeVisible();
        }
        for (const other of Object.keys(sectionsOf) as SettingsTab[]) {
          if (other === tab) continue;
          for (const name of sectionsOf[other]) {
            expect(heading(name)).not.toBeVisible();
          }
        }
      }
    });

    it("keeps an open row's draft through a tab switch", async () => {
      serve(profile, []);
      await renderPage();
      fireEvent.change(openRow(en.gitName).getByLabelText(en.gitName), {
        target: { value: "Draft name" },
      });
      fireEvent.click(within(bar()).getByRole("tab", { name: en.tabAgent }));
      fireEvent.click(within(bar()).getByRole("tab", { name: en.tabGeneral }));
      expect(isOpen(en.gitName)).toBe(true);
      expect(within(row(en.gitName)).getByLabelText(en.gitName)).toHaveValue(
        "Draft name",
      );
    });

    it("marks the Sandbox tab with the alert reasons, and no other tab", async () => {
      serve(profile, []);
      await act(async () => {
        render(
          <SettingsPage
            alerts={["Sandbox outdated", "2 new unapproved hosts"]}
          />,
        );
      });
      const sandbox = within(bar()).getByRole("tab", {
        name: new RegExp(en.tabSandbox),
      });
      expect(sandbox.querySelector(".up-tab-dot")).not.toBeNull();
      expect(
        within(sandbox).getByText("Sandbox outdated, 2 new unapproved hosts"),
      ).toBeInTheDocument();
      for (const name of [en.tabGeneral, en.tabAgent, en.tabConnections]) {
        const tab = within(bar()).getByRole("tab", { name });
        expect(tab.querySelector(".up-tab-dot")).toBeNull();
      }
    });

    it("marks no tab without alerts", async () => {
      serve(profile, []);
      await renderPage();
      for (const name of Object.values(tabNames)) {
        const tab = within(bar()).getByRole("tab", { name });
        expect(tab.querySelector(".up-tab-dot")).toBeNull();
      }
    });

    it("tells the tab picked by click and by the arrow keys", async () => {
      serve(profile, []);
      const onTab = vi.fn();
      function Controlled() {
        const [tab, setTab] = useState<SettingsTab>("general");
        return (
          <SettingsPage
            tab={tab}
            onTab={(next) => {
              setTab(next);
              onTab(next);
            }}
          />
        );
      }
      await act(async () => {
        render(<Controlled />);
      });
      fireEvent.click(within(bar()).getByRole("tab", { name: en.tabAgent }));
      expect(onTab).toHaveBeenCalledExactlyOnceWith("agent");
      fireEvent.keyDown(bar(), { key: "ArrowRight" });
      expect(onTab).toHaveBeenCalledTimes(2);
      expect(onTab).toHaveBeenLastCalledWith("connections");
    });
  });
});
