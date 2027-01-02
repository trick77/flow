import { act, renderHook, waitFor } from "@testing-library/react";

import * as api from "../api";
import type {
  SessionRoleEntry,
  SessionRoles,
  SessionSummary,
} from "../api/types.gen";
import { RETRY_MAX_MS, retryDelay } from "../preview/usePreviews";
import { useSessionRoles } from "./useSessionRoles";

vi.mock("../api", { spy: true });

const ses = (over: Partial<SessionSummary>): SessionSummary => ({
  id: "build",
  projectId: "p",
  title: "First",
  titlePending: false,
  provider: "claude",
  model: "claude-opus-5-5",
  mode: "auto",
  status: "idle",
  unseen: false,
  repos: [],
  branch: "b",
  backgroundTasks: 0,
  lastActivityAt: "2026-12-05T08:00:00Z",
  createdAt: "2026-12-04T08:00:00Z",
  ...over,
});
const build = ses({
  role: "orchestrator",
  composition: "orchestrated",
  fromSpec: true,
  specId: "spec",
});
const reader = (over: Partial<SessionSummary> = {}) =>
  ses({
    id: "r1",
    parentId: "spec",
    reviewRole: "plan-reviewer",
    model: "deepseek-flash",
    ...over,
  });

// roles is an answer, told apart by its one role's model.
const roles = (model: string): SessionRoleEntry[] => [
  { name: "orchestrator", provider: "claude", model, runs: "self" },
];

describe("useSessionRoles", () => {
  const read = vi.mocked(api.getSessionRoles);
  // The reads asked for, each answered by hand.
  let asked: {
    id: string;
    answer: (model: string) => Promise<void>;
    fail: (err?: Error) => Promise<void>;
  }[] = [];

  beforeEach(() => {
    asked = [];
    read.mockReset().mockImplementation((id) => {
      let resolve!: (r: SessionRoles) => void;
      let reject!: (err: Error) => void;
      const promise = new Promise<SessionRoles>((ok, no) => {
        resolve = ok;
        reject = no;
      });
      asked.push({
        id,
        answer: (model) =>
          act(async () => {
            resolve({ roles: roles(model) });
            await promise;
          }),
        fail: (err = new Error("down")) =>
          act(async () => {
            reject(err);
            await promise.catch(() => {});
          }),
      });
      return promise;
    });
  });

  interface Props {
    session: SessionSummary;
    sessions: readonly SessionSummary[];
    ends: number;
  }
  const open = (over: Partial<Props> = {}) => {
    const first: Props = { session: build, sessions: [build], ends: 0 };
    // What each render showed, in order.
    const shown: (readonly SessionRoleEntry[] | undefined)[] = [];
    let props = { ...first, ...over };
    const { rerender, unmount } = renderHook(
      (p: Props) => {
        const out = useSessionRoles(p.session, p.sessions, p.ends);
        shown.push(out);
        return out;
      },
      { initialProps: props },
    );
    return {
      shown,
      unmount,
      now: () => shown[shown.length - 1],
      set: (next: Partial<Props>) => {
        props = { ...props, ...next };
        rerender(props);
      },
    };
  };

  it("drops an older answer that arrives after a newer one", async () => {
    const view = open();
    expect(view.now()).toBeUndefined();
    view.set({ ends: 1 });
    await asked[1].answer("newer");
    await asked[0].answer("older");
    expect(view.now()).toEqual(roles("newer"));
  });

  it("never shows another session's list", async () => {
    const view = open();
    await asked[0].answer("mine");
    const before = view.shown.length;
    view.set({ session: { ...build, id: "other" } });
    expect(asked[1].id).toBe("other");
    expect(view.shown.slice(before).every((r) => r === undefined)).toBe(true);
    await asked[1].answer("theirs");
    expect(view.now()).toEqual(roles("theirs"));
  });

  it("keeps the list over a failed read", async () => {
    const view = open();
    await asked[0].answer("mine");
    view.set({ ends: 1 });
    await asked[1].fail();
    expect(view.now()).toEqual(roles("mine"));
  });

  describe("after a failed read", () => {
    beforeEach(() => vi.useFakeTimers());
    afterEach(() => vi.useRealTimers());
    const pass = (ms: number) => act(() => vi.advanceTimersByTimeAsync(ms));

    it("reads again with a growing delay until an answer is in", async () => {
      const view = open();
      await asked[0].fail();
      await pass(retryDelay(1) - 1);
      expect(asked).toHaveLength(1);
      await pass(1);
      expect(asked).toHaveLength(2);
      await asked[1].fail();
      await pass(retryDelay(2) - 1);
      expect(asked).toHaveLength(2);
      await pass(1);
      expect(view.now()).toBeUndefined();
      await asked[2].answer("late");
      expect(view.now()).toEqual(roles("late"));
      await pass(2 * RETRY_MAX_MS);
      expect(asked).toHaveLength(3);
    });

    it.each([
      ["waiting for the next", true],
      ["still out", false],
    ])("stops with the view, a read %s", async (_, failed) => {
      const view = open();
      if (failed) await asked[0].fail();
      view.unmount();
      if (!failed) await asked[0].fail();
      await pass(2 * RETRY_MAX_MS);
      expect(asked).toHaveLength(1);
    });

    it("stops for the session left", async () => {
      const view = open();
      await asked[0].fail();
      view.set({ session: { ...build, id: "other" } });
      await pass(2 * RETRY_MAX_MS);
      expect(asked.map((a) => a.id)).toEqual(["build", "other"]);
    });

    it("gives up on a session that is gone", async () => {
      open();
      await asked[0].fail(new api.ApiError("not_found", 404));
      await pass(2 * RETRY_MAX_MS);
      expect(asked).toHaveLength(1);
    });
  });

  it.each<[string, Partial<Props>]>([
    ["a turn ended", { ends: 1 }],
    ["another model", { session: { ...build, model: "claude-fable-5-2" } }],
    ["another effort", { session: { ...build, effort: "max" } }],
    [
      "another composition",
      { session: { ...build, composition: "orchestrated-mimo" } },
    ],
    [
      "a reader of its spec more",
      { sessions: [build, reader(), reader({ id: "r2" })] },
    ],
    ["a reader gone", { sessions: [build] }],
    [
      "a reader on another model",
      { sessions: [build, reader({ model: "mimo" })] },
    ],
    [
      "a reader of its own",
      { sessions: [build, reader(), reader({ id: "r2", parentId: "build" })] },
    ],
    [
      "a reader of a revision",
      {
        sessions: [
          build,
          reader(),
          ses({ id: "rev", kind: "spec", revisionOf: "build" }),
          reader({ id: "r2", parentId: "rev" }),
        ],
      },
    ],
  ])("reads again after %s", async (_, next) => {
    const view = open({ sessions: [build, reader()] });
    await asked[0].answer("before");
    view.set(next);
    await waitFor(() => expect(asked).toHaveLength(2));
    await asked[1].answer("after");
    expect(view.now()).toEqual(roles("after"));
  });

  it("asks nothing for what does not change the answer", () => {
    const view = open({ sessions: [build, reader(), reader({ id: "r2" })] });
    view.set({
      session: { ...build, title: "Renamed", status: "working" },
      sessions: [
        reader({ id: "r2", status: "working" }),
        reader(),
        build,
        reader({ id: "r3", parentId: "another-spec" }),
      ],
    });
    expect(asked).toHaveLength(1);
  });

  it("asks nothing for a session that is not orchestrated", () => {
    const view = open({ session: ses({ fromSpec: true }) });
    view.set({ ends: 1 });
    expect(view.now()).toBeUndefined();
    expect(read).not.toHaveBeenCalled();
  });
});
