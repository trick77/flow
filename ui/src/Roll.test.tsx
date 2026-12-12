import { render, screen, waitFor } from "@testing-library/react";
import { afterEach, describe, expect, it, vi } from "vitest";
import { ROLL_EASING, ROLL_MS, Roll } from "./Roll";

const view = (open: boolean) => <Roll open={open}>{() => <p>rows</p>}</Roll>;
const wrapper = () => screen.getByText("rows").parentElement as HTMLElement;

describe("Roll without the Web Animations API", () => {
  it("shows and drops its content at once", () => {
    const saved = Object.getOwnPropertyDescriptor(Element.prototype, "animate");
    Object.defineProperty(Element.prototype, "animate", {
      value: undefined,
      configurable: true,
      writable: true,
    });
    try {
      const { rerender } = render(view(true));
      rerender(view(false));
      expect(screen.queryByText("rows")).toBeNull();
      rerender(view(true));
      expect(wrapper()).not.toHaveAttribute("data-rolling");
    } finally {
      if (saved) Object.defineProperty(Element.prototype, "animate", saved);
      else delete (Element.prototype as { animate?: unknown }).animate;
    }
  });
});

describe("Roll with the Web Animations API", () => {
  type Fake = {
    keyframes: Keyframe[];
    options: KeyframeAnimationOptions;
    finished: Promise<void>;
    cancel: ReturnType<typeof vi.fn>;
    resolve: () => void;
  };
  let rolls: Fake[] = [];
  const animate = vi.fn(function (
    keyframes: Keyframe[],
    options: KeyframeAnimationOptions,
  ) {
    let resolve = () => {};
    const finished = new Promise<void>((res) => (resolve = res));
    const fake: Fake = {
      keyframes,
      options,
      finished,
      cancel: vi.fn(),
      resolve,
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

  it("keeps the content inert while it rolls up, then drops it", async () => {
    stub();
    const { rerender } = render(view(true));
    expect(animate).not.toHaveBeenCalled();
    rerender(view(false));
    const el = wrapper();
    expect(el).toHaveAttribute("inert");
    expect(el).toHaveAttribute("data-rolling", "up");
    const [roll] = rolls;
    expect(roll.options).toEqual({
      duration: ROLL_MS,
      easing: ROLL_EASING,
      fill: "forwards",
    });
    roll.resolve();
    await waitFor(() => expect(screen.queryByText("rows")).toBeNull());
  });

  it("reopened while rolling up, cancels the roll and keeps the content", () => {
    stub();
    const { rerender } = render(view(true));
    rerender(view(false));
    const [up] = rolls;
    rerender(view(true));
    expect(up.cancel).toHaveBeenCalled();
    expect(wrapper()).not.toHaveAttribute("inert");
    expect(wrapper()).toHaveAttribute("data-rolling", "down");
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
    expect(animate).not.toHaveBeenCalled();
  });
});
