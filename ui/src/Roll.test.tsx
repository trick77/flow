import { readFileSync } from "node:fs";
import { join } from "node:path";

import { act, render, screen, waitFor } from "@testing-library/react";
import { useState } from "react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { ROLL_EASING, ROLL_MS, Roll } from "./Roll";

const view = (open: boolean, children = () => <p>rows</p>) => (
  <Roll open={open} className="extra">
    {children}
  </Roll>
);
const wrapper = () => screen.getByText("rows").parentElement as HTMLElement;

it("eases as index.css's --ease-settle", () => {
  const css = readFileSync(join(__dirname, "index.css"), "utf8");
  const settle = /--ease-settle:\s*([^;]+);/.exec(css)?.[1].trim();
  expect(ROLL_EASING).toBe(settle);
});

describe("Roll without the Web Animations API", () => {
  let saved: PropertyDescriptor | undefined;
  beforeEach(() => {
    saved = Object.getOwnPropertyDescriptor(Element.prototype, "animate");
    Object.defineProperty(Element.prototype, "animate", {
      value: undefined,
      configurable: true,
      writable: true,
    });
  });
  afterEach(() => {
    if (saved) Object.defineProperty(Element.prototype, "animate", saved);
    else delete (Element.prototype as { animate?: unknown }).animate;
  });

  it("shows and drops its content at once, computing nothing while closed", () => {
    const children = vi.fn(() => <p>rows</p>);
    const { rerender } = render(view(true, children));
    expect(wrapper()).toHaveClass("roll", "extra");
    rerender(view(false, children));
    expect(screen.queryByText("rows")).toBeNull();
    const calls = children.mock.calls.length;
    rerender(view(false, children));
    expect(children).toHaveBeenCalledTimes(calls);
    rerender(view(true, children));
    expect(wrapper()).not.toHaveAttribute("data-rolling");
    expect(wrapper().style.overflow).toBe("");
  });
});

describe("Roll with the Web Animations API", () => {
  type Fake = {
    keyframes: Keyframe[];
    options: KeyframeAnimationOptions;
    finished: Promise<void>;
    cancel: ReturnType<typeof vi.fn>;
    setKeyframes: ReturnType<typeof vi.fn>;
    resolve: () => void;
    reject: () => void;
  };
  let rolls: Fake[] = [];
  // Whether the fake carries an effect to retarget, as a browser's does.
  let withEffect = false;
  const animate = vi.fn(function (
    keyframes: Keyframe[],
    options: KeyframeAnimationOptions,
  ) {
    let resolve = () => {};
    let reject = () => {};
    const finished = new Promise<void>((res, rej) => {
      resolve = res;
      reject = () => rej(new DOMException("aborted", "AbortError"));
    });
    const fake: Fake = {
      keyframes,
      options,
      finished,
      cancel: vi.fn(),
      setKeyframes: vi.fn(),
      resolve,
      reject,
    };
    rolls.push(fake);
    return {
      finished,
      cancel: fake.cancel,
      ...(withEffect && { effect: { setKeyframes: fake.setKeyframes } }),
    } as unknown as Animation;
  });
  const stub = () => {
    Object.defineProperty(Element.prototype, "animate", {
      value: animate,
      configurable: true,
      writable: true,
    });
  };
  afterEach(() => {
    delete (Element.prototype as { animate?: unknown }).animate;
    vi.unstubAllGlobals();
    vi.restoreAllMocks();
    animate.mockClear();
    rolls = [];
    withEffect = false;
  });

  it("does not roll when it mounts open", () => {
    stub();
    render(view(true));
    expect(wrapper()).toBeInTheDocument();
    expect(wrapper()).not.toHaveAttribute("data-rolling");
    expect(animate).not.toHaveBeenCalled();
  });

  it("keeps the content inert while it rolls up, then drops it", async () => {
    stub();
    const { rerender } = render(view(true));
    rerender(view(false));
    const el = wrapper();
    expect(el).toHaveAttribute("inert");
    expect(el.style.overflow).toBe("hidden");
    expect(el).toHaveAttribute("data-rolling", "up");
    expect(animate).toHaveBeenCalledTimes(1);
    const [roll] = rolls;
    expect(roll.options).toEqual({
      duration: ROLL_MS,
      easing: ROLL_EASING,
      fill: "forwards",
    });
    expect(roll.keyframes[1]).toEqual({ height: "0px", opacity: 0 });
    roll.resolve();
    await waitFor(() => expect(screen.queryByText("rows")).toBeNull());
    // The held end state goes with the wrapper.
    expect(roll.cancel).toHaveBeenCalled();
  });

  it("reopened as a roll-up finishes, drops the held roll and rolls down", async () => {
    stub();
    let setOpen: (open: boolean) => void = () => {};
    function Toggle() {
      const [open, set] = useState(true);
      setOpen = set;
      return view(open);
    }
    render(<Toggle />);
    act(() => setOpen(false));
    const el = wrapper();
    const [up] = rolls;
    // Roll's handler, attached first, runs before this await resumes: its
    // unmount and the reopen land in one render, the wrapper still holds.
    await act(async () => {
      up.resolve();
      await up.finished;
      // Finished and held: still clipped and marked.
      expect(el).toHaveAttribute("data-rolling", "up");
      expect(el.style.overflow).toBe("hidden");
      setOpen(true);
    });
    expect(up.cancel).toHaveBeenCalled();
    expect(wrapper()).toBe(el);
    expect(el).not.toHaveAttribute("inert");
    expect(rolls).toHaveLength(2);
    const down = rolls[1];
    expect(down.options).not.toHaveProperty("fill");
    // From where the held roll stands (jsdom measures 0, applies no fill).
    expect(down.keyframes[0]).toHaveProperty("height", "0px");
    expect(el.style.overflow).toBe("hidden");
    expect(el).toHaveAttribute("data-rolling", "down");
    down.resolve();
    await waitFor(() => expect(el.style.overflow).toBe(""));
    expect(el).not.toHaveAttribute("data-rolling");
    expect(wrapper()).toBe(el);
    expect(el).not.toHaveAttribute("inert");
  });

  it("reopened while rolling up, cancels the roll and keeps the content", async () => {
    stub();
    const { rerender } = render(view(true));
    rerender(view(false));
    const [up] = rolls;
    rerender(view(true));
    expect(up.cancel).toHaveBeenCalled();
    expect(wrapper()).not.toHaveAttribute("inert");
    expect(wrapper()).toHaveAttribute("data-rolling", "down");
    expect(rolls).toHaveLength(2);
    const down = rolls[1];
    // The late rejection of the cancelled roll changes nothing: Roll's own
    // handler, attached first, has run once this catch has.
    up.reject();
    await act(() => up.finished.catch(() => {}));
    expect(wrapper()).toBeInTheDocument();
    expect(wrapper().style.overflow).toBe("hidden");
    expect(wrapper()).toHaveAttribute("data-rolling", "down");
    down.resolve();
    await waitFor(() => expect(wrapper().style.overflow).toBe(""));
    expect(wrapper()).not.toHaveAttribute("data-rolling");
    expect(wrapper()).not.toHaveAttribute("inert");
  });

  it("closed while rolling down, rolls up from where it stands", async () => {
    stub();
    const { rerender } = render(view(false));
    rerender(view(true));
    const [down] = rolls;
    rerender(view(false));
    expect(down.cancel).toHaveBeenCalled();
    expect(wrapper()).toHaveAttribute("data-rolling", "up");
    down.reject();
    await act(() => down.finished.catch(() => {}));
    expect(wrapper()).toHaveAttribute("data-rolling", "up");
    expect(wrapper().style.overflow).toBe("hidden");
  });

  it("rolls down from nothing when it opens", async () => {
    stub();
    const { rerender } = render(view(false));
    expect(screen.queryByText("rows")).toBeNull();
    rerender(view(true));
    expect(animate).toHaveBeenCalledTimes(1);
    const [down] = rolls;
    expect(down.options).toEqual({ duration: ROLL_MS, easing: ROLL_EASING });
    expect(down.keyframes[0]).toEqual({ height: "0px", opacity: 0 });
    expect(down.keyframes[1]).toHaveProperty("height");
    expect(down.keyframes[1]).toHaveProperty("opacity", 1);
    expect(wrapper()).toHaveAttribute("data-rolling", "down");
    // A cancelled roll down clears its clip and mark and leaves the content.
    down.reject();
    await waitFor(() => expect(wrapper().style.overflow).toBe(""));
    expect(wrapper()).not.toHaveAttribute("data-rolling");
  });

  it("cancels a running roll when it unmounts", () => {
    stub();
    const { rerender, unmount } = render(view(false));
    rerender(view(true));
    unmount();
    expect(rolls[0].cancel).toHaveBeenCalled();
  });

  it("does not roll under reduced motion", () => {
    stub();
    vi.stubGlobal(
      "matchMedia",
      vi.fn((q: string) => ({
        matches: q === "(prefers-reduced-motion: reduce)",
      })),
    );
    const { rerender } = render(view(true));
    rerender(view(false));
    expect(screen.queryByText("rows")).toBeNull();
    rerender(view(true));
    expect(wrapper()).toBeInTheDocument();
    expect(wrapper()).not.toHaveAttribute("data-rolling");
    expect(animate).not.toHaveBeenCalled();
  });

  describe("following the content's height while it rolls open", () => {
    // Frames run by hand; the content's height is set by hand.
    let frames = new Map<number, FrameRequestCallback>();
    let height = 100;
    const frame = () => {
      const due = [...frames.values()];
      frames.clear();
      due.forEach((cb) => cb(0));
    };
    beforeEach(() => {
      frames = new Map();
      height = 100;
      withEffect = true;
      let id = 0;
      vi.stubGlobal("requestAnimationFrame", (cb: FrameRequestCallback) => {
        frames.set(++id, cb);
        return id;
      });
      vi.stubGlobal("cancelAnimationFrame", (n: number) => frames.delete(n));
      vi.spyOn(HTMLElement.prototype, "scrollHeight", "get").mockImplementation(
        () => height,
      );
      stub();
    });
    const open = () => {
      const view0 = render(view(false));
      view0.rerender(view(true));
      const [down] = rolls;
      expect(down.keyframes[1]).toEqual({ height: "100px", opacity: 1 });
      return { ...view0, down };
    };

    it("retargets to a changed height, the timing running on", async () => {
      const { down } = open();
      frame();
      expect(down.setKeyframes).not.toHaveBeenCalled();
      height = 140;
      frame();
      expect(down.setKeyframes).toHaveBeenCalledTimes(1);
      expect(down.setKeyframes).toHaveBeenLastCalledWith([
        down.keyframes[0],
        { height: "140px", opacity: 1 },
      ]);
      frame();
      expect(down.setKeyframes).toHaveBeenCalledTimes(1);
      expect(animate).toHaveBeenCalledTimes(1);
      // Finished: no frame left, a later change moves nothing.
      down.resolve();
      await waitFor(() => expect(wrapper().style.overflow).toBe(""));
      expect(frames.size).toBe(0);
      height = 200;
      frame();
      expect(down.setKeyframes).toHaveBeenCalledTimes(1);
    });

    it("stops when the roll is cancelled", async () => {
      const { down } = open();
      frame();
      expect(frames.size).toBe(1);
      down.reject();
      await waitFor(() => expect(wrapper().style.overflow).toBe(""));
      expect(frames.size).toBe(0);
    });

    it("stops when a roll-up takes over or the roll unmounts", () => {
      const { down, rerender, unmount } = open();
      expect(frames.size).toBe(1);
      rerender(view(false));
      expect(down.cancel).toHaveBeenCalled();
      // A roll-up follows nothing.
      expect(frames.size).toBe(0);
      rerender(view(true));
      expect(frames.size).toBe(1);
      unmount();
      expect(frames.size).toBe(0);
    });

    it("does not follow without an effect to retarget", () => {
      withEffect = false;
      open();
      expect(frames.size).toBe(0);
    });
  });
});
