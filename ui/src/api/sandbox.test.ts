import { sandboxStartable } from "./sandbox";

describe("sandbox state for the controls", () => {
  it("offers a start only when nothing runs and the sandbox is down", () => {
    expect(sandboxStartable({ state: "stopped" })).toBe(true);
    expect(sandboxStartable({ state: "stopped", busy: true })).toBe(false);
    expect(sandboxStartable({ state: "warm" })).toBe(false);
  });
});
