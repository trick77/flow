import {
  act,
  fireEvent,
  render,
  screen,
  waitFor,
} from "@testing-library/react";

import { App } from "../App";
import { getAuthSession, getProfile, logout } from "../api";
import { resources } from "../i18n/resources";
import { FakeEventSource } from "../test/fakeEventSource";
import { installPush } from "../test/fakePush";
import { AccountContext, AuthGate } from "./AuthGate";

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
const signedOut = { body: { signedIn: false, mode: "oidc" } };
const lists = {
  "GET /api/sessions": { body: { items: [] } },
  "GET /api/projects": { body: { items: [] } },
};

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

// renderGate renders the gate around the sign-out button; signed in once
// the check's body is read, which act does not wait for.
async function renderGate() {
  await act(async () => {
    render(
      <AuthGate>
        <SignOutButton />
      </AuthGate>,
    );
  });
  await screen.findByRole("button", { name: "out" });
}

async function signOut() {
  await act(async () => {
    fireEvent.click(screen.getByRole("button", { name: "out" }));
  });
}

async function expectSignIn() {
  const link = await screen.findByRole("link", { name: en.shell.signIn });
  expect(link).toHaveAttribute("href", "/api/auth/login");
  expect(screen.queryByRole("button", { name: "out" })).toBeNull();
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
    delete (navigator as { serviceWorker?: unknown }).serviceWorker;
  });

  it("shows the sign-in screen when signed out, asking for nothing else", async () => {
    const calls = serve({ "GET /api/auth/session": signedOut });
    render(
      <AuthGate>
        <App EventSource={FakeEventSource} />
      </AuthGate>,
    );
    await expectSignIn();
    expect(screen.queryByRole("alert")).toBeNull();
    expect(calls).toEqual(["GET /api/auth/session"]);
  });

  it("shows the sign-in screen with the error when the check fails", async () => {
    serve({
      "GET /api/auth/session": { status: 500, body: { code: "internal" } },
    });
    render(
      <AuthGate>
        <p>inside</p>
      </AuthGate>,
    );
    await expectSignIn();
    expect(screen.getByRole("alert")).toHaveTextContent(en.errors.internal);
    expect(screen.queryByText("inside")).toBeNull();
  });

  it("swaps to sign-in when an API call answers unauthenticated", async () => {
    serve({
      "GET /api/auth/session": signedIn,
      "GET /api/profile": { status: 401, body: { code: "unauthenticated" } },
    });
    await renderGate();
    await act(async () => {
      await getProfile().catch(() => undefined);
    });
    await expectSignIn();
  });

  it("swaps to sign-in when a stream ends and the session is gone", async () => {
    let session: Answer = signedIn;
    serve({ "GET /api/auth/session": () => session, ...lists });
    render(
      <AuthGate>
        <App EventSource={FakeEventSource} />
      </AuthGate>,
    );
    expect(await screen.findByText(en.shell.empty)).toBeInTheDocument();

    // The check failing: stays.
    session = { status: 500, body: { code: "internal" } };
    await giveUp();
    expect(screen.getByText(en.shell.empty)).toBeInTheDocument();

    // The session expired: the stream's 401 is only "closed", the check says.
    session = signedOut;
    await giveUp();
    await expectSignIn();
  });

  it("signs out and drops this browser's push subscription locally", async () => {
    const push = installPush({ subscribed: "AQID" });
    const calls = serve({
      "GET /api/auth/session": signedIn,
      "POST /api/auth/logout": { status: 204 },
    });
    await renderGate();
    await signOut();
    await expectSignIn();
    // No server call for it: the server, signed out, would refuse it.
    expect(calls).toEqual(["GET /api/auth/session", "POST /api/auth/logout"]);
    expect(push.log).toEqual(["unsubscribe https://push.example/ep-1"]);
  });

  it("stays signed in when signing out fails", async () => {
    serve({
      "GET /api/auth/session": signedIn,
      "POST /api/auth/logout": { status: 500, body: { code: "internal" } },
    });
    await renderGate();
    await signOut();
    await signOutHandled();
    expect(screen.getByRole("button", { name: "out" })).toBeInTheDocument();
    expect(screen.queryByRole("link", { name: en.shell.signIn })).toBeNull();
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

  describe("returning to the address after sign-in", () => {
    const key = "flow.returnTo";

    async function renderSignedIn() {
      await act(async () => {
        render(
          <AuthGate>
            <p>inside</p>
          </AuthGate>,
        );
      });
      expect(await screen.findByText("inside")).toBeInTheDocument();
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
      await waitFor(() =>
        expect(window.sessionStorage.getItem(key)).toBe("/session/x"),
      );
      unmount();

      // The sign-in round trip ends on "/".
      window.history.replaceState(null, "", "/");
      serve({ "GET /api/auth/session": signedIn });
      await renderSignedIn();
      expect(window.location.pathname).toBe("/session/x");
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
  });
});
