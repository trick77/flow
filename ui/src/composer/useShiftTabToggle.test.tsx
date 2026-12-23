import { fireEvent, render } from "@testing-library/react";
import { useRef } from "react";
import { describe, expect, it, vi } from "vitest";

import { useShiftTabToggle } from "./useShiftTabToggle";

function Harness({
  toggle,
  hidden = false,
}: {
  toggle: () => boolean;
  hidden?: boolean;
}) {
  const dock = useRef<HTMLTextAreaElement>(null);
  useShiftTabToggle(dock, toggle);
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

describe("useShiftTabToggle", () => {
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

  it("does nothing while the view is hidden under a page such as Settings", () => {
    const toggle = vi.fn(() => true);
    render(<Harness toggle={toggle} hidden />);
    expect(shiftTab()).toBe(true);
    expect(toggle).not.toHaveBeenCalled();
  });

  it("does nothing in a view left for another, nor in one not shown whole", () => {
    const toggle = vi.fn(() => true);
    const { container } = render(<Harness toggle={toggle} />);
    const view = container.querySelector(".view")!;
    const states: [() => void, () => void][] = [
      [
        () => container.setAttribute("inert", ""),
        () => container.removeAttribute("inert"),
      ],
      ...["staged", "filling"].map((name): [() => void, () => void] => [
        () => view.classList.add(name),
        () => view.classList.remove(name),
      ]),
    ];
    for (const [on, off] of states) {
      on();
      expect(shiftTab()).toBe(true);
      expect(toggle).not.toHaveBeenCalled();
      off();
      expect(shiftTab()).toBe(false);
      expect(toggle).toHaveBeenCalledOnce();
      toggle.mockClear();
    }
  });
});
