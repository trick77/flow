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
  return { self, fire };
}

async function push(json: () => unknown) {
  const { self, fire } = load();
  await fire("push", { data: { json, text: () => "" } })[0];
  return self.registration.showNotification.mock.calls[0];
}

async function click(url: unknown, windows: FakeClient[] = []) {
  const { self, fire } = load(windows);
  await fire("notificationclick", {
    notification: { close: vi.fn(), data: { url } },
  })[0];
  return self;
}

describe("push", () => {
  it("shows the JSON payload", async () => {
    const [title, options] = await push(() => ({
      title: "Done",
      body: "Session ended",
      url: "/s/1",
    }));
    expect(title).toBe("Done");
    expect(options).toMatchObject({
      body: "Session ended",
      data: { url: "/s/1" },
    });
  });

  it("reduces a foreign URL to /", async () => {
    const [, options] = await push(() => ({ url: "https://evil.example/x" }));
    expect(options.data).toEqual({ url: "/" });
  });
});

describe("notificationclick", () => {
  it.each([["https://evil.example/x"], ["//evil.example"], ["/\\evil"], [42]])(
    "opens / for %j",
    async (url) => {
      const self = await click(url);
      expect(self.clients.openWindow).toHaveBeenCalledWith(`${ORIGIN}/`);
    },
  );

  it("opens a same-origin URL when no window exists", async () => {
    const self = await click("/s/1?x=1#t");
    expect(self.clients.openWindow).toHaveBeenCalledWith(`${ORIGIN}/s/1?x=1#t`);
  });

  it("prefers the focused window", async () => {
    const hidden = client(`${ORIGIN}/a`);
    const focused = client(`${ORIGIN}/c`, { focused: true, visible: true });
    const self = await click("/s/1", [hidden, focused]);
    expect(focused.focus).toHaveBeenCalled();
    expect(focused.postMessage).toHaveBeenCalledWith(...posted("/s/1"));
    expect(hidden.focus).not.toHaveBeenCalled();
    expect(self.clients.openWindow).not.toHaveBeenCalled();
  });

  it("gives way to a new window after 1 s without an answer", async () => {
    vi.useFakeTimers();
    onTestFinished(() => {
      vi.useRealTimers();
    });
    const w = client(`${ORIGIN}/a`, { visible: true, ack: null });
    const { self, fire } = load([w]);
    fire("notificationclick", {
      notification: { close: vi.fn(), data: { url: "/s/1" } },
    });
    await vi.advanceTimersByTimeAsync(999);
    expect(self.clients.openWindow).not.toHaveBeenCalled();
    await vi.advanceTimersByTimeAsync(1);
    expect(self.clients.openWindow).toHaveBeenCalledWith(`${ORIGIN}/s/1`);
  });

  it("ignores a window of another origin", async () => {
    const foreign = client("https://other.example/", {
      focused: true,
      visible: true,
    });
    const self = await click("/s/3", [foreign]);
    expect(foreign.postMessage).not.toHaveBeenCalled();
    expect(self.clients.openWindow).toHaveBeenCalledWith(`${ORIGIN}/s/3`);
  });
});
