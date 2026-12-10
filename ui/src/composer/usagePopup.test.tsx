import { act, fireEvent, render, screen } from "@testing-library/react";

import { useUsagePopup } from "./usagePopup";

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
  it("is capped to the room above the composer", () => {
    // 300 - 48 - 14 (the room's gap) - 8 (the popover's gap).
    expect(openPopover().style.maxHeight).toBe("230px");
  });

  it("keeps its CSS height where the room is larger", () => {
    composerTop = 640;
    expect(openPopover().style.maxHeight).toBe("");
  });

  it("never drops below a usable height", () => {
    composerTop = 100;
    expect(openPopover().style.maxHeight).toBe("120px");
  });

  it("fits again as the composer grows or the window resizes", () => {
    const d = openPopover();
    composerTop = 200;
    act(() => observers.forEach((o) => o.fit()));
    expect(d.style.maxHeight).toBe("130px");
    composerTop = 300;
    act(() => {
      window.dispatchEvent(new Event("resize"));
    });
    expect(d.style.maxHeight).toBe("230px");
  });

  it("stops watching once closed", () => {
    openPopover();
    expect(observers).toHaveLength(1);
    fireEvent.click(screen.getByRole("button", { name: "cost" }));
    expect(screen.queryByRole("dialog")).toBeNull();
    expect(observers[0].disconnected).toBe(true);
  });
});
