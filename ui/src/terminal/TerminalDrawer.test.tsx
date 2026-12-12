import {
  act,
  fireEvent,
  render,
  screen,
  waitFor,
} from "@testing-library/react";
import { useState } from "react";

import { resources } from "../i18n/resources";
import type { Emulator } from "./emulator";
import { FakeWebSocket } from "./fakeSocket";
import { TerminalDrawer, type TerminalTab } from "./TerminalDrawer";

const en = resources.en.terminal;

function reply(status: number, body?: unknown): Response {
  return new Response(body === undefined ? null : JSON.stringify(body), {
    status,
  });
}

const created = {
  id: "s-s1-1",
  projectId: "p1",
  sessionId: "s1",
  cwd: "/home/flow/work/.sessions/flaky",
};

// FakeEmulator stands in for xterm.js: it records writes and lets a test type.
class FakeEmulator implements Emulator {
  static all: FakeEmulator[] = [];
  text = "";
  size: { cols: number; rows: number } | null = { cols: 100, rows: 30 };
  disposed = false;
  private data: ((d: string) => void) | null = null;
  constructor(readonly el: HTMLElement) {
    FakeEmulator.all.push(this);
  }
  write(b: Uint8Array) {
    this.text += new TextDecoder().decode(b);
  }
  reset() {
    this.text = "";
  }
  fit() {
    return this.size;
  }
  focus() {}
  onData(fn: (d: string) => void) {
    this.data = fn;
  }
  type(d: string) {
    this.data?.(d);
  }
  dispose() {
    this.disposed = true;
  }
}

const tab: TerminalTab = { key: "s1-1", projectId: "p1", sessionId: "s1" };

function Harness() {
  const [open, setOpen] = useState(false);
  return (
    <>
      <button type="button" onClick={() => setOpen((o) => !o)}>
        toggle
      </button>
      <TerminalDrawer
        tab={tab}
        open={open}
        onClose={() => setOpen(false)}
        WebSocket={FakeWebSocket}
        createEmulator={(el) => new FakeEmulator(el)}
      />
    </>
  );
}

describe("TerminalDrawer", () => {
  const fetchMock = vi.fn<typeof fetch>();

  beforeEach(() => {
    fetchMock.mockReset();
    fetchMock.mockImplementation(() => Promise.resolve(reply(201, created)));
    vi.stubGlobal("fetch", fetchMock);
    FakeWebSocket.reset();
    FakeEmulator.all = [];
  });

  afterEach(() => {
    vi.unstubAllGlobals();
  });

  async function openDrawer() {
    fireEvent.click(screen.getByRole("button", { name: "toggle" }));
    await waitFor(() => expect(FakeWebSocket.instances).toHaveLength(1));
    const ws = FakeWebSocket.last();
    act(() => ws.open());
    return ws;
  }

  it("opens on demand, shows the directory and relays keystrokes", async () => {
    render(<Harness />);
    expect(fetchMock).not.toHaveBeenCalled();
    const ws = await openDrawer();
    expect(screen.getByRole("region", { name: en.title })).toBeVisible();
    expect(screen.getByText(created.cwd)).toBeInTheDocument();
    const emu = FakeEmulator.all[0];
    act(() => ws.bytes("$ "));
    expect(emu.text).toBe("$ ");
    emu.type("ls\r");
    expect(ws.sentBytes()).toBe("ls\r");
  });

  it("keeps its content while hidden", async () => {
    render(<Harness />);
    const ws = await openDrawer();
    const emu = FakeEmulator.all[0];
    act(() => ws.bytes("kept output"));
    const region = screen.getByRole("region", { name: en.title });
    fireEvent.click(screen.getByRole("button", { name: en.close }));
    expect(region).not.toBeVisible();
    fireEvent.click(screen.getByRole("button", { name: "toggle" }));
    expect(emu.text).toBe("kept output");
    expect(fetchMock).toHaveBeenCalledTimes(1);
  });

  it("shows the exit status and restarts on request", async () => {
    render(<Harness />);
    const ws = await openDrawer();
    act(() => {
      ws.text('{"exit":{"code":130}}');
      ws.end(1000);
    });
    expect(screen.getByRole("status")).toHaveTextContent(
      "Exited with status 130",
    );
    fireEvent.click(screen.getByRole("button", { name: en.restart }));
    await waitFor(() => expect(FakeWebSocket.instances).toHaveLength(2));
    expect(fetchMock).toHaveBeenCalledTimes(2);
  });

  it("detaches and frees the emulator when unmounted", async () => {
    const { unmount } = render(<Harness />);
    const ws = await openDrawer();
    unmount();
    expect(ws.closedWith).toBe(1000);
    expect(FakeEmulator.all[0].disposed).toBe(true);
  });
});
