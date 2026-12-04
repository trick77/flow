import { installPush, type FakePush } from "../test/fakePush";
import { json, routeFetch } from "../test/routeFetch";
import {
  currentEndpoint,
  disablePush,
  dropPush,
  enablePush,
  keyBytes,
  leavePush,
  pushSupport,
  PushPermissionError,
  syncPush,
} from "./pushDevice";

// Two server keys, base64url: bytes 1 2 3 and 251 255 254 (with - and _).
const KEY = "AQID";
const OTHER = "-__-";

let push: FakePush | undefined;

function install(opts: Parameters<typeof installPush>[0] = {}) {
  push = installPush(opts);
  return push;
}

afterEach(() => {
  push?.uninstall();
  push = undefined;
  vi.unstubAllGlobals();
  vi.restoreAllMocks();
  vi.useRealTimers();
});

describe("pushSupport", () => {
  it("is supported with a service worker, PushManager and Notification", () => {
    install();
    expect(pushSupport()).toBe("supported");
  });

  it("needs the Home Screen on an iPhone in Safari", () => {
    vi.spyOn(navigator, "userAgent", "get").mockReturnValue(
      "Mozilla/5.0 (iPhone; CPU iPhone OS 18_0 like Mac OS X)",
    );
    expect(pushSupport()).toBe("needsInstall");
  });

  it("needs the Home Screen on an iPad that asks as a Mac", () => {
    vi.spyOn(navigator, "platform", "get").mockReturnValue("MacIntel");
    Object.defineProperty(navigator, "maxTouchPoints", {
      configurable: true,
      value: 5,
    });
    vi.stubGlobal("matchMedia", () => ({ matches: false }));
    expect(pushSupport()).toBe("needsInstall");
    delete (navigator as { maxTouchPoints?: number }).maxTouchPoints;
  });

  it("is unsupported on an installed iPhone app without push, and elsewhere", () => {
    vi.spyOn(navigator, "userAgent", "get").mockReturnValue(
      "Mozilla/5.0 (iPhone; CPU iPhone OS 15_0 like Mac OS X)",
    );
    vi.stubGlobal("matchMedia", () => ({ matches: true }));
    expect(pushSupport()).toBe("unsupported");
    vi.stubGlobal("matchMedia", () => ({ matches: false }));
    Object.defineProperty(navigator, "standalone", {
      configurable: true,
      value: true,
    });
    expect(pushSupport()).toBe("unsupported");
    delete (navigator as { standalone?: boolean }).standalone;
    vi.restoreAllMocks();
    expect(pushSupport()).toBe("unsupported");
  });
});

describe("keyBytes", () => {
  it("decodes base64url without padding", () => {
    expect([...keyBytes(KEY)]).toEqual([1, 2, 3]);
    expect([...keyBytes(OTHER)]).toEqual([251, 255, 254]);
    expect([...keyBytes("AQ")]).toEqual([1]);
  });
});

describe("enablePush", () => {
  it("asks first, subscribes with the key and stores exactly three fields", async () => {
    const p = install();
    const calls = routeFetch({ "PUT /api/push/subscription": json(204) });
    const endpoint = await enablePush(KEY);
    expect(p.log).toEqual([
      "requestPermission",
      "register /sw.js",
      "subscribe",
    ]);
    expect([...p.subscribeKeys[0]]).toEqual([1, 2, 3]);
    expect(endpoint).toBe("https://push.example/ep-1");
    expect(calls).toEqual([
      {
        method: "PUT",
        url: "/api/push/subscription",
        body: {
          endpoint: "https://push.example/ep-1",
          keys: { p256dh: "p256dh-1", auth: "auth-1" },
          applicationServerKey: KEY,
        },
      },
    ]);
    expect(Object.keys(calls[0].body as object)).toEqual([
      "endpoint",
      "keys",
      "applicationServerKey",
    ]);
  });

  it("throws the permission when it is denied or the prompt dismissed", async () => {
    install({ answer: "denied" });
    const calls = routeFetch({});
    const denied = await enablePush(KEY).catch((e: unknown) => e);
    expect(denied).toBeInstanceOf(PushPermissionError);
    expect((denied as PushPermissionError).permission).toBe("denied");
    push!.uninstall();
    const p = install({ answer: "default" });
    const dismissed = await enablePush(KEY).catch((e: unknown) => e);
    expect((dismissed as PushPermissionError).permission).toBe("default");
    expect(p.log).toEqual(["requestPermission"]);
    expect(calls).toEqual([]);
  });

  it("replaces a subscription made with another key, keeps one with this key", async () => {
    const p = install({ subscribed: OTHER });
    routeFetch({ "PUT /api/push/subscription": json(204) });
    expect(await enablePush(KEY)).toBe("https://push.example/ep-2");
    expect(p.log).toEqual([
      "requestPermission",
      "register /sw.js",
      "unsubscribe https://push.example/ep-1",
      "subscribe",
    ]);
    p.log.length = 0;
    expect(await enablePush(KEY)).toBe("https://push.example/ep-2");
    expect(p.log).toEqual(["requestPermission", "register /sw.js"]);
  });

  it("drops the subscription it made when the server refuses it", async () => {
    const p = install();
    routeFetch({
      "PUT /api/push/subscription": json(400, {
        code: "invalid_request",
        field: "applicationServerKey",
      }),
    });
    await expect(enablePush(KEY)).rejects.toMatchObject({
      code: "invalid_request",
      field: "applicationServerKey",
    });
    expect(p.log).toEqual([
      "requestPermission",
      "register /sw.js",
      "subscribe",
      "unsubscribe https://push.example/ep-1",
    ]);
    expect(p.subscription).toBeNull();
  });

  it("rethrows the server's refusal when dropping its subscription fails too", async () => {
    const p = install();
    routeFetch({ "PUT /api/push/subscription": json(500) });
    const manager = (await navigator.serviceWorker.ready).pushManager;
    const real = manager.subscribe.bind(manager);
    manager.subscribe = async (o) => {
      const sub = await real(o);
      sub.unsubscribe = () => Promise.reject(new Error("gone"));
      return sub;
    };
    await expect(enablePush(KEY)).rejects.toMatchObject({ code: "internal" });
    expect(p.log).toContain("subscribe");
  });

  it("keeps a subscription it found when the server refuses it", async () => {
    const p = install({ subscribed: KEY });
    routeFetch({ "PUT /api/push/subscription": json(500) });
    await expect(enablePush(KEY)).rejects.toMatchObject({ code: "internal" });
    expect(p.log).toEqual(["requestPermission", "register /sw.js"]);
    expect(p.subscription?.endpoint).toBe("https://push.example/ep-1");
  });

  it("makes a subscription anew when the browser does not say its key", async () => {
    const p = install({ subscribed: null });
    const calls = routeFetch({ "PUT /api/push/subscription": json(204) });
    expect(await enablePush(KEY)).toBe("https://push.example/ep-2");
    expect(p.log).toEqual([
      "requestPermission",
      "register /sw.js",
      "unsubscribe https://push.example/ep-1",
      "subscribe",
    ]);
    expect(calls[0].body).toMatchObject({
      endpoint: "https://push.example/ep-2",
      applicationServerKey: KEY,
    });
  });
});

describe("currentEndpoint", () => {
  it("reads the subscription without registering a worker", async () => {
    const p = install();
    expect(await currentEndpoint()).toBeNull();
    expect(p.log).toEqual([]);
    push!.uninstall();
    install({ subscribed: KEY });
    expect(await currentEndpoint()).toBe("https://push.example/ep-1");
  });

  it("is null in a browser without push", async () => {
    expect(await currentEndpoint()).toBeNull();
  });
});

describe("disablePush", () => {
  it("tells the server first, then unsubscribes", async () => {
    const p = install({ subscribed: KEY });
    const calls = routeFetch({
      "DELETE /api/push/subscription": () => {
        p.log.push("DELETE");
        return json(204);
      },
    });
    await disablePush();
    expect(p.log).toEqual(["DELETE", "unsubscribe https://push.example/ep-1"]);
    expect(calls[0].body).toEqual({ endpoint: "https://push.example/ep-1" });
  });

  it("unsubscribes when the server call fails, and does nothing without one", async () => {
    const p = install({ subscribed: KEY });
    routeFetch({ "DELETE /api/push/subscription": json(500) });
    await disablePush();
    expect(p.subscription).toBeNull();
    p.log.length = 0;
    await disablePush();
    expect(p.log).toEqual([]);
  });
});

describe("syncPush", () => {
  it("does nothing without permission or without a subscription", async () => {
    const calls = routeFetch({});
    let p = install({ permission: "default", subscribed: KEY });
    await syncPush(KEY);
    p.uninstall();
    p = install({ permission: "granted" });
    await syncPush(KEY);
    p.uninstall();
    p = install({ permission: "granted", registered: true });
    await syncPush(KEY);
    expect(p.log).toEqual([]);
    expect(calls).toEqual([]);
    p.uninstall();
    push = undefined;
    // No push at all.
    await syncPush(KEY);
    expect(calls).toEqual([]);
  });

  it("stores the subscription again, made anew for a changed key", async () => {
    const p = install({ permission: "granted", subscribed: KEY });
    const calls = routeFetch({ "PUT /api/push/subscription": json(204) });
    await syncPush(KEY);
    expect(p.log).toEqual([]);
    expect(calls[0].body).toMatchObject({
      endpoint: "https://push.example/ep-1",
    });
    await syncPush(OTHER);
    expect(p.log).toEqual([
      "unsubscribe https://push.example/ep-1",
      "subscribe",
    ]);
    expect(calls[1].body).toEqual({
      endpoint: "https://push.example/ep-2",
      keys: { p256dh: "p256dh-2", auth: "auth-2" },
      applicationServerKey: OTHER,
    });
  });

  it("leaves a subscription that does not say its key alone, no PUT", async () => {
    const p = install({ permission: "granted", subscribed: null });
    const calls = routeFetch({});
    await syncPush(KEY);
    expect(p.log).toEqual([]);
    expect(calls).toEqual([]);
    expect(p.subscription).not.toBeNull();
  });

  it("swallows failures", async () => {
    install({ permission: "granted", subscribed: KEY });
    routeFetch({ "PUT /api/push/subscription": json(500) });
    await expect(syncPush(KEY)).resolves.toBeUndefined();
  });
});

describe("dropPush", () => {
  it("unsubscribes without a server call", async () => {
    const p = install({ subscribed: KEY });
    const calls = routeFetch({});
    await dropPush();
    expect(p.log).toEqual(["unsubscribe https://push.example/ep-1"]);
    expect(calls).toEqual([]);
    p.log.length = 0;
    await dropPush();
    expect(p.log).toEqual([]);
  });

  it("never rejects", async () => {
    install({ subscribed: KEY });
    push!.subscription!.unsubscribe = () => Promise.reject(new Error("no"));
    await expect(dropPush()).resolves.toBeUndefined();
  });
});

describe("leavePush", () => {
  it("waits for the unsubscribe", async () => {
    const p = install({ subscribed: KEY });
    routeFetch({ "DELETE /api/push/subscription": json(204) });
    await leavePush();
    expect(p.subscription).toBeNull();
  });

  it("gives up after the limit when the browser hangs", async () => {
    vi.useFakeTimers();
    install({ subscribed: KEY, hang: true });
    let done = false;
    void leavePush(3000).then(() => {
      done = true;
    });
    await vi.advanceTimersByTimeAsync(2999);
    expect(done).toBe(false);
    await vi.advanceTimersByTimeAsync(1);
    expect(done).toBe(true);
  });

  it("never rejects", async () => {
    install({ subscribed: KEY });
    push!.subscription!.unsubscribe = () => Promise.reject(new Error("no"));
    routeFetch({ "DELETE /api/push/subscription": json(204) });
    await expect(leavePush()).resolves.toBeUndefined();
  });
});
