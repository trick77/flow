import {
  act,
  fireEvent,
  render,
  renderHook,
  screen,
} from "@testing-library/react";
import { useRef, type ReactNode } from "react";
import { describe, expect, it, vi } from "vitest";

import { useEscapeStop, useStoppedTurn } from "./useEscapeStop";

function Harness({
  stop,
  hidden = false,
  children,
}: {
  stop?: () => void;
  hidden?: boolean;
  children?: ReactNode;
}) {
  const dock = useRef<HTMLDivElement>(null);
  useEscapeStop(dock, stop);
  return (
    <>
      <section className="view" hidden={hidden}>
        <button type="button">In the view</button>
        <input aria-label="Title" />
        <div ref={dock}>
          <textarea aria-label="Composer" />
        </div>
      </section>
      {children}
    </>
  );
}

const esc = (target: Element = document.body, extra = {}) =>
  fireEvent.keyDown(target, { key: "Escape", ...extra });

describe("useEscapeStop", () => {
  it("stops from the composer, a button and with the focus on nothing", () => {
    const stop = vi.fn();
    render(<Harness stop={stop} />);
    expect(esc()).toBe(false);
    expect(esc(screen.getByLabelText("Composer"))).toBe(false);
    expect(esc(screen.getByText("In the view"))).toBe(false);
    expect(stop).toHaveBeenCalledTimes(3);
  });

  it("leaves the key alone with nothing to stop", () => {
    render(<Harness />);
    expect(esc()).toBe(true);
  });

  it("leaves another field its Escape", () => {
    const stop = vi.fn();
    render(<Harness stop={stop} />);
    expect(esc(screen.getByLabelText("Title"))).toBe(true);
    expect(stop).not.toHaveBeenCalled();
  });

  it.each([
    ["held", { repeat: true }],
    ["composing", { isComposing: true }],
    ["with Shift", { shiftKey: true }],
    ["with Ctrl", { ctrlKey: true }],
    ["with Alt", { altKey: true }],
    ["with Meta", { metaKey: true }],
  ])("ignores a key %s", (_name, extra) => {
    const stop = vi.fn();
    render(<Harness stop={stop} />);
    esc(document.body, extra);
    expect(stop).not.toHaveBeenCalled();
  });

  it("ignores a key another handler took", () => {
    const stop = vi.fn();
    render(
      <Harness stop={stop}>
        <button type="button" onKeyDown={(e) => e.preventDefault()}>
          Takes it
        </button>
      </Harness>,
    );
    esc(screen.getByText("Takes it"));
    expect(stop).not.toHaveBeenCalled();
  });

  it.each([
    ["a dialog", <div key="p" role="dialog" />],
    ["a list", <div key="p" className="pop" />],
    ["a floating recap", <div key="p" className="recap-pop" />],
    ["a hover card", <div key="p" className="recap-card" />],
    ["an error notice", <div key="p" className="sb-toast is-error" />],
  ])("lets %s go first, the next Escape stops", (_name, popup) => {
    const stop = vi.fn();
    const { rerender } = render(<Harness stop={stop}>{popup}</Harness>);
    // Gone before the key is back at the window, as a real one is.
    const node = document.querySelector("section")!.nextElementSibling!;
    const hide = () => node.classList.remove(...node.classList);
    document.addEventListener("keydown", hide, { once: true });
    esc();
    expect(stop).not.toHaveBeenCalled();
    rerender(<Harness stop={stop} />);
    esc();
    expect(stop).toHaveBeenCalledOnce();
  });

  it("stops with the recap pinned in the page", () => {
    const stop = vi.fn();
    render(
      <Harness stop={stop}>
        <div className="recap-pop inline" />
      </Harness>,
    );
    esc();
    expect(stop).toHaveBeenCalledOnce();
  });

  it("stops with a popup left open in a hidden view", () => {
    const stop = vi.fn();
    render(
      <Harness stop={stop}>
        <section className="view" hidden>
          <div className="pop slash-menu" />
        </section>
      </Harness>,
    );
    esc();
    expect(stop).toHaveBeenCalledOnce();
  });

  it("does nothing while the view is hidden or left for another", () => {
    const stop = vi.fn();
    const { container, rerender } = render(<Harness stop={stop} hidden />);
    esc();
    rerender(<Harness stop={stop} />);
    container.querySelector(".view")!.classList.add("staged");
    esc();
    expect(stop).not.toHaveBeenCalled();
  });
});

it("useStoppedTurn holds until the turn ends or another starts", () => {
  const { result, rerender } = renderHook(
    ({ running, turn }) => useStoppedTurn(running, turn),
    { initialProps: { running: true, turn: "a" } },
  );
  const mark = (on: boolean) => act(() => result.current[1](on));
  mark(true);
  expect(result.current[0]).toBe(true);
  mark(false);
  expect(result.current[0]).toBe(false);
  mark(true);
  rerender({ running: true, turn: "b" });
  expect(result.current[0]).toBe(false);
  mark(true);
  rerender({ running: false, turn: "b" });
  rerender({ running: true, turn: "b" });
  expect(result.current[0]).toBe(false);
});
