import { fireEvent, render, screen, waitFor } from "@testing-library/react";

import type { McpServer, SignalSettings } from "../api/types.gen";
import { resources } from "../i18n/resources";
import { json, routeFetch } from "../test/routeFetch";
import { settings, token } from "../test/signals";
import { SignalsSection } from "./SignalsSection";

const en = resources.en.signals;

const server = (id: string, name: string): McpServer => ({
  id,
  name,
  url: `https://mcp.example/${name}`,
  headers: [],
  projectIds: [],
  createdAt: "2026-12-19T10:00:00Z",
  updatedAt: "2026-12-19T10:00:00Z",
});

// serve answers the section's first reads (settings, MCP servers) and the
// PUTs with the settings as answered after them.
function serve(after: Partial<SignalSettings> = {}) {
  const calls = routeFetch({
    "GET /api/signals/settings": json(200, settings()),
    "GET /api/mcp/servers": json(200, {
      servers: [server("m1", "radar"), server("m2", "context7")],
    }),
    "PUT /api/signals/settings": json(200, settings(after)),
  });
  return calls;
}

const puts = (calls: { method: string; body?: unknown }[]) =>
  calls.filter((c) => c.method === "PUT").map((c) => c.body);

describe("SignalsSection", () => {
  afterEach(() => vi.unstubAllGlobals());

  it("saves the inbound's switch on its own", async () => {
    const calls = serve({ enabled: false });
    render(<SignalsSection />);
    // One server or none, each MCP server once.
    expect(await screen.findByRole("radio", { name: /radar/ })).toHaveAttribute(
      "aria-checked",
      "true",
    );
    expect(screen.getAllByRole("radio")).toHaveLength(3);
    expect(screen.getByLabelText(en.endpoint)).toHaveValue(
      `${window.location.origin}/api/signals/radar`,
    );

    fireEvent.click(screen.getByRole("switch", { name: en.enabled }));
    await waitFor(() => expect(puts(calls)).toHaveLength(1));
    expect(puts(calls)[0]).toEqual({ enabled: false });
  });

  it("saves one project's switch alone", async () => {
    const calls = serve();
    render(<SignalsSection />);
    fireEvent.click(
      await screen.findByRole("switch", {
        name: en.shipToggle.replace("{{name}}", "beta"),
      }),
    );
    await waitFor(() => expect(puts(calls)).toHaveLength(1));
    expect(puts(calls)[0]).toEqual({
      projects: [{ projectId: "pb", ship: false }],
    });
  });

  it("shows a new token once, with its copy", async () => {
    const calls = routeFetch({
      "GET /api/signals/settings": json(200, settings()),
      "GET /api/mcp/servers": json(200, { servers: [] }),
      "POST /api/signals/settings/token": json(200, token()),
    });
    render(<SignalsSection />);
    fireEvent.click(
      await screen.findByRole("button", { name: en.tokenRegenerate }),
    );
    const shown = await screen.findByLabelText(en.token);
    expect(shown).toHaveValue(token().token);
    expect(screen.getByText(en.tokenOnce)).toBeInTheDocument();
    expect(
      screen.getByRole("button", { name: en.copyToken }),
    ).toBeInTheDocument();
    expect(calls.filter((c) => c.method === "POST")).toHaveLength(1);
  });

  it("says when the settings could not be saved", async () => {
    const calls = routeFetch({
      "GET /api/signals/settings": json(200, settings()),
      "GET /api/mcp/servers": json(200, { servers: [] }),
      "PUT /api/signals/settings": json(503, {
        code: "sandbox_unavailable",
      }),
    });
    render(<SignalsSection />);
    fireEvent.click(await screen.findByRole("switch", { name: en.enabled }));
    expect(await screen.findByRole("alert")).toHaveTextContent(
      `${en.settingsSaveFailed} ${resources.en.errors.sandbox_unavailable}`,
    );
    expect(puts(calls)).toEqual([{ enabled: false }]);
  });
});
