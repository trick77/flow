import {
  sandboxBusy,
  sandboxDot,
  sandboxStale,
  sandboxStartable,
} from "./sandbox";
import { SANDBOX_STATE_VALUES } from "./types.gen";

describe("sandbox state for the controls", () => {
  it("reads busy only when the server says so", () => {
    expect(sandboxBusy(undefined)).toBe(false);
    expect(sandboxBusy({})).toBe(false);
    expect(sandboxBusy({ busy: true })).toBe(true);
  });

  it("calls setup and stopping without busy left behind", () => {
    expect(sandboxStale({ state: "setup" })).toBe(true);
    expect(sandboxStale({ state: "stopping" })).toBe(true);
    expect(sandboxStale({ state: "setup", busy: true })).toBe(false);
    expect(sandboxStale({ state: "failed" })).toBe(false);
    expect(sandboxStale(undefined)).toBe(false);
  });

  it("offers a start only when nothing runs and the sandbox is down", () => {
    expect(sandboxStartable(undefined)).toBe(true);
    for (const state of [
      "none",
      "stopped",
      "failed",
      "setup",
      "stopping",
    ] as const) {
      expect(sandboxStartable({ state })).toBe(true);
      expect(sandboxStartable({ state, busy: true })).toBe(false);
    }
    expect(sandboxStartable({ state: "warm" })).toBe(false);
    expect(sandboxStartable({ state: "deleting" })).toBe(false);
  });
});

describe("sandboxDot", () => {
  it("colours each state as the project card does", () => {
    expect(
      Object.fromEntries(
        SANDBOX_STATE_VALUES.map((state) => [state, sandboxDot({ state })]),
      ),
    ).toEqual({
      none: "down",
      // Setup or stopping with nothing running did not finish.
      setup: "failed",
      warm: "warm",
      stopping: "failed",
      stopped: "down",
      failed: "failed",
      deleting: "busy",
    });
  });

  it("shows any state as in progress while an operation runs", () => {
    expect(
      Object.fromEntries(
        SANDBOX_STATE_VALUES.map((state) => [
          state,
          sandboxDot({ state, busy: true }),
        ]),
      ),
    ).toEqual(Object.fromEntries(SANDBOX_STATE_VALUES.map((s) => [s, "busy"])));
  });
});
