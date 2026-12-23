import { render, screen } from "@testing-library/react";

import type { Course, CourseSpan, CourseStep } from "../api/types.gen";
import { formatDayShort, formatTime } from "../i18n/format";
import type { MarkerItem, ResultItem } from "../timeline/fold";
import { ListedSession } from "../timeline/SessionLink";
import { markState, ResultRow, StepMarker } from "./Marks";

describe("a marker's state", () => {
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
    expect(marker({})).toEqual({ cls: "mk run", fact: "Awaiting your look" });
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
  const item = (objections: Course["objections"]): ResultItem => ({
    type: "result",
    key: "r1",
    seq: 1,
    step: "plan_check",
    at: "2026-12-16T10:00:00Z",
    course: {
      steps: [{ id: "plan_check", state: "done", round: 1 }],
      objections,
    },
  });

  it("shows what the step produced, nothing where the marker says it all", () => {
    const { rerender } = render(
      <ResultRow item={item([{ claim: "No limit", pass: 1 }])} sessionId="s" />,
    );
    expect(
      screen.getByRole("region", { name: "Plan check" }),
    ).toHaveTextContent("No limit");
    const gone = item(undefined);
    gone.course.steps = [];
    rerender(<ResultRow item={gone} sessionId="s" />);
    expect(screen.queryByRole("region")).toBeNull();
  });
});

// A local time on today's date.
const now = new Date();
const todayAt = (h: number, m: number, s = 0) =>
  new Date(now.getFullYear(), now.getMonth(), now.getDate(), h, m, s);

const marker = (
  span: Partial<CourseSpan>,
  step: Partial<CourseStep> = {},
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
  course: {
    steps: [
      { id: span.step ?? "plan_check", state: "running", round: 1, ...step },
    ],
  },
});

const show = (m: MarkerItem, o: { wait?: boolean; newest?: boolean } = {}) => {
  const { container, unmount } = render(
    <StepMarker
      item={m}
      open
      wait={o.wait ?? false}
      newest={o.newest ?? false}
      onToggle={() => {}}
    />,
  );
  const text = (cls: string) => container.querySelector(cls)?.textContent;
  const out = {
    cls: container.querySelector("button")?.className,
    time: text(".mk-t"),
    fact: text(".mk-f"),
    took: text(".mk-took"),
    model: text(".mk-m"),
  };
  unmount();
  return out;
};

describe("StepMarker", () => {
  const end = todayAt(7, 45).toISOString();

  it("says when a pass began and, once ended, what it took", () => {
    const start = formatTime(todayAt(7, 31));
    expect(show(marker({}))).toMatchObject({ time: start, took: "" });
    expect(show(marker({ end }))).toMatchObject({
      cls: "mk done",
      time: start,
      took: "14m",
    });
    expect(
      show(marker({ end: todayAt(7, 31, 38).toISOString() })).took,
    ).toMatch(/38/);
  });

  it("puts the day over the time of a pass from another day", () => {
    const at = new Date(2020, 2, 4, 9, 0);
    expect(show(marker({ at: at.toISOString() })).time).toBe(
      formatDayShort("2020-03-04") + formatTime(at),
    );
  });

  it("names an ended plan by its version, no longer as a draft", () => {
    const plan = { state: "running", version: 2 } as const;
    expect(show(marker({ step: "plan" }, plan)).fact).toBe("Being drafted");
    expect(show(marker({ step: "plan", end }, plan)).fact).toBe("v2");
    // Approved: the marker is the one place in the stream that says so.
    const done = { ...plan, state: "done", at: end } as const;
    expect(show(marker({ step: "plan", end }, done)).fact).toBe(
      `Approved ${formatTime(todayAt(7, 45))}`,
    );
  });

  it("is red only as the newest pass of a step that failed", () => {
    for (const state of ["refused", "failed", "missing"] as const) {
      const m = marker({ end }, { state });
      expect(show(m, { newest: true }).cls).toBe("mk fail");
      expect(show(m).cls).toBe("mk done");
      expect(show(m, { newest: true, wait: true }).cls).toBe("mk wait");
    }
    expect(show(marker({ end }, { state: "done" }), { newest: true }).cls).toBe(
      "mk done",
    );
  });

  it("names the pass's model, none for a step no model runs", () => {
    const model = "deepseek/deepseek-v4";
    expect(
      show(marker({ step: "fixes" }, { provider: "opencode", model })).model,
    ).toBe(model);
    expect(show(marker({ step: "gate" })).model).toBe("");
  });

  it("names a spec step's model from its listed spec session", () => {
    const m = marker(
      { step: "spec", end },
      { state: "done", spec: { sessionId: "sp1", title: "Plan" } },
    );
    const { container } = render(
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
        <StepMarker item={m} open wait={false} newest onToggle={() => {}} />
      </ListedSession.Provider>,
    );
    expect(container.querySelector(".mk-m")).toHaveTextContent("Opus 5.5");
  });
});
