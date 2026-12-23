import { act, renderHook } from "@testing-library/react";

import * as api from "../api";
import type { Session, Worktree } from "../api/types.gen";
import {
  TOUCH_MS,
  useDetailReadState,
  useDiffPanel,
  warmDetail,
} from "./diffPanel";
import { forgetReads } from "./lastRead";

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

describe("useDiffPanel's last worktrees", () => {
  const wt = (repo: string): Worktree => ({
    repoId: `id-${repo}`,
    repo,
    branch: "b",
    path: `/w/${repo}`,
    baseRef: "master",
  });
  const answer = (...repos: string[]) =>
    ({ worktrees: repos.map(wt) }) as Session;
  const settled = () => act(async () => {});

  // open mounts a panel and records its worktrees in every render.
  function open(sessionId = "s1") {
    const seen: (Worktree[] | undefined)[] = [];
    const view = renderHook(() => {
      const { panel } = useDiffPanel({
        sessionId,
        sessionRepos: [],
        warm: true,
        touches: "0",
        turnOpen: false,
        open: true,
        show: () => {},
      });
      const read = useDetailReadState(sessionId);
      seen.push(panel.worktrees);
      return { panel, read };
    });
    return { ...view, seen };
  }

  beforeEach(() => {
    vi.mocked(api.getSession).mockReset();
    vi.mocked(api.getSession).mockImplementation(async () => answer("dev/a"));
  });

  it("show in the next view's first render, which reads again", async () => {
    const first = open();
    expect(first.seen[0]).toBeUndefined();
    expect(first.result.current.read).toBe("reading");
    await settled();
    expect(first.result.current.read).toBe("answered");
    const held = first.result.current.panel.worktrees;
    first.unmount();

    const next = open();
    expect(next.seen[0]).toBe(held);
    expect(held).toEqual([wt("dev/a")]);
    expect(reads()).toBe(2);
    await settled();
    expect(new Set(next.seen)).toEqual(new Set([held]));
    expect(next.result.current.panel.worktrees).toBe(held);
    vi.mocked(api.getSession).mockImplementation(async () => answer("dev/b"));
    act(() => next.result.current.panel.onRefresh());
    await settled();
    expect(next.result.current.panel.worktrees).toEqual([wt("dev/b")]);
  });

  it("are read ahead, per session", async () => {
    warmDetail("s1");
    warmDetail("s1");
    await settled();
    expect(reads()).toBe(1);
    expect(open().seen[0]).toEqual([wt("dev/a")]);
    expect(reads()).toBe(2);
    expect(open("s2").seen[0]).toBeUndefined();
    await settled();
  });

  it("reach a view mounted before a read ahead answered", async () => {
    let respond!: (s: Session) => void;
    vi.mocked(api.getSession)
      .mockReturnValueOnce(new Promise((r) => (respond = r)))
      // The view's own read never answers.
      .mockReturnValue(new Promise(() => {}));
    warmDetail("s1");
    const { result } = open();
    expect(reads()).toBe(2);
    expect(result.current.panel.worktrees).toBeUndefined();
    respond(answer("dev/a"));
    await settled();
    expect(result.current.panel.worktrees).toEqual([wt("dev/a")]);
  });

  it("are failed while none are held", async () => {
    vi.mocked(api.getSession).mockRejectedValueOnce(new Error("down"));
    const { result } = open();
    await settled();
    expect(result.current.read).toBe("failed");
    expect(result.current.panel.worktreesError).toBe("internal");
    act(() => result.current.panel.onRefresh());
    await settled();
    expect(result.current.read).toBe("answered");
  });

  it("go with their session, a read on its way too", async () => {
    const first = open();
    await settled();
    let respond!: (s: Session) => void;
    vi.mocked(api.getSession).mockReturnValueOnce(
      new Promise((r) => (respond = r)),
    );
    act(() => first.result.current.panel.onRefresh());
    act(() => forgetReads("s1"));
    await act(async () => respond(answer("dev/b")));
    expect(first.result.current.panel.worktrees).toEqual([wt("dev/b")]);
    expect(first.result.current.read).toBe("reading");
    first.unmount();
    expect(open().seen[0]).toBeUndefined();
    await settled();
  });
});
