import { fireEvent, render } from "@testing-library/react";
import { useRef } from "react";
import { describe, expect, it, vi } from "vitest";

import { useShiftTabMode } from "./useShiftTabMode";

function Harness({
  toggle,
  hidden = false,
}: {
  toggle: () => boolean;
  hidden?: boolean;
}) {
  const dock = useRef<HTMLTextAreaElement>(null);
  useShiftTabMode(dock, toggle);
  return (
    <>
      <section className="view" hidden={hidden}>
        <button type="button">In the view</button>
        {/* The composer's field: its own handler switches and takes the key. */}
        <textarea
          aria-label="Composer"
          ref={dock}
          onKeyDown={(e) => {
            if (e.key === "Tab" && e.shiftKey && toggle()) e.preventDefault();
          }}
        />
      </section>
      <section className="view">
        <button type="button">On a page</button>
      </section>
    </>
  );
}

const shiftTab = (target: Element = document.body, extra = {}) =>
  fireEvent.keyDown(target, { key: "Tab", shiftKey: true, ...extra });

describe("useShiftTabMode", () => {
  it("switches with the focus on nothing", () => {
    const toggle = vi.fn(() => true);
    render(<Harness toggle={toggle} />);
    // Taken: the focus does not move back.
    expect(shiftTab()).toBe(false);
    expect(toggle).toHaveBeenCalledOnce();
  });

  it("switches once from the composer's field", () => {
    const toggle = vi.fn(() => true);
    const { getByLabelText } = render(<Harness toggle={toggle} />);
    const field = getByLabelText("Composer");
    field.focus();
    expect(shiftTab(field)).toBe(false);
    expect(toggle).toHaveBeenCalledOnce();
  });

  it("leaves the key alone with nothing to switch to", () => {
    const toggle = vi.fn(() => false);
    render(<Harness toggle={toggle} />);
    expect(shiftTab()).toBe(true);
    expect(toggle).toHaveBeenCalledOnce();
  });

  it("does nothing while the view is hidden under a page such as Settings", () => {
    const toggle = vi.fn(() => true);
    render(<Harness toggle={toggle} hidden />);
    expect(shiftTab()).toBe(true);
    expect(toggle).not.toHaveBeenCalled();
  });

  it("leaves focused controls, modals, composition and other modifiers alone", () => {
    const toggle = vi.fn(() => true);
    const { getByText } = render(<Harness toggle={toggle} />);
    for (const name of ["In the view", "On a page"]) {
      const button = getByText(name);
      button.focus();
      expect(shiftTab(button)).toBe(true);
      button.blur();
    }
    expect(shiftTab(document.body, { ctrlKey: true })).toBe(true);
    expect(shiftTab(document.body, { isComposing: true })).toBe(true);
    for (const [name, value] of [
      ["aria-modal", "true"],
      ["role", "dialog"],
      ["role", "alertdialog"],
      ["role", "menu"],
    ]) {
      const popup = document.createElement("div");
      popup.setAttribute(name, value);
      document.body.append(popup);
      expect(shiftTab()).toBe(true);
      popup.remove();
    }
    expect(toggle).not.toHaveBeenCalled();
  });

  it("switches once while the key is held", () => {
    const toggle = vi.fn(() => true);
    render(<Harness toggle={toggle} />);
    expect(shiftTab()).toBe(false);
    expect(shiftTab(document.body, { repeat: true })).toBe(false);
    expect(shiftTab(document.body, { repeat: true })).toBe(false);
    expect(toggle).toHaveBeenCalledOnce();
  });
});
