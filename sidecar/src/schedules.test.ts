import type { SDKMessage } from "@anthropic-ai/claude-agent-sdk";
import { describe, expect, it } from "vitest";

import { Schedules } from "./schedules.js";

const NOW = Date.UTC(2026, 11, 4, 23, 20);

function call(id: string, name: string, input: unknown): SDKMessage {
  return {
    type: "assistant",
    message: { content: [{ type: "tool_use", id, name, input }] },
  } as unknown as SDKMessage;
}

function result(id: string, out: unknown): SDKMessage {
  return {
    type: "user",
    message: { content: [{ type: "tool_result", tool_use_id: id }] },
    tool_use_result: out,
  } as unknown as SDKMessage;
}

// wakeup is a ScheduleWakeup call and its result.
function wakeup(s: Schedules, n: number, scheduledFor: number) {
  s.observe(call(`toolu_${n}`, "ScheduleWakeup", { prompt: "go on" }));
  s.observe(result(`toolu_${n}`, { scheduledFor, clampedDelaySeconds: 60 }));
}

describe("Schedules", () => {
  it("a stopped loop ends the wake-ups the result cancelled, not a /loop cron", () => {
    const s = new Schedules(() => NOW);
    wakeup(s, 1, NOW + 60_000);
    s.crons([
      { id: "loop", schedule: "*/5 * * * *", recurring: true, prompt: "tick" },
      { id: "a", schedule: "21 23 * * *", recurring: false, prompt: "go on" },
    ]);
    expect(s.take()?.map((i) => [i.id, i.nextAt])).toEqual([
      ["loop", undefined],
      ["a", new Date(NOW + 60_000).toISOString()],
    ]);
    s.observe(call("toolu_2", "ScheduleWakeup", { stop: true }));
    const changed = s.observe(
      result("toolu_2", {
        scheduledFor: 0,
        clampedDelaySeconds: 0,
        stopped: true,
        cancelledWakeups: 1,
      }),
    );
    expect(changed).toBe(true);
    expect(s.take()?.map((i) => i.id)).toEqual(["loop"]);
  });

  it("a wake-up set again moves the next run of the one listed", () => {
    const s = new Schedules(() => NOW);
    s.crons([
      { id: "a", schedule: "21 23 * * *", recurring: false, prompt: "go on" },
    ]);
    expect(s.take()).toEqual([
      { id: "a", schedule: "21 23 * * *", recurring: false, prompt: "go on" },
    ]);
    wakeup(s, 1, NOW + 120_000);
    expect(s.take()?.[0].nextAt).toBe(new Date(NOW + 120_000).toISOString());
    // Nothing new: nothing to write.
    expect(s.take()).toBeUndefined();
  });

  it("a recurring cron's next run is dropped once it passed", () => {
    let now = NOW;
    const s = new Schedules(() => now);
    s.observe(
      call("toolu_1", "CronCreate", { cron: "*/1 * * * *", prompt: "tick" }),
    );
    s.observe(
      result("toolu_1", {
        id: "c",
        humanSchedule: "Every minute",
        recurring: true,
        nextFireAt: NOW + 30_000,
      }),
    );
    expect(s.take()?.[0].nextAt).toBe(new Date(NOW + 30_000).toISOString());
    now = NOW + 90_000;
    s.crons([
      { id: "c", schedule: "*/1 * * * *", recurring: true, prompt: "tick" },
    ]);
    expect(s.take()).toEqual([
      {
        id: "c",
        schedule: "*/1 * * * *",
        humanSchedule: "Every minute",
        prompt: "tick",
        recurring: true,
      },
    ]);
  });
});
