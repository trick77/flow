import { isSearchShortcut } from "./shortcut";

function key(init: KeyboardEventInit, target?: Element): KeyboardEvent {
  const e = new KeyboardEvent("keydown", init);
  if (target) Object.defineProperty(e, "target", { value: target });
  return e;
}

describe("search shortcut", () => {
  it("takes Cmd+K and, off macOS, Ctrl+K, nothing else", () => {
    expect(isSearchShortcut(key({ key: "k", metaKey: true }), false)).toBe(
      true,
    );
    expect(isSearchShortcut(key({ key: "K", ctrlKey: true }), false)).toBe(
      true,
    );
    expect(isSearchShortcut(key({ key: "k" }), false)).toBe(false);
    expect(isSearchShortcut(key({ key: "k", ctrlKey: true }), true)).toBe(
      false,
    );
  });

  it("leaves Ctrl+K in the terminal to the shell", () => {
    const screen = document.createElement("div");
    screen.className = "tdr-screen";
    const inner = document.createElement("textarea");
    screen.append(inner);
    expect(
      isSearchShortcut(key({ key: "k", ctrlKey: true }, inner), false),
    ).toBe(false);
  });
});
