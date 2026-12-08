import { act, fireEvent, render, screen, within } from "@testing-library/react";

import type { AgentCatalog, ApiKey, Profile } from "../api/types.gen";
import { resetCatalog } from "../composer/catalog";
import { resources } from "../i18n/resources";
import { Notifications, resetNotices } from "../notify";
import {
  instructionBytes,
  normaliseInstructions,
  SettingsPage,
} from "./SettingsPage";

// A byte order mark, written by its code: as a literal it is invisible.
const bom = String.fromCharCode(0xfeff);

const en = resources.en.settings;
const errors = resources.en.errors;

const profile: Profile = {
  gitName: "",
  gitEmail: "",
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

// The agent catalog the default model is picked from.
const catalog: AgentCatalog = {
  modes: ["plan", "ask"],
  providers: [
    {
      provider: "claude",
      available: true,
      capabilities: {
        taskStop: true,
        taskStopInTurn: true,
        autoAsks: true,
        planApproval: true,
        planReadOnly: true,
      },
      models: [
        { id: "opus", label: "Opus" },
        { id: "sonnet", label: "Sonnet" },
      ],
      compositions: [
        {
          id: "orchestrated",
          available: true,
          orchestrator: { name: "orchestrator", model: "opus", effort: "high" },
          subagents: [
            { name: "explore", model: "sonnet" },
            { name: "implementation", model: "opus" },
          ],
        },
      ],
    },
    {
      provider: "opencode",
      available: false,
      capabilities: {
        taskStop: true,
        taskStopInTurn: false,
        autoAsks: false,
        planApproval: false,
        planReadOnly: false,
      },
      models: [{ id: "deepseek-chat", label: "DeepSeek Chat" }],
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

// serve answers the first load (profile, connections, agent catalog), then
// each call with the next queued response. A profile given as a function is
// asked at every read: what the server holds now.
function serve(
  p: Profile | (() => Profile),
  keys: ApiKey[],
  answers: Response[] = [],
) {
  const calls: Call[] = [];
  vi.stubGlobal(
    "fetch",
    vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const url = String(input);
      const method = init?.method ?? "GET";
      // The API tokens, harnesses and notifications sections read on their
      // own; left out of calls.
      if (method === "GET" && url === "/api/tokens") return json(200, []);
      if (method === "GET" && url === "/api/harnesses") return json(200, []);
      if (method === "GET" && url === "/api/push") {
        return json(200, { available: false, publicKey: "" });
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
          github: { state: "disconnected" },
          claude: { signedIn: false },
          apiKeys: keys,
        });
      }
      if (method === "GET" && url === "/api/agents") return json(200, catalog);
      const next = answers.shift();
      if (!next) throw new Error("no answer queued for " + url);
      return next;
    }),
  );
  return calls;
}

async function renderPage() {
  const onBack = vi.fn();
  await act(async () => {
    render(<SettingsPage onBack={onBack} />);
  });
  return onBack;
}

const row = (name: string) => screen.getByRole("group", { name });
const form = (name: string) => within(screen.getByRole("form", { name }));

// newestAlert is the failure told last.
const newestAlert = () => {
  const all = screen.getAllByRole("alert");
  return all[all.length - 1];
};

beforeEach(() => {
  resetCatalog();
  // An action's outcome is told in the notices.
  render(<Notifications />);
});

afterEach(() => {
  vi.unstubAllGlobals();
  act(() => resetNotices());
});

describe("SettingsPage", () => {
  it("shows the sandbox before the harnesses and its chip in the header", async () => {
    serve(profile, []);
    await act(async () => {
      render(
        <SettingsPage sandbox={{ state: "warm", flowdVersion: "0.9.0" }} />,
      );
    });
    const headings = screen
      .getAllByRole("heading", { level: 2 })
      .map((h) => h.textContent);
    expect(headings.indexOf(en.sandbox)).toBe(
      headings.indexOf(en.harnesses) - 1,
    );
    expect(
      within(row(en.sandbox)).getByText(/flowd 0\.9\.0/),
    ).toBeInTheDocument();
    expect(screen.getByTitle(resources.en.shell.sandboxChipWarm)).toHaveClass(
      "sbx-chip",
    );
  });

  it("puts the notifications between the agent and the connections", async () => {
    serve(profile, []);
    await renderPage();
    const headings = screen
      .getAllByRole("heading", { level: 2 })
      .map((h) => h.textContent);
    const at = headings.indexOf(resources.en.notifications.title);
    expect(headings[at - 1]).toBe(en.agent);
    expect(headings[at + 1]).toBe(en.connections);
    expect(
      screen.getByText(resources.en.notifications.serverOff),
    ).toBeInTheDocument();
  });

  it("shows the profile and which secrets are stored, never a value", async () => {
    serve({ ...profile, gitName: "Jan", gitEmail: "jan@example.com" }, [token]);
    await renderPage();
    expect(screen.getByLabelText(en.gitName)).toHaveValue("Jan");
    expect(screen.getByLabelText(en.gitEmail)).toHaveValue("jan@example.com");
    const claude = row(en.claudeToken);
    expect(within(claude).getByText(en.stored)).toBeInTheDocument();
    expect(
      within(claude).getByText("Stored 26.11.2026, 14:05"),
    ).toBeInTheDocument();
    expect(
      within(claude).getByRole("button", { name: en.replace }),
    ).toBeInTheDocument();
    const key = row(en.anthropicKey);
    expect(within(key).getByText(en.notStored)).toBeInTheDocument();
    expect(
      within(key).getByRole("button", { name: en.add }),
    ).toBeInTheDocument();
    expect(screen.queryByText(en.identityHalf)).toBeNull();
    expect(
      form(en.profile).getByRole("button", { name: en.save }),
    ).toBeDisabled();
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
    expect(screen.getByRole("alert")).toHaveTextContent(
      errors.sandbox_unavailable,
    );
  });

  it("saves the git identity and puts a refusal at its field", async () => {
    const calls = serve(
      profile,
      [],
      [
        json(400, { code: "invalid_request", field: "gitEmail" }),
        json(400, { code: "invalid_request", field: "gitName" }),
        json(500, { code: "internal" }),
        json(200, {
          ...profile,
          gitName: "Jan Muster",
          gitEmail: "jan@example.com",
        }),
        json(200, { ...profile, gitName: "Jan Muster" }),
      ],
    );
    await renderPage();
    fireEvent.change(screen.getByLabelText(en.gitName), {
      target: { value: "Jan Muster" },
    });
    fireEvent.change(screen.getByLabelText(en.gitEmail), {
      target: { value: "nope" },
    });
    const save = () =>
      act(async () => {
        fireEvent.click(
          form(en.profile).getByRole("button", { name: en.save }),
        );
      });
    await save();
    expect(calls[calls.length - 1]).toEqual({
      method: "PATCH",
      url: "/api/profile",
      body: { gitName: "Jan Muster", gitEmail: "nope" },
    });
    expect(screen.getByRole("alert")).toHaveTextContent(en.invalidGitEmail);
    expect(screen.getByLabelText(en.gitEmail)).toHaveAttribute(
      "aria-invalid",
      "true",
    );
    await save();
    expect(screen.getByRole("alert")).toHaveTextContent(en.invalidGitName);
    await save();
    expect(screen.getByRole("alert")).toHaveTextContent(errors.internal);
    fireEvent.change(screen.getByLabelText(en.gitEmail), {
      target: { value: "jan@example.com" },
    });
    // An edit takes the save's failure down.
    expect(screen.queryByRole("alert")).toBeNull();
    await save();
    expect(screen.getByText(en.saved)).toBeInTheDocument();
    expect(form(en.profile).queryByRole("alert")).toBeNull();
    expect(
      form(en.profile).getByRole("button", { name: en.save }),
    ).toBeDisabled();
    // Half an identity: sessions get none, and the page says so.
    fireEvent.change(screen.getByLabelText(en.gitEmail), {
      target: { value: "" },
    });
    await save();
    expect(screen.getByText(en.identityHalf)).toBeInTheDocument();
  });

  it("keeps Claude's attribution off until it is turned on, and saves only the switch", async () => {
    const calls = serve(
      profile,
      [],
      [json(200, { ...profile, claudeAttribution: true })],
    );
    await renderPage();
    const agent = form(en.agent);
    const box = agent.getByRole("checkbox", {
      name: new RegExp(en.attribution),
    });
    expect(box).not.toBeChecked();
    expect(agent.getByRole("button", { name: en.save })).toBeDisabled();
    fireEvent.click(box);
    await act(async () => {
      fireEvent.click(agent.getByRole("button", { name: en.save }));
    });
    expect(calls[calls.length - 1]).toEqual({
      method: "PATCH",
      url: "/api/profile",
      body: {
        agentLanguage: "auto",
        agentInstructions: "",
        claudeAttribution: true,
      },
    });
    expect(box).toBeChecked();
    expect(screen.getByText(en.saved)).toBeInTheDocument();
    expect(agent.getByRole("button", { name: en.save })).toBeDisabled();
  });

  it("offers the agent languages by their own names, no preference first, and saves the choice", async () => {
    const calls = serve(
      profile,
      [],
      [json(200, { ...profile, agentLanguage: "de-CH" })],
    );
    await renderPage();
    const agent = form(en.agent);
    const select = agent.getByLabelText(en.agentLanguage);
    expect(select).toHaveValue("auto");
    expect(
      within(select)
        .getAllByRole("option")
        .map((o) => o.textContent),
    ).toEqual([en.langAuto, "English", "Deutsch", "Deutsch (Schweiz)"]);
    fireEvent.change(select, { target: { value: "de-CH" } });
    await act(async () => {
      fireEvent.click(agent.getByRole("button", { name: en.save }));
    });
    expect(calls[calls.length - 1].body).toEqual({
      agentLanguage: "de-CH",
      agentInstructions: "",
      claudeAttribution: false,
    });
    expect(select).toHaveValue("de-CH");
    expect(screen.getByText(en.saved)).toBeInTheDocument();
  });

  it("leaves the stored default model alone when saving another field", async () => {
    // The default may have changed elsewhere since the page loaded.
    const calls = serve(
      { ...profile, defaultModel: "opus" },
      [],
      [json(200, { ...profile, defaultModel: "sonnet", agentLanguage: "en" })],
    );
    await renderPage();
    const agent = form(en.agent);
    fireEvent.change(agent.getByLabelText(en.agentLanguage), {
      target: { value: "en" },
    });
    await act(async () => {
      fireEvent.click(agent.getByRole("button", { name: en.save }));
    });
    expect(calls[calls.length - 1].body).not.toHaveProperty("defaultModel");
    expect(agent.getByLabelText(en.defaultModel)).toHaveValue("sonnet");
    expect(screen.getByText(en.saved)).toBeInTheDocument();
  });

  it("saves the default model, first field of the agent form", async () => {
    const calls = serve(
      profile,
      [],
      [
        json(200, { ...profile, defaultModel: "sonnet" }),
        json(200, { ...profile, defaultModel: "" }),
      ],
    );
    await renderPage();
    const agent = form(en.agent);
    const select = agent.getByLabelText(en.defaultModel);
    expect(agent.getAllByRole("combobox")[0]).toBe(select);
    expect(select).toHaveValue("");
    expect(calls).toContainEqual({
      method: "GET",
      url: "/api/agents",
      body: undefined,
    });
    const save = () =>
      act(async () => {
        fireEvent.click(agent.getByRole("button", { name: en.save }));
      });
    fireEvent.change(select, { target: { value: "sonnet" } });
    await save();
    expect(calls[calls.length - 1]).toEqual({
      method: "PATCH",
      url: "/api/profile",
      body: {
        defaultModel: "sonnet",
        agentLanguage: "auto",
        agentInstructions: "",
        claudeAttribution: false,
      },
    });
    expect(select).toHaveValue("sonnet");
    expect(screen.getByText(en.saved)).toBeInTheDocument();
    expect(agent.getByRole("button", { name: en.save })).toBeDisabled();
    // An orchestrated default shows what it is made of.
    expect(agent.queryByLabelText(en.compositionLabel)).toBeNull();
    fireEvent.change(select, { target: { value: "orchestrated" } });
    const dl = agent.getByLabelText(en.compositionLabel);
    expect(
      within(dl)
        .getAllByRole("term")
        .map((x) => x.textContent),
    ).toEqual([en.roleOrchestrator, "explore", "implementation"]);
    // No preference clears it.
    fireEvent.change(select, { target: { value: "" } });
    await save();
    expect(calls[calls.length - 1].body).toMatchObject({ defaultModel: "" });
    expect(select).toHaveValue("");
    expect(screen.getByText(en.saved)).toBeInTheDocument();
  });

  it("says in a notice why a save of the language or the attribution was refused", async () => {
    serve(
      profile,
      [],
      [
        json(400, { code: "invalid_request", field: "agentLanguage" }),
        json(500, { code: "internal" }),
      ],
    );
    await renderPage();
    const agent = form(en.agent);
    const select = agent.getByLabelText(en.agentLanguage);
    const box = agent.getByRole("checkbox", {
      name: new RegExp(en.attribution),
    });
    const save = () =>
      act(async () => {
        fireEvent.click(agent.getByRole("button", { name: en.save }));
      });
    fireEvent.change(select, { target: { value: "de" } });
    await save();
    expect(screen.getByRole("alert")).toHaveTextContent(errors.invalid_request);
    expect(agent.queryByRole("alert")).toBeNull();
    fireEvent.click(box);
    await save();
    expect(newestAlert()).toHaveTextContent(errors.internal);
    expect(agent.queryByRole("alert")).toBeNull();
  });

  it("takes a refused save's notice down when the next save goes through", async () => {
    serve(
      profile,
      [],
      [
        json(500, { code: "internal" }),
        json(200, { ...profile, agentLanguage: "de" }),
      ],
    );
    await renderPage();
    const agent = form(en.agent);
    const save = () =>
      act(async () => {
        fireEvent.click(agent.getByRole("button", { name: en.save }));
      });
    fireEvent.change(agent.getByLabelText(en.agentLanguage), {
      target: { value: "de" },
    });
    await save();
    expect(screen.getByRole("alert")).toHaveTextContent(errors.internal);
    await save();
    expect(screen.queryByRole("alert")).toBeNull();
    expect(
      screen.getByText(en.saved, { selector: ".sb-toast .tt" }),
    ).toBeInTheDocument();
  });

  it("counts like the backend: CRLF as LF, trimmed, bytes of UTF-8", () => {
    expect(instructionBytes("")).toBe(0);
    expect(instructionBytes("  a\r\nb\rc \n")).toBe(5);
    expect(instructionBytes("ä")).toBe(2);
    expect(instructionBytes("🙂")).toBe(4);
    expect(instructionBytes(bom + "abc")).toBe(3);
    // U+0085 at an edge: the backend trims it, the browser's trim does not.
    expect(instructionBytes(String.fromCharCode(0x85) + "abc")).toBe(3);
  });

  // The same table as TestNormaliseInstructions in
  // backend/internal/profile/api_test.go: the page compares and counts what
  // the server stores. Applying the rule twice changes nothing.
  it("normalises the standing instructions as the backend stores them", () => {
    const [nel, nbsp, ideo, ls] = [0x85, 0xa0, 0x3000, 0x2028].map((c) =>
      String.fromCharCode(c),
    );
    const table: [string, string][] = [
      [bom + "Text", "Text"],
      [" " + bom + "Text", "Text"],
      [bom + " Text", "Text"],
      ["Text" + bom, "Text"],
      ["Te" + bom + "xt", "Te" + bom + "xt"],
      ["a\r\nb\rc", "a\nb\nc"],
      [nel + "Text" + nel, "Text"],
      [nbsp + ideo + "Text" + ls, "Text"],
      ["\tText\n", "Text"],
      [bom, ""],
    ];
    for (const [input, want] of table) {
      const got = normaliseInstructions(input);
      expect(got).toBe(want);
      expect(normaliseInstructions(got)).toBe(got);
    }
  });

  it("saves a text that starts with a byte order mark once: Saved shows, Save disables", async () => {
    serve(
      profile,
      [],
      [json(200, { ...profile, agentInstructions: "Commit in small steps." })],
    );
    await renderPage();
    const agent = form(en.agent);
    const area = agent.getByLabelText(en.instructions);
    const save = agent.getByRole("button", { name: en.save });
    fireEvent.change(area, {
      target: { value: bom + "Commit in small steps." },
    });
    expect(agent.getByText("22 / 4'000 bytes")).toBeInTheDocument();
    await act(async () => {
      fireEvent.click(save);
    });
    expect(area).toHaveValue("Commit in small steps.");
    expect(screen.getByText(en.saved)).toBeInTheDocument();
    expect(save).toBeDisabled();
    // Typed in front again, the mark alone does not make the text dirty.
    fireEvent.change(area, {
      target: { value: bom + "Commit in small steps." },
    });
    expect(save).toBeDisabled();
  });

  it("counts the standing instructions in bytes and refuses to save past the limit", async () => {
    const calls = serve(
      profile,
      [],
      [
        json(400, { code: "invalid_request", field: "agentInstructions" }),
        json(200, { ...profile, agentInstructions: "Line one\nLine two" }),
      ],
    );
    await renderPage();
    const agent = form(en.agent);
    const area = agent.getByLabelText(en.instructions);
    const save = agent.getByRole("button", { name: en.save });
    expect(agent.getByText("0 / 4'000 bytes")).toBeInTheDocument();
    // Umlauts are two bytes each: 2001 of them are 4002 bytes.
    fireEvent.change(area, { target: { value: "ä".repeat(2001) } });
    expect(agent.getByText("4'002 / 4'000 bytes")).toHaveClass("over");
    expect(agent.getByRole("alert")).toHaveTextContent(
      "at most 4'000 bytes, this is 2 over",
    );
    expect(area).toHaveAttribute("aria-invalid", "true");
    expect(save).toBeDisabled();
    // Exactly the limit is fine; the server's refusal lands at the field.
    fireEvent.change(area, { target: { value: "ä".repeat(2000) } });
    expect(agent.queryByRole("alert")).toBeNull();
    expect(save).toBeEnabled();
    await act(async () => {
      fireEvent.click(save);
    });
    // The refusal names what is refused, and that tabs are not.
    expect(agent.getByRole("alert")).toHaveTextContent(
      "the text holds a control character, such as a terminal escape sequence. Line breaks and tabs are fine",
    );
    // Line breaks stay; the count is of the text as stored (trimmed).
    fireEvent.change(area, { target: { value: "Line one\nLine two\n" } });
    expect(agent.getByText("17 / 4'000 bytes")).toBeInTheDocument();
    await act(async () => {
      fireEvent.click(save);
    });
    expect(calls[calls.length - 1].body).toMatchObject({
      agentInstructions: "Line one\nLine two\n",
    });
    expect(area).toHaveValue("Line one\nLine two");
    expect(screen.getByText(en.saved)).toBeInTheDocument();
    expect(save).toBeDisabled();
  });

  it("stores a token from a blank password field and clears it after", async () => {
    const stored = { ...token, id: "k2", createdAt: "2026-11-27T09:00:00Z" };
    const calls = serve(
      profile,
      [],
      [
        json(400, { code: "invalid_request", field: "value" }),
        json(201, stored),
      ],
    );
    await renderPage();
    const claude = row(en.claudeToken);
    fireEvent.click(within(claude).getByRole("button", { name: en.add }));
    const field = within(claude).getByLabelText(en.claudeToken);
    expect(field).toHaveAttribute("type", "password");
    expect(field).toHaveAttribute("autocomplete", "off");
    expect(field).toHaveValue("");
    const store = within(claude).getByRole("button", { name: en.storeAction });
    expect(store).toBeDisabled();
    fireEvent.change(field, { target: { value: "sk-ant-oat01-FAKE" } });
    await act(async () => {
      fireEvent.click(store);
    });
    expect(calls[calls.length - 1]).toEqual({
      method: "POST",
      url: "/api/connections/api-keys",
      body: { kind: "claude_token", value: "sk-ant-oat01-FAKE" },
    });
    expect(within(claude).getByRole("alert")).toHaveTextContent(
      "at most 4'096 characters",
    );
    await act(async () => {
      fireEvent.click(
        within(claude).getByRole("button", { name: en.storeAction }),
      );
    });
    expect(within(claude).getByText(en.stored)).toBeInTheDocument();
    expect(
      within(claude).getByText("Stored 27.11.2026, 10:00"),
    ).toBeInTheDocument();
    expect(within(claude).queryByLabelText(en.claudeToken)).toBeNull();
    expect(document.body.textContent).not.toContain("FAKE");
    // Replace opens an empty field again.
    fireEvent.click(within(claude).getByRole("button", { name: en.replace }));
    expect(within(claude).getByLabelText(en.claudeToken)).toHaveValue("");
    fireEvent.click(within(claude).getByRole("button", { name: en.cancel }));
    expect(within(claude).queryByLabelText(en.claudeToken)).toBeNull();
  });

  it("deletes a stored key after confirmation", async () => {
    const key: ApiKey = {
      ...token,
      id: "k3",
      kind: "anthropic",
      envName: "ANTHROPIC_API_KEY",
    };
    const calls = serve(
      profile,
      [key],
      [json(404, { code: "not_found" }), json(204)],
    );
    await renderPage();
    const r = row(en.anthropicKey);
    fireEvent.click(within(r).getByRole("button", { name: en.remove }));
    expect(within(r).getByRole("alertdialog")).toHaveTextContent(
      "Delete the stored Anthropic API key?",
    );
    fireEvent.click(within(r).getByRole("button", { name: en.cancel }));
    expect(within(r).queryByRole("alertdialog")).toBeNull();
    fireEvent.click(within(r).getByRole("button", { name: en.remove }));
    await act(async () => {
      fireEvent.click(
        within(within(r).getByRole("alertdialog")).getByRole("button", {
          name: en.remove,
        }),
      );
    });
    expect(screen.getByRole("alert")).toHaveTextContent(errors.not_found);
    fireEvent.click(within(r).getByRole("button", { name: en.remove }));
    await act(async () => {
      fireEvent.click(
        within(within(r).getByRole("alertdialog")).getByRole("button", {
          name: en.remove,
        }),
      );
    });
    expect(calls[calls.length - 1]).toMatchObject({
      method: "DELETE",
      url: "/api/connections/api-keys/k3",
    });
    expect(within(r).getByText(en.notStored)).toBeInTheDocument();
  });

  it("stores the DeepSeek key for OpenCode", async () => {
    const stored: ApiKey = { ...deepseek, id: "k5" };
    const calls = serve(profile, [], [json(201, stored)]);
    await renderPage();
    const ds = row(en.deepseekKey);
    expect(within(ds).getByText(en.notStored)).toBeInTheDocument();
    expect(within(ds).getByText(en.deepseekKeyHint)).toBeInTheDocument();
    fireEvent.click(within(ds).getByRole("button", { name: en.add }));
    const field = within(ds).getByLabelText(en.deepseekKey);
    expect(field).toHaveAttribute("id", "secret-opencode_provider-deepseek");
    expect(field).toHaveAttribute("placeholder", en.deepseekKeyPlaceholder);
    fireEvent.change(field, { target: { value: "sk-deepseek-FAKE" } });
    await act(async () => {
      fireEvent.click(within(ds).getByRole("button", { name: en.storeAction }));
    });
    expect(calls[calls.length - 1]).toEqual({
      method: "POST",
      url: "/api/connections/api-keys",
      body: {
        kind: "opencode_provider",
        provider: "deepseek",
        value: "sk-deepseek-FAKE",
      },
    });
    expect(within(ds).getByText(en.stored)).toBeInTheDocument();
    expect(
      within(ds).getByText("Stored 28.11.2026, 09:00"),
    ).toBeInTheDocument();
    expect(within(ds).queryByLabelText(en.deepseekKey)).toBeNull();
    expect(document.body.textContent).not.toContain("FAKE");
  });

  it("keeps a stored Claude token and a stored DeepSeek key apart", async () => {
    const dsAgain: ApiKey = { ...deepseek, id: "k6" };
    const tokenAgain: ApiKey = { ...token, id: "k7" };
    const calls = serve(
      profile,
      [token, deepseek],
      [json(201, dsAgain), json(201, tokenAgain), json(204), json(204)],
    );
    await renderPage();
    const claude = row(en.claudeToken);
    const ds = row(en.deepseekKey);
    const store = async (r: HTMLElement, name: string, value: string) => {
      fireEvent.click(within(r).getByRole("button", { name: en.replace }));
      fireEvent.change(within(r).getByLabelText(name), {
        target: { value },
      });
      await act(async () => {
        fireEvent.click(
          within(r).getByRole("button", { name: en.storeAction }),
        );
      });
    };
    // Replacing the DeepSeek key leaves the Claude token's row as it was.
    await store(ds, en.deepseekKey, "deepseek-two");
    expect(calls[calls.length - 1].body).toEqual({
      kind: "opencode_provider",
      provider: "deepseek",
      value: "deepseek-two",
    });
    expect(
      within(claude).getByText("Stored 26.11.2026, 14:05"),
    ).toBeInTheDocument();
    // And replacing the Claude token leaves the DeepSeek key's row.
    await store(claude, en.claudeToken, "token-two");
    expect(
      within(ds).getByText("Stored 28.11.2026, 09:00"),
    ).toBeInTheDocument();
    // Deleting one keeps the other's row.
    const remove = async (r: HTMLElement) => {
      fireEvent.click(within(r).getByRole("button", { name: en.remove }));
      await act(async () => {
        fireEvent.click(
          within(within(r).getByRole("alertdialog")).getByRole("button", {
            name: en.remove,
          }),
        );
      });
    };
    await remove(claude);
    expect(within(claude).getByText(en.notStored)).toBeInTheDocument();
    expect(within(ds).getByText(en.stored)).toBeInTheDocument();
    await remove(ds);
    expect(within(ds).getByText(en.notStored)).toBeInTheDocument();
    expect(within(claude).getByText(en.notStored)).toBeInTheDocument();
  });

  it("deletes the stored DeepSeek key with its id", async () => {
    const calls = serve(profile, [deepseek], [json(204)]);
    await renderPage();
    const ds = row(en.deepseekKey);
    fireEvent.click(within(ds).getByRole("button", { name: en.remove }));
    expect(within(ds).getByRole("alertdialog")).toHaveTextContent(
      `Delete the stored ${en.deepseekKey}?`,
    );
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
  });

  describe("config repository", () => {
    const withRepo: Profile = { ...profile, configRepo: "jan/agent-config" };
    const sha = "0123456789abcdef0123456789abcdef01234567";
    const syncNow = () =>
      form(en.agent).getByRole("button", { name: en.configSyncNow });
    const statusLine = () =>
      form(en.agent)
        .getAllByRole("status")
        .find((s) => s.closest(".field")?.querySelector("#agent-config-repo"));

    it("saves the repository with the agent form, and an empty one clears it", async () => {
      // A changed repository reads the profile again after the save.
      let current = profile;
      const calls = serve(
        () => current,
        [],
        [
          json(200, { ...withRepo, configSync: { state: "syncing" } }),
          json(200, { ...profile, configSync: { state: "never" } }),
        ],
      );
      const lastPatch = () => calls.filter((c) => c.method === "PATCH").pop();
      await renderPage();
      const agent = form(en.agent);
      const input = agent.getByLabelText(en.configRepo);
      expect(input).toHaveValue("");
      expect(input).toHaveAttribute("placeholder", en.configRepoPlaceholder);
      expect(agent.getByText(en.configRepoHint)).toBeInTheDocument();
      // No repository: no sync line.
      expect(
        agent.queryByRole("button", { name: en.configSyncNow }),
      ).toBeNull();
      const save = () =>
        act(async () => {
          fireEvent.click(agent.getByRole("button", { name: en.save }));
        });
      fireEvent.change(input, { target: { value: " jan/agent-config " } });
      current = { ...withRepo, configSync: { state: "syncing" } };
      await save();
      expect(lastPatch()).toEqual({
        method: "PATCH",
        url: "/api/profile",
        body: {
          agentLanguage: "auto",
          agentInstructions: "",
          claudeAttribution: false,
          configRepo: "jan/agent-config",
        },
      });
      expect(input).toHaveValue("jan/agent-config");
      expect(agent.getByText(en.configSyncing)).toBeInTheDocument();
      expect(screen.getByText(en.saved)).toBeInTheDocument();
      fireEvent.change(input, { target: { value: "" } });
      current = profile;
      await save();
      expect(lastPatch()?.body).toMatchObject({ configRepo: "" });
      expect(input).toHaveValue("");
      expect(
        agent.queryByRole("button", { name: en.configSyncNow }),
      ).toBeNull();
    });

    it("puts a refused repository at its field", async () => {
      serve(
        profile,
        [],
        [json(400, { code: "invalid_request", field: "configRepo" })],
      );
      await renderPage();
      const agent = form(en.agent);
      const input = agent.getByLabelText(en.configRepo);
      fireEvent.change(input, { target: { value: "not a repo" } });
      await act(async () => {
        fireEvent.click(agent.getByRole("button", { name: en.save }));
      });
      expect(agent.getByRole("alert")).toHaveTextContent(en.invalidConfigRepo);
      expect(input).toHaveAttribute("aria-invalid", "true");
      fireEvent.change(input, { target: { value: "jan/x" } });
      expect(agent.queryByRole("alert")).toBeNull();
    });

    it("sends nothing on Enter in the repository field when nothing changed", async () => {
      const calls = serve(withRepo, []);
      await renderPage();
      const agent = form(en.agent);
      const input = agent.getByLabelText(en.configRepo);
      // Enter in a text input submits its form, a disabled Save or not.
      await act(async () => {
        fireEvent.submit(input.closest("form")!);
      });
      expect(calls.filter((c) => c.method === "PATCH")).toHaveLength(0);
      expect(screen.queryByText(en.saved)).toBeNull();
    });

    it.each([
      [{ state: "never" }, en.configSyncNever],
      [{ state: "syncing" }, en.configSyncing],
      [
        {
          state: "synced",
          commit: sha,
          files: 1234,
          syncedAt: "2026-11-26T13:05:00Z",
        },
        "Synced 0123456 · 1'234 files · 26.11.2026, 14:05",
      ],
      [
        {
          state: "synced",
          commit: sha,
          files: 1,
          syncedAt: "2026-11-26T13:05:00Z",
        },
        "Synced 0123456 · 1 file · 26.11.2026, 14:05",
      ],
      [{ state: "failed", errorCode: "upstream" }, en.configSyncUpstream],
      [
        { state: "failed", errorCode: "sandbox_unavailable" },
        en.configSyncNoSandbox,
      ],
      [
        { state: "failed", errorCode: "not_implemented" },
        en.configSyncOldSandbox,
      ],
      [{ state: "failed", errorCode: "internal" }, en.configSyncFailed],
      [{ state: "failed" }, en.configSyncFailed],
      [
        { state: "failed", errorCode: "conflict", commit: sha },
        `${en.configSyncConflict} Using 0123456.`,
      ],
    ] as [Profile["configSync"], string][])(
      "shows the sync state %o",
      async (configSync, line) => {
        serve({ ...withRepo, configSync }, []);
        await renderPage();
        expect(statusLine()?.textContent).toBe(line);
        expect(statusLine()).toHaveClass(
          configSync.state === "failed" ? "err" : "form-status",
        );
      },
    );

    it("syncs on Sync now, shows Syncing at once and holds the button while it runs", async () => {
      const calls = serve(withRepo, [], [json(202, { state: "syncing" })]);
      await renderPage();
      expect(syncNow()).toBeEnabled();
      await act(async () => {
        fireEvent.click(syncNow());
      });
      expect(calls[calls.length - 1]).toEqual({
        method: "POST",
        url: "/api/profile/config-sync",
        body: undefined,
      });
      expect(statusLine()).toHaveTextContent(en.configSyncing);
      expect(syncNow()).toBeDisabled();
    });

    it("holds Sync now while syncing", async () => {
      serve({ ...withRepo, configSync: { state: "syncing" } }, []);
      await renderPage();
      expect(syncNow()).toBeDisabled();
    });

    it("hides the sync line and Sync now while the repository is edited", async () => {
      serve(withRepo, []);
      await renderPage();
      expect(syncNow()).toBeEnabled();
      fireEvent.change(form(en.agent).getByLabelText(en.configRepo), {
        target: { value: "jan/other" },
      });
      expect(
        form(en.agent).queryByRole("button", { name: en.configSyncNow }),
      ).toBeNull();
    });

    it("says why Sync now was refused", async () => {
      serve(withRepo, [], [json(409, { code: "conflict" })]);
      await renderPage();
      await act(async () => {
        fireEvent.click(syncNow());
      });
      expect(screen.getByRole("alert")).toHaveTextContent(errors.conflict);
      expect(form(en.agent).queryByRole("alert")).toBeNull();
      expect(syncNow()).toBeEnabled();
    });

    it("reads the sync state again on profile.updated", async () => {
      let current: Profile = withRepo;
      vi.stubGlobal(
        "fetch",
        vi.fn(async (input: RequestInfo | URL) => {
          const url = String(input);
          if (url === "/api/profile") return json(200, current);
          if (url === "/api/agents") return json(200, catalog);
          if (url === "/api/tokens" || url === "/api/harnesses")
            return json(200, []);
          return json(200, {
            github: { state: "disconnected" },
            claude: { signedIn: false },
            apiKeys: [],
          });
        }),
      );
      const { rerender } = await act(async () =>
        render(<SettingsPage profileRev={0} />),
      );
      expect(statusLine()).toHaveTextContent(en.configSyncNever);
      current = {
        ...withRepo,
        configSync: { state: "synced", commit: sha, files: 2 },
      };
      await act(async () => {
        rerender(<SettingsPage profileRev={1} />);
      });
      expect(statusLine()?.textContent).toBe("Synced 0123456 · 2 files");
    });

    describe("a save racing the reads of profile.updated", () => {
      const failed: Profile = {
        ...withRepo,
        configSync: { state: "failed", errorCode: "sandbox_unavailable" },
      };
      // serveHeld answers the first load at once; every later call waits
      // until the test answers it.
      function serveHeld() {
        const held: {
          method: string;
          url: string;
          answer: (r: Response) => void;
        }[] = [];
        let first = true;
        vi.stubGlobal(
          "fetch",
          vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
            const url = String(input);
            const method = init?.method ?? "GET";
            if (url === "/api/agents") return json(200, catalog);
            if (url === "/api/tokens" || url === "/api/harnesses")
              return json(200, []);
            if (url === "/api/connections") {
              return json(200, {
                github: { state: "disconnected" },
                claude: { signedIn: false },
                apiKeys: [],
              });
            }
            if (first && method === "GET" && url === "/api/profile") {
              first = false;
              return json(200, profile);
            }
            return new Promise<Response>((answer) =>
              held.push({ method, url, answer }),
            );
          }),
        );
        const answer = (method: string, r: Response) =>
          act(async () => {
            const i = held.findIndex((h) => h.method === method);
            expect(i).toBeGreaterThanOrEqual(0);
            held.splice(i, 1)[0].answer(r);
          });
        return { held, answer };
      }

      async function start() {
        const server = serveHeld();
        const { rerender } = await act(async () =>
          render(<SettingsPage profileRev={0} />),
        );
        // The sync the save starts publishes profile.updated: a read in
        // flight.
        await act(async () => {
          rerender(<SettingsPage profileRev={1} />);
        });
        const agent = form(en.agent);
        fireEvent.change(agent.getByLabelText(en.configRepo), {
          target: { value: "jan/agent-config" },
        });
        await act(async () => {
          fireEvent.click(agent.getByRole("button", { name: en.save }));
        });
        return server;
      }

      it("shows the failed sync a read answers after the save", async () => {
        const { held, answer } = await start();
        // The save's answer holds the state from before its sync.
        await answer("PATCH", json(200, withRepo));
        expect(statusLine()?.textContent).toBe(en.configSyncNever);
        while (held.length > 0) await answer("GET", json(200, failed));
        expect(statusLine()?.textContent).toBe(en.configSyncNoSandbox);
      });

      it("shows the failed sync a read answered before the save did", async () => {
        const { held, answer } = await start();
        await answer("GET", json(200, failed));
        await answer("PATCH", json(200, withRepo));
        while (held.length > 0) await answer("GET", json(200, failed));
        expect(statusLine()?.textContent).toBe(en.configSyncNoSandbox);
      });
    });
  });

  describe("GitHub", () => {
    // serveGitHub answers the connections with whatever github holds now.
    function serveGitHub(state: { github: unknown; fail?: boolean }) {
      const calls: string[] = [];
      vi.stubGlobal(
        "fetch",
        vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
          const url = String(input);
          if (url === "/api/tokens" || url === "/api/harnesses")
            return json(200, []);
          calls.push(`${init?.method ?? "GET"} ${url}`);
          if (url === "/api/profile") return json(200, profile);
          if (url === "/api/agents") return json(200, catalog);
          if (url === "/api/connections") {
            // Every read after the first fails.
            if (
              state.fail &&
              calls.filter((c) => c === "GET /api/connections").length > 1
            ) {
              return json(500, { code: "internal" });
            }
            return json(200, {
              github: state.github,
              claude: { signedIn: false },
              apiKeys: [],
            });
          }
          if (url === "/api/connections/github") return json(204);
          if (url === "/api/github/installations") {
            return json(200, { installations: [] });
          }
          throw new Error("unexpected " + url);
        }),
      );
      return calls;
    }

    it("puts the GitHub row above the agent rows", async () => {
      serveGitHub({ github: { state: "disconnected" } });
      await renderPage();
      const groups = within(
        screen.getByRole("region", { name: en.connections }),
      )
        .getAllByRole("group")
        .map((g) => g.getAttribute("aria-label"));
      expect(groups).toEqual([
        en.github,
        en.claudeToken,
        en.anthropicKey,
        en.deepseekKey,
      ]);
    });

    it("reads the connections again on connectionsRev and after a disconnect", async () => {
      const state = {
        github: { state: "connected", login: "octo-user" } as unknown,
      };
      const calls = serveGitHub(state);
      const view = render(<SettingsPage connectionsRev={0} />);
      await act(async () => undefined);
      const gh = row(en.github);
      expect(gh).toHaveTextContent("octo-user");
      const agents = () => calls.filter((c) => c === "GET /api/agents");
      expect(agents()).toHaveLength(1);
      state.github = { state: "expired", login: "octo-user" };
      await act(async () => {
        view.rerender(<SettingsPage connectionsRev={1} />);
      });
      expect(gh).toHaveTextContent(en.githubExpiredHint);
      // A credential may have changed: the catalog is asked again too.
      expect(agents()).toHaveLength(2);
      state.github = { state: "disconnected" };
      fireEvent.click(within(gh).getByRole("button", { name: en.disconnect }));
      await act(async () => {
        fireEvent.click(
          within(within(gh).getByRole("alertdialog")).getByRole("button", {
            name: en.disconnect,
          }),
        );
      });
      expect(gh).toHaveTextContent(en.pillNotConnected);
      expect(calls.filter((c) => c === "GET /api/connections")).toHaveLength(3);
    });

    it("keeps what it shows when a later read fails", async () => {
      serveGitHub({
        github: { state: "connected", login: "octo-user" },
        fail: true,
      });
      const view = render(<SettingsPage connectionsRev={0} />);
      await act(async () => undefined);
      await act(async () => {
        view.rerender(<SettingsPage connectionsRev={1} />);
      });
      expect(row(en.github)).toHaveTextContent("octo-user");
    });

    it("loads the whole page again after a failed first load", async () => {
      const state = { down: true };
      vi.stubGlobal(
        "fetch",
        vi.fn(async (input: RequestInfo | URL) => {
          const url = String(input);
          if (url === "/api/agents") return json(200, catalog);
          if (url === "/api/tokens" || url === "/api/harnesses")
            return json(200, []);
          if (state.down) return json(502, { code: "internal" });
          if (url === "/api/profile") return json(200, profile);
          if (url === "/api/connections") {
            return json(200, {
              github: { state: "connected", login: "octo-user" },
              claude: { signedIn: false },
              apiKeys: [],
            });
          }
          if (url === "/api/github/installations") {
            return json(200, { installations: [] });
          }
          throw new Error("unexpected " + url);
        }),
      );
      const view = render(<SettingsPage connectionsRev={0} />);
      await act(async () => undefined);
      expect(screen.getByRole("alert")).toHaveTextContent(en.loadFailed);
      state.down = false;
      await act(async () => {
        view.rerender(<SettingsPage connectionsRev={1} />);
      });
      expect(screen.queryByText(en.loadFailed, { exact: false })).toBeNull();
      expect(row(en.github)).toHaveTextContent("octo-user");
    });

    it("takes a connections change that comes in during the first load", async () => {
      const state = {
        github: { state: "connected", login: "octo-user" } as unknown,
      };
      let release = () => {};
      const profileGate = new Promise<void>((r) => {
        release = r;
      });
      vi.stubGlobal(
        "fetch",
        vi.fn(async (input: RequestInfo | URL) => {
          const url = String(input);
          if (url === "/api/agents") return json(200, catalog);
          if (url === "/api/tokens" || url === "/api/harnesses")
            return json(200, []);
          if (url === "/api/profile") {
            await profileGate;
            return json(200, profile);
          }
          if (url === "/api/connections") {
            return json(200, {
              github: state.github,
              claude: { signedIn: false },
              apiKeys: [],
            });
          }
          if (url === "/api/github/installations") {
            return json(200, { installations: [] });
          }
          throw new Error("unexpected " + url);
        }),
      );
      const view = render(<SettingsPage connectionsRev={0} />);
      await act(async () => undefined);
      state.github = { state: "disconnected" };
      await act(async () => {
        view.rerender(<SettingsPage connectionsRev={1} />);
      });
      await act(async () => {
        release();
      });
      expect(row(en.github)).toHaveTextContent(en.pillNotConnected);
      expect(row(en.github)).not.toHaveTextContent("octo-user");
    });

    it("shows a confirmed connection at once", async () => {
      vi.useFakeTimers({ shouldAdvanceTime: false });
      const state = { github: { state: "disconnected" } as unknown };
      const calls: string[] = [];
      vi.stubGlobal(
        "fetch",
        vi.fn(async (input: RequestInfo | URL) => {
          const url = String(input);
          if (url === "/api/tokens" || url === "/api/harnesses")
            return json(200, []);
          calls.push(url);
          if (url === "/api/profile") return json(200, profile);
          if (url === "/api/agents") return json(200, catalog);
          if (url === "/api/connections") {
            return json(200, {
              github: state.github,
              claude: { signedIn: false },
              apiKeys: [],
            });
          }
          if (url === "/api/connections/github/device") {
            return json(200, {
              userCode: "ABCD-1234",
              verificationUri: "https://github.com/login/device",
              expiresAt: new Date(Date.now() + 900_000).toISOString(),
              intervalSeconds: 5,
            });
          }
          if (url === "/api/github/installations") {
            return json(200, { installations: [] });
          }
          state.github = { state: "connected", login: "octo-user" };
          return json(200, { state: "connected", login: "octo-user" });
        }),
      );
      try {
        await renderPage();
        const gh = row(en.github);
        await act(async () => {
          fireEvent.click(within(gh).getByRole("button", { name: en.connect }));
        });
        await act(() => vi.advanceTimersByTimeAsync(5000));
        expect(within(gh).getAllByRole("status")[0]).toHaveTextContent(
          en.pillConnected,
        );
        expect(gh).toHaveTextContent("Connected as octo-user.");
        expect(calls.filter((c) => c === "/api/connections")).toHaveLength(2);
      } finally {
        vi.useRealTimers();
      }
    });
  });
});
