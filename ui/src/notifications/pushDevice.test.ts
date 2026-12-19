import { installPush, type FakePush } from "../test/fakePush";
import { json, routeFetch } from "../test/routeFetch";
import {
  disablePush,
  enablePush,
  keyBytes,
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
});

describe("pushSupport", () => {
  it("is supported with push, needs the Home Screen on an iPhone", () => {
    install();
    expect(pushSupport()).toBe("supported");
    push!.uninstall();
    push = undefined;
    vi.spyOn(navigator, "userAgent", "get").mockReturnValue(
      "Mozilla/5.0 (iPhone; CPU iPhone OS 18_0 like Mac OS X)",
    );
    expect(pushSupport()).toBe("needsInstall");
  });
});

describe("keyBytes", () => {
  it("decodes base64url without padding", () => {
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
  });

  it("throws the permission when it is denied", async () => {
    install({ answer: "denied" });
    const calls = routeFetch({});
    const denied = await enablePush(KEY).catch((e: unknown) => e);
    expect(denied).toBeInstanceOf(PushPermissionError);
    expect((denied as PushPermissionError).permission).toBe("denied");
    expect(calls).toEqual([]);
  });

  it("drops the subscription it made when the server refuses it", async () => {
    const p = install();
    routeFetch({
      "PUT /api/push/subscription": json(400, { code: "invalid_request" }),
    });
    await expect(enablePush(KEY)).rejects.toMatchObject({
      code: "invalid_request",
    });
    expect(p.subscription).toBeNull();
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
});

describe("syncPush", () => {
  it("makes the subscription anew for a changed key", async () => {
    const p = install({ permission: "granted", subscribed: KEY });
    const calls = routeFetch({ "PUT /api/push/subscription": json(204) });
    await syncPush(OTHER);
    expect(p.log).toEqual([
      "unsubscribe https://push.example/ep-1",
      "subscribe",
    ]);
    expect(calls[0].body).toMatchObject({
      endpoint: "https://push.example/ep-2",
      applicationServerKey: OTHER,
    });
  });

  it("makes up on the next load for a renewal whose subscribe failed", async () => {
    const p = install({ permission: "granted", subscribed: KEY });
    const calls = routeFetch({ "PUT /api/push/subscription": json(204) });
    const reg = await navigator.serviceWorker.getRegistration();
    vi.spyOn(reg!.pushManager, "subscribe").mockRejectedValueOnce(
      new Error("push service unreachable"),
    );
    await syncPush(OTHER);
    expect(p.subscription).toBeNull();
    expect(calls).toEqual([]);
    await syncPush(OTHER);
    expect([...p.subscribeKeys[0]]).toEqual([251, 255, 254]);
    expect(calls[0].body).toMatchObject({ applicationServerKey: OTHER });
    // Made up for: a subscription turned off later stays off.
    await p.subscription!.unsubscribe();
    await syncPush(OTHER);
    expect(p.subscription).toBeNull();
  });

  it("does not renew what was turned off meanwhile", async () => {
    const p = install({ permission: "granted", subscribed: KEY });
    routeFetch({});
    const reg = await navigator.serviceWorker.getRegistration();
    vi.spyOn(reg!.pushManager, "subscribe").mockRejectedValueOnce(
      new Error("push service unreachable"),
    );
    await syncPush(OTHER);
    await disablePush();
    await syncPush(OTHER);
    expect(p.subscription).toBeNull();
    expect(p.subscribeKeys).toEqual([]);
  });

  it("does nothing without permission", async () => {
    const calls = routeFetch({});
    const p = install({ permission: "default", subscribed: KEY });
    await syncPush(KEY);
    expect(p.log).toEqual([]);
    expect(calls).toEqual([]);
  });
});
