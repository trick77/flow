import { FakeWebSocket } from "./fakeSocket";
import { CLOSE_GONE, CLOSE_NO_SANDBOX, TerminalSession } from "./socket";

function reply(status: number, body?: unknown): Response {
  return new Response(body === undefined ? null : JSON.stringify(body), {
    status,
  });
}

const terminal = {
  id: "s-1-1",
  projectId: "p1",
  sessionId: "s1",
  cwd: "/home/flow/work/.sessions/x",
};

describe("TerminalSession", () => {
  const fetchMock = vi.fn<typeof fetch>();
  let written: string;
  let resets: number;

  beforeEach(() => {
    fetchMock.mockReset();
    vi.stubGlobal("fetch", fetchMock);
    FakeWebSocket.reset();
    written = "";
    resets = 0;
  });

  afterEach(() => {
    vi.unstubAllGlobals();
    vi.useRealTimers();
  });

  function make() {
    const dec = new TextDecoder();
    return new TerminalSession({
      projectId: "p1",
      sessionId: "s1",
      size: () => ({ cols: 100, rows: 30 }),
      write: (b) => (written += dec.decode(b)),
      reset: () => {
        resets++;
        written = "";
      },
      onStatus: () => {},
      WebSocket: FakeWebSocket,
      location: { protocol: "https:", host: "flow.example" },
      backoffMs: 100,
      maxBackoffMs: 250,
    });
  }

  it("creates, attaches with the size and relays both ways", async () => {
    fetchMock.mockResolvedValueOnce(reply(201, terminal));
    const ts = make();
    await ts.open();
    const [, init] = fetchMock.mock.calls[0];
    expect(JSON.parse(init?.body as string)).toEqual({
      projectId: "p1",
      sessionId: "s1",
      cols: 100,
      rows: 30,
    });
    const ws = FakeWebSocket.last();
    expect(ws.url).toBe(
      "wss://flow.example/api/terminals/s-1-1/ws?cols=100&rows=30",
    );
    ws.open();
    expect(ts.current.kind).toBe("live");
    ws.bytes("scrollback");
    expect(written).toBe("scrollback");
    ts.send("ls\r");
    ts.resize(120, 40);
    expect(ws.sentBytes()).toBe("ls\r");
    expect(ws.sentText()).toEqual(['{"resize":{"cols":120,"rows":40}}']);
    ts.dispose();
    expect(ws.closedWith).toBe(1000);
  });

  it("attaches again after a drop and replays into a cleared emulator", async () => {
    vi.useFakeTimers();
    fetchMock.mockResolvedValueOnce(reply(201, terminal));
    const ts = make();
    await ts.open();
    const first = FakeWebSocket.last();
    first.open();
    first.bytes("hi");
    first.end(1012);
    expect(ts.current.kind).toBe("reconnecting");
    vi.advanceTimersByTime(100);
    const second = FakeWebSocket.last();
    second.open();
    second.bytes("hi");
    expect(written).toBe("hi");
    expect(resets).toBe(2);
    // No second POST: attaching again needs only the id.
    expect(fetchMock).toHaveBeenCalledTimes(1);
    ts.dispose();
  });

  it("ends on an exit message with its status", async () => {
    fetchMock.mockResolvedValueOnce(reply(201, terminal));
    const ts = make();
    await ts.open();
    const ws = FakeWebSocket.last();
    ws.open();
    ws.text('{"exit":{"code":3}}');
    ws.end(1000);
    expect(ts.current).toEqual({ kind: "exited", code: 3 });
  });

  it("tells a gone terminal and a stopped sandbox apart, without retrying", async () => {
    vi.useFakeTimers();
    fetchMock.mockImplementation(() => Promise.resolve(reply(201, terminal)));
    const ts = make();
    await ts.open();
    FakeWebSocket.last().end(CLOSE_GONE);
    expect(ts.current.kind).toBe("gone");
    await ts.open();
    FakeWebSocket.last().end(CLOSE_NO_SANDBOX);
    expect(ts.current.kind).toBe("stopped");
    vi.advanceTimersByTime(10_000);
    expect(FakeWebSocket.instances).toHaveLength(2);
    ts.dispose();
  });

  it("reports a refused create by its error code", async () => {
    fetchMock.mockResolvedValueOnce(reply(409, { code: "sandbox_busy" }));
    const ts = make();
    await ts.open();
    expect(ts.current).toEqual({ kind: "failed", code: "sandbox_busy" });
    expect(FakeWebSocket.instances).toHaveLength(0);
  });
});
