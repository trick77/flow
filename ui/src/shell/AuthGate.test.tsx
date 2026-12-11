import {
  act,
  fireEvent,
  render,
  type RenderResult,
  screen,
  waitFor,
  within,
} from "@testing-library/react";

import { App } from "../App";
import { getAuthSession, getProfile, logout } from "../api";
import { resources } from "../i18n/resources";
import { FakeEventSource } from "../test/fakeEventSource";
import { installPush } from "../test/fakePush";
import { AccountContext, AuthGate, SignIn } from "./AuthGate";
import { UserMenu } from "./UserMenu";

// The real logout and session check, watched: a test can wait for their
// answers to be handled.
vi.mock("../api", async (importOriginal) => {
  const api = await importOriginal<typeof import("../api")>();
  return {
    ...api,
    getAuthSession: vi.fn(api.getAuthSession),
    logout: vi.fn(api.logout),
  };
});

const en = resources.en;

// signOutHandled waits until the one sign-out's answer is settled. The
// gate subscribed to it first, so its handler has run by then.
async function signOutHandled() {
  const results = vi.mocked(logout).mock.results;
  await waitFor(() => expect(results.length).toBeGreaterThanOrEqual(1));
  expect(results).toHaveLength(1);
  await act(async () => {
    await (results[0].value as Promise<void>).catch(() => {});
  });
}

// giveUp has the browser give up on the live events stream and waits until
// the gate handled the session check that follows (the gate subscribed to it
// first, so its handler has run). A stream given up on is closed and
// recreated after a second's backoff: wait for that one, so a browser could
// send the failure, never fail the closed one.
async function giveUp() {
  let live!: FakeEventSource;
  await waitFor(() => {
    const streams = FakeEventSource.forUrl("/api/events");
    live = streams[streams.length - 1];
    expect(live.closed).toBe(false);
  });
  const checks = vi.mocked(getAuthSession).mock.results;
  const before = checks.length;
  act(() => live.fail(true));
  expect(checks).toHaveLength(before + 1);
  await act(async () => {
    await (checks[before].value as Promise<unknown>).catch(() => {});
  });
}

type Answer = { status?: number; body?: unknown };

// serve answers by "METHOD path"; anything else is not_found.
function serve(routes: Record<string, Answer | (() => Answer)>) {
  const calls: string[] = [];
  const fetchMock = vi.fn(
    async (input: RequestInfo | URL, init?: RequestInit) => {
      const key = `${init?.method ?? "GET"} ${String(input)}`;
      calls.push(key);
      const route = routes[key];
      const a = typeof route === "function" ? route() : route;
      if (!a) {
        return new Response(JSON.stringify({ code: "not_found" }), {
          status: 404,
        });
      }
      const status = a.status ?? 200;
      return new Response(
        status === 204 ? null : JSON.stringify(a.body ?? {}),
        { status },
      );
    },
  );
  vi.stubGlobal("fetch", fetchMock);
  return calls;
}

const signedIn = {
  body: { signedIn: true, mode: "oidc", name: "Owner Name" },
};
const lists = {
  "GET /api/sessions": { body: { items: [] } },
  "GET /api/projects": { body: { items: [] } },
};

function renderApp() {
  render(
    <AuthGate>
      <App EventSource={FakeEventSource} />
    </AuthGate>,
  );
}

async function expectSignIn() {
  const link = await screen.findByRole("link", { name: en.shell.signIn });
  expect(link).toHaveAttribute("href", "/api/auth/login");
  expect(
    screen.getByRole("heading", { level: 1, name: en.common.appName }),
  ).toBeInTheDocument();
  expect(screen.getByText(en.shell.signInHint)).toBeInTheDocument();
  // The app is not rendered behind it.
  expect(screen.queryByRole("navigation")).toBeNull();
}

describe("AuthGate", () => {
  beforeEach(() => {
    FakeEventSource.reset();
    vi.mocked(getAuthSession).mockClear();
    vi.mocked(logout).mockClear();
  });

  afterEach(() => {
    vi.unstubAllGlobals();
  });

  it("shows the sign-in screen when signed out", async () => {
    const calls = serve({
      "GET /api/auth/session": { body: { signedIn: false, mode: "oidc" } },
    });
    renderApp();
    await expectSignIn();
    expect(screen.queryByRole("alert")).toBeNull();
    // Nothing behind the gate asked for data.
    expect(calls).toEqual(["GET /api/auth/session"]);
  });

  it("shows the sign-in screen with the error when the check fails", async () => {
    serve({
      "GET /api/auth/session": { status: 500, body: { code: "internal" } },
    });
    renderApp();
    await expectSignIn();
    expect(screen.getByRole("alert")).toHaveTextContent(en.errors.internal);
  });

  it("swaps to sign-in when an API call answers unauthenticated", async () => {
    let expired = false;
    serve({
      "GET /api/auth/session": signedIn,
      "GET /api/sessions": () =>
        expired
          ? { status: 401, body: { code: "unauthenticated" } }
          : { body: { items: [] } },
      "GET /api/projects": { body: { items: [] } },
    });
    renderApp();
    expect(await screen.findByText(en.shell.empty)).toBeInTheDocument();
    const account = screen.getByRole("button", {
      name: "Account: Owner Name",
    });
    expect(account).toHaveTextContent("Owner Name");
    expect(account).toHaveTextContent(en.shell.plan);
    expect(account.querySelector(".avatar")).toHaveTextContent(/^ON$/);

    // The session runs out; the next reload of the lists answers 401.
    expired = true;
    act(() => FakeEventSource.forUrl("/api/events")[0].open());
    await expectSignIn();
  });

  it("swaps to sign-in when a stream ends and the session is gone", async () => {
    let session: Answer = signedIn;
    serve({ "GET /api/auth/session": () => session, ...lists });
    renderApp();
    expect(await screen.findByText(en.shell.empty)).toBeInTheDocument();

    // Gave up while the session still holds, or the check failing: stays.
    await giveUp();
    expect(screen.getByText(en.shell.empty)).toBeInTheDocument();
    session = { status: 500, body: { code: "internal" } };
    await giveUp();
    expect(screen.getByText(en.shell.empty)).toBeInTheDocument();

    // The session expired: the stream's 401 is only "closed", the check says.
    session = { body: { signedIn: false, mode: "oidc" } };
    await giveUp();
    await expectSignIn();
  });

  it("says once that the last sign-in was refused", async () => {
    window.history.pushState(null, "", "/?signin=failed");
    serve({
      "GET /api/auth/session": { body: { signedIn: false, mode: "oidc" } },
    });
    renderApp();
    await expectSignIn();
    expect(screen.getByRole("alert")).toHaveTextContent(en.shell.signInFailed);
    expect(window.location.search).toBe("");
  });

  it("signs out from the user menu", async () => {
    const calls = serve({
      "GET /api/auth/session": signedIn,
      "POST /api/auth/logout": { status: 204 },
      ...lists,
    });
    renderApp();
    const account = await screen.findByRole("button", {
      name: "Account: Owner Name",
    });
    expect(account).toHaveAttribute("aria-expanded", "false");
    expect(screen.queryByRole("menu")).toBeNull();

    // Escape and a click elsewhere close the menu; opening it focuses the
    // first item, Up and Down move.
    fireEvent.click(account);
    expect(screen.getByRole("menu")).toBeInTheDocument();
    const projectsItem = screen.getByRole("menuitem", {
      name: en.shell.projects,
    });
    const settingsItem = screen.getByRole("menuitem", {
      name: en.shell.settings,
    });
    const usageItem = screen.getByRole("menuitem", { name: en.shell.usage });
    const systemItem = screen.getByRole("menuitem", { name: en.shell.system });
    const logItem = screen.getByRole("menuitem", { name: en.shell.log });
    const signOutItem = screen.getByRole("menuitem", {
      name: en.shell.signOut,
    });
    const menu = screen.getByRole("menu");
    const separators = within(menu).getAllByRole("separator");
    expect(separators).toHaveLength(1);
    expect(signOutItem.previousElementSibling).toBe(separators[0]);
    expect(projectsItem).toHaveFocus();
    fireEvent.keyDown(projectsItem, { key: "ArrowDown" });
    expect(settingsItem).toHaveFocus();
    fireEvent.keyDown(settingsItem, { key: "ArrowDown" });
    expect(usageItem).toHaveFocus();
    fireEvent.keyDown(usageItem, { key: "ArrowDown" });
    expect(systemItem).toHaveFocus();
    fireEvent.keyDown(systemItem, { key: "ArrowDown" });
    expect(logItem).toHaveFocus();
    fireEvent.keyDown(logItem, { key: "ArrowDown" });
    expect(signOutItem).toHaveFocus();
    fireEvent.keyDown(signOutItem, { key: "ArrowUp" });
    expect(logItem).toHaveFocus();
    fireEvent.keyDown(logItem, { key: "ArrowUp" });
    expect(systemItem).toHaveFocus();
    fireEvent.keyDown(systemItem, { key: "ArrowUp" });
    expect(usageItem).toHaveFocus();
    fireEvent.keyDown(usageItem, { key: "ArrowUp" });
    expect(settingsItem).toHaveFocus();
    fireEvent.keyDown(settingsItem, { key: "Enter" });
    expect(screen.getByRole("menu")).toBeInTheDocument();
    fireEvent.keyDown(settingsItem, { key: "Escape" });
    expect(screen.queryByRole("menu")).toBeNull();
    expect(account).toHaveFocus();
    fireEvent.click(account);
    fireEvent.mouseDown(
      screen.getByRole("menuitem", { name: en.shell.signOut }),
    );
    expect(screen.getByRole("menu")).toBeInTheDocument();
    fireEvent.mouseDown(document.body);
    expect(screen.queryByRole("menu")).toBeNull();

    fireEvent.click(account);
    expect(account).toHaveAttribute("aria-expanded", "true");
    fireEvent.click(screen.getByRole("menuitem", { name: en.shell.signOut }));
    await expectSignIn();
    expect(calls).toContain("POST /api/auth/logout");
  });

  it("lets a session without a name in", async () => {
    serve({
      "GET /api/auth/session": { body: { signedIn: true, mode: "dev" } },
      ...lists,
    });
    renderApp();
    expect(await screen.findByText(en.shell.empty)).toBeInTheDocument();
    expect(
      screen.getByRole("button", { name: "Account:" }),
    ).toBeInTheDocument();
  });

  it("stays signed in when signing out fails", async () => {
    serve({
      "GET /api/auth/session": signedIn,
      "POST /api/auth/logout": { status: 500, body: { code: "internal" } },
      ...lists,
    });
    renderApp();
    fireEvent.click(
      await screen.findByRole("button", { name: "Account: Owner Name" }),
    );
    fireEvent.click(screen.getByRole("menuitem", { name: en.shell.signOut }));
    await signOutHandled();
    expect(screen.getByText(en.shell.empty)).toBeInTheDocument();
    expect(screen.queryByRole("link", { name: en.shell.signIn })).toBeNull();
  });

  it.each([
    ["Jan (admin)", "J"],
    ["Jan - Ops", "JO"],
    ["Jan Saner", "JS"],
  ])("shows %s as %s in the avatar", (name, letters) => {
    const { container } = render(
      <AccountContext.Provider value={{ name, signOut: vi.fn() }}>
        <UserMenu />
      </AccountContext.Provider>,
    );
    expect(container.querySelector(".avatar")).toHaveTextContent(
      new RegExp(`^${letters}$`),
    );
  });

  describe("with push on", () => {
    // SignOutButton signs out the way the user menu does.
    function SignOutButton() {
      return (
        <AccountContext.Consumer>
          {(a) => (
            <button type="button" onClick={a?.signOut}>
              out
            </button>
          )}
        </AccountContext.Consumer>
      );
    }

    async function renderGate() {
      await act(async () => {
        render(
          <AuthGate>
            <SignOutButton />
          </AuthGate>,
        );
      });
      // Signed in once the check's body is read, which act does not wait for.
      await screen.findByRole("button", { name: "out" });
    }

    afterEach(() => {
      delete (navigator as { serviceWorker?: unknown }).serviceWorker;
      vi.useRealTimers();
    });

    it("drops this browser's subscription locally once signed out", async () => {
      const push = installPush({ subscribed: "AQID" });
      const calls = serve({
        "GET /api/auth/session": signedIn,
        "POST /api/auth/logout": { status: 204 },
      });
      await renderGate();
      await act(async () => {
        fireEvent.click(screen.getByRole("button", { name: "out" }));
      });
      await expectSignIn();
      // No server call for it: the server, signed out, would refuse it.
      expect(calls).toEqual(["GET /api/auth/session", "POST /api/auth/logout"]);
      expect(push.log).toEqual(["unsubscribe https://push.example/ep-1"]);
    });

    it("leaves push alone when signing out fails", async () => {
      const push = installPush({ subscribed: "AQID" });
      serve({
        "GET /api/auth/session": signedIn,
        "POST /api/auth/logout": { status: 500, body: { code: "internal" } },
      });
      await renderGate();
      await act(async () => {
        fireEvent.click(screen.getByRole("button", { name: "out" }));
      });
      await signOutHandled();
      expect(screen.getByRole("button", { name: "out" })).toBeInTheDocument();
      expect(push.log).toEqual([]);
      expect(push.subscription).not.toBeNull();
    });

    it("shows the sign-in screen at once even when the browser does not answer", async () => {
      const push = installPush({ subscribed: "AQID", hang: true });
      serve({
        "GET /api/auth/session": signedIn,
        "POST /api/auth/logout": { status: 204 },
      });
      await renderGate();
      await act(async () => {
        fireEvent.click(screen.getByRole("button", { name: "out" }));
      });
      await expectSignIn();
      expect(push.subscription).not.toBeNull();
    });

    it("keeps the subscription when the sign-in ran out", async () => {
      const push = installPush({ subscribed: "AQID" });
      serve({
        "GET /api/auth/session": signedIn,
        "GET /api/profile": { status: 401, body: { code: "unauthenticated" } },
      });
      await renderGate();
      await act(async () => {
        await getProfile().catch(() => undefined);
      });
      await expectSignIn();
      expect(push.log).toEqual([]);
      expect(push.subscription).not.toBeNull();
    });

    it("keeps the subscription when a stream ends signed out", async () => {
      const push = installPush({ subscribed: "AQID" });
      let session: Answer = signedIn;
      serve({ "GET /api/auth/session": () => session, ...lists });
      renderApp();
      expect(await screen.findByText(en.shell.empty)).toBeInTheDocument();
      session = { body: { signedIn: false, mode: "oidc" } };
      await giveUp();
      await expectSignIn();
      expect(push.log).toEqual([]);
    });
  });

  it("puts the background image behind the sign-in page as decoration", () => {
    render(<SignIn />);
    const image = screen.getByTestId("sign-in-image");
    expect(image.style.backgroundImage).toMatch(/sign-in.*\.webp/);
    // Nothing for a screen reader: hidden, and no img to name.
    expect(image).toHaveAttribute("aria-hidden", "true");
    expect(screen.queryByRole("img")).toBeNull();
    // The page colour stays underneath when the image does not load.
    expect(screen.getByRole("main")).toHaveClass("bg-bg");
    expect(screen.getByRole("link", { name: en.shell.signIn })).toBeVisible();
  });

  describe("returning to the address after sign-in", () => {
    const key = "flow.returnTo";
    const signedOut = { body: { signedIn: false, mode: "oidc" } };

    async function renderInside(): Promise<RenderResult> {
      let result!: RenderResult;
      await act(async () => {
        result = render(
          <AuthGate>
            <p>inside</p>
          </AuthGate>,
        );
      });
      return result;
    }

    // The check's answer is read from a body stream act does not wait for:
    // wait for the children. The address is restored before they show.
    async function renderSignedIn() {
      await renderInside();
      expect(await screen.findByText("inside")).toBeInTheDocument();
    }

    // The address is remembered by an effect after the sign-in screen's
    // render: the screen can be up before it ran.
    async function expectRemembered(path: string) {
      await waitFor(() =>
        expect(window.sessionStorage.getItem(key)).toBe(path),
      );
    }

    function address() {
      return window.location.pathname + window.location.search;
    }

    beforeEach(() => {
      window.sessionStorage.clear();
    });

    afterEach(() => {
      window.sessionStorage.clear();
      window.history.replaceState(null, "", "/");
    });

    it("opens the address a signed-out visit asked for", async () => {
      window.history.pushState(null, "", "/session/x");
      serve({ "GET /api/auth/session": signedOut });
      const { unmount } = render(
        <AuthGate>
          <p>inside</p>
        </AuthGate>,
      );
      await expectSignIn();
      await expectRemembered("/session/x");
      unmount();

      // The sign-in round trip ends on "/".
      window.history.replaceState(null, "", "/");
      serve({ "GET /api/auth/session": signedIn });
      await renderSignedIn();
      expect(address()).toBe("/session/x");
      expect(window.sessionStorage.getItem(key)).toBeNull();
    });

    it("remembers an older session link as its path", async () => {
      window.history.pushState(null, "", "/?session=x");
      serve({ "GET /api/auth/session": signedOut });
      await renderInside();
      await expectSignIn();
      await expectRemembered("/session/x");
    });

    it("leaves an address other than / as it is", async () => {
      window.history.pushState(null, "", "/settings");
      window.sessionStorage.setItem(key, "/session/x");
      serve({ "GET /api/auth/session": signedIn });
      await renderSignedIn();
      expect(address()).toBe("/settings");
      expect(window.sessionStorage.getItem(key)).toBeNull();
    });

    it.each(["//evil.example", "https://evil.example/", "/nope"])(
      "never opens %s",
      async (value) => {
        window.sessionStorage.setItem(key, value);
        serve({ "GET /api/auth/session": signedIn });
        await renderSignedIn();
        expect(window.location.href).toBe(`${window.location.origin}/`);
        expect(window.sessionStorage.getItem(key)).toBeNull();
      },
    );

    it("keeps the address through a refused sign-in", async () => {
      window.sessionStorage.setItem(key, "/session/x");
      window.history.pushState(null, "", "/?signin=failed");
      serve({ "GET /api/auth/session": signedOut });
      const { unmount } = await renderInside();
      await expectSignIn();
      // React runs a commit's pending effects before the next one: after
      // the unmount, the sign-in screen's effect has had its say.
      unmount();
      expect(window.sessionStorage.getItem(key)).toBe("/session/x");
    });

    it("remembers the address when the session runs out", async () => {
      window.history.pushState(null, "", "/session/x");
      serve({
        "GET /api/auth/session": signedIn,
        "GET /api/profile": { status: 401, body: { code: "unauthenticated" } },
      });
      await renderSignedIn();
      expect(window.sessionStorage.getItem(key)).toBeNull();
      await act(async () => {
        await getProfile().catch(() => undefined);
      });
      await expectSignIn();
      await expectRemembered("/session/x");
    });
  });

  it("renders nothing until the session check answers", async () => {
    let answer: (r: Response) => void = () => {};
    vi.stubGlobal(
      "fetch",
      vi.fn(() => new Promise<Response>((resolve) => (answer = resolve))),
    );
    const { container, unmount } = render(
      <AuthGate>
        <p>inside</p>
      </AuthGate>,
    );
    expect(container).toBeEmptyDOMElement();
    // An answer after unmount changes nothing (and does not warn).
    unmount();
    await act(async () => {
      answer(new Response(JSON.stringify(signedIn.body)));
    });
    expect(container).toBeEmptyDOMElement();
  });
});
