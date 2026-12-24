import { fireEvent, render, screen } from "@testing-library/react";
import { useRef } from "react";
import { describe, expect, it, vi } from "vitest";

import { useEscapeClose } from "./useEscapeClose";

function Popup({ close, hidden }: { close?: () => void; hidden?: boolean }) {
  const root = useRef<HTMLDivElement>(null);
  useEscapeClose(root, close);
  return (
    <section hidden={hidden}>
      <div ref={root} />
      <input aria-label="Takes it" onKeyDown={(e) => e.preventDefault()} />
    </section>
  );
}

const esc = (el: Element = document.body, extra = {}) =>
  fireEvent.keyDown(el, { key: "Escape", ...extra });

describe("useEscapeClose", () => {
  it("closes with the focus on nothing and takes the key", () => {
    const close = vi.fn();
    render(<Popup close={close} />);
    expect(esc()).toBe(false);
    expect(close).toHaveBeenCalledOnce();
  });

  it("leaves a key taken, held or pressed while hidden or closed", () => {
    const close = vi.fn();
    const { rerender } = render(<Popup close={close} />);
    esc(screen.getByLabelText("Takes it"));
    esc(document.body, { repeat: true });
    rerender(<Popup close={close} hidden />);
    expect(esc()).toBe(true);
    rerender(<Popup />);
    expect(esc()).toBe(true);
    expect(close).not.toHaveBeenCalled();
  });
});
