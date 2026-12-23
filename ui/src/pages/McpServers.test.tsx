import {
  act,
  fireEvent,
  render,
  screen,
  waitFor,
  within,
} from "@testing-library/react";

import type { McpServer, Project } from "../api/types.gen";
import { formatDateTime } from "../i18n/format";
import { resources } from "../i18n/resources";
import { Notifications, resetNotices } from "../notify";
import { json, routeFetch, type FetchCall } from "../test/routeFetch";
import { McpServers } from "./McpServers";

const en = resources.en.mcp;

const SECRET = "ghp_supersecret";

const github: McpServer = {
  id: "m1",
  name: "github",
  url: "https://api.githubcopilot.com/mcp/",
  headers: [
    { name: "Authorization", sensitive: true, valueRedacted: true },
    { name: "X-Api-Key", sensitive: true, valueRedacted: true },
    { name: "X-Team", value: "core", sensitive: false, valueRedacted: false },
  ],
  projectIds: ["p1", "p2"],
  createdAt: "2026-12-01T09:00:00Z",
  updatedAt: "2026-12-01T09:00:00Z",
  lastSeen: {
    status: "connected",
    sessionId: "s1",
    at: "2026-12-18T10:00:00Z",
  },
};

const broken: McpServer = {
  id: "m2",
  name: "docs",
  url: "https://docs.example.org/mcp",
  headers: [],
  projectIds: [],
  createdAt: "2026-12-02T09:00:00Z",
  updatedAt: "2026-12-02T09:00:00Z",
  lastSeen: {
    status: "failed",
    error: "401 Unauthorized",
    sessionId: "s2",
    at: "2026-12-18T11:00:00Z",
  },
};

const fresh: McpServer = {
  ...broken,
  id: "m3",
  name: "fresh",
  lastSeen: undefined,
};

const projects: Pick<Project, "id" | "name">[] = [
  { id: "p1", name: "apps" },
  { id: "p2", name: "web" },
];

function serve(servers: McpServer[], more: Record<string, Response> = {}) {
  return routeFetch({
    "GET /api/mcp/servers": json(200, { servers }),
    "GET /api/projects": json(200, { items: projects }),
    ...more,
  });
}

function renderServers(signalServerId?: string) {
  render(
    <>
      <McpServers signalServerId={signalServerId} />
      <Notifications />
    </>,
  );
}

const sent = (calls: FetchCall[], method: string) =>
  calls.filter((c) => c.method === method);

const addForm = () => screen.getByRole("form", { name: en.new });

afterEach(() => {
  vi.unstubAllGlobals();
  act(() => resetNotices());
});

describe("McpServers", () => {
  it("lists each server with its headers, a secret one redacted", async () => {
    serve([github]);
    renderServers();
    const row = await screen.findByRole("group", { name: "github" });
    const headers = within(row).getByRole("list", { name: en.headers });
    expect(headers).toHaveTextContent(`Authorization: ${en.redacted}`);
    expect(headers).toHaveTextContent("X-Team: core");
    expect(document.body).not.toHaveTextContent(SECRET);
    expect(within(row).getByText(github.url)).toBeInTheDocument();
  });

  it("shows the last report: status, time, error, or not seen yet", async () => {
    serve([github, broken, fresh]);
    renderServers();
    const ok = await screen.findByRole("group", { name: "github" });
    expect(within(ok).getByRole("status")).toHaveTextContent(
      en.statusConnected,
    );
    expect(within(ok).getByRole("status")).toHaveClass("pill-ok");
    expect(
      within(ok).getByText(
        `Last report ${formatDateTime(new Date("2026-12-18T10:00:00Z"))}`,
      ),
    ).toBeInTheDocument();
    const bad = screen.getByRole("group", { name: "docs" });
    expect(within(bad).getByRole("status")).toHaveTextContent(en.statusFailed);
    expect(within(bad).getByRole("status")).toHaveClass("pill-err");
    expect(within(bad).getByText("401 Unauthorized")).toBeInTheDocument();
    const none = screen.getByRole("group", { name: "fresh" });
    expect(within(none).getByRole("status")).toHaveTextContent(en.notSeen);
  });

  it("lists the projects a server is active in, or none", async () => {
    serve([github, broken]);
    renderServers();
    const row = await screen.findByRole("group", { name: "github" });
    expect(
      await within(row).findByText("Active in apps and web"),
    ).toBeInTheDocument();
    expect(
      within(screen.getByRole("group", { name: "docs" })).getByText(
        en.activeNone,
      ),
    ).toBeInTheDocument();
  });

  it("says that signal sessions load the signal server", async () => {
    serve([
      { ...github, signalServer: true },
      { ...broken, signalServer: true },
      fresh,
    ]);
    renderServers();
    const active = await screen.findByRole("group", { name: "github" });
    expect(within(active).getByText(en.signalSessions)).toBeInTheDocument();
    expect(
      await within(active).findByText("Active in apps and web"),
    ).toBeInTheDocument();
    const idle = screen.getByRole("group", { name: "docs" });
    expect(within(idle).getByText(en.signalSessions)).toBeInTheDocument();
    expect(within(idle).queryByText(en.activeNone)).toBeNull();
    const other = screen.getByRole("group", { name: "fresh" });
    expect(within(other).queryByText(en.signalSessions)).toBeNull();
    expect(within(other).getByText(en.activeNone)).toBeInTheDocument();
  });

  it("marks the given signal server, whatever the list says", async () => {
    serve([{ ...broken, signalServer: true }, fresh]);
    renderServers("m3");
    const chosen = await screen.findByRole("group", { name: "fresh" });
    expect(within(chosen).getByText(en.signalSessions)).toBeInTheDocument();
    expect(within(chosen).queryByText(en.activeNone)).toBeNull();
    const flagged = screen.getByRole("group", { name: "docs" });
    expect(within(flagged).queryByText(en.signalSessions)).toBeNull();
    expect(within(flagged).getByText(en.activeNone)).toBeInTheDocument();
  });

  it("marks no server when none is given as the signal server", async () => {
    serve([{ ...broken, signalServer: true }]);
    renderServers("");
    const flagged = await screen.findByRole("group", { name: "docs" });
    expect(within(flagged).getByText(en.activeNone)).toBeInTheDocument();
    expect(within(flagged).queryByText(en.signalSessions)).toBeNull();
  });

  it("says when no server is defined", async () => {
    serve([]);
    renderServers();
    expect(await screen.findByText(en.empty)).toBeInTheDocument();
  });

  it("reads the list again for a server added when it never loaded", async () => {
    routeFetch({
      "GET /api/mcp/servers": [
        json(500, { code: "internal" }),
        json(200, { servers: [github, broken] }),
      ],
      "GET /api/projects": json(200, { items: projects }),
      "POST /api/mcp/servers": json(201, broken),
    });
    renderServers();
    await screen.findByText(resources.en.errors.internal, { exact: false });
    const form = addForm();
    fireEvent.change(within(form).getByLabelText(en.name), {
      target: { value: "docs" },
    });
    fireEvent.change(within(form).getByLabelText(en.url), {
      target: { value: broken.url },
    });
    fireEvent.click(within(form).getByRole("button", { name: en.add }));
    expect(await screen.findByRole("group", { name: "docs" })).toBeVisible();
    expect(screen.getByRole("group", { name: "github" })).toBeVisible();
  });

  it("adds a server with its token and headers, a new one secret", async () => {
    const created: McpServer = {
      ...github,
      projectIds: [],
      lastSeen: undefined,
    };
    const calls = serve([], { "POST /api/mcp/servers": json(201, created) });
    renderServers();
    await screen.findByText(en.empty);
    const form = addForm();
    fireEvent.change(within(form).getByLabelText(en.name), {
      target: { value: " github " },
    });
    fireEvent.change(within(form).getByLabelText(en.url), {
      target: { value: github.url },
    });
    const token = within(form).getByLabelText(en.token);
    expect(token).toHaveAttribute("type", "password");
    expect(token).toHaveAccessibleDescription(en.tokenHint);
    fireEvent.change(token, { target: { value: ` ${SECRET} ` } });
    fireEvent.change(within(form).getByLabelText(en.headerName), {
      target: { value: "X-Api-Key" },
    });
    const value = within(form).getByLabelText(en.headerValue);
    expect(value).toHaveAttribute("type", "password");
    fireEvent.change(value, { target: { value: "k1" } });
    // A second header, plain.
    fireEvent.click(within(form).getByRole("button", { name: en.addHeader }));
    fireEvent.change(within(form).getAllByLabelText(en.headerName)[1], {
      target: { value: "X-Team" },
    });
    fireEvent.change(within(form).getAllByLabelText(en.headerValue)[1], {
      target: { value: "core" },
    });
    fireEvent.click(within(form).getAllByRole("switch")[1]);
    fireEvent.click(within(form).getByRole("button", { name: en.add }));

    expect(await screen.findByRole("group", { name: "github" })).toBeVisible();
    expect(sent(calls, "POST")).toEqual([
      {
        method: "POST",
        url: "/api/mcp/servers",
        body: {
          name: "github",
          url: github.url,
          headers: [
            {
              name: "Authorization",
              value: `Bearer ${SECRET}`,
              sensitive: true,
            },
            { name: "X-Api-Key", value: "k1", sensitive: true },
            { name: "X-Team", value: "core", sensitive: false },
          ],
        },
      },
    ]);
    // The form is empty again, the secret gone from the page.
    expect(within(addForm()).getByLabelText(en.name)).toHaveValue("");
    expect(within(addForm()).getByLabelText(en.token)).toHaveValue("");
    expect(document.body).not.toHaveTextContent(SECRET);
  });

  it.each([
    ["prefixes a bare token", "abc", "Bearer abc"],
    ["does not prefix a pasted Bearer token twice", "bearer abc", "Bearer abc"],
    ["sends another scheme as typed", " Basic bmV3OnB3 ", "Basic bmV3OnB3"],
    ["keeps a lower-case scheme other than bearer", "token abc", "token abc"],
  ])("%s", async (_, typed, want) => {
    const calls = serve([], {
      "POST /api/mcp/servers": json(201, { ...broken, lastSeen: undefined }),
    });
    renderServers();
    await screen.findByText(en.empty);
    const form = addForm();
    fireEvent.change(within(form).getByLabelText(en.name), {
      target: { value: "docs" },
    });
    fireEvent.change(within(form).getByLabelText(en.url), {
      target: { value: broken.url },
    });
    fireEvent.change(within(form).getByLabelText(en.token), {
      target: { value: typed },
    });
    fireEvent.click(within(form).getByRole("button", { name: en.add }));
    await waitFor(() => expect(sent(calls, "POST")).toHaveLength(1));
    expect(sent(calls, "POST")[0].body).toMatchObject({
      headers: [{ name: "Authorization", value: want, sensitive: true }],
    });
  });

  it("flags an Authorization row next to a token and sends nothing", async () => {
    const calls = serve([]);
    renderServers();
    await screen.findByText(en.empty);
    const form = addForm();
    fireEvent.change(within(form).getByLabelText(en.name), {
      target: { value: "docs" },
    });
    fireEvent.change(within(form).getByLabelText(en.url), {
      target: { value: broken.url },
    });
    fireEvent.change(within(form).getByLabelText(en.token), {
      target: { value: "abc" },
    });
    fireEvent.change(within(form).getByLabelText(en.headerName), {
      target: { value: "authorization" },
    });
    fireEvent.change(within(form).getByLabelText(en.headerValue), {
      target: { value: "Bearer xyz" },
    });
    expect(within(form).getByRole("alert")).toHaveTextContent(en.tokenClash);
    expect(within(form).getByLabelText(en.headerName)).toHaveAttribute(
      "aria-invalid",
      "true",
    );
    fireEvent.submit(form);
    expect(sent(calls, "POST")).toEqual([]);
    // Without the token the row is an ordinary header again.
    fireEvent.change(within(form).getByLabelText(en.token), {
      target: { value: "" },
    });
    expect(within(form).queryByRole("alert")).not.toBeInTheDocument();
  });

  it("sends and shows a capital name as typed", async () => {
    const created: McpServer = {
      ...broken,
      name: "GitHub",
      lastSeen: undefined,
    };
    const calls = serve([], { "POST /api/mcp/servers": json(201, created) });
    renderServers();
    await screen.findByText(en.empty);
    const form = addForm();
    expect(within(form).getByText(en.nameHint)).toBeInTheDocument();
    fireEvent.change(within(form).getByLabelText(en.name), {
      target: { value: "GitHub" },
    });
    fireEvent.change(within(form).getByLabelText(en.url), {
      target: { value: broken.url },
    });
    fireEvent.click(within(form).getByRole("button", { name: en.add }));

    expect(await screen.findByRole("group", { name: "GitHub" })).toBeVisible();
    expect(sent(calls, "POST")[0]?.body).toMatchObject({ name: "GitHub" });
  });

  it("edits without touching a secret: sent without a value", async () => {
    const calls = serve([github], {
      "PATCH /api/mcp/servers/m1": json(200, { ...github, name: "gh" }),
    });
    renderServers();
    const row = await screen.findByRole("group", { name: "github" });
    fireEvent.click(within(row).getByRole("button", { name: en.edit }));
    const form = within(row).getByRole("form", {
      name: "Edit github",
    });
    const token = within(form).getByLabelText(en.token);
    expect(token).toHaveValue("");
    expect(token).toHaveAttribute("placeholder", en.headerUnchanged);
    // The stored token is the token field's, not a header row.
    const names = within(form).getAllByLabelText(en.headerName);
    expect(names.map((n) => (n as HTMLInputElement).value)).toEqual([
      "X-Api-Key",
      "X-Team",
    ]);
    const values = within(form).getAllByLabelText(en.headerValue);
    expect(values[0]).toHaveValue("");
    expect(values[0]).toHaveAttribute("placeholder", en.headerUnchanged);
    expect(values[1]).toHaveValue("core");
    fireEvent.change(within(form).getByLabelText(en.name), {
      target: { value: "gh" },
    });
    fireEvent.click(within(form).getByRole("button", { name: en.save }));
    expect(await screen.findByRole("group", { name: "gh" })).toBeVisible();
    expect(sent(calls, "PATCH")[0].body).toEqual({
      name: "gh",
      url: github.url,
      headers: [
        { name: "Authorization", sensitive: true },
        { name: "X-Api-Key", sensitive: true },
        { name: "X-Team", value: "core", sensitive: false },
      ],
    });
  });

  it.each([
    ["replaces a stored token with a typed one", "new1", "Bearer new1"],
    [
      "replaces a stored token with another scheme as typed",
      "Basic bmV3OnB3",
      "Basic bmV3OnB3",
    ],
  ])("%s", async (_, typed, want) => {
    const calls = serve([github], {
      "PATCH /api/mcp/servers/m1": json(200, github),
    });
    renderServers();
    const row = await screen.findByRole("group", { name: "github" });
    fireEvent.click(within(row).getByRole("button", { name: en.edit }));
    const form = within(row).getByRole("form", { name: "Edit github" });
    fireEvent.change(within(form).getByLabelText(en.token), {
      target: { value: typed },
    });
    fireEvent.click(within(form).getByRole("button", { name: en.save }));
    await waitFor(() => expect(sent(calls, "PATCH")).toHaveLength(1));
    expect(sent(calls, "PATCH")[0].body).toMatchObject({
      headers: [
        { name: "Authorization", value: want, sensitive: true },
        { name: "X-Api-Key", sensitive: true },
        { name: "X-Team", value: "core", sensitive: false },
      ],
    });
  });

  it("removes a stored token: no Authorization header sent", async () => {
    const calls = serve([github], {
      "PATCH /api/mcp/servers/m1": json(200, github),
    });
    renderServers();
    const row = await screen.findByRole("group", { name: "github" });
    fireEvent.click(within(row).getByRole("button", { name: en.edit }));
    const form = within(row).getByRole("form", { name: "Edit github" });
    fireEvent.click(within(form).getByRole("button", { name: en.tokenRemove }));
    const token = within(form).getByLabelText(en.token);
    expect(token).not.toHaveAttribute("placeholder");
    expect(
      within(form).queryByRole("button", { name: en.tokenRemove }),
    ).not.toBeInTheDocument();
    fireEvent.click(within(form).getByRole("button", { name: en.save }));
    await waitFor(() => expect(sent(calls, "PATCH")).toHaveLength(1));
    expect(sent(calls, "PATCH")[0].body).toMatchObject({
      headers: [
        { name: "X-Api-Key", sensitive: true },
        { name: "X-Team", value: "core", sensitive: false },
      ],
    });
  });

  it("keeps a plain Authorization header as a row", async () => {
    const plain: McpServer = {
      ...broken,
      headers: [
        {
          name: "Authorization",
          value: "Basic x",
          sensitive: false,
          valueRedacted: false,
        },
      ],
    };
    serve([plain]);
    renderServers();
    const row = await screen.findByRole("group", { name: "docs" });
    fireEvent.click(within(row).getByRole("button", { name: en.edit }));
    const form = within(row).getByRole("form", { name: "Edit docs" });
    expect(within(form).getByLabelText(en.headerName)).toHaveValue(
      "Authorization",
    );
    expect(within(form).getByLabelText(en.headerValue)).toHaveValue("Basic x");
    expect(within(form).getByLabelText(en.token)).not.toHaveAttribute(
      "placeholder",
    );
  });

  it("asks for the value when a stored secret is made plain", async () => {
    serve([github]);
    renderServers();
    const row = await screen.findByRole("group", { name: "github" });
    fireEvent.click(within(row).getByRole("button", { name: en.edit }));
    const form = within(row).getByRole("form", { name: "Edit github" });
    fireEvent.click(within(form).getAllByRole("switch")[0]);
    const value = within(form).getAllByLabelText(en.headerValue)[0];
    expect(value).toHaveAttribute("type", "text");
    expect(value).toHaveAccessibleDescription(en.headerRevealHint);
    expect(value).toHaveAttribute("placeholder", en.headerValuePlaceholder);
  });

  it("words a refused field's rule at that field", async () => {
    serve([], {
      "POST /api/mcp/servers": json(400, {
        code: "invalid_request",
        field: "name",
        detail: "name_reserved",
      }),
    });
    renderServers();
    await screen.findByText(en.empty);
    const form = addForm();
    fireEvent.change(within(form).getByLabelText(en.name), {
      target: { value: "flow" },
    });
    fireEvent.change(within(form).getByLabelText(en.url), {
      target: { value: "https://x.example.org/mcp" },
    });
    fireEvent.click(within(form).getByRole("button", { name: en.add }));
    await within(form).findByText(en.invalidNameReserved);
    const name = within(form).getByLabelText(en.name);
    expect(name).toHaveAttribute("aria-invalid", "true");
    expect(name).toHaveAccessibleDescription(en.invalidNameReserved);
    expect(within(form).getByLabelText(en.url)).not.toHaveAttribute(
      "aria-invalid",
    );
  });

  it("puts a header rule under the headers and a taken name at the name", async () => {
    routeFetch({
      "GET /api/mcp/servers": json(200, { servers: [] }),
      "GET /api/projects": json(200, { items: projects }),
      "POST /api/mcp/servers": [
        json(400, {
          code: "invalid_request",
          field: "headers",
          detail: "header_value",
        }),
        json(409, { code: "conflict" }),
      ],
    });
    renderServers();
    await screen.findByText(en.empty);
    const form = addForm();
    fireEvent.change(within(form).getByLabelText(en.name), {
      target: { value: "github" },
    });
    fireEvent.change(within(form).getByLabelText(en.url), {
      target: { value: github.url },
    });
    fireEvent.change(within(form).getByLabelText(en.headerName), {
      target: { value: "Authorization" },
    });
    fireEvent.change(within(form).getByLabelText(en.headerValue), {
      target: { value: "x" },
    });
    fireEvent.click(within(form).getByRole("button", { name: en.add }));
    expect(
      await within(form).findByText(en.invalidHeaderValue),
    ).toBeInTheDocument();
    expect(within(form).getByLabelText(en.headerName)).toHaveAttribute(
      "aria-invalid",
      "true",
    );
    fireEvent.click(within(form).getByRole("button", { name: en.add }));
    await within(form).findByText(en.nameTaken);
    expect(within(form).getByLabelText(en.name)).toHaveAccessibleDescription(
      en.nameTaken,
    );
  });

  it("removes the confirmed server", async () => {
    const calls = serve([github, broken], {
      "DELETE /api/mcp/servers/m1": json(204),
    });
    renderServers();
    const row = await screen.findByRole("group", { name: "github" });
    fireEvent.click(within(row).getByRole("button", { name: en.remove }));
    const ask = within(row).getByRole("alertdialog");
    expect(ask).toHaveTextContent('Remove "github"?');
    fireEvent.click(within(ask).getByRole("button", { name: en.remove }));
    await waitFor(() =>
      expect(
        screen.queryByRole("group", { name: "github" }),
      ).not.toBeInTheDocument(),
    );
    expect(sent(calls, "DELETE")).toEqual([
      { method: "DELETE", url: "/api/mcp/servers/m1", body: undefined },
    ]);
    expect(screen.getByRole("group", { name: "docs" })).toBeInTheDocument();
  });
});
