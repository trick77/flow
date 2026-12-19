import { isComposingKey } from "./composingKey";

describe("isComposingKey", () => {
  const key = (init: KeyboardEventInit) =>
    isComposingKey(new KeyboardEvent("keydown", { key: "Enter", ...init }));

  it("knows a key of the input method by the event or by Safari's keyCode 229", () => {
    expect(key({ isComposing: true })).toBe(true);
    expect(key({ keyCode: 229 })).toBe(true);
    expect(key({ keyCode: 13 })).toBe(false);
  });
});
