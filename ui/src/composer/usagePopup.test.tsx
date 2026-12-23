import {
  act,
  fireEvent,
  render,
  renderHook,
  screen,
} from "@testing-library/react";

import * as api from "../api";
import type { SessionUsage } from "../api/types.gen";
import { forgetReads } from "../shell/lastRead";
import {
  useUsagePopup,
  useUsageRead,
  useUsageReadState,
  warmUsage,
  type UsageReading,
} from "./usagePopup";

vi.mock("../api", { spy: true });

// The popover's CSS height; the cap only ever lowers it.
const CSS_MAX = 400;

// The layout jsdom lacks: the timeline from 48 down, the composer's top at
// composerTop, the popover ending 8px above it.
let composerTop = 300;
function rect(top: number, bottom: number): DOMRect {
  return {
    top,
    bottom,
    left: 0,
    right: 0,
    width: 0,
    height: bottom - top,
  } as DOMRect;
}

// The ResizeObservers made, to fire them as a resize would.
const observers: { fit: () => void; disconnected: boolean }[] = [];
class FakeResizeObserver {
  entry: { fit: () => void; disconnected: boolean };
  constructor(fit: () => void) {
    this.entry = { fit, disconnected: false };
    observers.push(this.entry);
  }
  observe() {}
  disconnect() {
    this.entry.disconnected = true;
  }
}

function Harness() {
  const { open, wrap, button, dialog, toggle, onKeyDown, onBlur } =
    useUsagePopup({ ends: 0, endedAt: { current: -Infinity } });
  return (
    <div className="timeline" style={{ overflowY: "auto" }}>
      <div className="composer">
        <div ref={wrap} onKeyDown={onKeyDown} onBlur={onBlur}>
          <button ref={button} type="button" onClick={toggle}>
            cost
          </button>
          {open && (
            <div ref={dialog} role="dialog" tabIndex={-1} data-css-max />
          )}
        </div>
      </div>
    </div>
  );
}

function openPopover(): HTMLElement {
  render(<Harness />);
  fireEvent.click(screen.getByRole("button", { name: "cost" }));
  return screen.getByRole("dialog");
}

beforeEach(() => {
  composerTop = 300;
  observers.length = 0;
  vi.stubGlobal("ResizeObserver", FakeResizeObserver);
  vi.spyOn(HTMLElement.prototype, "offsetParent", "get").mockImplementation(
    function (this: HTMLElement) {
      return this.parentElement?.closest(".composer") ?? null;
    },
  );
  vi.spyOn(HTMLElement.prototype, "getBoundingClientRect").mockImplementation(
    function (this: HTMLElement) {
      if (this.classList.contains("timeline")) return rect(48, 664);
      if (this.classList.contains("composer")) return rect(composerTop, 600);
      if (this.getAttribute("role") === "dialog") {
        return rect(composerTop - 8 - CSS_MAX, composerTop - 8);
      }
      return rect(0, 0);
    },
  );
  // The popover's stylesheet height, under any cap set inline.
  const real = window.getComputedStyle;
  vi.spyOn(window, "getComputedStyle").mockImplementation((el, pseudo) => {
    const s = real(el, pseudo);
    if (!(el instanceof HTMLElement) || !el.hasAttribute("data-css-max")) {
      return s;
    }
    const maxHeight = el.style.maxHeight || `${CSS_MAX}px`;
    return { maxHeight } as CSSStyleDeclaration;
  });
});

afterEach(() => {
  vi.unstubAllGlobals();
  vi.restoreAllMocks();
});

describe("useUsagePopup's height", () => {
  it("is capped to the room above the composer, and fits again on resize", () => {
    // 300 - 48 - 14 (the room's gap) - 8 (the popover's gap).
    const d = openPopover();
    expect(d.style.maxHeight).toBe("230px");
    composerTop = 200;
    act(() => observers.forEach((o) => o.fit()));
    expect(d.style.maxHeight).toBe("130px");
  });

  it("stops watching once closed", () => {
    openPopover();
    expect(observers).toHaveLength(1);
    fireEvent.click(screen.getByRole("button", { name: "cost" }));
    expect(screen.queryByRole("dialog")).toBeNull();
    expect(observers[0].disconnected).toBe(true);
  });
});

describe("useUsageRead's last answer", () => {
  const usage = (turns: number): SessionUsage => ({
    sessionId: "s1",
    provider: "claude",
    totals: {
      turns,
      unreportedTurns: 0,
      durationMs: 0,
      usage: {
        inputTokens: 0,
        outputTokens: 0,
        cacheReadTokens: 0,
        cacheWriteTokens: 0,
      },
      costUsd: turns,
    },
    models: [],
    helpers: { calls: 0, inputTokens: 0, outputTokens: 0 },
    started: [],
    linked: [],
    turns: [],
  });
  const reads = vi.mocked(api.getSessionUsage);
  const settled = () => act(async () => {});

  // mount records the reading of every render.
  function mount(id = "s1", opts?: { turns?: boolean; tail?: number }) {
    const seen: UsageReading["state"][] = [];
    const view = renderHook(() => {
      const reading = useUsageRead(id, 0, false, opts);
      const read = useUsageReadState(id, opts);
      seen.push(reading.state);
      return { ...reading, read };
    });
    return { ...view, seen };
  }

  beforeEach(() => {
    reads.mockReset();
    reads.mockImplementation(async () => usage(1));
  });

  it("shows in the next view's first render, which reads again", async () => {
    const first = mount();
    expect(first.seen[0]).toEqual({ state: "loading" });
    expect(first.result.current.read).toBe("reading");
    await settled();
    expect(first.result.current.read).toBe("answered");
    const { state } = first.result.current;
    first.unmount();

    const next = mount();
    expect(next.seen[0]).toEqual(state);
    expect(reads).toHaveBeenCalledTimes(2);
    await settled();
    // An equal answer renders nothing again.
    expect(new Set(next.seen).size).toBe(1);
    expect(next.seen[0]).toHaveProperty(
      "usage",
      state.state === "ready" ? state.usage : undefined,
    );
    reads.mockImplementation(async () => usage(2));
    act(() => next.result.current.refresh());
    await settled();
    expect(next.result.current.state).toEqual({
      state: "ready",
      usage: usage(2),
      stale: false,
    });
  });

  it("is read ahead, per session and what was asked for", async () => {
    warmUsage("s1", { turns: true });
    warmUsage("s1", { turns: true });
    await settled();
    expect(reads).toHaveBeenCalledExactlyOnceWith("s1", { turns: true });
    expect(mount("s1", { turns: true }).seen[0].state).toBe("ready");
    expect(reads).toHaveBeenCalledTimes(2);
    expect(mount("s1").seen[0].state).toBe("loading");
    expect(mount("s1", { turns: true, tail: 5 }).seen[0].state).toBe("loading");
    expect(mount("s2", { turns: true }).seen[0].state).toBe("loading");
    await settled();
  });

  it("reaches a view mounted before a read ahead answered", async () => {
    let respond!: (u: SessionUsage) => void;
    reads
      .mockReturnValueOnce(new Promise((r) => (respond = r)))
      // The view's own read never answers.
      .mockReturnValue(new Promise(() => {}));
    warmUsage("s1");
    const { result } = mount();
    expect(reads).toHaveBeenCalledTimes(2);
    expect(result.current.state).toEqual({ state: "loading" });
    respond(usage(1));
    await settled();
    expect(result.current.state).toEqual({
      state: "ready",
      usage: usage(1),
      stale: false,
    });
  });

  it("is failed while none is held, stale once one is", async () => {
    reads.mockRejectedValueOnce(new Error("down"));
    const { result } = mount();
    await settled();
    expect(result.current.read).toBe("failed");
    act(() => result.current.refresh());
    await settled();
    expect(result.current.read).toBe("answered");
    reads.mockRejectedValueOnce(new Error("down"));
    act(() => result.current.refresh());
    await settled();
    expect(result.current.state).toMatchObject({ state: "ready", stale: true });
    expect(result.current.read).toBe("answered");
    // An equal answer still ends the staleness.
    act(() => result.current.refresh());
    await settled();
    expect(result.current.state).toMatchObject({ stale: false });
  });

  it("goes with its session, a read on its way too", async () => {
    const first = mount();
    await settled();
    let answer!: (u: SessionUsage) => void;
    reads.mockReturnValueOnce(new Promise((r) => (answer = r)));
    act(() => first.result.current.refresh());
    act(() => forgetReads("s1"));
    await act(async () => answer(usage(2)));
    expect(first.result.current.state).toMatchObject({ usage: usage(2) });
    expect(first.result.current.read).toBe("reading");
    first.unmount();
    expect(mount().seen[0]).toEqual({ state: "loading" });
    await settled();
  });
});
