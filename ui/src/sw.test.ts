import { describe, expect, it, vi } from "vitest";
import source from "../public/sw.js?raw";

const ORIGIN = "https://flow.example";

type Handler = (event: unknown) => void;

interface FakeClient {
  url: string;
  focused: boolean;
  visibilityState: string;
  focus: ReturnType<typeof vi.fn>;
  postMessage: ReturnType<typeof vi.fn>;
}

interface FakePort {
  onmessage: ((e: { data: unknown }) => void) | null;
  closed: boolean;
  postMessage: (data: unknown) => void;
  close: () => void;
}

// FakeChannel delivers at once: port2's message reaches port1 while open.
class FakeChannel {
  port1: FakePort;
  port2: FakePort;
  constructor() {
    const port1: FakePort = {
      onmessage: null,
      closed: false,
      postMessage: () => {},
      close: () => {
        port1.closed = true;
      },
    };
    this.port1 = port1;
    this.port2 = {
      onmessage: null,
      closed: false,
      postMessage: (data) => {
        if (!port1.closed) port1.onmessage?.({ data });
      },
      close: () => {},
    };
  }
}

// client is a window; ack: what the page answers on the port (the
// navigated answer by default, null for none).
function client(
  url: string,
  opts: { focused?: boolean; visible?: boolean; ack?: unknown } = {},
): FakeClient {
  const c: FakeClient = {
    url,
    focused: opts.focused ?? false,
    visibilityState: opts.visible ? "visible" : "hidden",
    focus: vi.fn(),
    postMessage: vi.fn(),
  };
  c.focus.mockResolvedValue(c);
  const ack = "ack" in opts ? opts.ack : { type: "flow:navigated" };
  c.postMessage.mockImplementation((_msg: unknown, ports: FakePort[]) => {
    if (ack !== null) ports[0].postMessage(ack);
  });
  return c;
}

// posted is what a window got: the message and the port to answer on.
const posted = (url: string) => [
  { type: "flow:navigate", url },
  [expect.objectContaining({ postMessage: expect.any(Function) })],
];

function load(windows: FakeClient[] = []) {
  const listeners = new Map<string, Handler>();
  const self = {
    addEventListener: (type: string, fn: Handler) => listeners.set(type, fn),
    skipWaiting: vi.fn(),
    location: { origin: ORIGIN },
    registration: { showNotification: vi.fn().mockResolvedValue(undefined) },
    clients: {
      claim: vi.fn().mockResolvedValue(undefined),
      matchAll: vi.fn().mockResolvedValue(windows),
      openWindow: vi.fn().mockResolvedValue(null),
    },
  };
  new Function("self", "MessageChannel", source)(self, FakeChannel);

  // Runs a handler and returns what it passed to waitUntil.
  function fire(type: string, fields: object = {}): Promise<unknown>[] {
    const waited: Promise<unknown>[] = [];
    listeners.get(type)!({
      ...fields,
      waitUntil: (p: Promise<unknown>) => waited.push(p),
    });
    return waited;
  }
  return { self, fire, listeners };
}

function pushData(json: () => unknown, text = "") {
  return { data: { json, text: () => text } };
}

async function push(fields: object) {
  const { self, fire } = load();
  const waited = fire("push", fields);
  expect(waited).toHaveLength(1);
  expect(waited[0]).toBeInstanceOf(Promise);
  await waited[0];
  return self.registration.showNotification.mock.calls[0];
}

async function click(url: unknown, windows: FakeClient[] = []) {
  const { self, fire } = load(windows);
  const close = vi.fn();
  const waited = fire("notificationclick", {
    notification: { close, data: { url } },
  });
  expect(close).toHaveBeenCalled();
  expect(waited).toHaveLength(1);
  expect(waited[0]).toBeInstanceOf(Promise);
  await waited[0];
  return self;
}

describe("service worker lifecycle", () => {
  it("skips waiting on install", () => {
    const { self, fire } = load();
    expect(fire("install")).toHaveLength(0);
    expect(self.skipWaiting).toHaveBeenCalled();
  });

  it("claims clients on activate", async () => {
    const { self, fire } = load();
    const waited = fire("activate");
    expect(waited).toHaveLength(1);
    await waited[0];
    expect(self.clients.claim).toHaveBeenCalled();
  });

  it("has no fetch handler", () => {
    const { listeners } = load();
    expect([...listeners.keys()].sort()).toEqual([
      "activate",
      "install",
      "notificationclick",
      "push",
    ]);
  });
});

describe("push", () => {
  it("shows the JSON payload", async () => {
    const [title, options] = await push(
      pushData(() => ({ title: "Done", body: "Session ended", url: "/s/1" })),
    );
    expect(title).toBe("Done");
    expect(options).toEqual({
      body: "Session ended",
      icon: "/icon-192.png",
      badge: "/icon-192.png",
      tag: undefined,
      renotify: false,
      data: { url: "/s/1" },
    });
  });

  it("uses the text as body when the payload is not JSON", async () => {
    const [title, options] = await push(
      pushData(() => {
        throw new SyntaxError("bad");
      }, "plain words"),
    );
    expect(title).toBe("Flow");
    expect(options.body).toBe("plain words");
    expect(options.data).toEqual({ url: "/" });
  });

  it("still shows a notification without data", async () => {
    const [title, options] = await push({ data: null });
    expect(title).toBe("Flow");
    expect(options.body).toBe("");
    expect(options.tag).toBeUndefined();
    expect(options.data).toEqual({ url: "/" });
  });

  it("treats a JSON null like no data", async () => {
    const [title] = await push(pushData(() => null));
    expect(title).toBe("Flow");
  });

  it("renotifies when a tag is set", async () => {
    const [, options] = await push(pushData(() => ({ tag: "s1" })));
    expect(options.tag).toBe("s1");
    expect(options.renotify).toBe(true);
  });

  it("reduces a foreign URL to /", async () => {
    const [, options] = await push(
      pushData(() => ({ url: "https://evil.example/x" })),
    );
    expect(options.data).toEqual({ url: "/" });
  });
});

describe("notificationclick", () => {
  it.each([
    ["https://evil.example/x"],
    ["//evil.example"],
    ["/\\evil"],
    [42],
    [undefined],
  ])("opens / for %j", async (url) => {
    const self = await click(url);
    expect(self.clients.openWindow).toHaveBeenCalledWith(`${ORIGIN}/`);
  });

  it("handles a notification without data", async () => {
    const { self, fire } = load();
    const waited = fire("notificationclick", {
      notification: { close: vi.fn(), data: null },
    });
    await waited[0];
    expect(self.clients.openWindow).toHaveBeenCalledWith(`${ORIGIN}/`);
  });

  it("opens an absolute same-origin URL when no window exists", async () => {
    const self = await click("/s/1?x=1#t");
    expect(self.clients.matchAll).toHaveBeenCalledWith({
      type: "window",
      includeUncontrolled: true,
    });
    expect(self.clients.openWindow).toHaveBeenCalledWith(`${ORIGIN}/s/1?x=1#t`);
  });

  it("prefers the focused window", async () => {
    const hidden = client(`${ORIGIN}/a`);
    const visible = client(`${ORIGIN}/b`, { visible: true });
    const focused = client(`${ORIGIN}/c`, { focused: true, visible: true });
    const self = await click("/s/1", [hidden, visible, focused]);
    expect(focused.focus).toHaveBeenCalled();
    expect(focused.postMessage).toHaveBeenCalledWith(...posted("/s/1"));
    expect(visible.focus).not.toHaveBeenCalled();
    expect(hidden.focus).not.toHaveBeenCalled();
    expect(self.clients.openWindow).not.toHaveBeenCalled();
  });

  it("prefers a visible window over a hidden one", async () => {
    const hidden = client(`${ORIGIN}/a`);
    const visible = client(`${ORIGIN}/b`, { visible: true });
    await click("/s/2", [hidden, visible]);
    expect(visible.postMessage).toHaveBeenCalledWith(...posted("/s/2"));
    expect(hidden.focus).not.toHaveBeenCalled();
  });

  it("falls back to the only hidden window", async () => {
    const hidden = client(`${ORIGIN}/a`);
    const self = await click("/logs", [hidden]);
    expect(hidden.focus).toHaveBeenCalled();
    expect(hidden.postMessage).toHaveBeenCalledWith(...posted("/logs"));
    expect(self.clients.openWindow).not.toHaveBeenCalled();
  });

  describe("a window that does not take the target", () => {
    beforeEach(() => vi.useFakeTimers());
    afterEach(() => vi.useRealTimers());

    // clickLater fires the click and leaves the waiting to the test.
    function clickLater(url: string, windows: FakeClient[]) {
      const { self, fire } = load(windows);
      const [waited] = fire("notificationclick", {
        notification: { close: vi.fn(), data: { url } },
      });
      let settled = false;
      void waited.then(() => {
        settled = true;
      });
      return { self, settled: () => settled };
    }

    it("is left alone when it answers in time", async () => {
      const w = client(`${ORIGIN}/a`, { visible: true });
      const { self, settled } = clickLater("/s/1", [w]);
      await vi.advanceTimersByTimeAsync(0);
      expect(settled()).toBe(true);
      await vi.advanceTimersByTimeAsync(5000);
      expect(self.clients.openWindow).not.toHaveBeenCalled();
    });

    it("gives way to a new window after 1 s without an answer", async () => {
      const w = client(`${ORIGIN}/a`, { visible: true, ack: null });
      const { self, settled } = clickLater("/s/1", [w]);
      await vi.advanceTimersByTimeAsync(999);
      expect(w.postMessage).toHaveBeenCalledWith(...posted("/s/1"));
      expect(self.clients.openWindow).not.toHaveBeenCalled();
      expect(settled()).toBe(false);
      await vi.advanceTimersByTimeAsync(1);
      expect(self.clients.openWindow).toHaveBeenCalledWith(`${ORIGIN}/s/1`);
      expect(settled()).toBe(true);
    });

    it("does not count another answer as taken", async () => {
      const w = client(`${ORIGIN}/a`, { visible: true, ack: { type: "x" } });
      const { self } = clickLater("/s/1", [w]);
      await vi.advanceTimersByTimeAsync(1000);
      expect(self.clients.openWindow).toHaveBeenCalledWith(`${ORIGIN}/s/1`);
    });

    it("gives way to a new window when it cannot be focused", async () => {
      const w = client(`${ORIGIN}/a`, { visible: true });
      w.focus.mockRejectedValue(new Error("not allowed"));
      const { self } = clickLater("/s/1", [w]);
      await vi.advanceTimersByTimeAsync(0);
      expect(w.postMessage).not.toHaveBeenCalled();
      expect(self.clients.openWindow).toHaveBeenCalledWith(`${ORIGIN}/s/1`);
    });
  });

  it("ignores a window of another origin", async () => {
    const foreign = client("https://other.example/", {
      focused: true,
      visible: true,
    });
    const self = await click("/s/3", [foreign]);
    expect(foreign.focus).not.toHaveBeenCalled();
    expect(foreign.postMessage).not.toHaveBeenCalled();
    expect(self.clients.openWindow).toHaveBeenCalledWith(`${ORIGIN}/s/3`);
  });
});
