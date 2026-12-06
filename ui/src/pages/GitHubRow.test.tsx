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
const errors = resources.en.errors;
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
  disconnect?: Response;
  // installations answers the installations reads in order, the last one
  // again; none: no installation lacks anything.
  installations?: Response[];
}

// installReads counts the installations reads; calls leaves them out.
let installReads = 0;

function serve(routes: Routes) {
  const calls: string[] = [];
  vi.stubGlobal(
    "fetch",
    vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const url = String(input);
      if (url === "/api/github/installations") {
        installReads++;
        const answers = routes.installations;
        if (!answers?.length) return json(200, { installations: [] });
        const a = answers.length > 1 ? answers.shift()! : answers[0];
        return a.clone();
      }
      calls.push(`${init?.method ?? "GET"} ${url}`);
      if (url === "/api/connections/github/device") {
        return routes.start ?? json(200, device);
      }
      if (url === "/api/connections/github/device/poll") {
        return routes.polls?.shift() ?? json(200, { state: "pending" });
      }
      if (url === "/api/connections/github") {
        return routes.disconnect ?? json(204);
      }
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
  installReads = 0;
});

afterEach(() => {
  act(() => resetNotices());
  vi.useRealTimers();
  vi.unstubAllGlobals();
  Reflect.deleteProperty(navigator, "clipboard");
});

describe("GitHubRow states", () => {
  it("unavailable: one line, no button", () => {
    serve({});
    const { row } = renderRow({ state: "disconnected", available: false });
    expect(row).toHaveTextContent(en.githubUnavailable);
    expect(within(row).getByRole("status")).toHaveTextContent(
      en.pillUnavailable,
    );
    expect(within(row).queryByRole("button")).toBeNull();
  });

  it("disconnected: Connect", () => {
    serve({});
    const { row } = renderRow({ state: "disconnected" });
    expect(row).toHaveTextContent(en.githubDisconnectedHint);
    expect(row).toHaveTextContent(en.pillNotConnected);
    expect(
      within(row).getByRole("button", { name: en.connect }),
    ).toBeInTheDocument();
  });

  it("connecting without a code here: Start again", () => {
    serve({});
    const { row } = renderRow({ state: "pending" });
    expect(row).toHaveTextContent(en.githubPendingHint);
    expect(row).toHaveTextContent(en.pillConnecting);
    expect(
      within(row).getByRole("button", { name: en.startAgain }),
    ).toBeInTheDocument();
  });

  it("connected: login, since, renew by, Disconnect", () => {
    serve({});
    const { row } = renderRow({
      state: "connected",
      login: "octo-user",
      connectedAt: "2026-11-20T09:00:00Z",
      refreshExpiresAt: "2027-05-20T09:00:00Z",
    });
    expect(row).toHaveTextContent(
      "Connected as octo-user · since 20.11.2026 · renew by 20.05.2027",
    );
    expect(row).toHaveTextContent(en.pillConnected);
    expect(
      within(row).getByRole("button", { name: en.disconnect }),
    ).toBeInTheDocument();
    expect(within(row).queryByRole("button", { name: en.connect })).toBeNull();
    const again = within(row).getByRole("button", { name: en.reconnect });
    expect(again).not.toHaveClass("primary");
    expect(again).not.toHaveAttribute("title");
    expect(row).toHaveTextContent(
      `renew by 20.05.2027. ${en.githubReconnectHint}`,
    );
  });

  it("connected without a login says only connected", () => {
    serve({});
    const { row } = renderRow({ state: "connected" });
    expect(row).toHaveTextContent(en.githubConnected);
  });

  it("expired: a warning and Reconnect", () => {
    serve({});
    const { row } = renderRow({ state: "expired", login: "octo-user" });
    expect(row).toHaveTextContent(en.githubExpiredHint);
    expect(row).toHaveTextContent(en.pillReconnect);
    expect(within(row).getByRole("button", { name: en.reconnect })).toHaveClass(
      "primary",
    );
    expect(
      within(row).getByRole("button", { name: en.disconnect }),
    ).toBeInTheDocument();
  });

  it("an unknown state reads as error", () => {
    serve({});
    const { row } = renderRow({ state: "odd" as "pending" });
    expect(row).toHaveTextContent(en.githubUnknownState);
    expect(row).toHaveTextContent(en.pillError);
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

  it("shows the code, the link and the countdown", async () => {
    const { row } = await connect();
    const panel = within(row).getByRole("region", { name: en.deviceTitle });
    expect(within(panel).getByLabelText(en.deviceCode)).toHaveTextContent(
      "ABCD-1234",
    );
    const link = within(panel).getByRole("link", { name: en.deviceOpen });
    expect(link).toHaveAttribute("href", "https://github.com/login/device");
    expect(link).toHaveAttribute("target", "_blank");
    expect(link).toHaveAttribute("rel", "noopener noreferrer");
    expect(panel).toHaveTextContent("The code expires in 15:00.");
    expect(panel).toHaveTextContent(en.deviceWaiting);
    expect(row).toHaveTextContent(en.pillConnecting);
    // The panel says what to do; the row does not claim a stale start.
    expect(row).toHaveTextContent(en.githubDisconnectedHint);
    expect(row).not.toHaveTextContent(en.githubPendingHint);
    await advance(61_000);
    expect(panel).toHaveTextContent("The code expires in 13:59.");
  });

  it("drops a link that is not http(s)", async () => {
    const { row } = await connect({
      start: json(200, { ...device, verificationUri: "javascript:x" }),
    });
    expect(within(row).queryByRole("link")).toBeNull();
  });

  it("copies the code and says so", async () => {
    const write = vi.fn(async () => undefined);
    Object.defineProperty(navigator, "clipboard", {
      value: { writeText: write },
      configurable: true,
    });
    const { row } = await connect();
    await act(async () => {
      fireEvent.click(within(row).getByRole("button", { name: en.deviceCopy }));
    });
    expect(write).toHaveBeenCalledWith("ABCD-1234");
    expect(
      within(row).getByRole("button", { name: en.deviceCopied }),
    ).toBeInTheDocument();
    await advance(2000);
    expect(
      within(row).getByRole("button", { name: en.deviceCopy }),
    ).toBeInTheDocument();
  });

  it("selects the code when copying fails", async () => {
    Object.defineProperty(document, "execCommand", {
      value: () => false,
      configurable: true,
      writable: true,
    });
    const { row } = await connect();
    await act(async () => {
      fireEvent.click(within(row).getByRole("button", { name: en.deviceCopy }));
    });
    expect(within(row).getByRole("alert")).toHaveTextContent(
      en.deviceCopyFailed,
    );
    expect(window.getSelection()?.toString()).toBe("ABCD-1234");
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

  it("success without a login", async () => {
    const { row } = await connect({
      polls: [json(200, { state: "connected" })],
    });
    await advance(5000);
    expect(row).toHaveTextContent(en.deviceConnected);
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
    expect(within(row).getByRole("region")).toBeInTheDocument();
  });

  it("no code on the server: a neutral start-again, not a denial", async () => {
    const { row } = await connect({
      polls: [json(200, { state: "disconnected", noCode: true })],
    });
    await advance(5000);
    expect(row).toHaveTextContent(en.deviceEnded);
    expect(row).not.toHaveTextContent(en.deviceDenied);
    expect(within(row).queryByRole("alert")).toBeNull();
    expect(
      within(row).getByRole("button", { name: en.tryAgain }),
    ).toBeInTheDocument();
  });

  it("a proxy's 502 page during the wait is retried, not a failure", async () => {
    const { row } = await connect({
      polls: [
        new Response("<html>Bad Gateway</html>", { status: 502 }),
        json(200, { state: "connected" }),
      ],
    });
    await advance(5000);
    expect(within(row).queryByRole("alert")).toBeNull();
    await advance(5000);
    expect(row).toHaveTextContent(en.deviceConnected);
  });

  it("expired: says so", async () => {
    const { row } = await connect({ polls: [json(200, { state: "expired" })] });
    await advance(5000);
    expect(within(row).getByRole("alert")).toHaveTextContent(en.deviceExpired);
  });

  it("a failed start says why", async () => {
    const { row } = await connect({ start: json(502, { code: "upstream" }) });
    expect(within(row).getByRole("alert")).toHaveTextContent(
      `${en.deviceFailed} ${errors.upstream}`,
    );
  });

  it("a 501 at start shows the row as unavailable", async () => {
    const { row } = await connect({
      start: json(501, { code: "not_implemented" }),
    });
    expect(row).toHaveTextContent(en.githubUnavailable);
    expect(within(row).queryByRole("button")).toBeNull();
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
    const panel = within(row).getByRole("region", { name: en.deviceTitle });
    expect(within(panel).getByLabelText(en.deviceCode)).toHaveTextContent(
      "ABCD-1234",
    );
    expect(
      within(row).queryByRole("button", { name: en.disconnect }),
    ).toBeNull();
    // The stored token works until the new one replaces it.
    expect(row.querySelector(".label-pill")).toHaveTextContent(
      en.pillConnected,
    );
    expect(row).not.toHaveTextContent(en.pillConnecting);
    expect(row).toHaveTextContent("Connected as octo-user");
    expect(row).not.toHaveTextContent(en.githubDisconnectedHint);
    await advance(5000);
    expect(onConnected).toHaveBeenCalledWith({
      state: "connected",
      login: "octo-user",
      available: true,
    });
    expect(calls).not.toContain("DELETE /api/connections/github");
  });

  it("connected: a cancelled reconnect shows Reconnect again", async () => {
    serve({});
    const { row } = renderRow({ state: "connected", login: "octo-user" });
    await act(async () => {
      fireEvent.click(within(row).getByRole("button", { name: en.reconnect }));
    });
    fireEvent.click(within(row).getByRole("button", { name: en.cancel }));
    expect(row).toHaveTextContent(en.pillConnected);
    expect(
      within(row).getByRole("button", { name: en.reconnect }),
    ).toBeInTheDocument();
  });

  it("connected: an expired reconnect shows Reconnect, not Try again", async () => {
    serve({ polls: [json(200, { state: "expired" })] });
    const { row } = renderRow({ state: "connected", login: "octo-user" });
    await act(async () => {
      fireEvent.click(within(row).getByRole("button", { name: en.reconnect }));
    });
    await advance(5000);
    expect(within(row).getByRole("alert")).toHaveTextContent(en.deviceExpired);
    expect(
      within(row).getByRole("button", { name: en.reconnect }),
    ).toBeInTheDocument();
    expect(within(row).queryByRole("button", { name: en.tryAgain })).toBeNull();
  });

  it("connected: a reconnect whose code the server lost is no success", async () => {
    serve({
      polls: [
        json(200, { state: "connected", noCode: true, login: "octo-user" }),
      ],
    });
    const { row, onConnected } = renderRow({
      state: "connected",
      login: "octo-user",
    });
    await act(async () => {
      fireEvent.click(within(row).getByRole("button", { name: en.reconnect }));
    });
    await advance(5000);
    expect(onConnected).not.toHaveBeenCalled();
    expect(within(row).queryByRole("region")).toBeNull();
    expect(row).toHaveTextContent(en.deviceEnded);
    expect(
      within(row).getByRole("button", { name: en.reconnect }),
    ).toBeInTheDocument();
  });

  it("a first connect another tab confirmed still counts", async () => {
    const { row, onConnected } = await connect({
      polls: [
        json(200, { state: "connected", noCode: true, login: "octo-user" }),
      ],
    });
    await advance(5000);
    expect(onConnected).toHaveBeenCalled();
    expect(row).toHaveTextContent("Connected as octo-user.");
  });

  it("says when polling paused in a hidden tab", async () => {
    let hidden = false;
    Object.defineProperty(document, "hidden", {
      configurable: true,
      get: () => hidden,
    });
    const { row } = await connect();
    hidden = true;
    act(() => {
      document.dispatchEvent(new Event("visibilitychange"));
    });
    await advance(60_000);
    expect(row).toHaveTextContent(en.devicePaused);
    hidden = false;
    act(() => {
      document.dispatchEvent(new Event("visibilitychange"));
    });
    expect(row).toHaveTextContent(en.deviceWaiting);
  });
});

describe("GitHubRow disconnect", () => {
  const connected: Conn = {
    state: "connected",
    login: "octo-user",
  };

  it("asks first, explaining the effect, then disconnects", async () => {
    const calls = serve({});
    const { row, onChanged } = renderRow(connected);
    fireEvent.click(within(row).getByRole("button", { name: en.disconnect }));
    const dialog = within(row).getByRole("alertdialog");
    expect(dialog).toHaveTextContent(en.confirmDisconnect);
    await act(async () => {
      fireEvent.click(
        within(dialog).getByRole("button", { name: en.disconnect }),
      );
    });
    expect(calls).toEqual(["DELETE /api/connections/github"]);
    expect(onChanged).toHaveBeenCalled();
    expect(within(row).queryByRole("alertdialog")).toBeNull();
  });

  it("Cancel keeps the connection", () => {
    const calls = serve({});
    const { row } = renderRow(connected);
    fireEvent.click(within(row).getByRole("button", { name: en.disconnect }));
    fireEvent.click(within(row).getByRole("button", { name: en.cancel }));
    expect(within(row).queryByRole("alertdialog")).toBeNull();
    expect(calls).toEqual([]);
  });

  it("says why a disconnect failed", async () => {
    serve({ disconnect: json(501, { code: "not_implemented" }) });
    const { row, onChanged } = renderRow(connected);
    fireEvent.click(within(row).getByRole("button", { name: en.disconnect }));
    await act(async () => {
      fireEvent.click(
        within(within(row).getByRole("alertdialog")).getByRole("button", {
          name: en.disconnect,
        }),
      );
    });
    expect(screen.getByRole("alert")).toHaveTextContent(errors.not_implemented);
    expect(onChanged).not.toHaveBeenCalled();
  });
});

describe("GitHubRow permission gaps", () => {
  const appUrl = "https://github.com/settings/apps/flow-octo/permissions";
  const instUrl = "https://github.com/settings/installations/186955729";
  const install = (missing: unknown[], suspended = false) => ({
    id: 186955729,
    account: "octo",
    appSettingsUrl: appUrl,
    installationUrl: instUrl,
    missing,
    suspended,
  });
  const actionsRead = json(200, {
    installations: [
      install([{ permission: "actions", needed: "write", granted: "read" }]),
    ],
  });
  const noGaps = json(200, { installations: [install([])] });
  const gapLine =
    "The installation on octo grants Actions read-only; Flow needs read and write.";
  const settle = () => act(async () => undefined);

  afterEach(() => {
    Reflect.deleteProperty(document, "visibilityState");
  });

  it("names a gap and links both pages", async () => {
    serve({ installations: [actionsRead] });
    const { row } = renderRow({ state: "connected", login: "octo" });
    await settle();
    expect(row).toHaveTextContent(gapLine);
    const app = within(row).getByRole("link", { name: en.githubFixApp });
    expect(app).toHaveAttribute("href", appUrl);
    expect(app).toHaveAttribute("target", "_blank");
    expect(app).toHaveAttribute("rel", "noopener noreferrer");
    expect(
      within(row).getByRole("link", { name: en.githubFixInstallation }),
    ).toHaveAttribute("href", instUrl);
    expect(row).toHaveTextContent(en.githubFixAppHint);
    expect(row).toHaveTextContent(en.githubFixInstallationHint);
    expect(installReads).toBe(1);
  });

  it("says no access for a permission not granted at all", async () => {
    serve({
      installations: [
        json(200, {
          installations: [
            install([
              { permission: "workflows", needed: "write", granted: "" },
            ]),
          ],
        }),
      ],
    });
    const { row } = renderRow({ state: "connected", login: "octo" });
    await settle();
    expect(row).toHaveTextContent(
      "The installation on octo grants Workflows no access; Flow needs read and write.",
    );
  });

  it("warns about nothing when nothing is missing", async () => {
    serve({ installations: [noGaps] });
    const { row } = renderRow({ state: "connected", login: "octo" });
    await settle();
    expect(installReads).toBe(1);
    expect(within(row).queryByRole("link")).toBeNull();
    expect(within(row).getAllByRole("status")).toHaveLength(1);
  });

  it("shows nothing when the read fails; the row stays connected", async () => {
    serve({ installations: [json(502, { code: "upstream" })] });
    const { row } = renderRow({ state: "connected", login: "octo" });
    await settle();
    expect(installReads).toBe(1);
    expect(within(row).queryByRole("link")).toBeNull();
    expect(row).toHaveTextContent(en.pillConnected);
    expect(within(row).queryByRole("alert")).toBeNull();
  });

  it("keeps the last answer when a later read fails", async () => {
    serve({ installations: [actionsRead, json(502, { code: "upstream" })] });
    const { row } = renderRow({ state: "connected", login: "octo" });
    await settle();
    expect(row).toHaveTextContent(gapLine);
    Object.defineProperty(document, "visibilityState", {
      configurable: true,
      get: () => "visible",
    });
    await act(async () => {
      document.dispatchEvent(new Event("visibilitychange"));
    });
    expect(installReads).toBe(2);
    expect(row).toHaveTextContent(gapLine);
  });

  it("names a suspended installation and links only its page", async () => {
    serve({
      installations: [json(200, { installations: [install([], true)] })],
    });
    const { row } = renderRow({ state: "connected", login: "octo" });
    await settle();
    expect(row).toHaveTextContent(
      "GitHub suspended the installation on octo: agents reach none of its repositories.",
    );
    expect(row).toHaveTextContent(en.githubFixSuspendedHint);
    expect(row).not.toHaveTextContent(en.githubFixInstallationHint);
    expect(within(row).getAllByRole("link")).toHaveLength(1);
    expect(
      within(row).getByRole("link", { name: en.githubFixInstallation }),
    ).toHaveAttribute("href", instUrl);
  });

  describe("the connection changes", () => {
    const base = {
      available: true,
      state: "connected",
      login: "octo",
      connectedAt: "2026-11-20T09:00:00Z",
    } as const;
    const props = { onConnected: vi.fn(), onChanged: vi.fn() };

    it("reads again for a new connection, not for an equal object", async () => {
      serve({ installations: [actionsRead] });
      const view = render(<GitHubRow connection={{ ...base }} {...props} />);
      await settle();
      expect(installReads).toBe(1);
      await act(async () => {
        view.rerender(<GitHubRow connection={{ ...base }} {...props} />);
      });
      expect(installReads).toBe(1);
      await act(async () => {
        view.rerender(
          <GitHubRow
            connection={{ ...base, connectedAt: "2026-12-03T09:00:00Z" }}
            {...props}
          />,
        );
      });
      expect(installReads).toBe(2);
    });

    it("shows no earlier gap after a disconnect and reconnect", async () => {
      let answer: () => Promise<Response> = async () => actionsRead.clone();
      vi.stubGlobal(
        "fetch",
        vi.fn(() => answer()),
      );
      const view = render(<GitHubRow connection={{ ...base }} {...props} />);
      await settle();
      const row = screen.getByRole("group", { name: en.github });
      expect(row).toHaveTextContent(gapLine);
      await act(async () => {
        view.rerender(
          <GitHubRow
            connection={{ available: true, state: "disconnected" }}
            {...props}
          />,
        );
      });
      expect(row).not.toHaveTextContent(gapLine);
      answer = () => new Promise<Response>(() => {});
      await act(async () => {
        view.rerender(<GitHubRow connection={{ ...base }} {...props} />);
      });
      expect(row).toHaveTextContent(en.pillConnected);
      expect(row).not.toHaveTextContent(gapLine);
    });
  });

  it.each<Conn>([
    { state: "disconnected" },
    { state: "expired", login: "octo" },
  ])("does not ask while $state", async (conn) => {
    serve({ installations: [actionsRead] });
    renderRow(conn);
    await settle();
    expect(installReads).toBe(0);
  });

  it("reads again when the tab turns visible and drops a fixed gap", async () => {
    serve({ installations: [actionsRead, noGaps] });
    const { row } = renderRow({ state: "connected", login: "octo" });
    await settle();
    expect(row).toHaveTextContent(gapLine);
    let visibility = "hidden";
    Object.defineProperty(document, "visibilityState", {
      configurable: true,
      get: () => visibility,
    });
    await act(async () => {
      document.dispatchEvent(new Event("visibilitychange"));
    });
    expect(installReads).toBe(1);
    visibility = "visible";
    await act(async () => {
      document.dispatchEvent(new Event("visibilitychange"));
    });
    expect(installReads).toBe(2);
    expect(row).not.toHaveTextContent(gapLine);
    expect(within(row).queryByRole("link")).toBeNull();
  });

  it("keeps the newer answer when an older one arrives late", async () => {
    let release = () => {};
    const gate = new Promise<void>((r) => {
      release = r;
    });
    let n = 0;
    vi.stubGlobal(
      "fetch",
      vi.fn(async () => {
        n++;
        if (n === 1) {
          await gate;
          return actionsRead.clone();
        }
        return noGaps.clone();
      }),
    );
    const { row } = renderRow({ state: "connected", login: "octo" });
    Object.defineProperty(document, "visibilityState", {
      configurable: true,
      get: () => "visible",
    });
    await act(async () => {
      document.dispatchEvent(new Event("visibilitychange"));
    });
    await act(async () => {
      release();
    });
    expect(n).toBe(2);
    expect(row).not.toHaveTextContent(gapLine);
  });
});
