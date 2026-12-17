import { render, screen } from "@testing-library/react";

import type { Course, CourseSpan, CourseStep } from "../api/types.gen";
import { formatDayShort, formatTime } from "../i18n/format";
import { course as en } from "../i18n/locales/en/course";
import type { MarkerItem, ResultItem } from "../timeline/fold";
import { ListedSession } from "../timeline/SessionLink";
import { markState, ResultRow, StepMarker } from "./Marks";

const item = (check: Partial<CourseStep>): ResultItem => {
  const course: Course = {
    steps: [{ id: "plan_check", state: "done", round: 1, ...check }],
    objections: [{ claim: "a", pass: 1 }],
  };
  return {
    type: "result",
    key: "r1",
    seq: 1,
    step: "plan_check",
    at: "2026-12-16T10:00:00Z",
    course,
  };
};

describe("StepMarker", () => {
  const looking: MarkerItem = {
    type: "marker",
    key: "m1",
    seq: 1,
    span: { step: "mock_review", seq: 1, at: "2026-12-16T10:00:00Z" },
    course: { steps: [{ id: "mock_review", state: "running", round: 1 }] },
  };
  const marker = (o: { wait?: boolean; rest?: boolean }) => {
    const { unmount } = render(
      <StepMarker
        item={looking}
        open
        wait={o.wait ?? false}
        rest={o.rest}
        newest
        current
        onToggle={() => {}}
      />,
    );
    const el = screen.getByRole("button", { name: /Mock review/ });
    const out = {
      cls: el.className,
      fact: el.querySelector(".mk-f")?.textContent,
    };
    unmount();
    return out;
  };

  it("rests a pass that never ended in a frozen spec: no pulse, no running fact", () => {
    expect(marker({})).toEqual({ cls: "mk run", fact: "awaiting your look" });
    expect(marker({ wait: true }).cls).toBe("mk wait");
    expect(marker({ rest: true })).toEqual({ cls: "mk rest", fact: "" });
  });

  it("keeps an ended pass done at rest", () => {
    const ended = {
      ...looking,
      span: { ...looking.span, end: "2026-12-16T10:05:00Z" },
    };
    expect(markState(ended, false, true)).toBe("done");
  });
});

describe("ResultRow", () => {
  it("names the plan check's model after its title", () => {
    render(
      <ResultRow
        item={item({ provider: "opencode", model: "deepseek/deepseek-v4" })}
        full
        sessionId="s1"
      />,
    );
    const head = screen.getByRole("region", { name: "Plan check" });
    expect(head.querySelector(".res-m")?.textContent).toBe(
      " · deepseek/deepseek-v4",
    );
  });

  it("names none for a check its host told no model of", () => {
    render(<ResultRow item={item({})} full sessionId="s1" />);
    expect(
      screen
        .getByRole("region", { name: "Plan check" })
        .querySelector(".res-m"),
    ).toBeNull();
  });

  it("names every step's model the same way", () => {
    const fixes: ResultItem = {
      type: "result",
      key: "r2",
      seq: 2,
      step: "fixes",
      at: "2026-12-16T10:00:00Z",
      course: {
        steps: [
          {
            id: "fixes",
            state: "done",
            round: 1,
            count: 1,
            provider: "claude",
            model: "claude-sonnet-5-5",
          },
        ],
      },
    };
    render(<ResultRow item={fixes} full={false} sessionId="s1" />);
    expect(
      screen.getByRole("region", { name: "Fixes" }).querySelector(".res-m")
        ?.textContent,
    ).toBe(`${en.sm.sep}claude-sonnet-5-5`);
  });

  it("names a spec step's model from its listed spec session", () => {
    const spec: ResultItem = {
      type: "result",
      key: "r3",
      seq: 3,
      step: "spec",
      at: "2026-12-16T10:00:00Z",
      course: {
        steps: [
          {
            id: "spec",
            state: "done",
            round: 1,
            spec: { sessionId: "sp1", title: "Plan" },
          },
        ],
      },
    };
    render(
      <ListedSession.Provider
        value={(id) =>
          id === "sp1"
            ? {
                title: "Plan",
                status: "done",
                provider: "claude",
                model: "claude-opus-5-5",
              }
            : undefined
        }
      >
        <ResultRow item={spec} full={false} sessionId="s1" />
      </ListedSession.Provider>,
    );
    expect(
      screen.getByRole("region", { name: "Spec" }).querySelector(".res-m")
        ?.textContent,
    ).toBe(`${en.sm.sep}claude-opus-5-5`);
  });
});

// A local time on today's date, as WorkOrder.test.tsx builds it.
const now = new Date();
const todayAt = (h: number, m: number) =>
  new Date(now.getFullYear(), now.getMonth(), now.getDate(), h, m);

const marker = (
  span: Partial<CourseSpan>,
  state: CourseStep["state"] = "running",
): MarkerItem => ({
  type: "marker",
  key: "m1",
  seq: 1,
  span: {
    step: "plan_check",
    seq: 1,
    at: todayAt(7, 31).toISOString(),
    ...span,
  },
  course: { steps: [{ id: span.step ?? "plan_check", state, round: 1 }] },
});

const timeOfMarker = (m: MarkerItem, wait = false, newest = false) => {
  const { container } = render(
    <StepMarker
      item={m}
      open
      wait={wait}
      newest={newest}
      current
      onToggle={() => {}}
    />,
  );
  return container.querySelector(".mk-t") as HTMLElement;
};

describe("StepMarker", () => {
  it("stamps a finished pass with its end, then what it took", () => {
    const t = timeOfMarker(marker({ end: todayAt(7, 45).toISOString() }));
    const stamp = t.querySelector(".wo-stamp.s-done");
    expect(stamp).toHaveTextContent(formatTime(todayAt(7, 45)));
    expect(stamp?.nextElementSibling).toHaveTextContent("14m 00s");
    expect(t).not.toHaveTextContent(formatTime(todayAt(7, 31)));
  });

  it("stamps a pass that ended on another day with that day", () => {
    const end = new Date(2020, 2, 4, 9, 15);
    const t = timeOfMarker(
      marker({
        at: new Date(2020, 2, 4, 9, 0).toISOString(),
        end: end.toISOString(),
      }),
    );
    const stamp = t.querySelector(".wo-stamp.s-done");
    expect(stamp).toHaveTextContent(formatDayShort("2020-03-04"));
    expect(stamp).not.toHaveTextContent(formatTime(end));
  });

  it("shows a running pass's bare start time", () => {
    const t = timeOfMarker(marker({}));
    expect(t.querySelector(".wo-stamp")).toBeNull();
    expect(t.textContent).toBe(formatTime(todayAt(7, 31)));
  });

  it("names the pass's model after the step, none for a step no model runs", () => {
    const at = (m: MarkerItem) => {
      const { container, unmount } = render(
        <StepMarker
          item={m}
          open
          wait={false}
          newest
          current
          onToggle={() => {}}
        />,
      );
      const text = container.querySelector(".mk-m")?.textContent;
      unmount();
      return text;
    };
    const fixes = marker({ step: "fixes" });
    fixes.course.steps[0] = {
      ...fixes.course.steps[0],
      provider: "opencode",
      model: "deepseek/deepseek-v4",
    };
    expect(at(fixes)).toBe(`${en.sm.sep}deepseek/deepseek-v4`);
    expect(at(marker({ step: "gate" }))).toBeUndefined();
  });

  it("carries its step's key, not its pass's, for the slip", () => {
    const m = marker({ step: "gate", repo: "trick77/flow" });
    const { container } = render(
      <StepMarker
        item={m}
        open
        wait={false}
        newest
        current
        onToggle={() => {}}
      />,
    );
    const mk = container.querySelector(".mk") as HTMLElement;
    expect(mk).toHaveAttribute("data-step", "gate@trick77/flow");
    expect(mk.id).toBe("mk-m1");
  });

  it("carries no step key for the slip as an earlier cycle's pass", () => {
    const { container } = render(
      <StepMarker
        item={marker({ step: "release" }, "done")}
        open
        wait={false}
        newest
        current={false}
        onToggle={() => {}}
      />,
    );
    expect(container.querySelector(".mk")).not.toHaveAttribute("data-step");
  });

  it("stamps no done on the newest pass of a step that is not done", () => {
    const end = todayAt(7, 45).toISOString();
    for (const state of ["refused", "failed", "missing"] as const) {
      const t = timeOfMarker(
        marker({ step: "merge", end }, state),
        false,
        true,
      );
      expect(t.querySelector(".wo-stamp.s-done")).toBeNull();
      expect(t).toHaveTextContent(`${formatTime(todayAt(7, 31))} · 14m 00s`);
    }
  });

  it("stamps the newest pass of a done step, an earlier one of any", () => {
    const end = todayAt(7, 45).toISOString();
    const done = timeOfMarker(marker({ end }, "done"), false, true);
    expect(done.querySelector(".wo-stamp.s-done")).toHaveTextContent(
      formatTime(todayAt(7, 45)),
    );
    const earlier = timeOfMarker(marker({ step: "gate", end }, "failed"));
    expect(earlier.querySelector(".wo-stamp.s-done")).toHaveTextContent(
      formatTime(todayAt(7, 45)),
    );
  });

  it("shows no stamp while the pass waits on the owner", () => {
    const t = timeOfMarker(marker({ end: todayAt(7, 45).toISOString() }), true);
    expect(t.querySelector(".wo-stamp")).toBeNull();
    // toHaveTextContent: the duration's spaces may be non-breaking.
    expect(t).toHaveTextContent(`${formatTime(todayAt(7, 31))} · 14m 00s`);
  });
});
