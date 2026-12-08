import { act, render, screen, waitFor } from "@testing-library/react";
import { useState } from "react";
import { afterEach, describe, expect, it, vi } from "vitest";
import { ROLL_EASING, ROLL_MS, Roll } from "./Roll";

const view = (open: boolean, children = () => <p>rows</p>) => (
  <Roll open={open} className="extra">
    {children}
  </Roll>
);
const wrapper = () => screen.getByText("rows").parentElement as HTMLElement;

describe("Roll without the Web Animations API", () => {
  it("shows and drops its content at once, computing nothing while closed", () => {
    expect(Element.prototype.animate).toBeUndefined();
    const children = vi.fn(() => <p>rows</p>);
    const { rerender } = render(view(true, children));
    expect(wrapper()).toHaveClass("roll", "extra");
    rerender(view(false, children));
    expect(screen.queryByText("rows")).toBeNull();
    const calls = children.mock.calls.length;
    rerender(view(false, children));
    expect(children).toHaveBeenCalledTimes(calls);
  });
});

describe("Roll with the Web Animations API", () => {
  type Fake = {
    keyframes: Keyframe[];
    options: KeyframeAnimationOptions;
    finished: Promise<void>;
    cancel: ReturnType<typeof vi.fn>;
    resolve: () => void;
    reject: () => void;
  };
  let rolls: Fake[] = [];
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
      resolve,
      reject,
    };
    rolls.push(fake);
    return { finished, cancel: fake.cancel } as unknown as Animation;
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
    animate.mockClear();
    rolls = [];
  });

  it("does not roll when it mounts open", () => {
    stub();
    render(view(true));
    expect(wrapper()).toBeInTheDocument();
    expect(animate).not.toHaveBeenCalled();
  });

  it("keeps the content inert while it rolls up, then drops it", async () => {
    stub();
    const { rerender } = render(view(true));
    rerender(view(false));
    const el = wrapper();
    expect(el).toHaveAttribute("inert");
    expect(el.style.overflow).toBe("hidden");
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
    down.resolve();
    await waitFor(() => expect(el.style.overflow).toBe(""));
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
    expect(rolls).toHaveLength(2);
    const down = rolls[1];
    // The late rejection of the cancelled roll changes nothing: Roll's own
    // handler, attached first, has run once this catch has.
    up.reject();
    await act(() => up.finished.catch(() => {}));
    expect(wrapper()).toBeInTheDocument();
    expect(wrapper().style.overflow).toBe("hidden");
    down.resolve();
    await waitFor(() => expect(wrapper().style.overflow).toBe(""));
    expect(wrapper()).not.toHaveAttribute("inert");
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
    // A cancelled roll down clears its clip and leaves the content.
    down.reject();
    await waitFor(() => expect(wrapper().style.overflow).toBe(""));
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
    expect(animate).not.toHaveBeenCalled();
  });
});
