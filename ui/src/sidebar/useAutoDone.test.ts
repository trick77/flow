import { renderHook } from "@testing-library/react";

import type { SessionSummary } from "../api/types.gen";
import { useAutoDone } from "./useAutoDone";

const at = "2026-12-23T10:00:00Z";
const s = (id: string, over: Partial<SessionSummary> = {}): SessionSummary =>
  ({
    id,
    projectId: "p",
    title: id,
    status: "done",
    unseen: false,
    repos: ["a"],
    branch: "b",
    backgroundTasks: 0,
    lastActivityAt: at,
    createdAt: at,
    ...over,
  }) as SessionSummary;
const out = (id: string, over: Partial<SessionSummary> = {}) =>
  s(id, {
    course: { steps: [{ id: "merge", state: "done", round: 1 }] },
    ...over,
  });

function setup(sessions: SessionSummary[], selected?: string) {
  const tidy = vi.fn((id: string) => id !== "");
  const view = renderHook(
    (p: { sessions: SessionSummary[]; selectedId?: string }) =>
      useAutoDone(p.sessions, p.selectedId, tidy),
    { initialProps: { sessions, selectedId: selected } },
  );
  const go = (selectedId: string, list = sessions) =>
    view.rerender({ sessions: list, selectedId });
  return { tidy, go };
}

describe("useAutoDone", () => {
  beforeEach(() => window.localStorage.clear());

  it("tidies a shipped session once the owner goes on to another", () => {
    const { tidy, go } = setup([out("a"), s("b")], "a");
    expect(tidy).not.toHaveBeenCalled();
    go("b");
    expect(tidy.mock.calls).toEqual([["a"]]);
    // One that is not out stays.
    go("a");
    expect(tidy).toHaveBeenCalledTimes(1);
  });

  it("waits while the owner reads a session it started, or picks one not listed yet", () => {
    const list = [out("a"), s("k", { parentId: "a" }), s("b")];
    const { tidy, go } = setup(list, "a");
    go("k");
    go("a");
    go("new");
    expect(tidy).not.toHaveBeenCalled();
    go("new", [...list, s("new")]);
    expect(tidy.mock.calls).toEqual([["a"]]);
  });

  it("leaves one the owner took back until it worked again, over a reload too", () => {
    const list = [out("a"), s("b")];
    const first = setup(list, "a");
    first.go("b");
    expect(first.tidy).toHaveBeenCalledTimes(1);

    const { tidy, go } = setup(list, "a");
    go("b");
    expect(tidy).not.toHaveBeenCalled();
    const later = [
      out("a", { lastActivityAt: "2026-12-23T11:00:00Z" }),
      s("b"),
    ];
    go("a", later);
    go("b", later);
    expect(tidy.mock.calls).toEqual([["a"]]);
  });

  it("tries again when it could not tidy", () => {
    const { tidy, go } = setup([out("a"), s("b")], "a");
    tidy.mockReturnValueOnce(false);
    go("b");
    go("a");
    go("b");
    expect(tidy).toHaveBeenCalledTimes(2);
  });
});
