import { act, fireEvent, render, screen, within } from "@testing-library/react";

import { resources } from "../i18n/resources";
import type { GitHubConnection } from "../api/types.gen";
import { Notifications, resetNotices } from "../notify";
import { GitHubRow } from "./GitHubRow";

// conn is a connection on a server with a GitHub App unless said otherwise.
type Conn = Omit<GitHubConnection, "available"> & { available?: boolean };
const full = (c: Conn): GitHubConnection => ({ available: true, ...c });
import { forgetDeviceFlow } from "./useDeviceFlow";

const en = resources.en.settings;
const T0 = Date.parse("2026-11-27T10:00:00Z");

const json = (status: number, body?: unknown) =>
  new Response(body === undefined ? null : JSON.stringify(body), { status });

const device = {
  userCode: "ABCD-1234",
  verificationUri: "https://github.com/login/device",
  expiresAt: new Date(T0 + 15 * 60_000).toISOString(),
  intervalSeconds: 5,
};

interface Routes {
  start?: Response;
  polls?: Response[];
  installations?: Response;
}

function serve(routes: Routes) {
  const calls: string[] = [];
  vi.stubGlobal(
    "fetch",
    vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const url = String(input);
      if (url === "/api/github/installations") {
        return (
          routes.installations?.clone() ?? json(200, { installations: [] })
        );
      }
      calls.push(`${init?.method ?? "GET"} ${url}`);
      if (url === "/api/connections/github/device") {
        return routes.start ?? json(200, device);
      }
      if (url === "/api/connections/github/device/poll") {
        return routes.polls?.shift() ?? json(200, { state: "pending" });
      }
      if (url === "/api/connections/github") return json(204);
      throw new Error("unexpected " + url);
    }),
  );
  return calls;
}

function renderRow(connection: Conn) {
  const onConnected = vi.fn();
  const onChanged = vi.fn();
  render(
    <>
      <GitHubRow
        connection={full(connection)}
        onConnected={onConnected}
        onChanged={onChanged}
      />
      <Notifications />
    </>,
  );
  return {
    row: screen.getByRole("group", { name: en.github }),
    onConnected,
    onChanged,
  };
}

const advance = (ms: number) => act(() => vi.advanceTimersByTimeAsync(ms));

beforeEach(() => {
  vi.useFakeTimers({ shouldAdvanceTime: false });
  vi.setSystemTime(T0);
  forgetDeviceFlow();
});

afterEach(() => {
  act(() => resetNotices());
  vi.useRealTimers();
  vi.unstubAllGlobals();
});

describe("GitHubRow states", () => {
  it.each<[Conn, string]>([
    [{ state: "disconnected" }, en.connect],
    [{ state: "connected", login: "octo-user" }, en.disconnect],
    [{ state: "expired", login: "octo-user" }, en.reconnect],
  ])("%o offers %s", (conn, button) => {
    serve({});
    const { row } = renderRow(conn);
    expect(
      within(row).getByRole("button", { name: button }),
    ).toBeInTheDocument();
  });
});

describe("GitHubRow device flow", () => {
  async function connect(routes: Routes = {}) {
    const calls = serve(routes);
    const r = renderRow({ state: "disconnected" });
    await act(async () => {
      fireEvent.click(within(r.row).getByRole("button", { name: en.connect }));
    });
    return { ...r, calls };
  }

  it("shows the code and a safe link", async () => {
    const { row } = await connect();
    const panel = within(row).getByRole("region", { name: en.deviceTitle });
    expect(within(panel).getByLabelText(en.deviceCode)).toHaveTextContent(
      "ABCD-1234",
    );
    const link = within(panel).getByRole("link", { name: en.deviceOpen });
    expect(link).toHaveAttribute("href", "https://github.com/login/device");
    expect(link).toHaveAttribute("rel", "noopener noreferrer");
  });

  it("drops a link that is not http(s)", async () => {
    const { row } = await connect({
      start: json(200, { ...device, verificationUri: "javascript:x" }),
    });
    expect(within(row).queryByRole("link")).toBeNull();
  });

  it("success: says so and hands the connection up", async () => {
    const { row, onConnected } = await connect({
      polls: [json(200, { state: "connected", login: "octo-user" })],
    });
    await advance(5000);
    expect(within(row).queryByRole("region")).toBeNull();
    expect(row).toHaveTextContent("Connected as octo-user.");
    expect(onConnected).toHaveBeenCalledWith({
      state: "connected",
      login: "octo-user",
      available: true,
    });
  });

  it("denied: says so and offers another try", async () => {
    const { row, calls } = await connect({
      polls: [json(200, { state: "denied" })],
    });
    await advance(5000);
    expect(within(row).getByRole("alert")).toHaveTextContent(en.deviceDenied);
    await act(async () => {
      fireEvent.click(within(row).getByRole("button", { name: en.tryAgain }));
    });
    expect(
      calls.filter((c) => c === "POST /api/connections/github/device"),
    ).toHaveLength(2);
  });

  it("Cancel closes the panel and stops polling", async () => {
    const { row, calls } = await connect();
    fireEvent.click(within(row).getByRole("button", { name: en.cancel }));
    expect(within(row).queryByRole("region")).toBeNull();
    await advance(30_000);
    expect(calls.some((c) => c.endsWith("/poll"))).toBe(false);
  });

  it("connected: Reconnect starts a new code without disconnecting", async () => {
    const calls = serve({
      polls: [json(200, { state: "connected", login: "octo-user" })],
    });
    const { row, onConnected } = renderRow({
      state: "connected",
      login: "octo-user",
    });
    await act(async () => {
      fireEvent.click(within(row).getByRole("button", { name: en.reconnect }));
    });
    expect(within(row).getByRole("region")).toBeInTheDocument();
    await advance(5000);
    expect(onConnected).toHaveBeenCalled();
    expect(calls).not.toContain("DELETE /api/connections/github");
  });
});

describe("GitHubRow disconnect", () => {
  it("asks first, then disconnects", async () => {
    const calls = serve({});
    const { row, onChanged } = renderRow({
      state: "connected",
      login: "octo-user",
    });
    fireEvent.click(within(row).getByRole("button", { name: en.disconnect }));
    const dialog = within(row).getByRole("alertdialog");
    expect(calls).toEqual([]);
    await act(async () => {
      fireEvent.click(
        within(dialog).getByRole("button", { name: en.disconnect }),
      );
    });
    expect(calls).toEqual(["DELETE /api/connections/github"]);
    expect(onChanged).toHaveBeenCalled();
  });
});

describe("GitHubRow permission gaps", () => {
  it("names a gap and links the fix pages", async () => {
    const appUrl = "https://github.com/settings/apps/flow-octo/permissions";
    serve({
      installations: json(200, {
        installations: [
          {
            id: 186955729,
            account: "octo",
            appSettingsUrl: appUrl,
            installationUrl:
              "https://github.com/settings/installations/186955729",
            missing: [
              { permission: "actions", needed: "write", granted: "read" },
            ],
            suspended: false,
          },
        ],
      }),
    });
    const { row } = renderRow({ state: "connected", login: "octo" });
    await act(async () => undefined);
    expect(row).toHaveTextContent(
      "The installation on octo grants Actions read-only; Flow needs read and write.",
    );
    expect(
      within(row).getByRole("link", { name: en.githubFixApp }),
    ).toHaveAttribute("href", appUrl);
  });
});
