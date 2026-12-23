import { act, fireEvent, render, waitFor } from "@testing-library/react";
import { useRef } from "react";

import { useTail, type TailRow } from "./useTail";

const ROW_PX = 20;
const VIEW_PX = 100;

const make = (from: number, to: number, weight = 1): TailRow[] =>
  Array.from({ length: to - from }, (_, i) => ({
    key: `r${from + i}`,
    seq: from + i,
    weight,
  }));

const keysOf = (rows: TailRow[]) => rows.map((r) => r.key);

interface Props {
  rows: TailRow[];
  active?: boolean;
  following?: () => boolean;
  need?: string;
  epoch?: number;
  fromSeq?: number;
}

function List({
  rows,
  active = true,
  following = () => false,
  need,
  epoch = 0,
  fromSeq,
}: Props) {
  const scroller = useRef<HTMLDivElement>(null);
  const content = useRef<HTMLDivElement>(null);
  const start = useTail(rows, {
    scroller,
    content,
    active,
    following,
    need,
    epoch,
    fromSeq,
  });
  return (
    <div className="scroller" ref={scroller}>
      <div ref={content}>
        <div className="tl-preview" />
        {rows.slice(start).map((r) => (
          <p key={r.key} data-key={r.key} />
        ))}
      </div>
    </div>
  );
}

function mount(props: Props) {
  const view = render(<List {...props} />);
  const el = view.container.querySelector(".scroller") as HTMLElement;
  return {
    el,
    keys: () =>
      [...el.querySelectorAll<HTMLElement>("[data-key]")].map(
        (r) => r.dataset.key,
      ),
    set: (next: Props) => view.rerender(<List {...next} />),
    unmount: view.unmount,
  };
}

// jsdom has no layout: every row is ROW_PX high, its screen top follows the
// scroller's scroll. whole: that is in whole pixels, as WebKit has it.
function layout(
  el: HTMLElement,
  top: number,
  { rowPx = ROW_PX, whole = false } = {},
) {
  let at = top;
  let view = VIEW_PX;
  const set = vi.fn((v: number) => {
    at = whole ? Math.round(v) : v;
  });
  Object.defineProperty(el, "clientHeight", { get: () => view });
  Object.defineProperty(el, "scrollTop", { get: () => at, set });
  vi.spyOn(HTMLElement.prototype, "getBoundingClientRect").mockImplementation(
    function (this: HTMLElement) {
      if (view === 0) return { top: 0 } as DOMRect;
      const place = [...(this.parentElement?.children ?? [])].indexOf(this);
      return { top: place * rowPx - at } as DOMRect;
    },
  );
  return {
    // The hook's own writes.
    set,
    // The owner's scroll.
    scrollTo: (v: number) => {
      at = v;
      fireEvent.scroll(el);
    },
    // A page opens over the view, or closes: no layout in between.
    hide: (hidden: boolean) => {
      view = hidden ? 0 : VIEW_PX;
      act(() => resized.forEach((cb) => cb()));
    },
  };
}

// The hook's ResizeObservers, fired by layout's hide.
let resized: (() => void)[] = [];

beforeEach(() => {
  resized = [];
  vi.stubGlobal(
    "ResizeObserver",
    class {
      constructor(private cb: () => void) {}
      observe() {
        resized.push(this.cb);
      }
      disconnect() {
        resized = resized.filter((cb) => cb !== this.cb);
      }
    },
  );
  vi.spyOn(Element.prototype, "clientHeight", "get").mockReturnValue(VIEW_PX);
});
afterEach(() => {
  vi.restoreAllMocks();
  vi.unstubAllGlobals();
});

describe("useTail", () => {
  // The window of jsdom (768 px) takes a tail of 30 one-line rows.
  it("renders the last rows first, then all of them in order", async () => {
    const rows = make(0, 200);
    const { keys } = mount({ rows });
    expect(keys()).toEqual(keysOf(rows.slice(170)));
    await waitFor(() => expect(keys()[0]).toBe("r0"));
    expect(keys()).toEqual(keysOf(rows));
  });

  it("renders a short list whole", () => {
    const { keys } = mount({ rows: make(0, 30) });
    expect(keys()).toHaveLength(30);
  });

  it("starts with some rows in a window without a height, then fills", async () => {
    vi.stubGlobal("innerHeight", 0);
    const { keys } = mount({ rows: make(0, 200) });
    expect(keys().length).toBeGreaterThan(0);
    expect(keys().length).toBeLessThan(200);
    expect(keys()).toEqual(keysOf(make(200 - keys().length, 200)));
    await waitFor(() => expect(keys()).toHaveLength(200));
  });

  it("starts with fewer rows the longer they are, with one at least", () => {
    const short = mount({ rows: make(0, 200) }).keys();
    const long = mount({ rows: make(0, 200, 1_000) }).keys();
    expect(long.length).toBeGreaterThan(1);
    expect(long.length).toBeLessThan(short.length);
    expect(mount({ rows: make(0, 200, 50_000) }).keys()).toEqual(["r199"]);
  });

  it("starts with more rows in a taller window", () => {
    const { keys } = mount({ rows: make(0, 200) });
    vi.stubGlobal("innerHeight", 2 * window.innerHeight);
    expect(mount({ rows: make(0, 200) }).keys()).toHaveLength(
      2 * keys().length,
    );
  });

  describe("step by step", () => {
    beforeEach(() => vi.useFakeTimers());
    afterEach(() => vi.useRealTimers());
    // One macrotask: one fill step.
    const step = () => act(() => vi.advanceTimersToNextTimer());
    const wait = (ms: number) => act(() => vi.advanceTimersByTime(ms));

    it("takes forty rows a step, fewer heavy ones, at least one", () => {
      const rows = [
        ...make(0, 1, 50_000),
        ...make(1, 5, 7_000),
        ...make(5, 75),
      ];
      const { keys } = mount({ rows });
      expect(keys()).toHaveLength(30);
      step();
      expect(keys()).toHaveLength(70);
      step();
      expect(keys()).toHaveLength(72);
      step();
      expect(keys()).toHaveLength(74);
      step();
      expect(keys()).toHaveLength(75);
      expect(vi.getTimerCount()).toBe(0);
    });

    it("goes on in small steps once one is held up", () => {
      const { keys } = mount({ rows: make(0, 200) });
      // The step starts, but React gets no turn to finish it until the act
      // ends: as if other updates kept starting it over.
      act(() => {
        vi.advanceTimersToNextTimer();
        vi.advanceTimersByTime(1000);
        vi.advanceTimersToNextTimer();
      });
      expect(keys()[0]).toBe("r160");
      step();
      expect(keys()[0]).toBe("r150");
      step();
      expect(keys()[0]).toBe("r140");
    });

    it("decides only once active, then keeps to the row", () => {
      const { keys, set } = mount({ rows: make(0, 50), active: false });
      expect(vi.getTimerCount()).toBe(0);
      set({ rows: make(0, 80), active: true });
      expect(keys()).toEqual(keysOf(make(50, 80)));
      step();
      expect(keys()[0]).toBe("r10");
    });

    it("leaves the boundary where it is as rows arrive at the end", () => {
      const { keys, set } = mount({ rows: make(0, 200) });
      step();
      expect(keys()[0]).toBe("r130");
      set({ rows: make(0, 220) });
      expect(keys()).toEqual(keysOf(make(130, 220)));
      step();
      expect(keys()).toEqual(keysOf(make(90, 220)));
    });

    it("stays whole once filled, however much arrives", () => {
      const { keys, set } = mount({ rows: make(0, 35) });
      step();
      expect(keys()).toHaveLength(35);
      set({ rows: make(0, 200) });
      expect(keys()).toHaveLength(200);
    });

    it("keeps the first rendered row where it stands on the screen", () => {
      const { el, keys } = mount({ rows: make(0, 200) });
      const { set } = layout(el, 300);
      const first = el.querySelector('[data-key="r170"]') as HTMLElement;
      const top = first.getBoundingClientRect().top;
      step();
      expect(keys()[0]).toBe("r130");
      expect(set).toHaveBeenLastCalledWith(300 + 40 * ROW_PX);
      expect(first.getBoundingClientRect().top).toBe(top);
      step();
      expect(keys()[0]).toBe("r90");
      expect(first.getBoundingClientRect().top).toBe(top);
    });

    it("turns the browser's anchoring off for a step's own commit only", () => {
      const { el } = mount({ rows: make(0, 200) });
      const { set } = layout(el, 300);
      const during: string[] = [];
      const write = set.getMockImplementation() as (v: number) => void;
      set.mockImplementation((v) => {
        during.push(el.style.getPropertyValue("overflow-anchor"));
        write(v);
      });
      expect(el.style.getPropertyValue("overflow-anchor")).toBe("");
      step();
      expect(during).toEqual(["none"]);
      expect(el.style.getPropertyValue("overflow-anchor")).toBe("");
    });

    it("waits while hidden from an owner further up, and goes on once shown", () => {
      const { el, keys } = mount({ rows: make(0, 200) });
      const { hide } = layout(el, 300);
      const first = el.querySelector('[data-key="r170"]') as HTMLElement;
      const top = first.getBoundingClientRect().top;
      hide(true);
      // The step due runs, and does nothing.
      step();
      expect(vi.getTimerCount()).toBe(0);
      expect(keys()[0]).toBe("r170");
      hide(false);
      step();
      expect(keys()[0]).toBe("r130");
      expect(first.getBoundingClientRect().top).toBe(top);
    });

    it("takes back a step that lands after the view was hidden", () => {
      const { el, keys } = mount({ rows: make(0, 200) });
      const { hide, set } = layout(el, 300);
      const first = el.querySelector('[data-key="r170"]') as HTMLElement;
      const top = first.getBoundingClientRect().top;
      // React finishes the step only when the act ends.
      act(() => {
        vi.advanceTimersToNextTimer();
        hide(true);
      });
      expect(keys()[0]).toBe("r170");
      expect(set).not.toHaveBeenCalled();
      hide(false);
      step();
      expect(keys()[0]).toBe("r130");
      expect(first.getBoundingClientRect().top).toBe(top);
    });

    it("takes back a step measured hidden that lands in a shown view", () => {
      let follows = true;
      const { el, keys } = mount({
        rows: make(0, 200),
        following: () => follows,
      });
      const { hide, set } = layout(el, 300);
      hide(true);
      act(() => {
        vi.advanceTimersToNextTimer();
        hide(false);
        follows = false;
      });
      expect(keys()[0]).toBe("r170");
      expect(set).not.toHaveBeenCalled();
      step();
      expect(keys()[0]).toBe("r130");
      expect(set).toHaveBeenLastCalledWith(300 + 40 * ROW_PX);
    });

    it("keeps filling a hidden view that follows", () => {
      const { el, keys } = mount({
        rows: make(0, 200),
        following: () => true,
      });
      layout(el, 300).hide(true);
      step();
      step();
      expect(keys()[0]).toBe("r90");
    });

    it("lets no rounding of the scroll position add up", () => {
      const { el, keys } = mount({ rows: make(0, 200) });
      // A step grows by 800.4 px.
      layout(el, 300, { rowPx: 20.01, whole: true });
      const first = el.querySelector('[data-key="r170"]') as HTMLElement;
      const top = first.getBoundingClientRect().top;
      for (let i = 0; i < 4; i++) step();
      expect(keys()[0]).toBe("r10");
      expect(
        Math.abs(first.getBoundingClientRect().top - top),
      ).toBeLessThanOrEqual(0.5);
    });

    it("keeps an owner's scroll made while a step was under way", () => {
      const { el, keys } = mount({ rows: make(0, 200) });
      const { scrollTo } = layout(el, 300);
      const first = el.querySelector('[data-key="r170"]') as HTMLElement;
      let top = 0;
      act(() => {
        vi.advanceTimersToNextTimer();
        scrollTo(260);
        top = first.getBoundingClientRect().top;
      });
      expect(keys()[0]).toBe("r130");
      expect(first.getBoundingClientRect().top).toBe(top);
    });

    it("corrects nothing for a view that follows the end", () => {
      const { el, keys } = mount({
        rows: make(0, 200),
        following: () => true,
      });
      const { set } = layout(el, 300);
      step();
      expect(keys()[0]).toBe("r130");
      expect(set).not.toHaveBeenCalled();
    });

    it("grows by whole pixels above a view that follows the end", () => {
      const { el } = mount({ rows: make(0, 200), following: () => true });
      // A step grows by 800.4 px.
      layout(el, 300, { rowPx: 20.01, whole: true });
      const content = el.firstElementChild as HTMLElement;
      const pad = () => parseFloat(content.style.marginTop);
      step();
      expect(800.4 + pad()).toBeCloseTo(801, 5);
      step();
      expect(1600.8 + pad()).toBeCloseTo(1601, 5);
    });

    it("pauses while the owner scrolls and goes on once they rest", () => {
      const { el, keys } = mount({ rows: make(0, 200) });
      const { scrollTo } = layout(el, 500);
      scrollTo(400);
      wait(100);
      expect(keys()[0]).toBe("r170");
      // Another scroll: the quiet time starts again.
      scrollTo(380);
      wait(149);
      expect(keys()[0]).toBe("r170");
      wait(1);
      step();
      expect(keys()[0]).toBe("r130");
    });

    it("takes the scroll event of its own correction for no scrolling", () => {
      const { el, keys } = mount({ rows: make(0, 200) });
      layout(el, 500);
      step();
      expect(keys()[0]).toBe("r130");
      fireEvent.scroll(el);
      step();
      expect(keys()[0]).toBe("r90");
    });

    it("takes scroll events of a following view for no scrolling", () => {
      const { el, keys } = mount({
        rows: make(0, 200),
        following: () => true,
      });
      const { scrollTo } = layout(el, 500);
      scrollTo(520);
      step();
      expect(keys()[0]).toBe("r130");
    });

    it("does not pause near the top of what is rendered", () => {
      const { el, keys } = mount({ rows: make(0, 200) });
      const { scrollTo } = layout(el, 500);
      scrollTo(400);
      step();
      // Paused: that timer was the step, and it did nothing.
      expect(keys()[0]).toBe("r170");
      scrollTo(VIEW_PX - 1);
      step();
      expect(keys()[0]).toBe("r130");
    });

    it("leaves a needed row far up to the fill", () => {
      const rows = make(0, 200);
      const { keys } = mount({ rows, need: "r100" });
      expect(keys()).toEqual(keysOf(rows.slice(170)));
      step();
      step();
      expect(keys()).toContain("r100");
    });

    it("fills to a needed row through a pause, then pauses again", () => {
      const rows = make(0, 200);
      const { el, keys, set } = mount({ rows });
      const { scrollTo } = layout(el, 500);
      scrollTo(400);
      step();
      expect(keys()[0]).toBe("r170");
      set({ rows, need: "r95" });
      step();
      expect(keys()[0]).toBe("r130");
      step();
      expect(keys()[0]).toBe("r90");
      step();
      expect(keys()[0]).toBe("r90");
      // The next timer is the quiet time's end, the one after it a step.
      step();
      expect(keys()[0]).toBe("r90");
      step();
      expect(keys()[0]).toBe("r50");
    });

    it("starts anew for another list, at the tail or at the owner's place", () => {
      const { keys, set } = mount({ rows: make(200, 220) });
      expect(keys()).toHaveLength(20);
      set({ rows: make(0, 220), epoch: 1 });
      expect(keys()).toEqual(keysOf(make(190, 220)));
      set({ rows: make(0, 221), epoch: 2, fromSeq: 160 });
      expect(keys()).toEqual(keysOf(make(160, 221)));
      step();
      expect(keys()[0]).toBe("r120");
      // A place the list does not hold: the tail, not everything.
      set({ rows: make(0, 222), epoch: 3, fromSeq: 500 });
      expect(keys()).toEqual(keysOf(make(192, 222)));
      // A place below the tail: still enough to fill the window.
      set({ rows: make(0, 223), epoch: 4, fromSeq: 220 });
      expect(keys()).toEqual(keysOf(make(193, 223)));
    });

    it("fills the new list when the old one's step was under way", () => {
      const { el, keys, set } = mount({ rows: make(100, 200) });
      const { set: scrolled } = layout(el, 300);
      act(() => {
        vi.advanceTimersToNextTimer();
        set({ rows: make(0, 200), epoch: 1 });
      });
      expect(keys()).toEqual(keysOf(make(170, 200)));
      expect(scrolled).not.toHaveBeenCalled();
      step();
      expect(keys()[0]).toBe("r130");
    });

    it("falls back to the seq when the boundary's row is gone", () => {
      const rows = make(0, 200);
      const { keys, set } = mount({ rows });
      expect(keys()[0]).toBe("r170");
      set({ rows: rows.filter((r) => r.seq! < 165 || r.seq! > 174) });
      expect(keys()[0]).toBe("r175");
      step();
      expect(keys()[0]).toBe("r125");
    });

    it("leaves no timer and no listener behind", () => {
      const { el, unmount } = mount({ rows: make(0, 200) });
      const { scrollTo } = layout(el, 500);
      scrollTo(400);
      expect(vi.getTimerCount()).toBe(2);
      unmount();
      expect(vi.getTimerCount()).toBe(0);
      scrollTo(300);
      expect(vi.getTimerCount()).toBe(0);
    });
  });
});
