import { act, fireEvent, render, screen } from "@testing-library/react";
import { useRef } from "react";

import { useStepInView } from "./useStepInView";

// jsdom has no layout: the scroller stands at 0 with a 1000px view (the
// line at 500), a marker's top is set by hand, the scroller's position too.
// Frames and resizes run by hand.
let tops: Record<string, number>;
let scrollTop: number;
let reads: number;
let frames: Map<number, FrameRequestCallback>;
let nextFrame: number;
let observers: {
  fire: () => void;
  watched: Set<Element>;
  disconnected: boolean;
}[];

class FakeResizeObserver {
  entry: (typeof observers)[number];
  constructor(cb: () => void) {
    this.entry = { fire: () => cb(), watched: new Set(), disconnected: false };
    observers.push(this.entry);
  }
  observe(el: Element) {
    this.entry.watched.add(el);
  }
  unobserve(el: Element) {
    this.entry.watched.delete(el);
  }
  disconnect() {
    this.entry.disconnected = true;
    this.entry.watched.clear();
  }
}

const flush = () =>
  act(() => {
    const run = [...frames.values()];
    frames.clear();
    for (const f of run) f(0);
  });
const resize = () =>
  act(() => {
    for (const o of observers) if (!o.disconnected) o.fire();
  });

beforeEach(() => {
  tops = {};
  scrollTop = 0;
  reads = 0;
  frames = new Map();
  nextFrame = 0;
  observers = [];
  vi.stubGlobal("ResizeObserver", FakeResizeObserver);
  vi.stubGlobal(
    "requestAnimationFrame",
    vi.fn((cb: FrameRequestCallback) => {
      nextFrame += 1;
      frames.set(nextFrame, cb);
      return nextFrame;
    }),
  );
  vi.stubGlobal(
    "cancelAnimationFrame",
    vi.fn((id: number) => {
      frames.delete(id);
    }),
  );
  vi.spyOn(HTMLElement.prototype, "getBoundingClientRect").mockImplementation(
    function (this: HTMLElement) {
      reads += 1;
      const top = tops[this.dataset.step ?? ""] ?? 0;
      const height = this.classList.contains("timeline") ? 1000 : 20;
      return { top, height, bottom: top + height } as DOMRect;
    },
  );
  // The scroller: 5000px of stream in a 1000px view.
  const sc = (el: HTMLElement, v: number, other: number) =>
    el.classList.contains("timeline") ? v : other;
  vi.spyOn(HTMLElement.prototype, "scrollHeight", "get").mockImplementation(
    function (this: HTMLElement) {
      return sc(this, 5000, 0);
    },
  );
  vi.spyOn(HTMLElement.prototype, "clientHeight", "get").mockImplementation(
    function (this: HTMLElement) {
      return sc(this, 1000, 0);
    },
  );
  vi.spyOn(Element.prototype, "scrollTop", "get").mockImplementation(function (
    this: Element,
  ) {
    return this instanceof HTMLElement ? sc(this, scrollTop, 0) : 0;
  });
});

afterEach(() => {
  vi.unstubAllGlobals();
  vi.restoreAllMocks();
});

function View({
  steps,
  earlier = [],
  hidden = false,
  dep = 1,
}: {
  steps: string[];
  // An earlier cycle's markers, above the current ones: no data-step
  // (StepMarker's current).
  earlier?: string[];
  hidden?: boolean;
  dep?: unknown;
}) {
  const stage = useRef<HTMLDivElement>(null);
  const col = useRef<HTMLDivElement>(null);
  const key = useStepInView(stage, col, dep);
  return (
    <div className="wo-frame">
      <div ref={stage} className="wo-stage">
        <div className="timeline" data-testid="scroller">
          <div className="tl">
            {earlier.map((s) => (
              <button key={`old:${s}`} type="button" className="mk">
                {s}
              </button>
            ))}
            {steps.map((s) => (
              <button key={s} type="button" className="mk" data-step={s}>
                {s}
              </button>
            ))}
          </div>
        </div>
      </div>
      <div
        ref={col}
        className="wo-col"
        style={hidden ? { display: "none" } : undefined}
      >
        <output data-testid="in-view">{key ?? "none"}</output>
      </div>
    </div>
  );
}

const shown = () => screen.getByTestId("in-view").textContent;

describe("useStepInView", () => {
  it("follows the scroll, caught on the stage on its way to the scroller", () => {
    tops = { plan: 100, units: 600, gate: 1200 };
    render(<View steps={["plan", "units", "gate"]} />);
    flush();
    expect(shown()).toBe("plan");

    tops = { plan: -500, units: 0, gate: 600 };
    scrollTop = 600;
    fireEvent.scroll(screen.getByTestId("scroller"));
    flush();
    expect(shown()).toBe("units");
  });

  it("counts the marker a row's click centred in the view", () => {
    tops = { plan: 100, units: 490, gate: 1200 };
    render(<View steps={["plan", "units", "gate"]} />);
    flush();
    expect(shown()).toBe("units");
  });

  it("reads once per frame, however many scrolls come in it", () => {
    tops = { plan: 100, units: 600 };
    render(<View steps={["plan", "units"]} />);
    flush();
    const raf = vi.mocked(requestAnimationFrame);
    raf.mockClear();
    reads = 0;
    const sc = screen.getByTestId("scroller");
    fireEvent.scroll(sc);
    fireEvent.scroll(sc);
    fireEvent.scroll(sc);
    expect(raf).toHaveBeenCalledTimes(1);
    flush();
    // The scroller and two markers: one reading.
    expect(reads).toBe(3);
  });

  it("marks the last step at the stream's end and none above the first marker", () => {
    tops = { plan: 500, units: 900, gate: 1400 };
    render(<View steps={["plan", "units", "gate"]} />);
    flush();
    expect(shown()).toBe("none");

    tops = { plan: -3000, units: -1000, gate: 700 };
    scrollTop = 4000;
    fireEvent.scroll(screen.getByTestId("scroller"));
    flush();
    expect(shown()).toBe("gate");
  });

  it("counts a view resting a few pixels short of the end as the end", () => {
    tops = { plan: -3000, units: 300, gate: 700 };
    // 3px short: within the stream's own bottom tolerance.
    scrollTop = 3997;
    render(<View steps={["plan", "units", "gate"]} />);
    flush();
    expect(shown()).toBe("gate");
  });

  it("marks nothing while the view stands in an earlier cycle", () => {
    // The earlier cycle's release above the line, the current cycle's
    // markers all below it.
    tops = { units: 800, gate: 1200 };
    render(<View earlier={["release"]} steps={["units", "gate"]} />);
    flush();
    expect(shown()).toBe("none");
  });

  it("reads anew when a section folds, without a scroll", () => {
    tops = { plan: 100, units: 600, gate: 1200 };
    render(<View steps={["plan", "units", "gate"]} />);
    flush();
    expect(shown()).toBe("plan");

    // plan's section folded: units moves up past the line.
    tops = { plan: 100, units: 140, gate: 180 };
    resize();
    flush();
    expect(shown()).toBe("gate");
  });

  it("marks a new marker of a running session without a scroll", () => {
    tops = { plan: 100, units: 300 };
    scrollTop = 4000;
    const { rerender } = render(<View steps={["plan", "units"]} />);
    flush();
    expect(shown()).toBe("units");

    tops = { ...tops, gate: 900 };
    rerender(<View steps={["plan", "units", "gate"]} />);
    flush();
    // Same slip, no scroll: only the stream's resize tells.
    expect(shown()).toBe("units");
    resize();
    flush();
    expect(shown()).toBe("gate");
  });

  it("reads nothing while the column is hidden, and again once it shows", () => {
    tops = { plan: 100 };
    const { rerender } = render(<View steps={["plan"]} hidden />);
    expect(frames.size).toBe(1);
    flush();
    fireEvent.scroll(screen.getByTestId("scroller"));
    flush();
    expect(reads).toBe(0);
    expect(shown()).toBe("none");

    rerender(<View steps={["plan"]} />);
    resize();
    flush();
    expect(shown()).toBe("plan");
  });

  it("leaves no listener, observer or frame behind", () => {
    tops = { plan: 100 };
    const { unmount } = render(<View steps={["plan"]} />);
    flush();
    const sc = screen.getByTestId("scroller");
    fireEvent.scroll(sc);
    expect(frames.size).toBe(1);
    const pending = [...frames.keys()][0];
    unmount();
    expect(cancelAnimationFrame).toHaveBeenCalledWith(pending);
    expect(frames.size).toBe(0);
    expect(observers.every((o) => o.disconnected)).toBe(true);
    vi.mocked(requestAnimationFrame).mockClear();
    fireEvent.scroll(sc);
    fireEvent(window, new Event("resize"));
    expect(requestAnimationFrame).not.toHaveBeenCalled();
  });

  it("drops the previous session's step on a switch", () => {
    tops = { plan: 100, units: 300, merge: 900 };
    const { rerender } = render(<View key="s1" steps={["plan", "units"]} />);
    flush();
    expect(shown()).toBe("units");

    rerender(<View key="s2" steps={["merge"]} />);
    expect(shown()).toBe("none");
    flush();
    expect(shown()).toBe("none");
  });

  it("reads anew on a slip change", () => {
    tops = { plan: 100, units: 600 };
    const { rerender } = render(<View steps={["plan", "units"]} dep={1} />);
    flush();
    expect(shown()).toBe("plan");
    tops = { plan: 100, units: 300 };
    rerender(<View steps={["plan", "units"]} dep={2} />);
    flush();
    expect(shown()).toBe("units");
  });
});
