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

describe("useDiffPanel's files card", () => {
  const wt = (repo: string) => ({
    repoId: `id-${repo}`,
    repo,
    branch: "b",
    path: `/w/${repo}`,
    baseRef: "master",
  });
  let shown: boolean;
  const show = vi.fn((o: boolean) => {
    shown = o;
  });

  async function mountCards(open: boolean) {
    shown = open;
    show.mockClear();
    vi.mocked(api.getSession).mockReset();
    vi.mocked(api.getSession).mockResolvedValue({
      worktrees: [wt("dev/a"), wt("dev/b")],
    } as unknown as Awaited<ReturnType<typeof api.getSession>>);
    const view = renderHook(() =>
      useDiffPanel({
        sessionId: "s1",
        sessionRepos: [],
        warm: true,
        touches: "0",
        turnOpen: false,
        open: shown,
        show,
      }),
    );
    // The worktrees read.
    await act(async () => {});
    expect(view.result.current.panel.worktrees).toHaveLength(2);
    return view;
  }

  function card() {
    const b = document.createElement("button");
    document.body.append(b);
    return b;
  }

  afterEach(() => {
    document.body.replaceChildren();
  });

  it("opens the closed panel on its repository", async () => {
    const { result, rerender } = await mountCards(false);
    act(() => result.current.openDiff("dev/b", card()));
    rerender();
    expect(show).toHaveBeenLastCalledWith(true);
    expect(result.current.panel.repoId).toBe("id-dev/b");
  });

  it("closes the open panel showing its repository, the focus on it", async () => {
    const { result, rerender } = await mountCards(false);
    act(() => result.current.openDiff("dev/b", card()));
    rerender();
    const b = card();
    act(() => result.current.openDiff("dev/b", b));
    expect(show).toHaveBeenLastCalledWith(false);
    expect(document.activeElement).toBe(b);
  });

  it("closes the panel showing its first repository unpicked", async () => {
    const { result } = await mountCards(true);
    act(() => result.current.openDiff("dev/a", card()));
    expect(show).toHaveBeenCalledExactlyOnceWith(false);
  });

  it("closes the open panel whose worktrees read failed", async () => {
    shown = true;
    show.mockClear();
    vi.mocked(api.getSession).mockReset();
    vi.mocked(api.getSession).mockRejectedValue(new Error("down"));
    const { result } = renderHook(() =>
      useDiffPanel({
        sessionId: "s1",
        sessionRepos: [],
        warm: true,
        touches: "0",
        turnOpen: false,
        open: shown,
        show,
      }),
    );
    await act(async () => {});
    expect(result.current.panel.worktreesError).toBeDefined();
    act(() => result.current.openDiff("dev/a", card()));
    expect(show).toHaveBeenCalledExactlyOnceWith(false);
  });

  it("closes the open panel when its repository is still not listed", async () => {
    const { result, rerender } = await mountCards(true);
    act(() => result.current.openDiff("dev/gone", card()));
    // The read the click asked for lacks it too.
    await act(async () => {});
    rerender();
    expect(show).toHaveBeenLastCalledWith(true);
    act(() => result.current.openDiff("dev/gone", card()));
    expect(show).toHaveBeenLastCalledWith(false);
  });

  it("moves the open panel showing another repository to its own", async () => {
    const { result, rerender } = await mountCards(true);
    act(() => result.current.openDiff("dev/b", card()));
    rerender();
    expect(show).toHaveBeenCalledExactlyOnceWith(true);
    expect(result.current.panel.repoId).toBe("id-dev/b");
  });
});
