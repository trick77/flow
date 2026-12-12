import { act, renderHook } from "@testing-library/react";

import * as api from "../api";
import { TOUCH_MS, useDiffPanel } from "./diffPanel";

vi.mock("../api", { spy: true });

interface Props {
  touches: number;
  open: boolean;
}

// reads counts the worktree reads: each refresh asks for one.
const reads = () => vi.mocked(api.getSession).mock.calls.length;

function mount(open = true) {
  return renderHook(
    (p: Props) =>
      useDiffPanel({
        sessionId: "s1",
        sessionRepos: [],
        warm: true,
        touches: String(p.touches),
        viewShown: true,
        turnOpen: true,
        terminalOpen: false,
        open: p.open,
        show: () => {},
      }),
    { initialProps: { touches: 0, open } },
  );
}

describe("useDiffPanel reads again by itself", () => {
  beforeEach(() => {
    vi.useFakeTimers();
    vi.mocked(api.getSession).mockReset();
    vi.mocked(api.getSession).mockReturnValue(new Promise(() => {}));
  });
  afterEach(() => {
    vi.useRealTimers();
  });

  it("once per window for the calls that changed files, at its end", () => {
    const { rerender } = mount();
    const base = reads();
    rerender({ touches: 1, open: true });
    rerender({ touches: 2, open: true });
    act(() => vi.advanceTimersByTime(TOUCH_MS - 1));
    expect(reads()).toBe(base);
    act(() => vi.advanceTimersByTime(1));
    expect(reads()).toBe(base + 1);
  });

  it("not while the panel is closed", () => {
    const { rerender } = mount(false);
    const base = reads();
    rerender({ touches: 1, open: false });
    act(() => vi.advanceTimersByTime(TOUCH_MS));
    expect(reads()).toBe(base);
    // Open, the same call reads: the closed case could have.
    rerender({ touches: 2, open: true });
    act(() => vi.advanceTimersByTime(TOUCH_MS));
    expect(reads()).toBe(base + 1);
  });
});
