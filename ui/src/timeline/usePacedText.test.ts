import { act, renderHook } from "@testing-library/react";

import { usePacedText } from "./usePacedText";

const HEAD = "Head. ";

beforeEach(() => vi.useFakeTimers());
afterEach(() => {
  vi.useRealTimers();
  vi.unstubAllGlobals();
});

function open(text: string) {
  const view = renderHook(
    (p: { text: string; live: boolean }) => usePacedText(p.text, p.live),
    { initialProps: { text, live: true } },
  );
  return {
    shown: () => view.result.current,
    set: (next: string, live = true) => view.rerender({ text: next, live }),
    // What showed over the next ms, each state once.
    watch: (ms: number) => {
      const seen = [view.result.current];
      for (let i = 0; i < ms; i++) {
        act(() => vi.advanceTimersByTime(1));
        const now = view.result.current;
        if (now !== seen[seen.length - 1]) seen.push(now);
      }
      return seen;
    },
  };
}

test("a lump shows in steps and is whole within 300 ms", () => {
  const text = HEAD + "a".repeat(200);
  const view = open(HEAD);
  view.set(text);
  const seen = view.watch(300);
  expect(seen[0]).toBe(HEAD);
  expect(seen.length - 1).toBeGreaterThanOrEqual(4);
  expect(view.shown()).toBe(text);
});

test("deltas after a lump do not put off its catch-up", () => {
  let text = HEAD + "a".repeat(1700);
  const view = open(HEAD);
  view.set(text);
  for (let at = 50; at <= 400; at += 50) {
    view.watch(50);
    text += "b".repeat(14);
    view.set(text);
  }
  // The last delta alone may still be due.
  expect(text.length - view.shown().length).toBeLessThanOrEqual(14);
});

test("time before a lump does not count at the lump's rate", () => {
  let text = HEAD + "a".repeat(100);
  const view = open(HEAD);
  view.set(text);
  // Up to just before the third step.
  let steps = 0;
  let before = view.shown();
  let sinceStep = 0;
  while (steps < 2 || sinceStep < 40) {
    view.watch(1);
    sinceStep++;
    if (view.shown() !== before) {
      before = view.shown();
      steps++;
      sinceStep = 0;
    }
  }
  expect(before).not.toBe(text);
  text += "b".repeat(1700);
  view.set(text);
  while (view.shown() === before) view.watch(1);
  // Less than 20 of the lump's 300 ms have passed.
  expect(view.shown().length - before.length).toBeLessThan((1800 * 20) / 300);
});

test("no step cuts a surrogate pair", () => {
  // Both parities of a pair's place.
  for (const head of ["", "x"]) {
    const text = head + "\u{1F600}".repeat(150);
    const view = open("");
    view.set(text);
    const seen = view.watch(300);
    expect(seen.length).toBeGreaterThan(4);
    expect(seen.filter((s) => /[\uD800-\uDBFF]$/.test(s))).toEqual([]);
  }
});

test("text there at mount shows whole", () => {
  const text = "a".repeat(200);
  expect(open(text).shown()).toBe(text);
});

test("the block's end shows the rest in the same render", () => {
  const text = HEAD + "a".repeat(200);
  const view = open(HEAD);
  view.set(text);
  expect(view.shown()).toBe(HEAD);
  view.set(text, false);
  expect(view.shown()).toBe(text);
});

test.each([
  { name: "reduced motion", reduced: true, length: 200 },
  { name: "a long block", reduced: false, length: 3100 },
])("$name: growth shows whole at once", ({ reduced, length }) => {
  vi.stubGlobal("matchMedia", (query: string) => ({
    matches: reduced && query === "(prefers-reduced-motion: reduce)",
  }));
  const text = HEAD + "a".repeat(length);
  const view = open(HEAD);
  view.set(text);
  expect(view.shown()).toBe(text);
});
