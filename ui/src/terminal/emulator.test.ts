import { waitFor } from "@testing-library/react";
import { Terminal as XTerm } from "@xterm/xterm";

import { createXterm } from "./emulator";

// jsdom lays nothing out, so this checks the wiring, not the drawing: xterm
// mounts, takes bytes and input, reports no size while it has none.
describe("createXterm", () => {
  beforeEach(() => {
    // jsdom has no matchMedia (xterm watches the device pixel ratio with it).
    vi.stubGlobal("matchMedia", () => ({
      matches: false,
      addListener: () => {},
      removeListener: () => {},
      addEventListener: () => {},
      removeEventListener: () => {},
    }));
  });

  afterEach(() => {
    vi.unstubAllGlobals();
  });

  it("mounts xterm, pastes with Ctrl+Shift+V and leaves Ctrl+C to the shell", async () => {
    const readText = vi.fn(() => Promise.resolve("pasted"));
    const writeText = vi.fn(() => Promise.resolve());
    Object.defineProperty(navigator, "clipboard", {
      value: { readText, writeText },
      configurable: true,
    });
    const el = document.createElement("div");
    document.body.appendChild(el);
    const emu = createXterm(el);
    expect(el.querySelector(".xterm")).not.toBeNull();
    expect(emu.fit()).toBeNull();
    const got: string[] = [];
    emu.onData((d) => got.push(d));
    const area = el.querySelector("textarea");
    expect(area).not.toBeNull();
    const key = (k: string, shift: boolean) =>
      area!.dispatchEvent(
        new KeyboardEvent("keydown", {
          key: k,
          ctrlKey: true,
          shiftKey: shift,
          bubbles: true,
          cancelable: true,
        }),
      );
    // Cancelled: the browser's own paste would reach xterm a second time.
    expect(key("V", true)).toBe(false);
    await waitFor(() => expect(got.join("")).toContain("pasted"));
    key("C", true); // nothing selected: no copy
    expect(writeText).not.toHaveBeenCalled();
    key("x", true);
    emu.dispose();
    el.remove();
    Reflect.deleteProperty(navigator, "clipboard");
  });

  it("copies the selection over plain HTTP, where the Clipboard API is missing", () => {
    vi.spyOn(XTerm.prototype, "hasSelection").mockReturnValue(true);
    vi.spyOn(XTerm.prototype, "getSelection").mockReturnValue("go test ./...");
    let copied: string | undefined;
    Object.defineProperty(document, "execCommand", {
      value: () => {
        // The hidden field copyText selects.
        copied =
          document.querySelector<HTMLTextAreaElement>(
            "textarea[readonly]",
          )?.value;
        return true;
      },
      configurable: true,
      writable: true,
    });
    const el = document.createElement("div");
    document.body.appendChild(el);
    const emu = createXterm(el);
    el.querySelector("textarea")!.dispatchEvent(
      new KeyboardEvent("keydown", {
        key: "C",
        ctrlKey: true,
        shiftKey: true,
        bubbles: true,
        cancelable: true,
      }),
    );
    expect(copied).toBe("go test ./...");
    emu.dispose();
    el.remove();
    Reflect.deleteProperty(document, "execCommand");
    vi.restoreAllMocks();
  });
});
