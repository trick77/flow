import { act, renderHook, waitFor } from "@testing-library/react";

import * as api from "../api";
import type {
  SessionStatus,
  SessionSummary,
  SessionUsage,
  TokenUsage,
} from "../api/types.gen";
import { useRunUsage } from "./useRunUsage";

vi.mock("../api", { spy: true });

const tokens: TokenUsage = {
  inputTokens: 0,
  outputTokens: 0,
  cacheReadTokens: 0,
  cacheWriteTokens: 0,
};

const usage = (turns: number, costUsd: number): SessionUsage => ({
  sessionId: "s1",
  provider: "claude",
  totals: { turns, unreportedTurns: 0, durationMs: 0, usage: tokens, costUsd },
  models: [],
  helpers: { calls: 0, inputTokens: 0, outputTokens: 0 },
  started: [],
  linked: [],
  turns: [],
});

const child = (id: string, status: SessionStatus): SessionSummary => ({
  id,
  parentId: "s1",
  projectId: "p",
  title: id,
  titlePending: false,
  provider: "claude",
  model: "child-model",
  mode: "auto",
  status,
  unseen: false,
  repos: ["flow"],
  branch: "b",
  backgroundTasks: 0,
  lastActivityAt: "2026-12-19T13:00:00Z",
  createdAt: "2026-12-19T13:00:00Z",
});

const calls = () => vi.mocked(api.getSessionUsage).mock.calls.length;

describe("useRunUsage", () => {
  beforeEach(() => {
    vi.mocked(api.getSessionUsage).mockReset();
  });

  it("reads on mount with turns on", async () => {
    vi.mocked(api.getSessionUsage).mockResolvedValue(usage(1, 1.5));
    const { result } = renderHook(() => useRunUsage("s1", 0, false, []));
    await waitFor(() => expect(result.current.usage?.totals.costUsd).toBe(1.5));
    expect(api.getSessionUsage).toHaveBeenCalledWith("s1", { turns: true });
    expect(calls()).toBe(1);
    expect(result.current.stale).toBe(false);
    expect(result.current.failed).toBe(false);
  });

  it("reads again after an own turn ends and shows the new figure", async () => {
    vi.useFakeTimers();
    try {
      vi.mocked(api.getSessionUsage)
        .mockResolvedValueOnce(usage(1, 1))
        .mockResolvedValue(usage(2, 2));
      const { result, rerender } = renderHook(
        ({ ends }: { ends: number }) => useRunUsage("s1", ends, false, []),
        { initialProps: { ends: 0 } },
      );
      await act(async () => {
        await vi.advanceTimersByTimeAsync(0);
      });
      expect(result.current.usage?.totals.costUsd).toBe(1);
      expect(calls()).toBe(1);
      expect(vi.getTimerCount()).toBe(0);

      rerender({ ends: 1 });
      await act(async () => {
        await vi.advanceTimersByTimeAsync(0);
      });
      expect(result.current.usage?.totals.costUsd).toBe(2);
      expect(calls()).toBe(2);
      // The read that just finished left one retry; step to it.
      await act(async () => {
        await vi.advanceTimersByTimeAsync(1499);
      });
      expect(calls()).toBe(2);
      await act(async () => {
        await vi.advanceTimersByTimeAsync(1);
      });
      expect(calls()).toBe(3);
      expect(vi.getTimerCount()).toBe(0);
      expect(api.getSessionUsage).toHaveBeenLastCalledWith("s1", {
        turns: true,
      });
    } finally {
      vi.useRealTimers();
    }
  });

  it("reads again when a started session leaves working", async () => {
    vi.useFakeTimers();
    try {
      vi.mocked(api.getSessionUsage)
        .mockResolvedValueOnce(usage(1, 1))
        .mockResolvedValue(usage(1, 3));
      const working = [child("c1", "working")];
      const { result, rerender } = renderHook(
        ({ started }: { started: SessionSummary[] }) =>
          useRunUsage("s1", 0, false, started),
        { initialProps: { started: working } },
      );
      await act(async () => {
        await vi.advanceTimersByTimeAsync(0);
      });
      expect(result.current.usage?.totals.costUsd).toBe(1);
      expect(calls()).toBe(1);
      expect(vi.getTimerCount()).toBe(0);

      // A child that is new and not working does not trigger a read.
      rerender({ started: [...working, child("c2", "idle")] });
      await act(async () => {
        await vi.advanceTimersByTimeAsync(0);
      });
      expect(calls()).toBe(1);

      rerender({ started: [child("c1", "idle"), child("c2", "idle")] });
      await act(async () => {
        await vi.advanceTimersByTimeAsync(0);
      });
      expect(result.current.usage?.totals.costUsd).toBe(3);
      expect(calls()).toBe(2);
      // The own turn count did not grow: each retry runs, then it stops.
      for (const n of [3, 4, 5]) {
        await act(async () => {
          await vi.advanceTimersByTimeAsync(1500);
        });
        expect(calls()).toBe(n);
      }
      expect(vi.getTimerCount()).toBe(0);
    } finally {
      vi.useRealTimers();
    }
  });

  it("keeps the last usage stale on a failed read and clears it on the next turn end", async () => {
    vi.useFakeTimers();
    try {
      vi.mocked(api.getSessionUsage).mockResolvedValueOnce(usage(1, 1));
      const { result, rerender } = renderHook(
        ({ ends }: { ends: number }) => useRunUsage("s1", ends, false, []),
        { initialProps: { ends: 0 } },
      );
      await act(async () => {
        await vi.advanceTimersByTimeAsync(0);
      });
      expect(result.current.usage?.totals.costUsd).toBe(1);
      expect(result.current.stale).toBe(false);

      vi.mocked(api.getSessionUsage).mockRejectedValue(new Error("boom"));
      rerender({ ends: 1 });
      await act(async () => {
        await vi.advanceTimersByTimeAsync(0);
      });
      // The figures so far stay while the retries run.
      expect(result.current.usage?.totals.costUsd).toBe(1);
      expect(result.current.stale).toBe(false);

      await act(async () => {
        await vi.advanceTimersByTimeAsync(4500);
      });
      expect(result.current.usage?.totals.costUsd).toBe(1);
      expect(result.current.stale).toBe(true);
      expect(result.current.failed).toBe(true);

      vi.mocked(api.getSessionUsage).mockResolvedValue(usage(2, 2));
      rerender({ ends: 2 });
      await act(async () => {
        await vi.advanceTimersByTimeAsync(0);
      });
      expect(result.current.usage?.totals.costUsd).toBe(2);
      expect(result.current.stale).toBe(false);
      expect(result.current.failed).toBe(false);
    } finally {
      vi.useRealTimers();
    }
  });
});
